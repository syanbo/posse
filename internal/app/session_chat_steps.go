package app

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/history"
	"posse/locales"
)

const (
	// chatDiffMaxLines 限制 LCS 逐行比对上限，避免大文件整写拖慢主线程渲染。
	chatDiffMaxLines = 360
	// chatDiffCacheLimit 限制全局行 Diff 缓存容量。
	chatDiffCacheLimit = 512
	// chatCopyFeedbackDur 是点击复制后短暂展示绿色对勾的时长。
	chatCopyFeedbackDur = 1500 * time.Millisecond
)

type chatStepItem struct {
	ID          string
	MsgID       string
	Kind        string // "reasoning" | "tool"
	Text        string // 思考正文
	CallID      string
	ToolName    string
	InputRaw    string
	inputObj    map[string]any // 单次构建解析的入参缓存，避免重复 json.Unmarshal
	Summary     string
	Output      string
	IsError     bool
	Paired      bool // 是否已真正配对到 tool-result（用于过滤未执行/被拒编辑的改动统计）
	Done        bool
	AtUnixNano  int64
	DurationSec int
}

type chatStepGroup struct {
	ID            string
	MsgID         string
	Items         []chatStepItem
	PureReasoning bool
	Span          time.Duration
	HasError      bool
	RunningLabel  string
	LiveThinking  bool
}

type chatChangedHunk struct {
	Old   string
	New   string
	Lines []chatDiffLine // apply_patch 直接保留已解析行，避免空行删除失真或大块二次重算
	Add   int
	Del   int
}

type chatChangedFile struct {
	Path      string
	Add       int
	Del       int
	FirstLine int
	Hunks     []chatChangedHunk
}

type chatTurnEnd struct {
	TurnID   string
	FullText string
	Worked   time.Duration
	EndedAt  time.Time
	Files    []chatChangedFile
	Todos    []history.TodoItem
}

type chatDiffLine struct {
	Op     byte // ' ', '+', '-'
	OldNum int
	NewNum int
	Text   string
}

type chatDiffCached struct {
	Lines     []chatDiffLine
	Add       int
	Del       int
	FirstLine int
}

var (
	chatDiffCacheMu sync.Mutex
	chatDiffCache   = map[[4]uint64]chatDiffCached{}
)

// chatModelCacheKey 缓存已整理好的对话流模型，局部 UI 交互（展开折叠/复制等）不重复全量遍历。
type chatModelCacheKey struct {
	gen         int
	prependSeq  uint64
	appendCount int
	endOffset   int64
	msgCount    int
	turnActive  bool
}

// chatTimelineNode 表示整理后的对话流节点：一条用户/助手消息，或一组归并的思考与工具步骤。
type chatTimelineNode struct {
	IsSteps bool
	Entry   chatFlatEntry
	Group   *chatStepGroup
}

type chatTranscriptModel struct {
	Nodes           []chatTimelineNode
	Groups          map[string]*chatStepGroup
	TurnEnds        map[string]chatTurnEnd
	LastGroup       string
	ActiveTurnStart int64
	UserTurnCount   int
	LastTodoTurnIdx int
}

// normalizeChatTurnImageKey 规整同轮用户附件与工具读取回传的图片路径（兼容 macOS /private/var 与 /var 别名），用于同图去重。
func normalizeChatTurnImageKey(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = filepath.ToSlash(filepath.Clean(p))
	if rest, ok := strings.CutPrefix(p, "/private/"); ok {
		if strings.HasPrefix(rest, "var/") || strings.HasPrefix(rest, "tmp/") {
			p = "/" + rest
		}
	}
	return p
}

// isChatReadToolForTurnImage 报告工具调用是否为读取当前轮用户已粘贴图片的文件读取工具；
// Antigravity 的 read_file 会将原图复制到 .tempmediaStorage/media_<hash>.png 再以 r.Media 回传，
// 路径与原图不同，因此需要按配对的 tool-call 入参路径判定同图回显。
func isChatReadToolForTurnImage(step chatStepItem, turnUserImages map[string]bool) bool {
	if len(turnUserImages) == 0 || step.Kind != "tool" || len(step.inputObj) == 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(step.ToolName)) {
	case "read_file", "read", "view_file", "readfile":
	default:
		return false
	}
	for _, key := range []string{"Path", "path", "file_path", "filePath", "AbsolutePath", "absolute_path"} {
		if raw, ok := step.inputObj[key].(string); ok {
			if norm := normalizeChatTurnImageKey(raw); norm != "" && turnUserImages[norm] {
				return true
			}
		}
	}
	return false
}

