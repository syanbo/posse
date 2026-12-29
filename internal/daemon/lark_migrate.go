package daemon

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"posse/internal/lark"
	"posse/internal/store"
)

// migrateLarkConfig 在启动时将 v3/v4/v5 飞书配置平滑升级到当前 SchemaVersion。
func migrateLarkConfig(home string, s *store.Store) (lark.Config, error) {
	cfg, err := lark.LoadConfig(home)
	if err != nil {
		return cfg, err
	}
	// 高版本只读保护：绝不尝试迁移或覆盖来自更高版本 Posse 的配置。
	if cfg.IsReadOnlyFutureVersion() {
		return cfg, nil
	}
	if s == nil {
		return cfg, nil
	}
	if cfg.SchemaVersion >= 5 {
		return migrateLarkConfigV5ToV6(home, cfg)
	}
	return migrateLarkConfigV4ToV5(home, s, cfg)
}

type chatEffectiveSnap struct {
	targetBotID       string
	workspaceID       string
	triggerPolicy     string
	groupContextCount int
	noMentionPolicy   string
	allowedUsers      string
}

func snapshotBotChats(bot lark.BotConfig) map[string]chatEffectiveSnap {
	out := make(map[string]chatEffectiveSnap, len(bot.Chats))
	for _, ch := range bot.Chats {
		eff, _ := bot.EffectiveForChat(ch.ChatID)
		au := append([]string(nil), eff.AllowedUsers...)
		sort.Strings(au)
		out[ch.ChatID] = chatEffectiveSnap{
			targetBotID:       eff.TargetBotID,
			workspaceID:       eff.WorkspaceID,
			triggerPolicy:     eff.TriggerPolicy,
			groupContextCount: eff.GroupContextCount,
			noMentionPolicy:   eff.EffectiveNoMentionPolicy(),
			allowedUsers:      strings.Join(au, ","),
		}
	}
	return out
}

