package files

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxHits 是一次检索最多收多少处命中，够用来定位，再多界面也看不过来。
	MaxHits = 2000
	// hitTextMax 是一处命中所在行最多保留的字节数。
	hitTextMax = 240
	// batchEvery 是检索中途把结果交给界面的间隔。
	batchEvery = 60 * time.Millisecond
)

// Query 是一次全文检索。Include、Exclude 是逗号分隔的 glob，见 matchGlob。
type Query struct {
	Text      string
	MatchCase bool
	Regex     bool
	Include   string
	Exclude   string
	Dir       string // 只搜这个目录（相对 Root）下的文件，为空时搜整个清单
}

// InDir 报告 rel 是否在 q.Dir 下面；Dir 为空时都算。
func (q Query) InDir(rel string) bool {
	return q.Dir == "" || rel == q.Dir || strings.HasPrefix(rel, q.Dir+string(filepath.Separator))
}

// Hit 是一行里的命中：Line 从 0 起；Spans 是命中在 Text 里的字节范围。
type Hit struct {
	Path  string // 相对清单的 Root
	Line  int
	Text  string
	Spans [][2]int
}

// Compile 把检索词编译成正则：不是正则模式时按字面匹配；不区分大小写时加 (?i)。
func (q Query) Compile() (*regexp.Regexp, error) {
	expr := q.Text
	if !q.Regex {
		expr = regexp.QuoteMeta(expr)
	}
	if !q.MatchCase {
		expr = "(?i)" + expr
	}
	return regexp.Compile(expr)
}

