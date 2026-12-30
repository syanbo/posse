package androidruntime

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"posse/internal/plugin"
	"posse/plugins/android/internal/androiddevice"
	"posse/plugins/android/internal/androidmirror"
)

// DiscoveredService 表示局域网内发现的 Android 无线调试服务（连接或配对）。
type DiscoveredService struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"` // "connect" or "pair"
	Host    string `json:"host"`
	Port    int    `json:"port"`
	Address string `json:"address"`
}

// PairingQRInfo 表示标准 Android 无线调试二维码配对信息（仅驻留内存，不落盘）。
type PairingQRInfo struct {
	ServiceName string `json:"serviceName"`
	Password    string `json:"password"`
	Payload     string `json:"payload"`
}

type cachedIdentity struct {
	hwSerial  string
	model     string
	osVersion string
	probedAt  time.Time
}

// Runtime 统一掌管 Android 设备发现、热插拔监听、稳定身份归并和配置存储。
type Runtime struct {
	Store     *Store
	BridgeFn  func() (androidmirror.Client, error)
	OnChanged func()

	mu           sync.RWMutex
	tracked      []androidmirror.Device
	ident        map[string]cachedIdentity
	probing      map[string]bool
	disconnected map[string]bool
	trackCtx     context.Context
	cancel       context.CancelFunc
	started      bool
}

func NewRuntime(dataDir string, bridgeFn func() (androidmirror.Client, error), onChanged func()) *Runtime {
	return &Runtime{
		Store:        NewStore(dataDir),
		BridgeFn:     bridgeFn,
		OnChanged:    onChanged,
		ident:        map[string]cachedIdentity{},
		probing:      map[string]bool{},
		disconnected: map[string]bool{},
	}
}

// SetDisconnected 标记或解除单台 Android 设备的逻辑断开状态（用于 USB 真机在不拔线时释放资源并暂停连接）。
func (r *Runtime) SetDisconnected(serial string, disconnected bool) {
	if r == nil || strings.TrimSpace(serial) == "" {
		return
	}
	r.mu.Lock()
	if r.disconnected == nil {
		r.disconnected = map[string]bool{}
	}
	if disconnected {
		r.disconnected[serial] = true
	} else {
		delete(r.disconnected, serial)
	}
	r.mu.Unlock()
}

// IsDisconnected 报告指定 serial 当前是否已被用户主动断开。
func (r *Runtime) IsDisconnected(serial string) bool {
	if r == nil || strings.TrimSpace(serial) == "" {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.disconnected[serial]
}

// pruneDisconnectedLocked 移除已实际离线/拔线的设备断开标记，使重新插线后自动恢复在线。
func (r *Runtime) pruneDisconnectedLocked(list []androidmirror.Device) {
	if len(r.disconnected) == 0 {
		return
	}
	present := make(map[string]struct{}, len(list))
	for _, d := range list {
		present[d.ID] = struct{}{}
	}
	for id := range r.disconnected {
		if _, ok := present[id]; !ok {
			delete(r.disconnected, id)
		}
	}
}

// Start 启动常驻 host:track-devices-l 热插拔监听，遇到短时断开按退避自动恢复。
func (r *Runtime) Start() {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return
	}
	r.trackCtx, r.cancel = context.WithCancel(context.Background())
	r.started = true
	r.mu.Unlock()

	go r.trackLoop(r.trackCtx)
}

func (r *Runtime) Stop() {
	r.mu.Lock()
	cancel := r.cancel
	r.started = false
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (r *Runtime) trackLoop(ctx context.Context) {
	backoff := 500 * time.Millisecond
	var lastSig string
	for ctx.Err() == nil {
		cli, err := r.BridgeFn()
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
				continue
			}
		}
		err = cli.TrackDevices(ctx, func(list []androidmirror.Device) {
			backoff = 500 * time.Millisecond
			r.mu.Lock()
			r.tracked = slices.Clone(list)
			r.pruneDisconnectedLocked(list)
			r.mu.Unlock()
			sig := devicesSignature(list)
			r.probeMissingIdentities(ctx, cli, list)
			if sig != lastSig {
				lastSig = sig
				if r.OnChanged != nil {
					r.OnChanged()
				}
			}
		})
		if ctx.Err() != nil {
			return
		}
		_ = err
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 8*time.Second)
	}
}

