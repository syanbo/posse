// Package lark 实现 Posse 原生的飞书多机器人网关：
// 托管本机 lark-cli 的多 profile 长连接，将飞书单聊与同事群映射为 Posse 讨论，
// 提供 Card 2.0 实时进度、权限审批、选项问答与停止按钮闭环。
package lark

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"posse/internal/agent"
)

const (
	TriggerSelf      = "self"      // 仅本机主人（ownerOpenId）可触发
	TriggerAllowlist = "allowlist" // 本机主人 + allowedUsers 名单可触发
	TriggerGroup     = "group"     // 群内任意成员可触发（仅建议只读角色）

	NoMentionOff       = "off"       // 需显式 @ 触发
	NoMentionAll       = "all"       // 所有有触发权限的成员/机器人均可免 @ 触发
	NoMentionAllowlist = "allowlist" // 仅本机主人 + 免 @ 白名单内的成员/机器人可免 @ 触发（其他有触发权限者仍可 @ 触发）

	PermReadOnly = "readonly" // 严格只读（禁止文件写与非白名单写命令）
	PermAsk      = "ask"      // 敏感工具走飞书/手机审批卡片（超时退回终端）
	PermSkip     = "skip"     // 跳过工具审批

	SandboxReadOnly  = agent.SandboxReadOnly  // 只读沙箱
	SandboxWorkspace = agent.SandboxWorkspace // 工作区可写沙箱
	SandboxHost      = agent.SandboxHost      // 宿主机边界

	ExternalDMOff       = "off"       // 关闭同事单聊
	ExternalDMAllowlist = "allowlist" // 仅白名单同事可单聊（不提供 policy=any）

	ApprovalTargetChat    = "chat"     // 专属审批群（推荐，硬禁触发 Agent）
	ApprovalTargetOwnerDM = "owner_dm" // 主人 1:1 单聊

	IdentityBot  = "bot"  // 飞书自建应用机器人长连接（--as bot）
	IdentityUser = "user" // 个人飞书分身轮询（--as user）

	OutboundDraft = "draft" // 草稿审核模式（仅推 Posse 主人确认后发出）
	OutboundAuto  = "auto"  // 全自动直发模式（过门禁后直接发出）

	ReplyStyleAuto = "auto" // 智能轻量：先贴 Typing 表情，仅实质干活时升进度卡，简短纯文本直发
	ReplyStyleCard = "card" // 始终卡片：收到消息立即发进度卡，结束更新结果卡

	DefaultWorkingEmoji = "Typing" // 飞书官方敲键盘表情，用于轻量回复占位

	UserTriggerMentionOnly    = "mention_only"     // 仅 @我 时唤醒
	UserTriggerMentionOrReply = "mention_or_reply" // @我 或回复我时唤醒
	UserTriggerAll            = "all"              // 同租户群内所有非本人/非机器人消息唤醒

	DefaultPollIntervalSec  = 20
	MinPollIntervalSec      = 5
	MaxPollIntervalSec      = 120
	DefaultLoopLimit        = 10
	DefaultReplyPrefix      = "🤖："
	DefaultStopSlopMaxRetry = 2

	TaskTrustOwnerOnly = "owner_only" // 仅本机主人可委派或评论触发飞书任务智能体
	TaskTrustAllowlist = "allowlist"  // 本机主人 + taskAgent.allowedUsers 白名单可触发

	TaskAgentStateDisabled      = "disabled"
	TaskAgentStateNotRegistered = "not_registered"
	TaskAgentStateConnecting    = "connecting"
	TaskAgentStateReady         = "ready"
	TaskAgentStateError         = "consumer_error"
	TaskAgentStateScopeMissing  = "scope_missing"

	CurrentSchemaVersion = 6 // v6：新增 taskAgent（飞书任务智能体原生直连入口）
)

// ErrNewerSchemaVersion 表示磁盘上的 lark-bots.json 来自更新版本的 Posse，当前版本拒绝覆写以免丢失新字段。
var ErrNewerSchemaVersion = errors.New("lark-bots.json has a newer schemaVersion; refusing to overwrite from an older Posse")

// Config 存在 $POSSE_HOME/lark-bots.json，描述所有已配置的飞书机器人与全局主人身份。
type Config struct {
	SchemaVersion int         `json:"schemaVersion,omitempty"`
	Revision      int64       `json:"revision,omitempty"`
	OwnerOpenID   string      `json:"ownerOpenId,omitempty"`
	Bots          []BotConfig `json:"bots,omitempty"`
}

// IsReadOnlyFutureVersion 报告该配置是否来自更高版本的 Posse（当前版本只能只读不可写回）。
func (c Config) IsReadOnlyFutureVersion() bool {
	return c.SchemaVersion > CurrentSchemaVersion
}

// OwnerOpenIDForBot 返回指定连接所属飞书应用命名空间下的主人 open_id：
// 优先取连接自身保存的 OwnerOpenID；未设置时仅当全局 OwnerOpenID 未被其他不同 profile 的连接占用
// （且个人模式在多 profile 并存时绝不回落顶层全局 ID）才兼容回落。
func (c Config) OwnerOpenIDForBot(bot BotConfig) string {
	if id := strings.TrimSpace(bot.OwnerOpenID); id != "" {
		return id
	}
	globalID := strings.TrimSpace(c.OwnerOpenID)
	if globalID == "" {
		return ""
	}
	botProf := strings.TrimSpace(bot.Profile)
	for _, b := range c.Bots {
		otherProf := strings.TrimSpace(b.Profile)
		if otherProf != "" && botProf != "" && otherProf != botProf {
			if bot.IsUserMode() || strings.TrimSpace(b.OwnerOpenID) == globalID {
				return ""
			}
		}
	}
	return globalID
}

// OwnerDMConfig 描述主人 1:1 单聊入口（仅 ownerOpenId 命中，与外部单聊及群聊彻底隔离）。
type OwnerDMConfig struct {
	TargetBotID string `json:"targetBotId,omitempty"`
	WorkspaceID string `json:"workspaceId,omitempty"`
}

// ExternalDMConfig 描述同事 1:1 单聊入口（仅支持 off / allowlist，不提供 policy=any，数据隔离强制不可关闭）。
type ExternalDMConfig struct {
	Policy           string   `json:"policy,omitempty"` // off | allowlist
	AllowedUsers     []string `json:"allowedUsers,omitempty"`
	TargetBotID      string   `json:"targetBotId,omitempty"`
	WorkspaceID      string   `json:"workspaceId,omitempty"`
	MaxPermission    string   `json:"maxPermission,omitempty"` // readonly | ask（默认 readonly）
	MinSandbox       string   `json:"minSandbox,omitempty"`    // "" | readonly | workspace（可选：收紧外部单聊隔离下限）
	MaxConcurrent    int      `json:"maxConcurrent,omitempty"`
	RateLimitPerHour int      `json:"rateLimitPerHour,omitempty"`
}

// ApprovalConfig 描述该飞书应用的审批收件箱投递目标（仅管投递目标，不含访问策略）。
type ApprovalConfig struct {
	Target string `json:"target,omitempty"` // chat | owner_dm
	ChatID string `json:"chatId,omitempty"` // target=chat 时的专属审批群 oc_xxx
}

// GroupDefaultsConfig 描述未显式配置字段的新群默认值。
type GroupDefaultsConfig struct {
	TriggerPolicy     string `json:"triggerPolicy,omitempty"`     // self | allowlist | group（默认 self）
	MaxPermission     string `json:"maxPermission,omitempty"`     // "" | readonly | ask | skip
	MinSandbox        string `json:"minSandbox,omitempty"`        // "" | readonly | workspace | host（未单独配置的群默认沙箱隔离下限）
	OwnerBypass       bool   `json:"ownerBypass,omitempty"`       // 仅对 triggerPolicy=self 的自用群默认生效
	GroupContextCount int    `json:"groupContextCount,omitempty"` // 0~50
	ReplyStyle        string `json:"replyStyle,omitempty"`        // ""=继承 | "auto" | "card"
}

// TaskAgentConfig 描述飞书任务侧边栏智能体（Task v2）原生直连入口配置。
// 权限、沙箱与免审边界严格独立于群默认配置，防止 chat_type="task" 意外继承群策略越权。
type TaskAgentConfig struct {
	Enabled           bool     `json:"enabled"`
	TargetBotID       string   `json:"targetBotId,omitempty"`       // 委派任务默认接待的全局机器人 ID（空则继承应用默认）
	WorkspaceID       string   `json:"workspaceId,omitempty"`       // 默认工作区（空则继承应用默认）
	TrustPolicy       string   `json:"trustPolicy,omitempty"`       // owner_only（默认）| allowlist
	AllowedUsers      []string `json:"allowedUsers,omitempty"`      // allowlist 模式下允许委派/评论触发的飞书 open_id
	MaxPermission     string   `json:"maxPermission,omitempty"`     // readonly（默认）| ask（ask 必须配置专属审批群）
	MinSandbox        string   `json:"minSandbox,omitempty"`        // "" | readonly | workspace
	OwnerBypass       bool     `json:"ownerBypass,omitempty"`       // 主人触发 ask 角色时是否允许免审（默认 false）
	AckComment        bool     `json:"ackComment,omitempty"`        // 收到任务后是否先发受理确认评论（默认 false）
	SyncSteps         *bool    `json:"syncSteps,omitempty"`         // 是否节流写入飞书任务执行步骤（nil 默认 true）
	AllowFileDelivery bool     `json:"allowFileDelivery,omitempty"` // 主人任务是否允许上传工作区内文件作为 task_delivery（外部恒禁）
	MaxConcurrent     int      `json:"maxConcurrent,omitempty"`     // 外部白名单单用户并发上限（<=0 默认 2）
	RateLimitPerHour  int      `json:"rateLimitPerHour,omitempty"`  // 外部白名单单用户每小时触发上限（<=0 默认 20）
	Registered        bool     `json:"registered,omitempty"`        // 最近一次 register_agent / unregister_agent 的已知注册态
}

