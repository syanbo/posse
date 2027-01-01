package agent

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// ScratchRoots 定义自动放行允许写入的临时目录、讨论目录根及机器人级只读策略（测试与 daemon 可直接注入）。
type ScratchRoots struct {
	TmpDir             string   // 默认 "/tmp"
	NotesDir           string   // 默认 os.Getenv("POSSE_NOTES")
	DiscussionsDir     string   // 可选直接覆盖；为空时取 filepath.Join(NotesDir, "discussions")
	TaskID             string   // 可选任务 ID（默认 os.Getenv("POSSE_TASK_ID")），用于放行 $POSSE_NOTES/tasks/<TaskID>/ 报告写入
	ScheduleID         string   // 可选定时任务 ID（默认 os.Getenv("POSSE_SCHEDULE_ID")），用于放行 $POSSE_NOTES/schedules/<ScheduleID>/ 报告写入（含复用会话）
	ScheduleMemoryFile string   // 可选定时任务跨运行记忆文件（默认 os.Getenv("POSSE_SCHEDULE_MEMORY")），仅放行读取自身 schedules/<ScheduleID>/memory.md
	PosseHome          string   // 可选 POSSE_HOME（默认 os.Getenv("POSSE_HOME")），非空时锚定记忆文件必须位于其下
	ReadOnlyHosts      []string // 允许 curl /api/0/ 只读查询的域名白名单（默认空 = 不放行任何 curl）
	TrustedScripts     []string // 主人显式信任的脚本绝对路径或目录（目录以 / 结尾）
	AllowedMCPServers  []string // 允许在 ask/readonly 下免审批放行的 MCP server 名称白名单（默认空 = 全部拦）
	BoundLarkChatID    string   // 当前终端绑定的飞书群/单聊 chat_id（由常驻进程权威解析，仅放行读取本群消息）
}

// DefaultScratchRoots 返回当前进程环境下的默认临时目录、讨论/任务笔记目录根及飞书 worker 注入的只读白名单策略。
func DefaultScratchRoots() ScratchRoots {
	return ScratchRoots{
		TmpDir:             "/tmp",
		NotesDir:           strings.TrimSpace(os.Getenv("POSSE_NOTES")),
		TaskID:             strings.TrimSpace(os.Getenv("POSSE_TASK_ID")),
		ScheduleID:         strings.TrimSpace(os.Getenv("POSSE_SCHEDULE_ID")),
		ScheduleMemoryFile: strings.TrimSpace(os.Getenv("POSSE_SCHEDULE_MEMORY")),
		PosseHome:          strings.TrimSpace(os.Getenv("POSSE_HOME")),
		ReadOnlyHosts:      splitEnvList(os.Getenv("POSSE_LARK_READONLY_HOSTS"), ","),
		TrustedScripts:     splitEnvList(os.Getenv("POSSE_LARK_TRUSTED_SCRIPTS"), ":"),
		AllowedMCPServers:  splitEnvList(os.Getenv("POSSE_LARK_ALLOWED_MCP_SERVERS"), ","),
	}
}

var mcpServerNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// CleanMCPServerNames 校验并清洗允许免审批放行的 MCP server 白名单（拒绝通配符与非法字符）。
func CleanMCPServerNames(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	var out []string
	seen := map[string]bool{}
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !mcpServerNameRe.MatchString(s) {
			return nil, false
		}
		low := strings.ToLower(s)
		if seen[low] {
			continue
		}
		seen[low] = true
		out = append(out, s)
	}
	return out, true
}

// CleanPluginIDs 校验并清洗允许外部/只读机器人经 plugin.cliExec 调用的插件 ID 白名单（精确匹配，禁止通配符）。
func CleanPluginIDs(raw []string) ([]string, bool) {
	return CleanMCPServerNames(raw)
}

// IsAllowedPluginID 报告 pluginID 是否命中机器人显式配置的插件白名单（大小写不敏感精确匹配）。
func IsAllowedPluginID(pluginID string, allowedPlugins []string) bool {
	pluginID = strings.TrimSpace(pluginID)
	if pluginID == "" || len(allowedPlugins) == 0 {
		return false
	}
	for _, a := range allowedPlugins {
		if strings.EqualFold(strings.TrimSpace(a), pluginID) {
			return true
		}
	}
	return false
}

