package daemon

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"posse/internal/desk"
	"posse/internal/mobile"
	"posse/internal/rpc"
)

const (
	deskDragOfferMaxEntries = 8
	deskDragOfferTTL        = 3 * time.Minute
	deskPullMaxConcurrent   = 4
	deskDragSourcePollEvery = 100 * time.Millisecond
)

type deskDragOfferEntry struct {
	token         string
	approvedPaths []string
	items         []desk.DragSourceItem
	createdAt     time.Time
}

type deskDropSavedRecord struct {
	dir   string
	paths []string
}

// deskWatchActive 绑定当前活跃桌面观看会话的归属 ClientID 与一次性 watchID，
// 防止多桌面并发租约下跨客户端越权操控他人桌面流或切分辨率。
type deskWatchActive struct {
	watchID        string
	clientID       string
	ready          deskStartReady
	dropActive     atomic.Bool // 限制单观看会话同时最多一个在途跨机拖拽传输
	dropMu         sync.Mutex
	dropClosed     bool
	dropCancel     context.CancelFunc
	pullCancels    map[string]context.CancelFunc
	dragOffers     map[string]*deskDragOfferEntry
	dragOrder      []string
	dragResetFn    func()
	dropSaved      map[string]deskDropSavedRecord
	dropSavedOrder []string
}

func (w *deskWatchActive) registerDropCancel(cancel context.CancelFunc) bool {
	if w == nil {
		return false
	}
	w.dropMu.Lock()
	defer w.dropMu.Unlock()
	if w.dropClosed {
		return false
	}
	w.dropCancel = cancel
	return true
}

func (w *deskWatchActive) clearDropCancel() {
	if w == nil {
		return
	}
	w.dropMu.Lock()
	w.dropCancel = nil
	w.dropMu.Unlock()
}

func (w *deskWatchActive) registerPullCancel(pullID string, cancel context.CancelFunc) (ok bool, busy bool) {
	if w == nil || pullID == "" {
		return false, false
	}
	w.dropMu.Lock()
	defer w.dropMu.Unlock()
	if w.dropClosed {
		return false, false
	}
	if len(w.pullCancels) >= deskPullMaxConcurrent {
		return false, true
	}
	if w.pullCancels == nil {
		w.pullCancels = map[string]context.CancelFunc{}
	}
	w.pullCancels[pullID] = cancel
	return true, false
}

func (w *deskWatchActive) clearPullCancel(pullID string) {
	if w == nil || pullID == "" {
		return
	}
	w.dropMu.Lock()
	delete(w.pullCancels, pullID)
	w.dropMu.Unlock()
}

func (w *deskWatchActive) putDragOffer(token string, approvedPaths []string, items []desk.DragSourceItem, now time.Time) {
	if w == nil || token == "" || len(approvedPaths) == 0 {
		return
	}
	w.dropMu.Lock()
	defer w.dropMu.Unlock()
	if w.dropClosed {
		return
	}
	if w.dragOffers == nil {
		w.dragOffers = map[string]*deskDragOfferEntry{}
	}
	w.dragOffers[token] = &deskDragOfferEntry{
		token:         token,
		approvedPaths: slices.Clone(approvedPaths),
		items:         slices.Clone(items),
		createdAt:     now,
	}
	w.dragOrder = append(w.dragOrder, token)
	for len(w.dragOrder) > deskDragOfferMaxEntries {
		evict := w.dragOrder[0]
		w.dragOrder = w.dragOrder[1:]
		delete(w.dragOffers, evict)
	}
}

func (w *deskWatchActive) lookupDragOfferPath(token string, itemIndex int, now time.Time) (string, bool) {
	if w == nil || token == "" || itemIndex < 0 {
		return "", false
	}
	w.dropMu.Lock()
	defer w.dropMu.Unlock()
	if w.dropClosed || w.dragOffers == nil {
		return "", false
	}
	entry, ok := w.dragOffers[token]
	if !ok || entry == nil {
		return "", false
	}
	if now.Sub(entry.createdAt) > deskDragOfferTTL {
		delete(w.dragOffers, token)
		return "", false
	}
	if itemIndex >= len(entry.approvedPaths) {
		return "", false
	}
	return entry.approvedPaths[itemIndex], true
}