// EffectiveSyncSteps 返回是否启用飞书任务执行步骤上报（nil 默认开启）。
func (t *TaskAgentConfig) EffectiveSyncSteps() bool {
	if t == nil || t.SyncSteps == nil {
		return true
	}
	return *t.SyncSteps
}

// ChatOverride 描述飞书单聊/群聊的路由绑定（Layer 2）：
// 推荐配置 ChatID + Name + DiscussionKey + TargetBotID（全局机器人）+ TriggerPolicy / NoMention / GroupContextCount。
type ChatOverride struct {
	ChatID             string   `json:"chatId"`
	ChatType           string   `json:"chatType,omitempty"`           // ""|"group" | "p2p"（指定联系人私聊）
	Name               string   `json:"name,omitempty"`               // 路由绑定显示名（空=继承 bot.Name）
	DiscussionKey      string   `json:"discussionKey,omitempty"`      // 绑定到已有 Posse 会话（空=首次消息自动创建）
	TargetBotID        string   `json:"targetBotId,omitempty"`        // 绑定的全局机器人 ID（空=继承 app.TargetBotID）
	WorkspaceID        string   `json:"workspaceId,omitempty"`        // 覆写默认工作区（空=继承）
	Agent              string   `json:"agent,omitempty"`              // 未绑全局机器人时的 Agent（空=继承）
	Model              *string  `json:"model,omitempty"`              // nil=继承 | ""=显式默认 | 非空=覆写
	Effort             *string  `json:"effort,omitempty"`             // nil=继承 | ""=显式默认 | 非空=覆写
	PermissionMode     string   `json:"permissionMode,omitempty"`     // ""=继承 | "ask" | "skip"
	TriggerPolicy      string   `json:"triggerPolicy,omitempty"`      // ""=继承 | "self" | "allowlist" | "group"
	AllowedUsers       []string `json:"allowedUsers,omitempty"`       // 按群覆写的触发白名单（空=继承应用级 allowedUsers）
	MaxPermission      string   `json:"maxPermission,omitempty"`      // ""=继承 groupDefaults | "readonly" | "ask" | "skip"（单群启动权限上限）
	MinSandbox         string   `json:"minSandbox,omitempty"`         // ""=继承 groupDefaults | "readonly" | "workspace" | "host"（单群隔离下限，最严格生效）
	OwnerBypass        *bool    `json:"ownerBypass,omitempty"`        // nil=自用群继承 groupDefaults、开放群默认 false | 显式 true/false
	GroupContextCount  *int     `json:"groupContextCount,omitempty"`  // nil=继承 | 0~50=覆写
	NoMention          bool     `json:"noMention,omitempty"`          // true=该群启用免 @（兼容旧版，与 NoMentionPolicy 保持同步）
	NoMentionPolicy    string   `json:"noMentionPolicy,omitempty"`    // ""=兼容旧 NoMention | "off" | "all" | "allowlist"
	NoMentionAllowlist []string `json:"noMentionAllowlist,omitempty"` // 免 @ 白名单（用户 open_id / 机器人 cli_xxx / ou_xxx）
	SyncGroupChatter   bool     `json:"syncGroupChatter,omitempty"`   // true=入站旁听同步该群未触发机器人的普通消息（仅落库不触发执行）
	ReplyStyle         string   `json:"replyStyle,omitempty"`         // ""=继承 | "auto"（智能轻量）| "card"（始终卡片）

	// 个人飞书分身（IdentityUser）专属按群配置
	ReplyTrigger     string  `json:"replyTrigger,omitempty"`     // ""=默认 mention_or_reply | "mention_only" | "mention_or_reply" | "all"
	OutboundMode     string  `json:"outboundMode,omitempty"`     // ""=默认 draft | "draft" | "auto"
	ReplyPrefix      *string `json:"replyPrefix,omitempty"`      // nil=默认 "🤖：" | ""=显式无前缀 | 非空=自定义前缀
	StyleProfilePath string  `json:"styleProfilePath,omitempty"` // ""=默认 ~/.config/stop-slop-zh/chat-style.md
	StopSlopEnabled  *bool   `json:"stopSlopEnabled,omitempty"`  // nil=user 模式默认开启
	StopSlopMaxRetry *int    `json:"stopSlopMaxRetry,omitempty"` // nil=默认 2（0..3）
	LoopLimit        int     `json:"loopLimit,omitempty"`        // <=0 默认 10
}

// IsP2P 报告该路由绑定是否为指定联系人的 1:1 私聊。
func (c ChatOverride) IsP2P() bool {
	return strings.EqualFold(strings.TrimSpace(c.ChatType), "p2p")
}

// EffectiveChatType 返回规范化的会话类型（"p2p" 或 "group"）。
func (c ChatOverride) EffectiveChatType() string {
	if c.IsP2P() {
		return "p2p"
	}
	return "group"
}

// EffectiveReplyTrigger 返回个人分身模式下规范化的群唤醒策略。
func (c ChatOverride) EffectiveReplyTrigger() string {
	switch strings.ToLower(strings.TrimSpace(c.ReplyTrigger)) {
	case UserTriggerMentionOnly:
		return UserTriggerMentionOnly
	case UserTriggerAll:
		return UserTriggerAll
	case UserTriggerMentionOrReply:
		return UserTriggerMentionOrReply
	default:
		if c.EffectiveNoMentionPolicy() == NoMentionAll {
			return UserTriggerAll
		}
		return UserTriggerMentionOrReply
	}
}

// EffectiveOutboundMode 返回个人分身模式下规范化的出站策略（draft | auto）。
func (c ChatOverride) EffectiveOutboundMode() string {
	if strings.EqualFold(strings.TrimSpace(c.OutboundMode), OutboundAuto) {
		return OutboundAuto
	}
	return OutboundDraft
}

// EffectiveReplyPrefix 返回个人分身代发消息前缀（nil 默认 "🤖："，显式空串表示无前缀）。
func (c ChatOverride) EffectiveReplyPrefix() string {
	if c.ReplyPrefix == nil {
		return DefaultReplyPrefix
	}
	return *c.ReplyPrefix
}

// EffectiveStopSlopEnabled 返回是否启用 stop-slop --chat 出站门禁（默认开启）。
func (c ChatOverride) EffectiveStopSlopEnabled() bool {
	if c.StopSlopEnabled == nil {
		return true
	}
	return *c.StopSlopEnabled
}

// EffectiveStopSlopMaxRetry 返回门禁拦截后的最大自动重写次数（0..3，默认 2）。
func (c ChatOverride) EffectiveStopSlopMaxRetry() int {
	if c.StopSlopMaxRetry == nil {
		return DefaultStopSlopMaxRetry
	}
	n := *c.StopSlopMaxRetry
	if n < 0 {
		return 0
	}
	if n > 3 {
		return 3
	}
	return n
}

// EffectiveLoopLimit 返回该群防死循环发送上限（默认 10）。
func (c ChatOverride) EffectiveLoopLimit() int {
	if c.LoopLimit <= 0 {
		return DefaultLoopLimit
	}
	if c.LoopLimit > 50 {
		return 50
	}
	return c.LoopLimit
}

// EffectiveNoMentionPolicy 返回规范化后的免 @ 策略（off | all | allowlist）。
func (c ChatOverride) EffectiveNoMentionPolicy() string {
	switch strings.ToLower(strings.TrimSpace(c.NoMentionPolicy)) {
	case NoMentionAllowlist:
		return NoMentionAllowlist
	case NoMentionAll:
		return NoMentionAll
	case NoMentionOff:
		return NoMentionOff
	default:
		if c.NoMention {
			return NoMentionAll
		}
		return NoMentionOff
	}
}

// ChatSender 描述飞书群中的成员或外部机器人，供白名单一键点选。
type ChatSender struct {
	ID         string `json:"id"`
	AltID      string `json:"altId,omitempty"` // 机器人的另一标识（如 member_id / open_bot_id），用于去重与展示反查
	Name       string `json:"name"`
	SenderType string `json:"senderType,omitempty"` // user | app | bot
}

// ChatSendersResult 是拉取群近期消息发送者列表的返回结果。
type ChatSendersResult struct {
	Senders []ChatSender `json:"senders"`
}

