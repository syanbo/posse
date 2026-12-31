package history

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 手机原生对话的块大小，对齐 Orca 的 native-chat-rpc-block-sanitize。
const (
	chatTextCap  = 64000
	chatBlockCap = 4000
	chatFanout   = 20
	chatDepth    = 5
	chatChunk    = 64 << 10
)

// ErrChatNotFound 表示会话文件还不存在或路径对不上。
var ErrChatNotFound = errors.New("chat transcript not found")

// ErrChatRewound 表示会话文件出现分支回退（如 Antigravity step_index 倒退），调用方须整页替换而非增量追加。
var ErrChatRewound = errors.New("chat transcript rewound")

// ChatMessage 是一条给手机的结构化消息。
type ChatMessage struct {
	ID        string      `json:"id"`
	Role      string      `json:"role"`
	Blocks    []ChatBlock `json:"blocks"`
	Timestamp *int64      `json:"timestamp"`
	Source    string      `json:"source"`
	ParentID  string      `json:"parentId,omitempty"`
	Offset    int64       `json:"transcriptOffset"`
}

// ChatBlock 是消息里的一块。Input 保持 JSON，空字段不出现。
type ChatBlock struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	Name     string          `json:"name,omitempty"`
	Input    json.RawMessage `json:"input,omitempty"`
	CallID   string          `json:"callId,omitempty"`
	Output   string          `json:"output,omitempty"`
	IsError  bool            `json:"isError,omitempty"`
	Path     string          `json:"path,omitempty"`
	URL      string          `json:"url,omitempty"`
	Embedded *ChatImageEmbed `json:"embedded,omitempty"`
	ImageRef string          `json:"imageRef,omitempty"`
	exitCode *int            // 仅供同包过程追踪确认真实退出码，不对外序列化
}

// ChatImageEmbed 定位一条内嵌在会话 JSONL 行中的图片，不随对话流传输 base64 正文。
type ChatImageEmbed struct {
	MediaType  string `json:"mediaType,omitempty"`
	LineOffset int64  `json:"lineOffset"`
	ImageIndex int    `json:"imageIndex,omitempty"`
	LineHash   string `json:"lineHash"`
	Scope      string `json:"scope,omitempty"`
}

// 内嵌图片提取域常量，防止同一行内 tool_result 与用户顶层图片下标互相串位。
const (
	ChatImageScopeToolResult = "tool_result"
	ChatImageScopeTop        = "top"
	ChatImageScopeGrokUser   = "grok_user"
	ChatImageScopeCodexItem  = "codex_item"
)

// ChatPage 是一页消息。BeforeOffset 是这一页第一条所在行的文件偏移，EndOffset 是读取截止处的完整行结束偏移，HasMore 表示它前面还有。
type ChatPage struct {
	Messages     []ChatMessage
	BeforeOffset int64
	EndOffset    int64
	HasMore      bool
}

const (
	DefaultChatStepCap    = 3
	DefaultChatAlignExtra = 64
)

// ChatPageBudget 按可见对话单元控制翻页体量，避免工具密集轮次一页只返回 1~2 轮或把步骤组切碎在页边界。
// Units <= 0 时退回按原始消息条数 Limit 截断，保持既有精确条数契约。
type ChatPageBudget struct {
	Units      int  // 目标可见单元数（正文消息=1，连续思考/工具步骤段封顶 StepCap）
	StepCap    int  // 单个连续步骤段计入的最大单元权重，<=0 默认 3
	MaxRaw     int  // 原始消息安全上限，防超长万步轮次耗尽内存
	AlignTurn  bool // 到达预算后若页首非 user 消息，继续向前补扫至最近完整 user 轮次起点
	AlignExtra int  // AlignTurn 允许向前额外补扫的最大原始消息数，<=0 默认 64
}

func (b ChatPageBudget) active() bool { return b.Units > 0 }

func (b ChatPageBudget) normalized() ChatPageBudget {
	if b.StepCap <= 0 {
		b.StepCap = DefaultChatStepCap
	}
	if b.MaxRaw <= 0 {
		b.MaxRaw = max(b.Units*12, 400)
	}
	if b.AlignExtra <= 0 {
		b.AlignExtra = DefaultChatAlignExtra
	}
	return b
}

func isStepOnlyChatMessage(m ChatMessage) bool {
	if m.Role == "reasoning" || m.Role == "tool" {
		return true
	}
	if len(m.Blocks) == 0 {
		return false
	}
	for _, b := range m.Blocks {
		switch b.Type {
		case "reasoning", "tool-call", "tool-result":
		default:
			return false
		}
	}
	return true
}

func isUserTurnChatMessage(m ChatMessage) bool {
	if m.Role != "user" || isStepOnlyChatMessage(m) {
		return false
	}
	for _, b := range m.Blocks {
		if b.Type == "tool-result" {
			return false
		}
	}
	return true
}

// ChatVisibleUnits 计算一段正序消息消耗的可见单元数（与 ReadChatTailBudget 口径一致）。
func ChatVisibleUnits(msgs []ChatMessage, stepCap int) int {
	if stepCap <= 0 {
		stepCap = DefaultChatStepCap
	}
	units, run := 0, 0
	for _, m := range msgs {
		if isStepOnlyChatMessage(m) {
			if run < stepCap {
				run++
				units++
			}
			continue
		}
		run = 0
		units++
	}
	return units
}

// ReadChatTail 读会话文件里 beforeOffset 之前的最后 limit 条消息。
// beforeOffset <= 0 表示从文件末尾开始。path 为空时按 agent 和 sessionID 找文件。
func ReadChatTail(agent, sessionID, path string, limit int, beforeOffset int64) (ChatPage, error) {
	return ReadChatTailBudget(agent, sessionID, path, limit, beforeOffset, ChatPageBudget{})
}

// ReadChatTailBudget 在 ReadChatTail 基础上支持按可见单元预算和完整轮次边界回溯读取；
// 当 budget.Units <= 0 时行为与 ReadChatTail 完全一致。
func ReadChatTailBudget(agent, sessionID, path string, limit int, beforeOffset int64, budget ChatPageBudget) (ChatPage, error) {
	if db, id, ok := cursorIDESource(path); ok {
		return readCursorIDEChatBudget(db, id, limit, beforeOffset, budget)
	}
	if db, id, ok := OpenCodeSource(path); ok {
		page, err := readOpenCodeChatBudget(db, id, limit, beforeOffset, budget)
		if err == nil && len(page.Messages) > 0 {
			page.EndOffset = page.Messages[len(page.Messages)-1].Offset + 1
		}
		return page, err
	}
	path, err := chatPath(agent, sessionID, path)
	if err != nil {
		return ChatPage{}, err
	}
	if db, id, ok := OpenCodeSource(path); ok {
		page, err := readOpenCodeChatBudget(db, id, limit, beforeOffset, budget)
		if err == nil && len(page.Messages) > 0 {
			page.EndOffset = page.Messages[len(page.Messages)-1].Offset + 1
		}
		return page, err
	}
	agent = transcriptFormat(agent, path)
	if limit <= 0 {
		limit = 40
	}
	if agent == "grok" {
		return readGrokTailBudget(path, limit, beforeOffset, budget)
	}
	// 压过的 rollout 整份解开再往回读，偏移按解开后的位置算，翻页前后一致。
	src, size, err := openScanFile(path, os.Open)
	if errors.Is(err, errZstTooLarge) {
		return ChatPage{}, err
	}
	if err != nil {
		return ChatPage{}, ErrChatNotFound
	}
	defer src.Close()
	paged := agent == "codex" && codexPaginated(src)
	if beforeOffset > size {
		// 文件被重写变短或调用方传入越界偏移时直接返回空页，避免回绕重读文件尾导致新消息被倒插到顶部。
		return ChatPage{EndOffset: size, HasMore: false}, nil
	}
	end := beforeOffset
	if end <= 0 {
		end = completeOffsetAt(src, size)
	}
	full := &antigravityFull{path: path}
	agyFloor := math.MaxInt
	if agent == "antigravity" && end > 0 && end < size {
		if step, ok := antigravityStepAtOffset(src, end, size); ok {
			// 向上翻旧页时用锚点行 step_index 初始化 floor，跳过更早被回退覆盖的废弃分支。
			agyFloor = step
		}
	}
	var pagedResps []codexPagedRespImages
	decodeFn := func(line []byte, off int64) *ChatMessage {
		if agent == "antigravity" {
			if step, ok := antigravityStepIndex(line); ok {
				// Antigravity 回退时会在文件尾追加较小的 step_index；倒序扫描时跳过已废弃的旧分支。
				if step >= agyFloor {
					return nil
				}
				agyFloor = step
			}
			line = full.line(line)
		}
		if paged {
			if resp, ok := extractCodexResponseUserImages(line, off); ok {
				pagedResps = append(pagedResps, resp)
			}
		}
		return decodeChatLine(agent, line, off, paged)
	}
	var msgs []ChatMessage
	var more bool
	if budget.active() {
		msgs, more, err = readBackwardBudget(src, end, budget.normalized(), decodeFn)
	} else {
		msgs, more, err = readBackward(src, end, limit, decodeFn)
	}
	if err != nil {
		return ChatPage{}, err
	}
	if paged && len(msgs) > 0 {
		resolveCodexPagedPageImages(src, msgs, pagedResps)
	}
	page := ChatPage{Messages: msgs, EndOffset: end, HasMore: more}
	if len(msgs) > 0 {
		page.BeforeOffset = msgs[0].Offset
	}
	return page, nil
}

