package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// uiState 是只有界面关心的状态，存在 $POSSE_HOME/ui.json：放进常驻进程要改协议，
// 而重启常驻进程会断掉所有终端。
type uiState struct {
	AndroidMirrors          map[string]json.RawMessage `json:"androidMirrors,omitempty"`
	AndroidDockWidth        float32                    `json:"androidDockWidth,omitempty"`        // 最右侧 Android 停靠栏的宽度，0 表示默认
	SurfaceDockWidth        float32                    `json:"surfaceDockWidth,omitempty"`        // 最右侧通用设备停靠栏的宽度，0 表示默认（兼容回退 AndroidDockWidth）
	Selected                string                     `json:"selected,omitempty"`                // 侧栏上次选中的一项，下次打开时选回来
	ProjectOrder            []string                   `json:"projectOrder,omitempty"`            // 侧栏里项目的顺序，拖动调整
	ScheduleOrder           []string                   `json:"scheduleOrder,omitempty"`           // 定时任务列表的顺序（连旧版常驻进程时本地兜底持久化）
	RightPanel              string                     `json:"rightPanel,omitempty"`              // 右侧开着的浮层面板：panelUsage、panelImages、panelCheat 或空
	FilesPanel              bool                       `json:"filesPanel,omitempty"`              // 旧版不分项目的文件栏开关，读到后记到当前项目上
	FilesPanelWidth         float32                    `json:"filesPanelWidth,omitempty"`         // 文件栏的宽度，0 表示默认
	FilesPanelHistory       bool                       `json:"filesPanelHistory,omitempty"`       // 旧版：文件栏顶上选的是"历史"，读到后换成 FilesPanelTab
	FilesPanelTab           string                     `json:"filesPanelTab,omitempty"`           // 文件栏顶上选的页签：tabHistory、tabSkills，空是"文件"
	SkillsPanelSub          int                        `json:"skillsPanelSub,omitempty"`          // 文件栏第 3 页签的子分段：0 技能、1 指令、2 记忆
	FilesPanelShared        bool                       `json:"filesPanelShared,omitempty"`        // 文件栏开关所有项目共用（记在 FilesPanelOn），不按项目记
	DoubleShift             bool                       `json:"doubleShift,omitempty"`             // 双击 ⇧ 打开随处搜索
	FilesPanelOn            bool                       `json:"filesPanelOn,omitempty"`            // 共用时文件栏开着
	SidebarHidden           bool                       `json:"sidebarHidden,omitempty"`           // 左边的侧栏收起了
	SessionButtonsHidden    bool                       `json:"sessionButtonsHidden,omitempty"`    // 终端右上角的会话按钮收成了右边缘的把手
	SidebarWidth            float32                    `json:"sidebarWidth,omitempty"`            // 侧栏的宽度，0 表示默认
	ProjectMetaHidden       bool                       `json:"projectMetaHidden,omitempty"`       // 侧栏的项目行不显示分支和路径，只留名字
	SidebarGroup            string                     `json:"sidebarGroup,omitempty"`            // 侧栏的看法：空是按项目，sidebarByStatus 是运行中的会话平铺
	CollapsedSections       []string                   `json:"collapsedSections,omitempty"`       // 工作台侧栏收起的项目（含草稿项目）ID
	GroupChatsCollapsed     bool                       `json:"groupChatsCollapsed,omitempty"`     // 工作台侧栏置顶「群聊」分组是否收起
	TopTiles                []string                   `json:"topTiles,omitempty"`                // 旧版全局页面和固定工作区的混合顺序
	NavigationOrder         []string                   `json:"navigationOrder,omitempty"`         // 全局导航顺序
	HostOrder               []string                   `json:"hostOrder,omitempty"`               // 左侧导航栏远端主机的显示顺序（只存在本机 ui.json）
	DisconnectedHosts       []string                   `json:"disconnectedHosts,omitempty"`       // 用户主动断开的远端主机 ID（只存在本机 ui.json），重启后仍保持已断开直到显式重连
	PinnedWorkspaces        []string                   `json:"pinnedWorkspaces,omitempty"`        // 旧的固定工作区，不再显示；迁移和分主机状态仍保留
	LastWorkspace           string                     `json:"lastWorkspace,omitempty"`           // 工作区模块上次选择，聊天单独恢复
	WorkspaceMetaHidden     bool                       `json:"workspaceMetaHidden,omitempty"`     // 侧栏项目下面的工作区行不显示分支，只留名字
	LogPanel                bool                       `json:"logPanel,omitempty"`                // 旧版不分项目的日志浮层开关，读到后记到当前项目上
	LogPanelHeight          float32                    `json:"logPanelHeight,omitempty"`          // Git 日志浮层的高度，0 表示默认
	BranchPopWidth          float32                    `json:"branchPopWidth,omitempty"`          // 分支弹窗的宽度，0 表示默认
	PushListWidth           float32                    `json:"pushListWidth,omitempty"`           // 推送对话框里提交列表的宽度，0 表示默认
	GitInTabBar             bool                       `json:"gitInTabBar,omitempty"`             // 分支按钮和 Git 日志开关放在标签栏右端（原来的位置），默认在底部状态栏左端
	CompareSplit            float32                    `json:"compareSplit,omitempty"`            // 分支比较上一栏占的比例，0 表示各一半
	StashSplit              float32                    `json:"stashSplit,omitempty"`              // 储藏分页上方储藏列表占的比例，0 表示各一半
	DiffSplit               float32                    `json:"diffSplit,omitempty"`               // diff 左右对照时旧版一侧占的比例，0 表示各一半
	DiffExpandUnchanged     bool                       `json:"diffExpandUnchanged,omitempty"`     // diff 默认展开未更改的片段，默认关闭（折叠）
	LogRefsWidth            float32                    `json:"logRefsWidth,omitempty"`            // 日志左边分支树的宽度，0 表示默认
	LogDetailWidth          float32                    `json:"logDetailWidth,omitempty"`          // 日志、逐行追溯右边提交详情的宽度，0 表示默认
	MobileAddress           string                     `json:"mobileAddress,omitempty"`           // 配对手机时写进配对码的地址，空是自动（Tailscale 或局域网）
	MobileAddressBuiltIn    bool                       `json:"mobileAddressBuiltIn,omitempty"`    // MobileAddress 来自内置 Tailscale，换 IP 或下线时自动跟随/回退
	MobileAddresses         []string                   `json:"mobileAddresses,omitempty"`         // 用过的自定义地址，配对对话框里可选
	FontSize                float32                    `json:"fontSize,omitempty"`                // 终端字号，0 表示默认
	TermFont                string                     `json:"termFont,omitempty"`                // 终端字体，空表示默认
	EditorFont              string                     `json:"editorFont,omitempty"`              // 编辑器字体，空表示默认
	EditorFontSize          float32                    `json:"editorFontSize,omitempty"`          // 编辑器字号，0 表示默认（旧版跟着终端小一号）
	TermWeight              int                        `json:"termWeight,omitempty"`              // 终端正文的字重，0 表示默认（400）
	TermBoldWeight          int                        `json:"termBoldWeight,omitempty"`          // 终端粗体的字重，0 表示比正文重 200、至少 600
	TermLineHeight          float32                    `json:"termLineHeight,omitempty"`          // 终端行高，字体自身行高的倍数，0 表示 1
	TermSmooth              bool                       `json:"termSmooth,omitempty"`              // 终端用系统的字体平滑画字（更粗），默认不用
	TermCopyOnSelect        bool                       `json:"termCopyOnSelect,omitempty"`        // 终端里选中文字松手就复制到剪贴板，默认不复制
	TermInlineImagesOff     bool                       `json:"termInlineImagesOff,omitempty"`     // 关闭终端内联图片（Kitty 图形协议），默认开启
	LinkClickOpens          bool                       `json:"linkClickOpens,omitempty"`          // 终端里单击链接直接打开、Cmd+点击弹卡片，默认反过来
	LinkSwapSystem          bool                       `json:"linkSwapSystem,omitempty"`          // 终端链接直接打开（Posse 里）和交给系统（浏览器、默认程序）的按法互换
	NotifyOff               bool                       `json:"notifyOff,omitempty"`               // 不发 agent 和任务的系统通知
	BadgeOff                bool                       `json:"badgeOff,omitempty"`                // Dock 图标上不显示待处理和未读的数
	CloseNoConfirm          bool                       `json:"closeNoConfirm,omitempty"`          // 关闭还有程序在运行的会话或终端时不再确认
	EditorWeight            int                        `json:"editorWeight,omitempty"`            // 编辑器的字重，0 表示默认（400）
	EditorBoldWeight        int                        `json:"editorBoldWeight,omitempty"`        // 编辑器粗体（Markdown 标题、加粗）的字重，规则同终端
	EditorLineHeight        float32                    `json:"editorLineHeight,omitempty"`        // 编辑器行高，字号的倍数，0 表示 1.5
	EditorSmooth            bool                       `json:"editorSmooth,omitempty"`            // 编辑器用系统的字体平滑画字（更粗），默认不用
	AutoSave                bool                       `json:"autoSave,omitempty"`                // 自动保存打开的文本文件，默认关闭
	AutoSaveBlurOff         bool                       `json:"autoSaveBlurOff,omitempty"`         // 关闭离开编辑器或切换应用时自动保存（开启自动保存时默认生效）
	AutoSaveIdleOff         bool                       `json:"autoSaveIdleOff,omitempty"`         // 关闭停止编辑后自动保存（开启自动保存时默认生效）
	AutoSaveIdleSec         int                        `json:"autoSaveIdleSec,omitempty"`         // 停止编辑后自动保存的秒数，0 表示默认 3 秒
	UsageRemaining          bool                       `json:"usageRemaining,omitempty"`          // 底栏的套餐用量显示剩余，而不是已用
	UsageCompact            bool                       `json:"usageCompact,omitempty"`            // 底栏的套餐用量简洁模式：隐藏窗口标签，紧凑并排显示比例
	UsageOrder              []string                   `json:"usageOrder,omitempty"`              // 套餐用量里各家 agent 的显示顺序（底栏和浮层共用），拖动调整
	ImageCheckerOff         bool                       `json:"imageCheckerOff,omitempty"`         // 图片预览的透明处不铺棋盘格
	UsageSkillsOnly         bool                       `json:"usageSkillsOnly,omitempty"`         // "技能与工具"面板只看技能和 MCP，不列命令行程序
	CheatTab                int                        `json:"cheatTab,omitempty"`                // "命令速查"面板选的页签（cheatTabs 的下标）
	UsageWebOnly            bool                       `json:"usageWebOnly,omitempty"`            // "技能与工具"面板只看网址
	HistoryByFolder         bool                       `json:"historyByFolder,omitempty"`         // 历史页的会话按文件夹分组，而不是按时间
	ChangesByDir            bool                       `json:"changesByDir,omitempty"`            // 文件栏改动页的文件按目录排成树，而不是平铺
	IconSize                float32                    `json:"iconSize,omitempty"`                // 图标大小（iconSizes 的一档），0 表示默认
	Theme                   string                     `json:"theme,omitempty"`                   // 窗口的深浅："light"、"dark"，空是跟随系统
	ThemeLight              string                     `json:"themeLight,omitempty"`              // 浅色模式选用的内置或 L0 插件主题 ID，空为内置默认
	ThemeDark               string                     `json:"themeDark,omitempty"`               // 深色模式选用的内置或 L0 插件主题 ID，空为内置默认
	ThemeSplit              bool                       `json:"themeSplit,omitempty"`              // 是否在设置页分别指定浅色与深色主题（关闭时按家族一键联动）
	ThemeAccent             string                     `json:"themeAccent,omitempty"`             // 可选强调色覆盖（#RRGGBB），空表示跟随主题默认强调色
	ThemeMaterial           string                     `json:"themeMaterial,omitempty"`           // 窗口背景材质：空/"solid"（纯色）、"glass"（液态玻璃）、"native"（系统毛玻璃）
	PaneDensity             string                     `json:"paneDensity,omitempty"`             // 终端与分栏密度：空/"compact"（紧凑贴边）、"comfortable"（舒展圆角留白）
	InactivePaneDim         bool                       `json:"inactivePaneDim,omitempty"`         // 分栏时柔和压暗非聚焦窗格
	ThemeSyncClaude         bool                       `json:"themeSyncClaude,omitempty"`         // 是否将明暗主题自动同步到 Claude Code CLI（dark-ansi / light-ansi）
	UISmooth                bool                       `json:"uiSmooth,omitempty"`                // 界面文字用系统的字体平滑（更粗），默认不用
	UIFont                  string                     `json:"uiFont,omitempty"`                  // 界面字体预设：空为内置 Geist + 苹方，"system" 退回系统默认字体
	UIFontSize              float32                    `json:"uiFontSize,omitempty"`              // 界面正文字号，0 表示默认
	UIWeight                int                        `json:"uiWeight,omitempty"`                // 界面正文字重，0 表示默认
	UIBoldWeight            int                        `json:"uiBoldWeight,omitempty"`            // 界面标题的字重，0 表示默认
	UpdateCheckedAt         time.Time                  `json:"updateCheckedAt,omitzero"`          // 上次成功检查更新的时间，距今满 6 小时才自动再查
	UpdateDismissed         string                     `json:"updateDismissed,omitempty"`         // 在侧栏关掉了这个版本的"已就绪"卡片
	PosseSkillsPrompted     string                     `json:"posseSkillsPrompted,omitempty"`     // 在侧栏关掉了这一版 Posse 技能的安装提示（skills.PosseVersion）
	DisabledPosseSkills     []string                   `json:"disabledPosseSkills,omitempty"`     // 用户在设置页主动关闭的 Posse 核心内置技能名
	PosseSyncClaudeOff      bool                       `json:"posseSyncClaudeOff,omitempty"`      // 默认 false（开启）：是否关闭 ~/.claude/skills 的 Posse 核心技能相对软链同步
	PosseSyncAntigravityOff bool                       `json:"posseSyncAntigravityOff,omitempty"` // 默认 false（开启）：是否关闭 ~/.gemini/config/skills 的 Posse 核心技能相对软链同步
	// GitConsoleCleared 是旧版在 Git 操作记录里点清空的时间（当时不分项目），更早的记录都不再显示
	GitConsoleCleared time.Time `json:"gitConsoleCleared,omitzero"`
	// GitConsoleClearedAt 是各项目在操作记录里点清空的时间，键是项目 ID，更早的不再显示
	GitConsoleClearedAt map[string]time.Time `json:"gitConsoleClearedAt,omitempty"`
	// FilesPanels、LogPanels 是开着文件栏（停靠在右边）、底部 Git 日志浮层的项目，键是项目 ID：
	// 在 A 项目打开，切到 B 项目不跟着打开
	FilesPanels map[string]bool `json:"filesPanels,omitempty"`
	LogPanels   map[string]bool `json:"logPanels,omitempty"`
	// TermOrder 是各工作区终端的顺序（标签栏和侧栏的会话共用），拖动调整，键是工作区 ID
	TermOrder map[string][]string `json:"termOrder,omitempty"`
	// TermNames 是还没交给常驻进程的标签名，键是终端 ID，空字符串表示恢复默认：常驻进程报上来的和它一样就删掉。
	// 旧版界面把所有标签名都存在这里，读到后交给常驻进程；终端没了也删掉
	TermNames map[string]string `json:"termNames,omitempty"`
	// TermNameBases 记录开始改名时的会话标题，用来识别离线期间后来设置的会话名。
	TermNameBases map[string]termNameBase `json:"termNameBases,omitempty"`
	// Files 是各工作区文件标签打开的文件和展开的目录，键是工作区 ID
	Files map[string]filesState `json:"files,omitempty"`
	// Keys 是改过的快捷键（keymap.go），键是操作 ID，值是按键写法（Super+Shift+k）；空列表表示不用快捷键
	Keys map[string][]string `json:"keys,omitempty"`
	// WebDevice 是网页手机预览上次选的机型（webdevice.go），⇧⌘M 打开时用它
	WebDevice string `json:"webDevice,omitempty"`
	// WebDrawerHeight 是网页底部开发者抽屉的首选高度，0 表示默认
	WebDrawerHeight float32 `json:"webDrawerHeight,omitempty"`
	// Panes 是分了栏的工作区，键是工作区 ID（layout.go）
	Panes map[string]layoutState `json:"panes,omitempty"`
	// Splits 是以前只能左右两栏时的分屏，读进来换成 Panes
	Splits map[string]legacySplit `json:"splits,omitempty"`
	// DiscRead 是各讨论看到的最新消息序号（未读按它算），键是讨论的 roomKey。
	// 窗口自己的阅读位置，和 agent 的接收记录无关
	DiscRead        map[string]int64 `json:"discRead,omitempty"`
	DiscPanelWidth  float32          `json:"discPanelWidth,omitempty"`  // 讨论详情栏的首选宽度，0 表示默认
	DiscPanelHidden bool             `json:"discPanelHidden,omitempty"` // 讨论详情栏默认展开，用户手动收起后记住
	SkillPanelWidth float32          `json:"skillPanelWidth,omitempty"` // 技能文件栏的首选宽度
	// AgentLaunch 按 agent 记住上次选定的模型、思考深度与快速模式（启动器 A2 策略）。
	AgentLaunch map[string]agentLaunchPref `json:"agentLaunch,omitempty"`
	ChatLaunch  chatLaunchPref             `json:"chatLaunch,omitzero"`
	// 会话双视图偏好：DefaultSessionView 为空或 "terminal" 表示默认终端，"chat" 表示默认对话视图；
	// SessionViewModes 按终端 ID 记忆用户显式切换的视图，ChatDrafts 按终端 ID 持久化纯文本草稿（均受容量上限保护并在关闭终端时清理）。
	DefaultSessionView string            `json:"defaultSessionView,omitempty"`
	SessionViewModes   map[string]string `json:"sessionViewModes,omitempty"`
	ChatDrafts         map[string]string `json:"chatDrafts,omitempty"`
	// 全屏软件屏保配置（仅本机 macOS 生效，不随 copyWindowPreferences 同步到远端主机视图）。
	ScreenSaverStyle              string `json:"screenSaverStyle,omitempty"`              // "" / "black"（纯黑）、"clock"（极简时钟）
	ScreenSaverAuto               string `json:"screenSaverAuto,omitempty"`               // "" / "off"（关闭）、"display"（仅亮屏时）、"always"（始终）
	ScreenSaverIdleMinutes        int    `json:"screenSaverIdleMinutes,omitempty"`        // 自动开启前的空闲分钟数，0 为默认 5 分钟
	ScreenSaverUnlock             string `json:"screenSaverUnlock,omitempty"`             // 兼容历史配置字段；运行时统一要求设置独立密码解锁
	ScreenSaverPasswordSalt       string `json:"screenSaverPasswordSalt,omitempty"`       // 16 字节随机盐的 base64
	ScreenSaverPasswordHash       string `json:"screenSaverPasswordHash,omitempty"`       // Argon2id 哈希的 base64
	ScreenSaverRemoteUnlockOff    bool   `json:"screenSaverRemoteUnlockOff,omitempty"`    // 默认 false（开启）：手机输系统密码解锁 Mac 后自动保持黑屏遮罩
	ScreenSaverRelockOnDisconnect bool   `json:"screenSaverRelockOnDisconnect,omitempty"` // 默认 false（关闭）：远程解锁会话断开后保持隐私屏保；开启时自动锁回系统锁屏
}