// ChatInfo 描述机器人或个人账号已加入的一个飞书群或指定联系人私聊，用于设置页一键选择。
type ChatInfo struct {
	ChatID      string `json:"chatId"`
	ChatType    string `json:"chatType,omitempty"` // "group" | "p2p"
	PeerID      string `json:"peerId,omitempty"`   // p2p 对方 open_id
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ChatListResult 是拉取机器人已加入群列表的返回结果。
type ChatListResult struct {
	Chats   []ChatInfo `json:"chats"`
	HasMore bool       `json:"hasMore,omitempty"`
}

// BotConfig 对应一个飞书自建应用（一个 lark-cli profile）及其默认工作区、Agent 与权限策略。
type BotConfig struct {
	ID                  string               `json:"id"`
	Name                string               `json:"name"`
	Profile             string               `json:"profile"`
	OwnerOpenID         string               `json:"ownerOpenId,omitempty"` // 按连接隔离的主人 open_id（飞书 open_id 按应用隔离，避免多应用串号）
	Enabled             bool                 `json:"enabled"`
	IdentityMode        string               `json:"identityMode,omitempty"`    // ""|"bot" | "user"（个人飞书分身）
	PollIntervalSec     int                  `json:"pollIntervalSec,omitempty"` // user 模式轮询秒数（默认 20）
	TargetBotID         string               `json:"targetBotId,omitempty"`     // 默认接待的全局机器人 ID
	DiscussionKey       string               `json:"discussionKey,omitempty"`   // 合并路由绑定后的目标 Posse 会话 key
	WorkspaceID         string               `json:"workspaceId,omitempty"`
	Agent               string               `json:"agent,omitempty"`
	Model               string               `json:"model,omitempty"`
	Effort              string               `json:"effort,omitempty"`
	PermissionMode      string               `json:"permissionMode,omitempty"`    // ask | skip
	TriggerPolicy       string               `json:"triggerPolicy,omitempty"`     // self | allowlist | group
	ReplyStyle          string               `json:"replyStyle,omitempty"`        // ""|"auto"（智能轻量，默认）| "card"（始终卡片）
	GroupContextCount   int                  `json:"groupContextCount,omitempty"` // 群聊 @ 触发时自动附带的最近 N 条群消息（0=关闭，最多 50）
	AllowedUsers        []string             `json:"allowedUsers,omitempty"`
	AllowedChats        []string             `json:"allowedChats,omitempty"`
	ReadOnlyHosts       []string             `json:"readOnlyHosts,omitempty"`  // 允许 curl /api/0/ 只读查询的域名白名单（默认空 = 不放行任何 curl）
	TrustedScripts      []string             `json:"trustedScripts,omitempty"` // 主人显式信任的脚本绝对路径或目录（目录以 / 结尾）
	ApprovalChatID      string               `json:"approvalChatId,omitempty"` // 专属审批群 chat_id（与 Approval.ChatID 双向兼容同步）
	OwnerDM             *OwnerDMConfig       `json:"ownerDm,omitempty"`        // v5：主人 1:1 单聊入口
	ExternalDM          *ExternalDMConfig    `json:"externalDm,omitempty"`     // v5：同事 1:1 单聊入口（仅 off | allowlist）
	Approval            *ApprovalConfig      `json:"approval,omitempty"`       // v5：审批收件箱投递配置
	GroupDefaults       *GroupDefaultsConfig `json:"groupDefaults,omitempty"`  // v5：未显式配置字段的新群默认值
	TaskAgent           *TaskAgentConfig     `json:"taskAgent,omitempty"`      // v6：飞书任务智能体入口
	Chats               []ChatOverride       `json:"chats,omitempty"`          // 按群覆写配置（单机器人分身）
	NoMentionPolicy     string               `json:"-"`                        // 运行期 EffectiveForChat 合并后的免 @ 策略（off | all | allowlist）
	NoMentionAllowlist  []string             `json:"-"`                        // 运行期 EffectiveForChat 合并后的免 @ 白名单
	EffectiveMaxPerm    string               `json:"-"`                        // 运行期 EffectiveForChat 合并后的单群启动权限上限
	EffectiveMinSandbox string               `json:"-"`                        // 运行期 EffectiveForChat 合并后的单群隔离下限
	EffectiveOwnerBy    bool                 `json:"-"`                        // 运行期 EffectiveForChat 合并后的主人免审策略
	EffectiveReplyStyle string               `json:"-"`                        // 运行期合并后的回复形态（auto | card）

	// 运行期 EffectiveForChat 合并后的个人飞书分身参数
	EffectiveChatType      string `json:"-"`
	EffectiveReplyTrigger  string `json:"-"`
	EffectiveOutboundMode  string `json:"-"`
	EffectiveReplyPrefix   string `json:"-"`
	EffectiveStylePath     string `json:"-"`
	EffectiveStopSlop      bool   `json:"-"`
	EffectiveStopSlopRetry int    `json:"-"`
	EffectiveLoopLimit     int    `json:"-"`
}

// IsUserMode 返回该连接是否为个人飞书分身模式（--as user 轮询）。
func (b BotConfig) IsUserMode() bool {
	return strings.EqualFold(strings.TrimSpace(b.IdentityMode), IdentityUser)
}

// UseLightweightReply 返回当前生效配置是否启用智能轻量回复（单聊与群聊默认开启；显式设为 card 或个人分身模式返回 false）。
func (b BotConfig) UseLightweightReply() bool {
	if b.IsUserMode() {
		return false
	}
	if st := strings.ToLower(strings.TrimSpace(b.EffectiveReplyStyle)); st != "" {
		return st != ReplyStyleCard
	}
	return strings.ToLower(strings.TrimSpace(b.ReplyStyle)) != ReplyStyleCard
}

// EffectiveReplyStyleForChat 返回指定群聊的生效回复形态（按群覆写 > 群默认 > 应用级 > 默认 auto）。
func (b BotConfig) EffectiveReplyStyleForChat(chatID string) string {
	if ov, ok := b.ChatOverrideOf(chatID); ok {
		if st := normalizeReplyStyle(ov.ReplyStyle); st != "" {
			return st
		}
	}
	if b.GroupDefaults != nil {
		if st := normalizeReplyStyle(b.GroupDefaults.ReplyStyle); st != "" {
			return st
		}
	}
	if st := normalizeReplyStyle(b.ReplyStyle); st != "" {
		return st
	}
	return ReplyStyleAuto
}

func normalizeReplyStyle(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ReplyStyleAuto:
		return ReplyStyleAuto
	case ReplyStyleCard:
		return ReplyStyleCard
	default:
		return ""
	}
}

// IsApprovalChat 报告 chatID 是否为该应用配置的专属审批群（专属审批群硬禁止触发 Agent）。
func (b BotConfig) IsApprovalChat(chatID string) bool {
	ac := b.EffectiveApprovalChatID()
	return ac != "" && strings.TrimSpace(chatID) == ac
}

// EffectiveApprovalChatID 返回规范化后的专属审批群 chat_id（优先读 Approval.ChatID，回退旧顶层 ApprovalChatID）。
func (b BotConfig) EffectiveApprovalChatID() string {
	if b.Approval != nil {
		if t := strings.ToLower(strings.TrimSpace(b.Approval.Target)); t == ApprovalTargetOwnerDM {
			return ""
		}
		if cid := strings.TrimSpace(b.Approval.ChatID); cid != "" {
			return cid
		}
	}
	return strings.TrimSpace(b.ApprovalChatID)
}

func permRank(p string) int {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case PermReadOnly:
		return 1
	case PermAsk:
		return 2
	case PermSkip:
		return 3
	default:
		return 0
	}
}

// CapPermission 按 readonly < ask < skip 返回 min(rolePerm, maxPerm)；maxPerm 为空时不收紧。
func CapPermission(rolePerm, maxPerm string) string {
	r := strings.ToLower(strings.TrimSpace(rolePerm))
	m := strings.ToLower(strings.TrimSpace(maxPerm))
	rr, rm := permRank(r), permRank(m)
	if rm == 0 {
		return r
	}
	if rr == 0 || rm < rr {
		return m
	}
	return r
}

// EffectiveMaxPermissionForChat 返回该群的启动权限上限（"" 表示不额外收紧，由绑定角色决定）。
func (b BotConfig) EffectiveMaxPermissionForChat(chatID string) string {
	if ov, ok := b.ChatOverrideOf(chatID); ok && ov.MaxPermission != "" {
		return ov.MaxPermission
	}
	if b.GroupDefaults != nil && b.GroupDefaults.MaxPermission != "" {
		return b.GroupDefaults.MaxPermission
	}
	return ""
}

// EffectiveMinSandboxForChat 返回该群的沙箱隔离下限（"" 表示不额外收紧，由绑定角色决定）。
func (b BotConfig) EffectiveMinSandboxForChat(chatID string) string {
	if ov, ok := b.ChatOverrideOf(chatID); ok && ov.MinSandbox != "" {
		return ov.MinSandbox
	}
	if b.GroupDefaults != nil && b.GroupDefaults.MinSandbox != "" {
		return b.GroupDefaults.MinSandbox
	}
	return ""
}

// EffectiveOwnerBypassForChat 报告主人触发该群的 ask 角色时是否允许临时免审：
// 开放群（triggerPolicy != self）存在混淆代理风险，除非显式配置 *ov.OwnerBypass=true，否则默认关闭。
func (b BotConfig) EffectiveOwnerBypassForChat(chatID string) bool {
	ov, hasOv := b.ChatOverrideOf(chatID)
	if hasOv && ov.OwnerBypass != nil {
		return *ov.OwnerBypass
	}
	if b.IsUserMode() {
		// 个人分身会话不走 TriggerPolicy，未显式配置群级 OwnerBypass 时默认关闭免审，避免同事上下文注入提权。
		return false
	}
	effTrig := b.TriggerPolicy
	if hasOv && ov.TriggerPolicy != "" {
		effTrig = ov.TriggerPolicy
	} else if !hasOv && b.GroupDefaults != nil && b.GroupDefaults.TriggerPolicy != "" {
		effTrig = b.GroupDefaults.TriggerPolicy
	}
	if effTrig != TriggerSelf {
		return false
	}
	if b.GroupDefaults != nil {
		return b.GroupDefaults.OwnerBypass
	}
	return false
}

