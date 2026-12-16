package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// DeviceInfo 是 L3 设备画布插件上报的统一设备元数据。
type DeviceInfo struct {
	PluginID     string `json:"pluginId"`
	Platform     string `json:"platform"` // "android", "ios", etc.
	ID           string `json:"id"`       // serial / UDID
	ManagedID    string `json:"managedId,omitempty"`
	Name         string `json:"name"`
	Alias        string `json:"alias,omitempty"`
	Model        string `json:"model,omitempty"`
	OSVersion    string `json:"osVersion,omitempty"`
	State        string `json:"state"` // "online", "booted", "shutdown", "unauthorized", "offline"
	Kind         string `json:"kind"`  // "usb", "wifi", "simulator", "emulator"
	Connected    bool   `json:"connected"`
	Controllable bool   `json:"controllable"`
	Offline      bool   `json:"offline,omitempty"`
	LastSeen     int64  `json:"lastSeen,omitempty"`
	StatusHint   string `json:"statusHint,omitempty"`
	StateKey     string `json:"stateKey,omitempty"` // 独立窗口位置记忆键，兼容既有 android-mirror-/ios-mirror-
}

// SurfaceOpenParams 发起 L3 设备画布会话的参数。
type SurfaceOpenParams struct {
	PluginID string  `json:"pluginId,omitempty"`
	DeviceID string  `json:"deviceId"`
	SHMPath  string  `json:"shmPath,omitempty"` // 宿主创建的临时 SHM 路径，插件打开后宿主立即 unlink
	MaxSize  int     `json:"maxSize,omitempty"`
	FPS      int     `json:"fps,omitempty"`
	Bitrate  float64 `json:"bitrate,omitempty"`
}