type chatLaunchPref struct {
	Agent string `json:"agent"`
	agentLaunchPref
}

// agentLaunchPref 是某家 agent 记住的启动配置；全为空时沿用 agent 自身默认。
type agentLaunchPref struct {
	Model      string `json:"model,omitempty"`
	ModelLabel string `json:"modelLabel,omitempty"`
	Effort     string `json:"effort,omitempty"`
	Fast       *bool  `json:"fast,omitempty"`
}

func (p agentLaunchPref) isEmpty() bool {
	return strings.TrimSpace(p.Model) == "" && strings.TrimSpace(p.Effort) == "" && p.Fast == nil
}

func (p agentLaunchPref) clone() agentLaunchPref {
	out := p
	if p.Fast != nil {
		v := *p.Fast
		out.Fast = &v
	}
	return out
}

func cloneAgentLaunch(m map[string]agentLaunchPref) map[string]agentLaunchPref {
	if m == nil {
		return nil
	}
	out := make(map[string]agentLaunchPref, len(m))
	for k, v := range m {
		out[k] = v.clone()
	}
	return out
}

// filesState 是一个工作区的文件和网页标签，文件路径为绝对路径，网页标签以 Path="web:<id>" 加 WebURL 保存。
type filesState struct {
	Open        []string       `json:"open,omitempty"`
	Current     string         `json:"current,omitempty"`
	Expanded    []string       `json:"expanded,omitempty"`
	Tabs        []fileTabState `json:"tabs,omitempty"` // 有额外视图或网页标签时保留每个标签的顺序和身份。
	CurrentView int            `json:"currentView,omitempty"`
}

