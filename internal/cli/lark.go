package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strconv"
	"strings"

	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

func cmdLarkProfiles(e *env, args []string) error {
	fs := flag.NewFlagSet("lark profiles", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	var out struct {
		OwnerOpenID string             `json:"ownerOpenId"`
		Profiles    []lark.ProfileInfo `json:"profiles"`
	}
	if err := e.call("lark.profiles", nil, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		if out.OwnerOpenID != "" {
			fmt.Fprintf(e.out, "owner: %s\n", out.OwnerOpenID)
		}
		if len(out.Profiles) == 0 {
			fmt.Fprintln(e.out, "(no lark-cli profiles found; run `lark-cli config init`)")
			return
		}
		for _, p := range out.Profiles {
			mark := " "
			if p.Active {
				mark = "*"
			}
			fmt.Fprintf(e.out, "%s %-22s  app=%s  brand=%s  user=%s\n", mark, p.Name, p.AppID, p.Brand, p.User)
		}
	})
}

func cmdLarkList(e *env, args []string) error {
	fs := flag.NewFlagSet("lark list", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	var out struct {
		OwnerOpenID string           `json:"ownerOpenId"`
		Bots        []lark.BotConfig `json:"bots"`
		Statuses    []lark.BotStatus `json:"statuses"`
	}
	if err := e.call("lark.bots.list", nil, &out); err != nil {
		return err
	}
	stByID := map[string]lark.BotStatus{}
	for _, s := range out.Statuses {
		stByID[s.ID] = s
	}
	return e.emit(out, func() {
		if out.OwnerOpenID != "" {
			fmt.Fprintf(e.out, "owner: %s\n", out.OwnerOpenID)
		}
		if len(out.Bots) == 0 {
			fmt.Fprintln(e.out, "(no Feishu bots configured; run `posse lark add --profile <profile>`)")
			return
		}
		for _, b := range out.Bots {
			st := stByID[b.ID]
			state := "off"
			if b.Enabled {
				allReady := st.MsgReady && st.CardReady && (!b.TaskAgentEnabled() || st.TaskReady)
				switch {
				case allReady:
					state = "ready"
				case st.Running:
					state = "connecting"
				default:
					state = "stopped"
				}
			}
			line := fmt.Sprintf("%-14s  %-16s  profile=%-20s", b.ID, b.Name, b.Profile)
			if b.IsUserMode() {
				line += fmt.Sprintf("  mode=user(%ds)", int(b.EffectivePollInterval().Seconds()))
			}
			if b.TargetBotID != "" {
				line += fmt.Sprintf("  role=%-16s", b.TargetBotID)
			} else {
				line += fmt.Sprintf("  agent=%-11s  perm=%-4s", b.Agent, b.PermissionMode)
			}
			line += fmt.Sprintf("  trigger=%-9s  [%s]", b.TriggerPolicy, state)
			if b.TaskAgentEnabled() {
				taState := st.TaskAgentState
				if taState == "" {
					taState = "connecting"
				}
				line += "  task=" + taState
			}
			if st.PendingDrafts > 0 {
				line += fmt.Sprintf("  drafts=%d", st.PendingDrafts)
			}
			if b.GroupContextCount > 0 {
				line += fmt.Sprintf("  ctx=%d", b.GroupContextCount)
			}
			if len(b.ReadOnlyHosts) > 0 {
				line += fmt.Sprintf("  hosts=%d", len(b.ReadOnlyHosts))
			}
			if len(b.TrustedScripts) > 0 {
				line += fmt.Sprintf("  scripts=%d", len(b.TrustedScripts))
			}
			if b.ApprovalChatID != "" {
				line += "  approvalChat=" + b.ApprovalChatID
			}
			if st.LastError != "" {
				line += "  err=" + st.LastError
			}
			if st.TaskLastError != "" {
				line += "  taskErr=" + st.TaskLastError
			}
			fmt.Fprintln(e.out, line)
		}
	})
}

func cmdLarkAdd(e *env, args []string) error {
	fs := flag.NewFlagSet("lark add", flag.ContinueOnError)
	id := fs.String("id", "", "existing bot ID to update")
	name := fs.String("name", "", "display name")
	profile := fs.String("profile", "", "lark-cli profile name (required)")
	identity := fs.String("identity", "", "identity mode (bot|user; user runs --as user polling)")
	pollInterval := fs.Int("poll-interval", 0, "polling interval in seconds for user mode (5-120, default 20)")
	ws := fs.String("workspace", "", "default Posse workspace ID or name")
	agentName := fs.String("agent", "", "deprecated: default agent when not bound to a global role")
	model := fs.String("model", "", "deprecated: optional model override")
	effort := fs.String("effort", "", "deprecated: optional reasoning effort")
	perm := fs.String("permission", "", "deprecated: permission mode when not bound to a global role")
	trigger := fs.String("trigger", lark.TriggerSelf, "who can trigger in groups (self|allowlist|group)")
	groupCtx := fs.Int("group-context", 0, "auto-include latest N group messages as context (0=off, max 50)")
	role := fs.String("role", "", "default global role ID or name (or legacy role instructions when --role-id is unset)")
	roleID := fs.String("role-id", "", "default global role ID or name")
	discussion := fs.String("discussion", "", "bind to an existing Posse group chat key")
	owner := fs.String("owner", "", "override owner Feishu open_id")
	enable := fs.Bool("enable", true, "enable bot immediately")
	var allowUsers, allowChats, trustedScripts, readOnlyHosts multiFlag
	fs.Var(&allowUsers, "allow-user", "allowed sender open_id (repeatable)")
	fs.Var(&allowChats, "allow-chat", "allowed chat_id (repeatable)")
	fs.Var(&trustedScripts, "trusted-script", "trusted script absolute path or directory ending with / (repeatable)")
	fs.Var(&readOnlyHosts, "read-only-host", "host allowed for read-only curl /api/0/ queries (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("lark add: unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*profile) == "" {
		return fmt.Errorf("lark add: --profile is required")
	}
	if err := lark.ValidateIdentityMode(*identity); err != nil {
		return fmt.Errorf("lark add: %w", err)
	}
	if err := lark.ValidateBotPolicy([]string(readOnlyHosts), []string(trustedScripts)); err != nil {
		return fmt.Errorf("lark add: %w", err)
	}
	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })
	roleSel := strings.TrimSpace(*roleID)
	legacyRole := *role
	if roleSel == "" && strings.TrimSpace(*role) != "" {
		// 支持直接通过 `--role <全局角色名|ID>` 绑定；未命中全局角色时才兼容视作旧版提示词文本
		if rid, rerr := resolveLarkRoleID(e, *role); rerr == nil && rid != "" {
			roleSel = rid
			legacyRole = ""
		}
	}
	var resolvedRole string
	if roleSel != "" {
		var err error
		if resolvedRole, err = resolveLarkRoleID(e, roleSel); err != nil {
			return err
		}
	}
	bot := lark.BotConfig{
		ID:                *id,
		Name:              *name,
		Profile:           *profile,
		Enabled:           *enable,
		IdentityMode:      *identity,
		PollIntervalSec:   *pollInterval,
		WorkspaceID:       *ws,
		Agent:             *agentName,
		Model:             *model,
		Effort:            *effort,
		PermissionMode:    *perm,
		Role:              legacyRole,
		TargetBotID:       resolvedRole,
		DiscussionKey:     strings.TrimSpace(*discussion),
		TriggerPolicy:     *trigger,
		GroupContextCount: *groupCtx,
		AllowedUsers:      []string(allowUsers),
		AllowedChats:      []string(allowChats),
		TrustedScripts:    []string(trustedScripts),
		ReadOnlyHosts:     []string(readOnlyHosts),
	}
	var rev int64
	if existingID := strings.TrimSpace(*id); existingID != "" {
		listed, err := loadLarkBots(e)
		if err != nil {
			return err
		}
		rev = listed.Revision
		for _, b := range listed.Bots {
			if b.ID == existingID {
				if !visited["identity"] {
					bot.IdentityMode = b.IdentityMode
				}
				if !visited["poll-interval"] {
					bot.PollIntervalSec = b.PollIntervalSec
				}
				if !visited["role-id"] {
					bot.TargetBotID = b.TargetBotID
				}
				if !visited["discussion"] {
					bot.DiscussionKey = b.DiscussionKey
				}
				if !visited["allow-user"] {
					bot.AllowedUsers = b.AllowedUsers
				}
				if !visited["allow-chat"] {
					bot.AllowedChats = b.AllowedChats
				}
				if !visited["trusted-script"] {
					bot.TrustedScripts = b.TrustedScripts
				}
				if !visited["read-only-host"] {
					bot.ReadOnlyHosts = b.ReadOnlyHosts
				}
				break
			}
		}
	}
	return saveLarkBot(e, *owner, bot, rev)
}