func (w *deskWatchActive) setDragResetFn(fn func()) {
	if w == nil {
		return
	}
	w.dropMu.Lock()
	w.dragResetFn = fn
	w.dropMu.Unlock()
}

func (w *deskWatchActive) resetDragBaseline() {
	if w == nil {
		return
	}
	w.dropMu.Lock()
	fn := w.dragResetFn
	w.dropMu.Unlock()
	if fn != nil {
		fn()
	}
}

func (w *deskWatchActive) putDropSaved(dropID, dir string, paths []string) {
	if w == nil || dropID == "" || dir == "" {
		return
	}
	w.dropMu.Lock()
	defer w.dropMu.Unlock()
	if w.dropClosed {
		return
	}
	if w.dropSaved == nil {
		w.dropSaved = map[string]deskDropSavedRecord{}
	}
	w.dropSaved[dropID] = deskDropSavedRecord{
		dir:   dir,
		paths: slices.Clone(paths),
	}
	w.dropSavedOrder = append(w.dropSavedOrder, dropID)
	for len(w.dropSavedOrder) > deskDragOfferMaxEntries {
		evict := w.dropSavedOrder[0]
		w.dropSavedOrder = w.dropSavedOrder[1:]
		delete(w.dropSaved, evict)
	}
}

func (w *deskWatchActive) lookupDropSaved(dropID string) (deskDropSavedRecord, bool) {
	if w == nil || dropID == "" {
		return deskDropSavedRecord{}, false
	}
	w.dropMu.Lock()
	defer w.dropMu.Unlock()
	if w.dropClosed || w.dropSaved == nil {
		return deskDropSavedRecord{}, false
	}
	rec, ok := w.dropSaved[dropID]
	if !ok {
		return deskDropSavedRecord{}, false
	}
	return deskDropSavedRecord{dir: rec.dir, paths: slices.Clone(rec.paths)}, true
}

// cancelActiveDrop 在观看流结束或被 Force 抢占时立即中止该会话所有在途的上传/拉取传输并销毁拖拽令牌（SF-3-3）。
func (w *deskWatchActive) cancelActiveDrop() {
	if w == nil {
		return
	}
	w.dropMu.Lock()
	w.dropClosed = true
	cancel := w.dropCancel
	w.dropCancel = nil
	var pullCancels []context.CancelFunc
	for _, fn := range w.pullCancels {
		pullCancels = append(pullCancels, fn)
	}
	w.pullCancels = nil
	w.dragOffers = nil
	w.dragOrder = nil
	w.dragResetFn = nil
	w.dropSaved = nil
	w.dropSavedOrder = nil
	w.dropMu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, fn := range pullCancels {
		if fn != nil {
			fn()
		}
	}
}

type deskWatchOpenParams struct {
	Desktop           *rpc.DesktopIdentity `json:"desktop"`
	Device            string               `json:"device,omitempty"`
	Width             int                  `json:"width"`
	Height            int                  `json:"height"`
	Codecs            []string             `json:"codecs,omitempty"`
	Display           uint32               `json:"display,omitempty"`
	FPS               uint32               `json:"fps,omitempty"`
	Resolution        uint32               `json:"resolution,omitempty"`
	Force             bool                 `json:"force,omitempty"`
	AutoVirtual       bool                 `json:"autoVirtual,omitempty"`
	VirtualWidth      int                  `json:"virtualWidth,omitempty"`
	VirtualHeight     int                  `json:"virtualHeight,omitempty"`
	VirtualHiDPI      *bool                `json:"virtualHiDPI,omitempty"`
	HideCursor        bool                 `json:"hideCursor,omitempty"`
	Audio             bool                 `json:"audio,omitempty"`
	Clipboard         bool                 `json:"clipboard,omitempty"`
	DragOut           bool                 `json:"dragOut,omitempty"`
	ExcludeWindows    []uint32             `json:"excludeWindows,omitempty"`
	CallerInstanceID  string               `json:"callerInstanceId,omitempty"`
	CallerFingerprint string               `json:"callerFingerprint,omitempty"`
	AllowLoop         bool                 `json:"allowLoop,omitempty"`
}

