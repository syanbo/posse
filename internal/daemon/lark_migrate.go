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

// migrateLarkConfigToRoles 在启动时把 v1 飞书机器人与 ChatOverride 中重复定义的 Agent/Model/Effort/Role
// 自动无损迁移到全局 roles 表并回填 RoleID，原文件先备份为 lark-bots.v1.bak.json，升至 SchemaVersion=2 后不再重复执行。
func migrateLarkConfigToRoles(home string, s *store.Store) (lark.Config, error) {
	cfg, err := lark.LoadConfig(home)
	if err != nil {
		return cfg, err
	}
	if s == nil || cfg.SchemaVersion >= lark.CurrentSchemaVersion {
		return cfg, nil
	}
	if len(cfg.Bots) == 0 {
		// 没有旧机器人时直接无需改盘（除非文件已存在则标记 v2）
		if _, statErr := os.Stat(lark.ConfigPath(home)); statErr == nil {
			cfg.SchemaVersion = lark.CurrentSchemaVersion
			_ = lark.SaveConfig(home, cfg)
		}
		return cfg, nil
	}
	// 先保存一份 v1 备份，防止用户需要核对旧配置
	bakPath := filepath.Join(home, "lark-bots.v1.bak.json")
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
		if _, err := s.FindRole(base); err != nil {
			return base
		}
		for i := 2; i < 100; i++ {
			cand := fmt.Sprintf("%s %d", base, i)
			if _, err := s.FindRole(cand); err != nil {
				return cand
			}
		}
		return truncateRunes(base, 30) + "-" + store.NewID("")
	}

	for i := range cfg.Bots {
		bot := &cfg.Bots[i]
		// 1. 迁移机器人默认角色
		if bot.RoleID == "" && (bot.Agent != "" || bot.Role != "" || bot.Model != "" || bot.Effort != "") {
			perm := store.RolePermAsk
			if bot.PermissionMode == lark.PermSkip {
				perm = store.RolePermSkip
			}
			roleName := pickUniqueRoleName(bot.Name)
			saved, serr := s.SaveRole(store.Role{
				Name:               roleName,
				Description:        truncateBytes(bot.Role, maxRoleDescBytes),
				Agent:              agent.NormalizeName(bot.Agent),
				Model:              strings.TrimSpace(bot.Model),
				Effort:             strings.TrimSpace(bot.Effort),
				Permission:         perm,
				Color:              i % store.RoleColorCount,
				DefaultWorkspaceID: bot.WorkspaceID,
				ReadOnlyHosts:      bot.ReadOnlyHosts,
				TrustedScripts:     bot.TrustedScripts,
			})
			if serr == nil {
				bot.RoleID = saved.ID
			} else {
				log.Printf("lark migrate bot %s role: %v", bot.ID, serr)
			}
		}

		// 2. 迁移按群 ChatOverride 中的显式角色覆写（清空旧三态字段，转为 RoleID 引用）
		for j := range bot.Chats {
			ch := &bot.Chats[j]
			hasExplicit := ch.Agent != "" || ch.Model != nil || ch.Effort != nil || ch.Role != nil || ch.PermissionMode != ""
			if ch.RoleID == "" && hasExplicit {
				eff, _ := bot.EffectiveForChat(ch.ChatID)
				perm := store.RolePermAsk
				if eff.PermissionMode == lark.PermSkip {
					perm = store.RolePermSkip
				}
				baseName := strings.TrimSpace(ch.Name)
				if baseName == "" {
					baseName = bot.Name + " · " + ch.ChatID
				}
				roleName := pickUniqueRoleName(baseName)
				saved, serr := s.SaveRole(store.Role{
					Name:               roleName,
					Description:        truncateBytes(eff.Role, maxRoleDescBytes),
					Agent:              agent.NormalizeName(eff.Agent),
					Model:              strings.TrimSpace(eff.Model),
					Effort:             strings.TrimSpace(eff.Effort),
					Permission:         perm,
					Color:              (i + j + 1) % store.RoleColorCount,
					DefaultWorkspaceID: eff.WorkspaceID,
					ReadOnlyHosts:      bot.ReadOnlyHosts,
					TrustedScripts:     bot.TrustedScripts,
				})
				if serr == nil {
					ch.RoleID = saved.ID
				} else {
					log.Printf("lark migrate chat %s role: %v", ch.ChatID, serr)
				}
			}
			// 淘汰旧三态字段，收口到 RoleID 引用
			if ch.RoleID != "" {
				ch.Agent = ""
				ch.Model = nil
				ch.Effort = nil
				ch.Role = nil
				ch.PermissionMode = ""
			}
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