// EffectivePollInterval 返回个人分身轮询周期（限制在 5s..120s，默认 20s）。
func (b BotConfig) EffectivePollInterval() time.Duration {
	sec := b.PollIntervalSec
	if sec <= 0 {
		sec = DefaultPollIntervalSec
	}
	if sec < MinPollIntervalSec {
		sec = MinPollIntervalSec
	}
	if sec > MaxPollIntervalSec {
		sec = MaxPollIntervalSec
	}
	return time.Duration(sec) * time.Second
}

// ProfileInfo 来自 `lark-cli profile list` 的已配置飞书应用概览。
type ProfileInfo struct {
	Name        string `json:"name"`
	AppID       string `json:"appId"`
	Brand       string `json:"brand"`
	Active      bool   `json:"active"`
	User        string `json:"user,omitempty"`
	TokenStatus string `json:"tokenStatus,omitempty"`
}

// BotStatus 报告单个机器人在常驻进程里的运行状态。
type BotStatus struct {
	ID               string           `json:"id"`
	Name             string           `json:"name"`
	Profile          string           `json:"profile"`
	IdentityMode     string           `json:"identityMode,omitempty"`
	Enabled          bool             `json:"enabled"`
	Running          bool             `json:"running"`
	MsgReady         bool             `json:"msgReady"`
	CardReady        bool             `json:"cardReady"`
	TaskReady        bool             `json:"taskReady,omitempty"`
	TaskAgentState   string           `json:"taskAgentState,omitempty"`
	TaskLastError    string           `json:"taskLastError,omitempty"`
	NeedsReauth      bool             `json:"needsReauth,omitempty"`
	NextRetryAt      int64            `json:"nextRetryAt,omitempty"`
	TestCardSentAt   int64            `json:"testCardSentAt,omitempty"`
	TestCardVerified bool             `json:"testCardVerified,omitempty"`
	LastError        string           `json:"lastError,omitempty"`
	ActiveThreads    int              `json:"activeThreads,omitempty"`
	PendingDrafts    int              `json:"pendingDrafts,omitempty"`
	LoopStatuses     []UserLoopStatus `json:"loopStatuses,omitempty"`
}

func ConfigPath(home string) string { return filepath.Join(home, "lark-bots.json") }

func LoadConfig(home string) (Config, error) {
	b, err := os.ReadFile(ConfigPath(home))
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return Config{}, err
	}
	for i := range cfg.Bots {
		cfg.Bots[i] = NormalizeBot(cfg.Bots[i])
	}
	return cfg, nil
}

func SaveConfig(home string, cfg Config) error {
	if cfg.SchemaVersion > CurrentSchemaVersion {
		return ErrNewerSchemaVersion
	}
	path := ConfigPath(home)
	// 高版本只读保护：若磁盘上已存在更高 schemaVersion 的配置文件，拒绝从旧版覆写以免清空新字段。
	if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
		var probe struct {
			SchemaVersion int `json:"schemaVersion"`
		}
		if json.Unmarshal(raw, &probe) == nil && probe.SchemaVersion > CurrentSchemaVersion {
			return ErrNewerSchemaVersion
		}
	}
	for i := range cfg.Bots {
		cfg.Bots[i] = NormalizeBot(cfg.Bots[i])
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "lark-bots-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func NormalizeBot(b BotConfig) BotConfig {
	b.ID = strings.TrimSpace(b.ID)
	b.Name = strings.TrimSpace(b.Name)
	b.Profile = strings.TrimSpace(b.Profile)
	b.OwnerOpenID = strings.TrimSpace(b.OwnerOpenID)
	if strings.EqualFold(strings.TrimSpace(b.IdentityMode), IdentityUser) {
		b.IdentityMode = IdentityUser
		if b.PollIntervalSec < 0 {
			b.PollIntervalSec = 0
		} else if b.PollIntervalSec > 0 && b.PollIntervalSec < MinPollIntervalSec {
			b.PollIntervalSec = MinPollIntervalSec
		} else if b.PollIntervalSec > MaxPollIntervalSec {
			b.PollIntervalSec = MaxPollIntervalSec
		}
	} else {
		b.IdentityMode = ""
		b.PollIntervalSec = 0
	}
	b.TargetBotID = strings.TrimSpace(b.TargetBotID)
	b.DiscussionKey = strings.TrimSpace(b.DiscussionKey)
	b.WorkspaceID = strings.TrimSpace(b.WorkspaceID)
	b.Agent = agent.NormalizeName(b.Agent)
	b.Model = strings.TrimSpace(b.Model)
	b.Effort = strings.ToLower(strings.TrimSpace(b.Effort))
	if b.Name == "" {
		b.Name = b.Profile
	}
	if b.TargetBotID != "" {
		// 已绑定全局机器人时执行能力由 Bot 决定，不再强制回填默认 Agent/PermissionMode
		b.Agent = ""
		b.Model = ""
		b.Effort = ""
		b.PermissionMode = ""
	} else {
		if b.Agent == "" {
			b.Agent = "antigravity"
		}
		switch strings.ToLower(strings.TrimSpace(b.PermissionMode)) {
		case PermReadOnly, PermSkip:
			b.PermissionMode = strings.ToLower(strings.TrimSpace(b.PermissionMode))
		default:
			b.PermissionMode = PermAsk
		}
	}
	switch b.TriggerPolicy {
	case TriggerAllowlist, TriggerGroup:
	default:
		b.TriggerPolicy = TriggerSelf
	}
	b.ReplyStyle = normalizeReplyStyle(b.ReplyStyle)
	if b.GroupContextCount < 0 {
		b.GroupContextCount = 0
	} else if b.GroupContextCount > 50 {
		b.GroupContextCount = 50
	}
	b.AllowedUsers = cleanIDs(b.AllowedUsers)
	b.AllowedChats = cleanIDs(b.AllowedChats)
	b.ReadOnlyHosts = cleanHosts(b.ReadOnlyHosts)
	b.TrustedScripts = cleanScriptPaths(b.TrustedScripts)
	b.ApprovalChatID = strings.TrimSpace(b.ApprovalChatID)
	if b.OwnerDM != nil {
		od := *b.OwnerDM
		od.TargetBotID = strings.TrimSpace(od.TargetBotID)
		od.WorkspaceID = strings.TrimSpace(od.WorkspaceID)
		if od.TargetBotID != "" && b.TargetBotID == "" {
			b.TargetBotID = od.TargetBotID
		} else if b.TargetBotID != "" && od.TargetBotID == "" {
			od.TargetBotID = b.TargetBotID
		}
		if od.WorkspaceID != "" && b.WorkspaceID == "" {
			b.WorkspaceID = od.WorkspaceID
		} else if b.WorkspaceID != "" && od.WorkspaceID == "" {
			od.WorkspaceID = b.WorkspaceID
		}
		b.OwnerDM = &od
	}
	if b.ExternalDM != nil {
		ed := *b.ExternalDM
		switch strings.ToLower(strings.TrimSpace(ed.Policy)) {
		case ExternalDMAllowlist:
			ed.Policy = ExternalDMAllowlist
		default:
			ed.Policy = ExternalDMOff
		}
		ed.AllowedUsers = cleanIDs(ed.AllowedUsers)
		ed.TargetBotID = strings.TrimSpace(ed.TargetBotID)
		ed.WorkspaceID = strings.TrimSpace(ed.WorkspaceID)
		switch strings.ToLower(strings.TrimSpace(ed.MaxPermission)) {
		case PermAsk:
			ed.MaxPermission = PermAsk
		default:
			ed.MaxPermission = PermReadOnly
		}
		switch strings.ToLower(strings.TrimSpace(ed.MinSandbox)) {
		case SandboxReadOnly, SandboxWorkspace:
			ed.MinSandbox = strings.ToLower(strings.TrimSpace(ed.MinSandbox))
		default:
			ed.MinSandbox = ""
		}
		if ed.MaxConcurrent < 0 {
			ed.MaxConcurrent = 0
		}
		if ed.RateLimitPerHour < 0 {
			ed.RateLimitPerHour = 0
		}
		b.ExternalDM = &ed
	}
	if b.Approval != nil {
		ap := *b.Approval
		ap.Target = strings.ToLower(strings.TrimSpace(ap.Target))
		ap.ChatID = strings.TrimSpace(ap.ChatID)
		if ap.Target == ApprovalTargetOwnerDM {
			ap.ChatID = ""
			b.ApprovalChatID = ""
		} else if ap.ChatID != "" {
			ap.Target = ApprovalTargetChat
			b.ApprovalChatID = ap.ChatID
		} else if b.ApprovalChatID != "" {
			ap.Target = ApprovalTargetChat
			ap.ChatID = b.ApprovalChatID
		}
		b.Approval = &ap
	} else if b.ApprovalChatID != "" {
		b.Approval = &ApprovalConfig{Target: ApprovalTargetChat, ChatID: b.ApprovalChatID}
	}
	if b.GroupDefaults != nil {
		gd := *b.GroupDefaults
		switch strings.ToLower(strings.TrimSpace(gd.TriggerPolicy)) {
		case TriggerSelf, TriggerAllowlist, TriggerGroup:
			gd.TriggerPolicy = strings.ToLower(strings.TrimSpace(gd.TriggerPolicy))
		default:
			gd.TriggerPolicy = TriggerSelf
		}
		switch strings.ToLower(strings.TrimSpace(gd.MaxPermission)) {
		case PermReadOnly, PermAsk, PermSkip:
			gd.MaxPermission = strings.ToLower(strings.TrimSpace(gd.MaxPermission))
		default:
			gd.MaxPermission = ""
		}
		switch strings.ToLower(strings.TrimSpace(gd.MinSandbox)) {
		case SandboxReadOnly, SandboxWorkspace, SandboxHost:
			gd.MinSandbox = strings.ToLower(strings.TrimSpace(gd.MinSandbox))
		default:
			gd.MinSandbox = ""
		}
		if gd.GroupContextCount < 0 {
			gd.GroupContextCount = 0
		} else if gd.GroupContextCount > 50 {
			gd.GroupContextCount = 50
		}
		gd.ReplyStyle = normalizeReplyStyle(gd.ReplyStyle)
		b.GroupDefaults = &gd
	}
	if b.TaskAgent != nil {
		ta := *b.TaskAgent
		ta.TargetBotID = strings.TrimSpace(ta.TargetBotID)
		ta.WorkspaceID = strings.TrimSpace(ta.WorkspaceID)
		switch strings.ToLower(strings.TrimSpace(ta.TrustPolicy)) {
		case TaskTrustAllowlist:
			ta.TrustPolicy = TaskTrustAllowlist
		default:
			ta.TrustPolicy = TaskTrustOwnerOnly
		}
		ta.AllowedUsers = cleanIDs(ta.AllowedUsers)
		switch strings.ToLower(strings.TrimSpace(ta.MaxPermission)) {
		case PermAsk:
			ta.MaxPermission = PermAsk
		default:
			ta.MaxPermission = PermReadOnly
		}
		switch strings.ToLower(strings.TrimSpace(ta.MinSandbox)) {
		case SandboxReadOnly, SandboxWorkspace:
			ta.MinSandbox = strings.ToLower(strings.TrimSpace(ta.MinSandbox))
		default:
			ta.MinSandbox = ""
		}
		if ta.SyncSteps != nil {
			v := *ta.SyncSteps
			ta.SyncSteps = &v
		}
		if ta.MaxConcurrent < 0 {
			ta.MaxConcurrent = 0
		}
		if ta.RateLimitPerHour < 0 {
			ta.RateLimitPerHour = 0
		}
		b.TaskAgent = &ta
	}
	b.Chats = normalizeChatOverrides(b.Chats)
	return b
}