type deskWatchReadyEvent struct {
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

type deskWatchDragSourceMsg struct {
	Type        string                `json:"type"` // "drag_source" | "drag_source_clear"
	Token       string                `json:"token,omitempty"`
	ChangeCount int64                 `json:"changeCount,omitempty"`
	Items       []desk.DragSourceItem `json:"items,omitempty"`
}

// deskWatchClipboardMsg 在 desk.watch.open 受鉴权双向控制流上传输跨机剪贴板条目（绕过 desktopOperation 缓存与配额）。
type deskWatchClipboardMsg struct {
	Type    string `json:"type"`
	MIME    string `json:"mime,omitempty"`
	DataB64 string `json:"dataB64,omitempty"`
	Hash    string `json:"hash,omitempty"`
	Enabled *bool  `json:"enabled,omitempty"`
}

const (
	deskWatchMaxClientLine = 8 << 20 // 8 MiB（4 MiB PNG 的 Base64 约 5.3 MiB + JSON 封装）
	deskClipboardPollEvery = 350 * time.Millisecond
)

// DeskStatusInfo 是 desk.status RPC 返回的脱敏运行诊断快照（供 posse desk status 与排障使用）。
type DeskStatusInfo struct {
	Supported bool            `json:"supported"`
	Active    bool            `json:"active"`
	Viewer    string          `json:"viewer,omitempty"`
	Locked    bool            `json:"locked"`
	Missing   []string        `json:"missing,omitempty"`
	Route     string          `json:"route,omitempty"`
	Stats     *desk.CastStats `json:"stats,omitempty"`
}

func (d *Daemon) deskStatusRPC(_ context.Context, _ json.RawMessage) (any, error) {
	supported := deskHostSupported(runtime.GOOS, Edition)
	d.desk.mu.Lock()
	active := d.desk.cancel != nil
	viewer := ""
	if active {
		viewer = d.desk.viewer
	}
	locked := d.desk.locked
	missing := slices.Clone(d.desk.missing)
	statsFn := d.desk.statsFn
	d.desk.mu.Unlock()

	info := DeskStatusInfo{
		Supported: supported,
		Active:    active,
		Viewer:    viewer,
		Locked:    locked,
		Missing:   missing,
	}
	if active && statsFn != nil {
		st := statsFn()
		info.Stats = &st
		switch {
		case st.Relay:
			info.Route = "relay"
		case st.Direct:
			info.Route = "direct"
		default:
			info.Route = "connecting"
		}
	}
	return info, nil
}

// deskOpenSettingsRPC 在主机端打开指定的 macOS 系统隐私设置页（仅白名单 screen / accessibility，拦截托管终端调用）。
func (d *Daemon) deskOpenSettingsRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "desk.openSettings"); err != nil {
		return nil, err
	}
	if runtime.GOOS != "darwin" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "system settings deep link is only supported on macOS")
	}
	var p struct {
		Pane string `json:"pane"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	var targetURL string
	switch p.Pane {
	case "screen":
		targetURL = "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"
	case "accessibility":
		targetURL = "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unsupported settings pane: %s", p.Pane)
	}
	if err := exec.Command("open", targetURL).Start(); err != nil {
		return nil, err
	}
	return map[string]any{"opened": p.Pane}, nil
}

// deskRejectTerminalPeer 拒绝托管终端内子进程越权本机发起桌面观看。
func (d *Daemon) deskRejectTerminalPeer(ctx context.Context, method string) error {
	if peerPID, ok := rpc.PeerPID(ctx); ok && peerPID > 0 {
		for _, s := range d.sessionsIn("") {
			if s == nil || !s.Running() {
				continue
			}
			if root := s.Pid(); root > 0 && isDescendantOrSamePID(root, peerPID) {
				return rpc.Errorf(rpc.CodePermissionDenied, "%s is not available from terminal sessions", method)
			}
		}
	}
	return nil
}

// deskWatchOpen 面向 Mac 桌面端的流式远程桌面观看入口：
// 强制要求有效 DesktopIdentity 并挂入 desktopWriter，租约吊销或流断开时立即停采。
// deskWatchRPCError 将 desk 层返回的 mobile.DeskError 转为结构化 *rpc.Error，
// 确保 desk.watch.open 返回的 busy / permission_screen 等错误码在客户端可通过 rpc.Error.Code 精确识别。
func deskWatchRPCError(err error) error {
	if err == nil {
		return nil
	}
	if code, msg, ok := mobile.DeskErrorParts(err); ok {
		return rpc.Errorf(code, "%s", msg)
	}
	return err
}

func (d *Daemon) deskWatchOpen(ctx context.Context, raw json.RawMessage, conn net.Conn, br *bufio.Reader) error {
	if err := d.deskRejectTerminalPeer(ctx, "desk.watch.open"); err != nil {
		return err
	}
	var p deskWatchOpenParams
	if err := rpc.Decode(raw, &p); err != nil {
		return err
	}
	if p.Desktop == nil || p.Desktop.ClientID == "" || p.Desktop.InstanceID != d.instanceID {
		return rpc.Errorf(rpc.CodeReadOnly, "valid desktop identity is required for desk.watch.open")
	}
	if p.Width <= 0 || p.Height <= 0 {
		return rpc.Errorf(rpc.CodeBadRequest, "width and height must be positive")
	}
	callerFP := strings.ToLower(strings.TrimSpace(p.CallerFingerprint))
	if peerFP, ok := directPeerFingerprint(ctx); ok && peerFP != "" {
		callerFP = peerFP
	}
	if err := d.deskCheckReverseLoop(p.CallerInstanceID, callerFP, p.ExcludeWindows, p.AllowLoop); err != nil {
		return err
	}

	c := &d.desktop
	c.mu.Lock()
	c.expireLocked()
	legacy, sess := d.desktopSessionLocked(p.Desktop)
	if !legacy && sess == nil {
		c.mu.Unlock()
		return rpc.Errorf(rpc.CodeReadOnly, "desktop session is not active")
	}
	label := strings.TrimSpace(p.Device)
	if label == "" {
		label = d.desktopLabelLocked(p.Desktop)
	}
	if label == "" {
		label = "Mac"
	}

	watchCtx, cancelWatch := context.WithCancel(ctx)
	writer := &desktopWriter{close: func() { cancelWatch(); _ = conn.Close() }}
	if sess != nil {
		if sess.writers == nil {
			sess.writers = map[*desktopWriter]struct{}{}
		}
		sess.writers[writer] = struct{}{}
	} else {
		if c.writers == nil {
			c.writers = map[*desktopWriter]struct{}{}
		}
		c.writers[writer] = struct{}{}
	}
	c.mu.Unlock()

	defer func() {
		cancelWatch()
		c.mu.Lock()
		if sess != nil {
			delete(sess.writers, writer)
		} else {
			delete(c.writers, writer)
		}
		c.mu.Unlock()
	}()

	secret := make([]byte, 32)
	nonce := make([]byte, 16)
	watchIDRaw := make([]byte, 16)
	_, _ = rand.Read(secret)
	_, _ = rand.Read(nonce)
	_, _ = rand.Read(watchIDRaw)
	watchID := "dw_" + hex.EncodeToString(watchIDRaw)

	hiDPI := true
	if p.VirtualHiDPI != nil {
		hiDPI = *p.VirtualHiDPI
	}
	startReq := deskStartRequest{
		DeskRequest: mobile.DeskRequest{
			Device:     label,
			Secret:     secret,
			Nonce:      nonce,
			LongEdge:   max(p.Width, p.Height),
			Codecs:     p.Codecs,
			Display:    p.Display,
			FPS:        desk.PinnedFPS(int64(p.FPS)),
			Resolution: desk.PinnedResolution(int64(p.Resolution)),
		},
		MaxLongEdge:      5120,
		DirectMaxBitrate: desk.DesktopMaxBitrate,
		Force:            p.Force,
		AutoVirtual:      p.AutoVirtual,
		VirtualWidth:     p.VirtualWidth,
		VirtualHeight:    p.VirtualHeight,
		VirtualHiDPI:     hiDPI,
		HideCursor:       p.HideCursor,
		CaptureAudio:     p.Audio,
		ExcludeWindows:   p.ExcludeWindows,
	}

	var writeMu sync.Mutex
	writeLine := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(deskSubscribeWriteTimeout))
		return json.NewEncoder(conn).Encode(v)
	}

	var nmu sync.Mutex
	var held []mobile.DeskEvent
	readySent := false
	ended := make(chan struct{})
	var endOnce sync.Once
	markEnded := func() { endOnce.Do(func() { close(ended) }) }

	notify := func(e mobile.DeskEvent) {
		nmu.Lock()
		if !readySent {
			// SF-1：ready 首行写入前，包括早期 "end" 在内的所有事件一律入 held 队列，
			// 确保绝不抢在 rpc.WriteResult(conn, readyEv) 之前或与其交错写入。
			held = append(held, e)
			nmu.Unlock()
			return
		}
		nmu.Unlock()
		if watchCtx.Err() == nil || e.Type == "end" {
			_ = writeLine(e)
		}
		if e.Type == "end" {
			markEnded()
		}
	}

	ready, err := d.deskStartEx(watchCtx, startReq, notify)
	if err != nil {
		return deskWatchRPCError(err)
	}

	active := &deskWatchActive{
		watchID:  watchID,
		clientID: p.Desktop.ClientID,
		ready:    ready,
	}
	// SF-1：核对代次一致才写入 d.desk.watch，防止并发抢占时旧会话覆盖新会话句柄。
	d.desk.mu.Lock()
	if d.desk.gen == ready.gen {
		d.desk.watch = active
	}
	d.desk.mu.Unlock()
	defer func() {
		active.cancelActiveDrop()
		d.desk.mu.Lock()
		if d.desk.watch == active {
			d.desk.watch = nil
		}
		d.desk.mu.Unlock()
	}()

	dragOutEnabled := p.DragOut && (runtime.GOOS == "darwin" || d.desk.dragPB != nil)
	readyEv := deskWatchReadyEvent{
		Type:           "ready",
		WatchID:        watchID,
		Port:           ready.Port,
		Codec:          ready.Codec,
		SecretB64:      base64.StdEncoding.EncodeToString(secret),
		NonceB64:       base64.StdEncoding.EncodeToString(nonce),
		TSHost:         ready.TSHost,
		TSPort:         ready.TSPort,
		Relay:          ready.Relay,
		Nack:           true,
		Password:       true,
		FPS:            true,
		Resolution:     true,
		InputExt:       true,
		VirtualDisplay: true,
		Cursor:         p.HideCursor,
		Audio:          p.Audio,
		Clipboard:      p.Clipboard,
		Drop:           true,
		DragOut:        dragOutEnabled,
	}
	if len(ready.RelayToken) > 0 {
		readyEv.RelayTokenB64 = base64.StdEncoding.EncodeToString(ready.RelayToken)
	}
	var cbSync *desk.ClipboardSyncer
	var cbEnabled atomic.Bool
	if p.Clipboard {
		cbEnabled.Store(true)
		cbSync = desk.NewClipboardSyncer(d.desk.clipboard)
		// 在发送 ready 首行之前记录剪贴板初始基线，防止 ready 返回后立刻发生的复制被误吞。
		cbSync.SyncInitial()
	}
	var dragWatcher *desk.DragSourceWatcher
	var dragProbeCh chan struct{}
	if dragOutEnabled {
		dragWatcher = desk.NewDragSourceWatcher(d.desk.dragPB)
		dragWatcher.SyncInitial()
		active.setDragResetFn(dragWatcher.SyncInitial)
		dragProbeCh = make(chan struct{}, 1)
	}

	writeMu.Lock()
	_ = conn.SetWriteDeadline(time.Now().Add(deskSubscribeWriteTimeout))
	rpc.WriteResult(conn, readyEv)
	writeMu.Unlock()

	nmu.Lock()
	readySent = true
	pending := held
	held = nil
	nmu.Unlock()
	for _, ev := range pending {
		if watchCtx.Err() != nil && ev.Type != "end" {
			break
		}
		if err := writeLine(ev); err != nil {
			cancelWatch()
			return nil
		}
		if ev.Type == "end" {
			markEnded()
			break
		}
	}

	cbDone := make(chan struct{})
	if cbSync != nil {
		go func() {
			defer close(cbDone)
			tick := time.NewTicker(deskClipboardPollEvery)
			defer tick.Stop()
			for {
				select {
				case <-watchCtx.Done():
					return
				case <-ended:
					return
				case <-tick.C:
					if !cbEnabled.Load() {
						continue
					}
					item, ok := cbSync.Poll()
					if !ok {
						continue
					}
					msg := deskWatchClipboardMsg{
						Type:    "clipboard",
						MIME:    item.MIME,
						DataB64: base64.StdEncoding.EncodeToString(item.Data),
						Hash:    item.Hash,
					}
					if err := writeLine(msg); err != nil {
						cancelWatch()
						return
					}
				}
			}
		}()
	} else {
		close(cbDone)
	}

	dragDone := make(chan struct{})
	if dragWatcher != nil {
		go func() {
			defer close(dragDone)
			tick := time.NewTicker(deskDragSourcePollEvery)
			defer tick.Stop()
			checkDrag := func() bool {
				// 正在注入本机→远端拖拽时跳过检测，防止自身落盘注入回弹成拖出报价。
				if active.dropActive.Load() {
					return true
				}
				snap, changed := dragWatcher.Poll()
				if !changed {
					return true
				}
				items, approved := desk.BuildDragSourceOffer(snap.Paths)
				if len(items) == 0 {
					if err := writeLine(deskWatchDragSourceMsg{
						Type:        "drag_source_clear",
						ChangeCount: snap.ChangeCount,
					}); err != nil {
						cancelWatch()
						return false
					}
					return true
				}
				var tokRaw [8]byte
				_, _ = rand.Read(tokRaw[:])
				token := "drg_" + hex.EncodeToString(tokRaw[:])
				active.putDragOffer(token, approved, items, time.Now())
				if err := writeLine(deskWatchDragSourceMsg{
					Type:        "drag_source",
					Token:       token,
					ChangeCount: snap.ChangeCount,
					Items:       items,
				}); err != nil {
					cancelWatch()
					return false
				}
				return true
			}
			for {
				select {
				case <-watchCtx.Done():
					return
				case <-ended:
					return
				case <-dragProbeCh:
					if !checkDrag() {
						return
					}
				case <-tick.C:
					if !checkDrag() {
						return
					}
				}
			}
		}()
	} else {
		close(dragDone)
	}

	// SF-1：复用 rpc.Server 传入的 *bufio.Reader 避免丢弃已预读字节，并在返回前收敛读写双协程。
	reader := br
	if reader == nil {
		reader = bufio.NewReaderSize(conn, 64*1024)
	}
	peerClosed := make(chan struct{})
	go func() {
		defer close(peerClosed)
		for {
			line, err := rpc.ReadBoundedLine(reader, deskWatchMaxClientLine)
			if err != nil {
				return
			}
			if len(line) == 0 {
				continue
			}
			var msg deskWatchClipboardMsg
			if json.Unmarshal(line, &msg) != nil {
				continue
			}
			switch msg.Type {
			case "drag_probe":
				if dragProbeCh != nil {
					select {
					case dragProbeCh <- struct{}{}:
					default:
					}
				}
			case "clipboard_toggle":
				if cbSync == nil {
					continue
				}
				if msg.Enabled != nil {
					on := *msg.Enabled
					cbEnabled.Store(on)
					if on {
						// SF-3：恢复同步时以当前系统剪贴板重新建基线，避免暂停期间本地复制内容失步或误推。
						cbSync.SyncInitial()
					}
				}
			case "clipboard":
				if cbSync == nil || !cbEnabled.Load() || watchCtx.Err() != nil {
					continue
				}
				select {
				case <-ended:
					return
				default:
				}
				data, derr := base64.StdEncoding.DecodeString(msg.DataB64)
				if derr != nil || !desk.ValidateClipboardItem(msg.MIME, data) {
					continue
				}
				cbSync.ApplyRemote(desk.ClipboardItem{
					MIME: msg.MIME,
					Data: data,
					Hash: msg.Hash,
				})
			}
		}
	}()

	select {
	case <-ended:
	case <-peerClosed:
		cancelWatch()
	case <-watchCtx.Done():
	}
	cancelWatch()
	_ = conn.Close()
	<-cbDone
	<-dragDone
	<-peerClosed
	return nil
}

func desktopCallerClientID(ctx context.Context) (string, bool) {
	req, ok := ctx.Value(desktopCallContext{}).(desktopRequestContext)
	if !ok || req.identity.ClientID == "" {
		return "", false
	}
	return req.identity.ClientID, true
}

func (d *Daemon) activeDeskWatch(ctx context.Context, watchID string) (*deskWatchActive, error) {
	if watchID == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "watchId is required")
	}
	clientID, ok := desktopCallerClientID(ctx)
	if !ok {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "desktop identity required")
	}
	d.desk.mu.Lock()
	w := d.desk.watch
	d.desk.mu.Unlock()
	if w == nil || w.watchID != watchID {
		return nil, rpc.Errorf(rpc.CodeNotFound, "desktop watch session not found")
	}
	if w.clientID != clientID {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "watch session belongs to another desktop client")
	}
	return w, nil
}

func (d *Daemon) deskWatchPunch(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		WatchID string `json:"watchId"`
		Addr    string `json:"addr"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	w, err := d.activeDeskWatch(ctx, p.WatchID)
	if err != nil {
		return nil, err
	}
	if w.ready.Punch == nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "relay punch unavailable")
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	addr, err := w.ready.Punch(pctx, p.Addr)
	if err != nil {
		return nil, deskWatchRPCError(err)
	}
	return map[string]string{"addr": addr}, nil
}

