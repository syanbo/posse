package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"posse/internal/errtext"
	"posse/internal/plugin"
	"posse/internal/rpc"
)

type pluginEventEnvelope struct {
	PluginID string          `json:"pluginId,omitempty"`
	Event    string          `json:"event"`
	Params   json.RawMessage `json:"params,omitempty"`
}

type pluginSubscriber struct {
	ch     chan pluginEventEnvelope
	frames *plugin.FrameCoalescer
}

type pluginSubHub struct {
	mu   sync.Mutex
	subs map[*pluginSubscriber]struct{}
}

func (h *pluginSubHub) add(sub *pluginSubscriber) {
	h.mu.Lock()
	if h.subs == nil {
		h.subs = map[*pluginSubscriber]struct{}{}
	}
	h.subs[sub] = struct{}{}
	h.mu.Unlock()
}

func (h *pluginSubHub) remove(sub *pluginSubscriber) {
	h.mu.Lock()
	delete(h.subs, sub)
	h.mu.Unlock()
}

func (h *pluginSubHub) broadcast(ev pluginEventEnvelope) {
	h.mu.Lock()
	list := make([]*pluginSubscriber, 0, len(h.subs))
	for sub := range h.subs {
		list = append(list, sub)
	}
	h.mu.Unlock()
	if ev.Event == "surface.frame" {
		var sig plugin.FrameSignal
		if json.Unmarshal(ev.Params, &sig) == nil && sig.SessionID != "" {
			for _, sub := range list {
				sub.frames.Push(sig)
			}
		}
		return
	}
	for _, sub := range list {
		select {
		case sub.ch <- ev:
		default:
			// 慢消费窗口丢弃非关键事件通知，避免阻塞守护进程或胀爆 64 MiB 堆预算
		}
	}
}

func (d *Daemon) initPlugins(handoff bool) {
	reg, err := plugin.NewRegistry(d.cfg.Home)
	if err != nil {
		// plugins.json 异常时保留空注册表，不阻断常驻进程启动终端服务
		reg = &plugin.Registry{}
	}
	d.pluginLockReady = make(chan struct{})
	if !handoff {
		close(d.pluginLockReady)
	}
	d.plugins = plugin.NewManager(reg, plugin.ManagerOptions{
		Home:      d.cfg.Home,
		Locale:    func() string { return string(errtext.SystemLang()) },
		LockReady: d.pluginLockReady,
		OnEvent: func(pluginID, event string, params json.RawMessage) {
			d.pluginSubs.broadcast(pluginEventEnvelope{
				PluginID: pluginID,
				Event:    event,
				Params:   params,
			})
		},
	})
}

func (d *Daemon) releasePluginLockGate() {
	if d.pluginLockReady == nil {
		return
	}
	select {
	case <-d.pluginLockReady:
	default:
		close(d.pluginLockReady)
	}
}

func (d *Daemon) stopPlugins() {
	if d.plugins == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	d.plugins.Shutdown(ctx)
}

func (d *Daemon) registerPlugins(srv *rpc.Server) {
	srv.Handle("plugin.list", d.pluginList)
	srv.Handle("plugin.reload", d.pluginReload)
	srv.Handle("plugin.enable", d.pluginSetEnabled(true))
	srv.Handle("plugin.disable", d.pluginSetEnabled(false))
	srv.Handle("plugin.stop", d.pluginStop)
	srv.Handle("plugin.dump", d.pluginDump)
	srv.Handle("plugin.doctor", d.pluginDoctor)
	srv.Handle("plugin.scripts", d.pluginScripts)
	srv.Handle("plugin.setSettings", d.pluginSetSettings)
	srv.Handle("plugin.devices", d.pluginDevices)
	srv.Handle("plugin.reclaim", d.pluginReclaim)
	srv.Handle("plugin.cliExec", d.pluginCLIExec)
	srv.Handle("plugin.surfaceInput", d.pluginSurfaceInput)
	srv.Handle("plugin.surfaceAction", d.pluginSurfaceAction)
	srv.Handle("plugin.deviceAction", d.pluginDeviceAction)
	srv.Handle("plugin.surfaceViewers", d.pluginSurfaceViewers)
	srv.HandleStream("plugin.subscribe", d.pluginSubscribe)
	srv.HandleStream("plugin.surfaceOpen", d.pluginSurfaceOpen)
}