// buildChatTranscriptModel 将原始消息流配对 tool-call/tool-result、合并相邻思考与工具为步骤组，
// 并按轮次收口汇总整轮全文、耗时与改动文件统计。
func buildChatTranscriptModel(st *chatStoreState, turnActive bool) *chatTranscriptModel {
	model := &chatTranscriptModel{
		Groups:   map[string]*chatStepGroup{},
		TurnEnds: map[string]chatTurnEnd{},
	}
	if st == nil || len(st.Messages) == 0 {
		return model
	}

	type rawItem struct {
		isStep bool
		entry  chatFlatEntry
		step   chatStepItem
	}
	raws := make([]rawItem, 0, len(st.Messages)*2)
	callPos := map[string]int{} // callID -> raws 索引
	turnRawStart := 0           // 当前轮次在 raws 中的起点，限定无 CallID 并发工具的 FIFO 配对范围
	hasAnyToolResult := false   // 标记该会话格式是否产出 tool-result（Grok agent-transcripts 不落盘 tool-result）
	turnUserImages := map[string]bool{}

	for _, m := range st.Messages {
		if len(m.Blocks) == 0 {
			continue
		}
		if m.Role == "user" {
			clear(turnUserImages)
		}
		var atNano int64
		if m.Timestamp != nil && *m.Timestamp != 0 {
			atNano = time.UnixMilli(*m.Timestamp).UnixNano()
		}
		var textBuf []string
		var imgBuf []string
		firstSegIdx := -1
		flushText := func() {
			if len(textBuf) == 0 && len(imgBuf) == 0 {
				return
			}
			joined := strings.TrimSpace(strings.Join(textBuf, "\n\n"))
			imgs := slices.Clone(imgBuf)
			segIdx := firstSegIdx
			textBuf = textBuf[:0]
			imgBuf = imgBuf[:0]
			firstSegIdx = -1
			if joined == "" && len(imgs) == 0 {
				return
			}
			role := cmp.Or(m.Role, "assistant")
			id := m.ID
			if segIdx > 0 {
				id = m.ID + "#t" + strconv.Itoa(segIdx)
			}
			shownID := id
			if role == "user" && segIdx == 0 {
				shownID = st.ShownAs(m.ID)
			}
			if role == "user" {
				turnRawStart = len(raws) + 1
			}
			raws = append(raws, rawItem{
				entry: chatFlatEntry{
					id:         shownID,
					origID:     id,
					msgID:      m.ID,
					role:       role,
					text:       joined,
					images:     imgs,
					atUnixNano: atNano,
				},
			})
		}

		lastToolResultReadUserImg := false
		for bi, b := range m.Blocks {
			switch {
			case b.Type == "reasoning" || (m.Role == "reasoning" && b.Type == "text"):
				flushText()
				txt := strings.TrimSpace(b.Text)
				if txt == "" {
					continue
				}
				id := m.ID + "#r" + strconv.Itoa(bi)
				raws = append(raws, rawItem{
					isStep: true,
					step: chatStepItem{
						ID:         id,
						MsgID:      m.ID,
						Kind:       "reasoning",
						Text:       txt,
						Done:       true,
						AtUnixNano: atNano,
					},
				})
			case b.Type == "tool-call":
				flushText()
				id := m.ID + "#k" + strconv.Itoa(bi)
				inRaw := strings.TrimSpace(string(b.Input))
				inObj := decodeToolInputMap(inRaw)
				step := chatStepItem{
					ID:         id,
					MsgID:      m.ID,
					Kind:       "tool",
					CallID:     strings.TrimSpace(b.CallID),
					ToolName:   strings.TrimSpace(b.Name),
					InputRaw:   inRaw,
					inputObj:   inObj,
					Summary:    summarizeChatToolGistFromMap(b.Name, inObj, b.Input),
					IsError:    b.IsError,
					Done:       false,
					AtUnixNano: atNano,
				}
				if step.CallID != "" {
					callPos[step.CallID] = len(raws)
				}
				raws = append(raws, rawItem{isStep: true, step: step})
			case b.Type == "tool-result" || (m.Role == "tool" && b.Type == "text"):
				hasAnyToolResult = true
				lastToolResultReadUserImg = false
				flushText()
				outText := strings.TrimSpace(b.Output)
				if outText == "" {
					outText = strings.TrimSpace(b.Text)
				}
				paired := false
				pairedIdx := -1
				cid := strings.TrimSpace(b.CallID)
				if cid != "" {
					if idx, ok := callPos[cid]; ok && idx >= 0 && idx < len(raws) && raws[idx].isStep {
						if outText != "" || raws[idx].step.Output == "" {
							raws[idx].step.Output = outText
						}
						raws[idx].step.IsError = raws[idx].step.IsError || b.IsError
						raws[idx].step.Paired = true
						raws[idx].step.Done = true
						paired = true
						pairedIdx = idx
					}
				} else {
					// 仅当 tool-result 无 CallID 时，在当前轮次内按 FIFO 配对最早未配对的无 CallID 工具调用。
					for k := turnRawStart; k < len(raws); k++ {
						if raws[k].isStep && raws[k].step.Kind == "tool" && raws[k].step.CallID == "" && !raws[k].step.Paired {
							if outText != "" || raws[k].step.Output == "" {
								raws[k].step.Output = outText
							}
							raws[k].step.IsError = raws[k].step.IsError || b.IsError
							raws[k].step.Paired = true
							raws[k].step.Done = true
							paired = true
							pairedIdx = k
							break
						}
					}
				}
				if pairedIdx >= 0 && isChatReadToolForTurnImage(raws[pairedIdx].step, turnUserImages) {
					lastToolResultReadUserImg = true
				}
				if !paired && (outText != "" || b.IsError) {
					id := m.ID + "#k" + strconv.Itoa(bi)
					raws = append(raws, rawItem{
						isStep: true,
						step: chatStepItem{
							ID:         id,
							MsgID:      m.ID,
							Kind:       "tool",
							CallID:     cid,
							ToolName:   strings.TrimSpace(b.Name),
							Summary:    oneLine(outText),
							Output:     outText,
							IsError:    b.IsError,
							Paired:     true,
							Done:       true,
							AtUnixNano: atNano,
						},
					})
				}
			case b.Type == "image-ref":
				imgKey := normalizeChatTurnImageKey(b.Path)
				if m.Role == "user" && imgKey != "" {
					turnUserImages[imgKey] = true
				}
				// 同轮工具读取用户刚粘贴的图片时（含 Antigravity read_file 回传的 .tempmediaStorage/media_<hash>.png），
				// 用户气泡已展示该图，不再在步骤组下方重复挂一张同图卡片。
				if m.Role == "tool" && (lastToolResultReadUserImg || (imgKey != "" && turnUserImages[imgKey])) {
					continue
				}
				if encoded := encodeChatImageBlock(b); encoded != "" {
					if firstSegIdx < 0 {
						firstSegIdx = bi
					}
					imgBuf = append(imgBuf, encoded)
				}
			default:
				if txt := strings.TrimSpace(b.Text); txt != "" {
					if firstSegIdx < 0 {
						firstSegIdx = bi
					}
					textBuf = append(textBuf, txt)
				}
			}
		}
		flushText()
	}

	// 计算每段思考时长。
	for i := range raws {
		if !raws[i].isStep {
			continue
		}
		if raws[i].step.Kind == "reasoning" && i > 0 && raws[i].step.AtUnixNano > 0 {
			prevAt := rawItemTime(raws[i-1])
			if prevAt > 0 && raws[i].step.AtUnixNano > prevAt {
				d := time.Duration(raws[i].step.AtUnixNano - prevAt)
				if d > 0 && d < time.Hour {
					raws[i].step.DurationSec = max(1, int(d.Round(time.Second)/time.Second))
				}
			}
		}
	}

	// 合并相邻思考与工具为单个步骤组，同时按轮次聚合整轮回复、改动文件统计与最终任务清单。
	var turnStart int64
	var turnLastAt int64
	var turnTexts []string
	var turnLastNodeID string
	var turnLastNodeAt int64
	var turnChanges chatChangeCollector
	var turnTodos []history.TodoItem
	userTurns := 0
	lastTodoTurnIdx := 0

	flushTurn := func() {
		if turnLastNodeID != "" {
			var worked time.Duration
			if turnStart > 0 && turnLastAt > turnStart {
				d := time.Duration(turnLastAt - turnStart)
				if d < 12*time.Hour {
					worked = d
				}
			}
			var endedAt time.Time
			if turnLastNodeAt > 0 {
				endedAt = time.Unix(0, turnLastNodeAt)
			}
			if len(turnTexts) > 0 || len(turnChanges.files) > 0 || len(turnTodos) > 0 || worked >= 10*time.Second {
				model.TurnEnds[turnLastNodeID] = chatTurnEnd{
					TurnID:   turnLastNodeID,
					FullText: strings.Join(turnTexts, "\n\n"),
					Worked:   worked,
					EndedAt:  endedAt,
					Files:    turnChanges.files,
					Todos:    slices.Clone(turnTodos),
				}
			}
		}
		turnTexts = nil
		turnLastNodeID = ""
		turnLastNodeAt = 0
		turnChanges = chatChangeCollector{}
		turnTodos = nil
	}

	for i := 0; i < len(raws); {
		if !raws[i].isStep {
			e := raws[i].entry
			if e.role == "user" {
				flushTurn()
				userTurns++
				turnStart = e.atUnixNano
				turnLastAt = e.atUnixNano
			} else {
				if e.atUnixNano > 0 {
					turnLastAt = e.atUnixNano
				}
				if e.role == "assistant" {
					if strings.TrimSpace(e.text) != "" {
						turnTexts = append(turnTexts, e.text)
					}
					turnLastNodeID = e.origID
					turnLastNodeAt = e.atUnixNano
				}
			}
			model.Nodes = append(model.Nodes, chatTimelineNode{Entry: e})
			i++
			continue
		}

		j := i + 1
		for j < len(raws) && raws[j].isStep {
			j++
		}
		// 若该步骤组之后已有后续内容或当前轮次已非活跃，陈旧的未配对工具不再保持旋转态；
		// 处于活跃尾步骤组内的并发工具全部保持真实挂起态。
		groupSettled := !turnActive || j < len(raws)
		items := make([]chatStepItem, 0, j-i)
		toolCount := 0
		hasErr := false
		runningLabel := ""
		for k := i; k < j; k++ {
			stItem := raws[k].step
			if stItem.Kind == "tool" && !stItem.Done && groupSettled {
				stItem.Done = true
			}
			if stItem.AtUnixNano > 0 {
				turnLastAt = stItem.AtUnixNano
			}
			if stItem.Kind == "tool" {
				toolCount++
				hasErr = hasErr || stItem.IsError
				if !stItem.Done && runningLabel == "" {
					runningLabel = cmp.Or(stItem.Summary, prettyChatToolName(stItem.ToolName))
				}
				// 有 tool-result 流的格式严格要求已配对且非错，避免审批中或被拒编辑虚报改动；
				// Grok agent-transcripts 等不落盘 tool-result 的格式，在步骤已收口且有后续推进（或 Grok 轮次已结束）时计入改动。
				canCountChange := stItem.Paired
				if !canCountChange && !hasAnyToolResult && groupSettled {
					if k+1 < j || j < len(raws) || (strings.EqualFold(st.Agent, "grok") && !turnActive) {
						canCountChange = true
					}
				}
				if canCountChange && !stItem.IsError {
					turnChanges.addTool(stItem)
				}
				if !stItem.IsError {
					if todos := parseChatStepTodos(stItem.ToolName, stItem.inputObj); len(todos) > 0 {
						turnTodos = todos
						lastTodoTurnIdx = userTurns
					}
				}
			}
			items = append(items, stItem)
		}

		var span time.Duration
		var startNano, endNano int64
		if i > 0 {
			startNano = rawItemTime(raws[i-1])
		}
		endNano = items[len(items)-1].AtUnixNano
		if j < len(raws) && !raws[j].isStep && raws[j].entry.role == "assistant" && raws[j].entry.atUnixNano > 0 {
			endNano = raws[j].entry.atUnixNano
		}
		if startNano > 0 && endNano > startNano {
			d := time.Duration(endNano - startNano).Round(time.Second)
			if d >= time.Second && d <= 12*time.Hour {
				span = d
			}
		}

		liveThinking := turnActive && j == len(raws) && len(items) > 0 && items[len(items)-1].Kind == "reasoning"
		grp := &chatStepGroup{
			ID:            items[0].ID,
			MsgID:         items[0].MsgID,
			Items:         items,
			PureReasoning: toolCount == 0,
			Span:          span,
			HasError:      hasErr,
			RunningLabel:  runningLabel,
			LiveThinking:  liveThinking,
		}
		model.Groups[grp.ID] = grp
		model.Nodes = append(model.Nodes, chatTimelineNode{IsSteps: true, Group: grp})
		turnLastNodeID = grp.ID
		turnLastNodeAt = items[len(items)-1].AtUnixNano
		if j == len(raws) {
			model.LastGroup = grp.ID
		}
		i = j
	}
	model.UserTurnCount = userTurns
	model.LastTodoTurnIdx = lastTodoTurnIdx
	if turnActive {
		model.ActiveTurnStart = turnStart
	} else {
		flushTurn()
	}
	return model
}

func rawItemTime(r struct {
	isStep bool
	entry  chatFlatEntry
	step   chatStepItem
}) int64 {
	if r.isStep {
		return r.step.AtUnixNano
	}
	return r.entry.atUnixNano
}

func chatStepGroupFingerprint(g *chatStepGroup) uint64 {
	if g == nil {
		return 0
	}
	h := fnv.New64a()
	var buf [8]byte
	writeU64 := func(v uint64) {
		binary.LittleEndian.PutUint64(buf[:], v)
		_, _ = h.Write(buf[:])
	}
	writeStr := func(s string) {
		writeU64(uint64(len(s)))
		_, _ = h.Write([]byte(s))
	}
	writeU64(uint64(len(g.Items)))
	writeU64(uint64(g.Span))
	if g.HasError {
		writeU64(1)
	}
	if g.LiveThinking {
		writeU64(2)
	}
	writeStr(g.RunningLabel)
	for _, it := range g.Items {
		writeStr(it.ID)
		writeStr(it.Kind)
		writeStr(it.ToolName)
		writeStr(it.Summary)
		writeStr(it.InputRaw)
		writeStr(it.Text)
		writeStr(it.Output)
		writeU64(uint64(it.DurationSec))
		if it.Done {
			writeU64(3)
		}
		if it.IsError {
			writeU64(4)
		}
		if it.Paired {
			writeU64(5)
		}
	}
	return h.Sum64()
}

func chatTurnEndFingerprint(e chatTurnEnd) uint64 {
	h := fnv.New64a()
	var buf [8]byte
	writeU64 := func(v uint64) {
		binary.LittleEndian.PutUint64(buf[:], v)
		_, _ = h.Write(buf[:])
	}
	writeStr := func(s string) {
		writeU64(uint64(len(s)))
		_, _ = h.Write([]byte(s))
	}
	writeStr(e.FullText)
	writeU64(uint64(e.Worked))
	writeU64(uint64(e.EndedAt.UnixNano()))
	writeU64(uint64(len(e.Files)))
	for _, f := range e.Files {
		writeStr(f.Path)
		writeU64(uint64(f.Add))
		writeU64(uint64(f.Del))
		writeU64(uint64(f.FirstLine))
		writeU64(uint64(len(f.Hunks)))
		for _, hk := range f.Hunks {
			writeStr(hk.Old)
			writeStr(hk.New)
			writeU64(uint64(len(hk.Lines)))
			for _, ln := range hk.Lines {
				_, _ = h.Write([]byte{ln.Op})
				writeStr(ln.Text)
			}
		}
	}
	writeU64(uint64(len(e.Todos)))
	for _, td := range e.Todos {
		writeStr(td.Content)
		writeStr(td.Status)
		writeStr(td.ActiveForm)
	}
	return h.Sum64()
}

// --- 工具分类、语义摘要与时长格式化

func normalizeChatToolName(name string) string {
	s := strings.TrimSpace(name)
	for _, pre := range []string{"default_api:", "functions.", "mcp_tools_"} {
		if strings.HasPrefix(s, pre) {
			return s[len(pre):]
		}
	}
	return s
}

func prettyChatToolName(name string) string {
	s := normalizeChatToolName(name)
	if strings.HasPrefix(s, "mcp__") {
		if parts := strings.SplitN(s[len("mcp__"):], "__", 2); len(parts) == 2 && parts[1] != "" {
			s = parts[1]
		}
	}
	s = strings.NewReplacer("_", " ", "-", " ").Replace(strings.TrimSpace(s))
	if r := []rune(s); len(r) > 0 {
		r[0] = unicode.ToUpper(r[0])
		return string(r)
	}
	return s
}

func chatToolCategory(name string) string {
	switch strings.ToLower(normalizeChatToolName(name)) {
	case "bash", "bashoutput", "shell", "exec_command", "local_shell", "run_command", "run_terminal_command", "terminal":
		return "command"
	case "edit", "multiedit", "write", "notebookedit", "edit_notebook", "apply_patch", "edit_file", "write_file", "write_to_file", "replace_file_content", "multi_replace_file_content", "strreplace", "str_replace", "str_replace_editor", "delete", "delete_file":
		return "edit"
	case "read", "view", "read_file", "view_file", "view_file_outline", "view_code_item", "list_dir":
		return "read"
	case "grep", "glob", "ls", "find", "search", "grep_search", "find_by_name", "search_files", "search_tool", "semantic_search", "semanticsearch", "ripgrep":
		return "search"
	case "webfetch", "web_fetch", "websearch", "web_search", "search_web", "read_url_content", "fetch_url":
		return "web"
	case "task", "agent", "invoke_subagent", "subagent":
		return "agent"
	case "todowrite", "todo_write", "update_plan", "update_steps":
		return "todo"
	}
	return "other"
}