func (d *Daemon) deskWatchDisplay(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		WatchID string `json:"watchId"`
		ID      uint32 `json:"id"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if p.ID == 0 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "display id is required")
	}
	w, err := d.activeDeskWatch(ctx, p.WatchID)
	if err != nil {
		return nil, err
	}
	if err := w.ready.Display(p.ID); err != nil {
		return nil, deskWatchRPCError(err)
	}
	return map[string]any{"requested": p.ID}, nil
}

func (d *Daemon) deskWatchWindows(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		WatchID string `json:"watchId"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	w, err := d.activeDeskWatch(ctx, p.WatchID)
	if err != nil {
		return nil, err
	}
	res, err := w.ready.Windows(ctx)
	return res, deskWatchRPCError(err)
}

func (d *Daemon) deskWatchWindow(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		WatchID string `json:"watchId"`
		ID      uint32 `json:"id"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if p.ID == 0 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "window id is required")
	}
	w, err := d.activeDeskWatch(ctx, p.WatchID)
	if err != nil {
		return nil, err
	}
	if err := w.ready.Window(p.ID); err != nil {
		return nil, deskWatchRPCError(err)
	}
	return map[string]any{"requested": p.ID}, nil
}

func (d *Daemon) deskWatchFPS(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		WatchID string `json:"watchId"`
		FPS     uint32 `json:"fps"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	w, err := d.activeDeskWatch(ctx, p.WatchID)
	if err != nil {
		return nil, err
	}
	fps := desk.PinnedFPS(int64(p.FPS))
	if err := w.ready.FPS(fps); err != nil {
		return nil, deskWatchRPCError(err)
	}
	return map[string]any{"fps": fps}, nil
}

