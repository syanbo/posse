package app

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/daemon"
	"posse/internal/desk"
	"posse/internal/deskclient"
	"posse/internal/errtext"
	"posse/internal/remote"
	"posse/internal/rpc"
	"posse/internal/tslink"
)

type deskViewerState int

const (
	deskViewerConnecting deskViewerState = iota
	deskViewerStreaming
	deskViewerNeedScreenPerm
	deskViewerBusy
	deskViewerLoopConfirm
	deskViewerTakenOver
	deskViewerError
	deskViewerClosed
)

type deskWatchWindowItem struct {
	ID    uint32 `json:"id"`
	Title string `json:"title"`
	App   string `json:"app"`
}

type deskWatchReady struct {
	Type           string `json:"type"`
	WatchID        string `json:"watchId"`
	Port           int    `json:"port"`
	Codec          string `json:"codec"`
	SecretB64      string `json:"secretB64"`
	NonceB64       string `json:"nonceB64"`
	TSHost         string `json:"tsHost,omitempty"`
	TSPort         int    `json:"tsPort,omitempty"`
	Relay          string `json:"relay,omitempty"`
	RelayTokenB64  string `json:"relayTokenB64,omitempty"`
	Nack           bool   `json:"nack"`
	Password       bool   `json:"password"`
	FPS            bool   `json:"fps"`
	Resolution     bool   `json:"resolution"`
	InputExt       bool   `json:"inputExt"`
	VirtualDisplay bool   `json:"virtualDisplay"`
	Cursor         bool   `json:"cursor"`
	Audio          bool   `json:"audio"`
	Clipboard      bool   `json:"clipboard"`
	Drop           bool   `json:"drop"`
	DragOut        bool   `json:"dragOut"`
}

type deskWatchStreamEvent struct {
	Type        string                `json:"type"`
	State       string                `json:"state,omitempty"`
	Reason      string                `json:"reason,omitempty"`
	Current     uint32                `json:"current,omitempty"`
	Displays    []desk.Display        `json:"displays,omitempty"`
	Window      *desk.Window          `json:"window,omitempty"`
	Gone        bool                  `json:"gone,omitempty"`
	MIME        string                `json:"mime,omitempty"`
	DataB64     string                `json:"dataB64,omitempty"`
	Hash        string                `json:"hash,omitempty"`
	Token       string                `json:"token,omitempty"`
	ChangeCount int64                 `json:"changeCount,omitempty"`
	Items       []desk.DragSourceItem `json:"items,omitempty"`
}

const (
	deskUnlockGateWait   = 3 * time.Second
	deskUnlockSaveWindow = 15 * time.Second
)

// deskPendingPasswordSave 记录勾了「记住密码」但尚未确认解开的待保存密码：
// 仅在远端 Mac 报告 password_typed 且 15 秒内收到 unlocked 时才写入系统钥匙串，防止输错或本机 Touch ID 解锁误存。
type deskPendingPasswordSave struct {
	key       string
	password  string
	sentAt    time.Time
	waitTyped bool
}

func deskShouldSaveOnUnlock(p *deskPendingPasswordSave, now time.Time) bool {
	return p != nil && !p.waitTyped && now.Sub(p.sentAt) <= deskUnlockSaveWindow
}

func deskPasswordKeychainService() string {
	if appName() == "Posse Dev" {
		return "com.dengbo.posse.dev.desk-password"
	}
	return "com.dengbo.posse.desk-password"
}

// deskViewerWindow 管理一个独立的 Mac-to-Mac 远程桌面观看窗口。
// 窗口持有独立的 Concurrent DesktopIdentity 与 remote.Connections.HoldActive，
// 主窗口切回本机或其他主机时远程桌面会话不受影响。
type deskViewerWindow struct {
	owner          *app
	host           remote.Host
	udpHost        string
	win            *mygo.Window
	sysMenu        sysMenu
	rev            *ui.Signal[uint64]
	statsRev       *ui.Signal[uint64]
	noticeRev      *ui.Signal[uint64]
	unlockOpenSig  *ui.Signal[bool]
	pwdSig         *ui.Signal[string]
	rememberSig    *ui.Signal[bool]
	pwStore        deskclient.PasswordStore
	nowFn          func() time.Time
	sendPasswordFn func(string)
	windowKey      atomic.Bool
	hiddenBySS     bool
	closing        atomic.Bool
	closed         atomic.Bool
	holdRelease    func()

	mu                 sync.Mutex
	state              deskViewerState
	errText            string
	busyText           string
	noticeText         string
	noticeLocalAccess  bool
	noticeRemoteDropID string
	noticeLocalPath    string
	remoteLocked       bool
	remoteNoAccess     bool
	remoteInstanceID   string
	passwordSaved      bool
	unlockBusyUntil    time.Time
	unlockGateTimer    *time.Timer
	pendingSave        *deskPendingPasswordSave
	watchID            string
	clientID           string
	remoteIdent        rpc.DesktopIdentity
	cli                *client.Client
	streamConn         net.Conn
	streamWriteMu      sync.Mutex
	ctx                context.Context
	cancel             context.CancelFunc
	loopDone           chan struct{}
	udpSess            *deskclient.Session
	decoder            *deskclient.VideoDecoder
	audioPlayer        *deskclient.AudioPlayer
	nativeView         *deskclient.NativeView
	cbSync             *desk.ClipboardSyncer
	clipboardOn        atomic.Bool
	audioMuted         atomic.Bool
	stats              deskclient.ClientStats
	displays           []desk.Display
	activeDisplay      uint32
	activeWindow       *desk.Window
	windowList         []deskWatchWindowItem
	windowLoading      bool
	pinnedFPS          uint32
	pinnedRes          uint32
	capPassword        bool
	capVirtual         bool
	capFPS             bool
	capRes             bool
	capCursor          bool
	capAudio           bool
	capClipboard       bool
	capDrop            bool
	capDragOut         bool
	dropHoverCount     int
	dropBusy           bool
	dropCount          int
	dropPercent        int
	dropCongestion     desk.CongestionLevel
	dropCancel         context.CancelFunc
	pullBusy           bool
	pullBatchID        uint64
	pullCount          int
	pullPercent        int
	pullCongestion     desk.CongestionLevel
	pullLastPath       string
	passthrough        bool
	sessionGen         uint64
}

// openRemoteDesktop 打开或聚焦指定远程 Mac 的独立远程桌面观看窗口。
// 若主机已连接则直接复用并 HoldActive 现有隧道；若尚未连接则直接弹窗并在后台独立 SSH 建连，不切换主窗口。
func (a *app) openRemoteDesktop(h remote.Host) {
	owner := a.windowOwner()
	for _, dw := range owner.deskViewers {
		if dw != nil && !dw.closing.Load() && dw.host.ID == h.ID {
			if dw.win != nil {
				dw.win.Show()
				dw.win.Focus()
			}
			return
		}
	}

	var cli *client.Client
	sess, release := owner.hosts.holdActive(h.ID)
	if sess != nil {
		info := sess.CurrentInfo()
		if (info.Platform != "" && info.Platform != "darwin") || (len(info.Features) > 0 && !slices.Contains(info.Features, "desk.v1")) {
			release()
			a.err = appL().DeskViewerUnsupportedPlatform()
			return
		}
		cli = &client.Client{
			Home:     info.Home,
			UserHome: info.UserHome,
			Platform: info.Platform,
			Socket:   sess.Socket,
			Remote:   true,
		}
	}

	userHome, _ := os.UserHomeDir()
	udpHost := resolveRemoteUDPHost(h, userHome)
	owner.openDeskViewerWithClient(h, cli, udpHost, release)
}

func (a *app) openDeskViewerWithClient(h remote.Host, cli *client.Client, udpHost string, holdRelease func()) *deskViewerWindow {
	owner := a.windowOwner()
	dw := &deskViewerWindow{
		owner:         owner,
		host:          h,
		udpHost:       udpHost,
		rev:           ui.NewSignal(uint64(0)),
		statsRev:      ui.NewSignal(uint64(0)),
		noticeRev:     ui.NewSignal(uint64(0)),
		unlockOpenSig: ui.NewSignal(false),
		pwdSig:        ui.NewSignal(""),
		rememberSig:   ui.NewSignal(false),
		pwStore:       deskclient.DefaultPasswordStore(deskPasswordKeychainService()),
		holdRelease:   holdRelease,
		state:         deskViewerConnecting,
		cli:           cli,
	}
	dw.clipboardOn.Store(true)
	owner.deskViewers = append(owner.deskViewers, dw)

	if owner.win != nil {
		title := appL().DeskViewerTitle(cmp.Or(h.Name, h.Target, h.ID))
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:                title,
			Width:                1280,
			Height:               800,
			MinWidth:             640,
			MinHeight:            400,
			Hidden:               true,
			StateKey:             "desk-viewer-" + h.ID,
			TitleBarStyle:        mygo.TitleBarHidden,
			TrafficLightPosition: &mygo.Point{X: trafficLightX, Y: 13},
			Content:              ui.View(func() { owner.deskViewerView(dw) }),
		})
		dw.win = win
		win.OnShow(func() { win.Invalidate() })
		win.OnRestore(func() { win.Invalidate() })
		win.OnFocus(func() {
			dw.windowKey.Store(true)
			dw.mu.Lock()
			nv := dw.nativeView
			dw.mu.Unlock()
			if nv != nil {
				nv.SetWindowKey(true)
			}
		})
		win.OnBlur(func() {
			dw.windowKey.Store(false)
			dw.mu.Lock()
			nv := dw.nativeView
			dw.mu.Unlock()
			if nv != nil {
				nv.SetWindowKey(false)
			}
		})
		win.OnClosed(func() {
			dw.closing.Store(true)
			dw.close(false)
		})
		if !owner.screenSaverBlocking() {
			dw.hiddenBySS = false
			dw.windowKey.Store(true)
			win.Show()
			win.Focus()
		} else {
			dw.hiddenBySS = true
		}
	}

	dw.start(false)
	return dw
}

func (a *app) closeAllDeskViewers() {
	owner := a.windowOwner()
	for _, dw := range slices.Clone(owner.deskViewers) {
		if dw != nil {
			dw.close(true)
		}
	}
}

func (dw *deskViewerWindow) invalidate() {
	if dw == nil || dw.owner == nil || dw.win == nil || dw.closing.Load() {
		return
	}
	dw.owner.runOnMainQuiet(func() {
		if dw.closing.Load() {
			return
		}
		if dw.rev != nil {
			dw.rev.Set(dw.rev.Peek() + 1)
		}
		dw.win.Invalidate()
	})
}

