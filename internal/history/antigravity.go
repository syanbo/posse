package history

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"posse/internal/agent"
)

// AntigravityBase 是 agy 的数据目录。
func AntigravityBase(home string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

func AntigravityTranscriptPath(home, id string) string {
	return filepath.Join(AntigravityBase(home), "brain", id, ".system_generated", "logs", "transcript.jsonl")
}

var antigravityUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// AntigravityOpenSession 从 agy 进程打开着的文件认出它正在用的会话：agy 运行期间一直持有
// presence/<UUID>.lock。认不出或同时持有几个时返回空，不猜。
func AntigravityOpenSession(home string, files []string) string {
	dir := filepath.Join(AntigravityBase(home), "presence")
	// 内核给的是解开符号链接后的路径
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		resolved = dir
	}
	id := ""
	for _, f := range files {
		if d := filepath.Dir(f); d != dir && d != resolved || filepath.Ext(f) != ".lock" {
			continue
		}
		name := strings.TrimSuffix(filepath.Base(f), ".lock")
		if !antigravityUUID.MatchString(name) || id != "" && id != name {
			return ""
		}
		id = name
	}
	return id
}

// AntigravityTitle 返回 agy 给会话起的标题：优先读单会话独立的 annotations/<UUID>.pbtxt
// （多进程共用 conversation_summaries.db 时旧进程可能回写旧摘要），没有时再读摘要库。
func AntigravityTitle(home, id string) string {
	base := AntigravityBase(home)
	if title := antigravityAnnotationTitle(base, id); title != "" {
		return title
	}
	db := openAntigravitySummaries(base)
	if db == nil {
		return ""
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	var title string
	if db.QueryRowContext(ctx, `SELECT title FROM conversation_summaries WHERE conversation_id = ?`, id).Scan(&title) != nil {
		return ""
	}
	return strings.TrimSpace(title)
}

func antigravityAnnotationTitle(base, id string) string {
	if !antigravityUUID.MatchString(id) {
		return ""
	}
	f, err := os.Open(filepath.Join(base, "annotations", id+".pbtxt"))
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(prototextStringField(b, "title"))
}

// prototextStringField 从 protobuf text format 顶层提取指定字符串字段（跳过嵌套块与其他字段）。
func prototextStringField(src []byte, name string) string {
	depth := 0
	for i := 0; i < len(src); {
		i = skipPrototextSpace(src, i)
		if i >= len(src) {
			break
		}
		switch src[i] {
		case '{', '<':
			depth++
			i++
		case '}', '>':
			if depth > 0 {
				depth--
			}
			i++
		case '"', '\'':
			_, next, ok := parsePrototextString(src, i)
			if !ok {
				return ""
			}
			i = next
		default:
			if depth == 0 && isPrototextIdentStart(src[i]) {
				start := i
				for i < len(src) && isPrototextIdent(src[i]) {
					i++
				}
				key := string(src[start:i])
				i = skipPrototextSpace(src, i)
				if i < len(src) && src[i] == ':' {
					i = skipPrototextSpace(src, i+1)
					if key == name && i < len(src) && (src[i] == '"' || src[i] == '\'') {
						val, _, ok := parsePrototextString(src, i)
						if ok {
							return val
						}
						return ""
					}
				}
				continue
			}
			i++
		}
	}
	return ""
}

func skipPrototextSpace(src []byte, i int) int {
	for i < len(src) {
		switch src[i] {
		case ' ', '\t', '\r', '\n', ',', ';':
			i++
		case '#':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		default:
			return i
		}
	}
	return i
}

func isPrototextIdentStart(b byte) bool {
	return b == '_' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

func isPrototextIdent(b byte) bool {
	return isPrototextIdentStart(b) || '0' <= b && b <= '9'
}

// parsePrototextString 解析一个或多个相邻的 protobuf text format 字符串字面量。
func parsePrototextString(src []byte, i int) (string, int, bool) {
	var out []byte
	parsed := false
	for {
		i = skipPrototextSpace(src, i)
		if i >= len(src) || src[i] != '"' && src[i] != '\'' {
			return string(out), i, parsed
		}
		quote := src[i]
		i++
		closed := false
		for i < len(src) {
			b := src[i]
			i++
			if b == quote {
				closed = true
				break
			}
			if b == '\n' || b == '\r' {
				return "", i, false
			}
			if b != '\\' {
				out = append(out, b)
				continue
			}
			if i >= len(src) {
				return "", i, false
			}
			esc := src[i]
			i++
			switch esc {
			case 'a':
				out = append(out, '\a')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'v':
				out = append(out, '\v')
			case '\\', '\'', '"', '?':
				out = append(out, esc)
			case '0', '1', '2', '3', '4', '5', '6', '7':
				v := esc - '0'
				for n := 0; n < 2 && i < len(src) && '0' <= src[i] && src[i] <= '7'; n++ {
					v = v*8 + (src[i] - '0')
					i++
				}
				out = append(out, v)
			case 'x', 'X':
				v, n := parseHexDigits(src, i, 2)
				if n == 0 {
					return "", i, false
				}
				i += n
				out = append(out, byte(v))
			case 'u', 'U':
				want := 4
				if esc == 'U' {
					want = 8
				}
				v, n := parseHexDigits(src, i, want)
				if n != want {
					return "", i, false
				}
				i += n
				r := rune(v)
				if esc == 'u' && utf16.IsSurrogate(r) && i+6 <= len(src) && src[i] == '\\' && src[i+1] == 'u' {
					if low, ln := parseHexDigits(src, i+2, 4); ln == 4 {
						r = utf16.DecodeRune(r, rune(low))
						i += 6
					}
				}
				out = utf8.AppendRune(out, r)
			default:
				return "", i, false
			}
		}
		if !closed {
			return "", i, false
		}
		parsed = true
	}
}

func parseHexDigits(src []byte, i, limit int) (uint32, int) {
	var v uint32
	n := 0
	for n < limit && i+n < len(src) {
		c := src[i+n]
		var d uint32
		switch {
		case '0' <= c && c <= '9':
			d = uint32(c - '0')
		case 'a' <= c && c <= 'f':
			d = uint32(c-'a') + 10
		case 'A' <= c && c <= 'F':
			d = uint32(c-'A') + 10
		default:
			return v, n
		}
		v = v*16 + d
		n++
	}
	return v, n
}

func openAntigravitySummaries(base string) *sql.DB {
	path := filepath.Join(base, "conversation_summaries.db")
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	u := url.URL{Scheme: "file", Path: path}
	u.RawQuery = "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(100)&_pragma=temp_store(2)"
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil
	}
	return db
}

// 元数据缓存是 CLI 的摘要快照，原生 SQLite 里还有 protobuf；只读缓存，不改写原生存储。
type antigravityMetadata struct {
	Conversations map[string]struct {
		Internal bool `json:"is_internal"`
		Summary  struct {
			ID                   string
			Title                string
			WorkspaceURIs        []string
			UpdatedAt            string
			Internal             bool
			ParentConversationID string
		} `json:"summary"`
	} `json:"conversations"`
}

type antigravityRecord struct {
	Step        int    `json:"step_index"`
	Type        string `json:"type"`
	Source      string `json:"source"`
	Status      string `json:"status"`
	Created     string `json:"created_at"`
	Content     string `json:"content"`
	Thinking    string `json:"thinking"`
	Model       string `json:"model"`
	InputTokens int    `json:"input_tokens"`
	CacheTokens int    `json:"cache_read_tokens"`
	ToolCalls   []struct {
		Name string                     `json:"name"`
		Args map[string]json.RawMessage `json:"args"`
	} `json:"tool_calls"`
	Media []struct {
		URI  string `json:"uri"`
		MIME string `json:"mime_type"`
	} `json:"media"`
	Truncated []string `json:"truncated_fields"`
}

type antigravityParser struct {
	id        string
	full      *antigravityFull
	metaCache *antigravityMetaCache
}

// antigravityMetaCache 在单轮索引里复用共享的 conversation_metadata.json，避免每个会话重复读盘和解析。
type antigravityMetaCache struct {
	path   string
	loaded bool
	data   antigravityMetadata
	err    error
}

func (c *antigravityMetaCache) load(path string) (*antigravityMetadata, error) {
	if !c.loaded || c.path != path {
		c.path, c.loaded = path, true
		b, err := os.ReadFile(path)
		if err != nil {
			c.err = err
			return nil, err
		}
		c.data = antigravityMetadata{}
		c.err = json.Unmarshal(b, &c.data)
	}
	if c.err != nil {
		return nil, c.err
	}
	return &c.data, nil
}

var antigravityTypes = quoted("USER_INPUT", "PLANNER_RESPONSE", "GENERIC", "SYSTEM_MESSAGE")
var antigravityRequest = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
var antigravityMetadataTags = regexp.MustCompile(`(?s)<(?:ADDITIONAL_METADATA|USER_SETTINGS_CHANGE)>.*?</(?:ADDITIONAL_METADATA|USER_SETTINGS_CHANGE)>`)

func (antigravityParser) wants(raw []byte, _ *fileState) bool {
	return hasFieldValue(raw, typeKey, antigravityTypes)
}

func antigravityUserText(content string) string {
	if matches := antigravityRequest.FindAllStringSubmatch(content, -1); len(matches) > 0 {
		var parts []string
		for _, m := range matches {
			parts = append(parts, m[1])
		}
		return strings.TrimSpace(strings.Join(parts, "\n"))
	}
	return strings.TrimSpace(antigravityMetadataTags.ReplaceAllString(content, ""))
}

// args 的值是 JSON 编码后的字符串（数字、对象也如此），需要再解一层。
func antigravityArgs(args map[string]json.RawMessage) json.RawMessage {
	out := make(map[string]json.RawMessage, len(args))
	for k, v := range args {
		var s string
		if json.Unmarshal(v, &s) == nil && json.Valid([]byte(s)) {
			v = json.RawMessage(s)
		}
		out[k] = v
	}
	b, _ := json.Marshal(out)
	return b
}

func (p antigravityParser) line(raw []byte, st *fileState) []Message {
	var r antigravityRecord
	if json.Unmarshal(raw, &r) != nil || !p.wants(raw, st) {
		return nil
	}
	if p.full != nil && len(r.Truncated) > 0 {
		raw = p.full.line(raw)
		json.Unmarshal(raw, &r)
	}
	if p.id != "" {
		st.SessionID = p.id
	}
	at := parseTime(r.Created)
	touch(st, at)
	if r.Model != "" {
		st.Model = r.Model
	}
	var out []Message
	switch r.Type {
	case "USER_INPUT":
		if r.Source != "" && r.Source != "USER_EXPLICIT" {
			return nil
		}
		if text := userText(st, antigravityUserText(r.Content)); text != "" {
			out = append(out, msg("user", text, at))
		}
	case "PLANNER_RESPONSE":
		out = append(out, thinkMsg(r.Thinking, at)...)
		if text := strings.TrimSpace(r.Content); text != "" {
			out = append(out, msg("assistant", text, at))
		}
		for _, call := range r.ToolCalls {
			out = append(out, msg("tool", toolCall(call.Name, antigravityArgs(call.Args)), at))
		}
	case "GENERIC":
		if text := clip(r.Content, toolClip); text != "" {
			out = append(out, msg("tool", text, at))
		}
	}
	return out
}

func (p antigravityParser) meta(path string, st *fileState) error {
	base := filepath.Dir(filepath.Dir(path))
	annTitle := antigravityAnnotationTitle(base, p.id)
	var data *antigravityMetadata
	var err error
	if p.metaCache != nil {
		data, err = p.metaCache.load(path)
	} else {
		var b []byte
		b, err = os.ReadFile(path)
		if err == nil {
			var parsed antigravityMetadata
			if err = json.Unmarshal(b, &parsed); err == nil {
				data = &parsed
			}
		}
	}
	if err != nil {
		if annTitle != "" && errors.Is(err, os.ErrNotExist) {
			st.SessionID = p.id
			st.Title, st.TitleManual = annTitle, true
			return nil
		}
		return err
	}
	st.SessionID = p.id
	if m, ok := data.Conversations[p.id]; ok {
		if m.Internal || m.Summary.Internal || (m.Summary.ID != "" && m.Summary.ID != p.id) {
			st.Skip = true
			return nil
		}
		if m.Summary.ParentConversationID != "" && m.Summary.ParentConversationID != p.id {
			st.Parent = m.Summary.ParentConversationID
		}
		if annTitle != "" {
			st.Title, st.TitleManual = annTitle, true
		} else if !st.TitleManual {
			st.Title = m.Summary.Title
		}
		st.Cwd = ""
		for _, uri := range m.Summary.WorkspaceURIs {
			dir := antigravityFileURI(uri)
			if dir != "" && !agent.IsAntigravityHookDir(dir) {
				st.Cwd = dir
				break
			}
		}
		touch(st, parseTime(m.Summary.UpdatedAt))
	} else if annTitle != "" {
		st.Title, st.TitleManual = annTitle, true
	}
	return nil
}

// antigravityFileURI 解析 agy 产出的本地路径：兼容旧版 file:// URI 与新版裸绝对路径，拒绝远端 URL 与相对路径。
func antigravityFileURI(uri string) string {
	if uri == "" || strings.ContainsRune(uri, 0) {
		return ""
	}
	if filepath.IsAbs(uri) && !strings.HasPrefix(uri, "//") {
		return filepath.Clean(uri)
	}
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") || !filepath.IsAbs(u.Path) || strings.HasPrefix(u.Path, "//") || strings.ContainsRune(u.Path, 0) {
		return ""
	}
	return filepath.Clean(u.Path)
}