func cmdLarkEdit(e *env, args []string) error {
	fs := flag.NewFlagSet("lark edit", flag.ContinueOnError)
	id := fs.String("id", "", "existing bot ID")
	name := fs.String("name", "", "display name")
	profile := fs.String("profile", "", "lark-cli profile name")
	identity := fs.String("identity", "", "identity mode (bot|user)")
	pollInterval := fs.Int("poll-interval", 0, "polling interval in seconds for user mode (5-120)")
	ws := fs.String("workspace", "", "default Posse workspace ID or name")
	agentName := fs.String("agent", "", "default agent (antigravity|claude|codex|grok|opencode)")
	model := fs.String("model", "", "optional model override")
	effort := fs.String("effort", "", "optional reasoning effort")
	perm := fs.String("permission", "", "permission mode (ask|skip)")
	trigger := fs.String("trigger", "", "who can trigger in groups (self|allowlist|group)")
	groupCtx := fs.Int("group-context", 0, "auto-include latest N group messages as context (0=off, max 50)")
	role := fs.String("role", "", "default role / instructions for this bot")
	roleID := fs.String("role-id", "", "default global role ID or name (empty clears)")
	discussion := fs.String("discussion", "", "bind to an existing Posse group chat key (empty clears)")
	approvalChat := fs.String("approval-chat", "", "dedicated Feishu approval chat_id (empty clears; never triggers agent)")
	extDMPolicy := fs.String("ext-dm-policy", "", "external colleague DM policy (off|allowlist)")
	extDMRole := fs.String("ext-dm-role", "", "dedicated role ID or name for external colleague DMs")
	extDMWS := fs.String("ext-dm-workspace", "", "dedicated workspace ID or name for external colleague DMs")
	extDMMaxPerm := fs.String("ext-dm-max-perm", "", "max permission for external colleague DMs (readonly|ask)")
	extDMMinSandbox := fs.String("ext-dm-min-sandbox", "", "min sandbox boundary for external colleague DMs (readonly|workspace|default)")
	extDMMaxConc := fs.Int("ext-dm-max-concurrent", 0, "max concurrent external DM runs (0=unlimited)")
	extDMRate := fs.Int("ext-dm-rate-limit", 0, "max external DM runs per user per hour (0=unlimited)")
	clearExtDMUsers := fs.Bool("clear-ext-dm-users", false, "clear external DM allowlist")
	owner := fs.String("owner", "", "override owner Feishu open_id")
	enable := fs.Bool("enable", false, "enable or disable bot")
	clearScripts := fs.Bool("clear-trusted-scripts", false, "clear all trusted scripts")
	clearHosts := fs.Bool("clear-read-only-hosts", false, "clear all read-only hosts")
	var allowUsers, allowChats, trustedScripts, readOnlyHosts, extDMUsers multiFlag
	fs.Var(&allowUsers, "allow-user", "allowed sender open_id (repeatable)")
	fs.Var(&allowChats, "allow-chat", "allowed chat_id (repeatable)")
	fs.Var(&trustedScripts, "trusted-script", "trusted script absolute path or directory ending with / (repeatable)")
	fs.Var(&readOnlyHosts, "read-only-host", "host allowed for read-only curl /api/0/ queries (repeatable)")
	fs.Var(&extDMUsers, "ext-dm-user", "allowed external colleague DM open_id (repeatable)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 || (strings.TrimSpace(*id) != "" && len(pos) > 0) {
		return fmt.Errorf("lark edit: too many arguments")
	}
	target := strings.TrimSpace(*id)
	if target == "" && len(pos) > 0 {
		target = strings.TrimSpace(pos[0])
	}
	if target == "" {
		return fmt.Errorf("lark edit: bot ID required")
	}
	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })
	var checkHosts, checkScripts []string
	if !*clearHosts && visited["read-only-host"] {
		checkHosts = []string(readOnlyHosts)
	}
	if !*clearScripts && visited["trusted-script"] {
		checkScripts = []string(trustedScripts)
	}
	if visited["identity"] {
		if err := lark.ValidateIdentityMode(*identity); err != nil {
			return fmt.Errorf("lark edit: %w", err)
		}
	}
	if err := lark.ValidateBotPolicy(checkHosts, checkScripts); err != nil {
		return fmt.Errorf("lark edit: %w", err)
	}
	var resolvedRole string
	if visited["role-id"] {
		if resolvedRole, err = resolveLarkRoleID(e, *roleID); err != nil {
			return err
		}
	}
	var resolvedExtDMRole string
	if visited["ext-dm-role"] {
		if resolvedExtDMRole, err = resolveLarkRoleID(e, *extDMRole); err != nil {
			return err
		}
	}
	listed, err := loadLarkBots(e)
	if err != nil {
		return err
	}
	bot, found := findLarkBot(listed.Bots, target)
	if !found {
		return fmt.Errorf("lark edit: bot %q not found", target)
	}
	if visited["role-id"] {
		bot.TargetBotID = resolvedRole
		if bot.OwnerDM != nil {
			bot.OwnerDM.TargetBotID = resolvedRole
		}
	}
	if visited["discussion"] {
		bot.DiscussionKey = strings.TrimSpace(*discussion)
	}
	if visited["approval-chat"] {
		bot.ApprovalChatID = strings.TrimSpace(*approvalChat)
		if bot.ApprovalChatID == "" {
			bot.Approval = nil
		} else {
			bot.Approval = &lark.ApprovalConfig{Target: lark.ApprovalTargetChat, ChatID: bot.ApprovalChatID}
		}
	}
	if visited["ext-dm-policy"] || visited["ext-dm-role"] || visited["ext-dm-workspace"] || visited["ext-dm-max-perm"] || visited["ext-dm-min-sandbox"] ||
		visited["ext-dm-max-concurrent"] || visited["ext-dm-rate-limit"] || visited["ext-dm-user"] || *clearExtDMUsers {
		if bot.ExternalDM == nil {
			bot.ExternalDM = &lark.ExternalDMConfig{Policy: lark.ExternalDMOff, MaxPermission: lark.PermReadOnly}
		}
		if visited["ext-dm-policy"] {
			bot.ExternalDM.Policy = strings.ToLower(strings.TrimSpace(*extDMPolicy))
		}
		if visited["ext-dm-role"] {
			bot.ExternalDM.TargetBotID = resolvedExtDMRole
		}
		if visited["ext-dm-workspace"] {
			bot.ExternalDM.WorkspaceID = strings.TrimSpace(*extDMWS)
		}
		if visited["ext-dm-max-perm"] {
			bot.ExternalDM.MaxPermission = strings.ToLower(strings.TrimSpace(*extDMMaxPerm))
		}
		if visited["ext-dm-min-sandbox"] {
			switch strings.ToLower(strings.TrimSpace(*extDMMinSandbox)) {
			case "", "default":
				bot.ExternalDM.MinSandbox = ""
			case lark.SandboxReadOnly, lark.SandboxWorkspace:
				bot.ExternalDM.MinSandbox = strings.ToLower(strings.TrimSpace(*extDMMinSandbox))
			default:
				return fmt.Errorf("lark edit: invalid --ext-dm-min-sandbox %q (readonly|workspace|default)", *extDMMinSandbox)
			}
		}
		if visited["ext-dm-max-concurrent"] {
			bot.ExternalDM.MaxConcurrent = *extDMMaxConc
		}
		if visited["ext-dm-rate-limit"] {
			bot.ExternalDM.RateLimitPerHour = *extDMRate
		}
		if *clearExtDMUsers {
			bot.ExternalDM.AllowedUsers = nil
		} else if visited["ext-dm-user"] {
			bot.ExternalDM.AllowedUsers = []string(extDMUsers)
		}
	}
	if visited["name"] {
		bot.Name = *name
	}
	if visited["profile"] {
		bot.Profile = *profile
	}
	if visited["identity"] {
		bot.IdentityMode = *identity
	}
	if visited["poll-interval"] {
		bot.PollIntervalSec = *pollInterval
	}
	if visited["workspace"] {
		bot.WorkspaceID = *ws
		if bot.OwnerDM != nil {
			bot.OwnerDM.WorkspaceID = *ws
		}
	}
	if visited["agent"] {
		prev := strings.ToLower(strings.TrimSpace(bot.Agent))
		if prev == "" || prev == "agy" {
			prev = "antigravity"
		}
		next := strings.ToLower(strings.TrimSpace(*agentName))
		if next == "" || next == "agy" {
			next = "antigravity"
		}
		bot.Agent = *agentName
		if prev != next {
			if !visited["model"] {
				bot.Model = ""
			}
			if !visited["effort"] {
				bot.Effort = ""
			}
		}
	}
	if visited["model"] {
		bot.Model = *model
	}
	if visited["effort"] {
		bot.Effort = *effort
	}
	if visited["permission"] {
		bot.PermissionMode = *perm
	}
	if visited["trigger"] {
		bot.TriggerPolicy = *trigger
		if bot.GroupDefaults != nil {
			bot.GroupDefaults.TriggerPolicy = *trigger
		}
	}
	if visited["group-context"] {
		bot.GroupContextCount = *groupCtx
		if bot.GroupDefaults != nil {
			bot.GroupDefaults.GroupContextCount = *groupCtx
		}
	}
	if visited["role"] {
		bot.Role = *role
	}
	if visited["enable"] {
		bot.Enabled = *enable
	}
	if visited["allow-user"] {
		bot.AllowedUsers = []string(allowUsers)
	}
	if visited["allow-chat"] {
		bot.AllowedChats = []string(allowChats)
	}
	if *clearScripts {
		bot.TrustedScripts = nil
	} else if visited["trusted-script"] {
		bot.TrustedScripts = []string(trustedScripts)
	}
	if *clearHosts {
		bot.ReadOnlyHosts = nil
	} else if visited["read-only-host"] {
		bot.ReadOnlyHosts = []string(readOnlyHosts)
	}
	return saveLarkBot(e, *owner, bot, listed.Revision)
}