// invalidateStats 仅刷新顶栏 RTT/FPS 徽章信号并重绘当前观看窗，不触发主窗口 markDirty 也不重建顶栏按钮。
func (dw *deskViewerWindow) invalidateStats() {
	if dw == nil || dw.owner == nil || dw.win == nil || dw.closing.Load() {
		return
	}
	dw.owner.runOnMainQuiet(func() {
		if dw.closing.Load() {
			return
		}
		if dw.statsRev != nil {
			dw.statsRev.Set(dw.statsRev.Peek() + 1)
		}
		dw.win.Invalidate()
	})
}

// invalidateNotice 仅刷新浮层提示 Toast 信号，不挤压视频区也不重建顶栏按钮。
func (dw *deskViewerWindow) invalidateNotice() {
	if dw == nil || dw.owner == nil || dw.win == nil || dw.closing.Load() {
		return
	}
	dw.owner.runOnMainQuiet(func() {
		if dw.closing.Load() {
			return
		}
		if dw.noticeRev != nil {
			dw.noticeRev.Set(dw.noticeRev.Peek() + 1)
		}
		dw.win.Invalidate()
	})
}

func (dw *deskViewerWindow) start(force bool) {
	dw.startWithOptions(force, false)
}

func (dw *deskViewerWindow) startWithOptions(force, allowLoop bool) {
	prevDone := dw.stopStreamOnly()

	dw.mu.Lock()
	dw.sessionGen++
	gen := dw.sessionGen
	dw.state = deskViewerConnecting
	dw.errText = ""
	dw.busyText = ""
	dw.noticeText = ""
	dw.clearNoticeActionsLocked()
	dw.remoteNoAccess = false
	dw.pendingSave = nil
	dw.clearUnlockGateLocked()
	dw.watchID = ""
	dw.activeWindow = nil
	ctx, cancel := context.WithCancel(dw.owner.windowContext())
	done := make(chan struct{})
	dw.ctx = ctx
	dw.cancel = cancel
	dw.loopDone = done
	cli := dw.cli
	dw.mu.Unlock()
	dw.invalidate()

	go func() {
		defer close(done)
		// SF-3：重连时等待上一代 connectLoop 彻底关闭旧 UDP 与 VideoDecoder，避免双解码器争用同一 DisplayLayer
		if prevDone != nil {
			<-prevDone
		}
		if ctx.Err() != nil {
			return
		}
		dw.connectLoop(ctx, gen, cli, force, allowLoop)
	}()
}