type fileTabState struct {
	Path     string `json:"path"`
	View     int    `json:"view,omitempty"`
	WebURL   string `json:"webUrl,omitempty"`
	WebTitle string `json:"webTitle,omitempty"`
}

// cloneFilesState 深拷贝，交给写 ui.json 的协程，界面线程接着改原来的不会有数据竞争。
func cloneFilesState(m map[string]filesState) map[string]filesState {
	if m == nil {
		return nil
	}
	out := make(map[string]filesState, len(m))
	for k, v := range m {
		v.Open = slices.Clone(v.Open)
		v.Expanded = slices.Clone(v.Expanded)
		v.Tabs = slices.Clone(v.Tabs)
		out[k] = v
	}
	return out
}

func uiStatePath(home string) string { return filepath.Join(home, "ui.json") }

func loadUIState(home string) uiState {
	var s uiState
	if b, err := os.ReadFile(uiStatePath(home)); err == nil {
		json.Unmarshal(b, &s)
	}
	if s.RightPanel == panelFiles {
		s.RightPanel, s.FilesPanel = "", true
	}
	// 兼容旧版曾从独立密码切回快捷键解锁时残留的 Salt/Hash：收敛为纯密码模式后清空停用凭据，避免误锁死用户。
	if s.ScreenSaverUnlock == "shortcut" {
		s.ScreenSaverUnlock = ""
		s.ScreenSaverPasswordSalt = ""
		s.ScreenSaverPasswordHash = ""
	}
	// 历史以前也是浮层面板，现在在文件栏里
	if s.RightPanel == panelHistory {
		s.RightPanel, s.FilesPanelTab = "", tabHistory
	}
	migrateSplits(&s)
	migrateNavigation(&s)
	// 旧版停留在已下线的全局讨论/聊天/手机页或虚拟草稿哨兵时，启动时回退到上次工作区
	if s.LastWorkspace == chatVirtualID {
		s.LastWorkspace = ""
	}
	if s.Selected == "discussions" || s.Selected == "chat" || s.Selected == chatVirtualID || s.Selected == previewBoardID || s.Selected == mobileBoardID || isDiscKey(s.Selected) {
		s.Selected = s.LastWorkspace
	}
	if s.FilesPanelHistory {
		s.FilesPanelHistory = false
		if s.FilesPanelTab == "" {
			s.FilesPanelTab = tabHistory
		}
	}
	migrateCursorUIState(&s)
	return s
}