// IsAllowedMCPToolCall 判断当前 MCP 工具调用是否命中机器人显式配置的 MCP server 白名单。
// Antigravity 支持 Lazy（call_mcp_tool + args.ServerName）与 Eager（mcp_<server>_<tool>）；
// Claude 支持 mcp__<server>__<tool>。未命中或白名单为空一律返回 false。
func IsAllowedMCPToolCall(agentName, toolName string, args map[string]any, allowedServers []string) bool {
	if len(allowedServers) == 0 || toolName == "" {
		return false
	}
	allowed := make([]string, 0, len(allowedServers))
	for _, s := range allowedServers {
		s = strings.TrimSpace(s)
		if mcpServerNameRe.MatchString(s) {
			allowed = append(allowed, strings.ToLower(s))
		}
	}
	if len(allowed) == 0 {
		return false
	}
	switch NormalizeName(agentName) {
	case "antigravity":
		if toolName == "call_mcp_tool" {
			srv, _ := args["ServerName"].(string)
			srv = strings.ToLower(strings.TrimSpace(srv))
			if srv == "" {
				return false
			}
			for _, a := range allowed {
				if srv == a {
					return true
				}
			}
			return false
		}
		lowTool := strings.ToLower(toolName)
		if strings.HasPrefix(lowTool, "mcp_") {
			rest := strings.TrimPrefix(lowTool, "mcp_")
			for _, a := range allowed {
				if strings.HasPrefix(rest, a+"_") && len(rest) > len(a)+1 {
					return true
				}
			}
		}
		return false
	case "claude":
		lowTool := strings.ToLower(toolName)
		if !strings.HasPrefix(lowTool, "mcp__") {
			return false
		}
		rest := strings.TrimPrefix(lowTool, "mcp__")
		sep := strings.Index(rest, "__")
		if sep <= 0 || sep+2 >= len(rest) {
			return false
		}
		srv := rest[:sep]
		for _, a := range allowed {
			if srv == a {
				return true
			}
		}
		return false
	case "grok":
		// Grok 原生将 MCP 工具命名为 <server>__<tool>，兼容 Claude 风格的 mcp__<server>__<tool> 以及封装调用 MCPTool/CallMcpTool。
		if toolName == "MCPTool" || toolName == "CallMcpTool" || toolName == "call_mcp_tool" {
			for _, key := range []string{"server", "server_name", "serverName", "ServerName"} {
				if srv, ok := args[key].(string); ok {
					srv = strings.ToLower(strings.TrimSpace(srv))
					for _, a := range allowed {
						if srv != "" && srv == a {
							return true
						}
					}
				}
			}
			return false
		}
		lowTool := strings.ToLower(toolName)
		rest := strings.TrimPrefix(lowTool, "mcp__")
		sep := strings.Index(rest, "__")
		if sep <= 0 || sep+2 >= len(rest) {
			return false
		}
		srv := rest[:sep]
		for _, a := range allowed {
			if srv == a {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func validScratchTaskID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func splitEnvList(raw, sep string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, sep) {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// NormalizeShellLine 仅把「未转义空白 + 反斜杠 + LF」形式的续行按 shell 语义规整为单个前导空白；
// 反斜杠紧贴前一个字符的续行、单引号内续行、转义反斜杠后的换行以及任何 \r（含 CRLF）均保留原字符以便后续拒绝。
func NormalizeShellLine(cmdLine string) string {
	var b strings.Builder
	b.Grow(len(cmdLine))
	var quote byte
	prevWasSpace := false
	for i := 0; i < len(cmdLine); i++ {
		ch := cmdLine[i]
		if quote == '\'' {
			b.WriteByte(ch)
			if ch == '\'' {
				quote = 0
			}
			prevWasSpace = false
			continue
		}
		if ch == '\\' {
			if prevWasSpace && i+1 < len(cmdLine) && cmdLine[i+1] == '\n' {
				i++
				prevWasSpace = true
				continue
			}
			if i+1 < len(cmdLine) {
				b.WriteByte(ch)
				i++
				b.WriteByte(cmdLine[i])
				prevWasSpace = false
				continue
			}
		}
		if quote == 0 && (ch == '\'' || ch == '"') {
			quote = ch
			prevWasSpace = false
		} else if quote == '"' && ch == '"' {
			quote = 0
			prevWasSpace = false
		} else {
			prevWasSpace = ch == ' ' || ch == '\t'
		}
		b.WriteByte(ch)
	}
	return strings.TrimSpace(b.String())
}

// HasUnsafeShellSyntax 检查规整后的命令行是否仍包含裸换行、回车（含 CRLF）、NUL、反引号、命令替换或进程替换。
func HasUnsafeShellSyntax(normalized string) bool {
	if normalized == "" {
		return true
	}
	return strings.ContainsAny(normalized, "\n\r\x00`") ||
		strings.Contains(normalized, "$(") ||
		strings.Contains(normalized, "<(") ||
		strings.Contains(normalized, ">(")
}

type shellSegmentOp struct {
	text   string
	nextOp string // 紧随本段之后的连接符："&&"、"||"、";"、"|"、"|&" 或 ""
}

// IsSafeReadOnlyCommandLineWithRoots 使用指定 ScratchRoots 判断 shell 命令行是否安全只读。
func IsSafeReadOnlyCommandLineWithRoots(cmdLine string, roots ScratchRoots) bool {
	return IsSafeReadOnlyCommandLineWithBaseDir(cmdLine, "", roots)
}

// IsSafeReadOnlyCommandLineWithBaseDir 在指定工作目录 baseDir 下判断 shell 命令行是否安全只读。
func IsSafeReadOnlyCommandLineWithBaseDir(cmdLine, baseDir string, roots ScratchRoots) bool {
	unapproved, ok := NonReadOnlySegmentsWithBaseDir(cmdLine, baseDir, roots)
	return ok && len(unapproved) == 0
}

// NonReadOnlySegmentsWithRoots 切分命令行并结合前序 `cd <安全目录> &&` 上下文过滤已证明安全的只读段，
// 返回仍需人工审批的原始命令段切片；语法不安全或切分失败时返回 ok=false。
func NonReadOnlySegmentsWithRoots(cmdLine string, roots ScratchRoots) ([]string, bool) {
	return NonReadOnlySegmentsWithBaseDir(cmdLine, "", roots)
}

// NonReadOnlySegmentsWithBaseDir 在指定工作目录 baseDir 下切分命令行并过滤已证明安全的只读段。
// baseDir 为空时回退 defaultSensitiveBaseDir()；常驻进程等自身 cwd 为 ~/.posse 的调用方必须显式传入终端工作目录。
func NonReadOnlySegmentsWithBaseDir(cmdLine, baseDir string, roots ScratchRoots) ([]string, bool) {
	normalized := NormalizeShellLine(cmdLine)
	if HasUnsafeShellSyntax(normalized) {
		if isSafeTrustedScriptHeredoc(cmdLine, roots) ||
			isSafePosseSandboxHeredoc(cmdLine) ||
			isSafePosseReportHeredoc(cmdLine, baseDir, roots) {
			return nil, true
		}
		return nil, false
	}
	segs, ok := splitShellSegmentsWithOps(normalized)
	if !ok || len(segs) == 0 {
		return nil, false
	}
	var unapproved []string
	cwdInScratch := false
	inPipeline := false
	initBase := strings.TrimSpace(baseDir)
	if initBase == "" {
		initBase = defaultSensitiveBaseDir()
	}
	// 跟踪前序 cd 可能抵达的工作目录集合（支持 &&、;、||），避免 cd 切到主目录或其子目录后借相对路径绕过敏感读拦截。
	cwdCandidates := []string{initBase}
	cwdUnknown := false
	for _, seg := range segs {
		isPipeNext := seg.nextOp == "|" || seg.nextOp == "|&"
		segCwdSafe := cwdInScratch
		if !isSafeReadOnlySegmentInContext(seg.text, roots, segCwdSafe, cwdCandidates, cwdUnknown) {
			unapproved = append(unapproved, seg.text)
			if !inPipeline && !isPipeNext {
				cwdInScratch = false
			}
		} else if !inPipeline && !isPipeNext {
			if cdSafe, isCD := classifyScratchCD(seg.text, roots); isCD {
				cwdInScratch = cdSafe && seg.nextOp == "&&"
				nextDirs, ok := resolveCDTargets(seg.text, cwdCandidates, roots)
				if !ok {
					cwdUnknown = true
				} else if seg.nextOp == "&&" {
					cwdCandidates = nextDirs
				} else {
					// `;` 或 `||` 后续段可能位于旧目录或新目录，合并两套候选保守校验
					cwdCandidates = mergeDirCandidates(cwdCandidates, nextDirs)
				}
			}
		}
		inPipeline = isPipeNext
	}
	return unapproved, true
}

func classifyScratchCD(seg string, roots ScratchRoots) (safeDir bool, isCD bool) {
	toks, redirs, ok := parseShellSegment(seg, true)
	if !ok || len(toks) == 0 {
		return false, false
	}
	cmd, ok := resolveTrustedCommand(toks[0])
	if !ok || cmd != "cd" {
		return false, false
	}
	if len(redirs) > 0 || len(toks) != 2 || strings.HasPrefix(toks[1].val, "-") {
		return false, true
	}
	return isSafeScratchDirToken(toks[1], true, roots), true
}

func splitShellSegmentsWithOps(s string) ([]shellSegmentOp, bool) {
	var segs []shellSegmentOp
	var cur strings.Builder
	var quote byte
	emit := func(op string) bool {
		t := strings.TrimSpace(cur.String())
		cur.Reset()
		if t == "" {
			return false
		}
		segs = append(segs, shellSegmentOp{text: t, nextOp: op})
		return true
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == '\\' && quote == '"' && i+1 < len(s) {
				next := s[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					cur.WriteByte(ch)
					i++
					cur.WriteByte(next)
					continue
				}
			}
			if ch == quote {
				quote = 0
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '\\' && i+1 < len(s) {
			cur.WriteByte(ch)
			i++
			cur.WriteByte(s[i])
			continue
		}
		if ch == '#' {
			// 未加引号的 # 注释直接拒绝
			return nil, false
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == ';' {
			_ = emit(";")
			continue
		}
		if ch == '|' {
			op := "|"
			if i+1 < len(s) && (s[i+1] == '|' || s[i+1] == '&') {
				if s[i+1] == '|' {
					op = "||"
				} else {
					op = "|&"
				}
				i++
			}
			if !emit(op) {
				return nil, false
			}
			continue
		}
		if ch == '>' {
			cur.WriteByte(ch)
			if i+1 < len(s) && (s[i+1] == '&' || s[i+1] == '|') {
				i++
				cur.WriteByte(s[i])
			}
			continue
		}
		if ch == '<' {
			cur.WriteByte(ch)
			if i+1 < len(s) && s[i+1] == '&' {
				i++
				cur.WriteByte(s[i])
			}
			continue
		}
		if ch == '&' {
			if i+1 < len(s) && s[i+1] == '&' {
				i++
				if !emit("&&") {
					return nil, false
				}
				continue
			}
			if i+1 < len(s) && s[i+1] == '>' {
				cur.WriteByte('&')
				i++
				cur.WriteByte('>')
				continue
			}
			// 后台执行 & 一律交人工审批
			return nil, false
		}
		cur.WriteByte(ch)
	}
	if quote != 0 {
		return nil, false
	}
	if t := strings.TrimSpace(cur.String()); t != "" {
		segs = append(segs, shellSegmentOp{text: t})
	} else if len(segs) > 0 && segs[len(segs)-1].nextOp != ";" {
		return nil, false
	}
	return segs, true
}

type shellToken struct {
	val               string
	quoted            bool
	singleQuoted      bool
	hasSentryTokenVar bool
}

type shellRedir struct {
	op     string
	target shellToken
	isDup  bool
}

// ParseSegmentForRuleKey 使用与 CLI 相同的严格展开规则解析需审批命令段的参数及是否存在重定向；
// 无法可靠解析（含未加引号 glob/花括号/未允许变量等）时返回 ok=false。
func ParseSegmentForRuleKey(seg string) (args []string, hasRedir bool, ok bool) {
	toks, redirs, parsed := parseShellSegment(seg, true)
	if !parsed || len(toks) == 0 {
		return nil, false, false
	}
	for _, t := range toks {
		if t.hasSentryTokenVar {
			return nil, false, false
		}
	}
	for _, r := range redirs {
		if r.target.hasSentryTokenVar {
			return nil, false, false
		}
	}
	out := make([]string, len(toks))
	for i, t := range toks {
		out[i] = t.val
	}
	return out, len(redirs) > 0, true
}

// HasUnsafeRuleOutputFlag 检查 lark-cli / tee 等命令是否可能向安全临时目录之外写文件（含显式越界与默认写当前目录）。
func HasUnsafeRuleOutputFlag(args []string) bool {
	if len(args) == 0 {
		return false
	}
	roots := DefaultScratchRoots()
	cmd := filepath.Base(args[0])
	switch cmd {
	case "tee":
		return true
	case "lark-cli":
		var pos []string
		hasOutput := false
		hasDownloadResources := false
		for i := 1; i < len(args); i++ {
			a := args[i]
			if a == "--" {
				// pflag 允许带值旗标吞噬 "--"，遇到 "--" 直接按不安全处理，避免后续越界输出旗标漏检。
				return true
			}
			if a == "--download-resources" || a == "--download" {
				hasDownloadResources = true
				continue
			}
			if strings.HasPrefix(a, "--download-resources=") && isTruthyBoolFlagValue(strings.TrimPrefix(a, "--download-resources=")) {
				hasDownloadResources = true
				continue
			}
			if strings.HasPrefix(a, "--download=") && isTruthyBoolFlagValue(strings.TrimPrefix(a, "--download=")) {
				hasDownloadResources = true
				continue
			}
			var target string
			isOutFlag := false
			switch {
			case a == "--output" || a == "--output-dir" || a == "-o":
				if i+1 >= len(args) {
					return true
				}
				i++
				target = args[i]
				isOutFlag = true
			case strings.HasPrefix(a, "--output="):
				target = strings.TrimPrefix(a, "--output=")
				isOutFlag = true
			case strings.HasPrefix(a, "--output-dir="):
				target = strings.TrimPrefix(a, "--output-dir=")
				isOutFlag = true
			case strings.HasPrefix(a, "-o="):
				target = strings.TrimPrefix(a, "-o=")
				isOutFlag = true
			case strings.HasPrefix(a, "-o") && len(a) > 2:
				target = a[2:]
				isOutFlag = true
			case a == "--profile" || a == "--as" || a == "--format" || a == "--jq" || a == "-q":
				i++
				continue
			}
			if isOutFlag {
				hasOutput = true
				if !isSafePathInRoots(target, true, true, true, targetFileOrDir, roots) {
					return true
				}
				continue
			}
			if !strings.HasPrefix(a, "-") && len(pos) < 2 {
				pos = append(pos, a)
			}
		}
		if hasDownloadResources {
			return true
		}
		if len(pos) >= 2 {
			lowerSub := strings.ToLower(pos[1])
			if (strings.Contains(lowerSub, "download") || strings.Contains(lowerSub, "export") ||
				(pos[0] == "drive" && (pos[1] == "+version-get" || pos[1] == "+preview"))) && !hasOutput {
				return true
			}
			if pos[0] == "base" && (pos[1] == "+record-list" || pos[1] == "+record-search") && !hasOutput && !isLarkBaseInlineJSONArgs(pos[1], args[1:]) {
				return true
			}
		}
	}
	return false
}

func larkPrevMayConsumeValue(prev, domain, sub string) bool {
	if !strings.HasPrefix(prev, "-") || strings.Contains(prev, "=") || prev == "--" {
		return false
	}
	switch prev {
	case "--dry-run", "--help", "-h", "--no-reactions", "--reactions",
		"--download-resources", "--download", "--overwrite":
		return false
	case "--json":
		return domain == "base" && sub == "+record-search"
	}
	return true
}

func isLarkBaseInlineJSONArgs(sub string, rest []string) bool {
	format := ""
	hasJSONFlag := false
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if a == "--" {
			return false
		}
		prevConsumes := i > 0 && larkPrevMayConsumeValue(rest[i-1], "base", sub)
		switch {
		case a == "--format":
			if prevConsumes || i+1 >= len(rest) {
				return false
			}
			format = strings.ToLower(strings.TrimSpace(rest[i+1]))
			i++
		case strings.HasPrefix(a, "--format="):
			if prevConsumes {
				return false
			}
			format = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(a, "--format=")))
		case a == "--json" && sub == "+record-list":
			if prevConsumes {
				return false
			}
			hasJSONFlag = true
		case strings.HasPrefix(a, "--json=") && sub == "+record-list":
			if prevConsumes {
				return false
			}
			if isTruthyBoolFlagValue(strings.TrimPrefix(a, "--json=")) {
				hasJSONFlag = true
			} else {
				return false
			}
		case a == "--overwrite" || strings.HasPrefix(a, "--overwrite="):
			return false
		}
	}
	if format != "" {
		return format == "json"
	}
	return hasJSONFlag
}

func isSafeReadOnlySegmentInContext(seg string, roots ScratchRoots, cwdInScratch bool, cwdCandidates []string, cwdUnknown bool) bool {
	toks, redirs, ok := parseShellSegment(seg, true)
	if !ok || len(toks) == 0 {
		return false
	}
	for _, r := range redirs {
		if r.target.hasSentryTokenVar || !isSafeRedirInDirs(r, cwdCandidates, cwdUnknown, roots) {
			return false
		}
	}
	return isSafeReadOnlyTokensInContext(toks, roots, cwdInScratch, cwdCandidates, cwdUnknown)
}

// IsSafeDiscussionWritePath 判断 write_file 等工具写入路径是否严格位于讨论笔记目录内（含软链接、硬链接与普通文件校验）。
// NormalizeLocalPath 规整工具入参里的本地路径，兼容 Grok 等按 Node fileURLToPath 解析的 file:// URL。
// 合法本机 file:// URL（空 host 或 localhost、无编码斜杠/NUL）转为绝对路径返回 (path, true)；
// 畸形或非本机 file: URL 返回 ("", false)，由调用方按 fail-closed 拦截。
func NormalizeLocalPath(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", true
	}
	lower := strings.ToLower(s)
	if !strings.HasPrefix(lower, "file:") {
		return s, true
	}
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") || strings.ContainsRune(s, '\x00') {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return "", false
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		return "", false
	}
	p := u.Path
	if p == "" || !strings.HasPrefix(p, "/") || strings.ContainsRune(p, '\x00') {
		return "", false
	}
	return p, true
}

func IsSafeDiscussionWritePath(target string, roots ScratchRoots) bool {
	norm, ok := NormalizeLocalPath(target)
	if !ok {
		return false
	}
	return isSafePathInRoots(norm, false, false, false, targetFileOnly, roots)
}

func parseShellSegment(s string, strictExpansions bool) ([]shellToken, []shellRedir, bool) {
	var args []shellToken
	var redirs []shellRedir
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		if s[i] == '#' {
			return nil, nil, false
		}
		// 检查是否以重定向开始：>、<、&> 或纯数字文件描述符前缀（如 2>/dev/null、1>/tmp/a）
		fd := ""
		redirStart := false
		if s[i] == '>' || s[i] == '<' || (s[i] == '&' && i+1 < len(s) && s[i+1] == '>') {
			redirStart = true
		} else if s[i] >= '0' && s[i] <= '9' {
			j := i
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			if j < len(s) && (s[j] == '>' || s[j] == '<') {
				fd = s[i:j]
				i = j
				redirStart = true
			}
		}

		if redirStart {
			if fd == "" && s[i] == '&' {
				i += 2 // 跳过 &>
				op := "&>"
				if i < len(s) && s[i] == '>' {
					op = "&>>"
					i++
				}
				if i < len(s) && (s[i] == '>' || s[i] == '&' || s[i] == '|') {
					return nil, nil, false
				}
				tok, next, hasTok, ok := readShellToken(s, i, strictExpansions)
				if !ok || !hasTok {
					return nil, nil, false
				}
				i = next
				redirs = append(redirs, shellRedir{op: op, target: tok})
				continue
			}
			if s[i] == '>' {
				i++
				if i < len(s) && s[i] == '&' {
					i++
					tok, next, hasTok, ok := readShellToken(s, i, strictExpansions)
					if !ok || !hasTok {
						return nil, nil, false
					}
					i = next
					redirs = append(redirs, shellRedir{op: fd + ">&", target: tok, isDup: true})
					continue
				}
				if i < len(s) && s[i] == '|' {
					return nil, nil, false
				}
				op := fd + ">"
				if i < len(s) && s[i] == '>' {
					op += ">"
					i++
				}
				if i < len(s) && (s[i] == '>' || s[i] == '&' || s[i] == '|') {
					return nil, nil, false
				}
				tok, next, hasTok, ok := readShellToken(s, i, strictExpansions)
				if !ok || !hasTok {
					return nil, nil, false
				}
				i = next
				redirs = append(redirs, shellRedir{op: op, target: tok})
				continue
			}
			if s[i] == '<' {
				i++
				if i < len(s) && (s[i] == '<' || s[i] == '>' || s[i] == '&') {
					return nil, nil, false
				}
				tok, next, hasTok, ok := readShellToken(s, i, strictExpansions)
				if !ok || !hasTok {
					return nil, nil, false
				}
				i = next
				redirs = append(redirs, shellRedir{op: fd + "<", target: tok})
				continue
			}
		}

		if s[i] == '&' {
			return nil, nil, false
		}
		tok, next, hasTok, ok := readShellToken(s, i, strictExpansions)
		if !ok || !hasTok {
			return nil, nil, false
		}
		i = next
		args = append(args, tok)
	}
	return args, redirs, true
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// matchAllowedDollar 检查 s[i:] 是否以双引号内允许的精确变量展开开头：
// 通用允许 $POSSE_NOTES、${POSSE_NOTES}、$HOME、${HOME}；
// 额外标记 $SENTRY_AUTH_TOKEN、${SENTRY_AUTH_TOKEN}，仅允许出现在 curl 的 -H/--header 值中。
func matchAllowedDollar(s string, i int) (int, bool, bool) {
	for _, braced := range []string{"${POSSE_NOTES}", "${HOME}"} {
		if strings.HasPrefix(s[i:], braced) {
			return len(braced), true, false
		}
	}
	for _, bare := range []string{"$POSSE_NOTES", "$HOME"} {
		if strings.HasPrefix(s[i:], bare) {
			end := i + len(bare)
			if end >= len(s) || !isIdentByte(s[end]) {
				return len(bare), true, false
			}
		}
	}
	if strings.HasPrefix(s[i:], "${SENTRY_AUTH_TOKEN}") {
		return len("${SENTRY_AUTH_TOKEN}"), true, true
	}
	if strings.HasPrefix(s[i:], "$SENTRY_AUTH_TOKEN") {
		end := i + len("$SENTRY_AUTH_TOKEN")
		if end >= len(s) || !isIdentByte(s[end]) {
			return len("$SENTRY_AUTH_TOKEN"), true, true
		}
	}
	return 0, false, false
}

func readShellToken(s string, i int, strictExpansions bool) (shellToken, int, bool, bool) {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	var cur strings.Builder
	var quote byte
	hasToken := false
	quoted := false
	singleQuoted := false
	hasSentryTokenVar := false
	for i < len(s) {
		ch := s[i]
		if quote != 0 {
			if quote == '"' {
				if ch == '\\' && i+1 < len(s) {
					next := s[i+1]
					if next == '"' || next == '\\' || next == '$' || next == '`' {
						cur.WriteByte(next)
						i += 2
						continue
					}
					// POSIX 双引号内其他反斜杠保持字面值
					cur.WriteByte(ch)
					i++
					continue
				}
				if ch == '"' {
					quote = 0
					i++
					continue
				}
				if strictExpansions && ch == '$' {
					n, ok, isSentry := matchAllowedDollar(s, i)
					if !ok {
						return shellToken{}, i, false, false
					}
					if isSentry {
						hasSentryTokenVar = true
					}
					cur.WriteString(s[i : i+n])
					i += n
					continue
				}
				cur.WriteByte(ch)
				i++
				continue
			}
			// 单引号内全部字面
			if ch == '\'' {
				quote = 0
				i++
				continue
			}
			cur.WriteByte(ch)
			i++
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			hasToken = true
			quoted = true
			if ch == '\'' {
				singleQuoted = true
			}
			i++
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '>' || ch == '<' || ch == '&' {
			break
		}
		if ch == '#' {
			return shellToken{}, i, false, false
		}
		if ch == '\\' {
			if i+1 >= len(s) {
				return shellToken{}, i, false, false
			}
			i++
			cur.WriteByte(s[i])
			hasToken = true
			i++
			continue
		}
		if strictExpansions {
			if ch == '(' || ch == ')' || ch == '*' || ch == '?' || ch == '[' || ch == '{' || ch == '}' {
				// 拒绝任何未加引号的 glob 元字符、花括号展开及括号（防文件名展开成选项、子 shell 及 zsh glob 限定符）
				return shellToken{}, i, false, false
			}
			if ch == '$' {
				// 引号外变量展开可能触发字段分割，一律拒绝（仅双引号内允许 $HOME / $POSSE_NOTES）
				return shellToken{}, i, false, false
			}
			if ch == '~' {
				// ~ 只允许出现在未加引号的 token 开头作为 HOME（~ 或 ~/...）
				if hasToken || cur.Len() > 0 {
					return shellToken{}, i, false, false
				}
				if i+1 < len(s) {
					next := s[i+1]
					if next != '/' && next != ' ' && next != '\t' && next != '>' && next != '<' && next != '&' {
						return shellToken{}, i, false, false
					}
				}
			}
		}
		cur.WriteByte(ch)
		hasToken = true
		i++
	}
	if quote != 0 {
		return shellToken{}, i, false, false
	}
	return shellToken{
		val:               cur.String(),
		quoted:            quoted,
		singleQuoted:      singleQuoted,
		hasSentryTokenVar: hasSentryTokenVar,
	}, i, hasToken, true
}

func isSafeRedirInDirs(r shellRedir, baseDirs []string, cwdUnknown bool, roots ScratchRoots) bool {
	if r.isDup {
		if r.target.quoted {
			return false
		}
		switch r.op {
		case "2>&":
			return r.target.val == "1"
		case "1>&", ">&":
			return r.target.val == "1" || r.target.val == "2"
		default:
			return false
		}
	}
	switch r.op {
	case "<", "0<":
		if r.target.val == "" {
			return false
		}
		if cwdUnknown && !filepath.IsAbs(expandCDTarget(r.target.val, roots)) {
			return false
		}
		if len(baseDirs) == 0 {
			baseDirs = []string{defaultSensitiveBaseDir()}
		}
		for _, base := range baseDirs {
			if IsSensitiveReadPathInDir(r.target.val, base, roots) {
				return false
			}
		}
		return true
	case ">", ">>", "1>", "1>>", "2>", "2>>", "&>", "&>>":
		if r.target.val == "/dev/null" {
			return true
		}
		return isSafeScratchToken(r.target, false, false, roots)
	default:
		return false
	}
}

func hasDotDotSegment(p string) bool {
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

func pathWithin(clean, root string, allowRoot bool) bool {
	if root == "" {
		return false
	}
	if allowRoot && clean == root {
		return true
	}
	if root == string(filepath.Separator) {
		return strings.HasPrefix(clean, root)
	}
	return strings.HasPrefix(clean, root+string(filepath.Separator))
}

// evalWithMissingSuffix 对 p 的最深已存在祖先执行 EvalSymlinks，并拼回尚未创建的后缀路径。
func evalWithMissingSuffix(clean string) (string, bool) {
	cur := clean
	for {
		_, err := os.Lstat(cur)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", false
			}
			rel, err := filepath.Rel(cur, clean)
			if err != nil {
				return "", false
			}
			if rel == "." {
				return filepath.Clean(resolved), true
			}
			return filepath.Clean(filepath.Join(resolved, rel)), true
		}
		if !os.IsNotExist(err) {
			return "", false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		cur = parent
	}
}

type scratchTargetKind int

const (
	targetFileOnly scratchTargetKind = iota
	targetFileOrDir
	targetDirOnly
	targetMustNotExist
)

func isSafeScratchToken(tok shellToken, allowRoot, allowExistingDir bool, roots ScratchRoots) bool {
	kind := targetFileOnly
	if allowExistingDir {
		kind = targetFileOrDir
	}
	return isSafePathInRoots(tok.val, !tok.singleQuoted, allowRoot, true, kind, roots)
}

func isSafeScratchDirToken(tok shellToken, allowRoot bool, roots ScratchRoots) bool {
	return isSafePathInRoots(tok.val, !tok.singleQuoted, allowRoot, true, targetDirOnly, roots)
}

func isSafeNewScratchToken(tok shellToken, roots ScratchRoots) bool {
	return isSafePathInRoots(tok.val, !tok.singleQuoted, false, true, targetMustNotExist, roots)
}

func isRootNotSymlink(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return os.IsNotExist(err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return false
	}
	return fi.IsDir()
}

func isSafeExistingTarget(fi os.FileInfo, kind scratchTargetKind) bool {
	if fi.Mode()&os.ModeSymlink != 0 || kind == targetMustNotExist {
		return false
	}
	if fi.IsDir() {
		return kind == targetFileOrDir || kind == targetDirOnly
	}
	if kind == targetDirOnly || !fi.Mode().IsRegular() {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink != 1 {
		return false
	}
	return true
}

func isSafePathInRoots(p string, allowNotesEnv, allowRoot, allowTmp bool, kind scratchTargetKind, roots ScratchRoots) bool {
	if p == "" || strings.TrimSpace(p) != p {
		return false
	}
	notes := strings.TrimSpace(roots.NotesDir)
	if allowNotesEnv && notes != "" && filepath.IsAbs(notes) {
		switch {
		case strings.HasPrefix(p, "$POSSE_NOTES/"):
			p = filepath.Clean(notes) + p[len("$POSSE_NOTES"):]
		case strings.HasPrefix(p, "${POSSE_NOTES}/"):
			p = filepath.Clean(notes) + p[len("${POSSE_NOTES}"):]
		}
	}
	// 禁止路径中残留环境变量展开、波浪号或 .. 路径段（避免 symlink/.. 语义漂移）
	if strings.ContainsAny(p, "$~") || !filepath.IsAbs(p) || hasDotDotSegment(p) {
		return false
	}
	clean := filepath.Clean(p)

	var candidates []string
	if allowTmp {
		tmpRoot := roots.TmpDir
		if tmpRoot == "" {
			tmpRoot = "/tmp"
		}
		if filepath.IsAbs(tmpRoot) {
			cleanTmp := filepath.Clean(tmpRoot)
			// 保留 macOS /tmp -> /private/tmp 系统别名；其他自定义根本身若为软链接则不作为安全根
			if cleanTmp == "/tmp" || isRootNotSymlink(cleanTmp) {
				candidates = append(candidates, cleanTmp)
			}
		}
	}
	discRoot := strings.TrimSpace(roots.DiscussionsDir)
	notesValid := true
	if notes != "" && filepath.IsAbs(notes) {
		cleanNotes := filepath.Clean(notes)
		if !isRootNotSymlink(cleanNotes) {
			notesValid = false
		}
		if discRoot == "" {
			discRoot = filepath.Join(cleanNotes, "discussions")
		}
	}
	if notesValid && discRoot != "" && filepath.IsAbs(discRoot) {
		cleanDisc := filepath.Clean(discRoot)
		if isRootNotSymlink(cleanDisc) {
			candidates = append(candidates, cleanDisc)
		}
	}
	if notesValid && notes != "" && filepath.IsAbs(notes) && validScratchTaskID(strings.TrimSpace(roots.TaskID)) {
		cleanTaskDir := filepath.Join(filepath.Clean(notes), "tasks", strings.TrimSpace(roots.TaskID))
		if isRootNotSymlink(filepath.Dir(cleanTaskDir)) && isRootNotSymlink(cleanTaskDir) {
			candidates = append(candidates, cleanTaskDir)
		}
	}
	if notesValid && notes != "" && filepath.IsAbs(notes) && validScratchTaskID(strings.TrimSpace(roots.ScheduleID)) {
		cleanSchedDir := filepath.Join(filepath.Clean(notes), "schedules", strings.TrimSpace(roots.ScheduleID))
		if isRootNotSymlink(filepath.Dir(cleanSchedDir)) && isRootNotSymlink(cleanSchedDir) {
			candidates = append(candidates, cleanSchedDir)
		}
	}

	mustNotExist := kind == targetMustNotExist
	for _, root := range candidates {
		resolvedRoot, ok := evalWithMissingSuffix(root)
		if !ok {
			continue
		}
		lexMatched := pathWithin(clean, root, allowRoot) || pathWithin(clean, resolvedRoot, allowRoot)
		if !lexMatched {
			continue
		}
		// 非配置根本身的目标若已存在：按目标类型分别要求不存在、仅目录、仅单链接普通文件或二者之一
		if clean != root && clean != resolvedRoot {
			if fi, err := os.Lstat(clean); err == nil {
				if !isSafeExistingTarget(fi, kind) {
					return false
				}
			} else if !os.IsNotExist(err) {
				return false
			}
		} else if mustNotExist || kind == targetFileOnly {
			return false
		}
		resolvedTarget, ok := evalWithMissingSuffix(clean)
		if !ok {
			return false
		}
		if mustNotExist {
			if _, err := os.Lstat(resolvedTarget); !os.IsNotExist(err) {
				return false
			}
		} else if resolvedTarget != resolvedRoot {
			if fi, err := os.Lstat(resolvedTarget); err == nil {
				if !isSafeExistingTarget(fi, kind) {
					return false
				}
			} else if !os.IsNotExist(err) {
				return false
			}
		}
		if pathWithin(resolvedTarget, resolvedRoot, allowRoot) {
			return true
		}
	}
	return false
}

func resolveTrustedCommand(tok shellToken) (string, bool) {
	raw := tok.val
	if raw == "" || strings.Contains(raw, "=") {
		return "", false
	}
	if !strings.Contains(raw, "/") {
		if strings.ContainsAny(raw, "$~") {
			return "", false
		}
		return raw, true
	}
	p := raw
	homeDir := strings.TrimSpace(os.Getenv("HOME"))
	if homeDir == "" {
		if h, err := os.UserHomeDir(); err == nil {
			homeDir = h
		}
	}
	if !tok.singleQuoted && homeDir != "" && filepath.IsAbs(homeDir) {
		switch {
		case strings.HasPrefix(p, "$HOME/"):
			p = filepath.Clean(homeDir) + p[len("$HOME"):]
		case strings.HasPrefix(p, "${HOME}/"):
			p = filepath.Clean(homeDir) + p[len("${HOME}"):]
		case !tok.quoted && strings.HasPrefix(p, "~/"):
			p = filepath.Clean(homeDir) + p[1:]
		}
	}
	if strings.ContainsAny(p, "$~") || !filepath.IsAbs(p) || hasDotDotSegment(p) {
		return "", false
	}
	clean := filepath.Clean(p)
	dir := filepath.Dir(clean)
	allowedDirs := []string{
		"/bin",
		"/usr/bin",
		"/usr/sbin",
		"/opt/homebrew/bin",
		"/usr/local/bin",
	}
	if homeDir != "" && filepath.IsAbs(homeDir) {
		allowedDirs = append(allowedDirs, filepath.Join(filepath.Clean(homeDir), ".local", "bin"))
	}
	if posseHome := strings.TrimSpace(os.Getenv("POSSE_HOME")); posseHome != "" && filepath.IsAbs(posseHome) {
		allowedDirs = append(allowedDirs, filepath.Join(filepath.Clean(posseHome), "bin"))
	}
	for _, allowed := range allowedDirs {
		if dir == allowed {
			return filepath.Base(clean), true
		}
	}
	return "", false
}

func anySentryToken(tokens []shellToken) bool {
	for _, t := range tokens {
		if t.hasSentryTokenVar {
			return true
		}
	}
	return false
}

func isValidHostname(host string) bool {
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") ||
		strings.HasPrefix(host, "-") || strings.HasSuffix(host, "-") || strings.Contains(host, "..") {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

func isValidPort(portStr string) bool {
	if portStr == "" || len(portStr) > 5 || portStr[0] == '0' {
		return false
	}
	for i := 0; i < len(portStr); i++ {
		if portStr[i] < '0' || portStr[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(portStr)
	return err == nil && n >= 1 && n <= 65535
}

func isAllowedReadOnlyHostPort(hostname, port string, hosts []string) bool {
	hostname = strings.ToLower(strings.TrimSpace(hostname))
	if !isValidHostname(hostname) {
		return false
	}
	if port != "" && !isValidPort(port) {
		return false
	}
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if strings.Contains(h, ":") {
			if port != "" && hostname+":"+port == h {
				return true
			}
		} else {
			if port == "" && hostname == h {
				return true
			}
		}
	}
	return false
}

func isAllowedReadOnlyHostToken(raw string, hosts []string) bool {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "/\\ \t\r\n") {
		return false
	}
	if strings.Contains(raw, ":") {
		host, port, ok := strings.Cut(raw, ":")
		if !ok || strings.Contains(port, ":") || port == "" {
			return false
		}
		return isAllowedReadOnlyHostPort(host, port, hosts)
	}
	return isAllowedReadOnlyHostPort(raw, "", hosts)
}

func isSafeReadOnlyTokensInContext(tokens []shellToken, roots ScratchRoots, cwdInScratch bool, cwdCandidates []string, cwdUnknown bool) bool {
	if len(tokens) == 0 {
		return false
	}
	// lark-cli 无害代理告警抑制前置变量：仅允许 LARK_CLI_NO_PROXY_WARN=1 lark-cli ...
	if len(tokens) >= 2 && tokens[0].val == "LARK_CLI_NO_PROXY_WARN=1" {
		if anySentryToken(tokens) {
			return false
		}
		cmd, ok := resolveTrustedCommand(tokens[1])
		if !ok || cmd != "lark-cli" {
			return false
		}
		argToks := tokens[2:]
		args := make([]string, len(argToks))
		for i, t := range argToks {
			args[i] = t.val
		}
		if anySensitiveReadArgInDirs(cmd, args, cwdCandidates, cwdUnknown, roots) {
			return false
		}
		return isSafeReadOnlyLarkCLI(argToks, roots, cwdInScratch)
	}
	// glab 专属前置环境变量：仅允许 GITLAB_HOST=<命中 ReadOnlyHosts 的主机> glab ...
	if len(tokens) >= 2 && strings.HasPrefix(tokens[0].val, "GITLAB_HOST=") {
		if anySentryToken(tokens) {
			return false
		}
		host := strings.TrimPrefix(tokens[0].val, "GITLAB_HOST=")
		if !isAllowedReadOnlyHostToken(host, roots.ReadOnlyHosts) {
			return false
		}
		cmd, ok := resolveTrustedCommand(tokens[1])
		if !ok || cmd != "glab" {
			return false
		}
		return isSafeReadOnlyGlab(tokens[2:], roots)
	}
	// 机器人级显式信任脚本（直接执行绝对路径或 bash/sh <绝对路径>）
	if len(roots.TrustedScripts) > 0 && !anySentryToken(tokens) && isTrustedScriptCall(tokens, roots) {
		return true
	}
	cmd, ok := resolveTrustedCommand(tokens[0])
	if !ok {
		return false
	}
	// $SENTRY_AUTH_TOKEN 仅允许出现在 curl 的 -H/--header 参数中，其他命令一律拒绝
	if cmd != "curl" && anySentryToken(tokens) {
		return false
	}
	argToks := tokens[1:]
	args := make([]string, len(argToks))
	for i, t := range argToks {
		args[i] = t.val
	}
	// 只读命令严禁自动放行读取本机敏感凭据/配置目录（~/.ssh、~/.posse 等，讨论笔记目录除外）
	switch cmd {
	case "echo", "printf", "true", "false", "date", "uname", "pwd", "which":
	case "posse":
		// 规范形态的 posse sandbox exec 在 OS 内核只读沙箱内运行，直接放行且不误用外层 posse 路径参数启发式规则。
		if isSafeReadOnlyPosseSandbox(args) {
			return true
		}
		// posse 控制命令仅对真正接收文件路径的参数（--body-file/--report/--path 等）做敏感路径校验，
		// 避免把子命令名、任务 ID、中文摘要文本误当相对文件路径拼在 baseDir 上拦截。
		if anySensitivePossePathArg(args, cwdCandidates, cwdUnknown, roots) {
			return false
		}
	default:
		if anySensitiveReadArgInDirs(cmd, args, cwdCandidates, cwdUnknown, roots) {
			return false
		}
	}
	switch cmd {
	case "posse":
		return isSafeReadOnlyPosse(args)
	case "ls", "pwd", "cat", "head", "tail", "wc", "stat", "which",
		"basename", "dirname", "realpath", "readlink", "echo", "printf", "nl", "date", "uname",
		"grep", "egrep", "fgrep", "jq", "cut", "tr", "diff", "comm", "true", "false",
		"du", "df", "od", "strings", "shasum", "md5", "column":
		return true
	case "cd":
		return isSafeReadOnlyCD(args, cwdCandidates, cwdUnknown, roots)
	case "uniq":
		return isSafeReadOnlyUniq(args)
	case "base64":
		return isSafeReadOnlyBase64(args)
	case "file":
		return isSafeReadOnlyFile(args)
	case "rg":
		return isSafeReadOnlyRG(args)
	case "sort":
		return isSafeReadOnlySort(args)
	case "tree":
		return isSafeReadOnlyTree(args)
	case "xxd":
		return isSafeReadOnlyXXD(args)
	case "plutil":
		return isSafeReadOnlyPlutil(args)
	case "unzip":
		return isSafeReadOnlyUnzip(args)
	case "tar":
		return isSafeReadOnlyTar(args)
	case "tee":
		return isSafeScratchTee(argToks, roots)
	case "mkdir":
		return isSafeScratchMkdir(argToks, roots)
	case "lark-cli":
		return isSafeReadOnlyLarkCLI(argToks, roots, cwdInScratch)
	case "glab":
		return isSafeReadOnlyGlab(argToks, roots)
	case "aliyun":
		return isSafeReadOnlyAliyun(argToks, roots)
	case "ossutil":
		return isSafeReadOnlyOSS(argToks, roots)
	case "tccli":
		return isSafeReadOnlyTCCLI(args)
	case "curl":
		return isSafeReadOnlyCurl(argToks, roots)
	case "find":
		return isSafeReadOnlyFind(args)
	case "sed":
		return isSafeReadOnlySed(args)
	case "git":
		return isSafeReadOnlyGit(args)
	default:
		return false
	}
}

func isSafeReadOnlyPosse(args []string) bool {
	// 跨机 --host 走远端代理且脱离本机只读上下文，除纯本地帮助查看外一律不自动放行。
	hasHelp, hasRemoteHost := false, false
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			hasHelp = true
		}
		if a == "--host" || strings.HasPrefix(a, "--host=") {
			hasRemoteHost = true
		}
	}
	if hasRemoteHost && !hasHelp {
		return false
	}
	// 对 posse bot 子命令使用未截断 `--` 的原始参数做严格匹配，防止 `-- OtherBot` 绕过位置参数检查。
	if sub := firstPosseSubcommand(args); sub == "bot" {
		return isSafeReadOnlyPosseBot(args)
	}
	// posse CLI 在 -- 之前任意位置的 -h/--help 都只打印帮助不执行写操作
	var rest []string
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			return true
		}
		if a == "--json" {
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) == 0 {
		return false
	}
	if rest[0] == "version" || rest[0] == "help" {
		return true
	}
	if len(rest) < 2 {
		return false
	}
	switch rest[0] + " " + rest[1] {
	case "discussion read", "discussion summarize",
		"discussion list", "discussion show", "discussion pending", "discussion search",
		"task check", "task done", "task ask",
		"task list", "task show", "task status", "task inbox", "task guide",
		"history show", "history read", "history search", "history list", "history brief",
		"terminal list",
		"workspace list", "workspace show", "workspace current", "workspace diff",
		"project list",
		"agent guide",
		"schedule list", "schedule show", "schedule runs",
		"lark list", "lark profiles", "lark status",
		"daemon status":
		return true
	case "schedule memory-write":
		// 仅定时任务自身上下文允许回写其受控 memory.md
		return strings.TrimSpace(os.Getenv("POSSE_SCHEDULE_ID")) != ""
	}
	return false
}

func firstPosseSubcommand(args []string) string {
	for _, a := range args {
		if a == "--" {
			return ""
		}
		if a == "--json" {
			continue
		}
		return a
	}
	return ""
}

// isSafeReadOnlyPosseBot 严格校验只读会话中的 posse bot 命令：
// 1. 绝不放行任何 bot soul 写入，也不放行 bot memory 的 --set/--clear 或跨机器人写；
// 2. 写白名单仅允许精确匹配且不含 `--` 的 `posse bot memory --self --append <非空文本>`。
func isSafeReadOnlyPosseBot(args []string) bool {
	tokens := make([]string, 0, len(args))
	for _, a := range args {
		if a == "--" {
			// 拒绝 `--` 避免与 Go flag 解析器在位置参数边界上产生不对称
			return false
		}
		if a == "-h" || a == "--help" {
			return true
		}
		if a == "--json" {
			continue
		}
		tokens = append(tokens, a)
	}
	if len(tokens) < 2 || tokens[0] != "bot" {
		return false
	}
	switch tokens[1] {
	case "list":
		return len(tokens) == 2
	case "show":
		return len(tokens) == 3 && tokens[2] != "" && !strings.HasPrefix(tokens[2], "-")
	case "soul":
		if len(tokens) != 3 {
			return false
		}
		return tokens[2] == "--self" || (tokens[2] != "" && !strings.HasPrefix(tokens[2], "-"))
	case "memory":
		switch len(tokens) {
		case 3:
			return tokens[2] == "--self" || (tokens[2] != "" && !strings.HasPrefix(tokens[2], "-"))
		case 4:
			if tokens[2] == "--self" && strings.HasPrefix(tokens[3], "--append=") {
				return strings.TrimSpace(strings.TrimPrefix(tokens[3], "--append=")) != ""
			}
			if tokens[3] == "--self" && strings.HasPrefix(tokens[2], "--append=") {
				return strings.TrimSpace(strings.TrimPrefix(tokens[2], "--append=")) != ""
			}
			return false
		case 5:
			if tokens[2] == "--self" && tokens[3] == "--append" {
				return strings.TrimSpace(tokens[4]) != ""
			}
			if tokens[2] == "--append" && tokens[4] == "--self" {
				return strings.TrimSpace(tokens[3]) != ""
			}
			return false
		default:
			return false
		}
	default:
		return false
	}
}

func isSafeReadOnlyFile(args []string) bool {
	endFlags := false
	for _, a := range args {
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") && a != "-" {
			if strings.HasPrefix(a, "--") {
				return false
			}
			for _, ch := range a[1:] {
				switch ch {
				case 'b', 'i', 'L', 'z':
				default:
					return false
				}
			}
		}
	}
	return true
}

func isSafeReadOnlyRG(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if a == "--pre" || strings.HasPrefix(a, "--pre=") ||
			a == "--pre-glob" || strings.HasPrefix(a, "--pre-glob=") ||
			a == "--search-zip" || strings.HasPrefix(a, "--search-zip=") {
			return false
		}
		// 跳过明确带值的短选项参数，避免把搜索词误当选项
		switch a {
		case "-e", "-f", "-g", "-t", "-T", "-A", "-B", "-C", "-m", "-M", "-j", "-E", "-r", "--regexp", "--file", "--glob", "--iglob", "--type", "--type-not":
			i++
			continue
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && len(a) > 1 {
			// -e/-f/-g/-t/-T/-r/-E 等紧贴值形式（如 -efooz）跳过
			first := a[1]
			if first == 'e' || first == 'f' || first == 'g' || first == 't' || first == 'T' || first == 'r' || first == 'E' {
				continue
			}
			if strings.ContainsRune(a[1:], 'z') {
				return false
			}
		}
	}
	return true
}

func isSafeReadOnlySort(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-o" || strings.HasPrefix(a, "-o") ||
			a == "--output" || strings.HasPrefix(a, "--output=") ||
			a == "--compress-program" || strings.HasPrefix(a, "--compress-program=") ||
			a == "-T" || strings.HasPrefix(a, "-T") ||
			a == "--temporary-directory" || strings.HasPrefix(a, "--temporary-directory=") {
			return false
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && len(a) > 1 {
			if strings.ContainsAny(a[1:], "oT") {
				return false
			}
		}
	}
	return true
}

func isSafeReadOnlyFind(args []string) bool {
	for _, a := range args {
		switch a {
		case "-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls":
			return false
		}
	}
	return true
}

var (
	sedPrintAddrRe = regexp.MustCompile(`^(([0-9]+|\$)(,([0-9]+|\$))?)?p$`)
	sedPrintPatRe  = regexp.MustCompile(`^/[^/]*/p$`)
)

func isSafeSedPrintScript(script string) bool {
	return sedPrintAddrRe.MatchString(script) || sedPrintPatRe.MatchString(script)
}

func isSafeReadOnlySed(args []string) bool {
	hasN := false
	var scripts []string
	endFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") && a != "-" {
			switch a {
			case "-n":
				hasN = true
			case "-e":
				if i+1 >= len(args) {
					return false
				}
				i++
				scripts = append(scripts, args[i])
			default:
				return false
			}
			continue
		}
		if len(scripts) == 0 {
			scripts = append(scripts, a)
		}
	}
	if !hasN || len(scripts) == 0 {
		return false
	}
	for _, sc := range scripts {
		if !isSafeSedPrintScript(sc) {
			return false
		}
	}
	return true
}