// CloneBot 返回深拷贝，避免草稿编辑与已发布配置共享切片或指针。
func CloneBot(b BotConfig) BotConfig {
	return NormalizeBot(b)
}

func NormalizeChatOverride(c ChatOverride) ChatOverride {
	c.ChatID = strings.TrimSpace(c.ChatID)
	if strings.EqualFold(strings.TrimSpace(c.ChatType), "p2p") {
		c.ChatType = "p2p"
	} else {
		c.ChatType = ""
	}
	c.Name = strings.TrimSpace(c.Name)
	c.DiscussionKey = strings.TrimSpace(c.DiscussionKey)
	c.TargetBotID = strings.TrimSpace(c.TargetBotID)
	c.WorkspaceID = strings.TrimSpace(c.WorkspaceID)
	c.Agent = agent.NormalizeName(c.Agent)
	if c.Model != nil {
		v := strings.TrimSpace(*c.Model)
		c.Model = &v
	}
	if c.Effort != nil {
		v := strings.ToLower(strings.TrimSpace(*c.Effort))
		c.Effort = &v
	}
	switch strings.ToLower(strings.TrimSpace(c.PermissionMode)) {
	case PermReadOnly, PermAsk, PermSkip:
		c.PermissionMode = strings.ToLower(strings.TrimSpace(c.PermissionMode))
	default:
		c.PermissionMode = ""
	}
	switch c.TriggerPolicy {
	case TriggerSelf, TriggerAllowlist, TriggerGroup:
	default:
		c.TriggerPolicy = ""
	}
	switch strings.ToLower(strings.TrimSpace(c.MaxPermission)) {
	case PermReadOnly, PermAsk, PermSkip:
		c.MaxPermission = strings.ToLower(strings.TrimSpace(c.MaxPermission))
	default:
		c.MaxPermission = ""
	}
	switch strings.ToLower(strings.TrimSpace(c.MinSandbox)) {
	case SandboxReadOnly, SandboxWorkspace, SandboxHost:
		c.MinSandbox = strings.ToLower(strings.TrimSpace(c.MinSandbox))
	default:
		c.MinSandbox = ""
	}
	if c.OwnerBypass != nil {
		v := *c.OwnerBypass
		c.OwnerBypass = &v
	}
	c.AllowedUsers = cleanIDs(c.AllowedUsers)
	switch strings.ToLower(strings.TrimSpace(c.NoMentionPolicy)) {
	case NoMentionAllowlist:
		c.NoMention = true
		c.NoMentionPolicy = NoMentionAllowlist
	case NoMentionAll:
		c.NoMention = true
		c.NoMentionPolicy = NoMentionAll
	case NoMentionOff:
		c.NoMention = false
		c.NoMentionPolicy = ""
	default:
		if c.NoMention {
			c.NoMentionPolicy = NoMentionAll
		} else {
			c.NoMentionPolicy = ""
		}
	}
	c.NoMentionAllowlist = cleanIDs(c.NoMentionAllowlist)
	c.ReplyStyle = normalizeReplyStyle(c.ReplyStyle)
	if c.GroupContextCount != nil {
		n := *c.GroupContextCount
		if n < 0 {
			n = 0
		} else if n > 50 {
			n = 50
		}
		c.GroupContextCount = &n
	}
	if c.TargetBotID != "" {
		// 绑了全局机器人后 Agent、模型、思考深度和权限只认全局机器人
		c.Agent = ""
		c.Model = nil
		c.Effort = nil
		c.PermissionMode = ""
	}
	switch strings.ToLower(strings.TrimSpace(c.ReplyTrigger)) {
	case UserTriggerMentionOnly, UserTriggerMentionOrReply, UserTriggerAll:
		c.ReplyTrigger = strings.ToLower(strings.TrimSpace(c.ReplyTrigger))
	default:
		c.ReplyTrigger = ""
	}
	switch strings.ToLower(strings.TrimSpace(c.OutboundMode)) {
	case OutboundDraft, OutboundAuto:
		c.OutboundMode = strings.ToLower(strings.TrimSpace(c.OutboundMode))
	default:
		c.OutboundMode = ""
	}
	if c.ReplyPrefix != nil {
		v := *c.ReplyPrefix
		c.ReplyPrefix = &v
	}
	c.StyleProfilePath = strings.TrimSpace(c.StyleProfilePath)
	if c.StopSlopEnabled != nil {
		v := *c.StopSlopEnabled
		c.StopSlopEnabled = &v
	}
	if c.StopSlopMaxRetry != nil {
		n := *c.StopSlopMaxRetry
		if n < 0 {
			n = 0
		} else if n > 3 {
			n = 3
		}
		c.StopSlopMaxRetry = &n
	}
	if c.LoopLimit < 0 {
		c.LoopLimit = 0
	} else if c.LoopLimit > 50 {
		c.LoopLimit = 50
	}
	return c
}

func normalizeChatOverrides(in []ChatOverride) []ChatOverride {
	if len(in) == 0 {
		return nil
	}
	out := make([]ChatOverride, 0, len(in))
	idx := map[string]int{}
	for _, raw := range in {
		c := NormalizeChatOverride(raw)
		if c.ChatID == "" {
			continue
		}
		if pos, exists := idx[c.ChatID]; exists {
			out[pos] = c
			continue
		}
		idx[c.ChatID] = len(out)
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ValidateIdentityMode 校验连接身份模式入参，仅接受空串、bot 或 user。
func ValidateIdentityMode(raw string) error {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", IdentityBot, IdentityUser:
		return nil
	default:
		return fmt.Errorf("invalid identity mode %q (bot|user)", raw)
	}
}

// ValidateReplyStyle 校验回复形态配置入参，仅接受空串、auto 或 card。
func ValidateReplyStyle(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || normalizeReplyStyle(trimmed) != "" {
		return nil
	}
	return fmt.Errorf("invalid replyStyle %q (auto|card)", raw)
}

// ValidateChatType 校验会话绑定类型，仅接受空串、group 或 p2p。
func ValidateChatType(raw string) error {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "group", "p2p":
		return nil
	default:
		return fmt.Errorf("invalid chat type %q (group|p2p)", raw)
	}
}

// ValidateChatOverride 校验按群分身的基础合法性（非空合法 chat_id；非空模型/思考深度覆写必须同时固定 Agent；自定义口吻路径须为绝对路径或 ~/...）。
func ValidateChatOverride(c ChatOverride) error {
	id := strings.TrimSpace(c.ChatID)
	if id == "" {
		return errors.New("chat ID is required")
	}
	if strings.ContainsAny(id, " \t\r\n/\\") {
		return fmt.Errorf("invalid chat ID %q", id)
	}
	if err := ValidateChatType(c.ChatType); err != nil {
		return err
	}
	if err := ValidateReplyStyle(c.ReplyStyle); err != nil {
		return err
	}
	if sp := strings.TrimSpace(c.StyleProfilePath); sp != "" {
		if strings.ContainsAny(sp, "\x00\r\n") {
			return fmt.Errorf("invalid style profile path %q", sp)
		}
		if !filepath.IsAbs(sp) && sp != "~" && !strings.HasPrefix(sp, "~/") {
			return fmt.Errorf("style profile path must be absolute or start with ~/: %q", sp)
		}
	}
	hasModel := c.Model != nil && strings.TrimSpace(*c.Model) != ""
	hasEffort := c.Effort != nil && strings.TrimSpace(*c.Effort) != ""
	if (hasModel || hasEffort) && agent.NormalizeName(c.Agent) == "" {
		return errors.New("agent must be specified when overriding model or effort for a group")
	}
	return nil
}

