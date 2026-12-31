package history

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
)

// Context 是会话最后一次请求占用的上下文，单位 token。
type Context struct {
	Used            int      `json:"used"`
	Window          int      `json:"window"`
	ReportedPercent *float64 `json:"reportedPercent,omitempty"`
}

// ContextBreakdown 保存会话文件或数据库中真实记录的单次请求 token 细项。
// 当 HasSplit() 为 true 时，各分项互斥相加等于 Used，不重复统计也不编造上游未落盘字段。
type ContextBreakdown struct {
	Context
	CachedInput int `json:"cachedInput,omitempty"`
	CacheWrite  int `json:"cacheWrite,omitempty"`
	NewInput    int `json:"newInput,omitempty"`
	Output      int `json:"output,omitempty"`
	Reasoning   int `json:"reasoning,omitempty"`
}

// HasSplit 报告是否存在至少两类真实非零细项（或单类细项与总用量精确对齐），适合按类型拆分展示。
func (b ContextBreakdown) HasSplit() bool {
	if b.Used <= 0 {
		return false
	}
	sum := b.CachedInput + b.CacheWrite + b.NewInput + b.Output + b.Reasoning
	if sum != b.Used {
		return false
	}
	return b.CachedInput > 0 || b.CacheWrite > 0 || b.Output > 0 || b.Reasoning > 0
}

// Percent 是已用的百分比，四舍五入到整数，最多 100。
func (c Context) Percent() int {
	if c.ReportedPercent != nil {
		return min(100, max(0, int(math.Round(*c.ReportedPercent))))
	}
	if c.Window <= 0 {
		return 0
	}
	return min(100, (c.Used*100+c.Window/2)/c.Window)
}

const (
	contextChunk = 1 << 20  // 从文件末尾往前每次多读这么多
	contextLimit = 16 << 20 // 最多读到末尾往前这么远，再找不到就算没有
)

// ReadContext 从会话文件末尾往前找最后一次请求的 token 用量。支持 claude、antigravity、codex、opencode
// 以及 Grok agent-host（从 session.sqlite 最新根快照读取当前窗口占用）；cursor 与老版 grok 返回 false。
func ReadContext(agent, path, model string) (Context, bool) {
	bd, ok := ReadContextBreakdown(agent, path, model)
	if !ok {
		return Context{}, false
	}
	return bd.Context, true
}

// ReadContextBreakdown 从会话文件或数据库末尾读取最后一次请求的真实 token 构成明细。
func ReadContextBreakdown(agent, path, model string) (ContextBreakdown, bool) {
	if db, id, ok := OpenCodeSource(path); ok {
		return readOpenCodeContextBreakdown(db, id, model)
	}
	if agent == "grok" {
		if u, ok := ReadGrokContextUsage("", "", path); ok {
			return ContextBreakdown{Context: u.Context}, true
		}
		return ContextBreakdown{}, false
	}
	var parse func(line []byte) (ContextBreakdown, bool)
	var marker []byte
	switch agent {
	case "claude":
		marker, parse = []byte(`"usage"`), func(l []byte) (ContextBreakdown, bool) { return claudeContextBreakdown(l, model) }
	case "antigravity":
		marker, parse = []byte(`"PLANNER_RESPONSE"`), antigravityContextBreakdown
	case "codex":
		marker, parse = []byte(`"token_count"`), codexContextBreakdown
	default:
		return ContextBreakdown{}, false
	}
	f, end, err := openScanFile(path, os.Open)
	if err != nil {
		return ContextBreakdown{}, false
	}
	defer f.Close()
	var tail []byte // 上一块开头不完整的那一行，拼到这一块后面
	for read := int64(0); end > 0 && read < contextLimit; {
		n := min(int64(contextChunk), end)
		buf := make([]byte, n, int(n)+len(tail))
		if _, err := f.ReadAt(buf, end-n); err != nil && err != io.EOF {
			return ContextBreakdown{}, false
		}
		end -= n
		read += n
		buf = append(buf, tail...)
		// 开头一行可能被切断，留给下一块；读到文件头时它是完整的
		first := 0
		if end > 0 {
			i := bytes.IndexByte(buf, '\n')
			if i < 0 {
				tail = buf
				continue
			}
			first = i + 1
		}
		tail = buf[:first]
		lines := buf[first:]
		for len(lines) > 0 {
			i := bytes.LastIndexByte(bytes.TrimRight(lines, "\n"), '\n')
			line := lines[i+1:]
			lines = lines[:i+1]
			if agent == "claude" && claudeCompactBoundary(line) {
				return ContextBreakdown{}, false
			}
			if bytes.Contains(line, marker) {
				if bd, ok := parse(line); ok {
					return bd, bd.Window > 0 || agent == "antigravity"
				}
			}
		}
	}
	return ContextBreakdown{}, false
}

func claudeContext(line []byte, model string) (Context, bool) {
	bd, ok := claudeContextBreakdown(line, model)
	return bd.Context, ok
}