// migrateLarkConfigV4ToV5 将 v3/v4 配置平滑升级到 v5：
// 1. 备份原文件为 lark-bots.v4.bak.json（不覆盖既有备份）；
// 2. 先按 v4 语义计算每个群的有效配置并写实继承值，避免迁移丢失 groupContextCount / workspaceId；
// 3. 把旧版单聊 `/bot` 写进 chats 的主人 p2p 条目并入 ownerDm，并停用历史非主人 p2p 绑定；
// 4. 用 v5 EffectiveForChat 重算双算比对，只要任一群关键有效字段不一致就中止迁移并保留原 v4 配置。
func migrateLarkConfigV4ToV5(home string, s *store.Store, orig lark.Config) (lark.Config, error) {
	if orig.SchemaVersion >= lark.CurrentSchemaVersion {
		return orig, nil
	}
	if len(orig.Bots) == 0 {
		if _, statErr := os.Stat(lark.ConfigPath(home)); statErr == nil {
			next := orig
			next.SchemaVersion = lark.CurrentSchemaVersion
			if err := lark.SaveConfig(home, next); err == nil {
				return next, nil
			}
		}
		return orig, nil
	}

	bakPath := filepath.Join(home, "lark-bots.v4.bak.json")
	if _, statErr := os.Stat(bakPath); os.IsNotExist(statErr) {
		if raw, rerr := os.ReadFile(lark.ConfigPath(home)); rerr == nil {
			_ = os.WriteFile(bakPath, raw, 0o600)
		}
	}

	next := orig
	next.Bots = make([]lark.BotConfig, len(orig.Bots))
	beforeSnaps := make([]map[string]chatEffectiveSnap, len(orig.Bots))
	droppedOwnerP2P := make([]map[string]bool, len(orig.Bots))
	var nonOwnerP2PToDeactivate []store.LarkBinding

	for i, rawBot := range orig.Bots {
		bot := lark.CloneBot(rawBot)
		beforeSnaps[i] = snapshotBotChats(bot)
		droppedOwnerP2P[i] = map[string]bool{}

		if bot.IsUserMode() {
			next.Bots[i] = bot
			continue
		}

		// 查找该 bot 的历史 p2p 绑定：主人 p2p 归入 ownerDm，非主人 p2p 记录待迁移落盘后再停用（防校验失败提前改库）
		ownerP2PChats := map[string]bool{}
		if s != nil {
			if bindings, err := s.ListLarkBindings(bot.ID); err == nil {
				for _, b := range bindings {
					if !strings.EqualFold(b.ChatType, "p2p") {
						continue
					}
					if b.IsOwner {
						ownerP2PChats[b.ChatID] = true
					} else if b.Active {
						nonOwnerP2PToDeactivate = append(nonOwnerP2PToDeactivate, b)
					}
				}
			}
		}

		if bot.OwnerDM == nil {
			bot.OwnerDM = &lark.OwnerDMConfig{
				TargetBotID: bot.TargetBotID,
				WorkspaceID: bot.WorkspaceID,
			}
		}
		if bot.Approval == nil && bot.ApprovalChatID != "" {
			bot.Approval = &lark.ApprovalConfig{
				Target: lark.ApprovalTargetChat,
				ChatID: bot.ApprovalChatID,
			}
		}
		if bot.GroupDefaults == nil {
			tp := bot.TriggerPolicy
			if tp == "" {
				tp = lark.TriggerSelf
			}
			bot.GroupDefaults = &lark.GroupDefaultsConfig{
				TriggerPolicy:     tp,
				OwnerBypass:       false,
				GroupContextCount: bot.GroupContextCount,
			}
		}

		keptChats := make([]lark.ChatOverride, 0, len(bot.Chats))
		for _, ch := range bot.Chats {
			if ownerP2PChats[ch.ChatID] {
				// 仅并入 OwnerDM，绝不覆写顶层 TargetBotID/WorkspaceID，避免污染未显式指定角色/工作区的存量群
				if ch.TargetBotID != "" {
					bot.OwnerDM.TargetBotID = ch.TargetBotID
				}
				if ch.WorkspaceID != "" {
					bot.OwnerDM.WorkspaceID = ch.WorkspaceID
				}
				droppedOwnerP2P[i][ch.ChatID] = true
				continue
			}
			snap := beforeSnaps[i][ch.ChatID]
			if ch.TargetBotID == "" && snap.targetBotID != "" {
				ch.TargetBotID = snap.targetBotID
			}
			if ch.WorkspaceID == "" && snap.workspaceID != "" {
				ch.WorkspaceID = snap.workspaceID
			}
			if ch.TriggerPolicy == "" && snap.triggerPolicy != "" {
				ch.TriggerPolicy = snap.triggerPolicy
			}
			if len(ch.AllowedUsers) == 0 && len(bot.AllowedUsers) > 0 {
				ch.AllowedUsers = append([]string(nil), bot.AllowedUsers...)
			}
			if ch.GroupContextCount == nil {
				n := snap.groupContextCount
				ch.GroupContextCount = &n
			}
			keptChats = append(keptChats, ch)
		}
		bot.Chats = keptChats
		next.Bots[i] = lark.NormalizeBot(bot)
	}

	// 双算校验：用 v5 规则重算每个保留群的有效配置，必须与升级前 v4 快照逐字段一致
	for i, bot := range next.Bots {
		if bot.IsUserMode() {
			continue
		}
		after := snapshotBotChats(bot)
		for chatID, want := range beforeSnaps[i] {
			if droppedOwnerP2P[i][chatID] {
				continue
			}
			got, ok := after[chatID]
			if !ok || got != want {
				log.Printf("lark migrate v4->v5 aborted: chat %s effective mismatch before=%+v after=%+v", chatID, want, got)
				return orig, fmt.Errorf("lark migrate v4->v5 verification failed for chat %s", chatID)
			}
		}
	}

	next.SchemaVersion = lark.CurrentSchemaVersion
	next.Revision++
	if err := lark.SaveConfig(home, next); err != nil {
		log.Printf("lark migrate v4->v5 save config: %v", err)
		return orig, err
	}
	// 仅在双算校验与配置落盘全部成功后，才停用历史非主人 p2p 绑定
	if s != nil {
		for _, b := range nonOwnerP2PToDeactivate {
			_ = s.DeactivateLarkBinding(b.BotID, b.ChatID)
		}
	}
	return next, nil
}

// migrateLarkConfigV5ToV6 将 v5 飞书配置无损升级至 v6（保留 lark-bots.v5.bak.json 备份），
// 防止旧版 Posse 覆写磁盘文件丢失 taskAgent 配置。
func migrateLarkConfigV5ToV6(home string, orig lark.Config) (lark.Config, error) {
	if orig.SchemaVersion >= lark.CurrentSchemaVersion {
		return orig, nil
	}
	if _, statErr := os.Stat(lark.ConfigPath(home)); statErr != nil {
		return orig, nil
	}
	bakPath := filepath.Join(home, "lark-bots.v5.bak.json")
	if _, statErr := os.Stat(bakPath); os.IsNotExist(statErr) {
		if raw, rerr := os.ReadFile(lark.ConfigPath(home)); rerr == nil {
			_ = os.WriteFile(bakPath, raw, 0o600)
		}
	}
	next := orig
	next.SchemaVersion = lark.CurrentSchemaVersion
	next.Revision++
	if err := lark.SaveConfig(home, next); err != nil {
		log.Printf("lark migrate v5->v6 save config: %v", err)
		return orig, err
	}
	return next, nil
}

// extractLeadingBotMention 识别飞书正文开头显式写的 @机器人名（支持半角 @ 与全角 ＠），返回机器人名与剥离前缀后的正文。
// 传入已知成员/机器人名列表时按长度降序优先匹配，准确识别中文无空格紧接正文（如"@审查官看下日志"）及含空格名称。
func extractLeadingBotMention(body string, knownNames ...string) (name, rest string) {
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