func chatToolCategoryIcon(name string) *ui.SVG {
	switch chatToolCategory(name) {
	case "command":
		return iconTerminal
	case "edit":
		return iconPencil
	case "read":
		return iconFile
	case "search":
		return iconSearch
	case "web":
		return iconGlobe
	case "agent":
		return iconPeople
	case "todo":
		return iconTasks
	default:
		return iconExtensions
	}
}

func summarizeChatToolGistFromMap(name string, obj map[string]any, raw json.RawMessage) string {
	if len(obj) > 0 {
		if strings.Contains(strings.ToLower(name), "fetch") {
			if u := firstStringInMap(obj, "url"); u != "" {
				return oneLine(u)
			}
		}
		// 仅命令字段去除 bash/zsh/sh 外壳包装，避免误伤 Grep/Search/Task 的 pattern/query/prompt。
		if s := firstStringInMap(obj, "command", "cmd", "CommandLine"); s != "" {
			return oneLine(stripShellWrapper(s))
		}
		if s := firstStringInMap(obj, "file_path", "path", "Path", "TargetFile", "target_file", "target_directory", "glob_pattern", "pattern", "query", "Query", "url", "prompt", "description", "Description"); s != "" {
			return oneLine(s)
		}
		for _, k := range []string{"command", "cmd"} {
			if arr, ok := obj[k].([]any); ok {
				parts := make([]string, 0, len(arr))
				for _, elem := range arr {
					if s, ok := elem.(string); ok && s != "" {
						parts = append(parts, s)
					}
				}
				if len(parts) > 0 {
					return oneLine(stripShellWrapperArgs(parts))
				}
			}
		}
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil && strings.TrimSpace(s) != "" {
		if chatToolCategory(name) == "command" {
			return oneLine(stripShellWrapper(s))
		}
		return oneLine(s)
	}
	return oneLine(trimmed)
}

func isShellBin(bin string) bool {
	base := filepath.Base(bin)
	return base == "bash" || base == "zsh" || base == "sh"
}

func isShellLoginOrInteractiveFlag(tok string) bool {
	return tok == "-l" || tok == "-i" || tok == "-li" || tok == "-il"
}

func isShellCommandFlag(tok string) bool {
	switch tok {
	case "-c", "-lc", "-cl", "-ic", "-ci", "-lic", "-ilc", "-cli", "-cil", "-lci", "-icl":
		return true
	}
	return false
}

// stripShellWrapperArgs 去掉 Codex/Shell 工具常见的 ["bash", "-lc", "<cmd>"] 或 ["/bin/zsh", "-l", "-c", "<cmd>"] 外壳包装，
// 让步骤摘要直接展示真实命令。
func stripShellWrapperArgs(parts []string) string {
	if len(parts) >= 3 && isShellBin(parts[0]) {
		i := 1
		for i < len(parts)-1 && isShellLoginOrInteractiveFlag(parts[i]) {
			i++
		}
		if i < len(parts)-1 && isShellCommandFlag(parts[i]) {
			if cmd := strings.TrimSpace(strings.Join(parts[i+1:], " ")); cmd != "" {
				return cmd
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func stripShellWrapper(cmd string) string {
	s := strings.TrimSpace(cmd)
	if s == "" {
		return ""
	}
	bin, rest := splitFirstShellToken(s)
	if !isShellBin(bin) || rest == "" {
		return s
	}
	cur := rest
	for {
		tok, next := splitFirstShellToken(cur)
		if isShellLoginOrInteractiveFlag(tok) && next != "" {
			cur = next
			continue
		}
		if isShellCommandFlag(tok) && next != "" {
			return unwrapSingleOuterShellQuote(next)
		}
		return s
	}
}

func splitFirstShellToken(s string) (tok, rest string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	i := strings.IndexAny(s, " \t\n\r")
	if i < 0 {
		return s, ""
	}
	return s[:i], strings.TrimSpace(s[i+1:])
}

// unwrapSingleOuterShellQuote 仅当外层单引号或双引号完整包裹整个剩余串（中途未闭合）时才去壳，
// 防止 `sh -c 'echo a' && sh -c 'echo b'` 或 `bash -c "cd '/a b'" && echo "done"` 被误剥成残缺引号。
func unwrapSingleOuterShellQuote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) < 2 {
		return s
	}
	switch s[0] {
	case '\'':
		// POSIX 单引号内无转义，若整个串只有一个外层单引号块，闭合引号必落在末尾。
		if strings.IndexByte(s[1:], '\'') == len(s)-2 {
			return s[1 : len(s)-1]
		}
	case '"':
		escaped := false
		for i := 1; i < len(s); i++ {
			if escaped {
				escaped = false
				continue
			}
			if s[i] == '\\' {
				escaped = true
				continue
			}
			if s[i] == '"' {
				if i == len(s)-1 {
					return s[1 : len(s)-1]
				}
				return s
			}
		}
	}
	return s
}

func formatChatElapsed(d time.Duration) string {
	secs := int64(d.Round(time.Second) / time.Second)
	if secs < 1 {
		secs = 1
	}
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	mins := secs / 60
	rem := secs % 60
	if mins < 60 {
		if rem == 0 {
			return fmt.Sprintf("%dm", mins)
		}
		return fmt.Sprintf("%dm %ds", mins, rem)
	}
	hrs := mins / 60
	mins %= 60
	return fmt.Sprintf("%dh %02dm", hrs, mins)
}

func formatChatStepsSummary(m locales.Messages, g *chatStepGroup, live bool) string {
	if g == nil {
		return ""
	}
	if g.PureReasoning {
		if live && g.LiveThinking {
			return m.ChatStepsThinking()
		}
		totalSec := 0
		for _, it := range g.Items {
			totalSec += it.DurationSec
		}
		if totalSec > 0 {
			return m.ChatStepsThoughtFor(formatChatElapsed(time.Duration(totalSec) * time.Second))
		}
		return m.HistoryRoleReasoning()
	}
	if live {
		if g.RunningLabel != "" {
			return g.RunningLabel
		}
		if g.LiveThinking {
			return m.ChatStepsThinking()
		}
	}

	counts := map[string]int{}
	editedFiles := map[string]bool{}
	thoughtCount := 0
	thoughtSecs := 0
	var others []chatStepItem

	for _, it := range g.Items {
		if it.Kind == "reasoning" {
			thoughtCount++
			thoughtSecs += it.DurationSec
			continue
		}
		cat := chatToolCategory(it.ToolName)
		if cat == "edit" {
			if p := extractToolFilePath(it.InputRaw); p != "" {
				if editedFiles[p] {
					continue
				}
				editedFiles[p] = true
			}
		}
		if cat == "other" {
			others = append(others, it)
			counts["other"]++
			continue
		}
		counts[cat]++
	}

	var parts []string
	if n := counts["command"]; n > 0 {
		parts = append(parts, m.ChatStepsRanCommand(n))
	}
	if n := counts["edit"]; n > 0 {
		parts = append(parts, m.ChatStepsEditedFile(n))
	}
	if n := counts["read"]; n > 0 {
		parts = append(parts, m.ChatStepsReadFile(n))
	}
	if n := counts["search"]; n > 0 {
		parts = append(parts, m.ChatStepsSearched(n))
	}
	if n := counts["web"]; n > 0 {
		parts = append(parts, m.ChatStepsWeb(n))
	}
	if n := counts["agent"]; n > 0 {
		parts = append(parts, m.ChatStepsSubagent(n))
	}
	if n := counts["todo"]; n > 0 {
		parts = append(parts, m.ChatStepsUpdatedPlan())
	}
	if n := counts["other"]; n > 0 {
		if n == 1 && len(others) == 1 {
			// 仅用真实工具名拼入折叠摘要；无工具名的孤立 tool-result/系统通知回退「其他 1 步」，不把长正文或 <SYSTEM_MESSAGE> 漏进标题行。
			if lbl := prettyChatToolName(others[0].ToolName); lbl != "" {
				if len(parts) > 0 && strings.Contains(lbl, " ") {
					if r := []rune(lbl); len(r) > 1 && unicode.IsUpper(r[0]) && unicode.IsLower(r[1]) {
						r[0] = unicode.ToLower(r[0])
						lbl = string(r)
					}
				}
				parts = append(parts, lbl)
			} else {
				parts = append(parts, m.ChatStepsOther(n))
			}
		} else {
			parts = append(parts, m.ChatStepsOther(n))
		}
	}

	line := strings.Join(parts, m.ChatStepsSep())
	if r := []rune(line); len(r) > 0 && unicode.IsLower(r[0]) {
		r[0] = unicode.ToUpper(r[0])
		line = string(r)
	}
	if thoughtCount > 0 {
		thinkPart := m.HistoryRoleReasoning()
		if thoughtSecs > 0 {
			thinkPart = m.ChatStepsThoughtFor(formatChatElapsed(time.Duration(thoughtSecs) * time.Second))
		}
		if line != "" {
			return thinkPart + " · " + line
		}
		return thinkPart
	}
	return cmp.Or(line, m.CardStatusWorking())
}

// --- 改动文件聚合与 LCS 逐行 Diff

type chatChangeCollector struct {
	files []chatChangedFile
	index map[string]int
}

func (c *chatChangeCollector) file(path string) *chatChangedFile {
	if c.index == nil {
		c.index = map[string]int{}
	}
	if idx, ok := c.index[path]; ok {
		return &c.files[idx]
	}
	c.index[path] = len(c.files)
	c.files = append(c.files, chatChangedFile{Path: path})
	return &c.files[len(c.files)-1]
}

func (c *chatChangeCollector) addDiff(path, oldS, newS string, explicitLine int) {
	if path == "" || (oldS == "" && newS == "") {
		return
	}
	f := c.file(path)
	f.Hunks = append(f.Hunks, chatChangedHunk{Old: oldS, New: newS})
	res := computeChatLineDiff(oldS, newS)
	f.Add += res.Add
	f.Del += res.Del
	// 仅在工具显式给出文件真实行号时记录跳转行，避免把片段内部相对偏移当成文件顶部的第 1~4 行。
	if f.FirstLine == 0 && explicitLine > 0 {
		f.FirstLine = explicitLine
	}
}

func (c *chatChangeCollector) addWrite(path, content string) {
	if path == "" || content == "" {
		return
	}
	f := c.file(path)
	lines := strings.Count(strings.TrimSuffix(content, "\n"), "\n") + 1
	f.Add += lines
	f.Hunks = append(f.Hunks, chatChangedHunk{New: content})
	if f.FirstLine == 0 {
		f.FirstLine = 1
	}
}

// parseUnifiedHunkStart 解析 `@@ -oldStart[,n] +newStart[,m] @@` 中的旧/新起始行号。
func parseUnifiedHunkStart(header string) (oldStart, newStart int) {
	body := strings.TrimSpace(strings.TrimPrefix(header, "@@"))
	if idx := strings.Index(body, "@@"); idx >= 0 {
		body = strings.TrimSpace(body[:idx])
	}
	for _, tok := range strings.Fields(body) {
		if strings.HasPrefix(tok, "-") {
			num := strings.SplitN(tok[1:], ",", 2)[0]
			if v, err := strconv.Atoi(num); err == nil && v > 0 {
				oldStart = v
			}
		} else if strings.HasPrefix(tok, "+") {
			num := strings.SplitN(tok[1:], ",", 2)[0]
			if v, err := strconv.Atoi(num); err == nil && v > 0 {
				newStart = v
			}
		}
	}
	return oldStart, newStart
}

func (c *chatChangeCollector) addPatch(patch string) {
	var cur *chatChangedFile
	var hunkLines []chatDiffLine
	var hunkAdd, hunkDel int
	oldNum, newNum := 0, 0
	flush := func() {
		if cur != nil && len(hunkLines) > 0 {
			cur.Hunks = append(cur.Hunks, chatChangedHunk{
				Lines: hunkLines,
				Add:   hunkAdd,
				Del:   hunkDel,
			})
		}
		hunkLines = nil
		hunkAdd, hunkDel = 0, 0
	}
	defer flush()
	for _, line := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "*** Add File: "), strings.HasPrefix(line, "*** Update File: "), strings.HasPrefix(line, "*** Delete File: "):
			flush()
			oldNum, newNum = 0, 0
			if idx := strings.Index(line, ": "); idx >= 0 {
				cur = c.file(strings.TrimSpace(line[idx+2:]))
				if strings.HasPrefix(line, "*** Add File: ") && cur.FirstLine == 0 {
					cur.FirstLine = 1
				}
			}
		case strings.HasPrefix(line, "*** Move to: ") && cur != nil:
			nextPath := strings.TrimSpace(strings.TrimPrefix(line, "*** Move to: "))
			if nextPath != "" {
				oldIdx := c.index[cur.Path]
				delete(c.index, cur.Path)
				cur.Path = nextPath
				c.index[nextPath] = oldIdx
			}
		case strings.HasPrefix(line, "@@"):
			flush()
			os, ns := parseUnifiedHunkStart(line)
			oldNum, newNum = os, ns
			if cur != nil && cur.FirstLine == 0 && ns > 0 {
				cur.FirstLine = ns
			}
		case strings.HasPrefix(line, "***"):
			flush()
		case cur == nil:
		case strings.HasPrefix(line, "+"):
			cur.Add++
			hunkAdd++
			nn := newNum
			if newNum > 0 {
				newNum++
			}
			hunkLines = append(hunkLines, chatDiffLine{Op: '+', NewNum: nn, Text: line[1:]})
		case strings.HasPrefix(line, "-"):
			cur.Del++
			hunkDel++
			on := oldNum
			if oldNum > 0 {
				oldNum++
			}
			hunkLines = append(hunkLines, chatDiffLine{Op: '-', OldNum: on, Text: line[1:]})
		case strings.HasPrefix(line, " "):
			on, nn := oldNum, newNum
			if oldNum > 0 {
				oldNum++
			}
			if newNum > 0 {
				newNum++
			}
			hunkLines = append(hunkLines, chatDiffLine{Op: ' ', OldNum: on, NewNum: nn, Text: line[1:]})
		}
	}
}