func isSafeReadOnlyTree(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-o" || strings.HasPrefix(a, "-o") || a == "--output" || strings.HasPrefix(a, "--output=") {
			return false
		}
	}
	return true
}

func isXXDNumber(s string) bool {
	if s == "" {
		return false
	}
	if s[0] == '+' || s[0] == '-' {
		s = s[1:]
		if s == "" {
			return false
		}
	}
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		s = s[2:]
		if s == "" {
			return false
		}
		for i := 0; i < len(s); i++ {
			c := s[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isSafeReadOnlyBase64(args []string) bool {
	// 仅允许只读编解码参数，显式拒绝 -o/--output 等写文件选项与任意未知组合参数，且最多 1 个输入位置参数。
	pos := 0
	endFlags := false
	isDigits := func(s string) bool {
		if s == "" {
			return false
		}
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") && a != "-" {
			switch {
			case a == "-d" || a == "-D" || a == "--decode" || a == "--ignore-garbage":
				continue
			case a == "-i" || a == "--input":
				if i+1 >= len(args) || args[i+1] == "" {
					return false
				}
				i++
				continue
			case strings.HasPrefix(a, "--input="):
				if strings.TrimPrefix(a, "--input=") == "" {
					return false
				}
				continue
			case a == "-b" || a == "--break" || a == "-w" || a == "--wrap":
				if i+1 >= len(args) || !isDigits(args[i+1]) {
					return false
				}
				i++
				continue
			case strings.HasPrefix(a, "--break="):
				if !isDigits(strings.TrimPrefix(a, "--break=")) {
					return false
				}
				continue
			case strings.HasPrefix(a, "--wrap="):
				if !isDigits(strings.TrimPrefix(a, "--wrap=")) {
					return false
				}
				continue
			default:
				return false
			}
		}
		pos++
		if pos > 1 {
			return false
		}
	}
	return true
}

func isSafeReadOnlyUniq(args []string) bool {
	// POSIX/BSD/GNU uniq 的第 2 个位置参数是输出文件（创建/覆盖），只读白名单最多允许 1 个输入位置参数。
	pos := 0
	endFlags := false
	isDigits := func(s string) bool {
		if s == "" {
			return false
		}
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") && a != "-" {
			if strings.HasPrefix(a, "--") {
				name, val, hasEq := strings.Cut(a, "=")
				switch name {
				case "--count", "--repeated", "--unique", "--ignore-case", "--zero-terminated":
					if hasEq {
						return false
					}
				case "--all-repeated", "--group":
					// 可选 =METHOD
				case "--skip-fields", "--skip-chars", "--check-chars":
					if hasEq {
						if !isDigits(val) {
							return false
						}
					} else {
						if i+1 >= len(args) || !isDigits(args[i+1]) {
							return false
						}
						i++
					}
				default:
					return false
				}
				continue
			}
			// 短选项组合：-c -d -D -u -i -z，以及带数值参数的 -f/-s/-w
			shorts := a[1:]
			for j := 0; j < len(shorts); j++ {
				switch shorts[j] {
				case 'c', 'd', 'D', 'u', 'i', 'z':
				case 'f', 's', 'w':
					rest := shorts[j+1:]
					if rest != "" {
						if !isDigits(rest) {
							return false
						}
						j = len(shorts)
					} else {
						if i+1 >= len(args) || !isDigits(args[i+1]) {
							return false
						}
						i++
					}
				default:
					return false
				}
			}
			continue
		}
		pos++
		if pos > 1 {
			return false
		}
	}
	return true
}

func isSafeReadOnlyCD(args []string, cwdCandidates []string, cwdUnknown bool, roots ScratchRoots) bool {
	// 拒绝无参 cd（默认回到 $HOME）、cd -（依赖 OLDPWD）或携带不可静态解析变量的目标目录。
	target := ""
	endFlags := false
	for _, a := range args {
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && (a == "-L" || a == "-P") {
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") {
			return false
		}
		if target != "" {
			return false
		}
		target = a
	}
	if target == "" || strings.Contains(target, "$") && !strings.HasPrefix(target, "$HOME") && !strings.HasPrefix(target, "${HOME}") && !strings.HasPrefix(target, "$POSSE_NOTES") && !strings.HasPrefix(target, "${POSSE_NOTES}") {
		return false
	}
	if cwdUnknown && !filepath.IsAbs(expandCDTarget(target, roots)) {
		return false
	}
	if len(cwdCandidates) == 0 {
		cwdCandidates = []string{defaultSensitiveBaseDir()}
	}
	for _, base := range cwdCandidates {
		if IsSensitiveReadPathInDir(target, base, roots) || IsSensitiveAncestorPathInDir(target, base, roots) {
			return false
		}
	}
	return true
}

func expandCDTarget(raw string, roots ScratchRoots) string {
	home, _ := os.UserHomeDir()
	p := strings.TrimSpace(raw)
	if roots.NotesDir != "" {
		p = strings.ReplaceAll(p, "${POSSE_NOTES}", roots.NotesDir)
		p = strings.ReplaceAll(p, "$POSSE_NOTES", roots.NotesDir)
	}
	return expandHomePrefix(p, home)
}

func resolveCDTargets(seg string, cur []string, roots ScratchRoots) ([]string, bool) {
	toks, _, ok := parseShellSegment(seg, true)
	if !ok || len(toks) < 2 {
		return nil, false
	}
	target := ""
	endFlags := false
	for _, t := range toks[1:] {
		if !endFlags && t.val == "--" {
			endFlags = true
			continue
		}
		if !endFlags && (t.val == "-L" || t.val == "-P") {
			continue
		}
		if !endFlags && strings.HasPrefix(t.val, "-") {
			return nil, false
		}
		target = t.val
	}
	if target == "" {
		return nil, false
	}
	expanded := expandCDTarget(target, roots)
	if strings.Contains(expanded, "$") {
		return nil, false
	}
	if filepath.IsAbs(expanded) {
		return []string{filepath.Clean(expanded)}, true
	}
	if len(cur) == 0 {
		return nil, false
	}
	out := make([]string, 0, len(cur))
	for _, base := range cur {
		if base == "" {
			return nil, false
		}
		out = append(out, filepath.Clean(filepath.Join(base, expanded)))
	}
	return mergeDirCandidates(nil, out), true
}

func mergeDirCandidates(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, d := range list {
			if d == "" || seen[d] {
				continue
			}
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

func isSafeReadOnlyXXD(args []string) bool {
	// 仅允许无 flag 或 -l N / -s N / -c N / -g N / -p，拒绝 -r 与任何未知 flag，且最多 1 个位置参数（避免写出第二个文件）。
	pos := 0
	endFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") && a != "-" {
			if a == "-p" {
				continue
			}
			if a == "-l" || a == "-s" || a == "-c" || a == "-g" {
				if i+1 >= len(args) || !isXXDNumber(args[i+1]) {
					return false
				}
				i++
				continue
			}
			if len(a) > 2 && (a[1] == 'l' || a[1] == 's' || a[1] == 'c' || a[1] == 'g') && isXXDNumber(a[2:]) {
				continue
			}
			return false
		}
		pos++
		if pos > 1 {
			return false
		}
	}
	return true
}

func isSafeReadOnlyPlutil(args []string) bool {
	hasReadMode := false
	hasFile := false
	endFlags := false
	for _, a := range args {
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") && a != "-" {
			switch a {
			case "-p", "-lint":
				hasReadMode = true
			default:
				return false
			}
			continue
		}
		hasFile = true
	}
	return hasReadMode && hasFile
}

func isSafeReadOnlyUnzip(args []string) bool {
	hasL := false
	hasZ := false
	has1 := false
	endFlags := false
	for _, a := range args {
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") && len(a) > 1 {
			switch a {
			case "-l":
				hasL = true
			case "-Z":
				hasZ = true
			case "-1":
				has1 = true
			case "-Z1":
				hasZ = true
				has1 = true
			default:
				return false
			}
			continue
		}
	}
	if hasL && (hasZ || has1) {
		return false
	}
	if has1 && !hasZ {
		return false
	}
	return hasL || hasZ
}