func (d *Daemon) deskWatchResolution(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		WatchID    string `json:"watchId"`
		Resolution uint32 `json:"resolution"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	w, err := d.activeDeskWatch(ctx, p.WatchID)
	if err != nil {
		return nil, err
	}
	res := desk.PinnedResolution(int64(p.Resolution))
	if err := w.ready.Resolution(ctx, res); err != nil {
		return nil, deskWatchRPCError(err)
	}
	return map[string]any{"resolution": res}, nil
}

func (d *Daemon) deskWatchVirtualDisplay(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		WatchID string `json:"watchId"`
		Width   int    `json:"width"`
		Height  int    `json:"height"`
		HiDPI   bool   `json:"hiDPI"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	w, err := d.activeDeskWatch(ctx, p.WatchID)
	if err != nil {
		return nil, err
	}
	spec := desk.VirtualDisplaySpec{Width: p.Width, Height: p.Height, HiDPI: p.HiDPI}
	if err := w.ready.VirtualDisplay(spec); err != nil {
		return nil, deskWatchRPCError(err)
	}
	return map[string]any{"ok": true}, nil
}

func (d *Daemon) deskWatchMatchMode(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		WatchID string `json:"watchId"`
		Display uint32 `json:"display"`
		Width   int    `json:"width"`
		Height  int    `json:"height"`
		HiDPI   bool   `json:"hiDPI"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	w, err := d.activeDeskWatch(ctx, p.WatchID)
	if err != nil {
		return nil, err
	}
	if err := w.ready.MatchMode(desk.MatchModeRequest{Display: p.Display, Width: p.Width, Height: p.Height, HiDPI: p.HiDPI}); err != nil {
		return nil, deskWatchRPCError(err)
	}
	return map[string]any{"ok": true}, nil
}

func (d *Daemon) deskWatchRestoreMode(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		WatchID         string `json:"watchId"`
		Display         uint32 `json:"display"`
		OnlyIfUnchanged bool   `json:"onlyIfUnchanged"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	w, err := d.activeDeskWatch(ctx, p.WatchID)
	if err != nil {
		return nil, err
	}
	if err := w.ready.RestoreMode(desk.RestoreModeRequest{Display: p.Display, OnlyIfUnchanged: p.OnlyIfUnchanged}); err != nil {
		return nil, deskWatchRPCError(err)
	}
	return map[string]any{"ok": true}, nil
}