type pluginListItem struct {
	ID               string               `json:"id"`
	Name             string               `json:"name"`
	NameZh           string               `json:"nameZh,omitempty"`
	Version          string               `json:"version"`
	Description      string               `json:"description,omitempty"`
	DescriptionZh    string               `json:"descriptionZh,omitempty"`
	Author           string               `json:"author,omitempty"`
	Dir              string               `json:"dir"`
	Enabled          bool                 `json:"enabled"`
	Active           bool                 `json:"active"`
	RuntimeType      string               `json:"runtimeType"`
	Source           string               `json:"source,omitempty"`
	IsSymlink        bool                 `json:"isSymlink,omitempty"`
	LinkTarget       string               `json:"linkTarget,omitempty"`
	HostCapabilities []string             `json:"hostCapabilities,omitempty"`
	Contributes      plugin.Contributes   `json:"contributes,omitzero"`
	Settings         map[string]any       `json:"settings,omitempty"`
	LoadErr          string               `json:"loadError,omitempty"`
	Status           plugin.RuntimeStatus `json:"status"`
}

func (d *Daemon) pluginList(ctx context.Context, _ json.RawMessage) (any, error) {
	installed := d.plugins.Registry().List()
	statuses := d.plugins.Statuses(ctx)
	byID := make(map[string]plugin.RuntimeStatus, len(statuses))
	for _, st := range statuses {
		byID[st.ID] = st
	}
	items := make([]pluginListItem, 0, len(installed))
	for _, p := range installed {
		vals, _ := p.EffectiveSettings()
		items = append(items, pluginListItem{
			ID:               p.Manifest.ID,
			Name:             p.Manifest.Name,
			NameZh:           p.Manifest.NameZh,
			Version:          p.Manifest.Version,
			Description:      p.Manifest.Description,
			DescriptionZh:    p.Manifest.DescriptionZh,
			Author:           p.Manifest.Author,
			Dir:              p.Dir,
			Enabled:          p.State.Enabled,
			Active:           p.Active(),
			RuntimeType:      p.Manifest.EffectiveRuntimeType(),
			Source:           p.State.Source,
			IsSymlink:        p.IsSymlink,
			LinkTarget:       p.LinkTarget,
			HostCapabilities: p.Manifest.HostCapabilities,
			Contributes:      p.Manifest.Contributes,
			Settings:         vals,
			LoadErr:          p.LoadErr,
			Status:           byID[p.Manifest.ID],
		})
	}
	return map[string]any{
		"plugins":  items,
		"official": plugin.OfficialCatalog(),
	}, nil
}

func (d *Daemon) pluginReload(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID string `json:"id,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	if p.ID != "" {
		_ = d.plugins.Stop(ctx, p.ID)
	}
	if err := d.plugins.Registry().Reload(); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "reload plugins: %v", err)
	}
	d.pluginSubs.broadcast(pluginEventEnvelope{Event: "plugin.reloaded"})
	return map[string]bool{"ok": true}, nil
}

func (d *Daemon) pluginSetEnabled(enabled bool) rpc.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID       string `json:"id"`
			UserHome string `json:"userHome,omitempty"`
		}
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		inst, ok := d.plugins.Registry().Get(p.ID)
		if !ok {
			return nil, rpc.Errorf(rpc.CodeNotFound, "plugin %q not found", p.ID)
		}
		if !enabled {
			_ = d.plugins.Stop(ctx, p.ID)
		}
		if err := d.plugins.Registry().UpdateEntry(p.ID, func(es *plugin.EntryState) {
			es.Enabled = enabled
			if enabled {
				es.ApprovedCapabilities = append([]string{}, inst.Manifest.HostCapabilities...)
			}
		}); err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "update plugin state: %v", err)
		}
		if updated, ok := d.plugins.Registry().Get(p.ID); ok && len(updated.Manifest.Contributes.Skills) > 0 {
			if enabled {
				_ = plugin.SyncPluginSkills(p.UserHome, updated)
			} else {
				_ = plugin.RemovePluginSkills(p.UserHome, updated)
			}
		}
		d.pluginSubs.broadcast(pluginEventEnvelope{PluginID: p.ID, Event: "plugin.stateChanged"})
		return map[string]bool{"enabled": enabled}, nil
	}
}

func (d *Daemon) pluginStop(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID string `json:"id"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.plugins.Stop(ctx, p.ID); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "stop plugin %q: %v", p.ID, err)
	}
	return map[string]bool{"stopped": true}, nil
}

