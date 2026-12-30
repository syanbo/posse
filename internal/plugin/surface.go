package plugin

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
	MemoryKB     uint64 `json:"memoryKB,omitempty"`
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

// SurfaceBanner 描述画布底栏可选提示条（例如 USB 真机 L1 只读观看与启用点控引导）。
type SurfaceBanner struct {
	Text        string `json:"text"`
	ActionID    string `json:"actionId,omitempty"`
	ActionLabel string `json:"actionLabel,omitempty"`
	ToolKind    string `json:"toolKind,omitempty"`
	Tone        string `json:"tone,omitempty"` // "", "info", "warning"
}

// SurfaceOpenResult 是插件对 surface.open 的回复；若需要 SHM，插件紧随其后经 SCM_RIGHTS 发送匿名 SHM FD。
type SurfaceOpenResult struct {
	SessionID         string          `json:"sessionId"`
	SHMGen            uint64          `json:"shmGen"`
	Width             int             `json:"width"`
	Height            int             `json:"height"`
	Orientation       int             `json:"orientation"`
	DisplayBadge      string          `json:"displayBadge,omitempty"` // 如 iPhone Duo 的外屏/内屏标识
	Foldable          bool            `json:"foldable,omitempty"`
	FoldPose          string          `json:"foldPose,omitempty"`  // "closed", "half", "open"
	FoldAngle         float64         `json:"foldAngle,omitempty"` // 0..180 度
	FoldAxis          string          `json:"foldAxis,omitempty"`  // "vertical", "horizontal"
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
	ActionBanner      *SurfaceBanner  `json:"actionBanner,omitempty"`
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
	Foldable              *bool                 `json:"foldable,omitempty"`
	FoldPose              string                `json:"foldPose,omitempty"`
	FoldAngle             *float64              `json:"foldAngle,omitempty"`
	FoldAxis              string                `json:"foldAxis,omitempty"`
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
	ActionBanner          *SurfaceBanner        `json:"actionBanner,omitempty"`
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
	Phase       string   `json:"phase,omitempty"` // "", "began", "changed", "ended", "canceled"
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

// SurfacePresentEvent 由插件主动推送，请求本机 Posse 桌面端打开并聚焦指定设备的 L3 画布窗口。
type SurfacePresentEvent struct {
	DeviceID string `json:"deviceId"`
	Name     string `json:"name,omitempty"`
	Platform string `json:"platform,omitempty"`
	Kind     string `json:"kind,omitempty"`
}

// CaptureResult 是截图或录屏结果，供宿主弹出 6 秒可拖拽预览浮卡。
type CaptureResult struct {
	SessionID string `json:"sessionId"`
	Kind      string `json:"kind"` // "screenshot", "recording"
	Path      string `json:"path"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
}