func (dw *deskViewerWindow) connectLoop(ctx context.Context, gen uint64, baseCli *client.Client, force, allowLoop bool) {
	var ownSess *remote.Session
	var tempRelease func()
	defer func() {
		if tempRelease != nil {
			tempRelease()
		}
		if ownSess != nil {
			ownSess.Close()
		}
	}()

	// 若主窗口尚未连上该主机（或原隧道已断），在后台为远程桌面独立建连 SSH，完全不切走也不影响主窗口工作区。
	if baseCli == nil || !baseCli.Up() {
		if dw.owner != nil && dw.owner.hosts != nil {
			if s, rel := dw.owner.hosts.holdActive(dw.host.ID); s != nil {
				tempRelease = rel
				sInfo := s.CurrentInfo()
				baseCli = &client.Client{
					Home:     sInfo.Home,
					UserHome: sInfo.UserHome,
					Platform: sInfo.Platform,
					Socket:   s.Socket,
					Remote:   true,
				}
			}
		}
	}
	if baseCli == nil || !baseCli.Up() {
		opts := remote.Options{
			Start:     true,
			LocalHome: dw.owner.home,
			Required:  slices.Clone(rpc.RemoteCapabilities),
		}
		if dw.owner != nil && dw.owner.views != nil && dw.owner.views.local != nil {
			local := dw.owner.views.local
			opts.Prompt = func(pctx context.Context, p remote.Prompt) (string, error) {
				return local.sshAuth.ask(pctx, cmp.Or(dw.host.Name, dw.host.Target), p, func() {
					dw.stopStreamOnly()
				})
			}
		}
		s, err := remote.Connect(ctx, dw.host, opts)
		if err != nil {
			dw.setError(gen, err)
			return
		}
		ownSess = s
		sInfo := s.CurrentInfo()
		baseCli = &client.Client{
			Home:     sInfo.Home,
			UserHome: sInfo.UserHome,
			Platform: sInfo.Platform,
			Socket:   s.Socket,
			Remote:   true,
		}
	}

	// 1. 为远程桌面窗口申请独立 Concurrent 桌面租约，防止受主窗口切主机影响
	var idBytes [8]byte
	_, _ = rand.Read(idBytes[:])
	clientID := "desk-viewer-" + hex.EncodeToString(idBytes[:])

	cli := &client.Client{
		Home:     baseCli.Home,
		UserHome: baseCli.UserHome,
		Platform: baseCli.Platform,
		Socket:   baseCli.Socket,
		Remote:   baseCli.Remote,
	}

	var info rpc.RemoteInfo
	if err := cli.Call(ctx, "daemon.info", nil, &info); err != nil {
		dw.setError(gen, err)
		return
	}
	if (info.Platform != "" && info.Platform != "darwin") || !slices.Contains(info.Features, "desk.v1") {
		dw.setError(gen, errors.New(appL().DeskViewerUnsupportedPlatform()))
		return
	}
	var taken rpc.DesktopState
	takeReq := rpc.DesktopRequest{
		InstanceID: info.InstanceID,
		ClientID:   clientID,
		Label:      windowClientLabel() + " (Desktop)",
		Concurrent: true,
	}
	if err := cli.Call(ctx, "desktop.take", takeReq, &taken); err != nil {
		dw.setError(gen, err)
		return
	}
	ident := taken.Identity(clientID)
	cli.Desktop = &ident

	dw.mu.Lock()
	if dw.sessionGen != gen || ctx.Err() != nil {
		dw.mu.Unlock()
		releaseDesktopIdentity(cli, ident)
		return
	}
	dw.clientID = clientID
	dw.remoteIdent = ident
	dw.remoteInstanceID = info.InstanceID
	dw.cli = cli
	pwKey := dw.passwordKeyLocked()
	store := dw.passwordStore()
	dw.mu.Unlock()

	// 在后台连接协程里预查钥匙串属性（仅查属性不读密文、不弹授权窗），确保首个 locked 事件到达前已知是否可一键解锁
	if pwKey != "" {
		hasSaved := store.Has(pwKey)
		dw.mu.Lock()
		if dw.sessionGen == gen {
			dw.passwordSaved = hasSaved
		}
		dw.mu.Unlock()
	}

	defer releaseDesktopIdentity(cli, ident)

	// 独立心跳保活（5s，daemon 租约 15s 超时）
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		tk := time.NewTicker(5 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				hctx, hcancel := context.WithTimeout(ctx, 4*time.Second)
				_ = cli.Call(hctx, "desktop.heartbeat", rpc.DesktopRequest{
					InstanceID: ident.InstanceID,
					ClientID:   ident.ClientID,
					Epoch:      ident.Epoch,
					Concurrent: true,
				}, nil)
				hcancel()
			}
		}
	}()
	defer func() { <-hbDone }()

	// 2. 在主线程创建承载 AVSampleBufferDisplayLayer 的原生视图
	nv, winNum, err := dw.ensureNativeView()
	if err != nil {
		dw.setError(gen, err)
		return
	}

	// 3. 发起 desk.watch.open 流式 RPC
	reqW, reqH := 1920, 1080
	if dw.win != nil {
		if w, h := dw.win.ContentSize(); w >= 640 && h >= 400 {
			reqW, reqH = w*2, h*2 // Retina 2x 逻辑转像素预算
		}
	}
	loopback := isLoopbackHost(dw.udpHost)
	localInstanceID := ""
	localSock := ""
	if dw.owner != nil && dw.owner.home != "" {
		localSock = daemon.SocketPath(dw.owner.home)
		lctx, lcancel := context.WithTimeout(ctx, 500*time.Millisecond)
		var localInfo rpc.RemoteInfo
		if err := rpc.Call(lctx, localSock, "daemon.info", nil, &localInfo); err == nil {
			localInstanceID = localInfo.InstanceID
			if info.InstanceID != "" && localInstanceID == info.InstanceID {
				loopback = true
			}
		}
		lcancel()
	}
	params := map[string]any{
		"device":      windowClientLabel(),
		"width":       reqW,
		"height":      reqH,
		"codecs":      []string{"hevc", "h264"},
		"force":       force,
		"autoVirtual": true,
		"hideCursor":  true,
		"audio":       true,
		"clipboard":   !loopback,
		"dragOut":     !loopback,
	}
	if localInstanceID != "" {
		params["callerInstanceId"] = localInstanceID
	}
	if allowLoop {
		params["allowLoop"] = true
	}
	if loopback && winNum > 0 {
		params["excludeWindows"] = []uint32{winNum}
	}

	var ready deskWatchReady
	var conn net.Conn
	var br *bufio.Reader
	for {
		var openErr error
		conn, br, openErr = cli.Open(ctx, "desk.watch.open", params, &ready)
		if openErr == nil {
			break
		}
		var rerr *rpc.Error
		if errors.As(openErr, &rerr) {
			if rerr.Code == rpc.CodeBusy {
				dw.mu.Lock()
				if dw.sessionGen == gen {
					dw.state = deskViewerBusy
					dw.busyText = rerr.Message
				}
				dw.mu.Unlock()
				dw.invalidate()
				return
			}
			if rerr.Code == "desk_loop" {
				// NH-4：检测到双向桌面反向环回，弹窗卡片等待用户显式二次确认（allowLoop=true）。
				dw.mu.Lock()
				if dw.sessionGen == gen {
					dw.state = deskViewerLoopConfirm
				}
				dw.mu.Unlock()
				dw.invalidate()
				return
			}
			if rerr.Code == "permission_screen" {
				// 方案 C：进入远端录屏权限引导卡，并保持 SSH 与 cli 在线支持一键唤起远端系统设置，
				// 每 3 秒静默复检，对方勾选并重开 Posse 后自动接通画面。
				dw.mu.Lock()
				changed := dw.sessionGen == gen && dw.state != deskViewerNeedScreenPerm
				if dw.sessionGen == gen {
					dw.state = deskViewerNeedScreenPerm
				}
				dw.mu.Unlock()
				if changed {
					dw.invalidate()
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(3 * time.Second):
					continue
				}
			}
		}
		// 若此前正处于等待远端授权重开 Posse.app 期间且连接断开，自动触发一轮无感重连
		dw.mu.Lock()
		wasWaitingPerm := dw.sessionGen == gen && dw.state == deskViewerNeedScreenPerm
		dw.mu.Unlock()
		if wasWaitingPerm && ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
				dw.start(false)
				return
			}
		}
		dw.setError(gen, openErr)
		return
	}

	dw.mu.Lock()
	if dw.sessionGen != gen || ctx.Err() != nil {
		dw.mu.Unlock()
		_ = conn.Close()
		return
	}
	dw.streamConn = conn
	dw.watchID = ready.WatchID
	dw.capPassword = ready.Password
	dw.capVirtual = ready.VirtualDisplay
	dw.capFPS = ready.FPS
	dw.capRes = ready.Resolution
	dw.capCursor = ready.Cursor
	dw.capAudio = ready.Audio
	dw.capClipboard = ready.Clipboard
	dw.capDrop = ready.Drop
	dw.capDragOut = ready.DragOut
	dw.mu.Unlock()

	// NH-4：向本机 daemon 登记当前正在主动观看的目标节点标识，供远端反向发起 desk.watch.open 时检测环回；退出时对称注销。
	if localSock != "" {
		watchKeys := make([]string, 0, 2)
		if fp := strings.ToLower(strings.TrimSpace(dw.host.PeerFingerprint)); fp != "" {
			watchKeys = append(watchKeys, fp)
		}
		if info.InstanceID != "" {
			watchKeys = append(watchKeys, info.InstanceID)
		}
		setOutgoing := func(active bool) {
			for _, key := range watchKeys {
				octx, ocancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				_ = rpc.Call(octx, localSock, "desk.outgoingWatch.set", map[string]any{
					"peerKey": key,
					"active":  active,
				}, nil)
				ocancel()
			}
		}
		if len(watchKeys) > 0 {
			setOutgoing(true)
			defer setOutgoing(false)
		}
	}

	secret, err := base64.StdEncoding.DecodeString(ready.SecretB64)
	if err != nil {
		_ = conn.Close()
		dw.setError(gen, err)
		return
	}
	nonce, err := base64.StdEncoding.DecodeString(ready.NonceB64)
	if err != nil {
		_ = conn.Close()
		dw.setError(gen, err)
		return
	}
	var relayToken []byte
	if ready.RelayTokenB64 != "" {
		relayToken, _ = base64.StdEncoding.DecodeString(ready.RelayTokenB64)
	}

	// 4. 创建硬件 VideoToolbox 解码器并启动加密 UDP 会话
	// SF-3：使用 atomic.Pointer 供 VideoToolbox 回调线程无竞态访问 udpSess。
	var udpPtr atomic.Pointer[deskclient.Session]
	dec, err := deskclient.NewVideoDecoder(
		nv.DisplayLayer(),
		func(ltr uint64) {
			if s := udpPtr.Load(); s != nil {
				s.ConfirmDecodedLTR(ltr)
			}
		},
		func(w, h int) {
			nv.SetVideoSize(w, h)
		},
		func() {
			if s := udpPtr.Load(); s != nil {
				s.RequestKeyframe()
			}
		},
	)
	if err != nil {
		_ = conn.Close()
		dw.setError(gen, err)
		return
	}

	var audioPlayer *deskclient.AudioPlayer
	if ready.Audio {
		if ap, aerr := deskclient.NewAudioPlayer(); aerr == nil {
			ap.SetMuted(dw.audioMuted.Load())
			audioPlayer = ap
		}
	}

	// 系统 Tailscale 与 Posse 内置 tslink（direct.ts.udp 代理桥）均通过 TSHost/TSPort 与主 UDP 竞速（SF-2A-F1）。
	tsHost, tsPort := ready.TSHost, ready.TSPort
	if tsHost == "" && ready.Port > 0 && tslink.IsTailscaleIPString(dw.udpHost) {
		tsHost, tsPort = dw.udpHost, ready.Port
	}
	var tsListen func(network, address string) (net.PacketConn, error)
	if tsHost != "" && tsPort > 0 && dw.owner != nil && dw.owner.home != "" {
		tsTarget := net.JoinHostPort(tsHost, strconv.Itoa(tsPort))
		localHome := dw.owner.home
		tsListen = func(network, address string) (net.PacketConn, error) {
			dialCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if pc, err := remote.OpenLocalTSPacketConn(dialCtx, localHome, tsTarget); err == nil {
				return pc, nil
			}
			return net.ListenPacket(network, address)
		}
	}
	udpCfg := deskclient.Config{
		Host:       dw.udpHost,
		Port:       ready.Port,
		TSHost:     tsHost,
		TSPort:     tsPort,
		TSListen:   tsListen,
		Relay:      ready.Relay,
		RelayToken: relayToken,
		Secret:     secret,
		Nonce:      nonce,
		OnFrame: func(f deskclient.AssembledFrame) {
			_ = dec.Decode(f)
		},
		OnStats: func(st deskclient.ClientStats) {
			dw.mu.Lock()
			if dw.sessionGen == gen {
				dw.stats = st
			}
			dw.mu.Unlock()
			dw.invalidateStats()
		},
	}
	if audioPlayer != nil {
		udpCfg.OnAudio = audioPlayer.FeedPacket
	}
	// 在启动 UDP 接收与解码前即先登记 decoder/audioPlayer，确保并发 close() 必定按顺序先停解码器再释放 NativeView。
	dw.mu.Lock()
	if dw.closing.Load() || dw.sessionGen != gen || ctx.Err() != nil {
		dw.mu.Unlock()
		if audioPlayer != nil {
			audioPlayer.Close()
		}
		dec.Close()
		_ = conn.Close()
		return
	}
	dw.decoder = dec
	dw.audioPlayer = audioPlayer
	dw.mu.Unlock()
	if ready.Cursor {
		udpCfg.OnCursor = func(shape desk.CursorShape) {
			if dw.owner != nil && dw.win != nil && !dw.closing.Load() {
				dw.owner.runOnMainQuiet(func() {
					if !dw.closing.Load() {
						nv.SetRemoteCursor(shape)
					}
				})
			}
		}
	}
	if ready.Relay != "" {
		watchID := ready.WatchID
		udpCfg.OnPunch = func(pctx context.Context, publicAddr string) (string, error) {
			var resp struct {
				Addr string `json:"addr"`
			}
			if err := cli.Call(pctx, "desk.watch.punch", map[string]any{
				"watchId": watchID,
				"addr":    publicAddr,
			}, &resp); err != nil {
				return "", err
			}
			return resp.Addr, nil
		}
	}
	udpSess, err := deskclient.Start(ctx, udpCfg)
	if err != nil {
		dw.mu.Lock()
		if dw.decoder == dec {
			dw.decoder = nil
		}
		if dw.audioPlayer == audioPlayer {
			dw.audioPlayer = nil
		}
		dw.mu.Unlock()
		if audioPlayer != nil {
			audioPlayer.Close()
		}
		dec.Close()
		_ = conn.Close()
		dw.setError(gen, err)
		return
	}
	udpPtr.Store(udpSess)

	// 先于 SyncInitial 将 udpSess 纳入 dw 管理，避免关窗竞态漏关 UDP 接收协程。
	dw.mu.Lock()
	if dw.closing.Load() || dw.sessionGen != gen || ctx.Err() != nil {
		if dw.decoder == dec {
			dw.decoder = nil
		}
		if dw.audioPlayer == audioPlayer {
			dw.audioPlayer = nil
		}
		dw.mu.Unlock()
		if audioPlayer != nil {
			audioPlayer.Close()
		}
		udpSess.Close()
		dec.Close()
		_ = conn.Close()
		return
	}
	dw.udpSess = udpSess
	dw.mu.Unlock()

	var cbSync *desk.ClipboardSyncer
	if ready.Clipboard {
		cbSync = desk.NewClipboardSyncer(nil)
		cbSync.SyncInitial()
	}

	dw.mu.Lock()
	if dw.closing.Load() || dw.sessionGen != gen || ctx.Err() != nil {
		if dw.udpSess == udpSess {
			dw.udpSess = nil
		}
		if dw.decoder == dec {
			dw.decoder = nil
		}
		if dw.audioPlayer == audioPlayer {
			dw.audioPlayer = nil
		}
		dw.mu.Unlock()
		if audioPlayer != nil {
			audioPlayer.Close()
		}
		udpSess.Close()
		dec.Close()
		_ = conn.Close()
		return
	}
	dw.cbSync = cbSync
	dw.state = deskViewerStreaming
	dw.mu.Unlock()
	dw.invalidate()
	dw.fetchWindows()

	cbDone := make(chan struct{})
	if cbSync != nil {
		go func() {
			defer close(cbDone)
			tk := time.NewTicker(350 * time.Millisecond)
			defer tk.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tk.C:
					if !dw.clipboardOn.Load() {
						continue
					}
					item, ok := cbSync.Poll()
					if !ok {
						continue
					}
					payload, err := json.Marshal(struct {
						Type    string `json:"type"`
						MIME    string `json:"mime"`
						DataB64 string `json:"dataB64"`
						Hash    string `json:"hash,omitempty"`
					}{
						Type:    "clipboard",
						MIME:    item.MIME,
						DataB64: base64.StdEncoding.EncodeToString(item.Data),
						Hash:    item.Hash,
					})
					if err != nil {
						continue
					}
					payload = append(payload, '\n')
					dw.streamWriteMu.Lock()
					_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
					_, werr := conn.Write(payload)
					dw.streamWriteMu.Unlock()
					if werr != nil {
						return
					}
				}
			}
		}()
	} else {
		close(cbDone)
	}

	defer func() {
		udpSess.Close()
		if audioPlayer != nil {
			audioPlayer.Close()
		}
		dec.Close()
		_ = conn.Close()
		<-cbDone
		dw.mu.Lock()
		if dw.udpSess == udpSess {
			dw.udpSess = nil
		}
		if dw.audioPlayer == audioPlayer {
			dw.audioPlayer = nil
		}
		if dw.decoder == dec {
			dw.decoder = nil
		}
		if dw.cbSync == cbSync {
			dw.cbSync = nil
		}
		if dw.streamConn == conn {
			dw.streamConn = nil
		}
		dw.mu.Unlock()
	}()

	// 5. 持续消费控制流推送的 state / displays / end 事件
	dw.readStreamEvents(ctx, gen, br)
}