// ValidateEffectiveBot 校验机器人自身及所有群分身在合并后的生效模型/思考深度是否合法。
func ValidateEffectiveBot(b BotConfig) error {
	for _, rawCh := range b.Chats {
		if err := ValidateChatType(rawCh.ChatType); err != nil {
			return err
		}
		if !b.IsUserMode() && rawCh.IsP2P() {
			return errors.New("p2p chat binding is only supported in personal Feishu (user) mode")
		}
	}
	if b.Approval != nil {
		switch strings.ToLower(strings.TrimSpace(b.Approval.Target)) {
		case "", ApprovalTargetChat:
		case ApprovalTargetOwnerDM:
			return errors.New("approval.target \"owner_dm\" is not supported yet; use target \"chat\" with a dedicated approval group chatId")
		default:
			return fmt.Errorf("invalid approval.target %q (chat)", b.Approval.Target)
		}
	}
	if b.ExternalDM != nil {
		switch strings.ToLower(strings.TrimSpace(b.ExternalDM.Policy)) {
		case "", ExternalDMOff, ExternalDMAllowlist:
		default:
			return fmt.Errorf("invalid externalDm.policy %q (off|allowlist)", b.ExternalDM.Policy)
		}
		switch strings.ToLower(strings.TrimSpace(b.ExternalDM.MaxPermission)) {
		case "", PermReadOnly, PermAsk:
		default:
			return fmt.Errorf("invalid externalDm.maxPermission %q (readonly|ask)", b.ExternalDM.MaxPermission)
		}
		switch strings.ToLower(strings.TrimSpace(b.ExternalDM.MinSandbox)) {
		case "", SandboxReadOnly, SandboxWorkspace:
		default:
			return fmt.Errorf("invalid externalDm.minSandbox %q (readonly|workspace)", b.ExternalDM.MinSandbox)
		}
	}
	if err := ValidateReplyStyle(b.ReplyStyle); err != nil {
		return err
	}
	if b.GroupDefaults != nil {
		if err := ValidateReplyStyle(b.GroupDefaults.ReplyStyle); err != nil {
			return fmt.Errorf("invalid groupDefaults.replyStyle %q (auto|card)", b.GroupDefaults.ReplyStyle)
		}
		switch strings.ToLower(strings.TrimSpace(b.GroupDefaults.MaxPermission)) {
		case "", PermReadOnly, PermAsk, PermSkip:
		default:
			return fmt.Errorf("invalid groupDefaults.maxPermission %q (readonly|ask|skip)", b.GroupDefaults.MaxPermission)
		}
		switch strings.ToLower(strings.TrimSpace(b.GroupDefaults.MinSandbox)) {
		case "", SandboxReadOnly, SandboxWorkspace, SandboxHost:
		default:
			return fmt.Errorf("invalid groupDefaults.minSandbox %q (readonly|workspace|host)", b.GroupDefaults.MinSandbox)
		}
	}
	for _, rawCh := range b.Chats {
		if err := ValidateReplyStyle(rawCh.ReplyStyle); err != nil {
			return fmt.Errorf("invalid chat %q replyStyle %q (auto|card)", rawCh.ChatID, rawCh.ReplyStyle)
		}
		switch strings.ToLower(strings.TrimSpace(rawCh.MaxPermission)) {
		case "", PermReadOnly, PermAsk, PermSkip:
		default:
			return fmt.Errorf("invalid chat %q maxPermission %q (readonly|ask|skip)", rawCh.ChatID, rawCh.MaxPermission)
		}
		switch strings.ToLower(strings.TrimSpace(rawCh.MinSandbox)) {
		case "", SandboxReadOnly, SandboxWorkspace, SandboxHost:
		default:
			return fmt.Errorf("invalid chat %q minSandbox %q (readonly|workspace|host)", rawCh.ChatID, rawCh.MinSandbox)
		}
	}
	if b.TaskAgent != nil {
		if b.IsUserMode() && b.TaskAgent.Enabled {
			return errors.New("taskAgent is only supported in bot identity mode")
		}
		switch strings.ToLower(strings.TrimSpace(b.TaskAgent.TrustPolicy)) {
		case "", TaskTrustOwnerOnly, TaskTrustAllowlist:
		default:
			return fmt.Errorf("invalid taskAgent.trustPolicy %q (owner_only|allowlist)", b.TaskAgent.TrustPolicy)
		}
		switch strings.ToLower(strings.TrimSpace(b.TaskAgent.MaxPermission)) {
		case "", PermReadOnly, PermAsk:
		default:
			return fmt.Errorf("invalid taskAgent.maxPermission %q (readonly|ask)", b.TaskAgent.MaxPermission)
		}
		switch strings.ToLower(strings.TrimSpace(b.TaskAgent.MinSandbox)) {
		case "", SandboxReadOnly, SandboxWorkspace:
		default:
			return fmt.Errorf("invalid taskAgent.minSandbox %q (readonly|workspace)", b.TaskAgent.MinSandbox)
		}
	}
	norm := NormalizeBot(b)
	if norm.TaskAgent != nil && norm.TaskAgent.Enabled {
		if norm.TaskAgent.MaxPermission == PermAsk && norm.EffectiveApprovalChatID() == "" {
			return errors.New("approval chatId is required when taskAgent.maxPermission is \"ask\"")
		}
	}
	if norm.ExternalDM != nil && norm.ExternalDM.Policy == ExternalDMAllowlist {
		if norm.ExternalDM.TargetBotID == "" {
			return errors.New("externalDm.targetBotId is required when externalDm is enabled")
		}
		ownerBot := norm.TargetBotID
		if norm.OwnerDM != nil && norm.OwnerDM.TargetBotID != "" {
			ownerBot = norm.OwnerDM.TargetBotID
		}
		if ownerBot != "" && norm.ExternalDM.TargetBotID == ownerBot {
			return errors.New("externalDm.targetBotId must be a separate bot from ownerDm")
		}
		if norm.ExternalDM.WorkspaceID == "" {
			return errors.New("externalDm.workspaceId is required when externalDm is enabled")
		}
		ownerWS := norm.WorkspaceID
		if norm.OwnerDM != nil && norm.OwnerDM.WorkspaceID != "" {
			ownerWS = norm.OwnerDM.WorkspaceID
		}
		if ownerWS != "" && norm.ExternalDM.WorkspaceID == ownerWS {
			return errors.New("externalDm.workspaceId must be separate from ownerDm workspace")
		}
		if norm.ExternalDM.MaxPermission == PermAsk && norm.EffectiveApprovalChatID() == "" {
			return errors.New("approval chatId is required when externalDm.maxPermission is \"ask\"")
		}
	}
	if ac := norm.EffectiveApprovalChatID(); ac != "" {
		if strings.ContainsAny(ac, " \t\r\n/\\") {
			return fmt.Errorf("invalid approval chat ID %q", ac)
		}
		for _, ch := range norm.Chats {
			if ch.ChatID == ac {
				return fmt.Errorf("approval chat %q cannot also be configured as a normal chat route", ac)
			}
		}
	}
	if norm.TargetBotID == "" && norm.Agent != "" {
		if err := agent.ValidateModel(norm.Agent, agent.Model{Name: norm.Model, Effort: norm.Effort}); err != nil {
			return err
		}
	}
	for _, ch := range norm.Chats {
		if err := ValidateChatOverride(ch); err != nil {
			return err
		}
		eff, _ := norm.EffectiveForChat(ch.ChatID)
		if eff.TargetBotID == "" && eff.Agent != "" {
			if err := agent.ValidateModel(eff.Agent, agent.Model{Name: eff.Model, Effort: eff.Effort}); err != nil {
				return err
			}
		}
	}
	return nil
}

// ChatOverrideOf 查找指定 chat_id 的群分身覆写配置。
func (b BotConfig) ChatOverrideOf(chatID string) (ChatOverride, bool) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return ChatOverride{}, false
	}
	for _, c := range b.Chats {
		if c.ChatID == chatID {
			return NormalizeChatOverride(c), true
		}
	}
	return ChatOverride{}, false
}