func claudeContextBreakdown(line []byte, model string) (ContextBreakdown, bool) {
	var rec struct {
		Type        string `json:"type"`
		IsSidechain bool   `json:"isSidechain"`
		Message     struct {
			Model string `json:"model"`
			Usage *struct {
				Input       int `json:"input_tokens"`
				CacheCreate int `json:"cache_creation_input_tokens"`
				CacheRead   int `json:"cache_read_input_tokens"`
				Output      int `json:"output_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "assistant" || rec.IsSidechain || rec.Message.Usage == nil {
		return ContextBreakdown{}, false
	}
	u := rec.Message.Usage
	newIn := max(0, u.Input)
	cacheWrite := max(0, u.CacheCreate)
	cached := max(0, u.CacheRead)
	used := newIn + cacheWrite + cached
	// 出错、中断时 Claude Code 写的 <synthetic> 回复用量全是 0
	if used == 0 {
		return ContextBreakdown{}, false
	}
	if rec.Message.Model != "" && rec.Message.Model != "<synthetic>" {
		model = rec.Message.Model
	}
	return ContextBreakdown{
		Context:     Context{Used: used, Window: claudeWindow(model, used)},
		CachedInput: cached,
		CacheWrite:  cacheWrite,
		NewInput:    newIn,
	}, true
}

// claudeWindow 是 Claude 模型的上下文窗口。会话文件里没有窗口大小，按模型推断：
// 名字带 [1m] 的、Claude 5 起的 Opus 和 Sonnet 是 100 万；其余已知系列按 20 万估算，
// 已用超 20 万时按 100 万估算。认不出的模型返回 0，不给出百分比。
func claudeWindow(model string, used int) int {
	const small, large = 200_000, 1_000_000
	m := strings.ToLower(model)
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		m = m[i+1:]
	}
	if i := strings.Index(m, "claude-"); i >= 0 {
		m = m[i:]
	}
	m = strings.ReplaceAll(m, ".", "-")
	if strings.Contains(m, "[1m]") {
		return large
	}
	words := strings.Split(strings.TrimPrefix(m, "claude-"), "-")
	// Claude 3 的旧式命名把系列放在版本号后面。
	if len(words) >= 2 && words[0] == "3" {
		for _, word := range words[1:] {
			if word == "opus" || word == "sonnet" || word == "haiku" {
				return small
			}
		}
	}
	if len(words) >= 2 && (words[0] == "opus" || words[0] == "sonnet" || words[0] == "haiku") {
		if major, err := strconv.Atoi(words[1]); err == nil && major > 0 {
			if used > small || (major >= 5 && words[0] != "haiku") {
				return large
			}
			return small
		}
	}
	return 0
}

func codexContextBreakdown(line []byte) (ContextBreakdown, bool) {
	var rec struct {
		Type    string `json:"type"`
		Payload struct {
			Type string `json:"type"`
			Info *struct {
				Last struct {
					Input       int `json:"input_tokens"`
					CachedInput int `json:"cached_input_tokens"`
					CacheWrite  int `json:"cache_write_input_tokens"`
					Output      int `json:"output_tokens"`
					Reasoning   int `json:"reasoning_output_tokens"`
					Total       int `json:"total_tokens"`
				} `json:"last_token_usage"`
				Window int `json:"model_context_window"`
			} `json:"info"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "event_msg" || rec.Payload.Type != "token_count" || rec.Payload.Info == nil {
		return ContextBreakdown{}, false
	}
	info := rec.Payload.Info
	if info.Window <= 0 || info.Last.Total <= 0 {
		return ContextBreakdown{}, false
	}
	bd := ContextBreakdown{
		Context: Context{Used: info.Last.Total, Window: info.Window},
	}
	// Codex 口径：input_tokens 已包含 cached_input_tokens 与 cache_write_input_tokens，
	// output_tokens 已包含 reasoning_output_tokens，且 input_tokens + output_tokens == total_tokens。
	// 仅在细分项相加严格等于 total_tokens 时才拆分，避免口径变动时重复计数。
	in := max(0, info.Last.Input)
	outRaw := max(0, info.Last.Output)
	if in+outRaw == info.Last.Total && in > 0 {
		cached := max(0, min(info.Last.CachedInput, in))
		cacheWrite := max(0, min(info.Last.CacheWrite, in-cached))
		newIn := max(0, in-cached-cacheWrite)
		reasoning := 0
		out := outRaw
		if info.Last.Reasoning > 0 && outRaw >= info.Last.Reasoning {
			reasoning = info.Last.Reasoning
			out = outRaw - reasoning
		}
		if cached+cacheWrite+newIn+out+reasoning == info.Last.Total {
			bd.CachedInput = cached
			bd.CacheWrite = cacheWrite
			bd.NewInput = newIn
			bd.Output = out
			bd.Reasoning = reasoning
		}
	}
	return bd, true
}

// 压缩摘要之前的 usage 已不再描述当前上下文，反向扫描必须在这里停下。
func claudeCompactBoundary(line []byte) bool {
	if !bytes.Contains(line, []byte("compact_boundary")) && !bytes.Contains(line, []byte("isCompactSummary")) {
		return false
	}
	var rec struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		Summary bool   `json:"isCompactSummary"`
	}
	return json.Unmarshal(line, &rec) == nil && ((rec.Type == "system" && rec.Subtype == "compact_boundary") || (rec.Type == "user" && rec.Summary))
}