// saveLarkBot 保存机器人默认配置；preserveChats 让常驻进程沿用现有路由绑定，CLI 改默认值不会丢群配置。
func saveLarkBot(e *env, owner string, bot lark.BotConfig, rev int64) error {
	params := map[string]any{"ownerOpenId": owner, "bot": bot, "preserveChats": true}
	if rev > 0 {
		params["expectedRev"] = rev
	}
	var saved lark.BotConfig
	if err := e.call("lark.bots.save", params, &saved); err != nil {
		return err
	}
	return e.emit(saved, func() {
		line := fmt.Sprintf("saved bot %s (%s, profile=%s, agent=%s, enabled=%v",
			saved.ID, saved.Name, saved.Profile, saved.Agent, saved.Enabled)
		if saved.TargetBotID != "" {
			line += ", role=" + saved.TargetBotID
		}
		if saved.DiscussionKey != "" {
			line += ", discussion=" + saved.DiscussionKey
		}
		fmt.Fprintln(e.out, line+")")
	})
}

type larkBotsListing struct {
	Revision    int64            `json:"revision"`
	OwnerOpenID string           `json:"ownerOpenId"`
	Bots        []lark.BotConfig `json:"bots"`
}

func loadLarkBots(e *env) (larkBotsListing, error) {
	var listed larkBotsListing
	err := e.call("lark.bots.list", nil, &listed)
	return listed, err
}