// ToolbarItem 描述设备画布工具栏或溢出菜单中的标准动作项。
type ToolbarItem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	TitleZh  string `json:"titleZh,omitempty"`
	Icon     string `json:"icon,omitempty"`
	Group    string `json:"group,omitempty"` // "primary", "overflow", "status"
	Active   bool   `json:"active,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
	ToolKind string `json:"toolKind,omitempty"` // "", "prefs", "files", "proxy", "hotspot", "apps", "pair"
}

// SurfaceDropSpec 描述该设备画布支持的文件拖放热区行为（保留 Android 双热区毛玻璃与 iOS .app 目录包差异）。
type SurfaceDropSpec struct {
	Enabled         bool   `json:"enabled"`
	DualZones       bool   `json:"dualZones,omitempty"`  // Android 上半屏相册 / 下半屏下载
	AcceptDirs      bool   `json:"acceptDirs,omitempty"` // iOS 模拟器接受 .app 目录包
	TopZoneLabel    string `json:"topZoneLabel,omitempty"`
	BottomZoneLabel string `json:"bottomZoneLabel,omitempty"`
}

// SurfaceOpenResult 是插件对 surface.open 的回复；若需要 SHM，插件紧随其后经 SCM_RIGHTS 发送匿名 SHM FD。
type SurfaceOpenResult struct {
	SessionID         string          `json:"sessionId"`
	SHMGen            uint64          `json:"shmGen"`
	Width             int             `json:"width"`
	Height            int             `json:"height"`
	Orientation       int             `json:"orientation"`
	DisplayBadge      string          `json:"displayBadge,omitempty"` // 如 iPhone Duo 的外屏/内屏标识
	ToolbarLayout     string          `json:"toolbarLayout,omitempty"`
	Toolbar           []ToolbarItem   `json:"toolbar,omitempty"`
	Drop              SurfaceDropSpec `json:"drop,omitzero"`
	SupportsPinch     bool            `json:"supportsPinch,omitempty"`
	SupportsTilt      bool            `json:"supportsTilt,omitempty"`
	SupportsClipboard bool            `json:"supportsClipboard,omitempty"`
	SupportsAudio     bool            `json:"supportsAudio,omitempty"`
	AudioOn           bool            `json:"audioOn,omitempty"`
	AudioVolume       int             `json:"audioVolume,omitempty"`
	DeviceVolume      int             `json:"deviceVolume,omitempty"`
	DeviceVolumeMax   int             `json:"deviceVolumeMax,omitempty"`
	ClipboardMode     string          `json:"clipboardMode,omitempty"` // "bidirectional", "send", "receive", "off"
	TouchFeedback     bool            `json:"touchFeedback,omitempty"`
	ShowDeviceTouches bool            `json:"showDeviceTouches,omitempty"`
	DisplayOff        bool            `json:"displayOff,omitempty"`
	EncoderName       string          `json:"encoderName,omitempty"`
	QualityPreset     string          `json:"qualityPreset,omitempty"`
	ProxyActive       bool            `json:"proxyActive,omitempty"`
}

// SurfaceState 由插件主动推送的画布运行状态。
type SurfaceState struct {
	SessionID             string                `json:"sessionId"`
	Ready                 bool                  `json:"ready"`
	Disconnected          bool                  `json:"disconnected,omitempty"`
	Reconnecting          bool                  `json:"reconnecting,omitempty"`
	FPS                   *float64              `json:"fps,omitempty"`
	Width                 int                   `json:"width,omitempty"`
	Height                int                   `json:"height,omitempty"`
	Orientation           int                   `json:"orientation"`
	DisplayBadge          string                `json:"displayBadge,omitempty"`
	ScreenState           string                `json:"screenState,omitempty"` // "normal", "off", "waking", "protected"
	DisplayOff            *bool                 `json:"displayOff,omitempty"`
	AudioOn               *bool                 `json:"audioOn,omitempty"`
	AudioVolume           *int                  `json:"audioVolume,omitempty"`
	AudioError            *string               `json:"audioError,omitempty"`
	DeviceVolume          *int                  `json:"deviceVolume,omitempty"`
	DeviceVolumeMax       *int                  `json:"deviceVolumeMax,omitempty"`
	Recording             *bool                 `json:"recording,omitempty"`
	RecordingElapsedSec   int                   `json:"recordingElapsedSec,omitempty"`
	ClipboardMode         string                `json:"clipboardMode,omitempty"`
	ClipboardText         string                `json:"clipboardText,omitempty"`
	ClipboardSeq          uint64                `json:"clipboardSeq,omitempty"`
	TouchFeedback         *bool                 `json:"touchFeedback,omitempty"`
	ShowDeviceTouches     *bool                 `json:"showDeviceTouches,omitempty"`
	ProxyActive           *bool                 `json:"proxyActive,omitempty"`
	BusyMessage           string                `json:"busyMessage,omitempty"`
	BusyProgress          float64               `json:"busyProgress,omitempty"` // 0..1 进度，<0 为不确定进度
	CanCancel             bool                  `json:"canCancel,omitempty"`
	StatusMessage         string                `json:"statusMessage,omitempty"`
	SettingsNeedReconnect *bool                 `json:"settingsNeedReconnect,omitempty"`
	QualityFallback       string                `json:"qualityFallback,omitempty"`
	EncoderName           string                `json:"encoderName,omitempty"`
	AIActive              *bool                 `json:"aiActive,omitempty"`
	Throttle              *SurfaceThrottleState `json:"throttle,omitempty"`
	Error                 string                `json:"error,omitempty"`
	Toolbar               []ToolbarItem         `json:"toolbar,omitempty"`
}

// SurfaceThrottleState 表示当前设备弱网模拟的生效配置与实时吞吐。
type SurfaceThrottleState struct {
	Active      bool   `json:"active"`
	Preset      string `json:"preset"`
	DownKBps    int    `json:"downKBps,omitempty"`
	UpKBps      int    `json:"upKBps,omitempty"`
	LatencyMs   int    `json:"latencyMs,omitempty"`
	JitterMs    int    `json:"jitterMs,omitempty"`
	DropPct     int    `json:"dropPct,omitempty"`
	Offline     bool   `json:"offline,omitempty"`
	Upstream    string `json:"upstream,omitempty"`
	DownRateBps int64  `json:"downRateBps,omitempty"`
	UpRateBps   int64  `json:"upRateBps,omitempty"`
	ActiveConns int    `json:"activeConns,omitempty"`
}

// SurfaceInput 表示宿主向设备插件发送的标准化交互输入。
type SurfaceInput struct {
	SessionID   string   `json:"sessionId"`
	Kind        string   `json:"kind"` // "touch", "scroll", "key", "keyup", "text", "paste", "paste_image", "drop", "cancel_busy"
	Action      string   `json:"action,omitempty"`
	PointerID   int      `json:"pointerId,omitempty"`
	X           int      `json:"x,omitempty"`
	Y           int      `json:"y,omitempty"`
	Width       int      `json:"width,omitempty"`
	Height      int      `json:"height,omitempty"`
	DeltaX      float64  `json:"deltaX,omitempty"`
	DeltaY      float64  `json:"deltaY,omitempty"`
	Precise     bool     `json:"precise,omitempty"`
	Momentum    bool     `json:"momentum,omitempty"`
	Key         string   `json:"key,omitempty"`
	Mods        uint32   `json:"mods,omitempty"`
	Repeat      bool     `json:"repeat,omitempty"`
	Text        string   `json:"text,omitempty"`
	ImageBase64 string   `json:"imageBase64,omitempty"`
	Paths       []string `json:"paths,omitempty"`
	DropZone    string   `json:"dropZone,omitempty"` // "top", "bottom", ""
	AgentEpoch  uint64   `json:"agentEpoch,omitempty"`
}

// SurfaceCursor 用于宿主在设备画布上叠加绘制 Agent 操控时的虚拟点击/滑动光标。
type SurfaceCursor struct {
	SessionID  string `json:"sessionId"`
	Kind       string `json:"kind"` // "tap", "swipe", "clear"
	X1         int    `json:"x1"`
	Y1         int    `json:"y1"`
	X2         int    `json:"x2,omitempty"`
	Y2         int    `json:"y2,omitempty"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	DurationMs int    `json:"durationMs,omitempty"`
}

