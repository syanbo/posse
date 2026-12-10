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

// ReadRoundReply 从原生会话日志文件读取本轮产生的 assistant 回复正文与消息列表：
// 优先从 fromOffset 增量读取（避免混入旧轮次）；若文件首次落盘或被重写，则读取尾部并在最后一个 user 后提取。
func ReadRoundReply(agentName, sessionID, reportedPath string, fromOffset int64) (reply string, msgs []history.ChatMessage, watchPath string) {
	watchPath = history.ChatWatchPath(agentName, sessionID, reportedPath)
	if watchPath == "" {
		return "", nil, ""
	}
	fi, err := os.Stat(watchPath)
	if err != nil || fi.IsDir() {
		return "", nil, watchPath
	}
	// Grok 日志结构会重写，或文件刚创建/变小时直接读尾部；其余按 fromOffset 增量精确切分本轮
	if agentName != "grok" && fromOffset > 0 && fi.Size() >= fromOffset {
		if delta, _, derr := history.ReadChatNew(agentName, watchPath, fromOffset); derr == nil && len(delta) > 0 {
			msgs = delta
			reply = ExtractAssistantText(delta)
			if reply != "" {
				return reply, msgs, watchPath
			}
		}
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
