package history

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
)

// TodoItem 是会话中 Agent 正在维护的一条任务清单项。
type TodoItem struct {
	Content    string `json:"content"`
	Status     string `json:"status"` // pending | in_progress | completed
	ActiveForm string `json:"activeForm,omitempty"`
}

func (c *ChatCursor) readAntigravityNew(path string, from int64) ([]ChatMessage, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, from, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, from, err
	}
	if from < 0 || from > fi.Size() {
		return nil, from, ErrChatRewound
	}
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return nil, from, err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, from, err
	}
	complete := b
	next := from + int64(len(b))
	if len(b) > 0 && b[len(b)-1] != '\n' {
		if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
			complete = b[:i+1]
			next = from + int64(i+1)
		} else {
			return nil, from, nil
		}
	}
	if c.agy == nil || c.agy.path != path {
		c.agy = &antigravityCursor{path: path, full: &antigravityFull{path: path}}
		if from > 0 {
			if step, ok := lastAntigravityStepBefore(f, from); ok {
				c.agy.lastStep = step
				c.agy.hasStep = true
			}
		}
	}
	if c.agy.full == nil {
		c.agy.full = &antigravityFull{path: path}
	}
	var msgs []ChatMessage
	off := from
	for len(complete) > 0 {
		i := bytes.IndexByte(complete, '\n')
		line := complete
		if i >= 0 {
			line = complete[:i]
			complete = complete[i+1:]
		} else {
			complete = nil
		}
		trimmed := bytes.TrimRight(line, "\r")
		if step, ok := antigravityStepIndex(trimmed); ok {
			if c.agy.hasStep && step <= c.agy.lastStep {
				// Antigravity 回退到更早的 step_index，通知上层整页替换以清除废弃分支。
				return nil, from, ErrChatRewound
			}
			c.agy.lastStep = step
			c.agy.hasStep = true
		}
		trimmed = c.agy.full.line(trimmed)
		if m := decodeChatLine("antigravity", trimmed, off, false); m != nil {
			msgs = append(msgs, *m)
		}
		off += int64(len(line))
		if i >= 0 {
			off++
		}
	}
	if msgs == nil {
		msgs = []ChatMessage{}
	}
	return msgs, next, nil
}

// ExtractTodosFromMessages 从消息列表尾部反向查找最新一次任务清单工具调用（TodoWrite / update_plan / update_steps）。
func ExtractTodosFromMessages(msgs []ChatMessage) ([]TodoItem, bool) {
	for i := len(msgs) - 1; i >= 0; i-- {
		blocks := msgs[i].Blocks
		for j := len(blocks) - 1; j >= 0; j-- {
			b := blocks[j]
			if b.Type != "tool-call" || len(b.Input) == 0 {
				continue
			}
			if todos, ok := extractTodosFromToolCall(b.Name, b.Input); ok {
				return todos, true
			}
		}
	}
	return nil, false
}

func extractTodosFromToolCall(name string, raw json.RawMessage) ([]TodoItem, bool) {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return nil, false
	}
	switch name {
	case "TodoWrite", "todo_write", "todowrite":
		return parseTodoArray(in["todos"], "content")
	case "update_plan":
		return parseTodoArray(in["plan"], "step")
	case "update_steps":
		return parseTodoArray(in["steps"], "title")
	default:
		return nil, false
	}
}

func parseTodoArray(v any, primaryKey string) ([]TodoItem, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]TodoItem, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		str := func(k string) string {
			s, _ := m[k].(string)
			return strings.TrimSpace(s)
		}
		content := str(primaryKey)
		if content == "" {
			content = str("content")
		}
		if content == "" {
			content = str("step")
		}
		if content == "" {
			content = str("title")
		}
		if content == "" {
			continue
		}
		out = append(out, TodoItem{
			Content:    content,
			Status:     normalizeTodoStatus(str("status")),
			ActiveForm: str("activeForm"),
		})
	}
	return out, true
}

func normalizeTodoStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "completed", "done":
		return "completed"
	case "in_progress", "in-progress":
		return "in_progress"
	default:
		return "pending"
	}
}