// ReadChatSince 尝试按字节偏移增量追平普通 JSONL 会话文件在 [since, end) 区间内的新增完整行。
// 仅对 Claude / 非 .zst Codex / Cursor / Antigravity 普通 JSONL 生效；OpenCode、Cursor IDE、Grok、.zst，
// 或偏移不在行首、文件变短、超出 maxItems/maxBytes、Antigravity 发生 step_index 回退时返回 ok=false，
// 由调用方回退到 ReadChatTail 整页替换。
func ReadChatSince(agent, sessionID, path string, since int64, maxItems int, maxBytes int64) (ChatPage, bool, error) {
	if since < 0 {
		return ChatPage{}, false, nil
	}
	if maxItems <= 0 {
		maxItems = 2000
	}
	if maxBytes <= 0 {
		maxBytes = 32 << 20
	}
	if _, _, ok := cursorIDESource(path); ok {
		return ChatPage{}, false, nil
	}
	if _, _, ok := OpenCodeSource(path); ok {
		return ChatPage{}, false, nil
	}
	resolved, err := chatPath(agent, sessionID, path)
	if err != nil {
		return ChatPage{}, false, err
	}
	if _, _, ok := OpenCodeSource(resolved); ok {
		return ChatPage{}, false, nil
	}
	format := transcriptFormat(agent, resolved)
	if format == "grok" || isZst(resolved) {
		return ChatPage{}, false, nil
	}
	f, err := os.Open(resolved)
	if err != nil {
		return ChatPage{}, false, ErrChatNotFound
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return ChatPage{}, false, err
	}
	size := fi.Size()
	if since > size {
		return ChatPage{}, false, nil
	}
	if since > 0 {
		var prev [1]byte
		if _, err := f.ReadAt(prev[:], since-1); err != nil || prev[0] != '\n' {
			return ChatPage{}, false, nil
		}
	}
	end := completeOffsetAt(f, size)
	if end < since || end-since > maxBytes {
		return ChatPage{}, false, nil
	}
	prevAgyStep := -1
	if format == "antigravity" && since > 0 {
		if step, ok := lastAntigravityStepBefore(f, since); ok {
			prevAgyStep = step
		}
	}
	if end == since {
		return ChatPage{Messages: []ChatMessage{}, BeforeOffset: since, EndOffset: end, HasMore: since > 0}, true, nil
	}
	buf := make([]byte, end-since)
	if _, err := f.ReadAt(buf, since); err != nil {
		return ChatPage{}, false, err
	}
	paged := format == "codex" && codexPaginated(f)
	full := &antigravityFull{path: resolved}
	var msgs []ChatMessage
	var lastPagedResp []ChatBlock
	off := since
	rest := buf
	for len(rest) > 0 {
		i := bytes.IndexByte(rest, '\n')
		line := rest
		if i >= 0 {
			line = rest[:i]
			rest = rest[i+1:]
		} else {
			rest = nil
		}
		trimmed := bytes.TrimRight(line, "\r")
		if format == "antigravity" {
			if step, ok := antigravityStepIndex(trimmed); ok {
				if prevAgyStep >= 0 && step <= prevAgyStep {
					return ChatPage{}, false, nil
				}
				prevAgyStep = step
			}
			trimmed = full.line(trimmed)
		}
		if paged {
			if resp, ok := extractCodexResponseUserImages(trimmed, off); ok {
				lastPagedResp = resp.blocks
			}
		}
		if m := decodeChatLine(format, trimmed, off, paged); m != nil {
			if paged {
				attachCodexPagedForward(f, m, &lastPagedResp)
			}
			msgs = append(msgs, *m)
			if len(msgs) > maxItems {
				return ChatPage{}, false, nil
			}
		}
		off += int64(len(line))
		if i >= 0 {
			off++
		}
	}
	if msgs == nil {
		msgs = []ChatMessage{}
	}
	return ChatPage{Messages: msgs, BeforeOffset: since, EndOffset: end, HasMore: since > 0}, true, nil
}

func lastAntigravityStepBefore(r io.ReaderAt, end int64) (int, bool) {
	pos := end
	var tail []byte
	for pos > 0 {
		n := int64(chatChunk)
		if pos < n {
			n = pos
		}
		buf := make([]byte, n)
		if _, err := r.ReadAt(buf, pos-n); err != nil {
			return 0, false
		}
		pos -= n
		data := append(buf, tail...)
		cut := 0
		if pos > 0 {
			nl := bytes.IndexByte(buf, '\n')
			if nl < 0 {
				tail = data
				continue
			}
			tail = append([]byte(nil), buf[:nl]...)
			cut = nl + 1
		} else {
			tail = nil
		}
		lines := bytes.Split(data[cut:], []byte{'\n'})
		for i := len(lines) - 1; i >= 0; i-- {
			if step, ok := antigravityStepIndex(lines[i]); ok {
				return step, true
			}
		}
	}
	return 0, false
}

// CompleteLineOffset 把字节偏移退到最后一个换行之后，确保不跨越文件尾尚未写完的半行。
func CompleteLineOffset(path string, size int64) int64 {
	if size <= 0 {
		return 0
	}
	f, err := os.Open(path)
	if err != nil {
		return size
	}
	defer f.Close()
	return completeOffsetAt(f, size)
}

func antigravityStepAtOffset(r io.ReaderAt, off, size int64) (int, bool) {
	if off < 0 || off >= size {
		return 0, false
	}
	var line []byte
	pos := off
	for pos < size && len(line) < maxLine {
		n := int64(chatChunk)
		if rem := size - pos; rem < n {
			n = rem
		}
		buf := make([]byte, n)
		if _, err := r.ReadAt(buf, pos); err != nil {
			break
		}
		if nl := bytes.IndexByte(buf, '\n'); nl >= 0 {
			line = append(line, buf[:nl]...)
			break
		}
		line = append(line, buf...)
		pos += n
	}
	return antigravityStepIndex(line)
}

func completeOffsetAt(r io.ReaderAt, size int64) int64 {
	if size <= 0 {
		return 0
	}
	var last [1]byte
	if _, err := r.ReadAt(last[:], size-1); err != nil || last[0] == '\n' {
		return size
	}
	// 逐块向前回扫，避免文件尾正在刷写超过 64KB 的大型工具/图片半行时误返回 0 清空整页。
	pos := size
	for pos > 0 {
		n := int64(chatChunk)
		if pos < n {
			n = pos
		}
		buf := make([]byte, n)
		if _, err := r.ReadAt(buf, pos-n); err != nil {
			return size
		}
		if i := bytes.LastIndexByte(buf, '\n'); i >= 0 {
			return pos - n + int64(i) + 1
		}
		pos -= n
	}
	return 0
}

// ReadChatNew 读 path 里从 from 起新增的完整行。next 是下一次该从哪里继续；
// 文件尾没有换行的半行留在 next 之前，等它写完。
func ReadChatNew(agent, path string, from int64) (msgs []ChatMessage, next int64, err error) {
	if db, id, ok := OpenCodeSource(path); ok {
		return readOpenCodeChatNew(db, id, from)
	}
	agent = transcriptFormat(agent, path)
	if agent == "grok" {
		return readGrokNew(path, from)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, from, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, from, err
	}
	if isZst(path) {
		// 压过的 rollout 不再追加；整份内容由 ReadChatTail 解开读，这里只把位置推到文件尾。
		return nil, fi.Size(), nil
	}
	if from < 0 || from > fi.Size() {
		from = 0
	}
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return nil, from, err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, from, err
	}
	paged := agent == "codex" && codexPaginated(f)
	full := &antigravityFull{path: path}
	complete := b
	next = from + int64(len(b))
	if len(b) > 0 && b[len(b)-1] != '\n' {
		if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
			complete = b[:i+1]
			next = from + int64(i+1)
		} else {
			return nil, from, nil
		}
	}
	off := from
	var lastPagedResp []ChatBlock
	for len(complete) > 0 {
		i := bytes.IndexByte(complete, '\n')
		line := complete
		if i >= 0 {
			line = complete[:i]
			complete = complete[i+1:]
		} else {
			complete = nil
		}
		if agent == "antigravity" {
			line = full.line(line)
		}
		trimmed := bytes.TrimRight(line, "\r")
		if paged {
			if resp, ok := extractCodexResponseUserImages(trimmed, off); ok {
				lastPagedResp = resp.blocks
			}
		}
		if m := decodeChatLine(agent, trimmed, off, paged); m != nil {
			if paged {
				attachCodexPagedForward(f, m, &lastPagedResp)
			}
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

func chatPath(agent, sessionID, path string) (string, error) {
	if path == "" {
		path = TranscriptPath(agent, sessionID, "")
	}
	if path == "" {
		return "", ErrChatNotFound
	}
	if db, _, ok := OpenCodeSource(path); ok {
		fi, err := os.Stat(db)
		if err != nil || fi.IsDir() {
			return "", ErrChatNotFound
		}
		return path, nil
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return "", ErrChatNotFound
	}
	return path, nil
}

// codexPaginated 只检查文件首条非空 session_meta 行的 history_mode 是否为 paginated，
// 避免前 32KB 正文里出现 "paginated" 字样导致 legacy 会话被误判，同时容忍前导空行。
func codexPaginated(r io.ReaderAt) bool {
	const maxHead = 1 << 20
	var line []byte
	var pos int64
	buf := make([]byte, 64<<10)
	for pos < maxHead {
		n, err := r.ReadAt(buf, pos)
		if n > 0 {
			rest := buf[:n]
			pos += int64(n)
			for len(rest) > 0 {
				nl := bytes.IndexByte(rest, '\n')
				if nl < 0 {
					line = append(line, rest...)
					break
				}
				line = append(line, rest[:nl]...)
				rest = rest[nl+1:]
				if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
					return isCodexPaginatedMetaLine(trimmed)
				}
				line = line[:0]
			}
		}
		if err != nil {
			break
		}
	}
	if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
		return isCodexPaginatedMetaLine(trimmed)
	}
	return false
}