func firstPositiveIntInMap(obj map[string]any, keys ...string) int {
	for _, k := range keys {
		switch v := obj[k].(type) {
		case float64:
			if int(v) > 0 {
				return int(v)
			}
		case int:
			if v > 0 {
				return v
			}
		}
	}
	return 0
}

func (c *chatChangeCollector) addTool(step chatStepItem) {
	if step.IsError || (step.InputRaw == "" && len(step.inputObj) == 0) {
		return
	}
	obj := step.inputObj
	if len(obj) == 0 {
		obj = decodeToolInputMap(step.InputRaw)
	}
	if len(obj) == 0 {
		return
	}
	name := strings.ToLower(normalizeChatToolName(step.ToolName))
	path := firstStringInMap(obj, "file_path", "path", "Path", "TargetFile", "target_file")
	switch name {
	case "edit", "edit_file", "replace_file_content", "strreplace", "str_replace", "str_replace_editor":
		o := firstStringInMap(obj, "old_string", "old_str", "Target", "TargetContent")
		n := firstStringInMap(obj, "new_string", "new_str", "Replacement", "ReplacementContent")
		c.addDiff(path, o, n, firstPositiveIntInMap(obj, "StartLine", "start_line"))
	case "multiedit", "multi_replace_file_content":
		rawEdits := obj["edits"]
		if rawEdits == nil {
			rawEdits = obj["Edits"]
		}
		if rawEdits == nil {
			rawEdits = obj["ReplacementChunks"]
		}
		if arr, ok := rawEdits.([]any); ok {
			for _, elem := range arr {
				m, _ := elem.(map[string]any)
				ep := cmp.Or(firstStringInMap(m, "file_path", "path", "TargetFile", "target_file"), path)
				o := firstStringInMap(m, "old_string", "old_str", "Target", "TargetContent")
				n := firstStringInMap(m, "new_string", "new_str", "Replacement", "ReplacementContent")
				c.addDiff(ep, o, n, firstPositiveIntInMap(m, "StartLine", "start_line"))
			}
		}
	case "write", "write_file", "write_to_file":
		s := firstStringInMap(obj, "content", "contents", "Content", "CodeContent")
		c.addWrite(path, s)
	case "apply_patch":
		for _, v := range obj {
			if s, ok := v.(string); ok && strings.Contains(s, "*** Begin Patch") {
				c.addPatch(s)
			}
		}
	}
}

func computeChatLineDiff(oldS, newS string) chatDiffCached {
	key := [4]uint64{fnv64String(oldS), uint64(len(oldS)), fnv64String(newS), uint64(len(newS))}
	chatDiffCacheMu.Lock()
	if cached, ok := chatDiffCache[key]; ok {
		chatDiffCacheMu.Unlock()
		return cached
	}
	chatDiffCacheMu.Unlock()

	split := func(s string) []string {
		if s == "" {
			return nil
		}
		s = strings.TrimSuffix(s, "\n")
		return strings.Split(s, "\n")
	}
	a := split(oldS)
	b := split(newS)

	var out chatDiffCached
	if len(a) == 0 {
		for i, line := range b {
			out.Lines = append(out.Lines, chatDiffLine{Op: '+', NewNum: i + 1, Text: line})
		}
		out.Add = len(b)
		if len(b) > 0 {
			out.FirstLine = 1
		}
	} else if len(b) == 0 {
		for i, line := range a {
			out.Lines = append(out.Lines, chatDiffLine{Op: '-', OldNum: i + 1, Text: line})
		}
		out.Del = len(a)
	} else {
		// 先 O(n) 剥离首尾公共前缀与后缀，仅对差异核心做 LCS 或退化，避免大片段改 1 行虚报全删全增。
		pre := 0
		for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
			pre++
		}
		suf := 0
		for pre+suf < len(a) && pre+suf < len(b) && a[len(a)-1-suf] == b[len(b)-1-suf] {
			suf++
		}
		const ctxKeep = 3
		ctxStart := max(0, pre-ctxKeep)
		for idx := ctxStart; idx < pre; idx++ {
			out.Lines = append(out.Lines, chatDiffLine{Op: ' ', OldNum: idx + 1, NewNum: idx + 1, Text: a[idx]})
		}

		midA := a[pre : len(a)-suf]
		midB := b[pre : len(b)-suf]
		if len(midA)+len(midB) > chatDiffMaxLines {
			for i, line := range midA {
				out.Lines = append(out.Lines, chatDiffLine{Op: '-', OldNum: pre + i + 1, Text: line})
			}
			for i, line := range midB {
				out.Lines = append(out.Lines, chatDiffLine{Op: '+', NewNum: pre + i + 1, Text: line})
			}
			out.Del = len(midA)
			out.Add = len(midB)
			if len(midB) > 0 {
				out.FirstLine = pre + 1
			}
		} else if len(midA) > 0 || len(midB) > 0 {
			m, n := len(midA), len(midB)
			dp := make([][]int, m+1)
			for i := range dp {
				dp[i] = make([]int, n+1)
			}
			for i := m - 1; i >= 0; i-- {
				for j := n - 1; j >= 0; j-- {
					if midA[i] == midB[j] {
						dp[i][j] = dp[i+1][j+1] + 1
					} else {
						dp[i][j] = max(dp[i+1][j], dp[i][j+1])
					}
				}
			}
			i, j := 0, 0
			for i < m || j < n {
				switch {
				case i < m && j < n && midA[i] == midB[j]:
					out.Lines = append(out.Lines, chatDiffLine{Op: ' ', OldNum: pre + i + 1, NewNum: pre + j + 1, Text: midA[i]})
					i++
					j++
				case i < m && (j == n || dp[i+1][j] >= dp[i][j+1]):
					// 同等分时先出删除行再出新增行，对齐 Git / Alma 标准 Diff 阅读顺序。
					out.Lines = append(out.Lines, chatDiffLine{Op: '-', OldNum: pre + i + 1, Text: midA[i]})
					out.Del++
					i++
				default:
					out.Lines = append(out.Lines, chatDiffLine{Op: '+', NewNum: pre + j + 1, Text: midB[j]})
					out.Add++
					if out.FirstLine == 0 {
						out.FirstLine = pre + j + 1
					}
					j++
				}
			}
		}

		sufShow := min(suf, ctxKeep)
		for k := 0; k < sufShow; k++ {
			oi := len(a) - suf + k
			ni := len(b) - suf + k
			out.Lines = append(out.Lines, chatDiffLine{Op: ' ', OldNum: oi + 1, NewNum: ni + 1, Text: a[oi]})
		}
	}

	chatDiffCacheMu.Lock()
	if len(chatDiffCache) >= chatDiffCacheLimit {
		clear(chatDiffCache)
	}
	chatDiffCache[key] = out
	chatDiffCacheMu.Unlock()
	return out
}

func decodeToolInputMap(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == "{}" {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return nil
	}
	return obj
}