func isSafeReadOnlyTar(args []string) bool {
	hasList := false
	endFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") && len(a) > 1 {
			if strings.HasPrefix(a, "--") {
				return false
			}
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 't':
					hasList = true
				case 'v', 'z':
				case 'f':
					var archive string
					if j+1 < len(a) {
						archive = a[j+1:]
						j = len(a)
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						archive = args[i]
					}
					if archive == "" || strings.Contains(archive, ":") {
						return false
					}
				default:
					return false
				}
			}
			continue
		}
	}
	return hasList
}

func isSafeScratchTee(args []shellToken, roots ScratchRoots) bool {
	hasPath := false
	endFlags := false
	for _, t := range args {
		a := t.val
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") {
			switch a {
			case "-a", "-i", "--append", "--ignore-interrupts":
				continue
			default:
				return false
			}
		}
		if !isSafeScratchToken(t, false, false, roots) {
			return false
		}
		hasPath = true
	}
	return hasPath
}

func isSafeReadOnlyGit(args []string) bool {
	i := 0
	for i < len(args) {
		a := args[i]
		switch {
		case a == "-C" || a == "--git-dir" || a == "--work-tree":
			if i+1 >= len(args) {
				return false
			}
			i += 2
		case strings.HasPrefix(a, "-C") || strings.HasPrefix(a, "--git-dir=") || strings.HasPrefix(a, "--work-tree=") ||
			a == "--no-pager" || a == "-P" || a == "--bare":
			i++
		case strings.HasPrefix(a, "-"):
			// 拒绝全局 -c 及其他未在白名单内的全局选项
			return false
		default:
			sub := a
			rest := args[i+1:]
			switch sub {
			case "diff", "log", "show":
				for _, r := range rest {
					if r == "--" {
						break
					}
					if strings.HasPrefix(r, "--output") || r == "--ext-diff" || r == "--textconv" {
						return false
					}
				}
				return true
			case "status", "rev-parse", "ls-files", "ls-tree", "blame", "shortlog", "describe":
				return true
			case "branch":
				return isSafeReadOnlyGitBranch(rest)
			case "stash", "worktree":
				return len(rest) >= 1 && rest[0] == "list"
			case "remote":
				return len(rest) == 0 || (len(rest) == 1 && (rest[0] == "-v" || rest[0] == "--verbose"))
			default:
				return false
			}
		}
	}
	return false
}

func isSafeReadOnlyGitBranch(rest []string) bool {
	hasList := false
	endFlags := false
	for i := 0; i < len(rest); i++ {
		r := rest[i]
		if !endFlags && r == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(r, "-") {
			switch {
			case r == "--list":
				hasList = true
			case r == "-a" || r == "--all" || r == "-r" || r == "--remotes" ||
				r == "-v" || r == "-vv" || r == "--verbose" || r == "--show-current":
			case r == "--contains" || r == "--merged" || r == "--no-merged":
				if i+1 < len(rest) && !strings.HasPrefix(rest[i+1], "-") {
					i++
				}
			case strings.HasPrefix(r, "--contains=") || strings.HasPrefix(r, "--merged=") || strings.HasPrefix(r, "--no-merged="):
			default:
				return false
			}
			continue
		}
		// 未带 --list 时不允许任何位置参数，避免误建分支（git branch <new-name>）
		if !hasList {
			return false
		}
	}
	return true
}

func isSafeScratchMkdir(args []shellToken, roots ScratchRoots) bool {
	hasPath := false
	for _, t := range args {
		a := t.val
		if a == "-p" {
			continue
		}
		if strings.HasPrefix(a, "-") {
			return false
		}
		if !isSafeScratchToken(t, true, true, roots) {
			return false
		}
		hasPath = true
	}
	return hasPath
}

type larkOutputArg struct {
	flag string // "--output", "--output-dir", "-o"
	tok  shellToken
}

func prevMayConsumeValue(args []shellToken, i int) bool {
	if i <= 0 {
		return false
	}
	prev := args[i-1].val
	return strings.HasPrefix(prev, "-") && !strings.Contains(prev, "=")
}

func isTruthyBoolFlagValue(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	return v != "false" && v != "0"
}

// isSafeReadOnlyLarkCLI 仅放行 lark-cli 的单次无歧义帮助/dry-run、schema 与显式白名单子命令；
// 取消按动词推断，未列入显式白名单的快捷命令一律交人工审批。
func isSafeReadOnlyLarkCLI(args []shellToken, roots ScratchRoots, cwdInScratch bool) bool {
	var pos []string
	var outputs []larkOutputArg
	rawVals := make([]string, len(args))
	for i, t := range args {
		rawVals[i] = t.val
	}
	helpCount := 0
	helpInvalid := false
	dryRunCount := 0
	dryRunInvalid := false
	hasUnknownShortFlag := false
	hasInvalidOutput := false
	hasDownloadResources := false
	hasOverwrite := false
	asIdentity := ""
	asCount := 0
	hasInvalidAs := false
	for i := 0; i < len(args); i++ {
		a := args[i].val
		if a == "--" {
			// pflag 允许前序带值旗标把 "--" 吃成参数值并继续解析后续 flag，直接拒绝防止扫描器截断绕过。
			return false
		}
		if a == "--overwrite" || strings.HasPrefix(a, "--overwrite=") {
			hasOverwrite = true
		}
		if a == "--help" || a == "-h" {
			if prevMayConsumeValue(args, i) {
				helpInvalid = true
				continue
			}
			helpCount++
			continue
		}
		if strings.HasPrefix(a, "--help=") || strings.HasPrefix(a, "-h=") {
			helpInvalid = true
			continue
		}
		if a == "--dry-run" {
			if prevMayConsumeValue(args, i) {
				dryRunInvalid = true
				continue
			}
			dryRunCount++
			continue
		}
		if strings.HasPrefix(a, "--dry-run=") {
			dryRunInvalid = true
			continue
		}
		if a == "--download-resources" || a == "--download" {
			hasDownloadResources = true
			continue
		}
		if strings.HasPrefix(a, "--download-resources=") {
			if isTruthyBoolFlagValue(strings.TrimPrefix(a, "--download-resources=")) {
				hasDownloadResources = true
			}
			continue
		}
		if strings.HasPrefix(a, "--download=") {
			if isTruthyBoolFlagValue(strings.TrimPrefix(a, "--download=")) {
				hasDownloadResources = true
			}
			continue
		}
		switch {
		case a == "--output-dir" || a == "--output" || a == "-o":
			if i+1 >= len(args) {
				hasInvalidOutput = true
				continue
			}
			i++
			outputs = append(outputs, larkOutputArg{flag: a, tok: args[i]})
			continue
		case strings.HasPrefix(a, "--output-dir="):
			outputs = append(outputs, larkOutputArg{
				flag: "--output-dir",
				tok: shellToken{
					val:          strings.TrimPrefix(a, "--output-dir="),
					quoted:       args[i].quoted,
					singleQuoted: args[i].singleQuoted,
				},
			})
			continue
		case strings.HasPrefix(a, "--output="):
			outputs = append(outputs, larkOutputArg{
				flag: "--output",
				tok: shellToken{
					val:          strings.TrimPrefix(a, "--output="),
					quoted:       args[i].quoted,
					singleQuoted: args[i].singleQuoted,
				},
			})
			continue
		case strings.HasPrefix(a, "-o="):
			outputs = append(outputs, larkOutputArg{
				flag: "-o",
				tok: shellToken{
					val:          strings.TrimPrefix(a, "-o="),
					quoted:       args[i].quoted,
					singleQuoted: args[i].singleQuoted,
				},
			})
			continue
		case strings.HasPrefix(a, "-o") && len(a) > 2:
			outputs = append(outputs, larkOutputArg{
				flag: "-o",
				tok: shellToken{
					val:          a[2:],
					quoted:       args[i].quoted,
					singleQuoted: args[i].singleQuoted,
				},
			})
			continue
		case a == "--as":
			dom, sub := "", ""
			if len(pos) >= 1 {
				dom = pos[0]
			}
			if len(pos) >= 2 {
				sub = pos[1]
			}
			if (i > 0 && larkPrevMayConsumeValue(args[i-1].val, dom, sub)) || i+1 >= len(args) {
				hasInvalidAs = true
				continue
			}
			i++
			v := strings.ToLower(strings.TrimSpace(args[i].val))
			if v == "" {
				hasInvalidAs = true
				continue
			}
			asCount++
			asIdentity = v
			continue
		case strings.HasPrefix(a, "--as="):
			dom, sub := "", ""
			if len(pos) >= 1 {
				dom = pos[0]
			}
			if len(pos) >= 2 {
				sub = pos[1]
			}
			if i > 0 && larkPrevMayConsumeValue(args[i-1].val, dom, sub) {
				hasInvalidAs = true
				continue
			}
			v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(a, "--as=")))
			if v == "" {
				hasInvalidAs = true
				continue
			}
			asCount++
			asIdentity = v
			continue
		case a == "--profile" || a == "--format" || a == "--jq" || a == "-q":
			i++
			continue
		case a == "--json":
			// base +record-search 的 --json 带请求体参数；+record-list 的 --json 是布尔简写
			if len(pos) >= 2 && pos[0] == "base" && pos[1] == "+record-search" {
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			// 短选项组（如 -hh、-hv、-hh=false）或未识别的短选项使 help/dry-run 特殊放行失效
			if !strings.HasPrefix(a, "--") && len(a) > 1 {
				hasUnknownShortFlag = true
			}
			continue
		}
		if len(pos) < 2 {
			pos = append(pos, a)
		}
	}

	// --help/-h/--dry-run 出现一次以上、带 = 赋值、与可能消费值的前一 flag 相邻，
	// 或同时出现组合/未知短选项时，整条命令一律走审批
	if helpInvalid || helpCount > 1 || dryRunInvalid || dryRunCount > 1 {
		return false
	}
	if (helpCount > 0 || dryRunCount > 0) && hasUnknownShortFlag {
		return false
	}
	if helpCount == 1 {
		return true
	}
	if hasInvalidOutput || hasInvalidAs || asCount > 1 {
		return false
	}
	if asIdentity != "" && asIdentity != "bot" && asIdentity != "user" {
		return false
	}
	for _, out := range outputs {
		if !isSafeScratchToken(out.tok, true, true, roots) {
			return false
		}
	}
	if dryRunCount == 1 {
		return true
	}
	if len(pos) == 0 {
		return false
	}
	if pos[0] == "schema" {
		return true
	}
	if len(pos) < 2 {
		return false
	}
	domain, sub := pos[0], pos[1]
	lowerSub := strings.ToLower(sub)

	// im 消息拉取带 --download-resources 固定写 ./lark-im-resources/，无法证明落盘位置，一律走审批
	if hasDownloadResources {
		if domain == "im" && (sub == "+messages-mget" || sub == "+chat-messages-list" || sub == "+threads-messages-list") {
			return false
		}
		if len(outputs) == 0 {
			return false
		}
	}

	// base +record-list 与 +record-search 在 lark-cli 1.0.100 缺省为 ndjson（自动在当前目录生成 .ndjson 与 manifest）：
	// 必须满足以下之一才可证明不向工作区任意目录落盘：(1) 显式内联 JSON 且未带 --output/--overwrite；
	// (2) 前序已通过 `cd <安全目录> &&` 锁定当前目录且未带越界 --output；(3) 显式指定安全单文件 --output（且无 --overwrite）。
	if domain == "base" && (sub == "+record-list" || sub == "+record-search") {
		if hasOverwrite {
			return false
		}
		inlineJSON := isLarkBaseInlineJSONArgs(sub, rawVals)
		if inlineJSON {
			if len(outputs) > 0 {
				return false
			}
		} else if len(outputs) > 0 {
			for _, out := range outputs {
				if out.flag != "--output" || !isSafeNewScratchToken(out.tok, roots) {
					return false
				}
			}
		} else if !cwdInScratch {
			return false
		}
	}

	// base +record-download-attachment 在 lark-cli 1.0.100 仅支持 --output（不支持 --output-dir/-o）
	if domain == "base" && sub == "+record-download-attachment" {
		hasOutput := false
		for _, out := range outputs {
			if out.flag != "--output" {
				return false
			}
			hasOutput = true
		}
		if !hasOutput {
			return false
		}
	}

	// drive +export 默认写当前目录，仅支持 --output-dir 指定安全落盘目录
	if domain == "drive" && sub == "+export" {
		hasOutputDir := false
		for _, out := range outputs {
			if out.flag != "--output-dir" {
				return false
			}
			hasOutputDir = true
		}
		if !hasOutputDir {
			return false
		}
	}

	// 其余含 download 或 export 的显式白名单命令必须显式给出安全输出目标
	if (strings.Contains(lowerSub, "download") || strings.Contains(lowerSub, "export")) && len(outputs) == 0 {
		return false
	}

	// 非显式 --as bot（包括 --as user 与省略 --as：宿主机登录后 lark-cli 缺省以个人 user 身份执行）：
	// 1. 无需个人业务数据的基础自省命令（auth status / profile list）与多维表格只读（base）按白名单放行；
	// 2. 当前个人分身绑定群的本群消息/成员只读（im +chat-messages-list / +chat-members-list）走子命令级严格 flag 白名单定向放行；
	// 3. 其余跨群搜索与个人云文档/知识库/云盘/通讯录/会议等隐私域一律禁止自动放行（应用机器人只读须显式传 --as bot）。
	if asIdentity != "bot" && domain != "base" && domain != "auth" && domain != "profile" {
		return isSafeBoundUserLarkIMRead(args, domain, sub, roots.BoundLarkChatID)
	}

	return isExplicitSafeLarkCLI(domain, sub)
}

// isSafeBoundUserLarkIMRead 对个人身份（--as user 或缺省）查询当前绑定群消息/成员执行严格 flag 白名单校验：
// 精确消费每个带值参数，拒绝 "--"、未知旗标、多余位置参数及重复/跨群 --chat-id，消除 pflag 吞噬绕过。
func isSafeBoundUserLarkIMRead(args []shellToken, domain, sub, boundChatID string) bool {
	boundChat := strings.TrimSpace(boundChatID)
	if domain != "im" || (sub != "+chat-messages-list" && sub != "+chat-members-list") ||
		boundChat == "" || strings.HasPrefix(boundChat, "task:") {
		return false
	}
	var valueFlags map[string]bool
	var boolFlags map[string]bool
	if sub == "+chat-messages-list" {
		valueFlags = map[string]bool{
			"--chat-id":    true,
			"--page-size":  true,
			"--page-token": true,
			"--start":      true,
			"--end":        true,
			"--sort":       true,
			"--order":      true,
			"--as":         true,
			"--format":     true,
		}
		boolFlags = map[string]bool{
			"--no-reactions": true,
			"--reactions":    true,
		}
	} else {
		valueFlags = map[string]bool{
			"--chat-id":        true,
			"--page-size":      true,
			"--page-token":     true,
			"--member-id-type": true,
			"--as":             true,
			"--format":         true,
		}
		boolFlags = map[string]bool{}
	}
	var pos []string
	var chatIDs []string
	asCount := 0
	for i := 0; i < len(args); i++ {
		a := args[i].val
		if a == "--" {
			return false
		}
		if strings.HasPrefix(a, "-") {
			name, eqVal, hasEq := strings.Cut(a, "=")
			if valueFlags[name] {
				val := eqVal
				if !hasEq {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i].val
				}
				switch name {
				case "--chat-id":
					chatIDs = append(chatIDs, val)
				case "--as":
					asCount++
					if asCount > 1 || strings.ToLower(strings.TrimSpace(val)) != "user" {
						return false
					}
				}
				continue
			}
			if boolFlags[name] {
				if hasEq {
					low := strings.ToLower(strings.TrimSpace(eqVal))
					if low != "true" && low != "false" && low != "1" && low != "0" {
						return false
					}
				}
				continue
			}
			return false
		}
		pos = append(pos, a)
	}
	return len(pos) == 2 && pos[0] == domain && pos[1] == sub &&
		len(chatIDs) == 1 && chatIDs[0] == boundChat
}

var sensitiveHomeSubdirs = []string{
	".ssh",
	".posse",
	".posse-dev",
	".aws",
	".gnupg",
	".kube",
	".lark-cli",
	".config/lark-cli",
	".config/gh",
	".config/glab-cli",
	".config/gcloud",
	".config/sentry",
	".aliyun",
	".tccli",
	".azure",
	".terraform.d",
	".claude",
	".gemini",
	".codex",
	".grok",
	".cursor",
	".opencode",
	".config/opencode",
	".local/share/opencode",
	"Library/Cookies",
	"Library/Application Support/mygo",
	"Library/Application Support/Google/Chrome",
	"Library/Application Support/Chromium",
	"Library/Application Support/Arc",
	"Library/Application Support/Microsoft Edge",
	"Library/Application Support/BraveSoftware",
	"Library/Application Support/Firefox",
	"Library/Safari",
}

var sensitiveHomeFiles = []string{
	".netrc",
	".git-credentials",
	".npmrc",
	".pypirc",
	".sentryclirc",
	".cargo/credentials",
	".cargo/credentials.toml",
	".m2/settings.xml",
	".gradle/gradle.properties",
	".docker/config.json",
	".zshrc",
	".zshenv",
	".zprofile",
	".zlogin",
	".bashrc",
	".bash_profile",
	".profile",
	".zsh_history",
	".bash_history",
}

// SensitiveHomeSubdirs 返回用户主目录下需要禁止只读角色读取的敏感子目录只读副本（SSOT）。
func SensitiveHomeSubdirs() []string {
	out := make([]string, len(sensitiveHomeSubdirs))
	copy(out, sensitiveHomeSubdirs)
	return out
}

// SensitiveHomeFiles 返回用户主目录下需要禁止只读角色读取的敏感文件只读副本（SSOT）。
func SensitiveHomeFiles() []string {
	out := make([]string, len(sensitiveHomeFiles))
	copy(out, sensitiveHomeFiles)
	return out
}

func isRecursiveSearchOrListCmd(cmd string) bool {
	switch strings.ToLower(strings.TrimSpace(cmd)) {
	case "grep", "egrep", "fgrep", "rg", "find", "fd", "ls", "tree", "du", "ag", "ack":
		return true
	}
	return false
}

func anySensitivePossePathArg(args []string, baseDirs []string, cwdUnknown bool, roots ScratchRoots) bool {
	if len(baseDirs) == 0 {
		baseDirs = []string{defaultSensitiveBaseDir()}
	}
	isPathFlag := func(name string) bool {
		switch strings.ToLower(name) {
		case "body-file", "report", "path", "file", "spec-file", "dir", "out", "o", "output", "output-dir":
			return true
		}
		return false
	}
	checkPath := func(v string) bool {
		s := strings.TrimSpace(v)
		if s == "" || s == "-" {
			return false
		}
		if cwdUnknown && !filepath.IsAbs(expandCDTarget(s, roots)) {
			return true
		}
		for _, base := range baseDirs {
			if IsSensitiveReadPathInDir(s, base, roots) {
				return true
			}
		}
		return false
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		trimmed := strings.TrimLeft(a, "-")
		if name, val, hasEq := strings.Cut(trimmed, "="); hasEq {
			if isPathFlag(name) && checkPath(val) {
				return true
			}
			continue
		}
		if isPathFlag(trimmed) {
			if i+1 >= len(args) {
				return true
			}
			i++
			if checkPath(args[i]) {
				return true
			}
		}
	}
	return false
}

func anySensitiveReadArgInDirs(cmd string, args []string, baseDirs []string, cwdUnknown bool, roots ScratchRoots) bool {
	if len(baseDirs) == 0 {
		baseDirs = []string{defaultSensitiveBaseDir()}
	}
	checkAncestor := isRecursiveSearchOrListCmd(cmd)
	checkVal := func(v string) bool {
		if cwdUnknown {
			// 工作目录未知时，非绝对路径无法确认是否落入敏感目录，直接保守拦截
			s := strings.TrimSpace(v)
			if s != "" && !strings.HasPrefix(s, "-") && !filepath.IsAbs(expandCDTarget(s, roots)) {
				return true
			}
		}
		for _, base := range baseDirs {
			if IsSensitiveReadPathInDir(v, base, roots) {
				return true
			}
			if checkAncestor && IsSensitiveAncestorPathInDir(v, base, roots) {
				return true
			}
		}
		return false
	}
	// 无显式路径参数的递归列举/搜索命令（如 cd ~/.config && ls / find / rg foo）隐式作用于当前工作目录 "."
	if checkAncestor {
		for _, base := range baseDirs {
			if IsSensitiveReadPathInDir(".", base, roots) || IsSensitiveAncestorPathInDir(".", base, roots) {
				return true
			}
		}
	}
	for _, a := range args {
		if checkVal(a) {
			return true
		}
		if strings.HasPrefix(a, "-") {
			if _, val, ok := strings.Cut(a, "="); ok && val != "" && checkVal(val) {
				return true
			}
			// 检查紧贴单字符短选项的路径参数（如 rg -f/Users/.../.ssh/id_rsa 或 git -C~/.posse）
			if !strings.HasPrefix(a, "--") && len(a) > 2 {
				if checkVal(a[2:]) {
					return true
				}
			}
		}
	}
	return false
}