func (d *Daemon) pluginDump(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID string `json:"id,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	return map[string]any{"plugins": d.plugins.Registry().Dump(p.ID)}, nil
}

func (d *Daemon) pluginDoctor(_ context.Context, _ json.RawMessage) (any, error) {
	return map[string]any{"issues": d.plugins.Registry().Doctor()}, nil
}

func (d *Daemon) pluginScripts(_ context.Context, _ json.RawMessage) (any, error) {
	list, err := plugin.DiscoverScripts(d.cfg.Home)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "%v", err)
	}
	return map[string]any{"scripts": list}, nil
}

func (d *Daemon) pluginSetSettings(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ID       string         `json:"id"`
		Settings map[string]any `json:"settings"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if _, ok := d.plugins.Registry().Get(p.ID); !ok {
		return nil, rpc.Errorf(rpc.CodeNotFound, "plugin %q not found", p.ID)
	}
	if err := d.plugins.Registry().UpdateEntry(p.ID, func(es *plugin.EntryState) {
		es.Settings = p.Settings
	}); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "save plugin settings: %v", err)
	}
	// 若插件正在运行，通知配置已热更新（不强制拉起休眠中的插件）
	for _, st := range d.plugins.Statuses(ctx) {
		if st.ID == p.ID && st.Running {
			_ = d.plugins.Call(ctx, p.ID, "plugin.configChanged", map[string]any{"settings": p.Settings}, nil)
			break
		}
	}
	d.pluginSubs.broadcast(pluginEventEnvelope{PluginID: p.ID, Event: "plugin.configChanged"})
	d.emitEvent("plugin", "updated", p.ID, 0)
	return map[string]bool{"ok": true}, nil
}

func (d *Daemon) pluginDevices(ctx context.Context, _ json.RawMessage) (any, error) {
	if Edition == "headless" {
		return map[string]any{"devices": []plugin.DeviceInfo{}}, nil
	}
	providers := d.plugins.Registry().DeviceProviders()
	var all []plugin.DeviceInfo
	for _, p := range providers {
		var res struct {
			Devices []plugin.DeviceInfo `json:"devices"`
		}
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := d.plugins.Call(callCtx, p.Manifest.ID, "device.list", nil, &res)
		cancel()
		if err != nil {
			continue
		}
		for i := range res.Devices {
			res.Devices[i].PluginID = p.Manifest.ID
			if res.Devices[i].Platform == "" && p.Manifest.Contributes.DeviceProvider != nil {
				res.Devices[i].Platform = p.Manifest.Contributes.DeviceProvider.Platform
			}
		}
		all = append(all, res.Devices...)
	}
	if all == nil {
		all = []plugin.DeviceInfo{}
	}
	return map[string]any{"devices": all}, nil
}

type pluginActiveCLICall struct {
	pluginID   string
	deviceID   string
	terminalID string
	cancel     context.CancelFunc
}

func (d *Daemon) registerActivePluginCLI(pluginID, deviceID, terminalID string, cancel context.CancelFunc) uint64 {
	d.pluginCLIMu.Lock()
	defer d.pluginCLIMu.Unlock()
	if d.pluginCLIActive == nil {
		d.pluginCLIActive = map[uint64]pluginActiveCLICall{}
	}
	d.pluginCLISeq++
	id := d.pluginCLISeq
	d.pluginCLIActive[id] = pluginActiveCLICall{
		pluginID:   pluginID,
		deviceID:   deviceID,
		terminalID: terminalID,
		cancel:     cancel,
	}
	return id
}