// EffectiveForP2P 计算 1:1 单聊（p2p）的实际生效配置与准入结果：
// 1. 主人（ownerOpenID）走 ownerDm；
// 2. 配置了 externalDm 时，非主人严格按 externalDm.policy/allowedUsers 准入，使用独立外部角色与工作区，严禁继承 ownerDm 与共享 DiscussionKey；
// 3. 未配置 externalDm 时保持旧版 AllowsTrigger 兼容语义。
func (b BotConfig) EffectiveForP2P(senderOpenID, ownerOpenID string) (eff BotConfig, allowed bool, isExternalDM bool) {
	eff = NormalizeBot(b)
	eff.NoMentionPolicy = NoMentionOff
	eff.NoMentionAllowlist = nil
	eff.EffectiveChatType = "p2p"
	if st := normalizeReplyStyle(eff.ReplyStyle); st != "" {
		eff.EffectiveReplyStyle = st
	} else {
		eff.EffectiveReplyStyle = ReplyStyleAuto
	}
	senderOpenID = strings.TrimSpace(senderOpenID)
	ownerOpenID = strings.TrimSpace(ownerOpenID)
	if senderOpenID == "" {
		return eff, false, false
	}
	if ownerOpenID != "" && senderOpenID == ownerOpenID {
		eff.AllowedChats = nil
		if eff.OwnerDM != nil {
			if eff.OwnerDM.TargetBotID != "" {
				eff.TargetBotID = eff.OwnerDM.TargetBotID
			}
			if eff.OwnerDM.WorkspaceID != "" {
				eff.WorkspaceID = eff.OwnerDM.WorkspaceID
			}
		}
		return eff, true, false
	}
	if eff.ExternalDM != nil {
		if eff.ExternalDM.Policy != ExternalDMAllowlist {
			return eff, false, false
		}
		matched := false
		for _, u := range eff.ExternalDM.AllowedUsers {
			if u == senderOpenID {
				matched = true
				break
			}
		}
		if !matched {
			return eff, false, false
		}
		eff.TargetBotID = eff.ExternalDM.TargetBotID
		eff.WorkspaceID = eff.ExternalDM.WorkspaceID
		eff.DiscussionKey = ""
		eff.TriggerPolicy = TriggerAllowlist
		eff.AllowedChats = nil
		eff.AllowedUsers = append([]string(nil), eff.ExternalDM.AllowedUsers...)
		eff.EffectiveMaxPerm = eff.ExternalDM.MaxPermission
		if eff.EffectiveMaxPerm == "" {
			eff.EffectiveMaxPerm = PermReadOnly
		}
		eff.EffectiveMinSandbox = eff.ExternalDM.MinSandbox
		eff.EffectiveOwnerBy = false
		return eff, true, true
	}
	return eff, eff.AllowsTrigger(senderOpenID, ownerOpenID, ""), false
}

// TaskAgentEnabled 报告该飞书应用是否启用了原生飞书任务智能体入口。
func (b BotConfig) TaskAgentEnabled() bool {
	return !b.IsUserMode() && b.TaskAgent != nil && b.TaskAgent.Enabled
}

// EffectiveTaskMaxPermission 返回飞书任务智能体会话的启动权限上限（永不继承群默认）。
// 非主人一律压紧到 readonly；主人默认 readonly，仅配置专属审批群时允许 ask。
func (b BotConfig) EffectiveTaskMaxPermission(isOwner bool) string {
	if !isOwner {
		return PermReadOnly
	}
	norm := NormalizeBot(b)
	if norm.TaskAgent != nil && norm.TaskAgent.MaxPermission == PermAsk && norm.EffectiveApprovalChatID() != "" {
		return PermAsk
	}
	return PermReadOnly
}

// EffectiveTaskMinSandbox 返回飞书任务智能体会话的沙箱隔离下限（永不继承群默认）。
// 外部白名单用户默认至少 readonly 沙箱，杜绝无沙箱执行。
func (b BotConfig) EffectiveTaskMinSandbox(isOwner bool) string {
	norm := NormalizeBot(b)
	sb := ""
	if norm.TaskAgent != nil {
		sb = norm.TaskAgent.MinSandbox
	}
	if !isOwner && sb == "" {
		return SandboxReadOnly
	}
	return sb
}

// EffectiveTaskOwnerBypass 返回飞书任务智能体会话是否允许主人免审（独立于群默认，默认关闭）。
func (b BotConfig) EffectiveTaskOwnerBypass() bool {
	return b.TaskAgent != nil && b.TaskAgent.OwnerBypass
}

// AllowsTaskUser 判断飞书用户是否有权创建或评论触发该应用的任务智能体。
func (b BotConfig) AllowsTaskUser(userOpenID, ownerOpenID string) (allowed bool, isOwner bool) {
	if !b.TaskAgentEnabled() {
		return false, false
	}
	uid := strings.TrimSpace(userOpenID)
	oid := strings.TrimSpace(ownerOpenID)
	if uid == "" {
		return false, false
	}
	if oid != "" && uid == oid {
		return true, true
	}
	norm := NormalizeBot(b)
	if norm.TaskAgent == nil || norm.TaskAgent.TrustPolicy != TaskTrustAllowlist {
		return false, false
	}
	for _, u := range norm.TaskAgent.AllowedUsers {
		if u == uid {
			return true, false
		}
	}
	return false, false
}

// EffectiveForTask 计算飞书任务智能体会话的合并生效配置（供 EnsureDiscussion、reconcile 与执行派发使用）。
func (b BotConfig) EffectiveForTask(isOwner bool) BotConfig {
	eff := NormalizeBot(b)
	eff.NoMentionPolicy = NoMentionOff
	eff.NoMentionAllowlist = nil
	eff.EffectiveChatType = "task"
	eff.DiscussionKey = ""
	eff.AllowedChats = nil
	if eff.TaskAgent != nil {
		if eff.TaskAgent.TargetBotID != "" {
			eff.TargetBotID = eff.TaskAgent.TargetBotID
		}
		if eff.TaskAgent.WorkspaceID != "" {
			eff.WorkspaceID = eff.TaskAgent.WorkspaceID
		}
		if eff.TaskAgent.TrustPolicy == TaskTrustAllowlist {
			eff.TriggerPolicy = TriggerAllowlist
			eff.AllowedUsers = append([]string(nil), eff.TaskAgent.AllowedUsers...)
		} else {
			eff.TriggerPolicy = TriggerSelf
			eff.AllowedUsers = nil
		}
	}
	eff.EffectiveMaxPerm = eff.EffectiveTaskMaxPermission(isOwner)
	eff.EffectiveMinSandbox = eff.EffectiveTaskMinSandbox(isOwner)
	eff.EffectiveOwnerBy = eff.EffectiveTaskOwnerBypass()
	return eff
}

// EffectiveForSession 按会话类型（p2p / group / task）统一路由配置与准入判断，避免防抖冲刷、暂存提交与卡片回调误回退到群配置。
func (b BotConfig) EffectiveForSession(chatType, chatID, senderOpenID, ownerOpenID string) (eff BotConfig, noMention bool, allowed bool) {
	switch strings.ToLower(strings.TrimSpace(chatType)) {
	case "p2p":
		eff, allowed, _ = b.EffectiveForP2P(senderOpenID, ownerOpenID)
		return eff, false, allowed
	case "task":
		allowed, isOwner := b.AllowsTaskUser(senderOpenID, ownerOpenID)
		return b.EffectiveForTask(isOwner), false, allowed
	default:
		eff, noMention = b.EffectiveForChat(chatID)
		return eff, noMention, eff.AllowsTrigger(senderOpenID, ownerOpenID, chatID)
	}
}

// EffectiveForChat 将该群的覆写字段合并到机器人配置，并返回是否启用了免 @（含全部免 @ 与仅白名单免 @）。
// 注意：ReadOnlyHosts / TrustedScripts / AllowedChats 保持机器人级硬边界；AllowedUsers 支持按群覆写（留空则继承应用级）。
func (b BotConfig) EffectiveForChat(chatID string) (eff BotConfig, noMention bool) {
	eff = NormalizeBot(b)
	eff.NoMentionPolicy = NoMentionOff
	eff.NoMentionAllowlist = nil
	eff.EffectiveMaxPerm = eff.EffectiveMaxPermissionForChat(chatID)
	eff.EffectiveMinSandbox = eff.EffectiveMinSandboxForChat(chatID)
	eff.EffectiveOwnerBy = eff.EffectiveOwnerBypassForChat(chatID)
	eff.EffectiveReplyStyle = eff.EffectiveReplyStyleForChat(chatID)
	eff.EffectiveChatType = "group"
	eff.EffectiveReplyTrigger = UserTriggerMentionOrReply
	eff.EffectiveOutboundMode = OutboundDraft
	eff.EffectiveReplyPrefix = DefaultReplyPrefix
	eff.EffectiveStylePath = ""
	eff.EffectiveStopSlop = true
	eff.EffectiveStopSlopRetry = DefaultStopSlopMaxRetry
	eff.EffectiveLoopLimit = DefaultLoopLimit
	ov, ok := eff.ChatOverrideOf(chatID)
	if !ok {
		if eff.GroupDefaults != nil {
			if eff.GroupDefaults.TriggerPolicy != "" {
				eff.TriggerPolicy = eff.GroupDefaults.TriggerPolicy
			}
			if eff.GroupContextCount == 0 && eff.GroupDefaults.GroupContextCount > 0 {
				eff.GroupContextCount = eff.GroupDefaults.GroupContextCount
			}
		}
		return eff, false
	}
	if ov.Name != "" {
		eff.Name = ov.Name
	}
	if ov.DiscussionKey != "" {
		eff.DiscussionKey = ov.DiscussionKey
	}
	if ov.TargetBotID != "" {
		eff.TargetBotID = ov.TargetBotID
	}
	if ov.WorkspaceID != "" {
		eff.WorkspaceID = ov.WorkspaceID
	}
	if ov.Agent != "" {
		if ov.Agent != eff.Agent {
			// 切换 Agent 时清空旧 Agent 专属的模型与思考深度，避免不兼容参数串扰
			eff.Model = ""
			eff.Effort = ""
		}
		eff.Agent = ov.Agent
	}
	if ov.Model != nil {
		eff.Model = *ov.Model
	}
	if ov.Effort != nil {
		eff.Effort = *ov.Effort
	}
	if ov.PermissionMode != "" {
		eff.PermissionMode = ov.PermissionMode
	}
	if ov.TriggerPolicy != "" {
		eff.TriggerPolicy = ov.TriggerPolicy
	}
	if len(ov.AllowedUsers) > 0 {
		eff.AllowedUsers = append([]string(nil), ov.AllowedUsers...)
	}
	nmPolicy := ov.EffectiveNoMentionPolicy()
	eff.NoMentionPolicy = nmPolicy
	if len(ov.NoMentionAllowlist) > 0 {
		eff.NoMentionAllowlist = append([]string(nil), ov.NoMentionAllowlist...)
	}
	if ov.GroupContextCount != nil {
		eff.GroupContextCount = *ov.GroupContextCount
	} else if eff.IsUserMode() && !ov.IsP2P() {
		// 个人飞书分身群聊中本人手打消息不会落入讨论流，未显式关闭时默认增量注入近期 10 条群聊上下文（自动过滤 Agent 代发消息）。
		eff.GroupContextCount = 10
	} else if nmPolicy == NoMentionAll {
		// 全群免 @ 模式下每条消息都会进入会话，未显式覆写时自动跳过拉取群聊近期上下文，避免重复注入；
		// 仅白名单免 @ 模式下非白名单消息不会进会话，保留继承配置以便增量补齐上下文。
		eff.GroupContextCount = 0
	}
	eff.EffectiveChatType = ov.EffectiveChatType()
	eff.EffectiveReplyTrigger = ov.EffectiveReplyTrigger()
	eff.EffectiveOutboundMode = ov.EffectiveOutboundMode()
	eff.EffectiveReplyPrefix = ov.EffectiveReplyPrefix()
	eff.EffectiveStylePath = ov.StyleProfilePath
	eff.EffectiveStopSlop = ov.EffectiveStopSlopEnabled()
	eff.EffectiveStopSlopRetry = ov.EffectiveStopSlopMaxRetry()
	eff.EffectiveLoopLimit = ov.EffectiveLoopLimit()
	return eff, nmPolicy != NoMentionOff
}