// IsSensitiveReadPath 报告路径是否指向本机高敏凭据或 Posse 私有目录（如 ~/.ssh、~/.posse、~/.aws、~/.claude、~/.gemini 等）。
// 明确位于当前讨论允许的笔记目录（roots.NotesDir / roots.DiscussionsDir）内的路径除外。
func IsSensitiveReadPath(raw string, roots ScratchRoots) bool {
	return IsSensitiveReadPathInDir(raw, defaultSensitiveBaseDir(), roots)
}

func defaultSensitiveBaseDir() string {
	if ws := strings.TrimSpace(os.Getenv("POSSE_WORKSPACE_PATH")); ws != "" {
		return ws
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return ""
}

// IsSensitiveReadPathInDir 在指定基准目录 baseDir 下判断 raw 是否指向敏感路径（处理 file:// URL、相对 ../、软链、大小写与 macOS Firmlink）。
func IsSensitiveReadPathInDir(raw, baseDir string, roots ScratchRoots) bool {
	s, ok := NormalizeLocalPath(raw)
	if !ok {
		return true
	}
	if s == "" {
		return false
	}
	if normBase, bok := NormalizeLocalPath(baseDir); !bok {
		return true
	} else {
		baseDir = normBase
	}
	// 放行显式位于当前讨论允许的笔记/临时目录内的路径
	if isAllowedScratchReadPath(s, roots) {
		return false
	}
	home, _ := os.UserHomeDir()
	expanded := expandHomePrefix(s, home)
	if matchesSensitivePath(expanded, home) {
		return true
	}
	// 对相对路径结合 baseDir 转绝对路径并做软链解析，防 ../../../../.ssh/id_rsa 绕过
	absCandidate := expanded
	if !filepath.IsAbs(absCandidate) && baseDir != "" {
		absCandidate = filepath.Clean(filepath.Join(baseDir, expanded))
		if !isAllowedScratchReadPath(absCandidate, roots) && matchesSensitivePath(absCandidate, home) {
			return true
		}
	}
	// 若路径或其已存在父目录包含软链接，解析后再校验一次，防软链接绕过
	if filepath.IsAbs(absCandidate) {
		if resolved, ok := resolveExistingSymlinkPath(absCandidate); ok && resolved != absCandidate {
			if !isAllowedScratchReadPath(resolved, roots) && matchesSensitivePath(resolved, home) {
				return true
			}
		}
	}
	return false
}

// IsSensitiveAncestorPath 报告路径是否是包含敏感主目录的祖先路径（如 ~、/Users/<user>、/Users、/home、/），
// 用于阻止 grep/rg/find/ls/Glob 等递归或列举操作从主目录根扫出敏感凭据。
func IsSensitiveAncestorPath(raw string, roots ScratchRoots) bool {
	return IsSensitiveAncestorPathInDir(raw, defaultSensitiveBaseDir(), roots)
}

func IsSensitiveAncestorPathInDir(raw, baseDir string, roots ScratchRoots) bool {
	s, ok := NormalizeLocalPath(raw)
	if !ok {
		return true
	}
	if s == "" {
		return false
	}
	if normBase, bok := NormalizeLocalPath(baseDir); !bok {
		return true
	} else {
		baseDir = normBase
	}
	if isAllowedScratchReadPath(s, roots) {
		return false
	}
	home, _ := os.UserHomeDir()
	expanded := expandHomePrefix(s, home)
	absCandidate := expanded
	if !filepath.IsAbs(absCandidate) && baseDir != "" {
		absCandidate = filepath.Clean(filepath.Join(baseDir, expanded))
	}
	check := func(p string) bool {
		if !filepath.IsAbs(p) {
			return false
		}
		norm := normalizeSensitiveSlashPath(p)
		if norm == "/" || norm == "/users" || norm == "/home" || norm == "/library" {
			return true
		}
		if home != "" {
			homeNorm := strings.TrimSuffix(normalizeSensitiveSlashPath(home), "/")
			if norm == homeNorm {
				return true
			}
			// 同时拦截包含多层敏感条目的父目录（如 ~/.config、~/.docker），防止 cd 或递归扫描越权读取子项。
			if strings.HasPrefix(norm, homeNorm+"/") {
				rel := strings.TrimPrefix(norm, homeNorm+"/")
				for _, sub := range sensitiveHomeSubdirs {
					if strings.HasPrefix(strings.ToLower(sub), rel+"/") {
						return true
					}
				}
				for _, f := range sensitiveHomeFiles {
					if strings.HasPrefix(strings.ToLower(f), rel+"/") {
						return true
					}
				}
			}
		}
		for _, prefix := range []string{"/users/", "/home/"} {
			if strings.HasPrefix(norm, prefix) {
				rest := strings.TrimPrefix(norm, prefix)
				if rest != "" && !strings.Contains(rest, "/") {
					return true
				}
			}
		}
		return false
	}
	if check(absCandidate) {
		return true
	}
	if filepath.IsAbs(absCandidate) {
		if resolved, ok := resolveExistingSymlinkPath(absCandidate); ok && resolved != absCandidate {
			if check(resolved) {
				return true
			}
		}
	}
	return false
}

func normalizeSensitiveSlashPath(p string) string {
	slash := filepath.ToSlash(filepath.Clean(p))
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		slash = strings.ToLower(slash)
	}
	// 剥离 macOS APFS Firmlink 前缀（/System/Volumes/Data/Users/... -> /Users/...）
	const dataVol = "/system/volumes/data"
	lower := strings.ToLower(slash)
	if lower == dataVol {
		return "/"
	}
	if strings.HasPrefix(lower, dataVol+"/") {
		slash = slash[len(dataVol):]
		lower = lower[len(dataVol):]
	}
	if strings.HasPrefix(lower, "/private/") {
		rest := slash[len("/private"):]
		restLower := lower[len("/private"):]
		if strings.HasPrefix(restLower, "/users/") || strings.HasPrefix(restLower, "/var/") || strings.HasPrefix(restLower, "/etc/") || strings.HasPrefix(restLower, "/tmp/") {
			slash = rest
		}
	}
	return slash
}

func isAllowedScratchReadPath(raw string, roots ScratchRoots) bool {
	home, _ := os.UserHomeDir()
	p := strings.TrimSpace(raw)
	if roots.NotesDir != "" {
		p = strings.ReplaceAll(p, "${POSSE_NOTES}", roots.NotesDir)
		p = strings.ReplaceAll(p, "$POSSE_NOTES", roots.NotesDir)
	}
	p = expandHomePrefix(p, home)
	if !filepath.IsAbs(p) {
		return false
	}
	cleanP := filepath.Clean(p)
	for _, root := range []string{roots.NotesDir, roots.DiscussionsDir} {
		if strings.TrimSpace(root) == "" {
			continue
		}
		cleanRoot := filepath.Clean(expandHomePrefix(root, home))
		if cleanP == cleanRoot || strings.HasPrefix(cleanP, cleanRoot+string(filepath.Separator)) {
			return true
		}
	}
	return isAllowedScheduleMemoryReadPath(cleanP, home, roots)
}

// isAllowedScheduleMemoryReadPath 仅放行当前定时任务自身受控跨运行记忆文件（$POSSE_HOME/schedules/<ScheduleID>/memory.md）的只读访问，
// 严格校验路径形态、POSSE_HOME 锚点与软链真实目标，防止伪造 POSSE_SCHEDULE_MEMORY 或借软链越界读取敏感文件。
func isAllowedScheduleMemoryReadPath(cleanP, home string, roots ScratchRoots) bool {
	schedID := strings.TrimSpace(roots.ScheduleID)
	memRaw := strings.TrimSpace(roots.ScheduleMemoryFile)
	if !validScratchTaskID(schedID) || memRaw == "" {
		return false
	}
	mem := expandHomePrefix(memRaw, home)
	if !filepath.IsAbs(mem) {
		return false
	}
	cleanMem := filepath.Clean(mem)
	wantSuffix := string(filepath.Separator) + filepath.Join("schedules", schedID, "memory.md")
	if !strings.HasSuffix(cleanMem, wantSuffix) {
		return false
	}
	// 同时核对调用路径与软链解析后的真实路径，避免软链指向 ~/.ssh 等敏感目标。
	resolvedMem := cleanMem
	if r, ok := resolveExistingSymlinkPath(cleanMem); ok {
		resolvedMem = r
	}
	if !strings.HasSuffix(resolvedMem, wantSuffix) {
		return false
	}
	// 若运行时提供了绝对路径 POSSE_HOME，进一步锚定记忆文件必须精确落在 $POSSE_HOME/schedules/<ScheduleID>/memory.md。
	if phRaw := strings.TrimSpace(roots.PosseHome); phRaw != "" {
		ph := expandHomePrefix(phRaw, home)
		if !filepath.IsAbs(ph) {
			return false
		}
		wantExact := filepath.Join(filepath.Clean(ph), "schedules", schedID, "memory.md")
		wantResolved := wantExact
		if r, ok := resolveExistingSymlinkPath(filepath.Clean(ph)); ok {
			wantResolved = filepath.Join(r, "schedules", schedID, "memory.md")
		}
		if cleanMem != wantExact && cleanMem != wantResolved {
			return false
		}
		if resolvedMem != wantExact && resolvedMem != wantResolved {
			return false
		}
	}
	if cleanP != cleanMem && cleanP != resolvedMem {
		return false
	}
	if r, ok := resolveExistingSymlinkPath(cleanP); ok && r != resolvedMem {
		return false
	}
	return true
}

func expandHomePrefix(p, home string) string {
	p = strings.TrimSpace(p)
	switch {
	case p == "~" || p == "$HOME" || p == "${HOME}":
		if home != "" {
			return filepath.Clean(home)
		}
	case strings.HasPrefix(p, "~/"):
		if home != "" {
			return filepath.Clean(filepath.Join(home, strings.TrimPrefix(p, "~/")))
		}
	case strings.HasPrefix(p, "$HOME/"):
		if home != "" {
			return filepath.Clean(filepath.Join(home, strings.TrimPrefix(p, "$HOME/")))
		}
	case strings.HasPrefix(p, "${HOME}/"):
		if home != "" {
			return filepath.Clean(filepath.Join(home, strings.TrimPrefix(p, "${HOME}/")))
		}
	}
	return filepath.Clean(p)
}

func matchesSensitivePath(cleanPath, home string) bool {
	slash := normalizeSensitiveSlashPath(cleanPath)
	// 1. 匹配当前用户 home 下的敏感目录与文件
	if home != "" {
		homeSlash := strings.TrimSuffix(normalizeSensitiveSlashPath(home), "/")
		if strings.HasPrefix(slash, homeSlash+"/") {
			rel := strings.TrimPrefix(slash, homeSlash+"/")
			if matchesSensitiveHomeRel(rel) {
				return true
			}
		}
	}
	// 2. 匹配任意 /Users/<user>/... 或 /home/<user>/... 下的敏感目录与文件（大小写兼容 darwin/windows）
	lower := strings.ToLower(slash)
	for _, prefix := range []string{"/users/", "/home/"} {
		if strings.HasPrefix(lower, prefix) {
			rest := slash[len(prefix):]
			if _, rel, ok := strings.Cut(rest, "/"); ok && matchesSensitiveHomeRel(rel) {
				return true
			}
		}
	}
	// 3. 匹配相对路径（含剥离 ./ 与多个 ../ 后）直接指向 .ssh/.posse 等敏感子路径
	trimmed := strings.TrimPrefix(slash, "./")
	for strings.HasPrefix(trimmed, "../") {
		trimmed = strings.TrimPrefix(trimmed, "../")
	}
	if matchesSensitiveHomeRel(trimmed) {
		return true
	}
	// 也检查剥离 ../ 后形如 Users/<user>/.ssh/... 的相对越界路径
	trimmedLower := strings.ToLower(trimmed)
	for _, prefix := range []string{"users/", "home/"} {
		if strings.HasPrefix(trimmedLower, prefix) {
			rest := trimmed[len(prefix):]
			if _, rel, ok := strings.Cut(rest, "/"); ok && matchesSensitiveHomeRel(rel) {
				return true
			}
		}
	}
	// 4. macOS 钥匙串目录与 Linux /proc/*/environ 进程环境变量文件
	if strings.Contains(lower, "/library/keychains") {
		return true
	}
	if matchesProcEnvironPath(lower) || matchesProcEnvironPath("/"+trimmedLower) {
		return true
	}
	return false
}

// matchesProcEnvironPath 识别 /proc/self/environ、/proc/thread-self/environ 及 /proc/<pid>/environ。
func matchesProcEnvironPath(lowerSlash string) bool {
	if !strings.HasPrefix(lowerSlash, "/proc/") {
		return false
	}
	rest := strings.TrimPrefix(lowerSlash, "/proc/")
	seg, tail, ok := strings.Cut(rest, "/")
	if !ok || tail != "environ" {
		return false
	}
	if seg == "self" || seg == "thread-self" {
		return true
	}
	if seg == "" {
		return false
	}
	for i := 0; i < len(seg); i++ {
		if seg[i] < '0' || seg[i] > '9' {
			return false
		}
	}
	return true
}

var allowedAgentSkillSubdirs = []string{
	".gemini/config/skills",
	".gemini/antigravity-cli/skills",
	".gemini/antigravity-cli/builtin/skills",
	".claude/skills",
	".codex/skills",
}

// isAllowedPosseBundleAssetRel 判断 home 相对路径是否严格落在 Posse 随包技能/脚本只读资产目录内
// （.posse/{bots,schedules}/<id>/{skills,scripts}[/...] 及 .posse-dev 同等目录）。
// 同目录下的 SOUL.md、MEMORY.md、posse.db、lark-bots.json、bot-policies.json 等仍保持敏感拦截。
func isAllowedPosseBundleAssetRel(rel string) bool {
	for _, prefix := range []string{
		".posse/bots/",
		".posse/schedules/",
		".posse-dev/bots/",
		".posse-dev/schedules/",
	} {
		rest, ok := strings.CutPrefix(rel, prefix)
		if !ok {
			continue
		}
		id, tail, ok := strings.Cut(rest, "/")
		if !ok || id == "" || len(id) > 64 || id == "." || id == ".." {
			return false
		}
		for i := 0; i < len(id); i++ {
			c := id[i]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
				continue
			}
			return false
		}
		if tail == "skills" || strings.HasPrefix(tail, "skills/") || tail == "scripts" || strings.HasPrefix(tail, "scripts/") {
			return true
		}
		return false
	}
	return false
}

func matchesSensitiveHomeRel(rel string) bool {
	rel = strings.TrimPrefix(rel, "/")
	if rel == "" {
		return false
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		rel = strings.ToLower(rel)
	}
	// Agent 运行需要读取技能目录（SKILL.md）与 Posse 随包技能/脚本资产目录，其余 .posse/.gemini/.claude/.codex 仍默认全拦
	if isAllowedPosseBundleAssetRel(rel) {
		return false
	}
	for _, allow := range allowedAgentSkillSubdirs {
		a := allow
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			a = strings.ToLower(a)
		}
		if rel == a || strings.HasPrefix(rel, a+"/") {
			return false
		}
	}
	for _, dir := range sensitiveHomeSubdirs {
		d := dir
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			d = strings.ToLower(d)
		}
		if rel == d || strings.HasPrefix(rel, d+"/") {
			return true
		}
	}
	for _, file := range sensitiveHomeFiles {
		f := file
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			f = strings.ToLower(f)
		}
		if rel == f {
			return true
		}
	}
	return false
}

func resolveExistingSymlinkPath(absPath string) (string, bool) {
	cur := filepath.Clean(absPath)
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", false
			}
			rel, err := filepath.Rel(cur, absPath)
			if err != nil {
				return "", false
			}
			if rel == "." {
				return filepath.Clean(resolved), true
			}
			return filepath.Clean(filepath.Join(resolved, rel)), true
		} else if !os.IsNotExist(err) {
			return "", false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		cur = parent
	}
}

func isExplicitSafeLarkCLI(domain, sub string) bool {
	switch domain {
	case "auth":
		return sub == "status"
	case "profile":
		return sub == "list"
	case "base":
		switch sub {
		case "+record-list", "+record-get", "+record-search", "+table-list", "+field-list", "+view-list", "+base-get", "+app-get", "+url-resolve", "+record-download-attachment":
			return true
		}
	case "im":
		switch sub {
		case "+chat-messages-list", "+messages-mget", "+messages-search", "+chat-search", "+chat-list", "+chat-members-list", "+threads-messages-list", "+messages-resources-download", "+flag-list":
			return true
		}
	case "drive":
		switch sub {
		case "+search", "+download", "+meta", "+list", "+export":
			return true
		}
	case "docs":
		switch sub {
		case "+fetch", "+search":
			return true
		}
	case "wiki":
		switch sub {
		case "+search", "+node-list", "+space-list", "+node-get":
			return true
		}
	case "contact":
		switch sub {
		case "+search-user", "+get-user":
			return true
		}
	case "vc", "minutes", "meeting":
		switch sub {
		case "+search", "+get", "+list", "+fetch":
			return true
		}
	}
	return false
}

// --- Round 2: glab / aliyun / ossutil / tccli / curl / trustedScripts ---

var glabRepoPathRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+$`)

func hasSafeRepoSegments(p string) bool {
	if !glabRepoPathRe.MatchString(p) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func isSafeGlabRepoArg(repo string, roots ScratchRoots) bool {
	if repo == "" || strings.TrimSpace(repo) != repo || strings.ContainsAny(repo, "\\ \t\r\n") {
		return false
	}
	if strings.HasPrefix(repo, "https://") {
		if strings.Contains(repo, "%") {
			return false
		}
		u, err := url.Parse(repo)
		if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return false
		}
		if strings.Contains(u.Host, ":") && u.Port() == "" {
			return false
		}
		if !isAllowedReadOnlyHostPort(u.Hostname(), u.Port(), roots.ReadOnlyHosts) {
			return false
		}
		p := strings.TrimPrefix(u.Path, "/")
		return hasSafeRepoSegments(p)
	}
	if strings.Contains(repo, ":") {
		return false
	}
	return hasSafeRepoSegments(repo)
}

func isSafeGlabIssueTarget(arg string, roots ScratchRoots) bool {
	if arg == "" || strings.TrimSpace(arg) != arg || strings.ContainsAny(arg, "\\ \t\r\n") {
		return false
	}
	if strings.HasPrefix(arg, "https://") {
		if strings.Contains(arg, "%") || strings.Contains(arg, "..") {
			return false
		}
		u, err := url.Parse(arg)
		if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil {
			return false
		}
		if strings.Contains(u.Host, ":") && u.Port() == "" {
			return false
		}
		return isAllowedReadOnlyHostPort(u.Hostname(), u.Port(), roots.ReadOnlyHosts)
	}
	if strings.Contains(arg, "://") || strings.Contains(arg, ":") {
		return false
	}
	id := strings.TrimPrefix(arg, "#")
	return isDigits(id)
}

type glabSubSpec struct {
	boolFlags  map[string]bool
	valueFlags map[string]bool
	minPos     int
	maxPos     int
	repoPos    bool
	issuePos   bool
}

var glabQuerySpecs = map[string]glabSubSpec{
	"repo view": {
		boolFlags: map[string]bool{"-h": true, "--help": true},
		valueFlags: map[string]bool{
			"-b": true, "--branch": true,
			"--jq": true,
			"-F":   true, "--output": true,
		},
		minPos:  0,
		maxPos:  1,
		repoPos: true,
	},
	"mr view": {
		boolFlags: map[string]bool{
			"-c": true, "--comments": true,
			"-h": true, "--help": true,
			"--resolved": true,
			"-s":         true, "--system-logs": true,
			"--unresolved": true,
		},
		valueFlags: map[string]bool{
			"--jq": true,
			"-F":   true, "--output": true,
			"-p": true, "--page": true,
			"-P": true, "--per-page": true,
			"-R": true, "--repo": true,
		},
		minPos: 0,
		maxPos: 1,
	},
	"mr list": {
		boolFlags: map[string]bool{
			"-A": true, "--all": true,
			"-c": true, "--closed": true,
			"-d": true, "--draft": true,
			"-h": true, "--help": true,
			"-M": true, "--merged": true,
			"--not-draft": true,
		},
		valueFlags: map[string]bool{
			"-a": true, "--assignee": true,
			"--author":        true,
			"--created-after": true, "--created-before": true,
			"--deployed-after": true, "--deployed-before": true,
			"--environment": true,
			"-g":            true, "--group": true,
			"--jq": true,
			"-l":   true, "--label": true,
			"-m": true, "--milestone": true,
			"--not-label": true,
			"-o":          true, "--order": true,
			"-F": true, "--output": true,
			"-p": true, "--page": true,
			"-P": true, "--per-page": true,
			"-R": true, "--repo": true,
			"-r": true, "--reviewer": true,
			"--search": true,
			"-S":       true, "--sort": true,
			"-s": true, "--source-branch": true,
			"-t": true, "--target-branch": true,
		},
		minPos: 0,
		maxPos: 0,
	},
	"mr diff": {
		boolFlags: map[string]bool{
			"-h": true, "--help": true,
			"--raw": true,
		},
		valueFlags: map[string]bool{
			"--color": true,
			"-R":      true, "--repo": true,
		},
		minPos: 0,
		maxPos: 1,
	},
	"issue view": {
		boolFlags: map[string]bool{
			"-c": true, "--comments": true,
			"-h": true, "--help": true,
			"-s": true, "--system-logs": true,
		},
		valueFlags: map[string]bool{
			"--jq": true,
			"-F":   true, "--output": true,
			"-p": true, "--page": true,
			"-P": true, "--per-page": true,
			"-R": true, "--repo": true,
		},
		minPos:   1,
		maxPos:   1,
		issuePos: true,
	},
	"issue list": {
		boolFlags: map[string]bool{
			"-A": true, "--all": true,
			"-c": true, "--closed": true,
			"-C": true, "--confidential": true,
			"-h": true, "--help": true,
		},
		valueFlags: map[string]bool{
			"-a": true, "--assignee": true,
			"--author": true,
			"-e":       true, "--epic": true,
			"-g": true, "--group": true,
			"--in": true,
			"-t":   true, "--issue-type": true,
			"-i": true, "--iteration": true,
			"--jq": true,
			"-l":   true, "--label": true,
			"-m": true, "--milestone": true,
			"--not-assignee": true, "--not-author": true, "--not-label": true,
			"--order": true,
			"-O":      true, "--output": true,
			"-F": true, "--output-format": true,
			"-p": true, "--page": true,
			"-P": true, "--per-page": true,
			"-R": true, "--repo": true,
			"--search": true,
			"-s":       true, "--sort": true,
		},
		minPos: 0,
		maxPos: 0,
	},
	"release view": {
		boolFlags: map[string]bool{"-h": true, "--help": true},
		valueFlags: map[string]bool{
			"--jq": true,
			"-F":   true, "--output": true,
			"-R": true, "--repo": true,
		},
		minPos: 0,
		maxPos: 1,
	},
	"release list": {
		boolFlags: map[string]bool{"-h": true, "--help": true},
		valueFlags: map[string]bool{
			"--jq": true,
			"-F":   true, "--output": true,
			"-p": true, "--page": true,
			"-P": true, "--per-page": true,
			"-R": true, "--repo": true,
		},
		minPos: 0,
		maxPos: 0,
	},
	"ci list": {
		boolFlags: map[string]bool{
			"-h": true, "--help": true,
			"-y": true, "--yaml-errors": true,
		},
		valueFlags: map[string]bool{
			"--jq": true,
			"-n":   true, "--name": true,
			"-o": true, "--order": true,
			"-F": true, "--output": true,
			"-p": true, "--page": true,
			"-P": true, "--per-page": true,
			"-r": true, "--ref": true,
			"-R": true, "--repo": true,
			"--scope":  true,
			"--sha":    true,
			"--sort":   true,
			"--source": true,
			"-s":       true, "--status": true,
			"-a": true, "--updated-after": true,
			"-b": true, "--updated-before": true,
			"-u": true, "--username": true,
		},
		minPos: 0,
		maxPos: 0,
	},
	"ci status": {
		boolFlags: map[string]bool{
			"-c": true, "--compact": true,
			"-h": true, "--help": true,
		},
		valueFlags: map[string]bool{
			"-b": true, "--branch": true,
			"--jq": true,
			"-F":   true, "--output": true,
			"-R": true, "--repo": true,
		},
		minPos: 0,
		maxPos: 0,
	},
}

func isSafeReadOnlyGlab(argToks []shellToken, roots ScratchRoots) bool {
	if len(argToks) == 0 {
		return false
	}
	sub := argToks[0].val
	if sub == "api" {
		return isSafeReadOnlyGlabAPI(argToks[1:])
	}
	if len(argToks) < 2 {
		return false
	}
	act := argToks[1].val
	rest := argToks[2:]
	if sub == "repo" && act == "clone" {
		return isSafeReadOnlyGlabClone(rest, roots)
	}
	spec, ok := glabQuerySpecs[sub+" "+act]
	if !ok {
		return false
	}
	var pos []string
	endFlags := false
	for i := 0; i < len(rest); i++ {
		a := rest[i].val
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") && a != "-" {
			if strings.HasPrefix(a, "--") {
				name, val, hasEq := strings.Cut(a, "=")
				if hasEq {
					if !spec.valueFlags[name] {
						return false
					}
					if name == "--repo" && !isSafeGlabRepoArg(val, roots) {
						return false
					}
					continue
				}
				if spec.boolFlags[a] {
					continue
				}
				if spec.valueFlags[a] {
					if i+1 >= len(rest) {
						return false
					}
					val := rest[i+1].val
					if a == "--repo" && !isSafeGlabRepoArg(val, roots) {
						return false
					}
					i++
					continue
				}
				return false
			}
			// 拒绝任何组合或粘连短选项（如 -cw、-Ap、-Rfoo）
			if len(a) != 2 {
				return false
			}
			if spec.boolFlags[a] {
				continue
			}
			if spec.valueFlags[a] {
				if i+1 >= len(rest) {
					return false
				}
				val := rest[i+1].val
				if a == "-R" && !isSafeGlabRepoArg(val, roots) {
					return false
				}
				i++
				continue
			}
			return false
		}
		pos = append(pos, a)
	}
	if len(pos) < spec.minPos || len(pos) > spec.maxPos {
		return false
	}
	if spec.repoPos && len(pos) == 1 && !isSafeGlabRepoArg(pos[0], roots) {
		return false
	}
	if spec.issuePos && len(pos) == 1 && !isSafeGlabIssueTarget(pos[0], roots) {
		return false
	}
	return true
}

func isSafeGlabAPIHeader(hv string) bool {
	if hv == "" || strings.ContainsAny(hv, "\r\n@") {
		return false
	}
	idx := strings.IndexByte(hv, ':')
	if idx <= 0 {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(hv[:idx]))
	if name != "accept" && name != "content-type" {
		return false
	}
	return strings.TrimSpace(hv[idx+1:]) != ""
}

func isSafeReadOnlyGlabAPI(argToks []shellToken) bool {
	var pos []string
	endFlags := false
	for i := 0; i < len(argToks); i++ {
		a := argToks[i].val
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") {
			switch {
			case a == "--paginate":
				continue
			case a == "-X" || a == "--method":
				if i+1 >= len(argToks) || !strings.EqualFold(argToks[i+1].val, "GET") {
					return false
				}
				i++
				continue
			case strings.HasPrefix(a, "--method="):
				if !strings.EqualFold(strings.TrimPrefix(a, "--method="), "GET") {
					return false
				}
				continue
			case strings.HasPrefix(a, "-X") && len(a) > 2:
				if !strings.EqualFold(a[2:], "GET") {
					return false
				}
				continue
			case a == "-H" || a == "--header":
				if i+1 >= len(argToks) || !isSafeGlabAPIHeader(argToks[i+1].val) {
					return false
				}
				i++
				continue
			case strings.HasPrefix(a, "--header="):
				if !isSafeGlabAPIHeader(strings.TrimPrefix(a, "--header=")) {
					return false
				}
				continue
			default:
				// 拒绝 --hostname、-f/-F/--field/--raw-field/--input/--form/--placeholder 及任何未在白名单内的 flag
				return false
			}
		}
		pos = append(pos, a)
	}
	if len(pos) != 1 {
		return false
	}
	raw := pos[0]
	if raw == "" || strings.Contains(raw, "://") || strings.HasPrefix(raw, "//") ||
		strings.Contains(raw, "..") || strings.Contains(raw, "\\") || strings.Contains(raw, "#") ||
		strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return false
		}
	}
	pathPart, queryPart, hasQuery := strings.Cut(raw, "?")
	lowerPath := strings.ToLower(pathPart)
	// 禁止路径段双重百分号编码（%25）与首尾编码斜杠，防止借 %252e%252e / %2567raphql 绕过路径校验。
	if strings.Contains(lowerPath, "%25") || strings.HasPrefix(lowerPath, "%2f") || strings.HasSuffix(lowerPath, "%2f") {
		return false
	}
	decodedPath, err := url.PathUnescape(pathPart)
	if err != nil {
		return false
	}
	for i := 0; i < len(decodedPath); i++ {
		if decodedPath[i] < 0x20 || decodedPath[i] == 0x7f {
			return false
		}
	}
	if strings.Contains(decodedPath, "://") || strings.HasPrefix(decodedPath, "//") ||
		strings.Contains(decodedPath, "..") || strings.Contains(decodedPath, "\\") ||
		strings.ContainsAny(decodedPath, "?#") {
		return false
	}
	checkSegments := func(s string) bool {
		trimmed := strings.ToLower(strings.Trim(s, "/"))
		if trimmed == "" {
			return false
		}
		for _, seg := range strings.Split(trimmed, "/") {
			if seg == "" || seg == "." || seg == ".." || seg == "graphql" {
				return false
			}
		}
		return true
	}
	if !checkSegments(pathPart) || !checkSegments(decodedPath) {
		return false
	}
	if hasQuery {
		decodedQuery, err := url.QueryUnescape(queryPart)
		if err != nil {
			return false
		}
		for i := 0; i < len(decodedQuery); i++ {
			if decodedQuery[i] < 0x20 || decodedQuery[i] == 0x7f {
				return false
			}
		}
	}
	return true
}

func isSafeReadOnlyGlabClone(argToks []shellToken, roots ScratchRoots) bool {
	var before []shellToken
	var gitFlags []shellToken
	dashIdx := -1
	for i, t := range argToks {
		if t.val == "--" {
			dashIdx = i
			break
		}
	}
	if dashIdx >= 0 {
		before = argToks[:dashIdx]
		gitFlags = argToks[dashIdx+1:]
	} else {
		before = argToks
	}
	if len(before) != 2 {
		return false
	}
	if strings.HasPrefix(before[0].val, "-") || strings.HasPrefix(before[1].val, "-") {
		return false
	}
	if !isSafeGlabRepoArg(before[0].val, roots) {
		return false
	}
	if !isSafeNewScratchToken(before[1], roots) {
		return false
	}
	for i := 0; i < len(gitFlags); i++ {
		a := gitFlags[i].val
		switch {
		case a == "--depth":
			if i+1 >= len(gitFlags) || !isDigits(gitFlags[i+1].val) {
				return false
			}
			i++
		case strings.HasPrefix(a, "--depth="):
			if !isDigits(strings.TrimPrefix(a, "--depth=")) {
				return false
			}
		case a == "-b" || a == "--branch" || a == "--filter" || a == "--shallow-since":
			if i+1 >= len(gitFlags) || strings.HasPrefix(gitFlags[i+1].val, "-") {
				return false
			}
			i++
		case strings.HasPrefix(a, "--branch=") || strings.HasPrefix(a, "--filter=") || strings.HasPrefix(a, "--shallow-since="):
		case a == "--single-branch" || a == "--no-single-branch" || a == "--no-tags" || a == "--quiet" || a == "-q" || a == "--bare":
		default:
			return false
		}
	}
	return true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isPositiveNumber(s string) bool {
	if s == "" {
		return false
	}
	dot := false
	hasDigit := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
			continue
		}
		if c == '.' && !dot {
			dot = true
			continue
		}
		return false
	}
	return hasDigit
}

func isForbiddenFileRefValue(v string) bool {
	if strings.HasPrefix(v, "@") {
		return true
	}
	return strings.HasPrefix(strings.ToLower(v), "file://")
}

func isSafeProfileName(s string) bool {
	if s == "" || len(s) > 64 || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "-") || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

var aliyunSLSAllowedActions = map[string]bool{
	"GetLogs":          true,
	"GetHistograms":    true,
	"GetContextLogs":   true,
	"GetCursor":        true,
	"GetCursorTime":    true,
	"GetProject":       true,
	"GetProjectLogs":   true,
	"GetLogStore":      true,
	"GetIndex":         true,
	"GetCheckPoint":    true,
	"ListProject":      true,
	"ListLogStores":    true,
	"ListShards":       true,
	"ListTopics":       true,
	"ListSavedSearch":  true,
	"ListDashboard":    true,
	"DescribeLogstore": true,
	"DescribeIndex":    true,
}

var aliyunSLSValueFlags = map[string]bool{
	"--profile": true, "-p": true,
	"--region": true, "--language": true,
	"--cli-query": true, "--version": true,
	"--project": true, "--logstore": true,
	"--from": true, "--to": true,
	"--query": true, "--topic": true,
	"--line": true, "--offset": true,
	"--body": true, "--type": true,
	"--shard": true, "--cursor": true,
	"--count": true, "--page": true, "--size": true,
}

var aliyunSLSOptBoolFlags = map[string]bool{
	"--reverse":   true,
	"--power-sql": true,
}

var aliyunSLSBoolFlags = map[string]bool{
	"--quiet":  true,
	"--secure": true,
}

func isBoolLiteral(s string) bool {
	return strings.EqualFold(s, "true") || strings.EqualFold(s, "false")
}

func isSafeAliyunSLSFlags(argToks []shellToken) bool {
	for i := 0; i < len(argToks); i++ {
		a := argToks[i].val
		if !strings.HasPrefix(a, "-") || a == "-" || a == "--" {
			return false
		}
		name, val, hasEq := strings.Cut(a, "=")
		if hasEq {
			if aliyunSLSValueFlags[name] {
				if isForbiddenFileRefValue(val) {
					return false
				}
				if (name == "--profile" || name == "-p") && !isSafeProfileName(val) {
					return false
				}
				continue
			}
			if aliyunSLSOptBoolFlags[name] {
				if !isBoolLiteral(val) {
					return false
				}
				continue
			}
			return false
		}
		if aliyunSLSBoolFlags[a] {
			continue
		}
		if aliyunSLSOptBoolFlags[a] {
			if i+1 < len(argToks) && isBoolLiteral(argToks[i+1].val) {
				i++
			}
			continue
		}
		if aliyunSLSValueFlags[a] {
			if i+1 >= len(argToks) || isForbiddenFileRefValue(argToks[i+1].val) {
				return false
			}
			if (a == "--profile" || a == "-p") && !isSafeProfileName(argToks[i+1].val) {
				return false
			}
			i++
			continue
		}
		return false
	}
	return true
}

func isSafeReadOnlyAliyun(argToks []shellToken, roots ScratchRoots) bool {
	i := 0
	hasCLIQuery := false
	for i < len(argToks) {
		a := argToks[i].val
		if !strings.HasPrefix(a, "-") {
			break
		}
		name, val, hasEq := strings.Cut(a, "=")
		if hasEq {
			switch name {
			case "--profile":
				if !isSafeProfileName(val) {
					return false
				}
				i++
			case "--region", "--language", "--version":
				if isForbiddenFileRefValue(val) {
					return false
				}
				i++
			case "--cli-query":
				if isForbiddenFileRefValue(val) {
					return false
				}
				hasCLIQuery = true
				i++
			default:
				return false
			}
			continue
		}
		switch a {
		case "--profile", "-p":
			if i+1 >= len(argToks) || !isSafeProfileName(argToks[i+1].val) {
				return false
			}
			i += 2
		case "--region", "--language", "--version":
			if i+1 >= len(argToks) || isForbiddenFileRefValue(argToks[i+1].val) {
				return false
			}
			i += 2
		case "--cli-query":
			if i+1 >= len(argToks) || isForbiddenFileRefValue(argToks[i+1].val) {
				return false
			}
			hasCLIQuery = true
			i += 2
		case "--secure", "--quiet":
			i++
		default:
			return false
		}
	}
	if i >= len(argToks) {
		return false
	}
	service := strings.ToLower(argToks[i].val)
	rest := argToks[i+1:]
	switch service {
	case "sls":
		if len(rest) == 0 || strings.HasPrefix(rest[0].val, "-") {
			return false
		}
		if !aliyunSLSAllowedActions[rest[0].val] {
			return false
		}
		return isSafeAliyunSLSFlags(rest[1:])
	case "oss", "ossutil":
		if hasCLIQuery {
			return false
		}
		return isSafeReadOnlyOSS(rest, roots)
	default:
		// configure、ram、sts 等其余服务一律审批
		return false
	}
}

var ossLSBoolFlags = map[string]bool{
	"-s": true, "--short-format": true,
	"-d": true, "--directory": true,
	"-m": true, "--multipart": true,
	"-a": true, "--all-type": true,
	"--all-versions": true,
	"--quiet":        true, "--secure": true,
	"--cli-ai-mode": true, "--no-cli-ai-mode": true,
	"--cli-non-interactive": true,
}

var ossLSValueFlags = map[string]bool{
	"--profile": true, "-p": true,
	"--region": true, "--language": true,
	"--limited-num": true, "--marker": true,
	"--upload-id-marker": true, "--version-id-marker": true,
	"--encoding-type": true, "--include": true, "--exclude": true,
	"--payer": true, "--retry-times": true,
	"--cli-output": true, "--cli-cursor": true,
}

var ossStatBoolFlags = map[string]bool{
	"--quiet": true, "--secure": true,
	"--cli-ai-mode": true, "--no-cli-ai-mode": true,
	"--cli-non-interactive": true,
}

var ossStatValueFlags = map[string]bool{
	"--profile": true, "-p": true,
	"--region": true, "--language": true,
	"--encoding-type": true, "--version-id": true,
	"--payer": true, "--retry-times": true,
	"--cli-output": true,
}

var ossCPBoolFlags = map[string]bool{
	"-r": true, "--recursive": true,
	"-f": true, "--force": true,
	"-u": true, "--update": true,
	"--only-current-dir":    true,
	"--disable-all-symlink": true, "--disable-dir-object": true,
	"--quiet": true, "--secure": true,
	"--cli-non-interactive": true,
}

// ossCPValueFlags 移除 --encoding-type（阿里云 CLI 3.5.1 下载时会对本地目标执行 url.QueryUnescape，造成校验与落盘路径漂移）。
var ossCPValueFlags = map[string]bool{
	"--profile": true, "-p": true,
	"--region": true, "--language": true,
	"-j": true, "--jobs": true, "--parallel": true,
	"--part-size": true, "--bigfile-threshold": true,
	"--maxupspeed": true, "--maxdownspeed": true,
	"--retry-times": true, "--timeout": true,
	"--include": true, "--exclude": true,
	"--payer": true, "--version-id": true,
}

func isSafeReadOnlyOSS(argToks []shellToken, roots ScratchRoots) bool {
	i := 0
	for i < len(argToks) {
		a := argToks[i].val
		if !strings.HasPrefix(a, "-") {
			break
		}
		name, val, hasEq := strings.Cut(a, "=")
		if hasEq {
			switch name {
			case "--profile":
				if !isSafeProfileName(val) {
					return false
				}
				i++
			case "--region", "--language":
				if isForbiddenFileRefValue(val) {
					return false
				}
				i++
			default:
				return false
			}
			continue
		}
		switch a {
		case "--profile", "-p":
			if i+1 >= len(argToks) || !isSafeProfileName(argToks[i+1].val) {
				return false
			}
			i += 2
		case "--region", "--language":
			if i+1 >= len(argToks) || isForbiddenFileRefValue(argToks[i+1].val) {
				return false
			}
			i += 2
		case "--quiet", "--secure":
			i++
		default:
			return false
		}
	}
	if i >= len(argToks) {
		return false
	}
	sub := argToks[i].val
	rest := argToks[i+1:]
	switch sub {
	case "ls", "stat":
		boolFlags, valFlags := ossLSBoolFlags, ossLSValueFlags
		if sub == "stat" {
			boolFlags, valFlags = ossStatBoolFlags, ossStatValueFlags
		}
		var pos []shellToken
		endFlags := false
		for j := 0; j < len(rest); j++ {
			a := rest[j].val
			if !endFlags && a == "--" {
				endFlags = true
				continue
			}
			if !endFlags && strings.HasPrefix(a, "-") && a != "-" {
				name, val, hasEq := strings.Cut(a, "=")
				if hasEq {
					if !strings.HasPrefix(name, "--") || !valFlags[name] || isForbiddenFileRefValue(val) {
						return false
					}
					if name == "--profile" && !isSafeProfileName(val) {
						return false
					}
					continue
				}
				if boolFlags[a] {
					continue
				}
				if valFlags[a] {
					if j+1 >= len(rest) || isForbiddenFileRefValue(rest[j+1].val) {
						return false
					}
					if (a == "--profile" || a == "-p") && !isSafeProfileName(rest[j+1].val) {
						return false
					}
					j++
					continue
				}
				return false
			}
			pos = append(pos, rest[j])
		}
		if len(pos) > 1 {
			return false
		}
		for _, p := range pos {
			if !strings.HasPrefix(p.val, "oss://") {
				return false
			}
		}
		return true
	case "cp":
		var pos []shellToken
		endFlags := false
		recursive := false
		outputDirCount := 0
		checkpointDirCount := 0
		for j := 0; j < len(rest); j++ {
			t := rest[j]
			a := t.val
			if !endFlags && a == "--" {
				endFlags = true
				continue
			}
			if !endFlags && strings.HasPrefix(a, "-") && a != "-" {
				name, val, hasEq := strings.Cut(a, "=")
				if hasEq {
					if !strings.HasPrefix(name, "--") {
						return false
					}
					if name == "--output-dir" {
						outputDirCount++
						dirTok := shellToken{val: val, quoted: t.quoted, singleQuoted: t.singleQuoted}
						if outputDirCount > 1 || !isSafeScratchDirToken(dirTok, false, roots) {
							return false
						}
						continue
					}
					if name == "--checkpoint-dir" {
						checkpointDirCount++
						dirTok := shellToken{val: val, quoted: t.quoted, singleQuoted: t.singleQuoted}
						if checkpointDirCount > 1 || !isSafeScratchDirToken(dirTok, false, roots) {
							return false
						}
						continue
					}
					if !ossCPValueFlags[name] || isForbiddenFileRefValue(val) {
						return false
					}
					if name == "--profile" && !isSafeProfileName(val) {
						return false
					}
					continue
				}
				if a == "--output-dir" {
					if j+1 >= len(rest) {
						return false
					}
					outputDirCount++
					if outputDirCount > 1 || !isSafeScratchDirToken(rest[j+1], false, roots) {
						return false
					}
					j++
					continue
				}
				if a == "--checkpoint-dir" {
					if j+1 >= len(rest) {
						return false
					}
					checkpointDirCount++
					if checkpointDirCount > 1 || !isSafeScratchDirToken(rest[j+1], false, roots) {
						return false
					}
					j++
					continue
				}
				if ossCPBoolFlags[a] {
					if a == "-r" || a == "--recursive" {
						recursive = true
					}
					continue
				}
				if ossCPValueFlags[a] {
					if j+1 >= len(rest) || isForbiddenFileRefValue(rest[j+1].val) {
						return false
					}
					if (a == "--profile" || a == "-p") && !isSafeProfileName(rest[j+1].val) {
						return false
					}
					j++
					continue
				}
				return false
			}
			pos = append(pos, t)
		}
		if outputDirCount != 1 || checkpointDirCount != 1 || len(pos) != 2 {
			return false
		}
		src, dst := pos[0], pos[1]
		if !strings.HasPrefix(src.val, "oss://") || strings.HasPrefix(dst.val, "oss://") {
			return false
		}
		if recursive {
			return isSafeNewScratchToken(dst, roots)
		}
		return isSafeScratchToken(dst, false, false, roots)
	default:
		return false
	}
}

// tccliAllowedServiceActions 显式白名单：避免动词前缀误放行潜在副作用 API。
var tccliAllowedServiceActions = map[string]bool{
	"cls SearchLog":              true,
	"cls DescribeTopics":         true,
	"cls DescribeLogsets":        true,
	"cls DescribeLogContext":     true,
	"cls DescribeLogHistogram":   true,
	"cls DescribeIndex":          true,
	"cls DescribePartitions":     true,
	"cls DescribeShippers":       true,
	"cls DescribeAlarms":         true,
	"cls DescribeAlarmNotices":   true,
	"cvm DescribeInstances":      true,
	"cvm DescribeRegions":        true,
	"cvm DescribeZones":          true,
	"cvm GetRegions":             true,
	"cvm ListInstances":          true,
	"vpc DescribeVpcs":           true,
	"vpc DescribeSubnets":        true,
	"vpc DescribeSecurityGroups": true,
	"clb DescribeLoadBalancers":  true,
	"clb DescribeListeners":      true,
	"clb DescribeTargetHealth":   true,
	"cdb DescribeDBInstances":    true,
	"redis DescribeInstances":    true,
	"monitor GetMonitorData":     true,
	"tke DescribeClusters":       true,
	"cdn DescribeDomains":        true,
	"dnspod DescribeRecordList":  true,
}

var tccliGlobalValueFlags = map[string]bool{
	"--profile": true,
	"--region":  true,
	"--output":  true,
	"--version": true,
	"--timeout": true,
}

// tccliQueryValueFlags 精确长选项名白名单，彻底拦截 Python argparse 唯一前缀缩写（如 --endp、--sec、--cli-in）。
var tccliQueryValueFlags = map[string]bool{
	"--TopicId":         true,
	"--TopicIds":        true,
	"--LogsetId":        true,
	"--LogsetIds":       true,
	"--LogsetName":      true,
	"--From":            true,
	"--To":              true,
	"--QueryString":     true,
	"--Query":           true,
	"--Limit":           true,
	"--Offset":          true,
	"--Context":         true,
	"--Sort":            true,
	"--SyntaxRule":      true,
	"--UseNewAnalysis":  true,
	"--SamplingRate":    true,
	"--HighLight":       true,
	"--Interval":        true,
	"--Filters":         true,
	"--InstanceIds":     true,
	"--VpcIds":          true,
	"--SubnetIds":       true,
	"--LoadBalancerIds": true,
	"--ListenerIds":     true,
	"--ClusterIds":      true,
	"--Namespace":       true,
	"--MetricName":      true,
	"--Period":          true,
	"--StartTime":       true,
	"--EndTime":         true,
	"--Domain":          true,
}

func isValidTCCLIFlagValue(name, val string) bool {
	if val == "" || isForbiddenFileRefValue(val) {
		return false
	}
	switch name {
	case "--profile":
		return isSafeProfileName(val)
	case "--output":
		return val == "json" || val == "text" || val == "table"
	case "--timeout":
		return isDigits(val)
	}
	return true
}

func isSafeReadOnlyTCCLI(args []string) bool {
	i := 0
	for i < len(args) {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			break
		}
		name, val, hasEq := strings.Cut(a, "=")
		if !tccliGlobalValueFlags[name] {
			return false
		}
		if hasEq {
			if !isValidTCCLIFlagValue(name, val) {
				return false
			}
			i++
			continue
		}
		if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") || !isValidTCCLIFlagValue(a, args[i+1]) {
			return false
		}
		i += 2
	}
	if i+1 >= len(args) {
		return false
	}
	service := strings.ToLower(args[i])
	action := args[i+1]
	if !tccliAllowedServiceActions[service+" "+action] {
		return false
	}
	for j := i + 2; j < len(args); j++ {
		a := args[j]
		if !strings.HasPrefix(a, "--") || len(a) <= 2 {
			return false
		}
		name, val, hasEq := strings.Cut(a, "=")
		if !tccliGlobalValueFlags[name] && !tccliQueryValueFlags[name] {
			return false
		}
		if hasEq {
			if !isValidTCCLIFlagValue(name, val) {
				return false
			}
			continue
		}
		if j+1 >= len(args) || !isValidTCCLIFlagValue(name, args[j+1]) {
			return false
		}
		j++
	}
	return true
}

var curlAllowedWriteOutVars = []string{
	"%{http_code}",
	"%{response_code}",
	"%{content_type}",
	"%{size_download}",
	"%{time_total}",
}

func isSafeCurlWriteOut(s string) bool {
	if s == "" || strings.Contains(s, "@") {
		return false
	}
	for i := 0; i < len(s); {
		ch := s[i]
		if ch == '%' {
			matched := false
			for _, v := range curlAllowedWriteOutVars {
				if strings.HasPrefix(s[i:], v) {
					i += len(v)
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
			continue
		}
		if ch == '\\' {
			if i+1 >= len(s) || (s[i+1] != 'n' && s[i+1] != 't') {
				return false
			}
			i += 2
			continue
		}
		if ch == '\t' || (ch >= 0x20 && ch <= 0x7e) {
			i++
			continue
		}
		return false
	}
	return true
}

func isExactSentryAuthHeader(hv string) bool {
	const prefix = "authorization: bearer "
	if len(hv) < len(prefix) || !strings.EqualFold(hv[:len(prefix)], prefix) {
		return false
	}
	rest := hv[len(prefix):]
	return rest == "$SENTRY_AUTH_TOKEN" || rest == "${SENTRY_AUTH_TOKEN}"
}

func isSafeCurlHeader(tok shellToken) (isAuth bool, ok bool) {
	hv := tok.val
	if hv == "" || strings.HasPrefix(strings.TrimSpace(hv), "@") || strings.ContainsAny(hv, "\r\n") {
		return false, false
	}
	idx := strings.IndexByte(hv, ':')
	if idx <= 0 || strings.TrimSpace(hv[idx+1:]) == "" {
		return false, false
	}
	name := strings.ToLower(strings.TrimSpace(hv[:idx]))
	switch name {
	case "authorization":
		if tok.hasSentryTokenVar && !isExactSentryAuthHeader(hv) {
			return false, false
		}
		return true, true
	case "accept", "user-agent":
		if tok.hasSentryTokenVar {
			return false, false
		}
		return false, true
	default:
		return false, false
	}
}

func isSafeReadOnlyCurl(argToks []shellToken, roots ScratchRoots) bool {
	if len(roots.ReadOnlyHosts) == 0 {
		return false
	}
	var urls []shellToken
	endFlags := false
	outputCount := 0
	authHeaderCount := 0
	for i := 0; i < len(argToks); i++ {
		t := argToks[i]
		a := t.val
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") && a != "-" {
			switch a {
			case "--silent", "--show-error", "--get", "--compressed", "--fail", "--globoff":
				if t.hasSentryTokenVar {
					return false
				}
				continue
			case "-X", "--request":
				if t.hasSentryTokenVar || i+1 >= len(argToks) || argToks[i+1].hasSentryTokenVar || !strings.EqualFold(argToks[i+1].val, "GET") {
					return false
				}
				i++
				continue
			case "-H", "--header":
				if t.hasSentryTokenVar || i+1 >= len(argToks) {
					return false
				}
				ht := argToks[i+1]
				isAuth, ok := isSafeCurlHeader(ht)
				if !ok {
					return false
				}
				if isAuth {
					authHeaderCount++
					if authHeaderCount > 1 {
						return false
					}
				}
				i++
				continue
			case "-m", "--max-time":
				if t.hasSentryTokenVar || i+1 >= len(argToks) || argToks[i+1].hasSentryTokenVar || !isPositiveNumber(argToks[i+1].val) {
					return false
				}
				i++
				continue
			case "-w", "--write-out":
				if t.hasSentryTokenVar || i+1 >= len(argToks) || argToks[i+1].hasSentryTokenVar || !isSafeCurlWriteOut(argToks[i+1].val) {
					return false
				}
				i++
				continue
			case "-o", "--output":
				if t.hasSentryTokenVar || i+1 >= len(argToks) || argToks[i+1].hasSentryTokenVar {
					return false
				}
				outputCount++
				if outputCount > 1 || strings.Contains(argToks[i+1].val, "#") {
					return false
				}
				if !isSafeScratchToken(argToks[i+1], false, false, roots) {
					return false
				}
				i++
				continue
			default:
				if strings.HasPrefix(a, "--") || t.hasSentryTokenVar {
					return false
				}
				// 仅允许纯短布尔组合：s / S / G / f / g（移除 L 拒绝重定向）
				for _, ch := range a[1:] {
					switch ch {
					case 's', 'S', 'G', 'f', 'g':
					default:
						return false
					}
				}
				continue
			}
		}
		if t.hasSentryTokenVar {
			return false
		}
		urls = append(urls, t)
	}
	if len(urls) != 1 {
		return false
	}
	return isAllowedReadOnlyURL(urls[0].val, roots.ReadOnlyHosts)
}

func isAllowedReadOnlyURL(rawURL string, hosts []string) bool {
	if rawURL == "" || strings.ContainsAny(rawURL, "{}[]\\ \t\r\n") {
		return false
	}
	for i := 0; i < len(rawURL); i++ {
		if rawURL[i] < 0x20 || rawURL[i] == 0x7f {
			return false
		}
	}
	if !strings.HasPrefix(strings.ToLower(rawURL), "https://") {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil {
		return false
	}
	// 从原始 URL 提取 authority 与 path 部分做额外核对，防止空 userinfo、歧义路径与百分号编码绕过
	afterScheme := rawURL[len("https://"):]
	slashIdx := strings.IndexByte(afterScheme, '/')
	if slashIdx <= 0 {
		return false
	}
	authority := afterScheme[:slashIdx]
	if strings.Contains(authority, "@") || strings.ContainsAny(authority, "?#") {
		return false
	}
	rawPath := afterScheme[slashIdx:]
	if qIdx := strings.IndexAny(rawPath, "?#"); qIdx >= 0 {
		rawPath = rawPath[:qIdx]
	}
	if !strings.HasPrefix(u.Path, "/api/0/") || !strings.HasPrefix(rawPath, "/api/0/") {
		return false
	}
	if hasDotDotSegment(u.Path) || hasDotDotSegment(rawPath) {
		return false
	}
	lowerRawPath := strings.ToLower(rawPath)
	lowerEscaped := strings.ToLower(u.EscapedPath())
	for _, bad := range []string{"%2e", "%2f", "%5c", `\`} {
		if strings.Contains(lowerRawPath, bad) || strings.Contains(lowerEscaped, bad) {
			return false
		}
	}
	if strings.Contains(u.Host, ":") && u.Port() == "" {
		return false
	}
	return isAllowedReadOnlyHostPort(u.Hostname(), u.Port(), hosts)
}

func autoWritableRoots(roots ScratchRoots) []string {
	var raw []string
	raw = append(raw, "/tmp", "/private/tmp")
	if tmp := strings.TrimSpace(roots.TmpDir); tmp != "" && filepath.IsAbs(tmp) {
		raw = append(raw, tmp)
	}
	notes := strings.TrimSpace(roots.NotesDir)
	if notes != "" && filepath.IsAbs(notes) {
		raw = append(raw, notes)
		if strings.TrimSpace(roots.DiscussionsDir) == "" {
			raw = append(raw, filepath.Join(notes, "discussions"))
		}
	}
	if disc := strings.TrimSpace(roots.DiscussionsDir); disc != "" && filepath.IsAbs(disc) {
		raw = append(raw, disc)
	}
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		c := filepath.Clean(p)
		if c == "" || seen[c] {
			return
		}
		seen[c] = true
		out = append(out, c)
	}
	for _, r := range raw {
		add(r)
		if resolved, ok := evalWithMissingSuffix(filepath.Clean(r)); ok {
			add(resolved)
		}
	}
	return out
}

func segEqualPlatform(a, b string) bool {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func splitExistingStatAncestor(p string) (fi os.FileInfo, missing []string, ok bool) {
	cur := filepath.Clean(p)
	var rev []string
	for {
		st, err := os.Stat(cur)
		if err == nil {
			for l, r := 0, len(rev)-1; l < r; l, r = l+1, r-1 {
				rev[l], rev[r] = rev[r], rev[l]
			}
			return st, rev, true
		}
		if !os.IsNotExist(err) {
			return nil, nil, false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return nil, nil, false
		}
		rev = append(rev, filepath.Base(cur))
		cur = parent
	}
}

// isSameOrWithinReal 结合 inode 身份（os.SameFile）与平台大小写折叠判断 child 是否等于或位于 parent 之内，
// 防止 macOS APFS 大小写变体（如 /PRIVATE/TMP）或目录别名绕过互斥判断。
func isSameOrWithinReal(child, parent string) bool {
	child = filepath.Clean(child)
	parent = filepath.Clean(parent)
	if parent == "/" {
		return true
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		if pathWithin(strings.ToLower(child), strings.ToLower(parent), true) {
			return true
		}
	} else if pathWithin(child, parent, true) {
		return true
	}
	pFI, pMissing, ok := splitExistingStatAncestor(parent)
	if !ok {
		return false
	}
	cur := child
	var cTail []string
	for {
		if st, err := os.Stat(cur); err == nil && os.SameFile(st, pFI) {
			if len(cTail) < len(pMissing) {
				return false
			}
			// cTail 逆序存着从 child 到 cur 的路径段
			for idx, seg := range pMissing {
				cSeg := cTail[len(cTail)-1-idx]
				if !segEqualPlatform(cSeg, seg) {
					return false
				}
			}
			return true
		}
		next := filepath.Dir(cur)
		if next == cur {
			break
		}
		cTail = append(cTail, filepath.Base(cur))
		cur = next
	}
	return false
}

func pathsOverlap(a, b string) bool {
	a = filepath.Clean(a)
	b = filepath.Clean(b)
	if a == "/" || b == "/" {
		return true
	}
	return isSameOrWithinReal(a, b) || isSameOrWithinReal(b, a)
}

func overlapsWritableRoots(p string, writableRoots []string) bool {
	for _, wr := range writableRoots {
		if pathsOverlap(p, wr) {
			return true
		}
	}
	return false
}

// IsSafeManagedDispatchCommandLine 校验 ask 外部审批模式下的托管派单命令形态（供 hook 快速放行，
// 实际机器人 readonly 属性、工作区锁定、并发上限与任务归属均由 daemon 强制二次裁决）：
//  1. 仅允许单条无管道/重定向/变量展开/进程替换/glob 限定符的 posse 命令（支持空白后 `\` 续行、安全多行引号字符串，
//     以及末尾单个单引号 heredoc `<<'SPEC'` / `<< 'SPEC'`，严禁双引号内 `\<newline>` 续行与 heredoc 提前闭合）；
//  2. 仅允许 `posse task start --dispatch`（白名单 flag：--dispatch/--bot/--title/--spec/--reply-to/--json，
//     以及仅配对单引号 heredoc 使用的 `--spec-file -`，严禁从宿主机路径读文件、裸位置参数及 --worktree/--workspace/--base/--repos/--agent/--model/--effort/--fast/--no-fast/--host/--）、
//     `posse task send k_xxx ...` 与 `posse task close k_xxx`。
func IsSafeManagedDispatchCommandLine(cmdLine string) bool {
	cmdLine = strings.TrimSpace(cmdLine)
	if cmdLine == "" || strings.ContainsAny(cmdLine, "\r\x00") {
		return false
	}
	header, hasHeredoc, ok := splitSafeManagedDispatchHeader(cmdLine)
	if !ok {
		return false
	}
	toks, ok := parseManagedDispatchTokens(header)
	if !ok || len(toks) < 3 {
		return false
	}
	cmd, ok := resolveTrustedCommand(toks[0])
	if !ok || cmd != "posse" {
		return false
	}
	// 与 CLI Main 的全局旗标预处理保持一致：提前拒绝 -- 与 --host，并剥离 --json，
	// 防止把 --host=x 或 --json 塞入旗标值引发后续解析错位绕过白名单。
	args := make([]string, 0, len(toks)-1)
	for _, t := range toks[1:] {
		if t.val == "--" || t.val == "--host" || strings.HasPrefix(t.val, "--host=") {
			return false
		}
		if t.val == "--json" {
			continue
		}
		args = append(args, t.val)
	}
	if len(args) < 2 || args[0] != "task" {
		return false
	}
	sub := args[1]
	rest := args[2:]
	switch sub {
	case "start":
		hasDispatch := false
		hasBot := false
		for j := 0; j < len(rest); j++ {
			a := rest[j]
			if !strings.HasPrefix(a, "-") {
				return false
			}
			if a == "--dispatch" || a == "--dispatch=true" {
				hasDispatch = true
				continue
			}
			name, val, hasEq := a, "", false
			if eq := strings.IndexByte(a, '='); eq >= 0 {
				name = a[:eq]
				val = a[eq+1:]
				hasEq = true
			}
			switch name {
			case "--bot":
				hasBot = true
				if !hasEq {
					j++
					if j >= len(rest) {
						return false
					}
				}
			case "--title", "--spec", "--reply-to":
				if !hasEq {
					j++
					if j >= len(rest) {
						return false
					}
				}
			case "--spec-file":
				if !hasEq {
					j++
					if j >= len(rest) {
						return false
					}
					val = rest[j]
				}
				// 只允许配合单引号 heredoc 从 stdin 读取（--spec-file -），禁止读取宿主机任意文件。
				if !hasHeredoc || val != "-" {
					return false
				}
			default:
				return false
			}
		}
		return hasDispatch && hasBot
	case "send":
		if hasHeredoc {
			return false
		}
		pos := make([]string, 0, len(rest))
		for _, a := range rest {
			if strings.HasPrefix(a, "-") {
				return false
			}
			pos = append(pos, a)
		}
		return len(pos) >= 2 && strings.HasPrefix(pos[0], "k_")
	case "close":
		if hasHeredoc {
			return false
		}
		pos := make([]string, 0, len(rest))
		for _, a := range rest {
			if strings.HasPrefix(a, "-") {
				return false
			}
			pos = append(pos, a)
		}
		return len(pos) == 1 && strings.HasPrefix(pos[0], "k_")
	default:
		return false
	}
}

// splitSafeManagedDispatchHeader 解析托管派单命令的头部与可选单引号 heredoc：
// 允许引号内换行与空白后的 `\` 续行，禁止双引号内 `\<newline>` 续行与任何未引用换行、管道/逻辑操作符/命令替换，
// 并校验单引号 heredoc 仅在最后一行出现定界符（杜绝提前闭合后注入任意命令）。
func splitSafeManagedDispatchHeader(cmdLine string) (string, bool, bool) {
	if strings.ContainsAny(cmdLine, "\r\x00") {
		return "", false, false
	}
	var b strings.Builder
	b.Grow(len(cmdLine))
	var quote byte
	prevWasSpace := false
	for i := 0; i < len(cmdLine); i++ {
		ch := cmdLine[i]
		if quote == '\'' {
			b.WriteByte(ch)
			if ch == '\'' {
				quote = 0
			}
			prevWasSpace = false
			continue
		}
		if quote == '"' {
			if ch == '`' || (ch == '$' && i+1 < len(cmdLine) && cmdLine[i+1] == '(') {
				return "", false, false
			}
			if ch == '\\' {
				// POSIX/bash/zsh 会删除双引号内 \<newline>，导致 "$\<newline>(id)" 拼接成命令替换，一律拒绝。
				if i+1 >= len(cmdLine) || cmdLine[i+1] == '\n' {
					return "", false, false
				}
				b.WriteByte(ch)
				i++
				b.WriteByte(cmdLine[i])
				prevWasSpace = false
				continue
			}
			b.WriteByte(ch)
			if ch == '"' {
				quote = 0
			}
			prevWasSpace = false
			continue
		}
		// 非引号上下文
		if ch == '\\' {
			if prevWasSpace && i+1 < len(cmdLine) && cmdLine[i+1] == '\n' {
				i++
				prevWasSpace = true
				continue
			}
			if i+1 < len(cmdLine) && cmdLine[i+1] != '\n' {
				b.WriteByte(ch)
				i++
				b.WriteByte(cmdLine[i])
				prevWasSpace = false
				continue
			}
			return "", false, false
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			prevWasSpace = false
			b.WriteByte(ch)
			continue
		}
		if ch == '<' && i+1 < len(cmdLine) && cmdLine[i+1] == '<' {
			// 仅允许前置空白后位于命令头末尾的字面单引号 heredoc：`<<'DELIM'\n...\nDELIM` 或 `<< 'DELIM'\n...\nDELIM`。
			if !prevWasSpace {
				return "", false, false
			}
			rest := cmdLine[i+2:]
			nl := strings.IndexByte(rest, '\n')
			if nl < 0 {
				return "", false, false
			}
			spec := strings.Trim(rest[:nl], " \t")
			if len(spec) < 3 || spec[0] != '\'' || spec[len(spec)-1] != '\'' {
				return "", false, false
			}
			delim := spec[1 : len(spec)-1]
			if !isSafeHeredocDelim(delim) {
				return "", false, false
			}
			body := strings.TrimRight(rest[nl+1:], "\n")
			lines := strings.Split(body, "\n")
			if len(lines) < 1 || lines[len(lines)-1] != delim {
				return "", false, false
			}
			for _, line := range lines[:len(lines)-1] {
				if line == delim {
					return "", false, false
				}
			}
			return strings.TrimSpace(b.String()), true, true
		}
		if ch == '\n' || ch == ';' || ch == '|' || ch == '&' || ch == '<' || ch == '>' || ch == '`' {
			return "", false, false
		}
		if ch == '$' && i+1 < len(cmdLine) && cmdLine[i+1] == '(' {
			return "", false, false
		}
		prevWasSpace = ch == ' ' || ch == '\t'
		b.WriteByte(ch)
	}
	if quote != 0 {
		return "", false, false
	}
	return strings.TrimSpace(b.String()), false, true
}