func (d *Daemon) unregisterActivePluginCLI(id uint64) {
	d.pluginCLIMu.Lock()
	delete(d.pluginCLIActive, id)
	d.pluginCLIMu.Unlock()
}

func (d *Daemon) cancelActivePluginCLI(pluginID, deviceID string) {
	d.pluginCLIMu.Lock()
	var cancels []context.CancelFunc
	for id, call := range d.pluginCLIActive {
		if call.pluginID == pluginID && (deviceID == "" || call.deviceID == "" || call.deviceID == deviceID) {
			cancels = append(cancels, call.cancel)
			delete(d.pluginCLIActive, id)
		}
	}
	d.pluginCLIMu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

func (d *Daemon) cancelActivePluginCLIByTerminal(terminalID string) {
	if terminalID == "" {
		return
	}
	d.pluginCLIMu.Lock()
	var cancels []context.CancelFunc
	for id, call := range d.pluginCLIActive {
		if call.terminalID == terminalID {
			cancels = append(cancels, call.cancel)
			delete(d.pluginCLIActive, id)
		}
	}
	d.pluginCLIMu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// pluginCLIIsMutating 判断设备插件 CLI 是否为写操作并提取目标设备 ID，
// 仅用于在用户点击画布人工接管或终端退出时即时取消在途写命令（不阻塞审批）。
func pluginCLIIsMutating(pluginID string, args []string) (mutating bool, deviceID string) {
	var sub string
	var secondPos string
	var secondPosRaw string
	var hasClearFlag bool
	var hasMutationFlag bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case (arg == "-s" || arg == "--serial" || arg == "-u" || arg == "--udid") && i+1 < len(args):
			i++
			deviceID = args[i]
			continue
		case strings.HasPrefix(arg, "-s="):
			deviceID = strings.TrimPrefix(arg, "-s=")
			continue
		case strings.HasPrefix(arg, "--serial="):
			deviceID = strings.TrimPrefix(arg, "--serial=")
			continue
		case strings.HasPrefix(arg, "-u="):
			deviceID = strings.TrimPrefix(arg, "-u=")
			continue
		case strings.HasPrefix(arg, "--udid="):
			deviceID = strings.TrimPrefix(arg, "--udid=")
			continue
		case arg == "--clear":
			hasClearFlag = true
		case strings.HasPrefix(arg, "-"):
			if arg != "--json" && arg != "-h" && arg != "--help" {
				hasMutationFlag = true
			}
		default:
			if sub == "" {
				sub = strings.ToLower(arg)
			} else if secondPos == "" {
				secondPos = strings.ToLower(arg)
				secondPosRaw = arg
			}
		}
	}
	// 仅 iOS 插件的历史位置语法支持把第二参数作为 <udid>；Android 单设备省略 -s 时第二参数是路径/包名，绝不能当作 deviceID。
	if deviceID == "" && pluginID == plugin.OfficialIOS && secondPosRaw != "" {
		switch sub {
		case "boot", "shutdown":
			deviceID = secondPosRaw
		case "install", "uninstall", "launch", "stop", "open-url":
			// 仅当看起来像 UDID（非路径、非 URL、且同时传了第 3 位置参数）时提取，兼容单参数默认命中当前模拟器。
			if looksLikeIOSUDID(secondPosRaw) {
				deviceID = secondPosRaw
			}
		}
	}
	switch sub {
	case "", "guide", "help", "devices", "observe", "top", "logs", "screenshot",
		"record", "dumpsys", "prop",
		"info", "network", "crashes", "find", "read", "ls", "list", "status", "apps", "pull":
		return false, deviceID
	case "logcat":
		if !hasClearFlag {
			return false, deviceID
		}
	case "throttle":
		if !hasMutationFlag && (secondPos == "" || secondPos == "status" || secondPos == "list" || secondPos == "ls" || secondPos == "presets" || secondPos == "profiles") {
			return false, deviceID
		}
	}
	return true, deviceID
}