const deskWatchMaxStreamLine = 8 << 20

func (dw *deskViewerWindow) readStreamEvents(ctx context.Context, gen uint64, br *bufio.Reader) {
	for {
		// MF-4：与服务端 deskWatchOpen 对称限制单行上限 8 MiB，防止远端异常不换行字节流引发本地 OOM。
		line, err := rpc.ReadBoundedLine(br, deskWatchMaxStreamLine)
		if err != nil {
			if ctx.Err() == nil {
				dw.mu.Lock()
				if dw.sessionGen == gen && dw.state == deskViewerStreaming {
					dw.state = deskViewerClosed
				}
				dw.mu.Unlock()
				dw.invalidate()
			}
			return
		}
		var ev deskWatchStreamEvent
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		dw.mu.Lock()
		if dw.sessionGen != gen {
			dw.mu.Unlock()
			return
		}
		switch ev.Type {
		case "state":
			switch ev.State {
			case "no_accessibility":
				dw.remoteNoAccess = true
			case "accessibility":
				dw.remoteNoAccess = false
			case "locked", "unlocked", "password_typed":
				dw.mu.Unlock()
				dw.handleRemoteLockState(ev.State)
				continue
			}
		case "displays":
			dw.displays = slices.Clone(ev.Displays)
			if ev.Current != 0 {
				dw.activeDisplay = ev.Current
			}
			if ev.Gone {
				dw.activeWindow = nil
			} else {
				dw.activeWindow = ev.Window
			}
		case "clipboard":
			cb := dw.cbSync
			dw.mu.Unlock()
			if cb != nil && dw.clipboardOn.Load() && ev.DataB64 != "" {
				if data, derr := base64.StdEncoding.DecodeString(ev.DataB64); derr == nil && desk.ValidateClipboardItem(ev.MIME, data) {
					cb.ApplyRemote(desk.ClipboardItem{
						MIME: ev.MIME,
						Data: data,
						Hash: ev.Hash,
					})
				}
			}
			continue
		case "drag_source":
			nv := dw.nativeView
			dw.mu.Unlock()
			if nv != nil && ev.Token != "" && len(ev.Items) > 0 {
				nv.SetRemoteDragOffer(&desk.DragSourceOffer{
					Token:       ev.Token,
					ChangeCount: ev.ChangeCount,
					Items:       ev.Items,
				})
			}
			continue
		case "drag_source_clear":
			nv := dw.nativeView
			dw.mu.Unlock()
			if nv != nil {
				nv.SetRemoteDragOffer(nil)
			}
			continue
		case "end":
			if ev.Reason == "taken_over" {
				dw.state = deskViewerTakenOver
			} else if ev.Reason != "" && ev.Reason != "closed" {
				dw.state = deskViewerError
				dw.errText = ev.Reason
			} else {
				dw.state = deskViewerClosed
			}
			dw.mu.Unlock()
			dw.invalidate()
			return
		}
		dw.mu.Unlock()
		dw.invalidate()
	}
}

func (dw *deskViewerWindow) ensureNativeView() (*deskclient.NativeView, uint32, error) {
	dw.mu.Lock()
	existing := dw.nativeView
	dw.mu.Unlock()
	if existing != nil {
		var winNum uint32
		if dw.win != nil {
			winNum = dw.win.NativeWindowID()
		}
		return existing, winNum, nil
	}

	type res struct {
		nv  *deskclient.NativeView
		err error
	}
	ch := make(chan res, 1)
	create := func() {
		nv, err := deskclient.NewNativeView(deskclient.NativeViewHandlers{
			OnMove: func(x, y uint16) {
				if s := dw.currentUDP(); s != nil {
					s.SendMove(x, y)
				}
			},
			OnButton: func(down bool, button, clicks byte, x, y uint16) {
				if s := dw.currentUDP(); s != nil {
					s.SendButton(down, button, clicks, x, y)
				}
			},
			OnScroll: func(dx, dy int16) {
				if s := dw.currentUDP(); s != nil {
					s.SendScroll(dx, dy)
				}
			},
			OnKey: func(down bool, hid uint16, mods byte) {
				if s := dw.currentUDP(); s != nil {
					s.SendKey(down, hid, mods)
				}
			},
			OnMagnify: func(phase byte, x, y uint16, delta int16) {
				if s := dw.currentUDP(); s != nil {
					s.SendMagnify(phase, x, y, delta)
				}
			},
			OnEscapeTap: func() {
				dw.mu.Lock()
				dw.passthrough = false
				dw.mu.Unlock()
				dw.invalidate()
			},
			OnDragState: func(active bool, count int, _, _ uint16) {
				dw.handleDragHover(active, count)
			},
			OnFileDrop: func(paths []string, x, y uint16) {
				dw.handleFileDrop(paths, x, y)
			},
			OnDragOutProbe: func() {
				dw.sendDragOutProbe()
			},
			OnDragOutStart: func(offer desk.DragSourceOffer, lastX, lastY uint16) {
				dw.handleDragOutStart(offer, lastX, lastY)
			},
			OnDragOutPull: func(ctx context.Context, req deskclient.DragOutPullRequest) error {
				return dw.handleDragOutPull(ctx, req)
			},
			OnDragOutResult: func(batchID uint64, succeeded, total int, firstErr error) {
				dw.handleDragOutResult(batchID, succeeded, total, firstErr)
			},
		})
		ch <- res{nv: nv, err: err}
	}
	if dw.win != nil {
		dw.owner.runOnMainQuiet(create)
	} else {
		create()
	}
	r := <-ch
	if r.err != nil {
		return nil, 0, r.err
	}
	r.nv.SetWindowKey(dw.windowKey.Load())
	// 在 dw.mu 锁内复查 closing，防止 close() 在无锁窗口切入导致新创建的 NativeView 及本地事件监听永久泄漏。
	dw.mu.Lock()
	if dw.closing.Load() {
		dw.mu.Unlock()
		cleanup := func() { r.nv.Close() }
		if dw.win != nil {
			dw.owner.runOnMainQuiet(cleanup)
		} else {
			cleanup()
		}
		return nil, 0, context.Canceled
	}
	dw.nativeView = r.nv
	dw.mu.Unlock()
	dw.invalidate()
	var winNum uint32
	if dw.win != nil {
		winNum = dw.win.NativeWindowID()
	}
	return r.nv, winNum, nil
}

func (dw *deskViewerWindow) currentUDP() *deskclient.Session {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	return dw.udpSess
}

func (dw *deskViewerWindow) setError(gen uint64, err error) {
	dw.mu.Lock()
	if dw.sessionGen == gen {
		dw.state = deskViewerError
		dw.errText = errtext.Text(err)
	}
	dw.mu.Unlock()
	dw.invalidate()
}

func (dw *deskViewerWindow) stopStreamOnly() chan struct{} {
	dw.mu.Lock()
	cancel := dw.cancel
	dropCancel := dw.dropCancel
	nv := dw.nativeView
	conn := dw.streamConn
	done := dw.loopDone
	dw.cancel = nil
	dw.dropCancel = nil
	dw.dropBusy = false
	dw.dropHoverCount = 0
	dw.pullBusy = false
	dw.pullBatchID = 0
	dw.pullPercent = 0
	dw.pullCongestion = desk.CongestionNone
	dw.pullLastPath = ""
	dw.streamConn = nil
	dw.loopDone = nil
	dw.mu.Unlock()
	if nv != nil {
		nv.SetRemoteDragOffer(nil)
		nv.CancelDragOut()
	}
	if dropCancel != nil {
		dropCancel()
	}
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
	return done
}

// close 由主线程（OnClosed / App.OnQuit / 主窗关闭）调用，按严格顺序同步释放直通热键、解码器、NativeView 与窗口（MF-5）。
// 使用 atomic.Bool 而非 sync.Once：dw.win.Close() 会同步触发 win.OnClosed 重入 dw.close(false)，
// 使用 CAS 可确保重入立即返回而绝不死锁主线程。
func (dw *deskViewerWindow) close(closeWin bool) {
	if !dw.closed.CompareAndSwap(false, true) {
		return
	}
	dw.closing.Store(true)
	dw.stopStreamOnly()

	dw.mu.Lock()
	udp := dw.udpSess
	dec := dw.decoder
	ap := dw.audioPlayer
	nv := dw.nativeView
	dw.udpSess = nil
	dw.decoder = nil
	dw.audioPlayer = nil
	dw.cbSync = nil
	dw.nativeView = nil
	dw.pendingSave = nil
	dw.clearUnlockGateLocked()
	dw.mu.Unlock()
	if dw.pwdSig != nil {
		dw.pwdSig.Set("")
	}
	if dw.unlockOpenSig != nil {
		dw.unlockOpenSig.Set(false)
	}

	if nv != nil {
		// 先同步停掉 CGEventTap，防止 OnQuit 期间异步调度被跳过导致全局热键残留
		nv.SetPassthrough(false)
	}
	if udp != nil {
		udp.Close()
	}
	if ap != nil {
		ap.Close()
	}
	if dec != nil {
		dec.Close()
	}
	if nv != nil {
		if handle := nv.NativeView(); handle != 0 {
			mygo.ReleaseNativeView(handle)
		}
		nv.Close()
	}

	if dw.owner != nil {
		dw.owner.deskViewers = slices.DeleteFunc(dw.owner.deskViewers, func(x *deskViewerWindow) bool {
			return x == dw
		})
	}
	if dw.holdRelease != nil {
		rel := dw.holdRelease
		dw.holdRelease = nil
		go rel()
	}
	if closeWin && dw.win != nil {
		dw.win.Close()
	}
}

func releaseDesktopIdentity(cli *client.Client, ident rpc.DesktopIdentity) {
	if cli == nil || ident.ClientID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = cli.Call(ctx, "desktop.release", rpc.DesktopRequest{
		InstanceID: ident.InstanceID,
		ClientID:   ident.ClientID,
		Epoch:      ident.Epoch,
		Concurrent: true,
	}, nil)
}

func (dw *deskViewerWindow) clearNoticeActionsLocked() {
	dw.noticeLocalAccess = false
	dw.noticeRemoteDropID = ""
	dw.noticeLocalPath = ""
}