func isSafeHeredocDelim(delim string) bool {
	if delim == "" || len(delim) > 64 {
		return false
	}
	for i := 0; i < len(delim); i++ {
		c := delim[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func isUnsafeManagedDispatchBareByte(ch byte, atStart bool) bool {
	switch ch {
	case '$', '`', '(', ')', '*', '?', '[', ']', '{', '}', '~', '#', ';', '|', '&', '<', '>', '\n', '\r', '\x00':
		return true
	case '=':
		// 拒绝 zsh 词首 `=cmd` / `=(cmd)` 展开，保留 `--bot=name` 等旗标赋值。
		return atStart
	default:
		return false
	}
}

func parseManagedDispatchTokens(s string) ([]shellToken, bool) {
	var toks []shellToken
	for i := 0; i < len(s); {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		var b strings.Builder
		quoted := false
		singleQuoted := false
		hasToken := false
		for i < len(s) {
			ch := s[i]
			if ch == ' ' || ch == '\t' {
				break
			}
			switch ch {
			case '\'':
				quoted = true
				if !hasToken {
					singleQuoted = true
				}
				hasToken = true
				i++
				closed := false
				for i < len(s) {
					if s[i] == '\'' {
						i++
						closed = true
						break
					}
					b.WriteByte(s[i])
					i++
				}
				if !closed {
					return nil, false
				}
			case '"':
				quoted = true
				singleQuoted = false
				hasToken = true
				i++
				closed := false
				for i < len(s) {
					if s[i] == '"' {
						i++
						closed = true
						break
					}
					if s[i] == '\\' {
						if i+1 >= len(s) || s[i+1] == '\n' {
							return nil, false
						}
						next := s[i+1]
						if next == '"' || next == '\\' || next == '$' || next == '`' {
							b.WriteByte(next)
							i += 2
							continue
						}
						b.WriteByte('\\')
						i++
						continue
					}
					// 双引号内禁止任何未转义变量或命令展开，防止敏感环境变量外泄与命令替换。
					if s[i] == '$' || s[i] == '`' {
						return nil, false
					}
					b.WriteByte(s[i])
					i++
				}
				if !closed {
					return nil, false
				}
			case '\\':
				if i+1 >= len(s) || s[i+1] == '\n' {
					return nil, false
				}
				singleQuoted = false
				b.WriteByte(s[i+1])
				hasToken = true
				i += 2
			default:
				if isUnsafeManagedDispatchBareByte(ch, !hasToken) {
					return nil, false
				}
				singleQuoted = false
				b.WriteByte(ch)
				hasToken = true
				i++
			}
		}
		toks = append(toks, shellToken{val: b.String(), quoted: quoted, singleQuoted: singleQuoted})
	}
	return toks, true
}

// isSafeReadOnlyPosseSandbox 严格校验 posse sandbox exec 规范只读形态：
// 仅放行可选前置 --json + sandbox exec + 收紧参数（--net=none / --timeout=<合法时长>）+ 非空内层命令；
// 严禁 --host、--mode、--allow-write 或任何未知参数。
func isSafeReadOnlyPosseSandbox(args []string) bool {
	i := 0
	for i < len(args) && args[i] == "--json" {
		i++
	}
	if i+1 >= len(args) || args[i] != "sandbox" || args[i+1] != "exec" {
		return false
	}
	i += 2
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		switch {
		case a == "-h" || a == "--help":
			return true
		case a == "--net":
			if i+1 >= len(args) {
				return false
			}
			v := strings.ToLower(strings.TrimSpace(args[i+1]))
			if v != "none" && v != "egress" {
				return false
			}
			i += 2
		case strings.HasPrefix(a, "--net="):
			v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(a, "--net=")))
			if v != "none" && v != "egress" {
				return false
			}
			i++
		case a == "--timeout":
			if i+1 >= len(args) || !isValidSandboxTimeout(args[i+1]) {
				return false
			}
			i += 2
		case strings.HasPrefix(a, "--timeout="):
			if !isValidSandboxTimeout(strings.TrimPrefix(a, "--timeout=")) {
				return false
			}
			i++
		default:
			return false
		}
	}
	return i < len(args) && strings.TrimSpace(args[i]) != ""
}