func isCodexPaginatedMetaLine(first []byte) bool {
	if len(first) == 0 || first[0] != '{' || !bytes.Contains(first, []byte(`"session_meta"`)) {
		return false
	}
	var meta struct {
		Type    string `json:"type"`
		Payload struct {
			HistoryMode string `json:"history_mode"`
		} `json:"payload"`
	}
	return json.Unmarshal(first, &meta) == nil && meta.Type == "session_meta" && meta.Payload.HistoryMode == "paginated"
}

// readBackward 从 end（不含）往前解码，凑够 limit+1 条就停。返回按时间正序的最后 limit 条。
func readBackward(f io.ReaderAt, end int64, limit int, decode func([]byte, int64) *ChatMessage) ([]ChatMessage, bool, error) {
	want := limit + 1
	var newest []ChatMessage
	// pending 是还没遇到行首的那一行已读出的几块，从后往前存：只在还没读到文件头（pos > 0）时留下，
	// 下一轮接在前面一块读出来的后面。超长的行等读到行首再拼一次，不每块都复制一遍
	var pending [][]byte
	pos := end
	for len(newest) < want && pos > 0 {
		n := int64(chatChunk)
		if pos < n {
			n = pos
		}
		buf := make([]byte, n)
		if _, err := f.ReadAt(buf, pos-n); err != nil {
			return nil, false, err
		}
		pos -= n
		dataOff := pos
		nl := bytes.IndexByte(buf, '\n')
		if pos > 0 && nl < 0 {
			pending = append(pending, buf)
			continue
		}
		size := len(buf)
		for _, p := range pending {
			size += len(p)
		}
		data := make([]byte, 0, size)
		data = append(data, buf...)
		for i := len(pending) - 1; i >= 0; i-- {
			data = append(data, pending[i]...)
		}
		pending = pending[:0]
		cut := 0
		if pos > 0 {
			pending = append(pending, buf[:nl])
			cut = nl + 1
		}
		type piece struct {
			off int64
			raw []byte
		}
		var lines []piece
		rest := data[cut:]
		off := dataOff + int64(cut)
		for len(rest) > 0 {
			i := bytes.IndexByte(rest, '\n')
			raw := rest
			adv := len(rest)
			if i >= 0 {
				raw = rest[:i]
				adv = i + 1
				rest = rest[i+1:]
			} else {
				rest = nil
			}
			lines = append(lines, piece{off, bytes.TrimRight(raw, "\r")})
			off += int64(adv)
		}
		for i := len(lines) - 1; i >= 0 && len(newest) < want; i-- {
			if m := decode(lines[i].raw, lines[i].off); m != nil {
				newest = append(newest, *m)
			}
		}
		if pos == 0 {
			break
		}
	}
	more := len(newest) > limit
	if more {
		newest = newest[:limit]
	}
	for i, j := 0, len(newest)-1; i < j; i, j = i+1, j-1 {
		newest[i], newest[j] = newest[j], newest[i]
	}
	if newest == nil {
		newest = []ChatMessage{}
	}
	return newest, more, nil
}

// backwardBudgetAcc 按可见单元预算与可选轮次对齐状态机收集倒序解码的消息。
type backwardBudgetAcc struct {
	budget       ChatPageBudget
	newest       []ChatMessage
	units        int
	stepRun      int
	aligning     bool
	alignCount   int
	reachedLimit bool
	more         bool
}

func (a *backwardBudgetAcc) push(m ChatMessage) (stop bool) {
	if a.reachedLimit {
		a.more = true
		return true
	}
	if !a.aligning {
		step := isStepOnlyChatMessage(m)
		add := 1
		if step && a.stepRun >= a.budget.StepCap {
			add = 0
		}
		if len(a.newest) > 0 && (a.units+add > a.budget.Units || len(a.newest) >= a.budget.MaxRaw) {
			if a.budget.AlignTurn && !isUserTurnChatMessage(a.newest[len(a.newest)-1]) {
				a.aligning = true
			} else {
				a.more = true
				return true
			}
		} else {
			a.newest = append(a.newest, m)
			if step {
				if a.stepRun < a.budget.StepCap {
					a.stepRun++
					a.units++
				}
			} else {
				a.stepRun = 0
				a.units++
			}
			return false
		}
	}
	// aligning 阶段：页首尚未对齐到完整 user 轮次，继续向前补扫最多 AlignExtra 条。
	if a.alignCount >= a.budget.AlignExtra {
		a.more = true
		return true
	}
	a.newest = append(a.newest, m)
	a.alignCount++
	if isUserTurnChatMessage(m) {
		a.reachedLimit = true
	}
	return false
}

func readBackwardBudget(f io.ReaderAt, end int64, budget ChatPageBudget, decode func([]byte, int64) *ChatMessage) ([]ChatMessage, bool, error) {
	acc := backwardBudgetAcc{budget: budget}
	var pending [][]byte
	pos := end
	stopped := false
	for !stopped && pos > 0 {
		n := int64(chatChunk)
		if pos < n {
			n = pos
		}
		buf := make([]byte, n)
		if _, err := f.ReadAt(buf, pos-n); err != nil {
			return nil, false, err
		}
		pos -= n
		dataOff := pos
		nl := bytes.IndexByte(buf, '\n')
		if pos > 0 && nl < 0 {
			pending = append(pending, buf)
			continue
		}
		size := len(buf)
		for _, p := range pending {
			size += len(p)
		}
		data := make([]byte, 0, size)
		data = append(data, buf...)
		for i := len(pending) - 1; i >= 0; i-- {
			data = append(data, pending[i]...)
		}
		pending = pending[:0]
		cut := 0
		if pos > 0 {
			pending = append(pending, buf[:nl])
			cut = nl + 1
		}
		type piece struct {
			off int64
			raw []byte
		}
		var lines []piece
		rest := data[cut:]
		off := dataOff + int64(cut)
		for len(rest) > 0 {
			i := bytes.IndexByte(rest, '\n')
			raw := rest
			adv := len(rest)
			if i >= 0 {
				raw = rest[:i]
				adv = i + 1
				rest = rest[i+1:]
			} else {
				rest = nil
			}
			lines = append(lines, piece{off, bytes.TrimRight(raw, "\r")})
			off += int64(adv)
		}
		for i := len(lines) - 1; i >= 0; i-- {
			if m := decode(lines[i].raw, lines[i].off); m != nil {
				if acc.push(*m) {
					stopped = true
					break
				}
			}
		}
		if pos == 0 {
			break
		}
	}
	newest := acc.newest
	for i, j := 0, len(newest)-1; i < j; i, j = i+1, j-1 {
		newest[i], newest[j] = newest[j], newest[i]
	}
	if newest == nil {
		newest = []ChatMessage{}
	}
	return newest, acc.more, nil
}

func readGrokTailBudget(path string, limit int, beforeOffset int64, budget ChatPageBudget) (ChatPage, error) {
	body := grokChatFile(path)
	var msgs []ChatMessage
	var end int64
	var err error
	if filepath.Base(body) == "updates.jsonl" {
		msgs, end, err = readGrokUpdateNew(body, 0)
	} else {
		msgs, end, err = readGrokAll(body)
	}
	if err != nil {
		return ChatPage{}, err
	}
	var page ChatPage
	if budget.active() {
		page = windowBudget(msgs, budget.normalized(), beforeOffset)
	} else {
		page = window(msgs, limit, beforeOffset)
	}
	page.EndOffset = end
	return page, nil
}

// ChatCursor 记着一个对话流读到哪里。Grok 有非空 updates.jsonl 时正文就是这份流水，
// 每次按完整行重放，把还在增长的那条（起始位置在 from 之前）再交出去，手机按 id 替换。
// 没有流水时消息时间要从头对着 updates.jsonl 建，接着上一次的位置读时留着建好的时间表，
// 只读两个文件新写的部分；结果和每次整份重读一样。
// Antigravity 在此跨轮复用 transcript_full 偏移表并追踪最大 step_index，用于检测回退分支。
type ChatCursor struct {
	grok     *grokCursor
	opencode *opencodeCursor
	agy      *antigravityCursor
}

type antigravityCursor struct {
	path     string
	full     *antigravityFull
	lastStep int
	hasStep  bool
}

// SeedAntigravity 用最近一次快照消息初始化 Antigravity 游标的最大 step_index，便于后续增量读检测回退。
func (c *ChatCursor) SeedAntigravity(path string, msgs []ChatMessage) {
	if c == nil || path == "" {
		return
	}
	ac := &antigravityCursor{path: path, full: &antigravityFull{path: path}}
	for i := len(msgs) - 1; i >= 0; i-- {
		if step, ok := antigravityStepFromID(msgs[i].ID); ok {
			ac.lastStep = step
			ac.hasStep = true
			break
		}
	}
	c.agy = ac
}

