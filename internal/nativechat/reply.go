package nativechat

import (
	"os"
	"strings"

	"posse/internal/history"
)

// ExtractAssistantText 从一组原生日志消息中提取本轮助手回复正文。
// 若消息里包含多条 user 轮次，仅取最后一条 user 消息之后的 assistant 文本块；
// 若消息本身已按字节偏移切出本轮，则拼接全部非空 assistant 文本块。
func ExtractAssistantText(msgs []history.ChatMessage) string {
	start := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			start = i + 1
			break
		}
	}
	var parts []string
	seen := map[string]bool{}
	for _, m := range msgs[start:] {
		if m.Role != "assistant" {
			continue
		}
		txt := strings.TrimSpace(MessageText(m))
		if txt == "" {
			continue
		}
		// 同一消息 ID 重复写入或相邻完全重复块去重，避免流式重写日志导致文本翻倍
		if m.ID != "" && seen[m.ID] {
			continue
		}
		if m.ID != "" {
			seen[m.ID] = true
		}
		if len(parts) > 0 && parts[len(parts)-1] == txt {
			continue
		}
		parts = append(parts, txt)
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

// TerminalRoundReply 严格判断本轮增量消息是否已经以「纯文本 assistant 最终回复」收尾：
// 必须无未完结 tool-call、其后无 tool/tool-result 或纯 reasoning 记录；
// requireUser 为 true 时还要求本轮消息中已出现 user 输入，防止误判半截轮次或旧残留。
func TerminalRoundReply(msgs []history.ChatMessage, requireUser bool) (string, bool) {
	if len(msgs) == 0 {
		return "", false
	}
	userIdx := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			userIdx = i
			break
		}
	}
	if requireUser && userIdx < 0 {
		return "", false
	}
	turn := msgs
	if userIdx >= 0 {
		turn = msgs[userIdx+1:]
	}
	// 找到本轮最后一条携带有效块的消息；若它是 tool / system 或含 tool-call / 仅有 reasoning，均说明回合尚未终态落盘。
	lastIdx := -1
	for i := len(turn) - 1; i >= 0; i-- {
		if len(turn[i].Blocks) > 0 {
			lastIdx = i
			break
		}
	}
	if lastIdx < 0 {
		return "", false
	}
	last := turn[lastIdx]
	if last.Role != "assistant" {
		return "", false
	}
	hasText := false
	for _, blk := range last.Blocks {
		switch blk.Type {
		case "tool-call", "tool-result":
			return "", false
		case "text":
			if strings.TrimSpace(blk.Text) != "" {
				hasText = true
			}
		}
	}
	if !hasText {
		return "", false
	}
	reply := ExtractAssistantText(turn)
	if reply == "" {
		return "", false
	}
	return reply, true
}

// ReadRoundReply 从原生会话日志文件读取本轮产生的 assistant 回复正文与消息列表：
// 优先从 fromOffset 增量读取（避免混入旧轮次）；若文件首次落盘或被重写，则读取尾部并在最后一个 user 后提取。
func ReadRoundReply(agentName, sessionID, reportedPath string, fromOffset int64) (reply string, msgs []history.ChatMessage, watchPath string) {
	watchPath = history.ChatWatchPath(agentName, sessionID, reportedPath)
	if watchPath == "" {
		return "", nil, ""
	}
	if db, _, ok := history.OpenCodeSource(watchPath); ok {
		if _, err := os.Stat(db); err != nil {
			return "", nil, watchPath
		}
		if fromOffset > 0 {
			if delta, _, derr := history.ReadChatNew(agentName, watchPath, fromOffset); derr == nil {
				return ExtractAssistantText(delta), delta, watchPath
			}
			return "", nil, watchPath
		}
		page, err := history.ReadChatTail(agentName, sessionID, watchPath, 40, 0)
		if err != nil || len(page.Messages) == 0 {
			return "", nil, watchPath
		}
		return ExtractAssistantText(page.Messages), page.Messages, watchPath
	}
	fi, err := os.Stat(watchPath)
	if err != nil || fi.IsDir() {
		return "", nil, watchPath
	}
	// Grok 日志结构会重写，或文件刚创建/变小时直接读尾部；其余非压缩日志按 fromOffset 增量精确切分本轮，
	// 增量为空时直接返回，禁止跌落 ReadChatTail 跨过 fromOffset 误读上一轮旧回复。
	if agentName != "grok" && fromOffset > 0 && fi.Size() >= fromOffset && !strings.HasSuffix(watchPath, ".zst") {
		if fi.Size() == fromOffset {
			return "", nil, watchPath
		}
		if delta, _, derr := history.ReadChatNew(agentName, watchPath, fromOffset); derr == nil {
			return ExtractAssistantText(delta), delta, watchPath
		}
		return "", nil, watchPath
	}
	page, err := history.ReadChatTail(agentName, sessionID, watchPath, 40, 0)
	if err != nil || len(page.Messages) == 0 {
		return "", nil, watchPath
	}
	// 仅在文件确实增长到 fromOffset 之后（或首次轮次 fromOffset==0）才按尾部提取，避免把上一轮回复误当本轮结果
	if fromOffset > 0 && fi.Size() <= fromOffset {
		return "", page.Messages, watchPath
	}
	return ExtractAssistantText(page.Messages), page.Messages, watchPath
}