func firstStringInMap(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := obj[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}

func extractToolFilePath(raw string) string {
	obj := decodeToolInputMap(raw)
	if len(obj) == 0 {
		return ""
	}
	return firstStringInMap(obj, "file_path", "path", "Path", "TargetFile", "target_file")
}

// --- 步骤时间线、工具详情与整轮尾注 UI 渲染

func (a *app) renderChatStepGroup(termID string, cv *sessionCardView, g *chatStepGroup, live, findCurrent bool) {
	if g == nil || len(g.Items) == 0 {
		return
	}
	t, p := curPalette()
	m := L()

	// 决定展开状态：用户显式切换优先，历史检索命中自动展开；其余（含运行中步骤组）默认折成单行摘要保持界面干净。
	open := false
	isHit := cv.historyHitRowID != "" && cv.historyHitRowID == g.ID
	if ov, chosen := cv.opened[g.ID]; chosen {
		open = ov
	} else if isHit {
		open = true
	}

	label := formatChatStepsSummary(m, g, live)
	var end chatTurnEnd
	hasEnd := false
	if cv.chatModel != nil {
		end, hasEnd = cv.chatModel.TurnEnds[g.ID]
	}
	subs := cv.historySubagents[g.ID]
	hovSig := ui.NewSignal(false)
	a.transcriptColumn(func() {
		col := ui.Column().Key("step-grp-"+g.ID).Style(style.Width(style.Fill), style.MinWidth(0))
		if hasEnd {
			col.OnHover(func(in bool) { hovSig.Set(in) })
		}
		col.Children(func() {
			headBg := style.Transparent
			if isHit {
				headBg = chatHitBg(t, p)
			} else if findCurrent {
				headBg = chatFindMatchBg(t, p)
			}
			headHighlighted := isHit || findCurrent
			headPadL, headPadR := float32(0), float32(4)
			if headHighlighted {
				headPadL, headPadR = 8, 8
			}
			renderHead := func(extra ...style.Attr) {
				head := ui.Row().Key("step-head-"+g.ID).Style(
					style.AlignSelf(style.Start),
					style.Height(sz(26)),
					style.Padding(0, headPadR, 0, headPadL),
					style.Gap(6),
					style.Radius(rRow),
					style.Align(style.Center),
					style.Background(headBg),
					style.TextColor(style.Palette.TextMuted),
					style.Hover(style.TextColor(style.Palette.Text)),
					hoverColorTransition,
					style.MaxWidth(style.Percent(100)),
					style.MinWidth(0),
				).Role(ui.RoleButton).Label(label)
				if len(extra) > 0 {
					head.Style(extra...)
				}
				if headHighlighted {
					head.Style(style.BorderWidth(hairline), style.BorderColor(chatHitBorder(t, p)))
				}
				head.Children(func() {
					switch {
					case live:
						hexSpinner(fsSmall, style.Palette.Accent, label)
					case g.PureReasoning:
						styledIcon(iconSparkles, fsSmall, p.faint)
					default:
						styledIcon(iconExtensions, fsSmall, p.faint)
					}
					// 不在子文本硬写 TextColor，使父容器 head 的 Hover(TextColor(Text)) 正常生效。
					ui.Text(label).Style(
						style.FontSize(fsSmall),
						style.FontWeight(style.Weight(fwMedium)),
						style.SingleLine(true),
						style.Shrink(1),
						style.MinWidth(0),
					)
					if live && cv != nil && cv.usingChatStore() {
						ui.DynamicOn(func() string {
							a.sigs.chatLiveSig().Get()
							return oneLine(cv.store.Live().StatusLine)
						}, func(line string) {
							if line == "" {
								return
							}
							smallText("· "+line, p.faint, style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
						})
					}
					if g.Span > 0 && !live {
						smallText(formatChatElapsed(g.Span), p.faint, style.FontFeatures("tnum"), style.NoShrink(true))
					}
					if g.HasError && !live {
						styledIcon(iconHexAlert, fsSmall, style.Palette.Danger)
					}
					a.chevronIcon("step-chev-"+g.ID, open, fsSmall, p.faint)
				})
				head.OnClick(func() {
					if cv.opened == nil {
						cv.opened = map[string]bool{}
					}
					cv.opened[g.ID] = !open
					if cv.listEl != nil && cv.listEl.Valid() {
						cv.listEl.HoldPlace()
					}
					cv.notifyDirty(a)
				})
			}
			renderHeadSlot := func() {
				if live && cv != nil && cv.workingHandoff.groupID == g.ID {
					elapsed := time.Since(cv.workingHandoff.startAt)
					if elapsed < chatWorkingHandoffDur {
						c := ui.Current()
						remIn := max(time.Millisecond, chatWorkingHandoffDur-elapsed)
						pIn := easeOut(min(max(float32(elapsed)/float32(chatWorkingHandoffDur), 0), 1))
						inOp := ui.Keyframes([]ui.Keyframe{
							{At: 0, Value: pIn},
							{At: remIn, Value: 1, Ease: ui.EaseOut},
						}, ui.KeyframeOptions{NonMotion: true})
						inAttrs := []style.Attr{ui.LiveOpacity(inOp)}
						still := reduceMotion(c)
						if !still {
							inY := ui.Keyframes([]ui.Keyframe{
								{At: 0, Value: chatWorkingHandoffInShift * (1 - pIn)},
								{At: remIn, Value: 0, Ease: ui.EaseOut},
							})
							inAttrs = append(inAttrs, ui.LivePose(ui.AnimatedPose{Y: inY}))
						}
						ui.Box().Key("step-head-handoff-"+g.ID).Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
							renderHead(inAttrs...)
							if !still && elapsed < chatWorkingHandoffOutDur {
								remOut := max(time.Millisecond, chatWorkingHandoffOutDur-elapsed)
								pOut := easeOut(min(max(float32(elapsed)/float32(chatWorkingHandoffOutDur), 0), 1))
								outOp := ui.Keyframes([]ui.Keyframe{
									{At: 0, Value: 1 - pOut},
									{At: remOut, Value: 0, Ease: ui.EaseOut},
								}, ui.KeyframeOptions{NonMotion: true})
								outY := ui.Keyframes([]ui.Keyframe{
									{At: 0, Value: -chatWorkingHandoffOutShift * pOut},
									{At: remOut, Value: -chatWorkingHandoffOutShift, Ease: ui.EaseOut},
								})
								ui.Row().Key("step-head-handoff-ghost-"+g.ID).Style(
									style.Position(style.Absolute),
									style.Top(0),
									style.Left(0),
									style.Right(0),
									style.Height(sz(26)),
									style.Gap(6),
									style.Align(style.Center),
									ui.LiveOpacity(outOp),
									ui.LivePose(ui.AnimatedPose{Y: outY}),
								).PassThrough(true).Children(func() {
									statusGlyphElement(agent.StatusWorking, fsSmall)
									smallText(m.ChatStatusProcessing(), p.faint, style.SingleLine(true))
								})
							}
						})
						return
					}
				}
				renderHead()
			}
			if len(subs) > 0 && cv.historyDetail != nil {
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					renderHeadSlot()
					a.subagentButtons(cv.historyDetail.Session, subs)
				})
			} else {
				renderHeadSlot()
			}

			if open {
				railMarginL := float32(chatStepRailMarginLeft) + headPadL
				ui.Column().Key("step-rail-"+g.ID).Style(
					style.Width(style.Fill),
					style.MinWidth(0),
					style.Margin(4, 0, 2, railMarginL),
					style.Padding(0, 0, 0, chatStepRailPadLeft),
					style.BorderWidth(0, 0, 0, hairline),
					style.BorderColor(p.line),
					style.Gap(4),
				).Children(func() {
					for _, item := range g.Items {
						if item.Kind == "reasoning" {
							a.renderChatStepReasoning(termID, cv, item, g.PureReasoning)
						} else {
							a.renderChatStepTool(cv, item)
						}
					}
				})
			}

			if hasEnd {
				ui.Box().Style(style.Width(style.Fill), style.Margin(6, 0, 0, 0)).Children(func() {
					a.renderChatTurnFooter(termID, cv, end, hovSig)
				})
			}
		})
	})
}

func (a *app) renderChatStepReasoning(termID string, cv *sessionCardView, item chatStepItem, defaultOpen bool) {
	_, p := curPalette()
	m := L()
	thinkKey := "think:" + item.ID
	open, chosen := cv.toolOpened[thinkKey]
	if !chosen {
		open = defaultOpen
	}
	title := m.HistoryRoleReasoning()
	if item.DurationSec > 0 {
		title = m.ChatStepsThoughtFor(formatChatElapsed(time.Duration(item.DurationSec) * time.Second))
	}
	ui.Column().Key("step-r-"+item.ID).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
		if !defaultOpen {
			btn := ui.Row().Key("step-r-btn-"+item.ID).Style(
				style.AlignSelf(style.Start),
				style.Height(sz(24)),
				style.Padding(0, 6),
				style.Gap(4),
				style.Radius(rRow),
				style.Align(style.Center),
				style.Background(style.Transparent),
				style.Hover(style.Background(p.wash)),
				hoverColorTransition,
			).Role(ui.RoleButton).Label(title)
			btn.Children(func() {
				smallText(title, p.faint, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				a.chevronIcon("step-r-chev-"+item.ID, open, fsSmall, p.faint)
			})
			btn.OnClick(func() {
				if cv.toolOpened == nil {
					cv.toolOpened = map[string]bool{}
				}
				cv.toolOpened[thinkKey] = !open
				if cv.listEl != nil && cv.listEl.Valid() {
					cv.listEl.HoldPlace()
				}
				cv.notifyDirty(a)
			})
		}
		if open {
			ui.Column().Key("step-r-md-"+item.ID).Style(
				style.Width(style.Fill),
				style.MinWidth(0),
				style.Padding(2, 6, 4, 6),
				style.TextColor(style.Palette.TextMuted),
			).Selectable().Children(func() {
				a.withMDPreviewHooks(mdView{
					words:        cv.effectiveFindWords(),
					size:         fsSmall,
					thinRule:     true,
					fileLink:     a.chatMarkdownFileLinkFor(termID, cv),
					codeFileLink: a.chatMarkdownCodeFileLinkFor(termID, cv),
					taskLink:     a.chatMarkdownTaskLinkFor(termID, cv),
					pathIsDir:    a.chatMarkdownPathIsDirFor(termID, cv),
					webLink:      a.chatMarkdownWebLinkFor(termID, cv),
					imgs:         a.chatImagesFor(termID, cv),
				}, termID, cv).page(cv.chatMarkdown(thinkKey, item.Text))
			})
		}
	})
}