// FileMark 认一个文件读过的前一段还是不是原来那些字节：同一个文件、没变短、
// 大小没变时修改时间也没变，读过那段的头尾各 markLen 字节也和当时一样。
type FileMark = fileMark

// MarkFile 对 path 的前 end 字节建立头尾指纹。
func MarkFile(path string, end int64) (FileMark, bool) { return markFile(path, end) }

// Still 核对 path 的前 m.end 字节是否未被截短、替换或改写。
func (m fileMark) Still(path string) bool { return m.still(path) }

type grokCursor struct {
	path string
	end  int64 // chat_history.jsonl 读到的位置
	gt   *grokTimes
	keys []grokKey // chat_history.jsonl 里 end 之前要找时间的记录，按顺序
	last int64
	chat fileMark // chat_history.jsonl 读过的 [0, end)
	upd  fileMark // updates.jsonl 读过的 [0, gt.scanned)
}

// fileMark 认一个文件读过的前一段还是不是原来那些字节：同一个文件、没变短、
// 大小没变时修改时间也没变，读过那段的头尾各 markLen 字节也和当时一样。
// 认不出的只有原地改了读过那段的中间、头尾不变、文件又变长：两个文件都只往后追加，不会这样改。
// 真碰上时新行照样从文件里读，消息、位置和 ID 不变，不丢不重，只有时间可能和整份重读不同
// （对时间用的还是改之前的内容）。每次把读过的整段核对一遍要读完两个文件，最大的会话约 20 ms。
type fileMark struct {
	fi         os.FileInfo
	end        int64
	head, tail []byte
}

const markLen = 4 << 10

func markFile(path string, end int64) (fileMark, bool) {
	f, err := os.Open(path)
	if err != nil {
		return fileMark{}, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() < end {
		return fileMark{}, false
	}
	m := fileMark{fi: fi, end: end, head: make([]byte, min(end, markLen)), tail: make([]byte, min(end, markLen))}
	if _, err := f.ReadAt(m.head, 0); err != nil {
		return fileMark{}, false
	}
	if _, err := f.ReadAt(m.tail, end-int64(len(m.tail))); err != nil {
		return fileMark{}, false
	}
	return m, true
}

func (m fileMark) still(path string) bool {
	now, ok := markFile(path, m.end)
	return ok && os.SameFile(m.fi, now.fi) &&
		!(now.fi.Size() == m.fi.Size() && !now.fi.ModTime().Equal(m.fi.ModTime())) &&
		bytes.Equal(m.head, now.head) && bytes.Equal(m.tail, now.tail)
}

func grokUpdatesPath(transcript string) string {
	return filepath.Join(filepath.Dir(transcript), "updates.jsonl")
}

// ReadNew 和 ReadChatNew 一样，但对 Grok、OpenCode 与 Antigravity 复用增量状态；
// 当 Antigravity 检测到 step_index 回退时返回 ErrChatRewound，调用方应触发整页替换。
func (c *ChatCursor) ReadNew(agent, path string, from int64) ([]ChatMessage, int64, error) {
	if db, id, ok := OpenCodeSource(path); ok {
		return c.readOpenCodeNew(db, id, path, from)
	}
	format := transcriptFormat(agent, path)
	if format == "antigravity" {
		return c.readAntigravityNew(path, from)
	}
	if format != "grok" {
		return ReadChatNew(agent, path, from)
	}
	body := grokChatFile(path)
	if filepath.Base(body) == "updates.jsonl" {
		c.grok = nil
		return readGrokUpdateNew(body, from)
	}
	path = body
	if g := c.grok; g != nil && g.path == path && g.end == from && g.chat.still(path) && g.upd.still(grokUpdatesPath(path)) {
		if msgs, ok := g.next(); ok {
			return msgs, g.end, nil
		}
	}
	// 头一次、位置对不上、文件被换掉或改写过，或者接着读的过程中出了岔子：整份读
	c.grok = nil
	g := &grokCursor{path: path}
	st := &fileState{}
	grokParser{}.prepare(path, st)
	g.gt = st.grok
	msgs, consumed, err := readGrokLines(path, 0, g.gt, &g.last, &g.keys)
	if err != nil {
		return nil, from, err
	}
	g.end = consumed
	if g.mark() {
		c.grok = g
	}
	var out []ChatMessage
	for _, m := range msgs {
		if m.Offset >= from {
			out = append(out, m)
		}
	}
	if out == nil {
		out = []ChatMessage{}
	}
	return out, consumed, nil
}

// mark 记下两个文件读到哪里。updates.jsonl 不在时不留：每次整份读，和以前一样。
func (g *grokCursor) mark() bool {
	if g.gt == nil {
		return false
	}
	var ok1, ok2 bool
	g.chat, ok1 = markFile(g.path, g.end)
	g.upd, ok2 = markFile(grokUpdatesPath(g.path), g.gt.scanned)
	return ok1 && ok2
}

// next 接着读，ok 为 false 时调用方整份重读。updates.jsonl 有新内容时，读过的记录可能对上新写进来的分段、
// 用到新的会话和调用时间：把它们按顺序重新对一遍，时间表和整份重读到这里时一样，再读新行。
func (g *grokCursor) next() ([]ChatMessage, bool) {
	before := g.gt.scanned
	if !g.gt.extend(g.path) {
		return nil, false
	}
	if g.gt.scanned != before {
		g.gt.next, g.last = 0, 0
		for _, k := range g.keys {
			if at := g.gt.atKey(k); at != 0 {
				g.last = at
			}
		}
	}
	msgs, consumed, err := readGrokLines(g.path, g.end, g.gt, &g.last, &g.keys)
	if err != nil {
		return nil, false
	}
	g.end = consumed
	return msgs, g.mark()
}

func readGrokNew(path string, from int64) ([]ChatMessage, int64, error) {
	var c ChatCursor
	return c.ReadNew("grok", path, from)
}

func readGrokAll(path string) ([]ChatMessage, int64, error) {
	st := &fileState{}
	grokParser{}.prepare(path, st)
	var last int64
	return readGrokLines(path, 0, st.grok, &last, nil)
}

// readGrokLines 从 from 起解 chat_history.jsonl 的完整行，返回读到的位置。keys 不为 nil 时
// 把找时间的记录接在后面。
func readGrokLines(path string, from int64, gt *grokTimes, last *int64, keys *[]grokKey) ([]ChatMessage, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, from, ErrChatNotFound
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return nil, from, err
	}
	var msgs []ChatMessage
	prev := from
	n, _, err := scanLines(f, func(line []byte, n int64) {
		off := prev
		prev = from + n
		raw := bytes.TrimRight(line, "\r\n")
		if m := decodeGrokLine(raw, off, gt, last, keys); m != nil {
			msgs = append(msgs, *m)
		}
	})
	if err != nil {
		return nil, from, err
	}
	if msgs == nil {
		msgs = []ChatMessage{}
	}
	return msgs, from + n, nil
}

func window(msgs []ChatMessage, limit int, beforeOffset int64) ChatPage {
	if beforeOffset > 0 {
		cut := msgs[:0]
		for _, m := range msgs {
			if m.Offset < beforeOffset {
				cut = append(cut, m)
			}
		}
		msgs = cut
	}
	page := ChatPage{HasMore: len(msgs) > limit}
	if page.HasMore {
		msgs = msgs[len(msgs)-limit:]
	}
	if msgs == nil {
		msgs = []ChatMessage{}
	}
	page.Messages = msgs
	if len(msgs) > 0 {
		page.BeforeOffset = msgs[0].Offset
	}
	return page
}

func windowBudget(msgs []ChatMessage, budget ChatPageBudget, beforeOffset int64) ChatPage {
	if beforeOffset > 0 {
		cut := msgs[:0]
		for _, m := range msgs {
			if m.Offset < beforeOffset {
				cut = append(cut, m)
			}
		}
		msgs = cut
	}
	acc := backwardBudgetAcc{budget: budget}
	for i := len(msgs) - 1; i >= 0; i-- {
		if acc.push(msgs[i]) {
			break
		}
	}
	out := acc.newest
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if out == nil {
		out = []ChatMessage{}
	}
	page := ChatPage{Messages: out, HasMore: acc.more}
	if len(out) > 0 {
		page.BeforeOffset = out[0].Offset
	}
	return page
}

// decodeChatLine 解一行 claude、codex、cursor 的会话记录。grok 的分两个文件存，走 readGrokTail、readGrokNew。
func decodeChatLine(agent string, raw []byte, off int64, paged bool) *ChatMessage {
	rawLine := bytes.TrimRight(raw, "\r\n")
	trimmed := bytes.TrimSpace(rawLine)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var m *ChatMessage
	switch agent {
	case "claude":
		m = decodeClaudeLine(trimmed, rawLine, off)
	case "codex":
		m = decodeCodexLine(trimmed, rawLine, off, paged)
	case "cursor":
		m = decodeCursorLine(trimmed, off)
	case "antigravity":
		m = decodeAntigravityLine(trimmed, off)
	default:
		return nil
	}
	if m == nil {
		return nil
	}
	for i := range m.Blocks {
		m.Blocks[i] = sanitizeBlock(m.Blocks[i])
	}
	return m
}

func stamp(ms int64) *int64 {
	if ms == 0 {
		return nil
	}
	return &ms
}

