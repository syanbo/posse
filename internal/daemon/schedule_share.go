package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/cronx"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	scheduleBundleSchema     = "posse.schedule.v1"
	scheduleBundleVersion    = 1
	maxScheduleBundleBytes   = 512 << 10
	maxScheduleNameBytes     = 200
	maxSchedulePromptBytes   = 64 << 10
	maxSchedulePrecheckBytes = 8 << 10
	maxDetectedLocalPaths    = 10
)

// ScheduleBundle 是面向跨用户/跨设备完整分享的定时任务可移植配置包：
// 包含任务自身配置、可选内嵌的绑定机器人定义与 SOUL.md、可选跨次记忆，并自动剔除本机实例 ID、飞书凭证与运行历史。
type ScheduleBundle struct {
	Schema     string               `json:"schema"`
	Version    int                  `json:"version"`
	ExportedAt time.Time            `json:"exportedAt"`
	Schedule   ScheduleBundleSpec   `json:"schedule"`
	Role       *ScheduleBundleRole  `json:"role,omitempty"`
	Memory     string               `json:"memory,omitempty"`
	Hints      *ScheduleBundleHints `json:"hints,omitempty"`
}

// ScheduleBundleSpec 保存定时任务可跨机器复用的全部规则与执行参数。
type ScheduleBundleSpec struct {
	Name          string `json:"name"`
	Expr          string `json:"expr"`
	Timezone      string `json:"timezone,omitempty"`
	GraceMinutes  int    `json:"graceMinutes"`
	OverlapPolicy string `json:"overlapPolicy"`
	PrecheckCmd   string `json:"precheckCmd,omitempty"`
	PrecheckSec   int    `json:"precheckSec"`
	WorkspaceMode string `json:"workspaceMode"`
	SessionMode   string `json:"sessionMode,omitempty"`
	BaseBranch    string `json:"baseBranch,omitempty"`
	KeepWorktrees int    `json:"keepWorktrees"`
	Agent         string `json:"agent"`
	Model         string `json:"model,omitempty"`
	Effort        string `json:"effort,omitempty"`
	Fast          *bool  `json:"fast,omitempty"`
	Permission    string `json:"permission,omitempty"`
	Prompt        string `json:"prompt"`
	TimeoutSec    int    `json:"timeoutSec"`
	UseMemory     bool   `json:"useMemory"`
	NotifyDesktop bool   `json:"notifyDesktop"`
	NotifyMobile  bool   `json:"notifyMobile"`
}

// ScheduleBundleRole 保存定时任务所绑定全局机器人的可移植定义与 SOUL.md（不含本机 ID、头像、个人 MEMORY.md 与信任脚本白名单）。
type ScheduleBundleRole struct {
	Name              string   `json:"name"`
	Description       string   `json:"description,omitempty"`
	Agent             string   `json:"agent,omitempty"`
	Model             string   `json:"model,omitempty"`
	Effort            string   `json:"effort,omitempty"`
	Permission        string   `json:"permission"`
	Color             int      `json:"color"`
	ReadOnlyHosts     []string `json:"readOnlyHosts,omitempty"`
	WritePaths        []string `json:"writePaths,omitempty"`
	AllowedMCPServers []string `json:"allowedMcpServers,omitempty"`
	Soul              string   `json:"soul,omitempty"`
}

// ScheduleBundleHints 提示导入方源任务的上下文信息与需适配项。
type ScheduleBundleHints struct {
	ProjectName        string   `json:"projectName,omitempty"`
	WorkspaceName      string   `json:"workspaceName,omitempty"`
	HasLarkNotify      bool     `json:"hasLarkNotify,omitempty"`
	HadTrustedScripts  bool     `json:"hadTrustedScripts,omitempty"`
	DetectedLocalPaths []string `json:"detectedLocalPaths,omitempty"`
}

type scheduleExportParams struct {
	ID            string `json:"id"`
	IncludeMemory bool   `json:"includeMemory,omitempty"`
}