func (a *app) renderChatStepTool(cv *sessionCardView, item chatStepItem) {
	_, p := curPalette()
	m := L()
	open := cv.toolOpened[item.ID]
	toolLabel := cmp.Or(prettyChatToolName(item.ToolName), m.HistoryRoleTool())
	nameCol := style.Palette.Text
	if item.IsError {
		nameCol = style.Palette.Danger
	}
	ui.Column().Key("step-t-"+item.ID).Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
		row := ui.Row().Key("step-t-btn-"+item.ID).Style(
			style.Width(style.Fill),
			style.MinWidth(0),
			style.Height(sz(26)),
			style.Padding(0, 6),
			style.Gap(6),
			style.Radius(rRow),
			style.Align(style.Center),
			style.Background(style.Transparent),
			style.Hover(style.Background(p.wash)),
			hoverColorTransition,
		).Role(ui.RoleButton).Label(toolLabel)
		row.Children(func() {
			styledIcon(chatToolCategoryIcon(item.ToolName), fsSmall, p.faint)
			smallText(toolLabel, nameCol, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
			if item.Summary != "" {
				highlighted(item.Summary, cv.effectiveFindWords()).Style(
					style.FontSize(fsSmall),
					style.TextColor(style.Palette.TextMuted),
					style.Font(monoFont),
					style.SingleLine(true),
					style.Grow(1),
					style.Shrink(1),
					style.MinWidth(0),
				)
			} else {
				ui.Spacer()
			}
			switch {
			case !item.Done:
				hexSpinner(fsSmall, style.Palette.Accent, toolLabel)
			case item.IsError:
				styledIcon(iconHexAlert, fsSmall, style.Palette.Danger)
			default:
				styledIcon(iconCheck, fsSmall, p.faint)
			}
		})
		row.OnClick(func() {
			if cv.toolOpened == nil {
				cv.toolOpened = map[string]bool{}
			}
			cv.toolOpened[item.ID] = !open
			if cv.listEl != nil && cv.listEl.Valid() {
				cv.listEl.HoldPlace()
			}
			cv.notifyDirty(a)
		})
		if open {
			ui.Column().Key("step-t-det-"+item.ID).Style(
				style.Width(style.Fill),
				style.MinWidth(0),
				style.Padding(4, 6, 8, chatToolDetailPadLeft),
				style.Gap(6),
			).Children(func() {
				a.renderChatToolDetail(item)
			})
		}
	})
}

func (a *app) renderChatToolDetail(item chatStepItem) {
	_, p := curPalette()
	obj := item.inputObj
	if len(obj) == 0 {
		obj = decodeToolInputMap(item.InputRaw)
	}
	name := strings.ToLower(normalizeChatToolName(item.ToolName))
	filePath := firstStringInMap(obj, "file_path", "path", "Path", "TargetFile", "target_file")
	renderedInput := false

	switch name {
	case "bash", "shell", "exec_command", "local_shell", "run_command", "run_terminal_command":
		if cmd := firstStringInMap(obj, "command", "cmd", "CommandLine"); cmd != "" {
			renderChatMonoBox(cmd, false)
			renderedInput = true
		}
	case "edit", "edit_file", "replace_file_content", "strreplace", "str_replace", "str_replace_editor":
		o := firstStringInMap(obj, "old_string", "old_str", "Target", "TargetContent")
		n := firstStringInMap(obj, "new_string", "new_str", "Replacement", "ReplacementContent")
		if o != "" || n != "" {
			renderChatDiffBox(filePath, o, n)
			renderedInput = true
		}
	case "multiedit", "multi_replace_file_content":
		rawEdits := obj["edits"]
		if rawEdits == nil {
			rawEdits = obj["Edits"]
		}
		if rawEdits == nil {
			rawEdits = obj["ReplacementChunks"]
		}
		if arr, ok := rawEdits.([]any); ok && len(arr) > 0 {
			for i, elem := range arr {
				em, _ := elem.(map[string]any)
				ep := cmp.Or(firstStringInMap(em, "file_path", "path", "TargetFile", "target_file"), filePath)
				o := firstStringInMap(em, "old_string", "old_str", "Target", "TargetContent")
				n := firstStringInMap(em, "new_string", "new_str", "Replacement", "ReplacementContent")
				ui.Column().Key("me-"+strconv.Itoa(i)).Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
					renderChatDiffBox(ep, o, n)
				})
			}
			renderedInput = true
		}
	case "write", "write_file", "write_to_file":
		if content := firstStringInMap(obj, "content", "contents", "Content", "CodeContent"); content != "" {
			renderChatDiffBox(filePath, "", content)
			renderedInput = true
		}
	case "apply_patch":
		var col chatChangeCollector
		col.addTool(item)
		if len(col.files) > 0 {
			for fi, f := range col.files {
				for hi, h := range f.Hunks {
					ui.Column().Key(fmt.Sprintf("ap-%d-%d", fi, hi)).Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
						renderChatHunkBox(f.Path, h)
					})
				}
			}
			renderedInput = true
		}
	case "todowrite", "todo_write", "update_plan", "update_steps":
		rawList := obj["todos"]
		if rawList == nil {
			rawList = obj["plan"]
		}
		if rawList == nil {
			rawList = obj["steps"]
		}
		if todos := parseInlineTodos(rawList); len(todos) > 0 {
			renderChatInlineTodos(todos)
			renderedInput = true
		}
	}

	if !renderedInput && len(obj) > 0 {
		renderChatToolKVFields(obj, item.Summary)
	}
	// 编辑类工具已呈现红绿 Diff 且输出仅为无信息回执（如 "edited"/"ok"/标准成功回执）时隐藏冗余输出框；
	// 若包含 LSP 诊断、Hook 告警或其他补充信息，即便 IsError 为假也照常展示。
	showOutput := item.Output != "" && (item.IsError || !renderedInput || chatToolCategory(item.ToolName) != "edit" || !isTrivialEditAck(item.Output))
	if showOutput {
		outCol := style.Palette.TextMuted
		if item.IsError {
			outCol = style.Palette.Danger
		}
		ui.ScrollView().Style(
			style.Width(style.Fill),
			style.MaxHeight(220),
			style.Radius(rControl),
			style.Background(p.code),
			style.BorderWidth(hairline),
			style.BorderColor(p.line),
		).Children(func() {
			ui.Box().Style(style.Padding(8, 12)).Children(func() {
				ui.Text(clipChatText(item.Output, 4000)).Style(
					style.FontSize(fsSmall),
					style.Font(monoFont),
					style.TextColor(outCol),
					style.LineHeight(1.5),
				).Selectable()
			})
		})
	}
}

func isTrivialEditAck(out string) bool {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return true
	}
	low := strings.ToLower(trimmed)
	for _, kw := range []string{"error", "warning", "warn:", "diagnostic", "<file_diagnostics", "failed", "hook", "lint", "conflict", "rejected"} {
		if strings.Contains(low, kw) {
			return false
		}
	}
	switch low {
	case "ok", "edited", "updated", "saved", "written", "done", "success", "applied",
		"file edited", "file updated", "file written", "patch applied":
		return true
	}
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	if len(lines) <= 2 && strings.HasPrefix(low, "the file ") &&
		(strings.Contains(low, " has been updated") || strings.Contains(low, " has been created") || strings.Contains(low, " was written")) {
		return true
	}
	if strings.HasPrefix(low, "success. updated the following files:") {
		for _, ln := range lines[1:] {
			s := strings.TrimSpace(ln)
			if s == "" {
				continue
			}
			if len(s) < 3 || s[1] != ' ' || (s[0] != 'M' && s[0] != 'A' && s[0] != 'D' && s[0] != 'R') {
				return false
			}
		}
		return true
	}
	return false
}

func renderChatMonoBox(code string, isErr bool) {
	_, p := curPalette()
	fg := style.Palette.Text
	if isErr {
		fg = style.Palette.Danger
	}
	ui.ScrollView().Style(
		style.Width(style.Fill),
		style.MaxHeight(220),
		style.Radius(rControl),
		style.Background(p.code),
		style.BorderWidth(hairline),
		style.BorderColor(p.line),
	).Children(func() {
		ui.Box().Style(style.Padding(8, 12)).Children(func() {
			ui.Text(clipChatText(code, 4000)).Style(
				style.FontSize(fsSmall),
				style.Font(monoFont),
				style.TextColor(fg),
				style.LineHeight(1.5),
			).Selectable()
		})
	})
}

func renderChatHunkBox(path string, h chatChangedHunk) {
	if len(h.Lines) > 0 {
		renderChatDiffResult(path, chatDiffCached{Lines: h.Lines, Add: h.Add, Del: h.Del})
		return
	}
	renderChatDiffBox(path, h.Old, h.New)
}

func renderChatDiffBox(path, oldS, newS string) {
	renderChatDiffResult(path, computeChatLineDiff(oldS, newS))
}

func renderChatDiffResult(path string, res chatDiffCached) {
	t, p := curPalette()
	m := L()
	addBg := chatDiffAddBg(t, p)
	delBg := chatDiffDelBg(t, p)

	ui.Column().Style(
		style.Width(style.Fill),
		style.MinWidth(0),
		style.Radius(rControl),
		style.Background(p.code),
		style.BorderWidth(hairline),
		style.BorderColor(p.line),
		style.Overflow(style.Clip),
	).Children(func() {
		if path != "" {
			ui.Row().Style(
				style.Width(style.Fill),
				style.Padding(4, 8),
				style.Gap(8),
				style.Align(style.Center),
				style.BorderWidth(0, 0, hairline, 0),
				style.BorderColor(p.line),
			).Children(func() {
				smallText(path, style.Palette.TextMuted, style.Font(monoFont), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				if res.Add > 0 || res.Del > 0 {
					renderChatDiffCounts(res.Add, res.Del)
				}
			})
		}
		lines := res.Lines
		omitted := 0
		if len(lines) > 120 {
			omitted = len(lines) - 120
			lines = lines[:120]
		}
		ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(240)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(4, 0)).Children(func() {
				for i, ln := range lines {
					bg := style.Transparent
					numCol := p.faint
					prefix := " "
					numStr := ""
					switch ln.Op {
					case '+':
						bg = addBg
						numCol = p.sage
						prefix = "+"
						if ln.NewNum > 0 {
							numStr = strconv.Itoa(ln.NewNum)
						}
					case '-':
						bg = delBg
						numCol = p.gitUntracked
						prefix = "-"
						if ln.OldNum > 0 {
							numStr = strconv.Itoa(ln.OldNum)
						}
					default:
						if ln.NewNum > 0 {
							numStr = strconv.Itoa(ln.NewNum)
						}
					}
					ui.Row().Key("dl-"+strconv.Itoa(i)).Style(
						style.Width(style.Fill),
						style.Background(bg),
						style.Padding(0, 8, 0, 4),
						style.Gap(6),
						style.Align(style.Start),
					).Children(func() {
						ui.Text(numStr).Style(
							style.Width(chatDiffLineNumWidth),
							style.FontSize(fsSmall),
							style.Font(monoFont),
							style.FontFeatures("tnum"),
							style.TextColor(numCol),
							style.TextAlign(style.End),
							style.NoShrink(true),
						)
						ui.Text(prefix+" "+ln.Text).Style(
							style.FontSize(fsSmall),
							style.Font(monoFont),
							style.TextColor(style.Palette.Text),
							style.LineHeight(1.45),
							style.Grow(1),
							style.Shrink(1),
							style.MinWidth(0),
						).Selectable()
					})
				}
				if omitted > 0 {
					ui.Row().Key("dl-more").Style(style.Width(style.Fill), style.Padding(4, 8)).Children(func() {
						smallText(m.ChatDiffMoreLines(omitted), p.faint, style.Font(monoFont), style.FontFeatures("tnum"))
					})
				}
			})
		})
	})
}

