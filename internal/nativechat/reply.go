package nativechat

import (
	"os"
	"regexp"
	"strings"

	"posse/internal/history"
)

var (
	bgTaskStartRe = regexp.MustCompile(`Tool is running as a background task(?: with task id:\s*([^\s\r\n"']+))?`)
	bgTaskDoneRe  = regexp.MustCompile(`Task id "([^"]+)" finished with result:`)
)

// ExtractAssistantText 从一组原生日志消息中提取本轮助手终态回复正文。
// 若消息里包含多条 user 轮次，仅取最后一条 user 消息之后的片段；
// 若本轮存在工具调用/工具结果且其后已有纯文本 assistant 回复，则只取最后一次工具调用/结果之后的终态正文，
// 避免把调用工具前输出的过程播报或英文思考粘在最终报告开头。
func ExtractAssistantText(msgs []history.ChatMessage) string {
	start := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			start = i + 1
			break
		}
	}
	turn := msgs[start:]
	lastTool := -1
	for i := len(turn) - 1; i >= 0; i-- {
		if isToolStepMessage(turn[i]) {
			lastTool = i
			break
		}
	}
	if lastTool >= 0 {
		if tail := collectAssistantText(turn[lastTool+1:]); tail != "" {
			return tail
		}
	}
	return collectAssistantText(turn)
}

func isToolStepMessage(m history.ChatMessage) bool {
	if m.Role == "tool" {
		return true
	}
	for _, b := range m.Blocks {
		switch b.Type {
		case "tool-call", "tool-result", "tool_use":
			return true
		}
	}
	return false
}

func collectAssistantText(msgs []history.ChatMessage) string {
	var parts []string
	seen := map[string]bool{}
	for _, m := range msgs {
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

// HasPendingBackgroundTask 检测本轮（最后一条 user 之后）是否仍有尚未完成的后台命令/任务。
// Antigravity 在长命令超过 WaitMsBeforeAsync 切入后台时会在 GENERIC 工具结果中写入
// "Tool is running as a background task with task id: <id>"，完成时再以 SYSTEM_MESSAGE
// 写入 `Task id "<id>" finished with result:`；按 task id 抵消已完成项，既防过渡语提前结单，
// 又防多后台任务/守护任务下已完成后永久卡死在 BackgroundWait。
func HasPendingBackgroundTask(msgs []history.ChatMessage) bool {
	if len(msgs) == 0 {
		return false
	}
	start := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			start = i + 1
			break
		}
	}
	pending := map[string]bool{}
	anonPending := 0
	for _, m := range msgs[start:] {
		if m.Role != "tool" {
			continue
		}
		for _, b := range m.Blocks {
			for _, content := range []string{b.Text, b.Output} {
				if content == "" {
					continue
				}
				for _, match := range bgTaskStartRe.FindAllStringSubmatch(content, -1) {
					if len(match) > 1 && match[1] != "" {
						pending[match[1]] = true
					} else {
						anonPending++
					}
				}
				doneMatches := bgTaskDoneRe.FindAllStringSubmatch(content, -1)
				if len(doneMatches) > 0 {
					for _, match := range doneMatches {
						id := match[1]
						if pending[id] {
							delete(pending, id)
						} else if anonPending > 0 {
							anonPending--
						}
					}
				} else if anonPending > 0 && strings.Contains(content, "finished with result:") {
					anonPending--
				}
			}
		}
	}
	return len(pending) > 0 || anonPending > 0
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