func devicesSignature(list []androidmirror.Device) string {
	var b strings.Builder
	for _, d := range list {
		b.WriteString(d.ID)
		b.WriteByte('|')
		b.WriteString(d.State)
		b.WriteByte('|')
		b.WriteString(d.Transport)
		b.WriteByte(';')
	}
	return b.String()
}

func (r *Runtime) probeMissingIdentities(ctx context.Context, cli androidmirror.Client, list []androidmirror.Device) {
	for _, d := range list {
		if !d.Ready() || r.IsDisconnected(d.ID) {
			continue
		}
		serial := d.ID
		r.mu.Lock()
		_, has := r.ident[serial]
		busy := r.probing[serial]
		if !has && !busy {
			r.probing[serial] = true
		}
		r.mu.Unlock()
		if has || busy {
			continue
		}
		go func(dev androidmirror.Device) {
			defer func() {
				r.mu.Lock()
				delete(r.probing, dev.ID)
				r.mu.Unlock()
			}()
			pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			ad := androiddevice.Device{Bridge: cli, Serial: dev.ID}
			details, err := ad.Details(pctx)
			if err != nil {
				return
			}
			id := cachedIdentity{
				hwSerial:  details.HardwareSerial,
				model:     cmp.Or(details.MarketName, details.Model, dev.Name),
				osVersion: details.OSVersion,
				probedAt:  time.Now(),
			}
			r.mu.Lock()
			r.ident[dev.ID] = id
			r.mu.Unlock()

			managedID := StableManagedID(id.hwSerial, dev.ID)
			kind := "usb"
			wirelessAddr := ""
			if dev.Wireless() {
				kind = "wifi"
				wirelessAddr = dev.ID
			} else if dev.Transport == androidmirror.TransportEmulator {
				kind = "emulator"
			}
			r.Store.UpsertDevice(ManagedDevice{
				ManagedID:      managedID,
				HardwareSerial: id.hwSerial,
				Model:          id.model,
				OSVersion:      id.osVersion,
				LastSerial:     dev.ID,
				LastKind:       kind,
				WirelessAddr:   wirelessAddr,
				LastSeen:       time.Now().Unix(),
			})
			if r.OnChanged != nil {
				r.OnChanged()
			}
		}(d)
	}
}

// ManagedIDForSerial 返回指定当前 ADB serial 对应的稳定 ManagedID。
func (r *Runtime) ManagedIDForSerial(serial string) string {
	r.mu.RLock()
	id, ok := r.ident[serial]
	r.mu.RUnlock()
	if ok && id.hwSerial != "" {
		return StableManagedID(id.hwSerial, serial)
	}
	if rec := r.Store.FindByLastSerial(serial); rec != nil {
		return rec.ManagedID
	}
	return StableManagedID("", serial)
}