// revealNoticeInFinder 响应底部结果通知条的「在访达中显示」按钮：
// 远端落盘通知触发远端 desk.watch.revealDrop 打开远端访达并高亮选中文件；本机拖出落地通知则在本机访达定位文件。
func (dw *deskViewerWindow) revealNoticeInFinder() {
	dw.mu.Lock()
	remoteDropID := dw.noticeRemoteDropID
	localPath := dw.noticeLocalPath
	dw.mu.Unlock()
	if remoteDropID != "" {
		dw.callWatch("desk.watch.revealDrop", map[string]any{"dropId": remoteDropID}, nil)
		return
	}
	if localPath != "" {
		mygo.Shell.ShowItemInFolder(localPath)
	}
}

// callWatch 异步发送 desk.watch.* 控制命令。
func (dw *deskViewerWindow) callWatch(method string, params map[string]any, onDone func(json.RawMessage, error)) {
	dw.mu.Lock()
	cli := dw.cli
	watchID := dw.watchID
	ctx := dw.ctx
	dw.mu.Unlock()
	if cli == nil || watchID == "" || ctx == nil {
		return
	}
	if params == nil {
		params = map[string]any{}
	}
	params["watchId"] = watchID
	go func() {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var raw json.RawMessage
		err := cli.Call(cctx, method, params, &raw)
		if onDone != nil {
			onDone(raw, err)
		} else if err != nil {
			dw.mu.Lock()
			dw.noticeText = errtext.Text(err)
			dw.clearNoticeActionsLocked()
			dw.mu.Unlock()
			dw.invalidateNotice()
		}
	}()
}

func (dw *deskViewerWindow) fetchWindows() {
	dw.mu.Lock()
	if dw.windowLoading {
		dw.mu.Unlock()
		return
	}
	dw.windowLoading = true
	dw.mu.Unlock()
	dw.callWatch("desk.watch.windows", nil, func(raw json.RawMessage, err error) {
		var resp struct {
			Windows []deskWatchWindowItem `json:"windows"`
		}
		if err == nil {
			_ = json.Unmarshal(raw, &resp)
		}
		dw.mu.Lock()
		dw.windowLoading = false
		if err == nil {
			dw.windowList = resp.Windows
		}
		dw.mu.Unlock()
	})
}

func (dw *deskViewerWindow) togglePassthrough() {
	dw.mu.Lock()
	nv := dw.nativeView
	want := !dw.passthrough
	dw.mu.Unlock()
	if nv == nil {
		return
	}
	ok := nv.SetPassthrough(want)
	dw.mu.Lock()
	if want && !ok {
		dw.passthrough = false
		dw.noticeText = appL().DeskViewerPassthroughNeedPerm()
		dw.clearNoticeActionsLocked()
		dw.noticeLocalAccess = true
	} else {
		dw.passthrough = want && ok
		dw.noticeText = ""
		dw.clearNoticeActionsLocked()
	}
	dw.mu.Unlock()
	dw.invalidate()
	dw.invalidateNotice()
}

// openRemoteSettings 通过远端 daemon 的白名单 RPC 直接在远端 Mac 上打开对应系统隐私设置页。
func (dw *deskViewerWindow) openRemoteSettings(pane string) {
	dw.mu.Lock()
	cli := dw.cli
	ctx := dw.ctx
	hostLabel := cmp.Or(dw.host.Name, dw.host.Target, dw.host.ID)
	dw.mu.Unlock()
	if cli == nil || ctx == nil {
		return
	}
	go func() {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		err := cli.Call(cctx, "desk.openSettings", map[string]any{"pane": pane}, nil)
		dw.mu.Lock()
		if err != nil {
			dw.noticeText = errtext.Text(err)
			dw.clearNoticeActionsLocked()
		} else {
			dw.noticeText = appL().DeskViewerSettingsOpened(hostLabel)
			dw.clearNoticeActionsLocked()
		}
		dw.mu.Unlock()
		dw.invalidateNotice()
	}()
}

func openLocalAccessibilitySettings() {
	if runtime.GOOS != "darwin" {
		return
	}
	_ = exec.Command("open", "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility").Start()
}

func (dw *deskViewerWindow) now() time.Time {
	if dw.nowFn != nil {
		return dw.nowFn()
	}
	return time.Now()
}

func (dw *deskViewerWindow) passwordStore() deskclient.PasswordStore {
	if dw.pwStore != nil {
		return dw.pwStore
	}
	return deskclient.DefaultPasswordStore(deskPasswordKeychainService())
}

func (dw *deskViewerWindow) passwordKeyLocked() string {
	return cmp.Or(dw.remoteInstanceID, dw.host.ID)
}

func (dw *deskViewerWindow) unlockGateBusyLocked(now time.Time) bool {
	return !dw.unlockBusyUntil.IsZero() && now.Before(dw.unlockBusyUntil)
}

func (dw *deskViewerWindow) armUnlockGateLocked() {
	if dw.unlockGateTimer != nil {
		dw.unlockGateTimer.Stop()
	}
	dw.unlockBusyUntil = dw.now().Add(deskUnlockGateWait)
	dw.unlockGateTimer = time.AfterFunc(deskUnlockGateWait, func() {
		dw.mu.Lock()
		dw.unlockBusyUntil = time.Time{}
		dw.unlockGateTimer = nil
		dw.mu.Unlock()
		dw.invalidate()
	})
}

func (dw *deskViewerWindow) clearUnlockGateLocked() {
	if dw.unlockGateTimer != nil {
		dw.unlockGateTimer.Stop()
		dw.unlockGateTimer = nil
	}
	dw.unlockBusyUntil = time.Time{}
}

func (dw *deskViewerWindow) passwordSenderLocked() func(string) {
	if dw.sendPasswordFn != nil {
		return dw.sendPasswordFn
	}
	udp := dw.udpSess
	if udp == nil {
		return nil
	}
	return udp.SendPassword
}

// handleRemoteLockState 同步远端锁屏状态机并完成「解锁成功后写入钥匙串」闭环（对齐移动端 unlock.dart）。
func (dw *deskViewerWindow) handleRemoteLockState(state string) {
	switch state {
	case "password_typed":
		dw.mu.Lock()
		if dw.pendingSave != nil {
			dw.pendingSave.waitTyped = false
		}
		dw.mu.Unlock()
		return

	case "locked":
		dw.mu.Lock()
		wasLocked := dw.remoteLocked
		dw.remoteLocked = true
		capPwd := dw.capPassword
		saved := dw.passwordSaved
		dw.mu.Unlock()
		if !wasLocked && capPwd && !saved && dw.owner != nil && dw.win != nil {
			// 未记住密码时首次进入锁屏自动弹出浮层密码框（0 像素视频位移）；已记住密码时改由顶栏「一键解锁」直达不遮挡画面
			dw.owner.runOnMainQuiet(func() {
				if dw.rememberSig != nil {
					dw.rememberSig.Set(false)
				}
				if dw.unlockOpenSig != nil {
					dw.unlockOpenSig.Set(true)
				}
			})
		}
		dw.invalidate()
		return

	case "unlocked":
		dw.mu.Lock()
		dw.remoteLocked = false
		dw.clearUnlockGateLocked()
		pending := dw.pendingSave
		dw.pendingSave = nil
		now := dw.now()
		store := dw.passwordStore()
		dw.mu.Unlock()

		if dw.owner != nil && dw.win != nil {
			dw.owner.runOnMainQuiet(func() {
				if dw.unlockOpenSig != nil {
					dw.unlockOpenSig.Set(false)
				}
				if dw.pwdSig != nil {
					dw.pwdSig.Set("")
				}
			})
		}

		if deskShouldSaveOnUnlock(pending, now) {
			saved := store.Save(pending.key, pending.password)
			dw.mu.Lock()
			if saved {
				dw.passwordSaved = true
				dw.noticeText = appL().DeskViewerPasswordSaved()
			} else {
				dw.noticeText = appL().DeskViewerPasswordSaveFailed()
			}
			dw.clearNoticeActionsLocked()
			dw.mu.Unlock()
			dw.invalidateNotice()
		}
		dw.invalidate()
	}
}

func (dw *deskViewerWindow) toggleUnlockPopover() {
	if dw.unlockOpenSig == nil {
		return
	}
	open := !dw.unlockOpenSig.Peek()
	if open && dw.rememberSig != nil {
		dw.mu.Lock()
		saved := dw.passwordSaved
		dw.mu.Unlock()
		dw.rememberSig.Set(saved)
	}
	dw.unlockOpenSig.Set(open)
}

func (dw *deskViewerWindow) submitUnlockPassword() {
	var pwd string
	if dw.pwdSig != nil {
		pwd = dw.pwdSig.Peek()
	}
	if pwd == "" {
		return
	}
	remember := dw.rememberSig != nil && dw.rememberSig.Peek()

	dw.mu.Lock()
	if !dw.remoteLocked || !dw.capPassword || dw.unlockGateBusyLocked(dw.now()) {
		dw.mu.Unlock()
		return
	}
	send := dw.passwordSenderLocked()
	if send == nil {
		dw.mu.Unlock()
		return
	}
	key := dw.passwordKeyLocked()
	store := dw.passwordStore()
	forgetOld := false
	if remember && key != "" {
		dw.pendingSave = &deskPendingPasswordSave{
			key:       key,
			password:  pwd,
			sentAt:    dw.now(),
			waitTyped: true,
		}
	} else {
		dw.pendingSave = nil
		if !remember && dw.passwordSaved && key != "" {
			dw.passwordSaved = false
			forgetOld = true
		}
	}
	dw.armUnlockGateLocked()
	dw.mu.Unlock()

	if dw.pwdSig != nil {
		dw.pwdSig.Set("")
	}
	if dw.unlockOpenSig != nil {
		dw.unlockOpenSig.Set(false)
	}
	if forgetOld {
		store.Forget(key)
	}
	dw.invalidate()
	send(pwd)
}