// findLarkBot 按 ID、显示名或 lark-cli profile 查找机器人，ID 精确匹配优先。
func findLarkBot(bots []lark.BotConfig, target string) (lark.BotConfig, bool) {
	target = strings.TrimSpace(target)
	if target == "" {
		return lark.BotConfig{}, false
	}
	for _, b := range bots {
		if b.ID == target {
			return b, true
		}
	}
	for _, b := range bots {
		if b.Name == target || b.Profile == target {
			return b, true
		}
	}
	return lark.BotConfig{}, false
}

// resolveLarkRoleID 把角色名或 ID 换成全局角色 ID；空串表示清除绑定。
func resolveLarkRoleID(e *env, sel string) (string, error) {
	sel = strings.TrimSpace(sel)
	if sel == "" {
		return "", nil
	}
	var r store.Bot
	if err := e.call("bot.get", map[string]string{"role": sel}, &r); err != nil {
		return "", err
	}
	if r.ID == "" {
		return "", fmt.Errorf("role %q not found", sel)
	}
	return r.ID, nil
}

func cmdLarkToggle(on bool) func(*env, []string) error {
	name := "lark disable"
	if on {
		name = "lark enable"
	}
	return func(e *env, args []string) error {
		fs := flag.NewFlagSet(name, flag.ContinueOnError)
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return fmt.Errorf("%s: bot ID required", name)
		}
		var saved lark.BotConfig
		if err := e.call("lark.bots.toggle", map[string]any{"id": fs.Arg(0), "enabled": on}, &saved); err != nil {
			return err
		}
		return e.emit(saved, func() {
			fmt.Fprintf(e.out, "%s: enabled=%v\n", saved.ID, saved.Enabled)
		})
	}
}

func cmdLarkRemove(e *env, args []string) error {
	fs := flag.NewFlagSet("lark rm", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("lark rm: bot ID required")
	}
	var out map[string]bool
	if err := e.call("lark.bots.delete", map[string]any{"id": fs.Arg(0)}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "removed %s\n", fs.Arg(0))
	})
}

// larkChatRow 是 `lark chat list` 的一行：路由绑定加上解析出的角色名。
type larkChatRow struct {
	lark.ChatOverride
	RoleName string `json:"roleName,omitempty"`
}

func (r *larkChatRow) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &r.ChatOverride); err != nil {
		return err
	}
	var extra struct {
		RoleName string `json:"roleName,omitempty"`
	}
	if err := json.Unmarshal(data, &extra); err != nil {
		return err
	}
	r.RoleName = extra.RoleName
	return nil
}

func cmdLarkChatList(e *env, args []string) error {
	fs := flag.NewFlagSet("lark chat list", flag.ContinueOnError)
	joined := fs.Bool("joined", false, "list chats the bot has joined on Feishu instead of configured bindings")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return need(nil, 1, "lark chat list")
	}
	listed, err := loadLarkBots(e)
	if err != nil {
		return err
	}
	bot, ok := findLarkBot(listed.Bots, pos[0])
	if !ok {
		return fmt.Errorf("lark chat list: bot %q not found", pos[0])
	}
	if *joined {
		var res lark.ChatListResult
		if err := e.call("lark.bots.chats", map[string]any{"botId": bot.ID}, &res); err != nil {
			return err
		}
		return e.emit(res, func() {
			if len(res.Chats) == 0 {
				fmt.Fprintln(e.out, "(bot has not joined any group chats)")
				return
			}
			for _, c := range res.Chats {
				mark := " "
				if _, bound := bot.ChatOverrideOf(c.ChatID); bound {
					mark = "*"
				}
				if c.ChatType == "p2p" {
					fmt.Fprintf(e.out, "%s %-24s  [p2p] %s\n", mark, c.ChatID, c.Name)
				} else {
					fmt.Fprintf(e.out, "%s %-24s  %s\n", mark, c.ChatID, c.Name)
				}
			}
			if res.HasMore {
				fmt.Fprintln(e.out, "(more chats not shown)")
			}
		})
	}
	names := larkBotNames(e, bot.Chats)
	rows := make([]larkChatRow, 0, len(bot.Chats))
	for _, c := range bot.Chats {
		rows = append(rows, larkChatRow{ChatOverride: c, RoleName: names[c.TargetBotID]})
	}
	out := struct {
		BotID    string        `json:"botId"`
		Revision int64         `json:"revision"`
		Chats    []larkChatRow `json:"chats"`
	}{bot.ID, listed.Revision, rows}
	return e.emit(out, func() {
		if len(rows) == 0 {
			fmt.Fprintf(e.out, "(no chat bindings for %s; run `posse lark chat set %s <chatId>`)\n", bot.ID, bot.ID)
			return
		}
		for _, r := range rows {
			fmt.Fprintln(e.out, formatLarkChatRow(r))
		}
	})
}

func formatLarkChatRow(r larkChatRow) string {
	inherit := func(v string) string {
		if v == "" {
			return "-"
		}
		return v
	}
	role := "-"
	switch {
	case r.RoleName != "" && r.TargetBotID != "":
		role = r.RoleName + "(" + r.TargetBotID + ")"
	case r.TargetBotID != "":
		role = r.TargetBotID
	}
	ctx := "-"
	if r.GroupContextCount != nil {
		ctx = strconv.Itoa(*r.GroupContextCount)
	}
	nm := r.EffectiveNoMentionPolicy()
	if nm == lark.NoMentionAllowlist {
		nm = fmt.Sprintf("allowlist(%d)", len(r.NoMentionAllowlist))
	}
	line := fmt.Sprintf("%-24s  %-16s  role=%s  discussion=%s  trigger=%s  noMention=%s  ctx=%s",
		r.ChatID, inherit(r.Name), role, inherit(r.DiscussionKey), inherit(r.TriggerPolicy), nm, ctx)
	if len(r.AllowedUsers) > 0 {
		line += fmt.Sprintf("  allowUsers=%d", len(r.AllowedUsers))
	}
	if r.MaxPermission != "" {
		line += "  maxPerm=" + r.MaxPermission
	}
	if r.MinSandbox != "" {
		line += "  minSandbox=" + r.MinSandbox
	}
	if r.OwnerBypass != nil {
		line += fmt.Sprintf("  ownerBypass=%v", *r.OwnerBypass)
	}
	if r.IsP2P() {
		line += "  type=p2p"
	}
	if r.IsP2P() || r.ReplyTrigger != "" || r.OutboundMode != "" || r.ReplyPrefix != nil || r.StopSlopEnabled != nil || r.LoopLimit > 0 {
		if !r.IsP2P() {
			line += fmt.Sprintf("  wake=%s", r.EffectiveReplyTrigger())
		}
		line += fmt.Sprintf("  outbound=%s  slop=%v", r.EffectiveOutboundMode(), r.EffectiveStopSlopEnabled())
		if r.LoopLimit > 0 {
			line += fmt.Sprintf("  loop=%d", r.EffectiveLoopLimit())
		}
	}
	return line
}