func chatID(id, fallback string, off int64) string {
	if id != "" {
		return id
	}
	if fallback != "" {
		return fallback
	}
	return "line-" + strconv.FormatInt(off, 10)
}

type claudeLine struct {
	Type             string `json:"type"`
	UUID             string `json:"uuid"`
	ParentUUID       string `json:"parentUuid"`
	IsMeta           bool   `json:"isMeta"`
	IsSynthetic      bool   `json:"isSynthetic"`
	IsCompactSummary bool   `json:"isCompactSummary"`
	Timestamp        string `json:"timestamp"`
	Message          struct {
		ID      string          `json:"id"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Attachment claudeAttachment `json:"attachment"`
}

type claudePiece struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Name      string          `json:"name"`
	ID        string          `json:"id"`
	ToolUseID string          `json:"tool_use_id"`
	Input     json.RawMessage `json:"input"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
	Path      string          `json:"path"`
	URL       string          `json:"url"`
	Source    struct {
		Type      string          `json:"type"`
		MediaType string          `json:"media_type"`
		Data      json.RawMessage `json:"data"`
		Path      string          `json:"path"`
		URL       string          `json:"url"`
		File      string          `json:"file"`
	} `json:"source"`
}

func hasJSONStringData(raw json.RawMessage) bool {
	b := bytes.TrimSpace(raw)
	return len(b) > 2 && b[0] == '"' && b[len(b)-1] == '"'
}

// decodeCursorLine 解一行 cursor 记录：用户的话、助手的话和工具调用。cursor 不记工具结果，
// 时间只有用户消息开头的 <timestamp>。
func decodeCursorLine(raw []byte, off int64) *ChatMessage {
	var r cursorRecord
	if json.Unmarshal(raw, &r) != nil || (r.Role != "user" && r.Role != "assistant") {
		return nil
	}
	pieces, ok := claudePieces(r.Message.Content)
	if !ok {
		return nil
	}
	var blocks []ChatBlock
	var at int64
	for _, p := range pieces {
		switch {
		case p.Type == "text" && r.Role == "user":
			for _, imgPath := range extractImageFilePaths(p.Text) {
				blocks = append(blocks, ChatBlock{Type: "image-ref", Path: imgPath})
			}
			text, t := cursorUserText(p.Text)
			if t != 0 {
				at = t
			}
			if !strings.Contains(p.Text, "<user_query>") {
				text = stripImageFilesBlock(text)
			}
			if text = strings.TrimSpace(text); text != "" {
				blocks = append(blocks, ChatBlock{Type: "text", Text: text})
			}
		case p.Type == "text":
			if strings.TrimSpace(p.Text) != "" {
				blocks = append(blocks, ChatBlock{Type: "text", Text: p.Text})
			}
		case p.Type == "tool_use" && r.Role == "assistant":
			blocks = append(blocks, ChatBlock{Type: "tool-call", Name: p.Name, Input: p.Input})
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	return &ChatMessage{ID: chatID("", "", off), Role: r.Role, Blocks: blocks, Timestamp: stamp(at), Source: "transcript", Offset: off}
}

func decodeClaudeLine(raw, rawLine []byte, off int64) *ChatMessage {
	var r claudeLine
	if json.Unmarshal(raw, &r) != nil {
		return nil
	}
	if r.Type == "attachment" {
		if prompt := r.Attachment.humanPrompt(); prompt != nil {
			r.Type, r.Message.Content = "user", prompt
		}
	}
	if r.Type != "user" && r.Type != "assistant" {
		return nil
	}
	pieces, ok := claudePieces(r.Message.Content)
	if !ok {
		return nil
	}
	filtered := r.Type == "user" && (r.IsMeta || r.IsSynthetic || r.IsCompactSummary)
	var blocks []ChatBlock
	thinking := false
	toolish := false
	topImgIdx := 0
	var lineHash string
	ensureLineHash := func() string {
		if lineHash == "" {
			lineHash = chatLineHash(rawLine)
		}
		return lineHash
	}
	hasStructuredImg := false
	for _, p := range pieces {
		if p.Type == "image" {
			hasStructuredImg = true
			break
		}
	}
	for _, p := range pieces {
		switch p.Type {
		case "text":
			if filtered {
				if path := imagePathText(p.Text); path != "" {
					blocks = append(blocks, ChatBlock{Type: "image-ref", Path: path})
				}
				continue
			}
			text := p.Text
			// 和历史索引一样：斜杠命令的外壳写成 "/命令 参数"，本地命令输出、后台任务通知不算用户说的话；
			// 中断标记留着，下面换成系统消息
			if r.Type == "user" && !strings.Contains(text, "[Request interrupted by user]") {
				text = claudeUserText(&fileState{}, text)
			}
			if strings.TrimSpace(text) == "" {
				continue
			}
			if r.Type == "user" && !hasStructuredImg {
				blocks = appendUserTextBlocks(blocks, text)
			} else {
				blocks = append(blocks, ChatBlock{Type: "text", Text: text})
			}
		case "thinking":
			thinking = true
			if filtered {
				continue
			}
			text := p.Thinking
			if text == "" {
				text = p.Text
			}
			if strings.TrimSpace(text) == "" {
				continue
			}
			blocks = append(blocks, ChatBlock{Type: "reasoning", Text: text})
		case "tool_use":
			if filtered {
				continue
			}
			toolish = true
			blocks = append(blocks, ChatBlock{Type: "tool-call", Name: p.Name, Input: p.Input, CallID: p.ID})
		case "tool_result":
			blocks = append(blocks, ChatBlock{Type: "tool-result", Output: textOf(p.Content), IsError: p.IsError, CallID: p.ToolUseID})
		case "image":
			path := firstNonEmpty(p.Path, p.Source.Path, p.Source.File)
			u := firstNonEmpty(p.URL, p.Source.URL)
			if p.Source.Type == "base64" {
				idx := topImgIdx
				topImgIdx++
				if r.Type == "user" && !r.IsCompactSummary && isSupportedImageMedia(p.Source.MediaType) && hasJSONStringData(p.Source.Data) {
					blocks = append(blocks, ChatBlock{
						Type: "image-ref",
						Path: path,
						URL:  u,
						Embedded: &ChatImageEmbed{
							MediaType:  p.Source.MediaType,
							LineOffset: off,
							ImageIndex: idx,
							LineHash:   ensureLineHash(),
							Scope:      ChatImageScopeTop,
						},
					})
					continue
				}
			}
			b := ChatBlock{Type: "image-ref", Path: path, URL: u}
			if b.Path == "" && b.URL == "" {
				continue
			}
			blocks = append(blocks, b)
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	role := r.Type
	if r.Type == "user" && allType(blocks, "tool-result") {
		role = "tool"
	}
	// 只有思考、没有正文时整条是 reasoning。思考和回复在同一条里时回复仍是助手消息，思考单独成块。
	if thinking && !toolish && !hasTextBlock(blocks) {
		role = "reasoning"
	}
	if interrupted(blocks) {
		role = "system"
		blocks = []ChatBlock{{Type: "text", Text: "Request interrupted by user"}}
	}
	return &ChatMessage{
		ID: chatID(r.UUID, r.Message.ID, off), Role: role, Blocks: blocks,
		Timestamp: stamp(parseTime(r.Timestamp)), Source: "transcript", ParentID: r.ParentUUID, Offset: off,
	}
}

func hasTextBlock(blocks []ChatBlock) bool {
	for _, b := range blocks {
		if b.Type == "text" {
			return true
		}
	}
	return false
}

func claudePieces(raw json.RawMessage) ([]claudePiece, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, false
	}
	switch raw[0] {
	case '"':
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, false
		}
		return []claudePiece{{Type: "text", Text: s}}, true
	case '[':
		var ps []claudePiece
		if json.Unmarshal(raw, &ps) != nil {
			return nil, false
		}
		return ps, true
	default:
		return nil, false
	}
}

func imagePathText(s string) string {
	s = strings.TrimSpace(s)
	low := strings.ToLower(s)
	if !strings.HasPrefix(s, "/") || strings.ContainsAny(s, " \n\t") {
		return ""
	}
	for _, ext := range []string{".png", ".jpg", ".jpeg", ".gif", ".webp"} {
		if strings.HasSuffix(low, ext) {
			return s
		}
	}
	return ""
}

func interrupted(blocks []ChatBlock) bool {
	for _, b := range blocks {
		if b.Type == "text" && strings.Contains(b.Text, "[Request interrupted by user]") {
			return true
		}
	}
	return false
}

func allType(blocks []ChatBlock, typ string) bool {
	for _, b := range blocks {
		if b.Type != typ {
			return false
		}
	}
	return len(blocks) > 0
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// codexPayload 是 response_item / event_msg 里原生对话要用、而索引记录没有单独列出的字段。
type codexContentPiece struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	ImageURL string `json:"image_url"`
	Path     string `json:"path"`
}

type codexPayload struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	CallID    string          `json:"call_id"`
	Role      string          `json:"role"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Input     json.RawMessage `json:"input"`
	Output    json.RawMessage `json:"output"`
	Action    json.RawMessage `json:"action"`
	Message   string          `json:"message"`
	Summary   []struct {
		Text string `json:"text"`
	} `json:"summary"`
	Content []codexContentPiece `json:"content"`
	Item    struct {
		ID               string              `json:"id"`
		Type             string              `json:"type"`
		Text             string              `json:"text"`
		Command          []string            `json:"command"`
		AggregatedOutput string              `json:"aggregated_output"`
		ExitCode         *int                `json:"exit_code"`
		Status           string              `json:"status"`
		Content          []codexContentPiece `json:"content"`
	} `json:"item"`
}

func decodeCodexLine(raw, rawLine []byte, off int64, paged bool) *ChatMessage {
	var r struct {
		Timestamp string       `json:"timestamp"`
		Type      string       `json:"type"`
		Payload   codexPayload `json:"payload"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return nil
	}
	at := parseTime(r.Timestamp)
	switch r.Type {
	case "response_item":
		if paged {
			return nil
		}
		return codexFromPayload(&r.Payload, rawLine, off, at, false)
	case "event_msg":
		return codexFromPayload(&r.Payload, rawLine, off, at, paged)
	default:
		return nil
	}
}

func codexFromPayload(p *codexPayload, rawLine []byte, off, at int64, paged bool) *ChatMessage {
	id := firstNonEmpty(p.ID, p.CallID, p.Item.ID)
	switch p.Type {
	case "user_message":
		return codexText(id, "user", codexTexts(p, true), off, at)
	case "agent_message":
		return codexText(id, "assistant", codexTexts(p, false), off, at)
	case "turn_aborted":
		return &ChatMessage{ID: chatID(id, "", off), Role: "system", Blocks: []ChatBlock{{Type: "text", Text: "Turn aborted"}}, Timestamp: stamp(at), Source: "transcript", Offset: off}
	case "item_completed":
		if !paged {
			return nil
		}
		return codexItemLine(p, rawLine, off, at)
	case "message":
		role := p.Role
		if role == "" {
			role = "assistant"
		}
		if role == "user" {
			return codexUserMessage(id, p, rawLine, off, at)
		}
		return codexText(id, role, codexTexts(p, false), off, at)
	case "reasoning":
		var texts []string
		for _, s := range p.Summary {
			if t := strings.TrimSpace(s.Text); t != "" {
				texts = append(texts, t)
			}
		}
		texts = append(texts, codexTexts(p, false)...)
		return codexText(id, "reasoning", texts, off, at)
	case "function_call", "local_shell_call", "custom_tool_call":
		in := codexCallInput(p)
		if p.Name == "" && p.Type == "local_shell_call" {
			p.Name = "shell"
		}
		return &ChatMessage{
			ID: chatID(id, "", off), Role: "assistant", Timestamp: stamp(at), Source: "transcript", Offset: off,
			Blocks: []ChatBlock{{Type: "tool-call", Name: p.Name, CallID: firstNonEmpty(p.CallID, p.ID), Input: in}},
		}
	case "function_call_output", "custom_tool_call_output":
		out := codexOutput(p.Output)
		code, hasCode, isErr := codexOutputStatus(p.Output, out)
		blk := ChatBlock{Type: "tool-result", CallID: firstNonEmpty(p.CallID, p.ID), Output: out, IsError: isErr}
		if hasCode {
			blk.exitCode = &code
		}
		return &ChatMessage{
			ID: chatID(id, "", off), Role: "tool", Timestamp: stamp(at), Source: "transcript", Offset: off,
			Blocks: []ChatBlock{blk},
		}
	default:
		return nil
	}
}

func codexUserMessage(id string, p *codexPayload, rawLine []byte, off, at int64) *ChatMessage {
	contentBlocks := codexUserContentBlocks(p.Content, rawLine, off)
	hasStructuredImg := false
	for _, b := range contentBlocks {
		if b.Type == "image-ref" {
			hasStructuredImg = true
			break
		}
	}
	var blocks []ChatBlock
	if t := strings.TrimSpace(p.Message); t != "" && !codexInjectedText(t) {
		if !hasStructuredImg {
			blocks = appendUserTextBlocks(blocks, t)
		} else {
			blocks = append(blocks, ChatBlock{Type: "text", Text: t})
		}
	}
	blocks = append(blocks, contentBlocks...)
	if len(blocks) == 0 {
		return nil
	}
	return &ChatMessage{ID: chatID(id, "", off), Role: "user", Blocks: blocks, Timestamp: stamp(at), Source: "transcript", Offset: off}
}

func codexUserContentBlocks(content []codexContentPiece, rawLine []byte, off int64) []ChatBlock {
	var blocks []ChatBlock
	var pendingPath, lineHash string
	hasStructuredImg := false
	for _, c := range content {
		if c.Type == "input_image" {
			hasStructuredImg = true
			break
		}
	}
	imgIdx := 0
	hashFn := func() string {
		if lineHash == "" {
			lineHash = chatLineHash(rawLine)
		}
		return lineHash
	}
	for _, c := range content {
		if c.Type == "input_image" {
			if blk, ok := codexDataImageBlock(c.ImageURL, pendingPath, off, imgIdx, "", hashFn); ok {
				blocks = append(blocks, blk)
			}
			pendingPath = ""
			imgIdx++
			continue
		}
		t := strings.TrimSpace(c.Text)
		if t == "" {
			continue
		}
		if m := codexImageTag.FindStringSubmatch(t); m != nil {
			pendingPath = strings.TrimSpace(m[2])
			continue
		}
		if !codexInjectedText(t) {
			if !hasStructuredImg {
				blocks = appendUserTextBlocks(blocks, t)
			} else {
				blocks = append(blocks, ChatBlock{Type: "text", Text: t})
			}
		}
	}
	return blocks
}

func codexDataImageBlock(imageURL, path string, off int64, idx int, scope string, hashFn func() string) (ChatBlock, bool) {
	u := strings.TrimSpace(imageURL)
	if strings.HasPrefix(u, "data:") {
		media := dataMedia(u)
		if _, b64, ok := strings.Cut(u, ";base64,"); ok && strings.TrimSpace(b64) != "" && isSupportedImageMedia(media) {
			return ChatBlock{
				Type: "image-ref", Path: path,
				Embedded: &ChatImageEmbed{MediaType: media, LineOffset: off, ImageIndex: idx, LineHash: hashFn(), Scope: scope},
			}, true
		}
	} else if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		return ChatBlock{Type: "image-ref", Path: path, URL: u}, true
	}
	if path != "" {
		return ChatBlock{Type: "image-ref", Path: path}, true
	}
	return ChatBlock{}, false
}