func renderChatDiffCounts(add, del int) {
	_, p := curPalette()
	ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		if add > 0 {
			smallText("+"+strconv.Itoa(add), p.sage, style.Font(monoFont), style.FontFeatures("tnum"), style.NoShrink(true))
		}
		if del > 0 {
			smallText("−"+strconv.Itoa(del), p.gitUntracked, style.Font(monoFont), style.FontFeatures("tnum"), style.NoShrink(true))
		}
	})
}

func renderChatToolKVFields(obj map[string]any, skipSummary string) {
	_, p := curPalette()
	keys := make([]string, 0, len(obj))
	for k, v := range obj {
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok && (strings.TrimSpace(s) == "" || oneLine(s) == skipSummary) {
			continue
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return
	}
	sort.Strings(keys)
	ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
		for _, k := range keys {
			val := obj[k]
			var s string
			if str, ok := val.(string); ok {
				s = str
			} else if b, err := json.Marshal(val); err == nil {
				s = string(b)
			}
			ui.Row().Key("kv-"+k).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(8), style.Align(style.Start)).Children(func() {
				smallText(k, p.faint, style.Font(monoFont), style.NoShrink(true))
				ui.Text(clipChatText(s, 1500)).Style(
					style.FontSize(fsSmall),
					style.Font(monoFont),
					style.TextColor(style.Palette.TextMuted),
					style.LineHeight(1.45),
					style.Grow(1),
					style.Shrink(1),
					style.MinWidth(0),
				).Selectable()
			})
		}
	})
}

func parseChatStepTodos(toolName string, obj map[string]any) []history.TodoItem {
	if len(obj) == 0 {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "todowrite", "todo_write", "update_plan", "update_steps":
	default:
		return nil
	}
	rawList := obj["todos"]
	if rawList == nil {
		rawList = obj["plan"]
	}
	if rawList == nil {
		rawList = obj["steps"]
	}
	return parseInlineTodos(rawList)
}

func parseInlineTodos(raw any) []history.TodoItem {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]history.TodoItem, 0, len(arr))
	for _, elem := range arr {
		m, _ := elem.(map[string]any)
		content := firstStringInMap(m, "content", "step", "title", "text")
		if content == "" {
			continue
		}
		status := strings.ToLower(firstStringInMap(m, "status"))
		if status == "done" {
			status = "completed"
		}
		out = append(out, history.TodoItem{
			Content:    content,
			Status:     status,
			ActiveForm: firstStringInMap(m, "activeForm", "active_form"),
		})
	}
	return out
}

func renderChatInlineTodos(todos []history.TodoItem) {
	_, p := curPalette()
	ui.Column().Style(style.Gap(4)).Children(func() {
		for i, td := range todos {
			ic, icCol, txtCol := iconHexOutline, p.faint, style.Palette.Text
			switch td.Status {
			case "completed":
				ic, icCol, txtCol = iconCheck, p.sage, style.Palette.TextMuted
			case "in_progress":
				ic, icCol, txtCol = iconSparkles, style.Palette.Accent, style.Palette.Text
			}
			ui.Row().Key("itd-"+strconv.Itoa(i)).Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				styledIcon(ic, fsSmall, icCol)
				smallText(td.Content, txtCol, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			})
		}
	})
}

func clipChatText(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

// --- 整轮尾注：持久 +N −M 改动入口、悬停操作栏、展开改动文件卡与居中耗时细线

func (a *app) renderChatTurnFooter(termID string, cv *sessionCardView, end chatTurnEnd, hovSig *ui.Signal[bool]) {
	_, p := curPalette()
	m := L()
	copyKey := "turn:" + end.TurnID
	changedOpen := cv.changedOpen[end.TurnID]
	todoOpen := cv.todoOpen[end.TurnID]

	totalAdd, totalDel := 0, 0
	for _, f := range end.Files {
		totalAdd += f.Add
		totalDel += f.Del
	}
	todoDone := 0
	for _, td := range end.Todos {
		if td.Status == "completed" {
			todoDone++
		}
	}
	todoAllDone := len(end.Todos) > 0 && todoDone == len(end.Todos)

	ui.Column().Key("turn-foot-"+end.TurnID).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(6)).Children(func() {
		ui.Row().Key("turn-foot-bar-"+end.TurnID).Style(style.MinHeight(compactBox()), style.Gap(6), style.Align(style.Center)).Children(func() {
			if len(end.Files) > 0 {
				statBg := style.Transparent
				if changedOpen {
					statBg = p.wash
				}
				statBtn := ui.Row().Key("turn-chg-"+end.TurnID).Style(
					style.Height(compactBox()),
					style.Padding(0, 8),
					style.Gap(4),
					style.Radius(full(compactBox())),
					style.Align(style.Center),
					style.Background(statBg),
					style.Hover(style.Background(p.wash)),
					hoverColorTransition,
				).Role(ui.RoleButton).Label(m.ChatChangedFiles())
				statBtn.Children(func() {
					renderChatDiffCounts(totalAdd, totalDel)
					a.chevronIcon("chg-chev-"+end.TurnID, changedOpen, fsSmall, p.faint)
				})
				pressable(statBtn).OnClick(func() {
					if cv.changedOpen == nil {
						cv.changedOpen = map[string]bool{}
					}
					cv.changedOpen[end.TurnID] = !changedOpen
					if cv.listEl != nil && cv.listEl.Valid() {
						cv.listEl.HoldPlace()
					}
					cv.notifyDirty(a)
				})
			}

			if len(end.Todos) > 0 {
				tdBg := p.card
				if todoOpen {
					tdBg = p.wash
				}
				tdIcon, tdIconCol, tdTxtCol := iconTasks, p.faint, style.Palette.TextMuted
				if todoAllDone {
					tdIcon, tdIconCol, tdTxtCol = iconCheck, p.sage, p.sage
				}
				tdBtn := ui.Row().Key("turn-todo-"+end.TurnID).Style(
					style.Height(compactBox()),
					style.Padding(0, 8),
					style.Gap(6),
					style.Radius(full(compactBox())),
					style.Align(style.Center),
					style.Background(tdBg),
					style.BorderWidth(hairline),
					style.BorderColor(p.line),
					style.Hover(style.Background(p.wash)),
					hoverColorTransition,
				).Role(ui.RoleButton).Label(m.ChatTodoProgress(todoDone, len(end.Todos)))
				tdBtn.Children(func() {
					styledIcon(tdIcon, fsSmall, tdIconCol)
					smallText(m.ChatTodoTitle(), style.Palette.Text, style.SingleLine(true))
					smallText(fmt.Sprintf("%d/%d", todoDone, len(end.Todos)), tdTxtCol, style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.SingleLine(true))
					a.chevronIcon("todo-chev-"+end.TurnID, todoOpen, fsSmall, p.faint)
				})
				pressable(tdBtn).OnClick(func() {
					if cv.todoOpen == nil {
						cv.todoOpen = map[string]bool{}
					}
					cv.todoOpen[end.TurnID] = !todoOpen
					if cv.listEl != nil && cv.listEl.Valid() {
						cv.listEl.HoldPlace()
					}
					cv.notifyDirty(a)
				})
			}

			ui.Row().Key("turn-acts-"+end.TurnID).Style(
				style.Gap(2),
				style.Align(style.Center),
				style.Opacity(func() float32 {
					if hovSig.Get() || (cv.copiedSig != nil && cv.copiedSig.Get() == copyKey) {
						return 1
					}
					return 0
				}),
				hoverColorTransition,
			).Children(func() {
				if strings.TrimSpace(end.FullText) != "" {
					if !cv.readOnly {
						chatActionIconButton(iconReply, m.ChatActionQuote(), p.faint).Key("turn-quote-" + end.TurnID).OnClick(func() {
							a.addChatQuote(termID, cv, end.FullText)
						})
					}
					ui.DynamicOn(func() bool {
						return cv.copiedSig != nil && cv.copiedSig.Get() == copyKey
					}, func(copied bool) {
						cpIcon, cpCol, cpTip := iconCopy, p.faint, m.ChatActionCopy()
						if copied {
							cpIcon, cpCol, cpTip = iconCheck, p.sage, m.ChatActionCopied()
						}
						chatActionIconButton(cpIcon, cpTip, cpCol).Key("turn-copy-" + end.TurnID).OnClick(func() {
							a.copyChatText(cv, copyKey, end.FullText)
						})
					})
				}
				if !end.EndedAt.IsZero() {
					smallText(m.AppTime(end.EndedAt.Local()), p.faint, style.FontFeatures("tnum"), style.Margin(0, 0, 0, 4)).
						Tooltip(m.AppDateTime(end.EndedAt.Local()))
				}
			})
		})

		if len(end.Files) > 0 && changedOpen {
			a.renderChatChangedFilesCard(termID, cv, end.TurnID, end.Files)
		}
		if len(end.Todos) > 0 && todoOpen {
			a.renderChatTurnTodosCard(cv, end.TurnID, end.Todos)
		}

		if end.Worked >= 10*time.Second {
			ui.Row().Key("turn-worked-"+end.TurnID).Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center), style.Margin(4, 0, 0, 0)).Children(func() {
				ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() { hline() })
				smallText(m.ChatWorkedFor(formatChatElapsed(end.Worked)), p.faint, style.FontFeatures("tnum"), style.NoShrink(true))
				ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() { hline() })
			})
		}
	})
}