// AntigravityBrainDir 核对 transcript 的固定层级，避免把任意父目录当成会话目录。
func AntigravityBrainDir(path string) string {
	if filepath.Base(path) != "transcript.jsonl" || filepath.Base(filepath.Dir(path)) != "logs" || filepath.Base(filepath.Dir(filepath.Dir(path))) != ".system_generated" {
		return ""
	}
	dir := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	if filepath.Base(filepath.Dir(dir)) != "brain" {
		return ""
	}
	return dir
}

// 完整日志只在遇到截断字段时打开。跨轮复用并从上次扫描位增量续扫，避免 350ms 轮询反复扫描全文。
type antigravityFull struct {
	path    string
	fi      os.FileInfo
	scanned int64
	offsets map[int][2]int64
}

func (f *antigravityFull) line(raw []byte) []byte {
	var rec antigravityRecord
	if f == nil || json.Unmarshal(raw, &rec) != nil || len(rec.Truncated) == 0 {
		return raw
	}
	path := filepath.Join(filepath.Dir(f.path), "transcript_full.jsonl")
	file, err := os.Open(path)
	if err != nil {
		return raw
	}
	defer file.Close()
	fi, err := file.Stat()
	if err != nil {
		return raw
	}
	// 文件更换或变短时重置索引；增长时仅从上次已扫完整行位置增量续扫。
	if f.offsets == nil || f.fi == nil || !os.SameFile(f.fi, fi) || fi.Size() < f.scanned {
		f.offsets = map[int][2]int64{}
		f.scanned = 0
		f.fi = fi
	}
	if fi.Size() > f.scanned {
		base := f.scanned
		if _, err := file.Seek(base, io.SeekStart); err == nil {
			n, _, _ := scanLines(file, func(line []byte, end int64) {
				var h struct {
					Step int `json:"step_index"`
				}
				if json.Unmarshal(line, &h) == nil {
					f.offsets[h.Step] = [2]int64{base + end - int64(len(line)), int64(len(line))}
				}
			})
			f.scanned = base + n
			f.fi = fi
		}
	}
	span, ok := f.offsets[rec.Step]
	if !ok || span[1] > maxLine {
		return raw
	}
	b := make([]byte, span[1])
	if _, err = file.ReadAt(b, span[0]); err != nil {
		return raw
	}
	var full antigravityRecord
	if json.Unmarshal(b, &full) != nil || full.Step != rec.Step || full.Type != rec.Type || full.Created != rec.Created {
		return raw
	}
	return b
}