// unlockWithSavedPassword 从本机钥匙串读取已存密码并一键解锁（后台协程读取，不阻塞主线程）。
func (dw *deskViewerWindow) unlockWithSavedPassword() {
	dw.mu.Lock()
	if !dw.remoteLocked || !dw.capPassword || !dw.passwordSaved || dw.unlockGateBusyLocked(dw.now()) {
		dw.mu.Unlock()
		return
	}
	key := dw.passwordKeyLocked()
	store := dw.passwordStore()
	gen := dw.sessionGen
	dw.armUnlockGateLocked()
	dw.mu.Unlock()

	dw.invalidate()

	go func() {
		pwd, ok := store.Read(key)
		if !ok || pwd == "" {
			has := store.Has(key)
			dw.mu.Lock()
			if dw.sessionGen == gen {
				dw.clearUnlockGateLocked()
				dw.passwordSaved = has
			}
			dw.mu.Unlock()
			if dw.owner != nil && dw.win != nil {
				dw.owner.runOnMainQuiet(func() {
					if dw.rememberSig != nil {
						dw.rememberSig.Set(has)
					}
					if dw.unlockOpenSig != nil {
						dw.unlockOpenSig.Set(true)
					}
				})
			}
			dw.invalidate()
			return
		}
		dw.mu.Lock()
		if dw.sessionGen != gen || !dw.remoteLocked || dw.closing.Load() {
			dw.clearUnlockGateLocked()
			dw.mu.Unlock()
			return
		}
		send := dw.passwordSenderLocked()
		dw.mu.Unlock()
		if send != nil {
			send(pwd)
		}
	}()
}

func (dw *deskViewerWindow) forgetSavedPassword() {
	dw.mu.Lock()
	key := dw.passwordKeyLocked()
	store := dw.passwordStore()
	dw.passwordSaved = false
	dw.pendingSave = nil
	dw.noticeText = appL().DeskViewerPasswordForgotten()
	dw.clearNoticeActionsLocked()
	dw.mu.Unlock()

	if dw.unlockOpenSig != nil {
		dw.unlockOpenSig.Set(false)
	}
	if dw.pwdSig != nil {
		dw.pwdSig.Set("")
	}
	if dw.rememberSig != nil {
		dw.rememberSig.Set(false)
	}
	store.Forget(key)
	dw.invalidate()
	dw.invalidateNotice()
}

func (dw *deskViewerWindow) toggleAudioMute() {
	muted := !dw.audioMuted.Load()
	dw.audioMuted.Store(muted)
	dw.mu.Lock()
	ap := dw.audioPlayer
	dw.mu.Unlock()
	if ap != nil {
		ap.SetMuted(muted)
	}
	dw.invalidate()
}

func (dw *deskViewerWindow) toggleClipboardSync() {
	on := !dw.clipboardOn.Load()
	dw.clipboardOn.Store(on)
	dw.mu.Lock()
	cb := dw.cbSync
	conn := dw.streamConn
	dw.mu.Unlock()
	if on && cb != nil {
		// 重新开启时以当前剪贴板为基线，避免暂停期间复制的内容瞬间覆盖远端
		cb.SyncInitial()
	}
	if conn != nil {
		// SF-3：通知远端同步启停剪贴板轮询，避免暂停期间远端继续跨网推送造成流量浪费与 lastHash 失步。
		payload, err := json.Marshal(struct {
			Type    string `json:"type"`
			Enabled bool   `json:"enabled"`
		}{
			Type:    "clipboard_toggle",
			Enabled: on,
		})
		if err == nil {
			payload = append(payload, '\n')
			go func() {
				dw.streamWriteMu.Lock()
				_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
				_, _ = conn.Write(payload)
				dw.streamWriteMu.Unlock()
			}()
		}
	}
	dw.invalidate()
}

// deskViewerBodyKey 用于 ui.DynamicOn 隔离主画面区与顶栏高频指标刷新：
// 进入 streaming 且 nativeView 句柄不变时，RTT/FPS 跳动不会触发 ui.NativeView 重建。
type deskViewerBodyKey struct {
	state   deskViewerState
	nvPtr   uintptr
	errMsg  string
	busyMsg string
}