func codexTexts(p *codexPayload, user bool) []string {
	var out []string
	if t := strings.TrimSpace(p.Message); t != "" && !(user && codexInjectedText(t)) {
		out = append(out, t)
	}
	for _, c := range p.Content {
		t := strings.TrimSpace(c.Text)
		if t == "" || (user && codexInjectedText(t)) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func codexInjectedText(t string) bool {
	s := strings.TrimSpace(t)
	if hasAnyPrefix(s, []string{
		"<skill>", "<environment_context>", "# AGENTS.md instructions", "<user_instructions>", "<permissions instructions>",
		"<image name=", "</image>", "<turn_aborted>", "<subagent_notification>",
	}) {
		return true
	}
	return strings.HasPrefix(s, "<image ") && strings.HasSuffix(s, ">")
}

func codexText(id, role string, texts []string, off, at int64) *ChatMessage {
	if len(texts) == 0 {
		return nil
	}
	if role != "user" && role != "assistant" && role != "reasoning" && role != "system" && role != "tool" {
		role = "assistant"
	}
	blocks := make([]ChatBlock, 0, len(texts))
	for _, t := range texts {
		blocks = append(blocks, ChatBlock{Type: "text", Text: t})
	}
	return &ChatMessage{ID: chatID(id, "", off), Role: role, Blocks: blocks, Timestamp: stamp(at), Source: "transcript", Offset: off}
}

func codexCallInput(p *codexPayload) json.RawMessage {
	if p.Arguments != "" {
		if json.Valid([]byte(p.Arguments)) {
			return json.RawMessage(p.Arguments)
		}
		b, _ := json.Marshal(p.Arguments)
		return b
	}
	in := bytes.TrimSpace(p.Input)
	if len(in) > 0 && string(in) != "null" {
		return json.RawMessage(in)
	}
	act := bytes.TrimSpace(p.Action)
	if len(act) > 0 && string(act) != "null" {
		return json.RawMessage(act)
	}
	return nil
}

// codexOutputStatus 从 Codex 工具回执中解析结构化退出码与错误状态：
// 仅采信 JSON metadata.exit_code / exit_code / is_error 或 Output: 之前的官方元数据头，绝不把普通标准输出误当成功退出码。
func codexOutputStatus(raw json.RawMessage, text string) (exitCode int, hasCode bool, isErr bool) {
	type outMeta struct {
		ExitCode *int   `json:"exit_code"`
		IsError  bool   `json:"is_error"`
		Status   string `json:"status"`
		Metadata *struct {
			ExitCode *int `json:"exit_code"`
		} `json:"metadata"`
	}
	parseMeta := func(b []byte) (int, bool, bool, bool) {
		b = bytes.TrimSpace(b)
		if len(b) == 0 || b[0] != '{' {
			return 0, false, false, false
		}
		var m outMeta
		if json.Unmarshal(b, &m) != nil {
			return 0, false, false, false
		}
		if m.Metadata != nil && m.Metadata.ExitCode != nil {
			code := *m.Metadata.ExitCode
			return code, true, code != 0 || m.IsError, true
		}
		if m.ExitCode != nil {
			code := *m.ExitCode
			return code, true, code != 0 || m.IsError, true
		}
		if m.IsError || strings.EqualFold(m.Status, "failed") || strings.EqualFold(m.Status, "error") {
			return 0, false, true, true
		}
		return 0, false, false, false
	}
	if code, ok, errFlag, matched := parseMeta(raw); matched {
		return code, ok, errFlag
	}
	if code, ok, errFlag, matched := parseMeta([]byte(text)); matched {
		return code, ok, errFlag
	}
	// 解析 Codex exec_command 纯文本元数据头（位于 Output: 之前），防止命令正文伪造退出码。
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "apply_patch verification failed") || strings.HasPrefix(trimmed, "Failed to apply patch") {
		return 0, false, true
	}
	for _, line := range strings.Split(text, "\n") {
		l := strings.TrimSpace(line)
		if l == "Output:" {
			break
		}
		low := strings.ToLower(l)
		var numStr string
		switch {
		case strings.HasPrefix(low, "process exited with code "):
			numStr = strings.TrimSpace(l[len("process exited with code "):])
		case strings.HasPrefix(low, "exit code:"):
			numStr = strings.TrimSpace(l[len("exit code:"):])
		default:
			continue
		}
		if fields := strings.Fields(numStr); len(fields) > 0 {
			if n, err := strconv.Atoi(fields[0]); err == nil {
				return n, true, n != 0
			}
		}
	}
	return 0, false, false
}

func codexItemLine(p *codexPayload, rawLine []byte, off, at int64) *ChatMessage {
	it := p.Item
	id := firstNonEmpty(it.ID, p.ID)
	if it.Type == "UserMessage" {
		var blocks []ChatBlock
		imgIdx := 0
		var lineHash string
		ensureLineHash := func() string {
			if lineHash == "" {
				lineHash = chatLineHash(rawLine)
			}
			return lineHash
		}
		hasStructuredImg := false
		for _, c := range it.Content {
			if c.Type == "local_image" || c.Type == "image" {
				hasStructuredImg = true
				break
			}
		}
		for _, c := range it.Content {
			switch c.Type {
			case "local_image":
				if p := strings.TrimSpace(c.Path); p != "" {
					blocks = append(blocks, ChatBlock{Type: "image-ref", Path: p})
				}
			case "image":
				idx := imgIdx
				imgIdx++
				if blk, ok := codexDataImageBlock(c.ImageURL, strings.TrimSpace(c.Path), off, idx, ChatImageScopeCodexItem, ensureLineHash); ok {
					blocks = append(blocks, blk)
				}
			default:
				if t := strings.TrimSpace(c.Text); t != "" && !codexInjectedText(t) {
					if !hasStructuredImg {
						blocks = appendUserTextBlocks(blocks, t)
					} else {
						blocks = append(blocks, ChatBlock{Type: "text", Text: t})
					}
				}
			}
		}
		if t := strings.TrimSpace(it.Text); t != "" && !codexInjectedText(t) {
			if !hasStructuredImg {
				blocks = appendUserTextBlocks(blocks, t)
			} else {
				blocks = append(blocks, ChatBlock{Type: "text", Text: t})
			}
		}
		if len(blocks) == 0 {
			return nil
		}
		return &ChatMessage{ID: chatID(id, "", off), Role: "user", Blocks: blocks, Timestamp: stamp(at), Source: "transcript", Offset: off}
	}
	var texts []string
	for _, c := range it.Content {
		if t := strings.TrimSpace(c.Text); t != "" {
			texts = append(texts, t)
		}
	}
	if t := strings.TrimSpace(it.Text); t != "" {
		texts = append(texts, t)
	}
	switch it.Type {
	case "AgentMessage", "Plan":
		return codexText(id, "assistant", texts, off, at)
	case "Reasoning":
		return codexText(id, "reasoning", texts, off, at)
	case "CommandExecution":
		b, _ := json.Marshal(map[string]any{"command": it.Command})
		blocks := []ChatBlock{{Type: "tool-call", Name: "shell", CallID: id, Input: b}}
		isErr := (it.ExitCode != nil && *it.ExitCode != 0) || strings.EqualFold(it.Status, "failed") || strings.EqualFold(it.Status, "declined")
		if it.AggregatedOutput != "" || it.ExitCode != nil || isErr {
			blk := ChatBlock{Type: "tool-result", CallID: id, Output: it.AggregatedOutput, IsError: isErr}
			if it.ExitCode != nil {
				c := *it.ExitCode
				blk.exitCode = &c
			}
			blocks = append(blocks, blk)
		}
		return &ChatMessage{ID: chatID(id, "", off), Role: "assistant", Blocks: blocks, Timestamp: stamp(at), Source: "transcript", Offset: off}
	default:
		if len(texts) == 0 {
			return nil
		}
		return codexText(id, "assistant", texts, off, at)
	}
}

type codexPagedRespImages struct {
	offset int64
	blocks []ChatBlock
}

// extractCodexResponseUserImages 提取 Codex response_item(message, role=user) 中的内嵌图片定位，
// 供 paginated 模式挂接到紧邻其后的 item_completed(UserMessage) 上，避免漏图或重复气泡。
func extractCodexResponseUserImages(raw []byte, off int64) (codexPagedRespImages, bool) {
	if !bytes.Contains(raw, []byte(`"input_image"`)) {
		return codexPagedRespImages{}, false
	}
	rawLine := bytes.TrimRight(raw, "\r\n")
	trimmed := bytes.TrimSpace(rawLine)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return codexPagedRespImages{}, false
	}
	var r struct {
		Type    string       `json:"type"`
		Payload codexPayload `json:"payload"`
	}
	if json.Unmarshal(trimmed, &r) != nil || r.Type != "response_item" || r.Payload.Type != "message" || r.Payload.Role != "user" {
		return codexPagedRespImages{}, false
	}
	var imgs []ChatBlock
	for _, b := range codexUserContentBlocks(r.Payload.Content, rawLine, off) {
		if b.Type == "image-ref" && b.Embedded != nil {
			imgs = append(imgs, b)
		}
	}
	if len(imgs) == 0 {
		return codexPagedRespImages{}, false
	}
	return codexPagedRespImages{offset: off, blocks: imgs}, true
}