// ListDevices 返回合并了实时在线设备（USB/Wi-Fi 归并优先 USB）与离线历史的统一设备列表。
func (r *Runtime) ListDevices(ctx context.Context) ([]plugin.DeviceInfo, error) {
	cli, err := r.BridgeFn()
	if err != nil {
		return []plugin.DeviceInfo{}, nil
	}
	list, err := cli.Devices(ctx)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.tracked = slices.Clone(list)
	r.pruneDisconnectedLocked(list)
	r.mu.Unlock()
	r.probeMissingIdentities(context.Background(), cli, list)

	type mergedItem struct {
		info     plugin.DeviceInfo
		priority int // 2=USB online, 1=WiFi online, 0=other
	}
	byManaged := map[string]mergedItem{}
	order := make([]string, 0, len(list))

	now := time.Now().Unix()
	for _, d := range list {
		kind := "usb"
		if d.Wireless() {
			kind = "wifi"
		} else if d.Transport == androidmirror.TransportEmulator {
			kind = "emulator"
		}
		userDisconnected := r.IsDisconnected(d.ID)
		connected := d.Ready() && !userDisconnected
		state := d.State
		hint := ""
		if userDisconnected {
			state = "disconnected"
		} else if d.Ready() {
			state = "online"
		} else if d.Unauthorized() {
			hint = "Allow USB debugging on the device"
		} else if d.Offline() {
			hint = "Device is offline; reconnect cable or wireless ADB"
		}

		r.mu.RLock()
		ci := r.ident[d.ID]
		r.mu.RUnlock()

		var stored *ManagedDevice
		if ci.hwSerial != "" {
			stored = r.Store.FindByHardwareSerial(ci.hwSerial)
		}
		if stored == nil {
			stored = r.Store.FindByLastSerial(d.ID)
		}
		managedID := StableManagedID(ci.hwSerial, d.ID)
		if stored != nil && stored.ManagedID != "" {
			managedID = stored.ManagedID
		}
		model := cmp.Or(ci.model, d.Name)
		osVer := ci.osVersion
		alias := ""
		if stored != nil {
			alias = stored.Alias
			if model == "" {
				model = stored.Model
			}
			if osVer == "" {
				osVer = stored.OSVersion
			}
		}
		if connected {
			rec := ManagedDevice{
				ManagedID:      managedID,
				HardwareSerial: ci.hwSerial,
				Model:          model,
				OSVersion:      osVer,
				LastSerial:     d.ID,
				LastKind:       kind,
				LastSeen:       now,
			}
			if kind == "wifi" {
				rec.WirelessAddr = d.ID
			}
			r.Store.UpsertDevice(rec)
		}

		displayName := cmp.Or(alias, model, d.DisplayName())
		osLabel := ""
		if osVer != "" {
			osLabel = "Android " + osVer
		}
		info := plugin.DeviceInfo{
			PluginID:     plugin.OfficialAndroid,
			Platform:     "android",
			ID:           d.ID,
			ManagedID:    managedID,
			Name:         displayName,
			Alias:        alias,
			Model:        model,
			OSVersion:    osLabel,
			State:        state,
			Kind:         kind,
			Connected:    connected,
			Controllable: connected,
			StatusHint:   hint,
			StateKey:     "android-mirror-" + managedID,
		}
		prio := 0
		if connected {
			prio = 1
			if kind == "usb" {
				prio = 2
			}
		}
		if prev, exists := byManaged[managedID]; exists {
			if prio > prev.priority {
				byManaged[managedID] = mergedItem{info: info, priority: prio}
			}
		} else {
			byManaged[managedID] = mergedItem{info: info, priority: prio}
			order = append(order, managedID)
		}
	}

	out := make([]plugin.DeviceInfo, 0, len(order)+4)
	for _, mid := range order {
		out = append(out, byManaged[mid].info)
	}
	// 追加已保存的离线历史设备（不与在线设备重复），便于修改别名、无线一键重连或清理历史。
	allSaved := r.Store.AllDevices()
	slices.SortFunc(allSaved, func(a, b ManagedDevice) int {
		if a.LastSeen != b.LastSeen {
			if a.LastSeen > b.LastSeen {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ManagedID, b.ManagedID)
	})
	for _, rec := range allSaved {
		if _, online := byManaged[rec.ManagedID]; online {
			continue
		}
		osLabel := ""
		if rec.OSVersion != "" {
			osLabel = "Android " + rec.OSVersion
		}
		out = append(out, plugin.DeviceInfo{
			PluginID:     plugin.OfficialAndroid,
			Platform:     "android",
			ID:           cmp.Or(rec.WirelessAddr, rec.LastSerial, rec.ManagedID),
			ManagedID:    rec.ManagedID,
			Name:         cmp.Or(rec.Alias, rec.Model, rec.LastSerial, rec.ManagedID),
			Alias:        rec.Alias,
			Model:        rec.Model,
			OSVersion:    osLabel,
			State:        "offline",
			Kind:         cmp.Or(rec.LastKind, "usb"),
			Connected:    false,
			Controllable: false,
			Offline:      true,
			LastSeen:     rec.LastSeen,
			StateKey:     "android-mirror-" + rec.ManagedID,
		})
	}
	return out, nil
}

// GeneratePairingQR 生成一次性标准 Android 无线调试二维码内容（不持久化密码）。
func GeneratePairingQR() PairingQRInfo {
	var b1, b2 [6]byte
	_, _ = rand.Read(b1[:])
	_, _ = rand.Read(b2[:])
	svc := "studio-" + hex.EncodeToString(b1[:])[:10]
	pass := hex.EncodeToString(b2[:])
	return PairingQRInfo{
		ServiceName: svc,
		Password:    pass,
		Payload:     fmt.Sprintf("WIFI:T:ADB;S:%s;P:%s;;", svc, pass),
	}
}

// DiscoverWireless 通过 macOS 自带 dns-sd 限时扫描局域网内的无线 ADB 连接与配对服务。
func DiscoverWireless(ctx context.Context, timeout time.Duration) []DiscoveredService {
	if timeout <= 0 || timeout > 6*time.Second {
		timeout = 2200 * time.Millisecond
	}
	type rawSvc struct {
		name, regType, kind string
	}
	browse := func(regType, kind string) []rawSvc {
		bctx, cancel := context.WithTimeout(ctx, timeout/2)
		defer cancel()
		cmd := exec.CommandContext(bctx, "/usr/bin/dns-sd", "-B", regType, "local.")
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil
		}
		if err := cmd.Start(); err != nil {
			return nil
		}
		var out []rawSvc
		seen := map[string]bool{}
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			if !strings.Contains(line, " Add ") || !strings.Contains(line, regType) {
				continue
			}
			idx := strings.Index(line, regType)
			if idx < 0 {
				continue
			}
			name := strings.TrimSpace(line[idx+len(regType):])
			if name != "" && !seen[name] {
				seen[name] = true
				out = append(out, rawSvc{name: name, regType: regType, kind: kind})
			}
		}
		_ = cmd.Wait()
		return out
	}

	var wg sync.WaitGroup
	var connList, pairList []rawSvc
	wg.Add(2)
	go func() { defer wg.Done(); connList = browse("_adb-tls-connect._tcp", "connect") }()
	go func() { defer wg.Done(); pairList = browse("_adb-tls-pairing._tcp", "pair") }()
	wg.Wait()

	all := append(connList, pairList...)
	if len(all) == 0 {
		return []DiscoveredService{}
	}

	reReach := regexp.MustCompile(`can be reached at\s+([^\s:]+):(\d+)`)
	results := make([]DiscoveredService, 0, len(all))
	var resMu sync.Mutex
	var rwg sync.WaitGroup
	for _, item := range all {
		it := item
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			rctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
			defer cancel()
			cmd := exec.CommandContext(rctx, "/usr/bin/dns-sd", "-L", it.name, it.regType, "local.")
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				return
			}
			if err := cmd.Start(); err != nil {
				return
			}
			sc := bufio.NewScanner(stdout)
			for sc.Scan() {
				m := reReach.FindStringSubmatch(sc.Text())
				if len(m) != 3 {
					continue
				}
				host := strings.TrimSuffix(m[1], ".")
				port, _ := strconv.Atoi(m[2])
				if port <= 0 {
					continue
				}
				ip := resolveHostIPv4(rctx, host)
				addr := net.JoinHostPort(cmp.Or(ip, host), strconv.Itoa(port))
				resMu.Lock()
				results = append(results, DiscoveredService{
					Name:    it.name,
					Kind:    it.kind,
					Host:    cmp.Or(ip, host),
					Port:    port,
					Address: addr,
				})
				resMu.Unlock()
				cancel()
				break
			}
			_ = cmd.Wait()
		}()
	}
	rwg.Wait()
	slices.SortFunc(results, func(a, b DiscoveredService) int {
		if a.Kind != b.Kind {
			if a.Kind == "connect" {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Address, b.Address)
	})
	return results
}

func resolveHostIPv4(ctx context.Context, host string) string {
	if net.ParseIP(host) != nil {
		return host
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil || len(ips) == 0 {
		return ""
	}
	return ips[0].String()
}