func (a *app) renderChatTurnTodosCard(cv *sessionCardView, turnID string, todos []history.TodoItem) {
	t, p := curPalette()
	m := L()
	done := 0
	for _, td := range todos {
		if td.Status == "completed" {
			done++
		}
	}
	allDone := len(todos) > 0 && done == len(todos)

	card := ui.Column().Key("todo-card-"+turnID).Style(
		style.AlignSelf(style.Start),
		style.MinWidth(sz(260)),
		style.MaxWidth(sz(440)),
		style.Radius(rCard),
		style.Background(p.raised),
		style.BorderWidth(hairline),
		style.BorderColor(p.line),
		style.Overflow(style.Clip),
		ui.Animate(chatTodoListMotion),
		style.Enter(style.Of(style.Opacity(0), style.Translate(0, -2))),
		style.Exit(style.Of(style.Collapse(true), style.Opacity(0))),
	)
	elevCard(card)
	card.Children(func() {
		head := ui.Row().Key("todo-card-head-"+turnID).Style(
			style.Width(style.Fill),
			style.Padding(6, 8),
			style.Gap(8),
			style.Align(style.Center),
			style.Background(style.Transparent),
			style.Hover(style.Background(p.wash)),
			hoverColorTransition,
		).Role(ui.RoleButton).Label(m.ChatTodoTitle())
		head.Children(func() {
			if allDone {
				styledIcon(iconCheck, fsSmall, p.sage)
				smallText(m.ChatTodoAllDone(), style.Palette.TextMuted, style.FontWeight(style.Weight(fwBody)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			} else {
				styledIcon(iconTasks, fsSmall, p.faint)
				smallText(m.ChatTodoTitle(), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			}
			pillBg, pillFg := p.wash, style.Palette.TextMuted
			if allDone {
				pillBg, pillFg = soft(t, p.sage), p.sage
			}
			ui.Row().Style(
				style.Padding(2, 6),
				style.Radius(full(sz(18))),
				style.Background(pillBg),
				style.Align(style.Center),
				style.NoShrink(true),
			).Children(func() {
				smallText(fmt.Sprintf("%d/%d", done, len(todos)), pillFg, style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.SingleLine(true))
			})
		})
		head.OnClick(func() {
			if cv != nil && cv.todoOpen != nil {
				cv.todoOpen[turnID] = false
				if cv.listEl != nil && cv.listEl.Valid() {
					cv.listEl.HoldPlace()
				}
				cv.notifyDirty(a)
			}
		})

		hline()
		ui.Column().Style(style.Width(style.Fill), style.Gap(2), style.Padding(6, 8)).Children(func() {
			for i, td := range todos {
				ic, icCol := iconHexOutline, p.faint
				rowCol := style.Palette.Text
				weight := style.Weight(fwBody)
				rowBg := style.Transparent
				switch td.Status {
				case "completed":
					ic, icCol = iconCheck, p.sage
					rowCol = style.Palette.TextMuted
				case "in_progress":
					ic, icCol = iconSparkles, style.Palette.Accent
					weight = style.Weight(fwMedium)
					rowBg = p.wash
				}
				ui.Row().Key("todo-card-item-"+strconv.Itoa(i)).Style(
					style.Width(style.Fill),
					style.Gap(8),
					style.Padding(4, 6),
					style.Radius(rRow),
					style.Background(rowBg),
					style.Align(style.Center),
				).Children(func() {
					styledIcon(ic, fsSmall, icCol)
					smallText(strconv.Itoa(i+1)+".", p.faint, style.FontFeatures("tnum"), style.NoShrink(true))
					smallText(strings.TrimSpace(td.Content), rowCol, style.FontWeight(weight), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				})
			}
		})
	})
}

func (a *app) renderChatChangedFilesCard(termID string, cv *sessionCardView, turnID string, files []chatChangedFile) {
	_, p := curPalette()
	m := L()
	cwd := ""
	if w, t := a.findTerminal(termID); w != nil && w.Path != "" {
		cwd = w.Path
	} else if t != nil {
		cwd = t.Dir
	} else if cv != nil {
		cwd = cv.historyBaseDir()
	}

	ui.Column().Key("chg-card-"+turnID).Style(
		style.Width(style.Fill),
		style.MinWidth(0),
		style.Radius(rCard),
		style.Background(p.card),
		style.BorderWidth(hairline),
		style.BorderColor(p.line),
		style.Overflow(style.Clip),
	).Children(func() {
		for i, f := range files {
			file := f
			fkey := turnID + "|" + file.Path
			open := cv.changedFileOpen[fkey]
			rel := file.Path
			if cwd != "" && filepath.IsAbs(file.Path) {
				if r, err := filepath.Rel(cwd, file.Path); err == nil && !strings.HasPrefix(r, "..") {
					rel = r
				}
			}
			dir, base := filepath.Split(rel)
			dir = strings.TrimSuffix(dir, "/")

			if i > 0 {
				hline()
			}
			ui.Column().Key("chg-f-"+strconv.Itoa(i)).Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
				row := ui.Row().Key("chg-row-"+strconv.Itoa(i)).Style(
					style.Width(style.Fill),
					style.Height(sz(28)),
					style.Padding(0, 6, 0, 8),
					style.Gap(6),
					style.Align(style.Center),
					style.Background(style.Transparent),
					style.Hover(style.Background(p.wash)),
					hoverColorTransition,
				)
				row.Children(func() {
					toggle := ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Height(sz(28)), style.Gap(6), style.Align(style.Center)).
						Role(ui.RoleButton).Label(base)
					toggle.Children(func() {
						a.chevronIcon("chg-f-chev-"+fkey, open, fsSmall, p.faint)
						smallText(base, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
						if dir != "" {
							smallText(dir, p.faint, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						} else {
							ui.Spacer()
						}
						renderChatDiffCounts(file.Add, file.Del)
					})
					toggle.OnClick(func() {
						if cv.changedFileOpen == nil {
							cv.changedFileOpen = map[string]bool{}
						}
						cv.changedFileOpen[fkey] = !open
						if cv.listEl != nil && cv.listEl.Valid() {
							cv.listEl.HoldPlace()
						}
						cv.notifyDirty(a)
					})

					if abs := a.resolveChatFilePathFor(termID, cv, file.Path); abs != "" {
						chatActionIconButton(iconOpen, m.ChatOpenFile(), p.faint).Key("chg-open-" + strconv.Itoa(i)).OnClick(func() {
							a.openChangedChatFileFor(termID, cv, abs, file.FirstLine)
						})
					}
				})

				if open && len(file.Hunks) > 0 {
					ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Padding(2, 8, 8, 8), style.Gap(6)).Children(func() {
						for hi, h := range file.Hunks {
							ui.Column().Key("chg-h-"+strconv.Itoa(hi)).Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
								renderChatHunkBox("", h)
							})
						}
					})
				}
			})
		}
	})
}

func (a *app) resolveChatFilePath(termID, p string) string {
	return a.resolveChatFilePathFor(termID, nil, p)
}

func (a *app) resolveChatFilePathFor(termID string, cv *sessionCardView, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	w, t := a.findTerminal(termID)
	// 优先以终端实际工作目录解析相对路径，子包终端不再误落到仓库根；只读历史视图回退会话记录的 Cwd。
	baseDir := ""
	if t != nil && t.Dir != "" {
		baseDir = t.Dir
	} else if w != nil && w.Path != "" {
		baseDir = w.Path
	} else if cv != nil {
		baseDir = cv.historyBaseDir()
	}
	if !filepath.IsAbs(p) && baseDir != "" {
		p = filepath.Join(baseDir, p)
	}
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		return ""
	}
	if a.remoteHost() {
		if w == nil {
			w = a.workspaceContainingPath(p)
		}
		if w == nil || w.Path == "" {
			return ""
		}
		if _, ok := relInside(w.Path, p); !ok {
			return ""
		}
	}
	return p
}

func (a *app) workspaceContainingPath(absPath string) *workspace {
	absPath = filepath.Clean(absPath)
	var best *workspace
	bestLen := -1
	for i := range a.workspaces {
		w := &a.workspaces[i]
		if w.Path == "" {
			continue
		}
		if _, ok := relInside(w.Path, absPath); ok && len(w.Path) > bestLen {
			best = w
			bestLen = len(w.Path)
		}
	}
	return best
}

func (a *app) openChangedChatFile(termID, absPath string, line int) {
	a.openChangedChatFileFor(termID, nil, absPath, line)
}

func (a *app) openChangedChatFileFor(termID string, cv *sessionCardView, absPath string, line int) {
	if absPath == "" {
		return
	}
	absPath = filepath.Clean(absPath)
	// 只读历史视图或无 linkCard 回退链路点击目录芯片时，在文件栏定位或交由访达打开，不误建报错文件标签。
	if !a.remoteHost() {
		if exists, isDir := a.localChatPathInfo(absPath); exists && isDir {
			w, _ := a.findTerminal(termID)
			if w == nil || !inDir(absPath, w.Path) {
				w = a.workspaceContainingPath(absPath)
			}
			if w != nil && inDir(absPath, w.Path) {
				a.focusWorkspaceSurface(w)
				a.revealInFiles(w, absPath)
				a.markDirty()
				return
			}
			if err := mygo.Shell.OpenPath(absPath); err != nil {
				a.err = errtext.Text(err)
			}
			return
		}
	}
	// 对话中点击本地图片 / SVG / 视频路径默认走近全屏浮层预览，不新开标签页、不打断当前对话；
	// 浮层右上角仍提供「在新标签打开」入口。代码 / Markdown / HTML 或带行号定位仍走文件标签页。
	if line == 0 && !a.remoteHost() && (isImagePath(absPath) || isSVG(absPath) || isVideoPath(absPath)) && a.localChatFileExists(absPath) {
		a.openLocalMediaLightbox(absPath, func() {
			a.openChatFileTab(termID, cv, absPath, 0)
		})
		if termID != "" && a.discView.open {
			a.discView.ownerKey = "term:" + termID
		}
		return
	}
	a.openChatFileTab(termID, cv, absPath, line)
}

func (a *app) openChatFileTab(termID string, cv *sessionCardView, absPath string, line int) {
	w, _ := a.findTerminal(termID)
	if absPath == "" {
		return
	}
	absPath = filepath.Clean(absPath)
	if w != nil && w.Path != "" {
		if _, ok := relInside(w.Path, absPath); ok {
			a.openFileFrom(w, absPath, line, [2]int{}, termID)
			return
		}
	}
	if w == nil {
		if targetW := a.workspaceContainingPath(absPath); targetW != nil {
			// 在讨论室/机器人页面查看关联工作区的历史子标签时，直接把文件挂入当前讨论室标签条，不强行跳出讨论室。
			if roomKey := a.activeDiscKey(); roomKey != "" {
				var discWS *workspace
				if st := a.disc.tabStates[roomKey]; st != nil {
					if sub, ok := a.activeDiscSubTab(st); ok && sub.wsID != "" {
						discWS = a.workspace(sub.wsID)
					}
				}
				if discWS == nil {
					discWS = a.discWorkspaceObj(a.discDetailFor(roomKey))
				}
				if discWS != nil && discWS.ID == targetW.ID {
					a.openFileFrom(targetW, absPath, line, [2]int{}, "")
					a.markDirty()
					return
				}
			}
			a.focusWorkspaceSurface(targetW)
			a.openFileFrom(targetW, absPath, line, [2]int{}, "")
			a.markDirty()
			return
		}
	}
	if a.remoteHost() {
		return
	}
	// 工作区外路径走非持久化预览板，避免把外部文件写入常驻工作区标签与 ui.json。
	a.openPreviewFile(absPath, line, [2]int{})
}

func (a *app) copyChatText(cv *sessionCardView, key, text string) {
	if cv == nil || text == "" {
		return
	}
	writeClipboard(text)
	cv.copiedKey = key
	if cv.copiedSig != nil {
		cv.copiedSig.Set(key)
	}
	if cv.copiedStop != nil {
		cv.copiedStop()
		cv.copiedStop = nil
	}
	if c := a.uiContext(); c != nil {
		cv.copiedStop = c.After(chatCopyFeedbackDur, func() {
			cv.copiedStop = nil
			if cv.copiedKey == key {
				cv.copiedKey = ""
				if cv.copiedSig != nil {
					cv.copiedSig.Set("")
				}
			}
		})
	}
}

func (a *app) addChatQuote(termID string, cv *sessionCardView, text string) {
	if cv == nil {
		return
	}
	snippet := clipChatText(oneLine(text), 200)
	if snippet == "" {
		return
	}
	if len(cv.comp.cites) >= 3 {
		cv.comp.cites = slices.Clone(cv.comp.cites[len(cv.comp.cites)-2:])
	}
	cv.comp.cites = append(slices.Clone(cv.comp.cites), snippet)
	cv.bumpComp()
	if in := cv.comp.inputEl; in != nil && in.Valid() {
		in.Focus()
	}
}