// deskViewerView 渲染独立远程桌面窗口（顶栏控制条 + 原生视频视图）。
func (a *app) deskViewerView(dw *deskViewerWindow) {
	c := ui.Current()
	owner := a.windowOwner()
	applyPosseThemes(c)
	ui.Watch(owner.sigs.track, func(_, _ uint64) {
		applyPosseThemes(c)
	})
	c.PresentMenus(dw.sysMenu.present)

	ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0), style.Background(style.Palette.Surface)).Children(func() {
		// 顶栏 + 提示条 + 解锁条：仅订阅 dw.rev（不订阅主窗口 owner.sigs.track），
		// 彻底隔离主窗口高频刷新与 FPS 跳动，确保按钮悬停态、Tooltip 和下拉菜单稳定不闪。
		ui.Dynamic(func() {
			if dw.rev != nil {
				dw.rev.Get()
			}

			m := L()
			_, pal := curPalette()

			dw.mu.Lock()
			st := dw.state
			locked := dw.remoteLocked
			noAccess := dw.remoteNoAccess
			passwordSaved := dw.passwordSaved
			unlockBusy := dw.unlockGateBusyLocked(dw.now())
			capPwd := dw.capPassword
			capVirtual := dw.capVirtual
			capFPS := dw.capFPS
			capRes := dw.capRes
			capAudio := dw.capAudio
			capClipboard := dw.capClipboard
			audioMuted := dw.audioMuted.Load()
			clipboardOn := dw.clipboardOn.Load()
			displays := slices.Clone(dw.displays)
			activeDisp := dw.activeDisplay
			activeWin := dw.activeWindow
			pinnedFPS := dw.pinnedFPS
			pinnedRes := dw.pinnedRes
			passthrough := dw.passthrough
			dw.mu.Unlock()

			tb := c.TitleBar().Get()
			leftPad := float32(pageGap)
			if tb.Left > 0 {
				leftPad = tb.Left + titleGap
			}
			ui.Row().Style(
				style.NoShrink(true),
				style.Width(style.Fill),
				style.Height(titleHeight()),
				style.Padding(0, iconBarPad(), 0, leftPad),
				style.Gap(6),
				style.Align(style.Center),
				style.Background(pal.band),
			).DragWindow().Children(func() {
				styledIcon(iconHost, fsBody, style.Palette.TextMuted)
				bodyText(cmp.Or(dw.host.Name, dw.host.Target, dw.host.ID), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))

				if noAccess && st == deskViewerStreaming {
					hostLabel := cmp.Or(dw.host.Name, dw.host.Target, dw.host.ID)
					voChip := ui.Row().Key("desk-viewonly-chip").Style(
						style.Height(sz(22)),
						style.Padding(0, 6),
						style.Gap(4),
						style.Radius(rRow),
						style.Align(style.Center),
						style.Background(pal.tint),
						style.NoShrink(true),
					).Role(ui.RoleButton).Label(m.DeskViewerViewOnlyBadge()).Tooltip(m.DeskViewerViewOnlyTooltip())
					voChip.Children(func() {
						styledIcon(iconEye, fsSmall, style.Palette.Accent)
						smallText(m.DeskViewerViewOnlyBadge(), style.Palette.Accent, style.SingleLine(true))
					})
					menuButtonKey(voChip, "desk-viewonly-menu", func(menu *popMenu) {
						menu.Item(m.DeskViewerViewOnlyHint(hostLabel)).Disabled(true)
						menu.Separator()
						if menu.Item(m.DeskViewerOpenRemoteSettings(hostLabel)).Icon(iconSettings).Chosen() {
							dw.openRemoteSettings("accessibility")
						}
					})
				}

				if locked && st == deskViewerStreaming {
					var popoverAnchor ui.Element
					if capPwd && passwordSaved {
						// 已在钥匙串记住此 Mac 密码：顶栏直接提供「一键解锁」按钮 + 右侧编辑/忘掉入口
						unlockLabel := m.DeskViewerOneClickUnlock()
						if unlockBusy {
							unlockLabel = m.DeskViewerUnlocking()
						}
						quickChip := ui.Row().Key("desk-quick-unlock-chip").Style(
							style.Height(sz(22)),
							style.Padding(0, 8),
							style.Gap(4),
							style.Radius(rRow),
							style.Align(style.Center),
							style.Background(pal.tint),
							style.NoShrink(true),
						).Role(ui.RoleButton).Label(unlockLabel).Disabled(unlockBusy)
						quickChip.Children(func() {
							styledIcon(iconLock, fsSmall, style.Palette.Accent)
							smallText(unlockLabel, style.Palette.Accent, style.SingleLine(true))
						})
						quickChip.OnClick(dw.unlockWithSavedPassword)

						editBtn := iconButtonSized(iconMore, m.DeskViewerPasswordEditTooltip(), sz(22), fsSmall).Key("desk-unlock-edit-btn").Tooltip(m.DeskViewerPasswordEditTooltip())
						editBtn.OnClick(dw.toggleUnlockPopover)
						popoverAnchor = editBtn
					} else {
						lockLabel := m.DeskViewerLocked()
						if unlockBusy {
							lockLabel = m.DeskViewerUnlocking()
						}
						lockChip := ui.Row().Key("desk-locked-chip").Style(
							style.Height(sz(22)),
							style.Padding(0, 6),
							style.Gap(4),
							style.Radius(rRow),
							style.Align(style.Center),
							style.Background(pal.tint),
							style.NoShrink(true),
						).Role(ui.RoleButton).Label(lockLabel)
						lockChip.Children(func() {
							styledIcon(iconLock, fsSmall, style.Palette.Accent)
							smallText(lockLabel, style.Palette.Accent, style.SingleLine(true))
						})
						if capPwd {
							lockChip.OnClick(dw.toggleUnlockPopover)
							popoverAnchor = lockChip
						}
					}

					if capPwd && dw.unlockOpenSig != nil && dw.pwdSig != nil {
						// 浮层解锁 Popover：锚定在锁屏/编辑控件下方，展开/收起不挤压视频区、零抖动
						ui.Popover(popoverAnchor, dw.unlockOpenSig, func(_ ui.Element) {
							ui.Column().Style(style.Width(sz(280)), style.Padding(12), style.Gap(8)).Children(func() {
								ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
									ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
										styledIcon(iconLock, fsSmall, style.Palette.TextMuted)
										smallText(m.DeskViewerLocked(), style.Palette.TextMuted, style.SingleLine(true))
									})
									if passwordSaved {
										pressable(compactDangerButton(m.DeskViewerForgetPassword())).Key("desk-pwd-forget").OnClick(dw.forgetSavedPassword)
									}
								})
								in := fieldBox(dw.pwdSig, nil, m.DeskViewerPasswordPlaceholder(), sz(256), sz(256), false, nil).Password(true).OnSubmit(dw.submitUnlockPassword)
								in.Focus()
								ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
									if dw.rememberSig != nil {
										ui.Checkbox(dw.rememberSig, m.DeskViewerRememberPassword()).Key("desk-pwd-remember")
									} else {
										ui.Box()
									}
									btnLabel := m.DeskViewerUnlock()
									if unlockBusy {
										btnLabel = m.DeskViewerUnlocking()
									}
									pressable(accentButton(btnLabel).Disabled(unlockBusy)).Key("desk-pwd-submit").OnClick(dw.submitUnlockPassword)
								})
							})
						})
					}
				}

				ui.Box().Style(style.Grow(1), style.MinWidth(0))

				// 实时链路与帧率胶囊：放在右侧（Grow 弹性占位之后），数字宽窄变化只向左侧弹性区吸收，
				// 不会挤动左侧「屏幕已锁定」解锁 Popover，也不会挤动右侧控制按钮；配色与移动端 DeskStatusPill 对齐。
				if st == deskViewerStreaming {
					ui.Dynamic(func() {
						if dw.statsRev != nil {
							dw.statsRev.Get()
						}
						dw.mu.Lock()
						stats := dw.stats
						dw.mu.Unlock()

						dm := L()
						_, curPal := curPalette()
						routeLabel := dm.DeskViewerRouteDirect()
						switch stats.Route {
						case "ts":
							routeLabel = dm.DeskViewerRouteTS()
						case "relay":
							routeLabel = dm.DeskViewerRouteRelay()
						}
						routeColor := deskRouteColor(curPal, stats.Route)
						rttColor := deskLatencyColor(curPal, stats.RTTMs, routeColor)

						ui.Row().Key("desk-stats-pill").Style(
							style.Height(sz(22)),
							style.Padding(0, 8),
							style.Gap(6),
							style.Align(style.Center),
							style.Radius(rRow),
							style.Background(curPal.fill),
							style.NoShrink(true),
						).Children(func() {
							ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
								styledIcon(iconWifi, fsSmall, rttColor)
								if stats.RTTMs > 0 {
									smallText(fmt.Sprintf("%dms", stats.RTTMs), rttColor, style.FontFeatures("tnum"), style.SingleLine(true))
								}
							})
							if stats.FPS >= 1 {
								smallText(fmt.Sprintf("%.0f fps", stats.FPS), style.Palette.TextMuted, style.FontFeatures("tnum"), style.SingleLine(true))
							}
							smallText(routeLabel, routeColor, style.SingleLine(true))
						})
					})

					ui.Box().Style(style.Width(hairline), style.Height(sz(14)), style.Background(pal.line), style.Margin(0, 2, 0, 2), style.NoShrink(true))
				}

				// 显示器与虚拟屏/窗口菜单
				if st == deskViewerStreaming {
					dispBtn := iconButton(iconHost, m.DeskViewerDisplayMenu()).Key("desk-disp-btn").Tooltip(m.DeskViewerDisplayMenu())
					menuButtonKey(dispBtn, "desk-disp-menu", func(menu *popMenu) {
						dw.mu.Lock()
						winList := slices.Clone(dw.windowList)
						dw.mu.Unlock()
						dw.fetchWindows()
						for _, d := range displays {
							label := fmt.Sprintf("#%d  %.0fx%.0f", d.ID, d.Width, d.Height)
							if d.RefreshRate > 0 {
								label += fmt.Sprintf(" @%.0fHz", d.RefreshRate)
							}
							if d.IsVirtual {
								label += " · " + m.DeskViewerDisplayVirtualBadge()
							}
							checked := activeWin == nil && d.ID == activeDisp
							if menu.Item(label).Checked(checked).Chosen() {
								dw.callWatch("desk.watch.display", map[string]any{"id": d.ID}, nil)
							}
						}
						if capVirtual {
							menu.Separator()
							hasVirtual := false
							canRestore := false
							for _, d := range displays {
								if d.IsVirtual {
									hasVirtual = true
								}
								if d.ID == activeDisp && d.CanRestore {
									canRestore = true
								}
							}
							if menu.Item(m.DeskViewerVirtualCreate1080()).Chosen() {
								dw.callWatch("desk.watch.virtualDisplay", map[string]any{"width": 1920, "height": 1080, "hiDPI": true}, nil)
							}
							if menu.Item(m.DeskViewerVirtualCreate1440()).Chosen() {
								dw.callWatch("desk.watch.virtualDisplay", map[string]any{"width": 2560, "height": 1440, "hiDPI": true}, nil)
							}
							if menu.Item(m.DeskViewerVirtualCreate4K()).Chosen() {
								dw.callWatch("desk.watch.virtualDisplay", map[string]any{"width": 3840, "height": 2160, "hiDPI": true}, nil)
							}
							if hasVirtual {
								if menu.Item(m.DeskViewerVirtualDestroy()).Danger().Chosen() {
									dw.callWatch("desk.watch.virtualDisplay", map[string]any{"width": 0, "height": 0, "hiDPI": false}, nil)
								}
							}
							if menu.Item(m.DeskViewerMatchScreen()).Chosen() {
								w, h := 1920, 1080
								if dw.win != nil {
									if cw, ch := dw.win.ContentSize(); cw >= 640 && ch >= 400 {
										w, h = cw, ch
									}
								}
								dw.callWatch("desk.watch.matchMode", map[string]any{"display": activeDisp, "width": w, "height": h, "hiDPI": true}, nil)
							}
							if canRestore {
								if menu.Item(m.DeskViewerRestoreDisplay()).Chosen() {
									dw.callWatch("desk.watch.restoreMode", map[string]any{"display": activeDisp, "onlyIfUnchanged": true}, nil)
								}
							}
						}
						if len(winList) > 0 || activeWin != nil {
							menu.Separator()
							if activeWin != nil {
								if menu.Item(m.DeskViewerWindowAll()).Chosen() {
									if activeDisp != 0 {
										dw.callWatch("desk.watch.display", map[string]any{"id": activeDisp}, nil)
									}
								}
							}
							menu.Submenu(m.DeskViewerWindowsHeader(), func(sub *popMenu) {
								for _, w := range winList {
									label := strings.TrimSpace(w.App + " — " + w.Title)
									if w.Title == "" {
										label = w.App
									}
									if label == "" {
										label = "#" + strconv.FormatUint(uint64(w.ID), 10)
									}
									checked := activeWin != nil && activeWin.ID == w.ID
									if sub.Item(label).Checked(checked).Chosen() {
										dw.callWatch("desk.watch.window", map[string]any{"id": w.ID}, nil)
									}
								}
							})
						}
					})

					// 画质菜单（帧率 + 分辨率）
					if capFPS || capRes {
						qualBtn := iconButton(iconSliders, m.DeskViewerQualityMenu()).Key("desk-qual-btn").Tooltip(m.DeskViewerQualityMenu())
						menuButtonKey(qualBtn, "desk-qual-menu", func(menu *popMenu) {
							if capFPS {
								if menu.Item(m.DeskViewerFPSAuto()).Checked(pinnedFPS == 0).Chosen() {
									dw.mu.Lock()
									dw.pinnedFPS = 0
									dw.mu.Unlock()
									dw.callWatch("desk.watch.fps", map[string]any{"fps": 0}, nil)
								}
								for _, fps := range []uint32{15, 30, 60, 120} {
									if menu.Item(m.DeskViewerFPSFixed(int(fps))).Checked(pinnedFPS == fps).Chosen() {
										dw.mu.Lock()
										dw.pinnedFPS = fps
										dw.mu.Unlock()
										dw.callWatch("desk.watch.fps", map[string]any{"fps": fps}, nil)
									}
								}
							}
							if capFPS && capRes {
								menu.Separator()
							}
							if capRes {
								if menu.Item(m.DeskViewerResAuto()).Checked(pinnedRes == 0).Chosen() {
									dw.mu.Lock()
									dw.pinnedRes = 0
									dw.mu.Unlock()
									dw.callWatch("desk.watch.resolution", map[string]any{"resolution": 0}, nil)
								}
								for _, res := range []uint32{720, 1080, 1440, 2160} {
									if menu.Item(m.DeskViewerResFixed(int(res))).Checked(pinnedRes == res).Chosen() {
										dw.mu.Lock()
										dw.pinnedRes = res
										dw.mu.Unlock()
										dw.callWatch("desk.watch.resolution", map[string]any{"resolution": res}, nil)
									}
								}
							}
						})
					}

					// 远端系统音频静音开关
					if capAudio {
						audioIcon := iconVolume
						audioTip := m.DeskViewerAudioMute()
						if audioMuted {
							audioIcon = iconMute
							audioTip = m.DeskViewerAudioUnmute()
						}
						audioBtn := iconButton(audioIcon, audioTip).Key("desk-audio-btn").Tooltip(audioTip)
						if audioMuted {
							audioBtn.Style(style.TextColor(pal.faint))
						}
						audioBtn.OnClick(dw.toggleAudioMute)
					}

					// 双向剪贴板同步开关（默认开启保持中性安静态，暂停时弱化显示，与静音按钮视觉一致）
					if capClipboard {
						clipTip := m.DeskViewerClipboardOnTooltip()
						if !clipboardOn {
							clipTip = m.DeskViewerClipboardOffTooltip()
						}
						clipBtn := iconButton(iconCopy, m.DeskViewerClipboardSync()).Key("desk-clip-btn").Tooltip(clipTip)
						if !clipboardOn {
							clipBtn.Style(style.TextColor(pal.faint))
						}
						clipBtn.OnClick(dw.toggleClipboardSync)
					}

					// 系统快捷键直通开关
					ptBtn := iconButton(iconKeyboard, m.DeskViewerPassthrough()).Key("desk-pt-btn").Tooltip(owner.withKey(m.DeskViewerPassthroughTooltip(), "deskReleaseKeys"))
					if passthrough {
						ptBtn.Style(style.Background(pal.tint), style.TextColor(style.Palette.Accent))
					}
					ptBtn.OnClick(dw.togglePassthrough)
				}

				// 全屏按钮
				if dw.win != nil {
					iconButton(iconFitWindow, m.DeskViewerFullscreen()).Key("desk-fs-btn").Tooltip(m.DeskViewerFullscreen()).OnClick(func() {
						dw.win.ToggleFullScreen()
					})
				}
			})
		})

		// 主画面区域：仅在状态或原生视图句柄变化时重建，避免高频统计刷新引起 NativeView 闪烁
		ui.DynamicOn(func() deskViewerBodyKey {
			if dw.rev != nil {
				dw.rev.Get()
			}
			dw.mu.Lock()
			var ptr uintptr
			if dw.nativeView != nil {
				ptr = dw.nativeView.NativeView()
			}
			k := deskViewerBodyKey{
				state:   dw.state,
				nvPtr:   ptr,
				errMsg:  dw.errText,
				busyMsg: dw.busyText,
			}
			dw.mu.Unlock()
			return k
		}, func(k deskViewerBodyKey) {
			m := L()
			switch k.state {
			case deskViewerStreaming:
				dw.mu.Lock()
				nv := dw.nativeView
				dw.mu.Unlock()
				if nv != nil && k.nvPtr != 0 {
					ui.NativeView(nv).Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0))
				} else {
					dw.centeredStatus(m.DeskViewerConnecting(), "", "", nil)
				}
			case deskViewerConnecting:
				dw.centeredStatus(m.DeskViewerConnecting(), "", "", nil)
			case deskViewerNeedScreenPerm:
				hostLabel := cmp.Or(dw.host.Name, dw.host.Target, dw.host.ID)
				dw.centeredStatusWithSecondary(
					m.DeskViewerNeedScreenTitle(hostLabel),
					m.DeskViewerNeedScreenSteps(hostLabel),
					m.DeskViewerOpenRemoteSettings(hostLabel),
					func() { dw.openRemoteSettings("screen") },
					m.DeskViewerCheckAgain(),
					func() { dw.start(false) },
				)
			case deskViewerBusy:
				dw.centeredStatus(m.DeskViewerBusyTitle(), k.busyMsg, m.DeskViewerTakeOver(), func() {
					dw.start(true)
				})
			case deskViewerLoopConfirm:
				dw.centeredStatusWithSecondary(
					m.DeskViewerLoopTitle(),
					m.DeskViewerLoopBody(),
					m.DeskViewerLoopConfirm(),
					func() { dw.startWithOptions(false, true) },
					m.CommonClose(),
					func() { dw.close(true) },
				)
			case deskViewerTakenOver:
				dw.centeredStatus(m.DeskViewerTakenOver(), "", m.DeskViewerReconnect(), func() {
					dw.start(false)
				})
			case deskViewerError:
				dw.centeredStatus(m.DeskViewerDisconnected(), k.errMsg, m.DeskViewerReconnect(), func() {
					dw.start(false)
				})
			default:
				dw.centeredStatus(m.DeskViewerDisconnected(), "", m.DeskViewerReconnect(), func() {
					dw.start(false)
				})
			}
		})
	})

	owner.sysMenuViewFor(&dw.sysMenu)

	// 浮层通知条：独立订阅 noticeRev 浮在窗口底部居中，显示/隐藏不挤压视频区，且不遮挡顶部菜单、解锁 Popover 与 Tooltip
	ui.Overlay(func() {
		ui.Dynamic(func() {
			if dw.noticeRev != nil {
				dw.noticeRev.Get()
			}
			dw.mu.Lock()
			noticeMsg := dw.noticeText
			noticeLocalAccess := dw.noticeLocalAccess
			noticeCanReveal := dw.noticeRemoteDropID != "" || dw.noticeLocalPath != ""
			dropHover := dw.dropHoverCount
			dropBusy := dw.dropBusy
			dropCount := dw.dropCount
			dropPct := dw.dropPercent
			dropCong := dw.dropCongestion
			pullBusy := dw.pullBusy
			pullCount := dw.pullCount
			pullPct := dw.pullPercent
			pullCong := dw.pullCongestion
			dw.mu.Unlock()
			if noticeMsg == "" && dropHover == 0 && !dropBusy && !pullBusy {
				return
			}
			m := L()
			_, pal := curPalette()
			ui.Row().Style(
				style.Position(style.Absolute),
				style.Bottom(16),
				style.Left(0),
				style.Right(0),
				style.Justify(style.Center),
			).PassThrough(true).Children(func() {
				if dropHover > 0 {
					ui.Row().Style(
						style.Padding(8, 12),
						style.Gap(8),
						style.Align(style.Center),
						style.Radius(rControl),
						style.Background(pal.band),
						style.BorderWidth(hairline),
						style.BorderColor(style.Palette.Accent),
						style.MaxWidth(sz(560)),
					).Children(func() {
						smallText(m.DeskViewerDropHint(dropHover), style.Palette.Accent, style.Shrink(1), style.MinWidth(0))
					})
					return
				}
				if dropBusy {
					progText := m.DeskViewerDropProgress(dropCount, dropPct)
					if dropCong >= desk.CongestionMild {
						progText = m.DeskViewerDropProgressPaced(dropCount, dropPct)
					}
					ui.Row().Style(
						style.Padding(6, 12),
						style.Gap(8),
						style.Align(style.Center),
						style.Radius(rControl),
						style.Background(pal.band),
						style.BorderWidth(hairline),
						style.BorderColor(pal.line),
						style.MaxWidth(sz(560)),
					).Children(func() {
						smallText(progText, style.Palette.Text, style.Shrink(1), style.MinWidth(0))
						pressable(textButton(m.CommonCancel())).OnClick(dw.cancelActiveDrop)
					})
					return
				}
				if pullBusy {
					progText := m.DeskViewerPullProgress(pullCount, pullPct)
					if pullCong >= desk.CongestionMild {
						progText = m.DeskViewerPullProgressPaced(pullCount, pullPct)
					}
					ui.Row().Style(
						style.Padding(6, 12),
						style.Gap(8),
						style.Align(style.Center),
						style.Radius(rControl),
						style.Background(pal.band),
						style.BorderWidth(hairline),
						style.BorderColor(pal.line),
						style.MaxWidth(sz(560)),
					).Children(func() {
						smallText(progText, style.Palette.Text, style.Shrink(1), style.MinWidth(0))
						pressable(textButton(m.CommonCancel())).OnClick(dw.cancelActivePull)
					})
					return
				}
				ui.Row().Style(
					style.Padding(6, 12),
					style.Gap(8),
					style.Align(style.Center),
					style.Radius(rControl),
					style.Background(pal.band),
					style.BorderWidth(hairline),
					style.BorderColor(pal.line),
					style.MaxWidth(sz(560)),
				).Children(func() {
					smallText(noticeMsg, style.Palette.Text, style.Shrink(1), style.MinWidth(0))
					if noticeLocalAccess {
						pressable(textButton(m.DeskViewerOpenLocalSettings())).OnClick(openLocalAccessibilitySettings)
					}
					if noticeCanReveal {
						pressable(textButton(m.CommonRevealInFinder())).Key("desk-notice-reveal").OnClick(dw.revealNoticeInFinder)
					}
					iconButton(iconClose, m.CommonClose()).OnClick(func() {
						dw.mu.Lock()
						dw.noticeText = ""
						dw.clearNoticeActionsLocked()
						dw.mu.Unlock()
						dw.invalidateNotice()
					})
				})
			})
		})
	})
}