func hasUnembeddedLocalImage(m *ChatMessage) bool {
	if m == nil || m.Role != "user" {
		return false
	}
	for _, b := range m.Blocks {
		if b.Type == "image-ref" && b.Embedded == nil && b.Path != "" {
			return true
		}
	}
	return false
}

func attachCodexPagedImages(m *ChatMessage, embeds []ChatBlock) {
	if m == nil || m.Role != "user" || len(embeds) == 0 {
		return
	}
	used := make([]bool, len(embeds))
	for i := range m.Blocks {
		b := &m.Blocks[i]
		if b.Type != "image-ref" || b.Embedded != nil || b.Path == "" {
			continue
		}
		for j, e := range embeds {
			if !used[j] && e.Path != "" && e.Path == b.Path {
				b.Embedded = e.Embedded
				used[j] = true
				break
			}
		}
	}
	for i := range m.Blocks {
		b := &m.Blocks[i]
		if b.Type != "image-ref" || b.Embedded != nil {
			continue
		}
		for j, e := range embeds {
			if !used[j] {
				b.Embedded = e.Embedded
				if b.Path == "" {
					b.Path = e.Path
				}
				used[j] = true
				break
			}
		}
	}
}

func attachCodexPagedForward(r io.ReaderAt, m *ChatMessage, lastResp *[]ChatBlock) {
	if m == nil {
		return
	}
	if hasUnembeddedLocalImage(m) {
		if len(*lastResp) > 0 {
			attachCodexPagedImages(m, *lastResp)
			*lastResp = nil
			return
		}
		if probed := probeCodexPagedResponseImages(r, m.Offset, -1); len(probed) > 0 {
			attachCodexPagedImages(m, probed)
		}
		return
	}
	if m.Role == "user" || m.Role == "assistant" {
		*lastResp = nil
	}
}

func resolveCodexPagedPageImages(r io.ReaderAt, msgs []ChatMessage, resps []codexPagedRespImages) {
	for i := range msgs {
		if !hasUnembeddedLocalImage(&msgs[i]) {
			continue
		}
		var floorOff int64 = -1
		for k := i - 1; k >= 0; k-- {
			if msgs[k].Role == "user" || msgs[k].Role == "assistant" {
				floorOff = msgs[k].Offset
				break
			}
		}
		var best *codexPagedRespImages
		for j := range resps {
			cand := &resps[j]
			if cand.offset < msgs[i].Offset && cand.offset > floorOff {
				if best == nil || cand.offset > best.offset {
					best = cand
				}
			}
		}
		if best != nil {
			attachCodexPagedImages(&msgs[i], best.blocks)
			continue
		}
		// 仅页首无前序消息时向前回探被翻页切开的 response_item；页内区间已在整页扫描中覆盖，避免跨轮错挂。
		if floorOff < 0 {
			if probed := probeCodexPagedResponseImages(r, msgs[i].Offset, floorOff); len(probed) > 0 {
				attachCodexPagedImages(&msgs[i], probed)
			}
		}
	}
}