func looksLikeIOSUDID(s string) bool {
	if s == "" || strings.ContainsAny(s, "/:\\.") {
		return false
	}
	// 模拟器 UUID (36 chars with '-') 或真机 24/40 位 UDID（允许带 '-'）
	return len(s) >= 24 && strings.Contains(s, "-")
}

func (d *Daemon) pluginReclaim(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		PluginID string `json:"pluginId"`
		DeviceID string `json:"deviceId"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	d.cancelActivePluginCLI(p.PluginID, p.DeviceID)
	return map[string]bool{"ok": true}, nil
}

func (d *Daemon) pluginCLIExec(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		PluginID    string   `json:"pluginId"`
		Command     string   `json:"command"`
		Args        []string `json:"args"`
		JSON        bool     `json:"json"`
		Stdin       string   `json:"stdin,omitempty"`
		WorkspaceID string   `json:"workspaceId,omitempty"`
		TerminalID  string   `json:"terminalId,omitempty"`
		Cwd         string   `json:"cwd,omitempty"`
		DeviceID    string   `json:"deviceId,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.authorizePluginCLIExec(ctx, p.PluginID); err != nil {
		return nil, err
	}
	deviceID := p.DeviceID
	mutating := false
	if inst, ok := d.plugins.Registry().Get(p.PluginID); ok &&
		inst.Manifest.Contributes.DeviceProvider != nil {
		isWrite, parsedDev := pluginCLIIsMutating(p.PluginID, p.Args)
		mutating = isWrite
		if deviceID == "" {
			deviceID = parsedDev
		}
	}
	callCtx := ctx
	if mutating {
		var callCancel context.CancelFunc
		callCtx, callCancel = context.WithCancel(ctx)
		activeID := d.registerActivePluginCLI(p.PluginID, deviceID, p.TerminalID, callCancel)
		defer func() {
			d.unregisterActivePluginCLI(activeID)
			callCancel()
		}()
	}
	var out struct {
		Stdout   string `json:"stdout,omitempty"`
		Stderr   string `json:"stderr,omitempty"`
		ExitCode int    `json:"exitCode"`
	}
	if err := d.plugins.Call(callCtx, p.PluginID, "cli.exec", p, &out); err != nil {
		if errors.Is(callCtx.Err(), context.Canceled) && ctx.Err() == nil {
			data, _ := json.Marshal(map[string]any{
				"phase":     "execute",
				"effect":    "unknown",
				"retryable": false,
				"reason":    "manual_control",
			})
			return nil, &rpc.Error{
				Code:    rpc.CodeOutcomeUnknown,
				Message: "device control reclaimed by user",
				Data:    data,
			}
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "%v", err)
	}
	return out, nil
}

func (d *Daemon) pluginSurfaceInput(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		PluginID string              `json:"pluginId"`
		Input    plugin.SurfaceInput `json:"input"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.plugins.Call(ctx, p.PluginID, "surface.input", p.Input, nil); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "%v", err)
	}
	return map[string]bool{"ok": true}, nil
}

func (d *Daemon) pluginSurfaceAction(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		PluginID  string          `json:"pluginId"`
		SessionID string          `json:"sessionId"`
		ActionID  string          `json:"actionId"`
		Payload   json.RawMessage `json:"payload,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	var res json.RawMessage
	if err := d.plugins.Call(ctx, p.PluginID, "surface.toolbarAction", p, &res); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "%v", err)
	}
	return res, nil
}