func (dw *deskViewerWindow) centeredStatus(title, detail, actionLabel string, onAction func()) {
	dw.centeredStatusWithSecondary(title, detail, actionLabel, onAction, "", nil)
}

func (dw *deskViewerWindow) centeredStatusWithSecondary(title, detail, primaryLabel string, onPrimary func(), secondaryLabel string, onSecondary func()) {
	ui.Column().Style(
		style.Grow(1),
		style.Width(style.Fill),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.Gap(12),
		style.Padding(24, 24),
	).Children(func() {
		bodyText(title, style.FontWeight(style.Weight(fwMedium)))
		if detail != "" {
			mutedText(detail, style.MaxWidth(sz(460)), style.TextAlign(style.Center))
		}
		if (primaryLabel != "" && onPrimary != nil) || (secondaryLabel != "" && onSecondary != nil) {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				if primaryLabel != "" && onPrimary != nil {
					pressable(accentButton(primaryLabel)).OnClick(onPrimary)
				}
				if secondaryLabel != "" && onSecondary != nil {
					pressable(textButton(secondaryLabel)).OnClick(onSecondary)
				}
			})
		}
	})
}

// deskRouteColor 按传输链路类型返回语义色（直连绿色、Tailscale 蓝色、中继琥珀色）。
func deskRouteColor(pal palette, route string) style.Color {
	switch route {
	case "ts":
		return pal.sky
	case "relay":
		return pal.honey
	default:
		return pal.sage
	}
}

// deskLatencyColor 与移动端 latencyColor 对齐：<150ms 绿色、150~299ms 中性灰、>=300ms 琥珀色。
func deskLatencyColor(pal palette, rttMs int64, fallback style.Color) style.Color {
	switch {
	case rttMs <= 0:
		return fallback
	case rttMs < 150:
		return pal.sage
	case rttMs < 300:
		return style.Palette.TextMuted
	default:
		return pal.honey
	}
}

// resolveRemoteUDPHost 从 SSH 目标或免 SSH 直连配置中解析用于直连 UDP 的主机名/IP：
// 直连主机优先取 DirectAddr（剥离端口与 IPv6 方括号），其次取 TailscaleIP，最后回退 Target；
// SSH 主机先查 ~/.ssh/config 的无条件 HostName 别名映射，再剥离 user@ 与 IPv6 方括号。
func resolveRemoteUDPHost(h remote.Host, userHome string) string {
	if h.EffectiveTransport() == remote.TransportDirect {
		if addr := strings.TrimSpace(h.DirectAddr); addr != "" {
			if host, _, err := net.SplitHostPort(addr); err == nil && host != "" {
				return strings.Trim(host, "[]")
			}
			return strings.Trim(addr, "[]")
		}
		if tsIP := strings.TrimSpace(h.TailscaleIP); tsIP != "" {
			return strings.Trim(tsIP, "[]")
		}
	}
	raw := strings.TrimSpace(h.Target)
	if raw == "" {
		return ""
	}
	if at := strings.LastIndex(raw, "@"); at >= 0 {
		raw = raw[at+1:]
	}
	raw = strings.TrimSpace(raw)
	if userHome != "" {
		for _, a := range remote.ConfigAliases(userHome) {
			if strings.EqualFold(a.Name, raw) && a.HostName != "" {
				raw = strings.TrimSpace(a.HostName)
				break
			}
		}
	}
	if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		raw = raw[1 : len(raw)-1]
	}
	if host, _, err := net.SplitHostPort(raw); err == nil && host != "" {
		return host
	}
	return raw
}