// deskWatchRevealDrop 在远端 Mac 的访达中打开本次拖拽落盘目录并高亮选中刚保存的文件。
// 严格禁止接受客户端任意路径：仅允许凭本观看会话记录的 dropId（经 os.OpenRoot 核验非软链）或默认落盘目录拉起 open。
func (d *Daemon) deskWatchRevealDrop(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "desk.watch.revealDrop"); err != nil {
		return nil, err
	}
	if runtime.GOOS != "darwin" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "reveal in Finder is only supported on macOS")
	}
	var p struct {
		WatchID string `json:"watchId"`
		DropID  string `json:"dropId,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	w, err := d.activeDeskWatch(ctx, p.WatchID)
	if err != nil {
		return nil, err
	}

	d.desk.mu.Lock()
	dropDirOverride := d.desk.dropDir
	revealFn := d.desk.revealDropFn
	d.desk.mu.Unlock()

	var args []string
	if rec, ok := w.lookupDropSaved(strings.TrimSpace(p.DropID)); ok && rec.dir != "" {
		if root, rerr := os.OpenRoot(rec.dir); rerr == nil {
			valid := make([]string, 0, len(rec.paths))
			for _, abs := range rec.paths {
				base := filepath.Base(abs)
				if base == "" || base == "." || base == ".." || filepath.Dir(abs) != rec.dir {
					continue
				}
				if fi, lerr := root.Lstat(base); lerr == nil && fi.Mode()&os.ModeSymlink == 0 {
					valid = append(valid, filepath.Join(rec.dir, base))
				}
			}
			_ = root.Close()
			if len(valid) > 0 {
				args = append([]string{"-R", "--"}, valid...)
			} else {
				args = []string{"--", rec.dir}
			}
		}
	}
	if len(args) == 0 {
		dir := strings.TrimSpace(dropDirOverride)
		if dir == "" {
			dir, err = desk.DefaultDropDir()
			if err != nil {
				return nil, rpc.Errorf(rpc.CodeInternal, "resolve drop directory: %v", err)
			}
		}
		if fi, serr := os.Stat(dir); serr != nil || !fi.IsDir() {
			return nil, rpc.Errorf(rpc.CodeNotFound, "drop directory does not exist")
		}
		args = []string{"--", dir}
	}

	if revealFn != nil {
		if err := revealFn(args); err != nil {
			return nil, err
		}
		return map[string]any{"opened": true}, nil
	}
	if err := exec.Command("open", args...).Start(); err != nil {
		return nil, err
	}
	return map[string]any{"opened": true}, nil
}