// larkRoleNames 尽力把绑定里的角色 ID 换成显示名；查不到时只显示 ID。
func larkBotNames(e *env, chats []lark.ChatOverride) map[string]string {
	names := map[string]string{}
	hasRole := false
	for _, c := range chats {
		if c.TargetBotID != "" {
			hasRole = true
			break
		}
	}
	if !hasRole {
		return names
	}
	var out struct {
		Bots []store.Bot `json:"bots"`
	}
	if err := e.call("bot.list", nil, &out); err != nil {
		return names
	}
	for _, r := range out.Bots {
		names[r.ID] = r.Name
	}
	return names
}

func cmdLarkChatSet(e *env, args []string) error {
	fs := flag.NewFlagSet("lark chat set", flag.ContinueOnError)
	chatType := fs.String("chat-type", "", "chat type (group|p2p; p2p for user-mode 1:1 colleague DM)")
	name := fs.String("name", "", "binding display name (empty inherits the bot name)")
	roleFlag := fs.String("role", "", "global role ID or name (empty inherits the bot role)")
	roleID := fs.String("role-id", "", "alias of --role: global role ID or name")
	discussion := fs.String("discussion", "", "bind to an existing Posse group chat key (empty auto-creates)")
	ws := fs.String("workspace", "", "Posse workspace ID or name (empty inherits)")
	trigger := fs.String("trigger", "", "who can trigger (self|allowlist|group, empty inherits)")
	maxPerm := fs.String("max-permission", "", "per-group startup permission cap (readonly|ask|skip, empty inherits)")
	minSandbox := fs.String("min-sandbox", "", "per-group sandbox boundary cap (readonly|workspace|host|default, empty inherits)")
	ownerBypass := fs.String("owner-bypass", "", "owner bypass for ask roles in this group (on|off|default)")
	groupCtx := fs.String("group-context", "", "auto-include latest N group messages (0-50, empty inherits)")
	noMention := fs.String("no-mention", "", "trigger without @mention (off|all|allowlist|true|false)")
	replyTrigger := fs.String("reply-trigger", "", "user-mode group wake scope (mention_only|mention_or_reply|all)")
	outbound := fs.String("outbound", "", "user-mode outbound mode (draft|auto)")
	prefix := fs.String("prefix", "", "user-mode outbound reply prefix (default \"🤖：\", empty disables)")
	stylePath := fs.String("style-path", "", "custom chat-style.md path (empty uses ~/.config/stop-slop-zh/chat-style.md)")
	stopSlop := fs.String("stop-slop", "", "enable stop-slop --chat outbound gate (true|false)")
	stopSlopRetry := fs.Int("stop-slop-retry", lark.DefaultStopSlopMaxRetry, "max auto-rewrite retries when blocked by stop-slop (0-3)")
	loopLimit := fs.Int("loop-limit", 0, "loop-guard send limit per chat (1-50, default 10)")
	var allowUsers, noMentionUsers multiFlag
	fs.Var(&allowUsers, "allow-user", "per-group trigger allowlist user/bot ID (repeatable)")
	clearAllowUsers := fs.Bool("clear-allow-users", false, "clear per-group trigger allowlist (inherit app allowlist)")
	fs.Var(&noMentionUsers, "no-mention-user", "no-@ allowlist user/bot ID (repeatable)")
	clearNoMentionUsers := fs.Bool("clear-no-mention-users", false, "clear no-@ allowlist")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return need(nil, 2, "lark chat set")
	}
	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })
	chatID := strings.TrimSpace(pos[1])
	switch *trigger {
	case "", lark.TriggerSelf, lark.TriggerAllowlist, lark.TriggerGroup:
	default:
		return fmt.Errorf("lark chat set: invalid --trigger %q (self|allowlist|group)", *trigger)
	}
	var ctxCount *int
	if v := strings.TrimSpace(*groupCtx); visited["group-context"] && v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 50 {
			return fmt.Errorf("lark chat set: --group-context must be 0-50 or empty, got %q", *groupCtx)
		}
		ctxCount = &n
	}
	var mention bool
	var mentionPolicy string
	if visited["no-mention"] {
		switch strings.ToLower(strings.TrimSpace(*noMention)) {
		case "off", "false", "0":
			mention = false
			mentionPolicy = lark.NoMentionOff
		case "all", "true", "1":
			mention = true
			mentionPolicy = lark.NoMentionAll
		case lark.NoMentionAllowlist:
			mention = true
			mentionPolicy = lark.NoMentionAllowlist
		default:
			return fmt.Errorf("lark chat set: --no-mention must be off|all|allowlist|true|false, got %q", *noMention)
		}
	}
	var resolvedRole string
	roleUpdated := visited["role"] || visited["role-id"]
	if roleUpdated {
		sel := *roleID
		if !visited["role-id"] {
			sel = *roleFlag
		}
		if resolvedRole, err = resolveLarkRoleID(e, sel); err != nil {
			return err
		}
	}
	listed, err := loadLarkBots(e)
	if err != nil {
		return err
	}
	bot, ok := findLarkBot(listed.Bots, pos[0])
	if !ok {
		return fmt.Errorf("lark chat set: bot %q not found", pos[0])
	}
	// 常驻进程整条替换绑定，所以先取现值，只改显式传入的字段，旧版覆写字段原样带回
	ov, _ := bot.ChatOverrideOf(chatID)
	ov.ChatID = chatID
	if visited["chat-type"] {
		if err := lark.ValidateChatType(*chatType); err != nil {
			return fmt.Errorf("lark chat set: %w", err)
		}
		ov.ChatType = strings.ToLower(strings.TrimSpace(*chatType))
	}
	if visited["name"] {
		ov.Name = strings.TrimSpace(*name)
	}
	if roleUpdated {
		ov.TargetBotID = resolvedRole
	}
	if visited["discussion"] {
		ov.DiscussionKey = strings.TrimSpace(*discussion)
	}
	if visited["workspace"] {
		ov.WorkspaceID = strings.TrimSpace(*ws)
	}
	if visited["trigger"] {
		ov.TriggerPolicy = *trigger
	}
	if visited["max-permission"] {
		switch strings.ToLower(strings.TrimSpace(*maxPerm)) {
		case "", lark.PermReadOnly, lark.PermAsk, lark.PermSkip:
			ov.MaxPermission = strings.ToLower(strings.TrimSpace(*maxPerm))
		default:
			return fmt.Errorf("lark chat set: invalid --max-permission %q (readonly|ask|skip)", *maxPerm)
		}
	}
	if visited["min-sandbox"] {
		switch strings.ToLower(strings.TrimSpace(*minSandbox)) {
		case "", "default":
			ov.MinSandbox = ""
		case lark.SandboxReadOnly, lark.SandboxWorkspace, lark.SandboxHost:
			ov.MinSandbox = strings.ToLower(strings.TrimSpace(*minSandbox))
		default:
			return fmt.Errorf("lark chat set: invalid --min-sandbox %q (readonly|workspace|host|default)", *minSandbox)
		}
	}
	if visited["owner-bypass"] {
		switch strings.ToLower(strings.TrimSpace(*ownerBypass)) {
		case "", "default":
			ov.OwnerBypass = nil
		case "on", "true", "1":
			v := true
			ov.OwnerBypass = &v
		case "off", "false", "0":
			v := false
			ov.OwnerBypass = &v
		default:
			return fmt.Errorf("lark chat set: invalid --owner-bypass %q (on|off|default)", *ownerBypass)
		}
	}
	if visited["group-context"] {
		ov.GroupContextCount = ctxCount
	}
	if visited["no-mention"] {
		ov.NoMention = mention
		ov.NoMentionPolicy = mentionPolicy
	}
	if visited["reply-trigger"] {
		switch strings.ToLower(strings.TrimSpace(*replyTrigger)) {
		case "", lark.UserTriggerMentionOnly, lark.UserTriggerMentionOrReply, lark.UserTriggerAll:
			ov.ReplyTrigger = strings.ToLower(strings.TrimSpace(*replyTrigger))
		default:
			return fmt.Errorf("lark chat set: invalid --reply-trigger %q (mention_only|mention_or_reply|all)", *replyTrigger)
		}
	}
	if visited["outbound"] {
		switch strings.ToLower(strings.TrimSpace(*outbound)) {
		case "", lark.OutboundDraft, lark.OutboundAuto:
			ov.OutboundMode = strings.ToLower(strings.TrimSpace(*outbound))
		default:
			return fmt.Errorf("lark chat set: invalid --outbound %q (draft|auto)", *outbound)
		}
	}
	if visited["prefix"] {
		v := *prefix
		ov.ReplyPrefix = &v
	}
	if visited["style-path"] {
		ov.StyleProfilePath = strings.TrimSpace(*stylePath)
	}
	if visited["stop-slop"] {
		switch strings.ToLower(strings.TrimSpace(*stopSlop)) {
		case "true", "1", "on":
			v := true
			ov.StopSlopEnabled = &v
		case "false", "0", "off":
			v := false
			ov.StopSlopEnabled = &v
		default:
			return fmt.Errorf("lark chat set: --stop-slop must be true|false, got %q", *stopSlop)
		}
	}
	if visited["stop-slop-retry"] {
		n := *stopSlopRetry
		if n < 0 || n > 3 {
			return fmt.Errorf("lark chat set: --stop-slop-retry must be 0-3, got %d", n)
		}
		ov.StopSlopMaxRetry = &n
	}
	if visited["loop-limit"] {
		if *loopLimit < 0 || *loopLimit > 50 {
			return fmt.Errorf("lark chat set: --loop-limit must be 0-50, got %d", *loopLimit)
		}
		ov.LoopLimit = *loopLimit
	}
	if *clearAllowUsers {
		ov.AllowedUsers = nil
	} else if visited["allow-user"] {
		ov.AllowedUsers = []string(allowUsers)
	}
	if *clearNoMentionUsers {
		ov.NoMentionAllowlist = nil
	} else if visited["no-mention-user"] {
		ov.NoMentionAllowlist = []string(noMentionUsers)
	}
	if err := lark.ValidateChatOverride(ov); err != nil {
		return fmt.Errorf("lark chat set: %w", err)
	}
	params := map[string]any{"botId": bot.ID, "chat": ov}
	if listed.Revision > 0 {
		params["expectedRev"] = listed.Revision
	}
	var saved lark.BotConfig
	if err := e.call("lark.bots.chat.save", params, &saved); err != nil {
		return err
	}
	cur, ok := saved.ChatOverrideOf(chatID)
	if !ok {
		cur = ov
	}
	row := larkChatRow{ChatOverride: cur}
	if cur.TargetBotID != "" {
		row.RoleName = larkBotNames(e, []lark.ChatOverride{cur})[cur.TargetBotID]
	}
	return e.emit(row, func() {
		fmt.Fprintf(e.out, "saved chat binding for %s:\n%s\n", saved.ID, formatLarkChatRow(row))
	})
}