func cleanHosts(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range in {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func cleanScriptPaths(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" || !filepath.IsAbs(v) {
			continue
		}
		isDir := strings.HasSuffix(v, "/")
		clean := filepath.Clean(v)
		if isDir && clean != "/" {
			clean += "/"
		}
		if seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

func cleanIDs(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// ValidateBotPolicy 校验机器人级的 readOnlyHosts 与 trustedScripts 原始入参（全英文报错，拒绝相对路径、非法字符与临时目录重叠）。
func ValidateBotPolicy(readOnlyHosts, trustedScripts []string) error {
	for _, raw := range readOnlyHosts {
		if !isValidReadOnlyHostEntry(raw) {
			return fmt.Errorf("invalid read-only host %q", raw)
		}
	}
	for _, raw := range trustedScripts {
		if !isValidTrustedScriptEntry(raw) {
			return fmt.Errorf("invalid trusted script path %q", raw)
		}
	}
	return nil
}

func isValidReadOnlyHostEntry(raw string) bool {
	v := strings.TrimSpace(raw)
	if v == "" || strings.Contains(v, "://") || strings.ContainsAny(v, "/\\, \t\r\n") {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] == 0x7f {
			return false
		}
	}
	host := v
	if strings.Contains(v, ":") {
		h, portStr, ok := strings.Cut(v, ":")
		if !ok || strings.Contains(portStr, ":") || portStr == "" || len(portStr) > 5 || portStr[0] == '0' {
			return false
		}
		for i := 0; i < len(portStr); i++ {
			if portStr[i] < '0' || portStr[i] > '9' {
				return false
			}
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return false
		}
		host = h
	}
	return isValidPolicyHostname(host)
}

func isValidPolicyHostname(host string) bool {
	if host == "" || len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") ||
		strings.HasPrefix(host, "-") || strings.HasSuffix(host, "-") || strings.Contains(host, "..") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	return true
}

func isValidTrustedScriptEntry(raw string) bool {
	v := strings.TrimSpace(raw)
	if v == "" || !filepath.IsAbs(v) || strings.ContainsAny(v, ":$~") {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] <= 0x20 || v[i] == 0x7f {
			return false
		}
	}
	for _, seg := range strings.Split(filepath.ToSlash(v), "/") {
		if seg == ".." {
			return false
		}
	}
	isDir := strings.HasSuffix(v, "/")
	clean := filepath.Clean(v)
	if isForbiddenScriptLocation(clean, isDir) {
		return false
	}
	resolved, ok := evalPathWithMissingSuffix(clean)
	if !ok {
		return false
	}
	if isForbiddenScriptLocation(resolved, isDir) {
		return false
	}
	return true
}

func isForbiddenScriptLocation(clean string, isDir bool) bool {
	clean = filepath.Clean(clean)
	low := strings.ToLower(clean)
	if low == "/" || low == "/tmp" || strings.HasPrefix(low, "/tmp/") ||
		low == "/private/tmp" || strings.HasPrefix(low, "/private/tmp/") {
		return true
	}
	if isDir && low == "/private" {
		return true
	}
	tmpInfo, err := os.Stat("/tmp")
	if err == nil {
		// 1) clean 是否等于或位于 /tmp（即 /private/tmp）之内
		cur := clean
		for {
			if st, sErr := os.Stat(cur); sErr == nil && os.SameFile(st, tmpInfo) {
				return true
			}
			next := filepath.Dir(cur)
			if next == cur {
				break
			}
			cur = next
		}
		// 2) 若配置为目录，clean 本身不得是 /private/tmp 的真实祖先（如 / 或 /PRIVATE）
		if isDir {
			if stClean, cErr := os.Stat(clean); cErr == nil {
				p := "/private/tmp"
				for {
					if pst, pErr := os.Stat(p); pErr == nil && os.SameFile(stClean, pst) {
						return true
					}
					nextP := filepath.Dir(p)
					if nextP == p {
						break
					}
					p = nextP
				}
			}
		}
	}
	return false
}

func evalPathWithMissingSuffix(clean string) (string, bool) {
	cur := clean
	for {
		_, err := os.Lstat(cur)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", false
			}
			rel, err := filepath.Rel(cur, clean)
			if err != nil {
				return "", false
			}
			if rel == "." {
				return filepath.Clean(resolved), true
			}
			return filepath.Clean(filepath.Join(resolved, rel)), true
		}
		if !os.IsNotExist(err) {
			return "", false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		cur = parent
	}
}

// AllowsChat 判断该机器人是否允许在指定群/会话生效（AllowedChats 为空表示不限群）。
func (b BotConfig) AllowsChat(chatID string) bool {
	if len(b.AllowedChats) == 0 || chatID == "" {
		return true
	}
	for _, c := range b.AllowedChats {
		if c == chatID {
			return true
		}
	}
	return false
}

func (b BotConfig) AllowsTrigger(senderOpenID, ownerOpenID, chatID string) bool {
	if senderOpenID == "" {
		return false
	}
	if !b.AllowsChat(chatID) {
		return false
	}
	if ownerOpenID != "" && senderOpenID == ownerOpenID {
		return true
	}
	switch b.TriggerPolicy {
	case TriggerGroup:
		return true
	case TriggerAllowlist:
		for _, u := range b.AllowedUsers {
			if u == senderOpenID {
				return true
			}
		}
		return false
	default:
		// 未配置 ownerOpenID 时安全拒绝，防止误放行
		return false
	}
}

// AllowsBotTrigger 判断免 @ 群中是否允许来自其他机器人/应用的消息触发自主判断。
// 仅在全群开放（group）或白名单显式包含该发送者 ID 时放行；私人模式（self）始终拒绝。
func (b BotConfig) AllowsBotTrigger(senderID, chatID string) bool {
	return b.AllowsAnyBotTrigger(chatID, senderID)
}

// AllowsAnyBotTrigger 判断任一候选发送者 ID（如事件 open_id 与 GetMessage 返回的 app_id）是否满足机器人触发权限。
func (b BotConfig) AllowsAnyBotTrigger(chatID string, senderIDs ...string) bool {
	if !b.AllowsChat(chatID) {
		return false
	}
	switch b.TriggerPolicy {
	case TriggerGroup:
		return true
	case TriggerAllowlist:
		for _, sid := range senderIDs {
			sid = strings.TrimSpace(sid)
			if sid == "" {
				continue
			}
			for _, u := range b.AllowedUsers {
				if u == sid {
					return true
				}
			}
		}
		return false
	default:
		return false
	}
}

// EffectiveNoMentionPolicy 返回合并后的免 @ 策略（off | all | allowlist）。
func (b BotConfig) EffectiveNoMentionPolicy() string {
	switch b.NoMentionPolicy {
	case NoMentionAll, NoMentionAllowlist:
		return b.NoMentionPolicy
	default:
		return NoMentionOff
	}
}

// AllowsNoMention 判断指定发送者是否可以在该群免 @ 触发（仍受 AllowsTrigger / AllowsBotTrigger 约束）。
func (b BotConfig) AllowsNoMention(senderID, ownerOpenID string, isBot bool) bool {
	return b.AllowsAnyNoMention(ownerOpenID, isBot, senderID)
}

// AllowsAnyNoMention 判断任一候选发送者 ID 是否满足免 @ 策略（支持机器人同时比对 open_id 与 app_id）。
func (b BotConfig) AllowsAnyNoMention(ownerOpenID string, isBot bool, senderIDs ...string) bool {
	switch b.EffectiveNoMentionPolicy() {
	case NoMentionAll:
		return true
	case NoMentionAllowlist:
		for _, sid := range senderIDs {
			sid = strings.TrimSpace(sid)
			if sid == "" {
				continue
			}
			if !isBot && ownerOpenID != "" && sid == ownerOpenID {
				return true
			}
			for _, u := range b.NoMentionAllowlist {
				if u == sid {
					return true
				}
			}
		}
		return false
	default:
		return false
	}
}
