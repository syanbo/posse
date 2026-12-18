package daemon

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/store"
)

// migrateLarkConfigToRoles 在启动时将 v1/v2 飞书机器人与 ChatOverride 中的冗余能力字段及机器人级白名单
// 无损迁入全局 roles 表并回填 RoleID；多机器人或跨触发策略共享同一角色时自动克隆派生专属角色，严防公私渠道白名单越权串扰。
// 迁移前按原版本备份为 lark-bots.v1.bak.json 或 lark-bots.v2.bak.json，升至 SchemaVersion=3 后不再重复执行。
func migrateLarkConfigToRoles(home string, s *store.Store) (lark.Config, error) {
	cfg, err := lark.LoadConfig(home)
	if err != nil {
		return cfg, err
	}
	// v3 -> v4 增量字段完全向后兼容，仅 v1/v2 配置需要执行角色抽取迁移；避免存量 v3 空 TargetBotID 被改写。
	if s == nil || cfg.SchemaVersion >= 3 {
		return cfg, nil
	}
	if len(cfg.Bots) == 0 {
		if _, statErr := os.Stat(lark.ConfigPath(home)); statErr == nil {
			cfg.SchemaVersion = lark.CurrentSchemaVersion
			_ = lark.SaveConfig(home, cfg)
		}
		return cfg, nil
	}
	// 按原版本号分别保留备份且不覆盖既有备份，便于必要时核对或回滚
	bakName := "lark-bots.v1.bak.json"
	if cfg.SchemaVersion == 2 {
		bakName = "lark-bots.v2.bak.json"
	}
	bakPath := filepath.Join(home, bakName)
	if _, statErr := os.Stat(bakPath); os.IsNotExist(statErr) {
		if raw, rerr := os.ReadFile(lark.ConfigPath(home)); rerr == nil {
			_ = os.WriteFile(bakPath, raw, 0o600)
		}
	}

	truncateRunes := func(in string, max int) string {
		r := []rune(strings.TrimSpace(in))
		if len(r) <= max {
			return string(r)
		}
		return string(r[:max])
	}
	truncateBytes := func(in string, max int) string {
		s := strings.TrimSpace(in)
		if len(s) <= max {
			return s
		}
		for len(s) > max {
			_, size := utf8.DecodeLastRuneInString(s)
			if size <= 0 {
				break
			}
			s = s[:len(s)-size]
		}
		return strings.TrimSpace(s)
	}
	pickUniqueRoleName := func(base string) string {
		base = truncateRunes(base, 36)
		if base == "" {
			base = "Feishu Bot"
		}
		if _, err := s.FindBot(base); err != nil {
			return base
		}
		for i := 2; i < 100; i++ {
			cand := fmt.Sprintf("%s %d", base, i)
			if _, err := s.FindBot(cand); err != nil {
				return cand
			}
		}
		return truncateRunes(base, 30) + "-" + store.NewID("")
	}
	mergeUnique := func(a, b []string) []string {
		seen := make(map[string]bool, len(a)+len(b))
		out := make([]string, 0, len(a)+len(b))
		for _, list := range [][]string{a, b} {
			for _, item := range list {
				item = strings.TrimSpace(item)
				if item == "" || seen[item] {
					continue
				}
				seen[item] = true
				out = append(out, item)
			}
		}
		return out
	}

	// Step 1：先为尚未绑定 RoleID 的 Bot 和有旧覆写字段的 ChatOverride 生成全局角色（此阶段暂不合并机器人白名单，留给 Step 2 按引用拓扑安全处理）
	for i := range cfg.Bots {
		bot := &cfg.Bots[i]
		if bot.TargetBotID == "" {
			perm := store.BotPermAsk
			if bot.PermissionMode == lark.PermSkip {
				perm = store.BotPermSkip
			}
			ag := agent.NormalizeName(bot.Agent)
			if ag == "" {
				ag = "antigravity"
			}
			roleName := pickUniqueRoleName(bot.Name)
			saved, serr := s.SaveBot(store.Bot{
				Name:               roleName,
				Description:        truncateBytes(bot.Role, maxRoleDescBytes),
				Agent:              ag,
				Model:              strings.TrimSpace(bot.Model),
				Effort:             strings.TrimSpace(bot.Effort),
				Permission:         perm,
				Color:              i % store.BotColorCount,
				DefaultWorkspaceID: bot.WorkspaceID,
			})
			if serr == nil {
				bot.TargetBotID = saved.ID
			} else {
				log.Printf("lark migrate bot %s role: %v", bot.ID, serr)
			}
		}

		for j := range bot.Chats {
			ch := &bot.Chats[j]
			hasExplicit := ch.Agent != "" || ch.Model != nil || ch.Effort != nil || ch.Role != nil || ch.PermissionMode != ""
			if ch.TargetBotID == "" && hasExplicit {
				eff, _ := bot.EffectiveForChat(ch.ChatID)
				perm := store.BotPermAsk
				if eff.PermissionMode == lark.PermSkip {
					perm = store.BotPermSkip
				}
				baseName := strings.TrimSpace(ch.Name)
				if baseName == "" {
					baseName = bot.Name + " · " + ch.ChatID
				}
				roleName := pickUniqueRoleName(baseName)
				saved, serr := s.SaveBot(store.Bot{
					Name:               roleName,
					Description:        truncateBytes(eff.Role, maxRoleDescBytes),
					Agent:              agent.NormalizeName(eff.Agent),
					Model:              strings.TrimSpace(eff.Model),
					Effort:             strings.TrimSpace(eff.Effort),
					Permission:         perm,
					Color:              (i + j + 1) % store.BotColorCount,
					DefaultWorkspaceID: eff.WorkspaceID,
				})
				if serr == nil {
					ch.TargetBotID = saved.ID
				} else {
					log.Printf("lark migrate chat %s role: %v", ch.ChatID, serr)
				}
			}
			if ch.TargetBotID != "" {
				ch.Agent = ""
				ch.Model = nil
				ch.Effort = nil
				ch.Role = nil
				ch.PermissionMode = ""
			}
		}
	}

	// Step 2：统计全系统对每个 RoleID 的引用拓扑（含 Squad、全部 Bot、全部 ChatOverride 及触发策略），
	// 将机器人级 ReadOnlyHosts / TrustedScripts 安全迁入对应角色：独占才原地合并，任何共享/跨策略一律克隆派生专属角色。
	type roleRefInfo struct {
		botIndices   map[int]bool
		hasSelf      bool
		hasNonSelf   bool
		usedBySquad  bool
		usedByMember bool
	}
	refs := map[string]*roleRefInfo{}
	ensureRef := func(roleID string) *roleRefInfo {
		info := refs[roleID]
		if info == nil {
			info = &roleRefInfo{botIndices: map[int]bool{}}
			refs[roleID] = info
		}
		return info
	}
	for i, b := range cfg.Bots {
		if b.TargetBotID != "" {
			info := ensureRef(b.TargetBotID)
			info.botIndices[i] = true
			if b.TriggerPolicy == lark.TriggerSelf || b.TriggerPolicy == "" {
				info.hasSelf = true
			} else {
				info.hasNonSelf = true
			}
		}
		for _, ch := range b.Chats {
			rid := ch.TargetBotID
			if rid == "" {
				rid = b.TargetBotID
			}
			if rid == "" {
				continue
			}
			info := ensureRef(rid)
			info.botIndices[i] = true
			trig := ch.TriggerPolicy
			if trig == "" {
				trig = b.TriggerPolicy
			}
			if trig == lark.TriggerSelf || trig == "" {
				info.hasSelf = true
			} else {
				info.hasNonSelf = true
			}
		}
	}
	if squads, serr := s.Squads(); serr == nil {
		for _, sq := range squads {
			for _, rid := range sq.BotIDs {
				if rid != "" {
					ensureRef(rid).usedBySquad = true
				}
			}
		}
	}
	if members, merr := s.ActiveMembers(); merr == nil {
		for _, m := range members {
			if m.BotID == "" {
				continue
			}
			// 若该成员所属讨论已被开启局域网共享，也视为外部共享引用，禁止原地注入私聊白名单
			if d, derr := s.Discussion(m.Discussion); derr == nil && (d.Shared || d.Mirror) {
				ensureRef(m.BotID).usedByMember = true
			}
		}
	}

	isExclusiveToBot := func(roleID string, botIdx int) bool {
		info := refs[roleID]
		if info == nil {
			return false
		}
		if info.usedBySquad || info.usedByMember {
			return false
		}
		if len(info.botIndices) != 1 || !info.botIndices[botIdx] {
			return false
		}
		if info.hasSelf && info.hasNonSelf {
			return false
		}
		return true
	}

	applyWhitelist := func(botIdx int, roleID, botLabel string, hosts, scripts []string) string {
		if roleID == "" || (len(hosts) == 0 && len(scripts) == 0) {
			return roleID
		}
		role, rerr := s.Bot(roleID)
		if rerr != nil {
			return roleID
		}
		nextHosts := mergeUnique(role.ReadOnlyHosts, hosts)
		nextScripts := mergeUnique(role.TrustedScripts, scripts)
		if isExclusiveToBot(roleID, botIdx) {
			role.ReadOnlyHosts = nextHosts
			role.TrustedScripts = nextScripts
			if saved, serr := s.SaveBot(role); serr == nil {
				return saved.ID
			} else {
				log.Printf("lark migrate merge whitelist into role %s: %v", roleID, serr)
				return roleID
			}
		}
		// 角色被其他 Bot、不同触发级别或小队共享：克隆派生专属角色，避免污染原共享角色
		clone := role
		clone.ID = ""
		clone.SortOrder = 0
		clone.Name = pickUniqueRoleName(role.Name + " (" + botLabel + ")")
		clone.ReadOnlyHosts = nextHosts
		clone.TrustedScripts = nextScripts
		if saved, serr := s.SaveBot(clone); serr == nil {
			return saved.ID
		} else {
			log.Printf("lark migrate clone role %s for bot %s: %v", roleID, botLabel, serr)
			return roleID
		}
	}

	for i := range cfg.Bots {
		bot := &cfg.Bots[i]
		hosts := bot.ReadOnlyHosts
		scripts := bot.TrustedScripts
		botLabel := strings.TrimSpace(bot.Name)
		if botLabel == "" {
			botLabel = bot.Profile
		}
		if len(hosts) > 0 || len(scripts) > 0 {
			// 记录同一 Bot 内已克隆过的 (origRoleID -> clonedRoleID)，避免 Bot 下多个同策略群重复克隆
			clonedForBot := map[string]string{}
			origBotRole := bot.TargetBotID
			if origBotRole != "" {
				nextID := applyWhitelist(i, origBotRole, botLabel, hosts, scripts)
				bot.TargetBotID = nextID
				if nextID != origBotRole {
					clonedForBot[origBotRole] = nextID
				}
			}
			for j := range bot.Chats {
				ch := &bot.Chats[j]
				if ch.TargetBotID == "" {
					continue
				}
				if mapped, ok := clonedForBot[ch.TargetBotID]; ok {
					ch.TargetBotID = mapped
					continue
				}
				chatLabel := botLabel
				if strings.TrimSpace(ch.Name) != "" {
					chatLabel = botLabel + "·" + strings.TrimSpace(ch.Name)
				}
				origChatRole := ch.TargetBotID
				nextID := applyWhitelist(i, origChatRole, chatLabel, hosts, scripts)
				ch.TargetBotID = nextID
				if nextID != origChatRole {
					clonedForBot[origChatRole] = nextID
				}
			}
		}
		// Step 3：收口清空 v1/v2 冗余能力字段与机器人级白名单
		if bot.TargetBotID != "" {
			bot.Agent = ""
			bot.Model = ""
			bot.Effort = ""
			bot.Role = ""
			bot.PermissionMode = ""
			bot.ReadOnlyHosts = nil
			bot.TrustedScripts = nil
		}
	}

	cfg.SchemaVersion = lark.CurrentSchemaVersion
	cfg.Revision++
	if err := lark.SaveConfig(home, cfg); err != nil {
		log.Printf("lark migrate save config: %v", err)
		return cfg, err
	}
	return cfg, nil
}