func cmdLarkChatRemove(e *env, args []string) error {
	fs := flag.NewFlagSet("lark chat rm", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return need(nil, 2, "lark chat rm")
	}
	chatID := strings.TrimSpace(pos[1])
	listed, err := loadLarkBots(e)
	if err != nil {
		return err
	}
	bot, ok := findLarkBot(listed.Bots, pos[0])
	if !ok {
		return fmt.Errorf("lark chat rm: bot %q not found", pos[0])
	}
	if _, bound := bot.ChatOverrideOf(chatID); !bound {
		return fmt.Errorf("lark chat rm: chat %q has no binding on bot %s", chatID, bot.ID)
	}
	params := map[string]any{"botId": bot.ID, "chatId": chatID}
	if listed.Revision > 0 {
		params["expectedRev"] = listed.Revision
	}
	var saved lark.BotConfig
	if err := e.call("lark.bots.chat.delete", params, &saved); err != nil {
		return err
	}
	out := map[string]any{"botId": saved.ID, "chatId": chatID, "removed": true}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "removed chat binding %s from %s\n", chatID, saved.ID)
	})
}

func cmdLarkDrafts(e *env, args []string) error {
	fs := flag.NewFlagSet("lark drafts", flag.ContinueOnError)
	botSel := fs.String("bot", "", "filter by Feishu connection ID or name")
	chatID := fs.String("chat", "", "filter by chat_id")
	all := fs.Bool("all", false, "include sent/skipped/superseded drafts (default pending only)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	status := lark.DraftStatusPending
	if *all {
		status = ""
	}
	botID := strings.TrimSpace(*botSel)
	if botID != "" {
		if listed, err := loadLarkBots(e); err == nil {
			if b, ok := findLarkBot(listed.Bots, botID); ok {
				botID = b.ID
			}
		}
	}
	var out struct {
		Drafts []lark.UserDraft `json:"drafts"`
	}
	if err := e.call("lark.drafts.list", map[string]any{
		"botId":  botID,
		"chatId": strings.TrimSpace(*chatID),
		"status": status,
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		if len(out.Drafts) == 0 {
			fmt.Fprintln(e.out, "(no user-mode drafts)")
			return
		}
		for _, d := range out.Drafts {
			chat := d.ChatName
			if chat == "" {
				chat = d.ChatID
			}
			fmt.Fprintf(e.out, "%-14s  [%-10s]  %s", d.ID, d.Status, chat)
			if d.DegradedReason != "" {
				fmt.Fprintf(e.out, "  (%s)", d.DegradedReason)
			}
			fmt.Fprintln(e.out)
			if d.SourceText != "" {
				fmt.Fprintf(e.out, "  from %s: %s\n", d.SenderName, d.SourceText)
			}
			fmt.Fprintf(e.out, "  draft: %s\n", lark.FormatUserReply(d.DraftText, d.Prefix))
		}
	})
}

func cmdLarkDraftApprove(e *env, args []string) error {
	fs := flag.NewFlagSet("lark draft approve", flag.ContinueOnError)
	text := fs.String("text", "", "override draft text before sending")
	force := fs.Bool("force", false, "skip stop-slop gate re-check on edited text")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return need(nil, 1, "lark draft approve")
	}
	var saved lark.UserDraft
	if err := e.call("lark.drafts.approve", map[string]any{
		"id":    strings.TrimSpace(pos[0]),
		"text":  *text,
		"force": *force,
	}, &saved); err != nil {
		return err
	}
	return e.emit(saved, func() {
		fmt.Fprintf(e.out, "sent draft %s (message_id=%s): %s\n", saved.ID, saved.SentMessageID, saved.FinalText)
	})
}