// antigravityStepIndex 从 Antigravity transcript 行中提取合法的非负 step_index。
func antigravityStepIndex(raw []byte) (int, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return 0, false
	}
	var h struct {
		Step *int `json:"step_index"`
	}
	if json.Unmarshal(raw, &h) != nil || h.Step == nil || *h.Step < 0 {
		return 0, false
	}
	return *h.Step, true
}

// antigravityStepFromID 从消息 ID（antigravity-<step>）还原 step_index。
func antigravityStepFromID(id string) (int, bool) {
	rest, ok := strings.CutPrefix(id, "antigravity-")
	if !ok || rest == "" {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func decodeAntigravityLine(raw []byte, off int64) *ChatMessage {
	var r antigravityRecord
	if json.Unmarshal(raw, &r) != nil {
		return nil
	}
	var blocks []ChatBlock
	role := "assistant"
	switch r.Type {
	case "USER_INPUT":
		if r.Source != "" && r.Source != "USER_EXPLICIT" {
			return nil
		}
		role = "user"
		if text := antigravityUserText(r.Content); text != "" {
			blocks = appendUserTextBlocks(blocks, text)
		}
	case "PLANNER_RESPONSE":
		if text := strings.TrimSpace(r.Thinking); text != "" {
			blocks = append(blocks, ChatBlock{Type: "reasoning", Text: text})
		}
		if text := strings.TrimSpace(r.Content); text != "" {
			blocks = append(blocks, ChatBlock{Type: "text", Text: text})
		}
		for _, call := range r.ToolCalls {
			blocks = append(blocks, ChatBlock{Type: "tool-call", Name: call.Name, Input: antigravityArgs(call.Args)})
		}
	case "GENERIC":
		role = "tool"
		if r.Content != "" {
			blocks = append(blocks, ChatBlock{Type: "tool-result", Output: r.Content, IsError: r.Status == "ERROR"})
		}
	case "SYSTEM_MESSAGE":
		// Antigravity 后台任务完成唤醒以 SYSTEM_MESSAGE(source=SYSTEM) 落盘；
		// 解析为 tool-result，既可抵消 HasPendingBackgroundTask 挂起态，又可切分唤醒前过渡语。
		if r.Source == "SYSTEM" && strings.Contains(r.Content, "finished with result:") {
			role = "tool"
			blocks = append(blocks, ChatBlock{Type: "tool-result", Output: r.Content})
		} else {
			return nil
		}
	default:
		return nil
	}
	for _, m := range r.Media {
		if strings.HasPrefix(m.MIME, "image/") {
			if path := antigravityFileURI(m.URI); path != "" && !hasImageRefPath(blocks, path) {
				blocks = append(blocks, ChatBlock{Type: "image-ref", Path: path})
			}
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	if role == "assistant" && onlyReasoning(blocks) {
		role = "reasoning"
	}
	return &ChatMessage{ID: "antigravity-" + strconv.Itoa(r.Step), Role: role, Blocks: blocks, Timestamp: stamp(parseTime(r.Created)), Source: "antigravity", Offset: off}
}

func onlyReasoning(blocks []ChatBlock) bool {
	for _, b := range blocks {
		if b.Type != "reasoning" {
			return false
		}
	}
	return true
}

func antigravityContext(line []byte) (Context, bool) {
	bd, ok := antigravityContextBreakdown(line)
	return bd.Context, ok
}

func antigravityContextBreakdown(line []byte) (ContextBreakdown, bool) {
	var r antigravityRecord
	if json.Unmarshal(line, &r) != nil || r.Type != "PLANNER_RESPONSE" {
		return ContextBreakdown{}, false
	}
	newIn := max(0, r.InputTokens)
	cached := max(0, r.CacheTokens)
	used := newIn + cached
	// CLI 不落盘模型窗口大小，保留用量与缓存/新增拆分，界面不推测百分比。
	return ContextBreakdown{
		Context:     Context{Used: used},
		CachedInput: cached,
		NewInput:    newIn,
	}, used > 0
}

func (s *ImageScanner) antigravityLine(raw []byte, offset int64) {
	var r antigravityRecord
	if json.Unmarshal(raw, &r) != nil {
		return
	}
	at, _ := time.Parse(time.RFC3339Nano, r.Created)
	seen := map[string]bool{}
	for i, m := range r.Media {
		if path := antigravityFileURI(m.URI); path != "" && strings.HasPrefix(m.MIME, "image/") {
			seen[path] = true
			s.add([]ToolImage{{Path: path, Media: m.MIME, At: at, Index: i, OnDisk: true, Pasted: r.Type == "USER_INPUT"}}, offset)
		}
	}
	if r.Type == "USER_INPUT" && (r.Source == "" || r.Source == "USER_EXPLICIT") {
		if paths, _ := extractUserAttachedImagePaths(antigravityUserText(r.Content)); len(paths) > 0 {
			for i, path := range paths {
				if seen[path] {
					continue
				}
				seen[path] = true
				s.add([]ToolImage{{Path: path, Media: imageMediaByExt(path), At: at, Index: len(r.Media) + i, OnDisk: true, Pasted: true}}, offset)
			}
		}
	}
}

// agy 的工具结果是紧跟在调用后面的 GENERIC 记录，一次调几个工具时按顺序各占一步；
// 结果记录没有调用 id，按步号对应。出错的结果 status 是 ERROR。
func (s *UsageScanner) antigravityLine(raw []byte) {
	var r antigravityRecord
	if json.Unmarshal(raw, &r) != nil {
		return
	}
	if r.Type == "GENERIC" {
		if r.Status == "ERROR" {
			s.mcpResult(strconv.Itoa(r.Step), true)
		}
		return
	}
	if r.Type != "PLANNER_RESPONSE" {
		return
	}
	s.at, _ = time.Parse(time.RFC3339Nano, r.Created)
	for i, call := range r.ToolCalls {
		args := antigravityArgs(call.Args)
		var a struct {
			Path        string
			CommandLine string
			Query       string          `json:"query"`
			ServerName  string          // call_mcp_tool
			ToolName    string          // call_mcp_tool
			Arguments   json.RawMessage // call_mcp_tool
		}
		json.Unmarshal(args, &a)
		switch call.Name {
		case "read_file":
			s.skillRead(a.Path, "")
		case "run_command":
			s.command(a.CommandLine)
		case "search_web":
			s.addSearch(a.Query, call.Name)
		case "call_mcp_tool":
			s.mcpCall(strconv.Itoa(r.Step+1+i), a.ServerName, a.ToolName)
			s.toolURL(a.Arguments, a.ServerName+"."+a.ToolName)
		}
	}
}