// extractLeadingRoleMention 识别飞书正文开头显式写的 @角色名（支持半角 @ 与全角 ＠），返回角色名与剥离前缀后的正文。
// 传入已知成员/角色名列表时按长度降序优先匹配，准确识别中文无空格紧接正文（如"@审查官看下日志"）及含空格角色名。
func extractLeadingRoleMention(body string, knownNames ...string) (name, rest string) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return "", body
	}
	runes := []rune(trimmed)
	if runes[0] != '@' && runes[0] != '＠' {
		return "", body
	}
	after := string(runes[1:])
	if len(knownNames) > 0 {
		var sorted []string
		seen := make(map[string]bool, len(knownNames))
		for _, n := range knownNames {
			n = strings.TrimSpace(n)
			if n == "" {
				continue
			}
			k := strings.ToLower(n)
			if !seen[k] {
				seen[k] = true
				sorted = append(sorted, n)
			}
		}
		sort.Slice(sorted, func(i, j int) bool {
			li, lj := utf8.RuneCountInString(sorted[i]), utf8.RuneCountInString(sorted[j])
			if li != lj {
				return li > lj
			}
			return sorted[i] < sorted[j]
		})
		for _, cand := range sorted {
			if matchMentionCandidate(after, cand) {
				clen := utf8.RuneCountInString(cand)
				rest = strings.TrimSpace(string(runes[1+clen:]))
				if rest == "" {
					rest = trimmed
				}
				return cand, rest
			}
		}
	}
	j := 1
	for j < len(runes) && isMentionTokenChar(runes[j]) {
		j++
	}
	if j == 1 {
		return "", body
	}
	name = string(runes[1:j])
	rest = strings.TrimSpace(string(runes[j:]))
	if rest == "" {
		rest = trimmed
	}
	return name, rest
}