// isCodexPagedTurnBoundary 通过轻量化外层 JSON 识别前序轮次边界，避免裸子串误断或漏断。
func isCodexPagedTurnBoundary(raw []byte) bool {
	if !bytes.Contains(raw, []byte(`"event_msg"`)) {
		return false
	}
	var ev struct {
		Type    string `json:"type"`
		Payload struct {
			Type string `json:"type"`
			Item struct {
				Type string `json:"type"`
			} `json:"item"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &ev) != nil || ev.Type != "event_msg" {
		return false
	}
	switch ev.Payload.Type {
	case "user_message", "agent_message":
		return true
	case "item_completed":
		switch ev.Payload.Item.Type {
		case "UserMessage", "AgentMessage", "Plan", "CommandExecution":
			return true
		}
	}
	return false
}

type limitedReaderAt struct {
	r   io.ReaderAt
	rem int64
}

func (l *limitedReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if l.rem <= 0 {
		return 0, io.EOF
	}
	l.rem -= int64(len(p))
	return l.r.ReadAt(p, off)
}

// probeCodexPagedResponseImages 复用 readBackward 在 beforeOffset 之前向前回看最多 8 行（上限 16MB），
// 补回被翻页页首或增量 since 切开的前序 response_item 内嵌图片定位；floorOff >= 0 时绝不越界。
func probeCodexPagedResponseImages(r io.ReaderAt, beforeOffset, floorOff int64) []ChatBlock {
	if r == nil || beforeOffset <= 0 {
		return nil
	}
	const maxProbeLines = 8
	const maxProbeBytes = 16 << 20
	var found []ChatBlock
	scanned := 0
	stop := &ChatMessage{}
	_, _, _ = readBackward(&limitedReaderAt{r: r, rem: maxProbeBytes}, beforeOffset, 0, func(raw []byte, off int64) *ChatMessage {
		if floorOff >= 0 && off <= floorOff {
			return stop
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		scanned++
		if resp, ok := extractCodexResponseUserImages(raw, off); ok {
			found = resp.blocks
			return stop
		}
		if scanned >= maxProbeLines || isCodexPagedTurnBoundary(raw) {
			return stop
		}
		return nil
	})
	return found
}

func decodeGrokLine(raw []byte, off int64, gt *grokTimes, last *int64, keys *[]grokKey) *ChatMessage {
	rawLine := bytes.TrimRight(raw, "\r\n")
	var r grokRecord
	if json.Unmarshal(rawLine, &r) != nil || r.Type == "" {
		return nil
	}
	at := int64(0)
	if k, ok := grokKeyOf(r); ok && gt != nil {
		at = gt.atKey(k)
		if keys != nil {
			*keys = append(*keys, k)
		}
	}
	if at == 0 && last != nil {
		at = *last
	} else if at != 0 && last != nil {
		*last = at
	}
	var blocks []ChatBlock
	role := ""
	switch r.Type {
	case "user":
		// grok 把工具结果里的截图以用户身份另发一条（"[Image extracted from tool result above]"），不是用户说的
		if r.Synthetic != "" {
			return nil
		}
		rawText, embedImgs := decodeGrokUserContent(r.Content, rawLine, off)
		diskPaths := extractImageFilePaths(rawText)
		blocks = mergeGrokUserImages(embedImgs, diskPaths)
		if text := grokUserText(rawText); text != "" {
			blocks = append(blocks, ChatBlock{Type: "text", Text: text})
		}
		if len(blocks) == 0 {
			return nil
		}
		role = "user"
	case "assistant":
		role = "assistant"
		if t := strings.TrimSpace(textOf(r.Content)); t != "" {
			blocks = append(blocks, ChatBlock{Type: "text", Text: t})
		}
		for _, c := range r.ToolCalls {
			blocks = append(blocks, ChatBlock{Type: "tool-call", Name: c.Name, CallID: c.ID, Input: grokInput(c.Arguments)})
		}
	case "tool_result":
		out := textOf(r.Content)
		if strings.TrimSpace(out) == "" {
			return nil
		}
		role = "tool"
		blocks = []ChatBlock{{Type: "tool-result", Output: out, CallID: r.ToolCallID}}
	case "reasoning":
		var parts []string
		for _, s := range r.Summary {
			if t := strings.TrimSpace(s.Text); t != "" {
				parts = append(parts, t)
			}
		}
		if len(parts) == 0 {
			return nil
		}
		role = "reasoning"
		blocks = []ChatBlock{{Type: "text", Text: strings.Join(parts, "\n")}}
	case "backend_tool_call":
		if r.Kind.ToolType == "" && r.Kind.Action.Query == "" {
			return nil
		}
		role = "assistant"
		blocks = []ChatBlock{{Type: "tool-call", Name: r.Kind.ToolType, Input: grokInput(r.Kind.Action.Query)}}
	default:
		return nil
	}
	if len(blocks) == 0 {
		return nil
	}
	for i := range blocks {
		blocks[i] = sanitizeBlock(blocks[i])
	}
	return &ChatMessage{ID: "line-" + strconv.FormatInt(off, 10), Role: role, Blocks: blocks, Timestamp: stamp(at), Source: "transcript", Offset: off}
}

func decodeGrokUserContent(raw json.RawMessage, rawLine []byte, off int64) (string, []ChatBlock) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", nil
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s, nil
		}
		return "", nil
	}
	if raw[0] != '[' {
		return textOf(raw), nil
	}
	var items []grokImage
	if json.Unmarshal(raw, &items) != nil {
		return textOf(raw), nil
	}
	var texts []string
	var imgs []ChatBlock
	imgIdx := 0
	var lineHash string
	ensureLineHash := func() string {
		if lineHash == "" {
			lineHash = chatLineHash(rawLine)
		}
		return lineHash
	}
	for _, it := range items {
		switch it.Type {
		case "text":
			if it.Text != "" {
				texts = append(texts, it.Text)
			}
		case "image":
			idx := imgIdx
			imgIdx++
			if blk, ok := codexDataImageBlock(it.URL, "", off, idx, ChatImageScopeGrokUser, ensureLineHash); ok {
				imgs = append(imgs, blk)
			}
		}
	}
	return strings.Join(texts, "\n"), imgs
}

// mergeGrokUserImages 合并同行的内嵌图片与 <image_files> 磁盘路径，避免单张粘贴图在气泡中双显。
func mergeGrokUserImages(embeds []ChatBlock, diskPaths []string) []ChatBlock {
	if len(embeds) == 0 && len(diskPaths) == 0 {
		return nil
	}
	out := make([]ChatBlock, 0, max(len(embeds), len(diskPaths)))
	for i, b := range embeds {
		if i < len(diskPaths) && b.Path == "" {
			b.Path = diskPaths[i]
		}
		out = append(out, b)
	}
	for i := len(embeds); i < len(diskPaths); i++ {
		out = append(out, ChatBlock{Type: "image-ref", Path: diskPaths[i]})
	}
	return out
}

func grokUserText(s string) string {
	var parts []string
	for _, m := range grokQuery.FindAllStringSubmatch(s, -1) {
		if t := strings.TrimSpace(m[1]); t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	t := stripImageFilesBlock(s)
	if t == "" || strings.Contains(t, "<") {
		return ""
	}
	return t
}

func grokInput(args string) json.RawMessage {
	trim := strings.TrimSpace(args)
	if trim != "" && json.Valid([]byte(trim)) && (trim[0] == '{' || trim[0] == '[') {
		return json.RawMessage(trim)
	}
	b, _ := json.Marshal(map[string]string{"text": args})
	return b
}

func sanitizeBlock(b ChatBlock) ChatBlock {
	switch b.Type {
	case "text", "reasoning":
		b.Text = cutRunes(b.Text, chatTextCap)
	case "tool-result":
		if utf8.RuneCountInString(b.Output) > chatBlockCap {
			b.Output = cutRunes(b.Output, chatBlockCap) + "\n… (truncated)"
		}
	case "tool-call":
		b.Input = sanitizeInput(b.Input)
	}
	return b
}

func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func sanitizeInput(raw json.RawMessage) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		b, _ := json.Marshal(cutRunes(string(raw), chatBlockCap))
		return b
	}
	budget := chatBlockCap
	if inputWithin(v, 0, &budget) {
		return raw
	}
	budget = chatBlockCap
	b, err := json.Marshal(shrinkValue(v, 0, &budget))
	if err != nil {
		return raw
	}
	return b
}

func inputWithin(v any, depth int, budget *int) bool {
	if depth > chatDepth {
		return false
	}
	switch t := v.(type) {
	case map[string]any:
		if len(t) > chatFanout {
			return false
		}
		for _, e := range t {
			if !inputWithin(e, depth+1, budget) {
				return false
			}
		}
	case []any:
		if len(t) > chatFanout {
			return false
		}
		for _, e := range t {
			if !inputWithin(e, depth+1, budget) {
				return false
			}
		}
	case string:
		n := utf8.RuneCountInString(t)
		if n > *budget {
			return false
		}
		*budget -= n
	}
	return true
}

func shrinkValue(v any, depth int, budget *int) any {
	if depth > chatDepth {
		return "…"
	}
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) > chatFanout {
			keys = keys[:chatFanout]
		}
		m := map[string]any{}
		for _, k := range keys {
			m[k] = shrinkValue(t[k], depth+1, budget)
		}
		return m
	case []any:
		if len(t) > chatFanout {
			t = t[:chatFanout]
		}
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = shrinkValue(e, depth+1, budget)
		}
		return out
	case string:
		n := utf8.RuneCountInString(t)
		if n > *budget {
			t = cutRunes(t, max(*budget, 0))
			n = utf8.RuneCountInString(t)
		}
		*budget -= n
		return t
	default:
		return v
	}
}