func isValidSandboxTimeout(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 32 {
		return false
	}
	// 仅接受正时长字面量（由 sandbox CLI 再做上限 30m 强校验）
	hasDigit := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
			continue
		}
		if c == '.' || c == 'h' || c == 'm' || c == 's' || c == 'u' || c == 'n' {
			continue
		}
		return false
	}
	return hasDigit
}

// isSafePosseSandboxHeredoc 允许单条 posse sandbox exec 命令携带末尾单个单引号 heredoc（如 <<'PY'），
// 严格禁止头部包含多段管道/逻辑连接符/重定向/命令替换，并要求定界符仅出现在最后一行。
func isSafePosseSandboxHeredoc(cmdLine string) bool {
	cmdLine = strings.TrimSpace(cmdLine)
	if cmdLine == "" || strings.ContainsAny(cmdLine, "\r\x00") {
		return false
	}
	header, _, ok := splitSafeManagedDispatchHeader(cmdLine)
	if !ok || HasUnsafeShellSyntax(header) {
		return false
	}
	toks, redirs, parsed := parseShellSegment(header, true)
	if !parsed || len(toks) == 0 || len(redirs) > 0 || anySentryToken(toks) {
		return false
	}
	cmd, ok := resolveTrustedCommand(toks[0])
	if !ok || cmd != "posse" {
		return false
	}
	args := make([]string, len(toks)-1)
	for i, t := range toks[1:] {
		args[i] = t.val
	}
	return isSafeReadOnlyPosseSandbox(args)
}

// isSafePosseReportHeredoc 允许单条 worker 汇报/记事类 posse 控制命令（task done / task ask /
// 受控 bot memory --self --append / 定时任务 schedule memory-write）携带引号内换行、安全单引号反引号、
// 反斜杠续行或末尾单个单引号 heredoc（如 --body-file - <<'EOF'），同时继续严格校验路径参数与命令注入。
func isSafePosseReportHeredoc(cmdLine, baseDir string, roots ScratchRoots) bool {
	cmdLine = strings.TrimSpace(cmdLine)
	if cmdLine == "" || strings.ContainsAny(cmdLine, "\r\x00") {
		return false
	}
	header, _, ok := splitSafeManagedDispatchHeader(cmdLine)
	if !ok {
		return false
	}
	toks, redirs, parsed := parseShellSegment(header, true)
	if !parsed || len(toks) == 0 || len(redirs) > 0 || anySentryToken(toks) {
		return false
	}
	cmd, ok := resolveTrustedCommand(toks[0])
	if !ok || cmd != "posse" {
		return false
	}
	args := make([]string, len(toks)-1)
	for i, t := range toks[1:] {
		args[i] = t.val
	}
	if !isSafePosseReportSubcommand(args) {
		return false
	}
	initBase := strings.TrimSpace(baseDir)
	if initBase == "" {
		initBase = defaultSensitiveBaseDir()
	}
	if anySensitivePossePathArg(args, []string{initBase}, false, roots) {
		return false
	}
	return true
}

func isSafePosseReportSubcommand(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--host" || strings.HasPrefix(a, "--host=") {
			return false
		}
	}
	if firstPosseSubcommand(args) == "bot" {
		return isSafeReadOnlyPosseBot(args)
	}
	var rest []string
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--json" {
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) < 2 {
		return false
	}
	switch rest[0] + " " + rest[1] {
	case "task done", "task ask":
		return true
	case "schedule memory-write":
		return strings.TrimSpace(os.Getenv("POSSE_SCHEDULE_ID")) != ""
	default:
		return false
	}
}

// isSafeTrustedScriptHeredoc 允许单条直接调用显式信任脚本（TrustedScripts）的命令携带末尾单引号 heredoc（如 <<'PY'），
// 严格禁止头部包含多段管道/逻辑连接符/重定向/命令替换/未允许变量展开，并要求定界符仅出现在最后一行。
func isSafeTrustedScriptHeredoc(cmdLine string, roots ScratchRoots) bool {
	if len(roots.TrustedScripts) == 0 {
		return false
	}
	cmdLine = strings.TrimSpace(cmdLine)
	if cmdLine == "" || strings.ContainsAny(cmdLine, "\r\x00") {
		return false
	}
	header, _, ok := splitSafeManagedDispatchHeader(cmdLine)
	if !ok || HasUnsafeShellSyntax(header) {
		return false
	}
	toks, redirs, parsed := parseShellSegment(header, true)
	if !parsed || len(toks) == 0 || len(redirs) > 0 || anySentryToken(toks) {
		return false
	}
	return isTrustedScriptCall(toks, roots)
}

// isTrustedScriptCall 检查命令行是否直接调用白名单脚本。
func isTrustedScriptCall(tokens []shellToken, roots ScratchRoots) bool {
	if len(tokens) == 0 || len(roots.TrustedScripts) == 0 {
		return false
	}
	var scriptPath string
	if filepath.IsAbs(tokens[0].val) && !strings.Contains(tokens[0].val, "=") {
		scriptPath = tokens[0].val
	} else {
		cmd, ok := resolveTrustedCommand(tokens[0])
		if !ok || (cmd != "bash" && cmd != "sh") {
			return false
		}
		if len(tokens) < 2 || strings.HasPrefix(tokens[1].val, "-") {
			return false
		}
		scriptPath = tokens[1].val
	}
	return isPathTrustedScript(scriptPath, roots)
}

func isPathTrustedScript(targetPath string, roots ScratchRoots) bool {
	if targetPath == "" || strings.TrimSpace(targetPath) != targetPath ||
		!filepath.IsAbs(targetPath) || hasDotDotSegment(targetPath) || strings.ContainsAny(targetPath, "$~") {
		return false
	}
	resolvedTarget, err := filepath.EvalSymlinks(targetPath)
	if err != nil {
		return false
	}
	resolvedTarget = filepath.Clean(resolvedTarget)
	fi, err := os.Stat(resolvedTarget)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	writableRoots := autoWritableRoots(roots)
	if overlapsWritableRoots(resolvedTarget, writableRoots) {
		return false
	}
	for _, entry := range roots.TrustedScripts {
		entry = strings.TrimSpace(entry)
		if entry == "" || !filepath.IsAbs(entry) || hasDotDotSegment(entry) {
			continue
		}
		if strings.HasSuffix(entry, "/") {
			dirPath := filepath.Clean(entry)
			resolvedDir, err := filepath.EvalSymlinks(dirPath)
			if err != nil {
				continue
			}
			resolvedDir = filepath.Clean(resolvedDir)
			if overlapsWritableRoots(resolvedDir, writableRoots) {
				continue
			}
			dfi, err := os.Stat(resolvedDir)
			if err != nil || !dfi.IsDir() {
				continue
			}
			if !os.SameFile(fi, dfi) && isSameOrWithinReal(resolvedTarget, resolvedDir) {
				return true
			}
		} else {
			resolvedEntry, err := filepath.EvalSymlinks(filepath.Clean(entry))
			if err != nil {
				continue
			}
			resolvedEntry = filepath.Clean(resolvedEntry)
			if overlapsWritableRoots(resolvedEntry, writableRoots) {
				continue
			}
			efi, err := os.Stat(resolvedEntry)
			if err != nil {
				continue
			}
			if os.SameFile(fi, efi) {
				return true
			}
		}
	}
	return false
}

// IsSensitiveRoundPathInDir 报告路径是否指向高危凭证/系统配置/主目录敏感文件或 git hook/config，
// 供 allow_round / OwnerBypass 判定统一拦截读/写敏感目标。
func IsSensitiveRoundPathInDir(raw, baseDir string, roots ScratchRoots) bool {
	s, ok := NormalizeLocalPath(raw)
	if !ok {
		return true
	}
	if s == "" {
		return false
	}
	if IsSensitiveReadPathInDir(s, baseDir, roots) || IsSensitiveAncestorPathInDir(s, baseDir, roots) {
		return true
	}
	home, _ := os.UserHomeDir()
	p := expandHomePrefix(s, home)
	if !filepath.IsAbs(p) && baseDir != "" {
		p = filepath.Join(baseDir, p)
	}
	check := func(cand string) bool {
		lower := strings.ToLower(normalizeSensitiveSlashPath(cand))
		if lower == "/etc" || strings.HasPrefix(lower, "/etc/") || lower == "/private/etc" {
			return true
		}
		return strings.Contains(lower, "/.git/hooks/") || strings.HasSuffix(lower, "/.git/hooks") ||
			strings.HasPrefix(lower, ".git/hooks/") || lower == ".git/hooks" ||
			strings.HasSuffix(lower, "/.git/config") || lower == ".git/config"
	}
	if check(p) {
		return true
	}
	if filepath.IsAbs(p) {
		if resolved, ok := resolveExistingSymlinkPath(p); ok && resolved != p && check(resolved) {
			return true
		}
	}
	return false
}

func anyBaseSensitiveRoundPath(raw string, baseDirs []string, cwdUnknown bool, roots ScratchRoots) bool {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" {
		return false
	}
	if cwdUnknown && !filepath.IsAbs(expandCDTarget(s, roots)) {
		return true
	}
	for _, base := range baseDirs {
		if IsSensitiveRoundPathInDir(s, base, roots) {
			return true
		}
	}
	return false
}

// CommandTouchesSensitiveRoundPath 复用只读命令分段与词法解析器，检查整条命令行（含 && / || / ; / | 与重定向目标）
// 是否触及高敏路径（~/.ssh、~/.aws、~/.gnupg、shell rc、.git/hooks、.git/config、/etc/ 等）。
func CommandTouchesSensitiveRoundPath(cmdLine, baseDir string, roots ScratchRoots) bool {
	normalized := NormalizeShellLine(cmdLine)
	if HasUnsafeShellSyntax(normalized) {
		return false
	}
	segs, ok := splitShellSegmentsWithOps(normalized)
	if !ok {
		return true
	}
	initBase := strings.TrimSpace(baseDir)
	if initBase == "" {
		initBase = defaultSensitiveBaseDir()
	}
	cwdCandidates := []string{initBase}
	cwdUnknown := false
	inPipeline := false
	for _, seg := range segs {
		isPipeNext := seg.nextOp == "|" || seg.nextOp == "|&"
		toks, redirs, parsed := parseShellSegment(seg.text, true)
		if !parsed {
			return true
		}
		for _, r := range redirs {
			if !r.isDup && anyBaseSensitiveRoundPath(r.target.val, cwdCandidates, cwdUnknown, roots) {
				return true
			}
		}
		if len(toks) > 0 {
			afterDash := false
			for _, tok := range toks[1:] {
				v := tok.val
				if v == "" {
					continue
				}
				if !afterDash && v == "--" {
					afterDash = true
					continue
				}
				if !afterDash && strings.HasPrefix(v, "-") {
					if _, val, hasEq := strings.Cut(v, "="); hasEq && val != "" && anyBaseSensitiveRoundPath(val, cwdCandidates, cwdUnknown, roots) {
						return true
					}
					if !strings.HasPrefix(v, "--") && len(v) > 2 && anyBaseSensitiveRoundPath(v[2:], cwdCandidates, cwdUnknown, roots) {
						return true
					}
					continue
				}
				if anyBaseSensitiveRoundPath(v, cwdCandidates, cwdUnknown, roots) {
					return true
				}
			}
			if !inPipeline && !isPipeNext {
				if _, isCD := classifyScratchCD(seg.text, roots); isCD {
					nextDirs, ok := resolveCDTargets(seg.text, cwdCandidates, roots)
					if !ok {
						cwdUnknown = true
					} else if seg.nextOp == "&&" {
						cwdCandidates = nextDirs
					} else {
						cwdCandidates = mergeDirCandidates(cwdCandidates, nextDirs)
					}
				}
			}
		}
		inPipeline = isPipeNext
	}
	return false
}