type scheduleImportParams struct {
	Bundle    json.RawMessage `json:"bundle"`
	Project   string          `json:"project,omitempty"`
	Workspace string          `json:"workspace,omitempty"`
	Name      string          `json:"name,omitempty"`
	RoleMode  string          `json:"roleMode,omitempty"` // reuse | create | none
	Enabled   bool            `json:"enabled,omitempty"`
}

type scheduleImportResult struct {
	Schedule   scheduleInfo `json:"schedule"`
	RoleAction string       `json:"roleAction,omitempty"` // reused | created | skipped
	RoleName   string       `json:"roleName,omitempty"`
	Warnings   []string     `json:"warnings,omitempty"`
}

var localAbsPathRe = regexp.MustCompile(`(?:/Users/[^\s"'` + "`" + `<>|;,)\]}]+|/home/[^\s"'` + "`" + `<>|;,)\]}]+|/root/[^\s"'` + "`" + `<>|;,)\]}]+|[A-Za-z]:[/\\]Users[/\\][^\s"'` + "`" + `<>|;,)\]}]+)`)

func isLocalPathLeftBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', '`', '(', '=', ',', ':', ';', '[', '{':
		return true
	default:
		return false
	}
}

func detectLocalPaths(texts ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, txt := range texts {
		for _, loc := range localAbsPathRe.FindAllStringIndex(txt, -1) {
			// 排除紧跟在域名/字母/路径段后的 URL（如 https://example.com/home/dashboard）
			if loc[0] > 0 && !isLocalPathLeftBoundary(txt[loc[0]-1]) {
				continue
			}
			p := strings.TrimRight(txt[loc[0]:loc[1]], ".,:;")
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			out = append(out, p)
			if len(out) >= maxDetectedLocalPaths {
				return out
			}
		}
	}
	return out
}

// unmarshalScheduleBundle 解析分享包，兼容直接传入 JSON 对象、序列化后的 JSON 字符串，以及 CLI --json 包装的 {"ok":true,"result":{...}}。
func unmarshalScheduleBundle(raw json.RawMessage) (ScheduleBundle, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ScheduleBundle{}, rpc.Errorf(rpc.CodeBadRequest, "schedule bundle required")
	}
	if len(trimmed) > maxScheduleBundleBytes {
		return ScheduleBundle{}, rpc.Errorf(rpc.CodeBadRequest, "schedule bundle is too large")
	}
	// 解包 JSON 字符串形式
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err != nil {
			return ScheduleBundle{}, rpc.Errorf(rpc.CodeBadRequest, "invalid schedule bundle format")
		}
		trimmed = strings.TrimSpace(s)
		if len(trimmed) > maxScheduleBundleBytes {
			return ScheduleBundle{}, rpc.Errorf(rpc.CodeBadRequest, "schedule bundle is too large")
		}
	}
	// 兼容 CLI `--json` 外层信封 {"ok":true,"result":{...}}
	var env struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err == nil && env.OK && len(env.Result) > 0 {
		trimmed = strings.TrimSpace(string(env.Result))
	}
	var bundle ScheduleBundle
	if err := json.Unmarshal([]byte(trimmed), &bundle); err != nil {
		return ScheduleBundle{}, rpc.Errorf(rpc.CodeBadRequest, "invalid schedule bundle format")
	}
	return bundle, nil
}

// scheduleExport 导出一条脱敏且完整的定时任务分享包（含关联全局机器人与 SOUL.md，可选包含 memory.md）。
func (d *Daemon) scheduleExport(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[scheduleExportParams](raw)
	if err != nil {
		return nil, err
	}
	sc, err := d.store.Schedule(strings.TrimSpace(p.ID))
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "schedule not found")
	}
	info := d.buildScheduleInfo(sc, nil, nil, nil, nil)
	bundle := ScheduleBundle{
		Schema:     scheduleBundleSchema,
		Version:    scheduleBundleVersion,
		ExportedAt: d.schedNow().UTC(),
		Schedule: ScheduleBundleSpec{
			Name:          sc.Name,
			Expr:          sc.Expr,
			Timezone:      sc.Timezone,
			GraceMinutes:  sc.GraceMinutes,
			OverlapPolicy: normalizeOverlap(sc.OverlapPolicy),
			PrecheckCmd:   sc.PrecheckCmd,
			PrecheckSec:   normalizePrecheckSec(sc.PrecheckSec),
			WorkspaceMode: normalizeWSMode(sc.WorkspaceMode),
			SessionMode:   cmp.Or(sc.SessionMode, store.ScheduleSessionNew),
			BaseBranch:    sc.BaseBranch,
			KeepWorktrees: normalizeKeepWorktrees(sc.KeepWorktrees),
			Agent:         info.Agent,
			Model:         info.Model,
			Effort:        info.Effort,
			Fast:          sc.Fast,
			Permission:    info.Permission,
			Prompt:        sc.Prompt,
			TimeoutSec:    normalizeTimeoutSec(sc.TimeoutSec),
			UseMemory:     sc.UseMemory,
			NotifyDesktop: sc.NotifyDesktop,
			NotifyMobile:  sc.NotifyMobile,
		},
	}

	var soulText string
	var hadTrustedScripts bool
	if sc.BotID != "" {
		if r, rerr := d.store.Bot(sc.BotID); rerr == nil {
			soulText = strings.TrimSpace(d.roleSoulText(r.ID))
			hadTrustedScripts = len(r.TrustedScripts) > 0
			bundle.Role = &ScheduleBundleRole{
				Name:              r.Name,
				Description:       r.Description,
				Agent:             agent.NormalizeName(r.Agent),
				Model:             r.Model,
				Effort:            r.Effort,
				Permission:        cmp.Or(r.Permission, store.BotPermAsk),
				Color:             r.Color,
				ReadOnlyHosts:     slices.Clone(r.ReadOnlyHosts),
				WritePaths:        slices.Clone(r.WritePaths),
				AllowedMCPServers: slices.Clone(r.AllowedMCPServers),
				Soul:              soulText,
			}
		}
	}
	if p.IncludeMemory && sc.UseMemory && sc.Agent != store.ScheduleAgentShell {
		bundle.Memory = d.readScheduleMemorySafe(sc.ID)
	}
	detected := detectLocalPaths(sc.PrecheckCmd, sc.Prompt, soulText, bundle.Memory)
	hints := &ScheduleBundleHints{
		ProjectName:        info.ProjectName,
		WorkspaceName:      info.WorkspaceName,
		HasLarkNotify:      strings.TrimSpace(sc.NotifyLarkBot) != "" && strings.TrimSpace(sc.NotifyLarkChat) != "",
		HadTrustedScripts:  hadTrustedScripts,
		DetectedLocalPaths: detected,
	}
	if hints.ProjectName != "" || hints.WorkspaceName != "" || hints.HasLarkNotify || hints.HadTrustedScripts || len(hints.DetectedLocalPaths) > 0 {
		bundle.Hints = hints
	}
	return bundle, nil
}

type preparedImportRole struct {
	bot  store.Bot
	soul string
}

// prepareImportRole 在写入数据库前完成角色全部安全与字段校验：
// 外部导入包中的 permission=skip 强制降级为 ask（与仓库角色导入一致），并复用与 bot.save 同等的白名单/路径/长度约束。
func prepareImportRole(br ScheduleBundleRole) (preparedImportRole, []string, error) {
	var warnings []string
	name := strings.TrimSpace(br.Name)
	if name == "" {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "imported role name required")
	}
	if utf8.RuneCountInString(name) > maxRoleNameRunes {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "role name is too long")
	}
	desc := strings.TrimSpace(br.Description)
	if len(desc) > maxRoleDescBytes {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "role description is too long")
	}
	ag := strings.ToLower(strings.TrimSpace(br.Agent))
	if ag != "" {
		ag = agent.NormalizeName(ag)
		if !slices.Contains(agent.Known, ag) || !agent.CanJoinDiscussion(ag) {
			ag = ""
		}
	}
	model := strings.TrimSpace(br.Model)
	effort := strings.ToLower(strings.TrimSpace(br.Effort))
	if ag == "" {
		model, effort = "", ""
	}
	if len(model) > maxRoleModelBytes {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "role model is too long")
	}
	if len(effort) > maxRoleEffortBytes {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "role effort is too long")
	}

	perm := strings.ToLower(strings.TrimSpace(br.Permission))
	switch perm {
	case store.BotPermReadOnly:
	case store.BotPermSkip:
		// 外部分享包不受信任：禁止静默授予免审批 skip 权限，导入时降级为需审批 ask
		perm = store.BotPermAsk
		warnings = append(warnings, fmt.Sprintf("imported role %q had skip permission; downgraded to ask for safety", name))
	default:
		perm = store.BotPermAsk
	}
	if perm == store.BotPermReadOnly && ag != "" && !agent.SupportsHardReadOnly(ag) {
		perm = store.BotPermAsk
		warnings = append(warnings, fmt.Sprintf("%s does not support strict read-only mode; adjusted role permission to ask", ag))
	}

	hosts := cleanStringSlice(br.ReadOnlyHosts)
	if err := lark.ValidateBotPolicy(hosts, nil); err != nil {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	var mcpServers []string
	if len(br.AllowedMCPServers) > 0 {
		cleaned, ok := agent.CleanMCPServerNames(br.AllowedMCPServers)
		if !ok {
			return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid allowedMcpServers entry (use exact MCP server name without wildcards)")
		}
		mcpServers = cleaned
	}
	var writePaths []string
	if perm != store.BotPermReadOnly {
		writePaths = cleanStringSlice(br.WritePaths)
		if len(writePaths) > maxRoleWritePaths {
			return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "role has too many write paths")
		}
		for _, wp := range writePaths {
			if !validRoleWritePath(wp) {
				return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "invalid role write path %q", wp)
			}
		}
	}

	color := br.Color
	if color < 0 || color >= store.BotColorCount {
		color = 0
	}
	soul := normalizeRoleText(br.Soul)
	if len(soul) > maxRoleSoulBytes {
		return preparedImportRole{}, nil, rpc.Errorf(rpc.CodeBadRequest, "role SOUL.md is too long")
	}

	return preparedImportRole{
		bot: store.Bot{
			Name:              name,
			Description:       desc,
			Agent:             ag,
			Model:             model,
			Effort:            effort,
			Permission:        perm,
			Color:             color,
			ReadOnlyHosts:     hosts,
			WritePaths:        writePaths,
			AllowedMCPServers: mcpServers,
		},
		soul: soul,
	}, warnings, nil
}

// scheduleImport 导入他人分享的定时任务配置包：可自动复用或新建绑定机器人并写入 SOUL.md，默认暂停状态避免自动执行外部脚本。
func (d *Daemon) scheduleImport(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyScheduleCaller(ctx); err != nil {
		return nil, err
	}
	p, err := decodeRPC[scheduleImportParams](raw)
	if err != nil {
		return nil, err
	}
	bundle, err := unmarshalScheduleBundle(p.Bundle)
	if err != nil {
		return nil, err
	}
	if bundle.Schema != scheduleBundleSchema || bundle.Version != scheduleBundleVersion {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unsupported schedule bundle version")
	}

	roleMode := strings.ToLower(strings.TrimSpace(p.RoleMode))
	if roleMode == "" {
		roleMode = "reuse"
	}
	if roleMode != "reuse" && roleMode != "create" && roleMode != "none" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unsupported roleMode %q (reuse, create, none)", p.RoleMode)
	}

	spec := bundle.Schedule
	if name := strings.TrimSpace(p.Name); name != "" {
		spec.Name = name
	}
	spec.Name = strings.TrimSpace(spec.Name)
	spec.Prompt = strings.TrimSpace(spec.Prompt)
	spec.PrecheckCmd = strings.TrimSpace(spec.PrecheckCmd)
	spec.Expr = cronx.NormalizePreset(spec.Expr)
	spec.Timezone = strings.TrimSpace(spec.Timezone)
	spec.Agent = normalizeScheduleAgent(spec.Agent)
	if spec.Name == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule name required")
	}
	if len(spec.Name) > maxScheduleNameBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule name is too long")
	}
	if spec.Prompt == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule prompt required")
	}
	if len(spec.Prompt) > maxSchedulePromptBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule prompt is too long")
	}
	if len(spec.PrecheckCmd) > maxSchedulePrecheckBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "precheck command is too long")
	}

	var proj store.Project
	var wsID string
	var refWS store.Workspace
	if wsSel := strings.TrimSpace(p.Workspace); wsSel != "" {
		w, werr := d.workspace(wsSel)
		if werr != nil {
			return nil, werr
		}
		wsID = w.ID
		refWS = w
		proj, err = d.store.FindProject(w.ProjectID)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeNotFound, "project not found")
		}
	} else if projSel := strings.TrimSpace(p.Project); projSel != "" {
		proj, err = d.store.FindProject(projSel)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeNotFound, "project not found")
		}
	} else {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "project or workspace required")
	}

	now, nextSlot, err := d.validateScheduleCronNext(spec.Expr, spec.Timezone)
	if err != nil {
		return nil, err
	}

	// 托管终端禁止通过 schedule.import 植入 shell / precheck / 立即启用或 skip 提权配置
	if spec.Agent == store.ScheduleAgentShell || spec.PrecheckCmd != "" || p.Enabled {
		if err := d.deskRejectTerminalPeer(ctx, "schedule.import"); err != nil {
			return nil, err
		}
	}

	// 全部预校验在写入任何数据库记录之前完成，防止中途报错留下孤儿机器人。
	var warnings []string
	var existingRole *store.Bot
	var prepRole *preparedImportRole
	var resolvedAgent = spec.Agent
	var perm = strings.ToLower(strings.TrimSpace(spec.Permission))
	var modelName = strings.TrimSpace(spec.Model)
	var effort = strings.TrimSpace(spec.Effort)
	var fast = spec.Fast

	if bundle.Role != nil && spec.Agent != store.ScheduleAgentShell {
		switch roleMode {
		case "reuse":
			if baseName := strings.TrimSpace(bundle.Role.Name); baseName != "" {
				if existing, rerr := d.store.FindBot(baseName); rerr == nil {
					existingRole = &existing
				}
			}
			if existingRole == nil {
				pr, rw, rerr := prepareImportRole(*bundle.Role)
				if rerr != nil {
					return nil, rerr
				}
				prepRole = &pr
				warnings = append(warnings, rw...)
			}
		case "create":
			pr, rw, rerr := prepareImportRole(*bundle.Role)
			if rerr != nil {
				return nil, rerr
			}
			prepRole = &pr
			warnings = append(warnings, rw...)
		}
	}

	// 预先推算最终 agent 与 permission，确保全部合法后再落库
	if existingRole != nil {
		if existingRole.Permission == store.BotPermSkip {
			if err := d.deskRejectTerminalPeer(ctx, "schedule.import (permission=skip)"); err != nil {
				return nil, err
			}
		}
		perm = cmp.Or(existingRole.Permission, store.BotPermAsk)
		modelName = existingRole.Model
		effort = existingRole.Effort
		if ag := agent.NormalizeName(existingRole.Agent); ag != "" {
			resolvedAgent = ag
		} else if resolvedAgent == "" || resolvedAgent == store.ScheduleAgentShell {
			picked, perr := d.pickDefaultMemberAgentFor(perm)
			if perr != nil {
				return nil, perr
			}
			resolvedAgent = picked
		}
	} else if prepRole != nil {
		perm = prepRole.bot.Permission
		modelName = prepRole.bot.Model
		effort = prepRole.bot.Effort
		if prepRole.bot.Agent != "" {
			resolvedAgent = prepRole.bot.Agent
		} else if resolvedAgent == "" || resolvedAgent == store.ScheduleAgentShell {
			picked, perr := d.pickDefaultMemberAgentFor(perm)
			if perr != nil {
				return nil, perr
			}
			resolvedAgent = picked
		}
	} else if resolvedAgent != store.ScheduleAgentShell {
		if perm == store.SchedulePermSkip {
			perm = store.SchedulePermAsk
			warnings = append(warnings, "imported schedule had skip permission; downgraded to ask for safety")
		}
		perm = normalizePerm(perm)
	}

	if !isValidScheduleAgent(resolvedAgent) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "agent required (%s)", allowedScheduleAgents())
	}
	isShell := resolvedAgent == store.ScheduleAgentShell
	if !isShell {
		if perm == store.SchedulePermReadOnly && !agent.SupportsHardReadOnly(resolvedAgent) {
			perm = store.SchedulePermAsk
			warnings = append(warnings, fmt.Sprintf("%s does not support strict read-only mode; adjusted permission to ask", resolvedAgent))
		}
	} else {
		perm = ""
		modelName, effort, fast = "", "", nil
	}

	wsMode := normalizeWSMode(spec.WorkspaceMode)
	if wsMode == store.ScheduleWSNewPerRun && proj.Kind != "git" && len(refWS.Repos) == 0 {
		wsMode = store.ScheduleWSExisting
		warnings = append(warnings, fmt.Sprintf("project %s is not a git repository; adjusted workspace mode to existing", proj.Name))
	}
	sessMode, err := parseSessionMode(spec.SessionMode)
	if err != nil {
		sessMode = store.ScheduleSessionNew
	}
	if isShell || wsMode != store.ScheduleWSExisting {
		sessMode = store.ScheduleSessionNew
	}

	baseBranch := strings.TrimSpace(spec.BaseBranch)
	if baseBranch != "" && proj.Kind == "git" && !gitRefExists(proj.Path, baseBranch) {
		warnings = append(warnings, fmt.Sprintf("base branch %q was not found in %s; cleared to use default branch", baseBranch, proj.Name))
		baseBranch = ""
	}

	var roleID, roleAction, roleName string
	if bundle.Role != nil && !isShell {
		switch {
		case roleMode == "none":
			roleAction = "skipped"
			roleName = bundle.Role.Name
		case existingRole != nil:
			roleID = existingRole.ID
			roleAction = "reused"
			roleName = existingRole.Name
		case prepRole != nil:
			saved, rerr := d.createPreparedImportRole(*prepRole)
			if rerr != nil {
				return nil, rerr
			}
			roleID = saved.ID
			roleAction = "created"
			roleName = saved.Name
		}
	}

	useMem := !isShell && spec.UseMemory
	notifyMob := !isShell && spec.NotifyMobile
	var nextPtr *time.Time
	if p.Enabled {
		nextPtr = &nextSlot
	}

	sc := store.Schedule{
		ID:            store.NewID("sc_"),
		Name:          spec.Name,
		Enabled:       p.Enabled,
		Expr:          spec.Expr,
		Timezone:      spec.Timezone,
		GraceMinutes:  max(0, min(24*60, spec.GraceMinutes)),
		OverlapPolicy: normalizeOverlap(spec.OverlapPolicy),
		PrecheckCmd:   spec.PrecheckCmd,
		PrecheckSec:   normalizePrecheckSec(spec.PrecheckSec),
		ProjectID:     proj.ID,
		WorkspaceID:   wsID,
		WorkspaceMode: wsMode,
		SessionMode:   sessMode,
		BaseBranch:    baseBranch,
		KeepWorktrees: normalizeKeepWorktrees(spec.KeepWorktrees),
		Agent:         resolvedAgent,
		BotID:         roleID,
		Model:         modelName,
		Effort:        effort,
		Fast:          fast,
		Permission:    perm,
		Prompt:        spec.Prompt,
		TimeoutSec:    normalizeTimeoutSec(spec.TimeoutSec),
		UseMemory:     useMem,
		NotifyDesktop: spec.NotifyDesktop,
		NotifyMobile:  notifyMob,
		NextRunAt:     nextPtr,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := d.store.AddSchedule(sc); err != nil {
		if roleAction == "created" && roleID != "" {
			_ = d.store.DeleteBot(roleID)
			d.deleteRoleFiles(roleID)
			d.syncRolePolicies()
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "save schedule: %v", err)
	}
	if useMem && strings.TrimSpace(bundle.Memory) != "" {
		mem := bundle.Memory
		if len(mem) > schedMaxMemoryWrite {
			mem = trimUTF8Bytes(mem, schedMaxMemoryWrite)
			warnings = append(warnings, "imported memory.md exceeded the size limit and was truncated")
		}
		if merr := d.writeScheduleMemoryAtomic(sc.ID, mem); merr != nil {
			warnings = append(warnings, "failed to write imported memory.md")
		}
	}

	var soulForScan string
	if bundle.Role != nil {
		soulForScan = bundle.Role.Soul
	}
	if paths := detectLocalPaths(sc.PrecheckCmd, sc.Prompt, soulForScan, bundle.Memory); len(paths) > 0 {
		warnings = append(warnings, fmt.Sprintf("detected %d source-machine path(s) (e.g. %s); update them to local paths before enabling", len(paths), paths[0]))
	}
	if bundle.Hints != nil && bundle.Hints.HasLarkNotify {
		warnings = append(warnings, "original schedule had Feishu notification configured; re-select a local target if needed")
	}
	if bundle.Hints != nil && bundle.Hints.HadTrustedScripts {
		warnings = append(warnings, "trusted script allowlist from the source role was not imported for safety")
	}

	d.taskNotify()
	d.emitEvent("schedule", "updated", sc.ID, 0)
	d.schedKick()
	return scheduleImportResult{
		Schedule:   d.buildScheduleInfo(sc, nil, nil, nil, nil),
		RoleAction: roleAction,
		RoleName:   roleName,
		Warnings:   warnings,
	}, nil
}

func (d *Daemon) createPreparedImportRole(pr preparedImportRole) (store.Bot, error) {
	baseName := pr.bot.Name
	candidateName := baseName
	for attempt := 0; attempt < 20; attempt++ {
		if attempt > 0 {
			candidateName = fmt.Sprintf("%s (%d)", baseName, attempt+1)
		}
		b := pr.bot
		b.Name = candidateName
		saved, err := d.store.SaveBot(b)
		if errors.Is(err, store.ErrBotNameTaken) {
			continue
		}
		if err != nil {
			return store.Bot{}, rpc.Errorf(rpc.CodeInternal, "import role: %v", err)
		}
		if pr.soul != "" {
			if _, _, serr := d.writeRoleSoul(saved.ID, pr.soul); serr != nil {
				_ = d.store.DeleteBot(saved.ID)
				d.deleteRoleFiles(saved.ID)
				return store.Bot{}, rpc.Errorf(rpc.CodeInternal, "save imported role SOUL.md: %v", serr)
			}
		}
		d.syncRolePolicies()
		return saved, nil
	}
	return store.Bot{}, rpc.Errorf(rpc.CodeConflict, "role %q already exists", baseName)
}

func gitRefExists(repoDir, ref string) bool {
	if strings.TrimSpace(repoDir) == "" || strings.TrimSpace(ref) == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	return cmd.Run() == nil
}