// CaptureResult 是截图或录屏结果，供宿主弹出 6 秒可拖拽预览浮卡。
type CaptureResult struct {
	SessionID string `json:"sessionId"`
	Kind      string `json:"kind"` // "screenshot", "recording"
	Path      string `json:"path"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
}

// ApprovalDecision 表示用户对 Agent 操控设备请求的决策。
type ApprovalDecision string

const (
	ApproveOnce    ApprovalDecision = "allow_once"
	ApproveSession ApprovalDecision = "allow_session" // 绑定发起请求的终端会话，退出或人工点击画布即刻归还
	ApproveDeny    ApprovalDecision = "deny"
)

// ApprovalRequest 表示挂起等待桌面底部轻审批条确认的 Agent 设备操控请求。
type ApprovalRequest struct {
	ID         string `json:"id"`
	PluginID   string `json:"pluginId"`
	DeviceID   string `json:"deviceId"`
	TerminalID string `json:"terminalId,omitempty"`
	Summary    string `json:"summary"`
	CreatedAt  int64  `json:"createdAt"`
}

// ApprovalGate 在 possed 侧统一保管所有设备插件的 Agent 审批锁（不信任插件自行放行）。
type ApprovalGate struct {
	mu           sync.Mutex
	nextID       uint64
	sessionAllow map[string]string // deviceKey -> boundTerminalID
	pending      map[string]*pendingApproval
	writerEpochs map[string]uint64
}

type pendingApproval struct {
	req ApprovalRequest
	ch  chan ApprovalDecision
}

func NewApprovalGate() *ApprovalGate {
	return &ApprovalGate{
		sessionAllow: map[string]string{},
		pending:      map[string]*pendingApproval{},
		writerEpochs: map[string]uint64{},
	}
}

func deviceKey(pluginID, deviceID string) string { return pluginID + ":" + deviceID }

// ReclaimControl 当用户手动点击设备画布或关联终端退出时推进 writerEpoch 并收回本会话自动放行。
// 当 deviceID 非空时同步回收通配键（pluginID:""），防止不带 -s/-u 的命令绕过人工接管；
// 当 deviceID 为空时回收该插件下全部设备的会话放行与待审批请求。
func (g *ApprovalGate) ReclaimControl(pluginID, deviceID string) uint64 {
	key := deviceKey(pluginID, deviceID)
	g.mu.Lock()
	defer g.mu.Unlock()
	revokeKey := func(k string) {
		delete(g.sessionAllow, k)
		g.writerEpochs[k]++
		if p, ok := g.pending[k]; ok {
			delete(g.pending, k)
			select {
			case p.ch <- ApproveDeny:
			default:
			}
		}
	}
	if deviceID == "" {
		prefix := pluginID + ":"
		keys := map[string]bool{key: true}
		for k := range g.sessionAllow {
			if strings.HasPrefix(k, prefix) {
				keys[k] = true
			}
		}
		for k := range g.pending {
			if strings.HasPrefix(k, prefix) {
				keys[k] = true
			}
		}
		for k := range keys {
			revokeKey(k)
		}
		return g.writerEpochs[key]
	}
	revokeKey(key)
	revokeKey(deviceKey(pluginID, ""))
	return g.writerEpochs[key]
}

// OnTerminalExit 在终端退出时撤销其持有的全部本会话设备自动放行。
func (g *ApprovalGate) OnTerminalExit(terminalID string) {
	if terminalID == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, tid := range g.sessionAllow {
		if tid == terminalID {
			delete(g.sessionAllow, k)
			g.writerEpochs[k]++
		}
	}
}

// WriterEpoch 返回指定设备当前写者代次。
func (g *ApprovalGate) WriterEpoch(pluginID, deviceID string) uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.writerEpochs[deviceKey(pluginID, deviceID)]
}

// Pending 返回当前所有等待用户决策的审批请求。
func (g *ApprovalGate) Pending() []ApprovalRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]ApprovalRequest, 0, len(g.pending))
	for _, p := range g.pending {
		out = append(out, p.req)
	}
	return out
}

// Decide 由桌面控制窗口提交用户决策。
func (g *ApprovalGate) Decide(requestID string, decision ApprovalDecision) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key, p := range g.pending {
		if p.req.ID == requestID {
			delete(g.pending, key)
			if decision == ApproveSession && p.req.TerminalID != "" {
				g.sessionAllow[key] = p.req.TerminalID
			}
			select {
			case p.ch <- decision:
			default:
			}
			return nil
		}
	}
	return fmt.Errorf("approval request %q not found", requestID)
}

// ErrNoWindow 表示审批策略需要用户确认，但当前无活跃本机控制窗口（快速失败，不盲等超时）。
var ErrNoWindow = errors.New("no_window: open the Posse desktop window to approve device control")

// ErrApprovalBusy 表示同设备已有另一条待审批请求。
var ErrApprovalBusy = errors.New("another device control request is awaiting approval")

// ErrApprovalDenied 表示用户拒绝或人工接管取消了操控请求。
var ErrApprovalDenied = errors.New("device control request was denied")

// Authorize 检查或挂起等待设备操控授权。hasControlWindow 为 false 且未获本会话授权时立即返回 ErrNoWindow。
func (g *ApprovalGate) Authorize(ctx context.Context, pluginID, deviceID, terminalID, summary string, hasControlWindow bool, notify func(ApprovalRequest)) (ApprovalDecision, uint64, error) {
	key := deviceKey(pluginID, deviceID)
	g.mu.Lock()
	if terminalID != "" && g.sessionAllow[key] == terminalID {
		epoch := g.writerEpochs[key]
		g.mu.Unlock()
		return ApproveSession, epoch, nil
	}
	if !hasControlWindow {
		g.mu.Unlock()
		return ApproveDeny, 0, ErrNoWindow
	}
	if _, exists := g.pending[key]; exists {
		g.mu.Unlock()
		return ApproveDeny, 0, ErrApprovalBusy
	}
	g.nextID++
	req := ApprovalRequest{
		ID:         fmt.Sprintf("apr_%d", g.nextID),
		PluginID:   pluginID,
		DeviceID:   deviceID,
		TerminalID: terminalID,
		Summary:    summary,
		CreatedAt:  time.Now().Unix(),
	}
	p := &pendingApproval{req: req, ch: make(chan ApprovalDecision, 1)}
	g.pending[key] = p
	g.mu.Unlock()

	if notify != nil {
		notify(req)
	}

	select {
	case dec := <-p.ch:
		g.mu.Lock()
		epoch := g.writerEpochs[key]
		g.mu.Unlock()
		if dec == ApproveDeny {
			return dec, epoch, ErrApprovalDenied
		}
		return dec, epoch, nil
	case <-ctx.Done():
		g.mu.Lock()
		if g.pending[key] == p {
			delete(g.pending, key)
		}
		g.mu.Unlock()
		return ApproveDeny, 0, ctx.Err()
	}
}