func (d *Daemon) pluginDeviceAction(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		PluginID string          `json:"pluginId"`
		Method   string          `json:"method"` // "device.boot", "device.connect", "device.pair"
		Payload  json.RawMessage `json:"payload,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	switch p.Method {
	case "device.boot", "device.shutdown", "device.connect", "device.pair", "device.disconnect", "device.discover", "device.manage", "device.tool":
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unsupported device action %q", p.Method)
	}
	var res json.RawMessage
	if err := d.plugins.Call(ctx, p.PluginID, p.Method, p.Payload, &res); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "%v", err)
	}
	return res, nil
}

func (d *Daemon) pluginSurfaceViewers(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		PluginID string `json:"pluginId"`
		Delta    int64  `json:"delta"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	d.plugins.SetSurfaceViewers(p.PluginID, p.Delta)
	return map[string]bool{"ok": true}, nil
}

// pluginSubscribe 为本机桌面窗口提供长连接事件流（替代高频轮询，用于设备状态与帧合并唤醒）。
func (d *Daemon) pluginSubscribe(ctx context.Context, raw json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
	var p struct {
		Desktop *rpc.DesktopIdentity `json:"desktop,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return rpc.Errorf(rpc.CodeBadRequest, "invalid plugin.subscribe params")
		}
	}
	canWrite := true
	if p.Desktop != nil {
		if p.Desktop.ClientID == "" || p.Desktop.InstanceID != d.instanceID {
			return rpc.Errorf(rpc.CodeConflict, "daemon instance changed; reconnect before subscribing")
		}
		d.desktop.mu.Lock()
		d.desktop.expireLocked()
		canWrite = d.desktopValidLocked(p.Desktop)
		d.desktop.mu.Unlock()
	}
	rpc.WriteResult(conn, map[string]any{"subscribed": true, "canWrite": canWrite})
	_ = conn.SetWriteDeadline(time.Time{})

	sub := &pluginSubscriber{
		ch:     make(chan pluginEventEnvelope, 64),
		frames: plugin.NewFrameCoalescer(),
	}
	d.pluginSubs.add(sub)
	defer d.pluginSubs.remove(sub)

	// 监控对端断开（避免只写不读时发现不了窗口已关闭）
	peerClosed := make(chan struct{})
	go func() {
		defer close(peerClosed)
		buf := make([]byte, 16)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	}()

	enc := json.NewEncoder(conn)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-peerClosed:
			return nil
		case ev := <-sub.ch:
			if err := enc.Encode(ev); err != nil {
				return nil
			}
		case <-sub.frames.Notify():
			for _, sig := range sub.frames.Drain() {
				b, _ := json.Marshal(sig)
				if err := enc.Encode(pluginEventEnvelope{Event: "surface.frame", Params: b}); err != nil {
					return nil
				}
			}
		}
	}
}

func (d *Daemon) collectPluginMemory(ctx context.Context) ([]rpc.DaemonMemoryPlugin, int64) {
	if d.plugins == nil {
		return nil, 0
	}
	sts := d.plugins.Statuses(ctx)
	var out []rpc.DaemonMemoryPlugin
	var sum int64
	for _, st := range sts {
		if !st.Running {
			continue
		}
		kb := int64(st.MemoryKB)
		out = append(out, rpc.DaemonMemoryPlugin{
			ID:  st.ID,
			PID: st.PID,
			KB:  kb,
		})
		sum += kb
	}
	return out, sum
}

// pluginSurfaceOpen 为本机桌面窗口建立 L3 设备画布会话：
// 创建临时 SHM（初始化头部后立即解除自身 mmap）→ 让插件 mmap 打开 → 立即 unlink 匿名化 →
// 回复 SurfaceOpenResult 并通过 SCM_RIGHTS 把匿名 SHM FD 发给窗口 → 监听连接断开后自动停流回收。
func (d *Daemon) pluginSurfaceOpen(ctx context.Context, raw json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
	if Edition == "headless" {
		return rpc.Errorf(rpc.CodeBadRequest, "device surface is not supported in headless mode")
	}
	var p struct {
		plugin.SurfaceOpenParams
		Desktop *rpc.DesktopIdentity `json:"desktop,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return rpc.Errorf(rpc.CodeBadRequest, "invalid plugin.surfaceOpen params")
	}
	if p.PluginID == "" || p.DeviceID == "" {
		return rpc.Errorf(rpc.CodeBadRequest, "pluginId and deviceId are required")
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return rpc.Errorf(rpc.CodeBadRequest, "plugin.surfaceOpen requires a local unix connection")
	}
	if p.Desktop != nil {
		if p.Desktop.ClientID == "" || p.Desktop.InstanceID != d.instanceID {
			return rpc.Errorf(rpc.CodeConflict, "daemon instance changed; reconnect before opening device surface")
		}
	}

	const slotCap = 36 << 20 // 36 MiB 单槽，覆盖原生 2K/4K 屏及折叠屏展开态
	shmDir := fmt.Sprintf("%s/run", d.cfg.Home)
	ring, shmPath, err := plugin.CreateSHMRingAt(shmDir, slotCap)
	if err != nil {
		return rpc.Errorf(rpc.CodeInternal, "create shm ring: %v", err)
	}
	// 立即取出底层 FD 副本供 SCM_RIGHTS 传递，随后解除 possed 自身 mmap，不占用守护进程内存预算。
	shmFile, err := os.OpenFile(shmPath, os.O_RDWR, 0)
	_ = ring.Close()
	if err != nil {
		_ = os.Remove(shmPath)
		return rpc.Errorf(rpc.CodeInternal, "open shm fd: %v", err)
	}
	defer func() {
		_ = os.Remove(shmPath)
		_ = shmFile.Close()
	}()

	openReq := p.SurfaceOpenParams
	openReq.SHMPath = shmPath
	var res plugin.SurfaceOpenResult
	openCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	err = d.plugins.Call(openCtx, p.PluginID, "surface.open", openReq, &res)
	cancel()
	// 无论成功或失败立刻 unlink，确保崩溃零磁盘残留；插件和窗口均凭打开的 FD 共享匿名 inode。
	_ = os.Remove(shmPath)
	if err != nil {
		return rpc.Errorf(rpc.CodeInternal, "%v", err)
	}

	d.plugins.SetSurfaceViewers(p.PluginID, 1)
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = d.plugins.Call(closeCtx, p.PluginID, "surface.close", map[string]string{"sessionId": res.SessionID}, nil)
		closeCancel()
		d.plugins.SetSurfaceViewers(p.PluginID, -1)
	}()

	rpc.WriteResult(conn, res)
	_ = conn.SetWriteDeadline(time.Time{})
	// 等待客户端完成 JSON 响应行读取并发送 1 字节就绪确认，避免客户端 bufio.Reader 预读吞掉 SCM_RIGHTS 控制消息。
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var readyAck [1]byte
	if _, err := conn.Read(readyAck[:]); err != nil {
		return nil
	}
	_ = conn.SetReadDeadline(time.Time{})
	if err := plugin.SendFD(uc, shmFile); err != nil {
		return nil
	}
	_ = shmFile.Close()

	// 保持流连接作为画布生命周期句柄：窗口关窗或切设备关闭连接时，立即触发 defer 停流停音。
	peerClosed := make(chan struct{})
	go func() {
		defer close(peerClosed)
		buf := make([]byte, 16)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	}()
	select {
	case <-ctx.Done():
	case <-peerClosed:
	}
	return nil
}

// cleanStalePluginTemp 在普通启动时清理上次异常退出遗留的暂存文件（忽略正常安装的目录）。
func cleanStalePluginTemp(home string) {
	if runEntries, err := os.ReadDir(fmt.Sprintf("%s/run", home)); err == nil {
		for _, de := range runEntries {
			if len(de.Name()) >= 10 && de.Name()[:10] == "posse-shm-" {
				_ = os.Remove(fmt.Sprintf("%s/run/%s", home, de.Name()))
			}
		}
	}
	entries, err := os.ReadDir(plugin.PluginsDir(home))
	if err != nil {
		return
	}
	for _, de := range entries {
		name := de.Name()
		if len(name) > 9 && (name[:9] == ".staging-" || (len(name) > 8 && name[:8] == ".backup-")) {
			_ = os.RemoveAll(fmt.Sprintf("%s/%s", plugin.PluginsDir(home), name))
		}
	}
}