// migrateCursorUIState 把旧版 ui.json 里残留的 cursor 项并入或清理，避免界面残留失效条目。
func migrateCursorUIState(s *uiState) {
	if len(s.UsageOrder) > 0 {
		seen := make(map[string]bool, len(s.UsageOrder))
		out := make([]string, 0, len(s.UsageOrder))
		for _, a := range s.UsageOrder {
			if a == "cursor" {
				a = "grok"
			}
			if seen[a] {
				continue
			}
			seen[a] = true
			out = append(out, a)
		}
		s.UsageOrder = out
	}
	delete(s.AgentLaunch, "cursor")
	if s.ChatLaunch.Agent == "cursor" {
		s.ChatLaunch = chatLaunchPref{Agent: "grok"}
	}
}

// 每次保存在后台协程里写，连着改几下就有几个协程同时写：共用的临时文件会被写成两份内容拼起来，
// 晚开始的协程也可能先写完、被早的盖掉。按发起的顺序编号，一次只写一个，比已写的旧就不写。
var (
	uiSaveSeq atomic.Uint64
	uiSaveWG  sync.WaitGroup
	uiSave    struct {
		sync.Mutex
		written map[string]uint64
	}
)

// flushUIStateSaves 等待所有已发起的 ui.json 后台落盘完成，供窗口正常退出前收尾。
func flushUIStateSaves() { uiSaveWG.Wait() }