func cmdLarkDraftSkip(e *env, args []string) error {
	fs := flag.NewFlagSet("lark draft skip", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return need(nil, 1, "lark draft skip")
	}
	var saved lark.UserDraft
	if err := e.call("lark.drafts.skip", map[string]any{"id": strings.TrimSpace(pos[0])}, &saved); err != nil {
		return err
	}
	return e.emit(saved, func() {
		fmt.Fprintf(e.out, "skipped draft %s\n", saved.ID)
	})
}

func cmdLarkResume(e *env, args []string) error {
	fs := flag.NewFlagSet("lark resume", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return need(nil, 2, "lark resume")
	}
	listed, err := loadLarkBots(e)
	if err != nil {
		return err
	}
	bot, ok := findLarkBot(listed.Bots, pos[0])
	if !ok {
		return fmt.Errorf("lark resume: bot %q not found", pos[0])
	}
	var out map[string]bool
	if err := e.call("lark.user.resume", map[string]any{"botId": bot.ID, "chatId": strings.TrimSpace(pos[1])}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "resumed loop guard for %s / %s\n", bot.ID, strings.TrimSpace(pos[1]))
	})
}

func cmdLarkStyle(e *env, args []string) error {
	fs := flag.NewFlagSet("lark style", flag.ContinueOnError)
	path := fs.String("path", "", "custom chat-style.md path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var st lark.StyleStatus
	if err := e.call("lark.style.status", map[string]any{"path": strings.TrimSpace(*path)}, &st); err != nil {
		var re *rpc.Error
		if errors.As(err, &re) || strings.TrimSpace(e.host) != "" {
			return err
		}
		// 本机 Daemon 未运行时才直接本机探测
		st = lark.InspectStyleStatus(strings.TrimSpace(*path))
	}
	return e.emit(st, func() {
		fmt.Fprintf(e.out, "style file: %s (exists=%v, rules=%d)\n", st.StylePath, st.StyleExists, st.RuleCount)
		if st.StopSlopReady {
			fmt.Fprintf(e.out, "stop-slop:  %s (%s)\n", st.StopSlopVersion, st.StopSlopBin)
		} else {
			fmt.Fprintln(e.out, "stop-slop:  not installed (run: posse lark style install-checker)")
		}
		if st.SkillReady {
			fmt.Fprintf(e.out, "skill:      ok (%s)\n", st.SkillPath)
		} else {
			fmt.Fprintf(e.out, "skill:      not installed (run: %s)\n", lark.StopSlopSkillInstallCmd)
		}
	})
}

func cmdLarkStatus(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("lark status", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse lark status")
	}
	var out struct {
		Revision    int64            `json:"revision"`
		OwnerOpenID string           `json:"ownerOpenId"`
		Statuses    []lark.BotStatus `json:"statuses"`
	}
	if err := e.call("lark.status", nil, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		if out.OwnerOpenID != "" {
			fmt.Fprintf(e.out, "owner: %s  rev=%d\n", out.OwnerOpenID, out.Revision)
		}
		if len(out.Statuses) == 0 {
			fmt.Fprintln(e.out, "(no active Feishu gateways)")
			return
		}
		for _, st := range out.Statuses {
			state := "stopped"
			taskNeedReady := st.TaskAgentState != "" && st.TaskAgentState != lark.TaskAgentStateDisabled
			switch {
			case st.MsgReady && st.CardReady && (!taskNeedReady || st.TaskReady):
				state = "ready"
			case st.Running:
				state = "connecting"
			}
			line := fmt.Sprintf("%-14s  [%s]", st.ID, state)
			if taskNeedReady {
				line += "  task=" + st.TaskAgentState
			}
			if st.PendingDrafts > 0 {
				line += fmt.Sprintf("  drafts=%d", st.PendingDrafts)
			}
			if st.LastError != "" {
				line += "  err=" + st.LastError
			}
			if st.TaskLastError != "" {
				line += "  taskErr=" + st.TaskLastError
			}
			fmt.Fprintln(e.out, line)
		}
	})
}