// Search 在清单的文件里检索，按清单顺序（路径顺序）逐个读文件。overlay 是打开着、有未保存改动的文件
// （相对路径 → 编辑器里的文本），搜它们的内容而不是磁盘上的。二进制和超过 ReadOnlySize 的文件跳过。
// 结果每 batchEvery 交给 emit 一批（在调用 Search 的 goroutine 里），最后一批在返回前交出。
// ctx 取消时尽快返回。返回是否因为命中太多而没搜完。
func Search(ctx context.Context, l *List, q Query, overlay map[string]string, emit func([]Hit)) (truncated bool, err error) {
	if q.Text == "" || l == nil {
		return false, nil
	}
	re, err := q.Compile()
	if err != nil {
		return false, err
	}
	atPosRe := compileAtPosRegexp(re)
	multiline := queryCanMatchNewline(q)
	include, exclude := splitGlobs(q.Include), splitGlobs(q.Exclude)
	var batch []Hit
	total := 0
	last := time.Now()
	flush := func() {
		if len(batch) > 0 {
			emit(batch)
			batch = nil
		}
		last = time.Now()
	}
	defer flush()
	for _, rel := range l.Files {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if !q.InDir(rel) || len(include) > 0 && !anyGlob(include, rel) || anyGlob(exclude, rel) {
			continue
		}
		text, ok := overlay[rel]
		if !ok {
			b, err := readSearchable(filepath.Join(l.Root, rel))
			if err != nil || b == nil {
				continue
			}
			text = string(b)
		}
		var hits []Hit
		if multiline {
			hits = searchTextMultiline(ctx, rel, text, re, atPosRe, MaxHits-total)
		} else {
			hits = searchText(ctx, rel, text, re, atPosRe, MaxHits-total)
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		batch = append(batch, hits...)
		total += len(hits)
		if total >= MaxHits {
			return true, nil
		}
		if time.Since(last) >= batchEvery {
			flush()
		}
	}
	return false, nil
}

// readSearchable 读要检索的文件，太大或二进制时返回 nil。
func readSearchable(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > ReadOnlySize {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil || IsBinary(b) {
		return nil, err
	}
	return b, nil
}

// searchText 按行找出 text 里的命中，同一行的合成一条；最多 limit 条。
func searchText(ctx context.Context, rel, text string, re, atPosRe *regexp.Regexp, limit int) []Hit {
	if limit <= 0 || text == "" {
		return nil
	}
	var out []Hit
	for line, lineStart := 0, 0; lineStart < len(text) && len(out) < limit; line++ {
		if line&1023 == 0 && ctx.Err() != nil {
			return out
		}
		end, nextStart := len(text), len(text)
		if nl := strings.IndexByte(text[lineStart:], '\n'); nl >= 0 {
			end = lineStart + nl
			nextStart = end + 1
		}
		// 逐行剥离行尾 \r 再匹配，既避免 CRLF 行尾正则命中被截掉高亮，也避免单行海量匹配耗尽全局上限丢掉后续行。
		bodyFull := strings.TrimRight(text[lineStart:end], "\r")
		lineStart = nextStart
		body, spans, ok := searchMatchLine(ctx, bodyFull, re, atPosRe)
		if !ok {
			continue
		}
		out = append(out, Hit{Path: rel, Line: line, Text: body, Spans: spans})
	}
	return out
}

// searchMatchLine 在单行文本中查找非空匹配，对超长行保持 O(1) 额外内存并响应取消信号。
func searchMatchLine(ctx context.Context, bodyFull string, re, atPosRe *regexp.Regexp) (string, [][2]int, bool) {
	if bodyFull == "" {
		return "", nil, false
	}
	if len(bodyFull) <= hitTextMax {
		matches := re.FindAllStringIndex(bodyFull, -1)
		var spans [][2]int
		for _, m := range matches {
			if m[0] < m[1] {
				spans = append(spans, [2]int{m[0], m[1]})
			}
		}
		if len(spans) == 0 {
			return "", nil, false
		}
		return bodyFull, spans, true
	}

	firstStart, firstEnd, ok := findNextMatchInContext(ctx, bodyFull, 0, len(bodyFull), re, atPosRe)
	if !ok {
		return "", nil, false
	}
	body := cutUTF8AtLeast(bodyFull, max(hitTextMax, firstEnd), firstEnd)
	if firstEnd >= len(body) {
		return body, [][2]int{{firstStart, firstEnd}}, true
	}
	// 多保留 1 个后续码点作为右边界上下文，避免把截断位置误判成行尾 $ 或词边界 \b。
	prefix := bodyFull[:nextRuneEnd(bodyFull, len(body))]
	var spans [][2]int
	for _, m := range re.FindAllStringIndex(prefix, -1) {
		if m[0] == m[1] {
			continue
		}
		if m[0] >= len(body) {
			break
		}
		if m[1] <= len(body) {
			spans = append(spans, [2]int{m[0], m[1]})
		}
	}
	if len(spans) == 0 {
		spans = [][2]int{{firstStart, firstEnd}}
	}
	return body, spans, true
}

// compileAtPosRegexp 仅在原正则包含左侧零宽断言（^/\A/\b/\B）时，构造带 1 码点前文锚定的复核正则；
// 无左侧断言的正则不受切片起点影响，返回 nil 直接走快路径。
func compileAtPosRegexp(re *regexp.Regexp) *regexp.Regexp {
	expr := re.String()
	parsed, err := syntax.Parse(expr, syntax.Perl)
	if err != nil || !syntaxNeedsLeftContext(parsed) {
		return nil
	}
	atPos, err := regexp.Compile(`\A(?s:.)(` + expr + `)`)
	if err != nil {
		return nil
	}
	return atPos
}

func syntaxNeedsLeftContext(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpBeginText, syntax.OpBeginLine, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return true
	}
	for _, sub := range re.Sub {
		if syntaxNeedsLeftContext(sub) {
			return true
		}
	}
	return false
}

// findNextMatchInContext 在 text 中查找起点位于 [from, maxStart) 内的下一个非空匹配。
// 正则含左侧零宽断言且 pos > 0 时，用 atPosRe 在真实 1 码点前文下精确校验起点匹配，
// 既消除切片伪边界（如 ^/\b）误判，又避免贪婪正则从前文吞字符丢弃相邻匹配（如 (?s)..）。
func findNextMatchInContext(ctx context.Context, text string, from, maxStart int, re, atPosRe *regexp.Regexp) (int, int, bool) {
	if from < 0 {
		from = 0
	}
	if maxStart > len(text) {
		maxStart = len(text)
	}
	pos := from
	for steps := 0; pos < maxStart; steps++ {
		if steps&4095 == 0 && ctx.Err() != nil {
			return 0, 0, false
		}
		if pos > 0 && atPosRe != nil {
			winStart := prevRuneStart(text, pos)
			wantStart := pos - winStart
			sub := atPosRe.FindStringSubmatchIndex(text[winStart:])
			if sub != nil && sub[2] == wantStart {
				if sub[2] < sub[3] {
					return pos, winStart + sub[3], true
				}
				// pos 处真实命中为空串，跳过当前码点防止死循环。
				pos = nextRuneEnd(text, pos)
				continue
			}
		}
		m := re.FindStringIndex(text[pos:])
		if m == nil {
			return 0, 0, false
		}
		absStart, absEnd := pos+m[0], pos+m[1]
		if absStart >= maxStart {
			return 0, 0, false
		}
		if m[0] == 0 && pos > 0 && atPosRe != nil {
			// atPosRe 已确认 pos 处无真实非空命中，此处 m[0]==0 仅由切片伪边界触发，推进 1 码点。
			pos = nextRuneEnd(text, pos)
			continue
		}
		if absStart < absEnd {
			return absStart, absEnd, true
		}
		pos = nextRuneEnd(text, absStart)
	}
	return 0, 0, false
}

// searchTextMultiline 支持含 \n 或 (?s) 的跨行检索，按行推进避免单行密集匹配吞掉后续行。
func searchTextMultiline(ctx context.Context, rel, text string, re, atPosRe *regexp.Regexp, limit int) []Hit {
	if limit <= 0 || text == "" {
		return nil
	}
	if strings.ContainsRune(text, '\r') {
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	var out []Hit
	line, lineStart, searchPos := 0, 0, 0
	for steps := 0; searchPos < len(text) && len(out) < limit; steps++ {
		if steps&1023 == 0 && ctx.Err() != nil {
			return out
		}
		absStart, absEnd, ok := findNextMatchInContext(ctx, text, searchPos, len(text), re, atPosRe)
		if !ok {
			break
		}
		for {
			nl := strings.IndexByte(text[lineStart:], '\n')
			if nl < 0 || lineStart+nl >= absStart {
				break
			}
			lineStart += nl + 1
			line++
		}
		end, nextStart := len(text), len(text)
		if nl := strings.IndexByte(text[lineStart:], '\n'); nl >= 0 {
			end = lineStart + nl
			nextStart = end + 1
		}
		bodyFull := strings.TrimRight(text[lineStart:end], "\r")
		lineEnd := lineStart + len(bodyFull)
		s := absStart - lineStart
		e := min(absEnd, lineEnd) - lineStart
		nextPos := nextStart
		if s < e {
			body := cutUTF8AtLeast(bodyFull, max(hitTextMax, e), e)
			visEnd := lineStart + len(body)
			spans := [][2]int{{s, e}}
			lastEnd := absEnd
			// 同行剩余可视范围内继续收集其余非空命中（含相邻匹配与行末跨行命中的本行可见段）。
			for cur := absEnd; cur < visEnd; {
				ns, ne, ok := findNextMatchInContext(ctx, text, cur, visEnd, re, atPosRe)
				if !ok {
					break
				}
				clampedEnd := min(ne, lineEnd)
				if clampedEnd <= visEnd && ns < clampedEnd {
					spans = append(spans, [2]int{ns - lineStart, clampedEnd - lineStart})
					lastEnd = ne
				}
				cur = ne
			}
			out = append(out, Hit{Path: rel, Line: line, Text: body, Spans: spans})
			if lastEnd > nextPos {
				nextPos = lastEnd
			}
		}
		lineStart = nextStart
		line++
		searchPos = nextPos
	}
	return out
}

func queryCanMatchNewline(q Query) bool {
	if !q.Regex {
		return strings.ContainsRune(q.Text, '\n')
	}
	expr := q.Text
	if !q.MatchCase {
		expr = "(?i)" + expr
	}
	parsed, err := syntax.Parse(expr, syntax.Perl)
	if err != nil {
		return false
	}
	return syntaxCanMatchNewline(parsed)
}

func syntaxCanMatchNewline(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpAnyChar:
		return true
	case syntax.OpLiteral:
		return slices.Contains(re.Rune, '\n')
	case syntax.OpCharClass:
		for i := 0; i+1 < len(re.Rune); i += 2 {
			if re.Rune[i] <= '\n' && '\n' <= re.Rune[i+1] {
				return true
			}
		}
		return false
	}
	for _, sub := range re.Sub {
		if syntaxCanMatchNewline(sub) {
			return true
		}
	}
	return false
}

// cutUTF8 把 s 截到不超过 n 字节，不切开多字节字符。
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// cutUTF8AtLeast 在不丢弃首个命中（minN）的前提下尽量对齐到 UTF-8 字符边界。
func cutUTF8AtLeast(s string, n, minN int) string {
	out := cutUTF8(s, n)
	if len(out) < minN && minN <= len(s) {
		return s[:minN]
	}
	return out
}

func prevRuneStart(s string, i int) int {
	if i <= 0 {
		return 0
	}
	_, size := utf8.DecodeLastRuneInString(s[:i])
	if size <= 0 {
		return i - 1
	}
	return i - size
}

func nextRuneEnd(s string, i int) int {
	if i >= len(s) {
		return len(s)
	}
	_, size := utf8.DecodeRuneInString(s[i:])
	if size <= 0 {
		return i + 1
	}
	return i + size
}

func splitGlobs(s string) []string {
	var out []string
	for g := range strings.SplitSeq(s, ",") {
		if g = strings.TrimSpace(g); g != "" {
			out = append(out, g)
		}
	}
	return out
}

func anyGlob(globs []string, rel string) bool {
	for _, g := range globs {
		if matchGlob(g, rel) {
			return true
		}
	}
	return false
}

// matchGlob 判断相对路径是否符合 glob：
//   - 以 / 结尾的是目录，路径在它下面就算（"internal/app/"）
//   - 不含 / 的和路径里任一段比（"*.go" 比文件名，"testdata" 比各级目录名），开头的 **/ 去掉后同理
//   - 其余和整个路径比，或者路径在这个目录下面
func matchGlob(g, rel string) bool {
	rel = filepath.ToSlash(rel)
	g = strings.TrimPrefix(filepath.ToSlash(g), "./")
	if strings.HasSuffix(g, "/") {
		return strings.HasPrefix(rel, g)
	}
	if rest, ok := strings.CutPrefix(g, "**/"); ok && !strings.Contains(rest, "/") {
		g = rest
	}
	if !strings.Contains(g, "/") {
		for seg := range strings.SplitSeq(rel, "/") {
			if ok, _ := filepath.Match(g, seg); ok {
				return true
			}
		}
		return false
	}
	if ok, _ := filepath.Match(g, rel); ok {
		return true
	}
	return strings.HasPrefix(rel, strings.TrimSuffix(g, "/")+"/")
}