func saveUIStateSeq(home string, s uiState, seq uint64) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	uiSave.Lock()
	defer uiSave.Unlock()
	// 各主机的状态文件分别排序，另一台主机的较新保存不能吞掉本文件的更新。
	path := uiStatePath(home)
	if seq < uiSave.written[path] {
		return nil
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if uiSave.written == nil {
		uiSave.written = make(map[string]uint64)
	}
	uiSave.written[path] = seq
	return nil
}

// sortProjects 按 order 排列项目；不在 order 里的（新加的）按名称排在后面。
func sortProjects(ps []project, order []string) {
	rank := func(id string) int {
		if i := slices.Index(order, id); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(ps, func(a, b project) int {
		if ra, rb := rank(a.ID), rank(b.ID); ra != rb {
			return ra - rb
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
}

// moveProject 把 id 挪到 target 的位置：往下拖落在 target 后面，往上拖落在前面，首尾都能拖到。
func moveProject(ps []project, id, target string) []string {
	order := make([]string, len(ps))
	for i, p := range ps {
		order[i] = p.ID
	}
	return moveID(order, id, target)
}

// sortTerminals 按 order 排列终端；不在 order 里的（新开的）保持常驻进程给的创建顺序，排在后面。
func sortTerminals(ts []terminalInfo, order []string) {
	if len(order) == 0 {
		return
	}
	rank := func(id string) int {
		if i := slices.Index(order, id); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(ts, func(a, b terminalInfo) int { return rank(a.ID) - rank(b.ID) })
}

// moveTerminal 把终端 id 挪到 target 的位置，返回新的顺序，规则同 moveProject。
func moveTerminal(ts []terminalInfo, id, target string) []string {
	order := make([]string, len(ts))
	for i, t := range ts {
		order[i] = t.ID
	}
	return moveID(order, id, target)
}

// moveID 把 order 里的 id 挪到 target 的位置，不修改入参底层数组。
func moveID(order []string, id, target string) []string {
	from, to := slices.Index(order, id), slices.Index(order, target)
	if from < 0 || to < 0 || from == to {
		return slices.Clone(order)
	}
	out := slices.Clone(order)
	out = slices.Delete(out, from, from+1)
	return slices.Insert(out, to, id)
}

// projectIndex 是项目在当前顺序里的位置，找不到为 -1。
func projectIndex(ps []project, id string) int {
	return slices.IndexFunc(ps, func(p project) bool { return p.ID == id })
}

// legacySplit 是以前左右两栏的分屏。
type legacySplit struct {
	Left    string  `json:"left"`
	Right   string  `json:"right"`
	Percent float32 `json:"percent,omitempty"` // 左栏占的百分比，0 是一半
	Focus   int     `json:"focus,omitempty"`
}

// migrateSplits 把以前的左右分屏换成分栏：左右两格各放原来的终端，别的标签进焦点格（syncColumns）。
func migrateSplits(s *uiState) {
	for ws, sp := range s.Splits {
		if _, ok := s.Panes[ws]; ok || sp.Left == "" || sp.Right == "" || sp.Left == sp.Right {
			continue
		}
		pct := sp.Percent
		if pct <= 0 {
			pct = 50
		}
		focus := "p1"
		if sp.Focus == 1 {
			focus = "p2"
		}
		if s.Panes == nil {
			s.Panes = map[string]layoutState{}
		}
		s.Panes[ws] = layoutState{
			Root: paneNode{Split: splitH, Kids: []paneNode{
				{ID: "p1", Tabs: []string{sp.Left}, Active: sp.Left, Share: pct},
				{ID: "p2", Tabs: []string{sp.Right}, Active: sp.Right, Share: 100 - pct},
			}},
			Focus: focus,
		}
	}
	s.Splits = nil
}

func clonePanes(m map[string]layoutState) map[string]layoutState {
	if m == nil {
		return nil
	}
	out := make(map[string]layoutState, len(m))
	for k, v := range m {
		out[k] = v.clone()
	}
	return out
}