func cmdLarkChatSenders(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("lark chat senders", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return need(nil, 2, "lark chat senders")
	}
	listed, err := loadLarkBots(e)
	if err != nil {
		return err
	}
	bot, ok := findLarkBot(listed.Bots, pos[0])
	if !ok {
		return fmt.Errorf("lark chat senders: bot %q not found", pos[0])
	}
	var out lark.ChatSendersResult
	if err := e.call("lark.bots.chat.senders", map[string]any{
		"botId":  bot.ID,
		"chatId": strings.TrimSpace(pos[1]),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		if len(out.Senders) == 0 {
			fmt.Fprintln(e.out, "(no senders found)")
			return
		}
		for _, s := range out.Senders {
			kind := s.SenderType
			if kind == "" {
				kind = "user"
			}
			fmt.Fprintf(e.out, "%-8s  %-28s  %s\n", kind, s.ID, s.Name)
		}
	})
}

func parseCLIOptionalBool(flagName, raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "on", "yes":
		return true, nil
	case "false", "0", "off", "no":
		return false, nil
	default:
		return false, fmt.Errorf("invalid --%s %q (true|false)", flagName, raw)
	}
}

func cmdLarkTaskAgentSet(e *env, args []string) error {
	fs := flag.NewFlagSet("lark task-agent set", flag.ContinueOnError)
	enableRaw := fs.String("enable", "", "enable or disable task agent (true|false)")
	roleID := fs.String("role-id", "", "target global bot ID or name (empty to inherit app default)")
	ws := fs.String("workspace", "", "default workspace ID or name (empty to inherit app default)")
	trust := fs.String("trust", "", "trust policy (owner_only|allowlist)")
	maxPerm := fs.String("max-permission", "", "max permission for owner tasks (readonly|ask)")
	minSandbox := fs.String("min-sandbox", "", "min sandbox (readonly|workspace|default)")
	ownerBypassRaw := fs.String("owner-bypass", "", "allow owner bypass on ask roles (true|false)")
	ackRaw := fs.String("ack-comment", "", "post ack comment when task received (true|false)")
	syncStepsRaw := fs.String("sync-steps", "", "sync progress steps to Feishu task (true|false)")
	allowFileRaw := fs.String("allow-file-delivery", "", "allow owner tasks to upload workspace delivery files (true|false)")
	var allowUsers multiFlag
	fs.Var(&allowUsers, "allow-user", "allowed user open_id for allowlist mode (repeatable)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: posse lark task-agent set <app> [flags]")
	}
	listed, err := loadLarkBots(e)
	if err != nil {
		return err
	}
	bot, ok := findLarkBot(listed.Bots, pos[0])
	if !ok {
		return fmt.Errorf("lark task-agent set: bot %q not found", pos[0])
	}
	if bot.IsUserMode() {
		return fmt.Errorf("lark task-agent set: personal Feishu (user) mode does not support Task Agent")
	}
	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })

	ta := lark.TaskAgentConfig{}
	if bot.TaskAgent != nil {
		ta = *bot.TaskAgent
	}
	if visited["enable"] {
		v, err := parseCLIOptionalBool("enable", *enableRaw)
		if err != nil {
			return err
		}
		ta.Enabled = v
	}
	if visited["role-id"] {
		sel := strings.TrimSpace(*roleID)
		if sel == "" {
			ta.TargetBotID = ""
		} else {
			rid, err := resolveLarkRoleID(e, sel)
			if err != nil {
				return err
			}
			ta.TargetBotID = rid
		}
	}
	if visited["workspace"] {
		ta.WorkspaceID = strings.TrimSpace(*ws)
	}
	if visited["trust"] {
		ta.TrustPolicy = strings.ToLower(strings.TrimSpace(*trust))
	}
	if visited["allow-user"] {
		ta.AllowedUsers = []string(allowUsers)
	}
	if visited["max-permission"] {
		ta.MaxPermission = strings.ToLower(strings.TrimSpace(*maxPerm))
	}
	if visited["min-sandbox"] {
		v := strings.ToLower(strings.TrimSpace(*minSandbox))
		if v == "default" {
			v = ""
		}
		ta.MinSandbox = v
	}
	if visited["owner-bypass"] {
		v, err := parseCLIOptionalBool("owner-bypass", *ownerBypassRaw)
		if err != nil {
			return err
		}
		ta.OwnerBypass = v
	}
	if visited["ack-comment"] {
		v, err := parseCLIOptionalBool("ack-comment", *ackRaw)
		if err != nil {
			return err
		}
		ta.AckComment = v
	}
	if visited["sync-steps"] {
		v, err := parseCLIOptionalBool("sync-steps", *syncStepsRaw)
		if err != nil {
			return err
		}
		ta.SyncSteps = &v
	}
	if visited["allow-file-delivery"] {
		v, err := parseCLIOptionalBool("allow-file-delivery", *allowFileRaw)
		if err != nil {
			return err
		}
		ta.AllowFileDelivery = v
	}
	bot.TaskAgent = &ta
	if err := lark.ValidateEffectiveBot(bot); err != nil {
		return fmt.Errorf("lark task-agent set: %w", err)
	}
	var saved lark.BotConfig
	if err := e.call("lark.bots.save", map[string]any{"bot": bot}, &saved); err != nil {
		return err
	}
	return e.emit(saved, func() {
		enabled := saved.TaskAgent != nil && saved.TaskAgent.Enabled
		perm := saved.EffectiveTaskMaxPermission(true)
		fmt.Fprintf(e.out, "updated task-agent for %s (%s): enabled=%v maxPermission=%s\n", saved.Name, saved.ID, enabled, perm)
	})
}

func cmdLarkTaskAgentRegister(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("lark task-agent register", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: posse lark task-agent register <app>")
	}
	listed, err := loadLarkBots(e)
	if err != nil {
		return err
	}
	bot, ok := findLarkBot(listed.Bots, pos[0])
	if !ok {
		return fmt.Errorf("lark task-agent register: bot %q not found", pos[0])
	}
	var out struct {
		BotID      string `json:"botId"`
		AppID      string `json:"appId"`
		AppName    string `json:"appName"`
		Registered bool   `json:"registered"`
	}
	if err := e.call("lark.task_agent.register", map[string]any{"botId": bot.ID}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "registered Feishu Task Agent %s (appId=%s, appName=%s)\n", out.BotID, out.AppID, out.AppName)
	})
}

func cmdLarkTaskAgentUnregister(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("lark task-agent unregister", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: posse lark task-agent unregister <app>")
	}
	listed, err := loadLarkBots(e)
	if err != nil {
		return err
	}
	bot, ok := findLarkBot(listed.Bots, pos[0])
	if !ok {
		return fmt.Errorf("lark task-agent unregister: bot %q not found", pos[0])
	}
	var out struct {
		BotID      string `json:"botId"`
		Registered bool   `json:"registered"`
	}
	if err := e.call("lark.task_agent.unregister", map[string]any{"botId": bot.ID}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "unregistered Feishu Task Agent %s\n", out.BotID)
	})
}
