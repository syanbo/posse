package app

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/store"
	"posse/internal/winkfold"
	"posse/locales"
)

const (
	botShareSchema      = "posse.bot.v1"
	botShareVersion     = 1
	botShareMaxBytes    = 2 << 20
	botShareMaxNameRune = 40
)

type botExportPreviewResult struct {
	BotID             string                   `json:"botId"`
	BotName           string                   `json:"botName"`
	Agent             string                   `json:"agent,omitempty"`
	Permission        string                   `json:"permission"`
	Color             int                      `json:"color"`
	AvatarRef         string                   `json:"avatarRef,omitempty"`
	HasSoul           bool                     `json:"hasSoul,omitempty"`
	SoulBytes         int                      `json:"soulBytes,omitempty"`
	HasMemory         bool                     `json:"hasMemory,omitempty"`
	MemoryBytes       int                      `json:"memoryBytes,omitempty"`
	HasCustomAvatar   bool                     `json:"hasCustomAvatar,omitempty"`
	HasTrustedScripts bool                     `json:"hasTrustedScripts,omitempty"`
	WritePaths        []string                 `json:"writePaths,omitempty"`
	ReadOnlyHosts     []string                 `json:"readOnlyHosts,omitempty"`
	AllowedMCPServers []string                 `json:"allowedMcpServers,omitempty"`
	Skills            []scheduleAssetCandidate `json:"skills,omitempty"`
	Scripts           []scheduleAssetCandidate `json:"scripts,omitempty"`
	UnbundledPaths    []string                 `json:"unbundledPaths,omitempty"`
}

type botBundlePreview struct {
	Schema  string `json:"schema"`
	Version int    `json:"version"`
	Format  string `json:"-"` // "json" | "md"
	Bot     struct {
		Name              string   `json:"name"`
		Description       string   `json:"description,omitempty"`
		Agent             string   `json:"agent,omitempty"`
		Model             string   `json:"model,omitempty"`
		Effort            string   `json:"effort,omitempty"`
		Permission        string   `json:"permission"`
		Color             int      `json:"color"`
		AvatarRef         string   `json:"avatarRef,omitempty"`
		WritePaths        []string `json:"writePaths,omitempty"`
		ReadOnlyHosts     []string `json:"readOnlyHosts,omitempty"`
		AllowedMCPServers []string `json:"allowedMcpServers,omitempty"`
		Soul              string   `json:"soul,omitempty"`
	} `json:"bot"`
	Memory  string                       `json:"memory,omitempty"`
	Skills  []scheduleBundleSkillPreview `json:"skills,omitempty"`
	Scripts []scheduleBundleFilePreview  `json:"scripts,omitempty"`
	Hints   *struct {
		DefaultWorkspaceName string   `json:"defaultWorkspaceName,omitempty"`
		HadCustomAvatar      bool     `json:"hadCustomAvatar,omitempty"`
		HadTrustedScripts    bool     `json:"hadTrustedScripts,omitempty"`
		DetectedLocalPaths   []string `json:"detectedLocalPaths,omitempty"`
	} `json:"hints,omitempty"`
}

type botShareDialogState struct {
	// 导出弹窗状态
	exporting        bool
	exportLoading    bool
	exportBusy       bool
	exportGen        uint64
	exportTarget     store.Bot
	exportFormat     int // 0=json | 1=md
	exportIncludeMem bool
	exportPreview    *botExportPreviewResult
	exportSkills     map[string]bool
	exportScripts    map[string]bool
	exportErr        string

	// 导入弹窗状态
	importing        bool
	importBusy       bool
	importGen        uint64
	importRaw        string
	importFilename   string
	importName       string
	importWorkspace  string // "" 表示不指定
	importSkillMode  int    // 0=bundle | 1=reuse | 2=none
	importScripts    bool
	importMemory     bool
	importAllowlists bool
	importInspectKey string
	importErr        string

	// 最近一次导入带回的告警（挂在对应机器人详情顶部，可一键关闭）
	importWarnBotID string
	importWarnings  []string

	exportScroll keyedScroll
	importScroll keyedScroll
}

func (st *botShareDialogState) reset() {
	st.exporting = false
	st.exportLoading = false
	st.exportBusy = false
	st.exportGen++
	st.exportPreview = nil
	st.exportSkills = nil
	st.exportScripts = nil
	st.exportErr = ""

	st.importing = false
	st.importBusy = false
	st.importGen++
	st.importRaw = ""
	st.importFilename = ""
	st.importName = ""
	st.importInspectKey = ""
	st.importErr = ""

	st.importWarnBotID = ""
	st.importWarnings = nil
}

type botPreviewStatus int

const (
	botPreviewEmpty botPreviewStatus = iota
	botPreviewOK
	botPreviewInvalid
)

func botHasYAMLFrontmatter(src string) bool {
	s := strings.TrimPrefix(src, "\ufeff")
	rest, ok := strings.CutPrefix(s, "---\n")
	if !ok {
		rest, ok = strings.CutPrefix(s, "---\r\n")
	}
	if !ok {
		return false
	}
	for _, line := range strings.Split(rest, "\n") {
		trimmed := strings.TrimRight(line, "\r")
		if trimmed == "---" || trimmed == "..." {
			return true
		}
	}
	return false
}

func parseBotPreviewFrontmatter(src string) (map[string]string, map[string][]string, string) {
	fields := map[string]string{}
	lists := map[string][]string{}
	src = strings.TrimPrefix(src, "\ufeff")
	rest, ok := strings.CutPrefix(src, "---\n")
	if !ok {
		rest, ok = strings.CutPrefix(src, "---\r\n")
	}
	if !ok {
		return fields, lists, src
	}
	lines := strings.Split(rest, "\n")
	endIdx := -1
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], "\r")
		if line == "---" || line == "..." {
			endIdx = i
			break
		}
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		key, val, kv := strings.Cut(line, ":")
		if !kv || key == "" || strings.ContainsAny(key, " \t\"'") {
			continue
		}
		val = strings.TrimSpace(val)
		var cont []string
		for i+1 < len(lines) {
			next := strings.TrimRight(lines[i+1], "\r")
			if next == "---" || next == "..." {
				break
			}
			if next != "" && next[0] != ' ' && next[0] != '\t' {
				break
			}
			cont = append(cont, next)
			i++
		}
		if val == "" && len(cont) > 0 {
			var listItems []string
			for _, cl := range cont {
				ct := strings.TrimSpace(cl)
				if item, ok := strings.CutPrefix(ct, "- "); ok {
					if v := unquotePreviewYAML(strings.TrimSpace(item)); v != "" {
						listItems = append(listItems, v)
					}
				}
			}
			if len(listItems) > 0 {
				lists[key] = listItems
				continue
			}
		}
		fields[key] = unquotePreviewYAML(val)
	}
	if endIdx < 0 {
		return map[string]string{}, map[string][]string{}, src
	}
	return fields, lists, strings.TrimSpace(strings.Join(lines[endIdx+1:], "\n"))
}

func unquotePreviewYAML(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		if s, err := strconv.Unquote(v); err == nil {
			return s
		}
		return v[1 : len(v)-1]
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	return v
}

func collectPreviewList(fields map[string]string, lists map[string][]string, keys ...string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, k := range keys {
		for _, item := range lists[k] {
			add(item)
		}
		if raw := strings.TrimSpace(fields[k]); raw != "" {
			raw = strings.TrimPrefix(raw, "[")
			raw = strings.TrimSuffix(raw, "]")
			for _, part := range strings.Split(raw, ",") {
				add(unquotePreviewYAML(strings.TrimSpace(part)))
			}
		}
	}
	return out
}

func parseBotMarkdownPreview(content, filename string) (*botBundlePreview, bool) {
	hasFM := botHasYAMLFrontmatter(content)
	isMDFile := strings.HasSuffix(strings.ToLower(strings.TrimSpace(filename)), ".md")
	if !hasFM && !isMDFile {
		return nil, false
	}
	fields, lists, body := parseBotPreviewFrontmatter(content)
	if !hasFM && strings.TrimSpace(body) == "" {
		return nil, false
	}
	stem := strings.TrimSuffix(filepath.Base(strings.TrimSpace(filename)), filepath.Ext(strings.TrimSpace(filename)))
	if stem == "." || stem == ".." {
		stem = ""
	}
	name := strings.TrimSpace(fields["name"])
	if name == "" {
		name = stem
	}
	if name == "" {
		return nil, false
	}
	var b botBundlePreview
	b.Schema = botShareSchema
	b.Version = botShareVersion
	b.Format = "md"
	b.Bot.Name = name
	b.Bot.Description = strings.TrimSpace(fields["description"])
	b.Bot.Agent = strings.TrimSpace(fields["agent"])
	b.Bot.Model = strings.TrimSpace(fields["model"])
	b.Bot.Effort = strings.TrimSpace(fields["effort"])
	b.Bot.Permission = strings.ToLower(strings.TrimSpace(fields["permission"]))
	if b.Bot.Permission == "" {
		b.Bot.Permission = store.BotPermAsk
	}
	if c, err := strconv.Atoi(strings.TrimSpace(fields["color"])); err == nil {
		b.Bot.Color = store.NormalizeBotColor(c)
	}
	b.Bot.AvatarRef = strings.TrimSpace(cmp.Or(fields["avatar"], fields["avatarRef"]))
	b.Bot.WritePaths = collectPreviewList(fields, lists, "writePaths", "write_paths")
	b.Bot.ReadOnlyHosts = collectPreviewList(fields, lists, "readOnlyHosts", "read_only_hosts")
	b.Bot.AllowedMCPServers = collectPreviewList(fields, lists, "allowedMcpServers", "allowed_mcp_servers")
	b.Bot.Soul = body
	return &b, true
}

// parseBotBundlePreview 按与服务端一致的两步法解析 JSON 分享包或 Markdown 机器人定义，供桌面端实时预览。
func parseBotBundlePreview(raw, filename string) (*botBundlePreview, []string, botPreviewStatus) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil, botPreviewEmpty
	}
	if len(trimmed) > botShareMaxBytes {
		return nil, nil, botPreviewInvalid
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err != nil {
			return nil, nil, botPreviewInvalid
		}
		trimmed = strings.TrimSpace(s)
		if trimmed == "" || len(trimmed) > botShareMaxBytes {
			return nil, nil, botPreviewInvalid
		}
	}
	var mdHints *struct {
		DefaultWorkspaceName string   `json:"defaultWorkspaceName,omitempty"`
		HadCustomAvatar      bool     `json:"hadCustomAvatar,omitempty"`
		HadTrustedScripts    bool     `json:"hadTrustedScripts,omitempty"`
		DetectedLocalPaths   []string `json:"detectedLocalPaths,omitempty"`
	}
	if trimmed[0] == '{' {
		var env struct {
			OK     bool            `json:"ok"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal([]byte(trimmed), &env); err == nil && env.OK && len(env.Result) > 0 {
			trimmed = strings.TrimSpace(string(env.Result))
		}
		var mdEnv struct {
			Format   string `json:"format"`
			Filename string `json:"filename"`
			Content  string `json:"content"`
			Hints    *struct {
				DefaultWorkspaceName string   `json:"defaultWorkspaceName,omitempty"`
				HadCustomAvatar      bool     `json:"hadCustomAvatar,omitempty"`
				HadTrustedScripts    bool     `json:"hadTrustedScripts,omitempty"`
				DetectedLocalPaths   []string `json:"detectedLocalPaths,omitempty"`
			} `json:"hints,omitempty"`
		}
		if err := json.Unmarshal([]byte(trimmed), &mdEnv); err == nil && (mdEnv.Format == "md" || mdEnv.Format == "markdown") && strings.TrimSpace(mdEnv.Content) != "" {
			trimmed = mdEnv.Content
			if strings.TrimSpace(filename) == "" {
				filename = mdEnv.Filename
			}
			mdHints = mdEnv.Hints
		}
	}

	var b *botBundlePreview
	if strings.HasPrefix(strings.TrimSpace(trimmed), "{") {
		var parsed botBundlePreview
		if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
			return nil, nil, botPreviewInvalid
		}
		if parsed.Schema != botShareSchema || parsed.Version != botShareVersion || strings.TrimSpace(parsed.Bot.Name) == "" {
			return nil, nil, botPreviewInvalid
		}
		parsed.Format = "json"
		b = &parsed
	} else {
		parsed, ok := parseBotMarkdownPreview(trimmed, filename)
		if !ok {
			return nil, nil, botPreviewInvalid
		}
		parsed.Hints = mdHints
		b = parsed
	}

	var paths []string
	seen := map[string]bool{}
	add := func(s string) {
		for _, loc := range schedLocalPathRe.FindAllStringIndex(s, -1) {
			if len(paths) >= schedMaxPreviewPaths {
				return
			}
			if loc[0] > 0 && !isSchedPathLeftBoundary(s[loc[0]-1]) {
				continue
			}
			p := strings.TrimRight(s[loc[0]:loc[1]], ".,:;")
			if p != "" && !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
		}
	}
	add(b.Bot.Description)
	add(b.Bot.Soul)
	add(b.Memory)
	for _, sk := range b.Skills {
		for _, f := range sk.Files {
			add(f.Content)
		}
	}
	for _, sf := range b.Scripts {
		add(sf.Content)
	}
	if b.Hints != nil {
		for _, p := range b.Hints.DetectedLocalPaths {
			if len(paths) >= schedMaxPreviewPaths {
				break
			}
			if p != "" && !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
		}
	}
	return b, paths, botPreviewOK
}

// previewBotEffectivePermission 计算导入后生效权限，同时识别 skip->ask 与不支持硬只读引擎的 readonly->ask 降级。
func previewBotEffectivePermission(prev *botBundlePreview) (perm string, skipDowngraded bool, readOnlyDowngraded bool) {
	if prev == nil {
		return store.BotPermAsk, false, false
	}
	rawPerm := strings.ToLower(strings.TrimSpace(prev.Bot.Permission))
	ag := agent.NormalizeName(strings.ToLower(strings.TrimSpace(prev.Bot.Agent)))
	switch rawPerm {
	case store.BotPermSkip:
		return store.BotPermAsk, true, false
	case store.BotPermReadOnly:
		if ag != "" && slices.Contains(agent.Known, ag) && !agent.SupportsHardReadOnly(ag) {
			return store.BotPermAsk, false, true
		}
		return store.BotPermReadOnly, false, false
	default:
		return store.BotPermAsk, false, false
	}
}

func previewBotTrimRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

// previewBotRenamedTarget 基于本机现有机器人列表预判同名冲突时的实际新建名称。
func previewBotRenamedTarget(name string, existing []store.Bot) (target string, collided bool) {
	base := previewBotTrimRunes(strings.TrimSpace(name), botShareMaxNameRune)
	if base == "" {
		return "", false
	}
	taken := func(cand string) bool {
		for _, b := range existing {
			if strings.EqualFold(strings.TrimSpace(b.Name), cand) {
				return true
			}
		}
		return false
	}
	if !taken(base) {
		return base, false
	}
	for attempt := 1; attempt < 20; attempt++ {
		suffix := fmt.Sprintf(" (%d)", attempt+1)
		keep := max(1, botShareMaxNameRune-utf8.RuneCountInString(suffix))
		cand := strings.TrimSpace(previewBotTrimRunes(base, keep)) + suffix
		if !taken(cand) {
			return cand, true
		}
	}
	return base + " (2)", true
}

func botExportFileName(name string, markdown bool) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteByte('-')
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			b.WriteByte('-')
		default:
			b.WriteRune(r)
		}
	}
	s := strings.Trim(b.String(), "-.")
	if s == "" {
		s = "bot"
	}
	if markdown {
		return s + ".md"
	}
	return s + ".posse-bot.json"
}

func (a *app) setRolesNotice(text string) {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.roles.notice = text
	owner.roles.noticeUntil = time.Now().Add(4 * time.Second)
	owner.markRolesDirty()
}

// --- 分享/导出机器人弹窗

func (a *app) openBotExportDialog(bot store.Bot) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || bot.ID == "" {
		return
	}
	st := &owner.rolesWin.share
	st.exporting = true
	st.exportLoading = true
	st.exportBusy = false
	st.exportGen++
	st.exportTarget = bot
	st.exportFormat = 0
	st.exportIncludeMem = false
	st.exportErr = ""
	st.exportPreview = nil
	st.exportSkills = map[string]bool{}
	st.exportScripts = map[string]bool{}
	owner.markRolesDirty()

	gen := st.exportGen
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var prev botExportPreviewResult
		err := client.Call(ctx, "bot.exportPreview", map[string]any{"id": bot.ID}, &prev)
		cancel()
		owner.update(func() {
			cur := &owner.rolesWin.share
			if !cur.exporting || cur.exportGen != gen {
				return
			}
			cur.exportLoading = false
			if err != nil {
				cur.exportErr = errtext.Text(err)
				owner.markRolesDirty()
				return
			}
			cur.exportPreview = &prev
			cur.exportSkills = make(map[string]bool, len(prev.Skills))
			for _, sk := range prev.Skills {
				cur.exportSkills[sk.ID] = sk.Selected
			}
			cur.exportScripts = make(map[string]bool, len(prev.Scripts))
			for _, sf := range prev.Scripts {
				cur.exportScripts[sf.ID] = sf.Selected
			}
			owner.markRolesDirty()
		})
	}()
}

func (a *app) closeBotExportDialog() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	st := &owner.rolesWin.share
	st.exporting = false
	st.exportLoading = false
	st.exportBusy = false
	st.exportGen++
	st.exportErr = ""
	st.exportPreview = nil
	owner.markRolesDirty()
}

func (a *app) currentBotExportParams() map[string]any {
	owner := a.rolesOwner()
	st := &owner.rolesWin.share
	if st.exportFormat == 1 {
		return map[string]any{
			"id":     st.exportTarget.ID,
			"format": "md",
		}
	}
	var skills, scripts []string
	if st.exportPreview != nil {
		for _, sk := range st.exportPreview.Skills {
			if st.exportSkills[sk.ID] {
				skills = append(skills, sk.ID)
			}
		}
		for _, sf := range st.exportPreview.Scripts {
			if st.exportScripts[sf.ID] {
				scripts = append(scripts, sf.ID)
			}
		}
	}
	return map[string]any{
		"id":             st.exportTarget.ID,
		"format":         "json",
		"includeMemory":  st.exportIncludeMem,
		"includeSkills":  skills,
		"includeScripts": scripts,
	}
}

func (a *app) executeBotExport(toFile bool) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil {
		return
	}
	st := &owner.rolesWin.share
	if st.exportBusy || st.exportLoading {
		return
	}
	gen := st.exportGen
	isMD := st.exportFormat == 1
	params := owner.currentBotExportParams()
	defName := botExportFileName(st.exportTarget.Name, isMD)
	defPath := defName
	if home, err := os.UserHomeDir(); err == nil {
		defPath = filepath.Join(home, "Downloads", defName)
	}
	m := appL()
	client := owner.c
	st.exportBusy = true
	st.exportErr = ""
	owner.markRolesDirty()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		var raw json.RawMessage
		err := client.Call(ctx, "bot.export", params, &raw)
		cancel()
		if err != nil {
			owner.update(func() {
				cur := &owner.rolesWin.share
				if cur.exportGen != gen {
					return
				}
				cur.exportBusy = false
				cur.exportErr = errtext.Text(err)
				owner.markRolesDirty()
			})
			return
		}

		var payload []byte
		if isMD {
			var mdOut struct {
				Content string `json:"content"`
			}
			if uerr := json.Unmarshal(raw, &mdOut); uerr != nil {
				owner.update(func() {
					cur := &owner.rolesWin.share
					if cur.exportGen != gen {
						return
					}
					cur.exportBusy = false
					cur.exportErr = errtext.Text(uerr)
					owner.markRolesDirty()
				})
				return
			}
			payload = []byte(mdOut.Content)
		} else {
			pretty, merr := json.MarshalIndent(raw, "", "  ")
			if merr != nil {
				pretty = raw
			}
			payload = append(pretty, '\n')
		}

		if !toFile {
			owner.update(func() {
				cur := &owner.rolesWin.share
				if cur.exportGen != gen {
					return
				}
				owner.closeBotExportDialog()
				writeTextClipboard(string(payload))
				owner.setRolesNotice(appL().BotsCopiedNotice())
			})
			return
		}

		filter := mygo.FileFilter{Name: "Posse Bot JSON", Extensions: []string{"json"}}
		if isMD {
			filter = mygo.FileFilter{Name: "Markdown", Extensions: []string{"md"}}
		}
		owner.update(func() {
			cur := &owner.rolesWin.share
			if cur.exportGen != gen {
				return
			}
			cur.exportBusy = false
			owner.markRolesDirty()
			owner.inDialog(func() []string {
				dst, serr := saveDialog(mygo.SaveDialogOptions{
					Parent:            owner.rolesDialogParent(),
					Title:             m.BotsExportFile(),
					DefaultPath:       defPath,
					Filters:           []mygo.FileFilter{filter},
					CreateDirectories: true,
				})
				if serr != nil || dst == "" {
					return nil
				}
				return []string{dst}
			}, func(got []string) {
				if len(got) == 0 || got[0] == "" {
					return
				}
				dst := got[0]
				go func() {
					werr := os.WriteFile(dst, payload, 0o600)
					owner.update(func() {
						if werr != nil {
							owner.rolesWin.share.exportErr = errtext.Text(werr)
							owner.markRolesDirty()
							return
						}
						if owner.rolesWin.share.exporting && owner.rolesWin.share.exportGen == gen {
							owner.closeBotExportDialog()
						}
						owner.setRolesNotice(appL().BotsExportedNotice(filepath.Base(dst)))
					})
				}()
			})
		})
	}()
}

func (a *app) botExportDialog() {
	owner := a.rolesOwner()
	st := &owner.rolesWin.share
	openSig := owner.dialogOpenCondSig(func() bool {
		owner.sigs.rolesSig().Get()
		return st.exporting
	}, func() {
		st.exporting = false
		st.exportLoading = false
		st.exportBusy = false
		st.exportGen++
		st.exportErr = ""
		st.exportPreview = nil
	})
	anchoredDialog(openSig, 0.08, func(panel ui.Element) {
		c := ui.Current()
		panel.Key("bot-export-dialog").Style(style.Width(540))

		type botExportDialogKey struct {
			exporting    bool
			gen          uint64
			loading      bool
			busy         bool
			format       int
			hasPreview   bool
			includeMem   bool
			errMsg       string
			selSig       string
			theme        *ui.Theme
			locale       string
			reduceMotion bool
		}
		ui.DynamicOn(func() botExportDialogKey {
			owner.sigs.rolesSig().Get()
			if !st.exporting {
				return botExportDialogKey{}
			}
			var sb strings.Builder
			if st.exportPreview != nil {
				for _, sk := range st.exportPreview.Skills {
					if st.exportSkills[sk.ID] {
						sb.WriteString("k:")
						sb.WriteString(sk.ID)
						sb.WriteByte(';')
					}
				}
				for _, sf := range st.exportPreview.Scripts {
					if st.exportScripts[sf.ID] {
						sb.WriteString("s:")
						sb.WriteString(sf.ID)
						sb.WriteByte(';')
					}
				}
			}
			return botExportDialogKey{
				exporting:    true,
				gen:          st.exportGen,
				loading:      st.exportLoading,
				busy:         st.exportBusy,
				format:       st.exportFormat,
				hasPreview:   st.exportPreview != nil,
				includeMem:   st.exportIncludeMem,
				errMsg:       st.exportErr,
				selSig:       sb.String(),
				theme:        curTheme(),
				locale:       c.Locale(),
				reduceMotion: reduceMotion(c),
			}
		}, func(k botExportDialogKey) {
			if !k.exporting {
				return
			}
			_, p := curPalette()
			m := L()
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Icon(iconExport).Style(style.FontSize(fsTitle), style.TextColor(style.Palette.Accent), style.NoShrink(true))
				titleText(m.BotsExportTitle(), fsTitle)
			})

			ui.ScrollView().Key("bot-export-body").TrackScroll(st.exportScroll.get("export")).Style(style.MinHeight(0), style.Shrink(1), style.Gap(12), style.Margin(0, -dialogPad), style.Padding(2, dialogPad)).Children(func() {
				// 机器人摘要卡
				ui.Row().Style(style.Background(p.code), style.Radius(rControl), style.Padding(8, 12), style.Gap(8), style.Align(style.Center)).Children(func() {
					owner.roleAvatar(st.exportTarget, compactBox())
					ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
						bodyText(st.exportTarget.Name, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
						sub := strings.Join(slices.DeleteFunc([]string{agentTitle(st.exportTarget.Agent), st.exportTarget.Model}, func(s string) bool { return s == "" }), " · ")
						if sub != "" {
							mutedText(sub, style.SingleLine(true))
						}
					})
					rolePermBadge(m, st.exportTarget.Permission)
				})

				segmented(&st.exportFormat, m.BotsExportFormatLabel(), m.BotsExportFormatJSON(), m.BotsExportFormatMD()).OnChange(owner.markRolesDirty)

				if k.loading {
					mutedText(m.BotsExportScanning())
				}
				if k.errMsg != "" {
					smallText(k.errMsg, style.Palette.Danger)
				}

				if prev := st.exportPreview; prev != nil {
					if len(prev.ReadOnlyHosts) > 0 || len(prev.AllowedMCPServers) > 0 {
						ui.Column().Style(style.Background(p.code), style.Radius(rRow), style.Padding(8, 12), style.Gap(4)).Children(func() {
							smallText(m.BotsExportAllowlistsTitle(), style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)))
							if len(prev.ReadOnlyHosts) > 0 {
								smallText("HTTPS: "+strings.Join(prev.ReadOnlyHosts, ", "), style.Palette.Text, style.Font(monoFont))
							}
							if len(prev.AllowedMCPServers) > 0 {
								smallText("MCP: "+strings.Join(prev.AllowedMCPServers, ", "), style.Palette.Text, style.Font(monoFont))
							}
						})
					}

					if st.exportFormat == 1 {
						mutedText(m.BotsExportMarkdownNote())
					} else {
						if len(prev.Skills) > 0 {
							ui.Column().Style(style.Gap(6)).Children(func() {
								smallText(m.BotsExportSkillsSection(), style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)))
								for _, sk := range prev.Skills {
									sk := sk
									checked := st.exportSkills[sk.ID]
									sig := ui.NewSignal(checked)
									ui.Column().Key("bot-exp-sk-"+sk.ID).Style(style.Background(p.code), style.Radius(rRow), style.Padding(8, 12), style.Gap(2)).Children(func() {
										ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
											ui.Checkbox(sig, sk.Label).OnChange(func() {
												st.exportSkills[sk.ID] = sig.Peek()
												owner.markRolesDirty()
											})
											ui.Spacer()
											mutedText(m.SchedExportAssetMeta(sk.FileCount, formatCompactBytes(int64(sk.Bytes))), style.FontFeatures("tnum"))
										})
										mutedText(sk.SourcePath, style.Font(monoFont), style.MaxLines(1))
									})
								}
							})
						}

						if len(prev.Scripts) > 0 {
							ui.Column().Style(style.Gap(6)).Children(func() {
								smallText(m.BotsExportScriptsSection(), style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)))
								for _, sf := range prev.Scripts {
									sf := sf
									checked := st.exportScripts[sf.ID]
									sig := ui.NewSignal(checked)
									ui.Column().Key("bot-exp-sc-"+sf.ID).Style(style.Background(p.code), style.Radius(rRow), style.Padding(8, 12), style.Gap(2)).Children(func() {
										ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
											ui.Checkbox(sig, sf.Label).OnChange(func() {
												st.exportScripts[sf.ID] = sig.Peek()
												owner.markRolesDirty()
											})
											ui.Spacer()
											mutedText(formatCompactBytes(int64(sf.Bytes)), style.FontFeatures("tnum"))
										})
										mutedText(sf.SourcePath, style.Font(monoFont), style.MaxLines(1))
									})
								}
							})
						}

						if prev.HasMemory {
							ui.Checkbox(ptrSignal(&st.exportIncludeMem, owner.markRolesDirty), m.BotsExportIncludeMemory()+" ("+formatCompactBytes(int64(prev.MemoryBytes))+")").Key("bot-exp-mem")
						}

						if len(prev.UnbundledPaths) > 0 {
							smallText(m.SchedExportUnbundledHint(len(prev.UnbundledPaths)), p.honey)
						}
					}

					if prev.HasCustomAvatar {
						mutedText(m.BotsExportCustomAvatarNote())
					}
				}

				mutedText(m.BotsExportSafetyNote())
			})

			dialogFooter(m.CommonCancel(), func() {
				owner.closeBotExportDialog()
				openSig.Set(false)
			}, func() {
				disabled := func() bool { return st.exportLoading || st.exportBusy }
				pressable(textButton(m.BotsCopyBundle()).Disabled(disabled)).OnClick(func() {
					owner.executeBotExport(false)
				})
				pressable(accentButton(m.BotsExportFile()).Disabled(disabled)).OnClick(func() {
					owner.executeBotExport(true)
				})
			})
		})
	})
}

// --- 导入机器人弹窗

func (a *app) openBotImportDialog() {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil {
		return
	}
	st := &owner.rolesWin.share
	st.importing = true
	st.importBusy = false
	st.importGen++
	st.importRaw = ""
	st.importFilename = ""
	st.importName = ""
	st.importWorkspace = ""
	st.importSkillMode = 0
	st.importScripts = true
	st.importMemory = true
	st.importAllowlists = true
	st.importInspectKey = ""
	st.importErr = ""
	owner.markRolesDirty()
}

func (a *app) closeBotImportDialog() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	st := &owner.rolesWin.share
	st.importing = false
	st.importBusy = false
	st.importGen++
	st.importRaw = ""
	st.importFilename = ""
	st.importInspectKey = ""
	st.importErr = ""
	owner.markRolesDirty()
}

func (a *app) pickBotImportFile() {
	owner := a.rolesOwner()
	st := &owner.rolesWin.share
	gen := st.importGen
	m := appL()
	owner.inDialog(func() []string {
		paths, err := openDialog(mygo.OpenDialogOptions{
			Parent:      owner.rolesDialogParent(),
			Title:       m.BotsImportChooseFile(),
			ButtonLabel: m.BotsImportChooseFile(),
			Filters:     []mygo.FileFilter{{Name: "Posse Bot (JSON / Markdown)", Extensions: []string{"json", "md"}}},
		})
		if err != nil || len(paths) == 0 {
			return nil
		}
		return paths
	}, func(got []string) {
		if len(got) == 0 || got[0] == "" || !owner.rolesWin.share.importing || owner.rolesWin.share.importGen != gen {
			return
		}
		src := got[0]
		go func() {
			fi, err := os.Stat(src)
			if err != nil {
				owner.update(func() {
					if owner.rolesWin.share.importing && owner.rolesWin.share.importGen == gen {
						owner.rolesWin.share.importErr = errtext.Text(err)
						owner.markRolesDirty()
					}
				})
				return
			}
			if fi.Size() > botShareMaxBytes {
				owner.update(func() {
					if owner.rolesWin.share.importing && owner.rolesWin.share.importGen == gen {
						owner.rolesWin.share.importErr = appL().BotsImportFileTooLarge()
						owner.markRolesDirty()
					}
				})
				return
			}
			data, err := os.ReadFile(src)
			owner.update(func() {
				cur := &owner.rolesWin.share
				if !cur.importing || cur.importGen != gen {
					return
				}
				if err != nil {
					cur.importErr = errtext.Text(err)
					owner.markRolesDirty()
					return
				}
				cur.importErr = ""
				cur.importInspectKey = ""
				cur.importFilename = filepath.Base(src)
				cur.importRaw = string(data)
				owner.markRolesDirty()
			})
		}()
	})
}

func (a *app) submitBotImport() {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || owner.rolesWin.share.importBusy {
		return
	}
	st := &owner.rolesWin.share
	if _, _, status := parseBotBundlePreview(st.importRaw, st.importFilename); status != botPreviewOK {
		return
	}
	skillMode := "bundle"
	switch st.importSkillMode {
	case 1:
		skillMode = "reuse"
	case 2:
		skillMode = "none"
	}
	trimmed := strings.TrimSpace(st.importRaw)
	params := map[string]any{
		"name":             strings.TrimSpace(st.importName),
		"workspace":        strings.TrimSpace(st.importWorkspace),
		"onConflict":       "rename",
		"skillMode":        skillMode,
		"importScripts":    st.importScripts,
		"importMemory":     st.importMemory,
		"importAllowlists": st.importAllowlists,
	}
	if st.importFilename != "" {
		params["filename"] = st.importFilename
	}
	if (trimmed[0] == '{' || trimmed[0] == '"') && json.Valid([]byte(trimmed)) {
		params["bundle"] = json.RawMessage(trimmed)
	} else {
		params["markdown"] = st.importRaw
	}

	gen := st.importGen
	client := owner.c
	st.importErr = ""
	st.importBusy = true
	owner.markRolesDirty()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		var out struct {
			Bot              store.Bot `json:"bot"`
			Format           string    `json:"format"`
			RenamedFrom      string    `json:"renamedFrom,omitempty"`
			InstalledSkills  []string  `json:"installedSkills,omitempty"`
			ReusedSkills     []string  `json:"reusedSkills,omitempty"`
			InstalledScripts []string  `json:"installedScripts,omitempty"`
			Warnings         []string  `json:"warnings,omitempty"`
		}
		err := client.Call(ctx, "bot.import", params, &out)
		cancel()
		owner.update(func() {
			cur := &owner.rolesWin.share
			if cur.importGen != gen {
				return
			}
			cur.importBusy = false
			if err != nil {
				cur.importErr = errtext.Text(err)
				owner.markRolesDirty()
				return
			}
			owner.closeBotImportDialog()
			if len(out.Warnings) > 0 {
				cur.importWarnBotID = out.Bot.ID
				cur.importWarnings = slices.Clone(out.Warnings)
			} else {
				cur.importWarnBotID = ""
				cur.importWarnings = nil
			}
			// 立即把新机器人放入本地列表并选中，同时触发后台全量刷新同步主窗侧栏
			if owner.findGlobalRole(out.Bot.ID) == nil {
				owner.roles.list = append(owner.roles.list, out.Bot)
			}
			owner.rolesWin.tab = 0
			owner.selectRoleInWindow(out.Bot.ID)
			owner.setRolesNotice(appL().BotsImportedNotice(out.Bot.Name))
			owner.loadRoles()
			owner.markDirty()
		})
	}()
}

func (a *app) botImportDialog() {
	owner := a.rolesOwner()
	st := &owner.rolesWin.share
	openSig := owner.dialogOpenCondSig(func() bool {
		owner.sigs.rolesSig().Get()
		return st.importing
	}, func() {
		st.importing = false
		st.importBusy = false
		st.importGen++
		st.importRaw = ""
		st.importFilename = ""
		st.importInspectKey = ""
		st.importErr = ""
	})
	anchoredDialog(openSig, 0.05, func(panel ui.Element) {
		c := ui.Current()
		panel.Key("bot-import-dialog").Style(style.Width(580))

		formRev := ui.NewSignal(uint64(0))
		bumpForm := func() { formRev.Update(func(n uint64) uint64 { return n + 1 }) }

		type botImportDialogKey struct {
			importing        bool
			gen              uint64
			busy             bool
			workspace        string
			wsSig            string
			skillMode        int
			importScripts    bool
			importMemory     bool
			importAllowlists bool
			inspectKey       string
			importErr        string
			theme            *ui.Theme
			locale           string
			reduceMotion     bool
		}
		ui.DynamicOn(func() botImportDialogKey {
			owner.sigs.rolesSig().Get()
			if !st.importing {
				return botImportDialogKey{}
			}
			var wsB strings.Builder
			for _, proj := range owner.projects {
				for _, w := range owner.byProject[proj.ID] {
					wsB.WriteString(w.ID)
					wsB.WriteByte(':')
					wsB.WriteString(w.Name)
					wsB.WriteByte('\n')
				}
			}
			return botImportDialogKey{
				importing:        true,
				gen:              st.importGen,
				busy:             st.importBusy,
				workspace:        st.importWorkspace,
				wsSig:            wsB.String(),
				skillMode:        st.importSkillMode,
				importScripts:    st.importScripts,
				importMemory:     st.importMemory,
				importAllowlists: st.importAllowlists,
				inspectKey:       st.importInspectKey,
				importErr:        st.importErr,
				theme:            curTheme(),
				locale:           c.Locale(),
				reduceMotion:     reduceMotion(c),
			}
		}, func(k botImportDialogKey) {
			if !k.importing {
				return
			}
			_, p := curPalette()
			m := L()
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				titleText(m.BotsImportTitle(), fsTitle)
				ui.Spacer()
				pressable(textButton(m.BotsImportChooseFile())).OnClick(func() {
					owner.pickBotImportFile()
				})
			})

			rawSig := ptrSignal(&st.importRaw, func() {
				if st.importErr != "" {
					st.importErr = ""
				}
				// 手动改写文本框时清掉旧文件兜底名，避免残留误导
				if st.importFilename != "" && strings.TrimSpace(st.importRaw) == "" {
					st.importFilename = ""
				}
				bumpForm()
			})
			nameSig := ptrSignal(&st.importName, bumpForm)

			ui.ScrollView().Key("bot-import-fields").TrackScroll(st.importScroll.get("import")).Style(style.MinHeight(0), style.Shrink(1), style.Gap(12), style.Margin(0, -dialogPad), style.Padding(2, dialogPad)).Children(func() {
				fieldAreaSig(rawSig, m.BotsImportPasteHint(), 110).Key("bot-import-raw")

				if k.importErr != "" {
					smallText(k.importErr, style.Palette.Danger)
				}

				ui.DynamicOn(func() string {
					formRev.Get()
					return st.importRaw + "\x00" + st.importFilename + "\x00" + st.importName
				}, func(_ string) {
					prev, paths, status := parseBotBundlePreview(st.importRaw, st.importFilename)
					switch status {
					case botPreviewEmpty:
						return
					case botPreviewInvalid:
						smallText(m.BotsImportInvalid(), style.Palette.Danger)
						return
					}
					effPerm, skipDown, roDown := previewBotEffectivePermission(prev)
					wantName := cmp.Or(strings.TrimSpace(st.importName), prev.Bot.Name)
					finalName, collided := previewBotRenamedTarget(wantName, owner.roles.list)

					ui.Column().Style(style.Background(p.code), style.Radius(rControl), style.Padding(8, 12), style.Gap(8)).Children(func() {
						// 头部摘要
						ui.Row().Style(style.Gap(8), style.Wrap(true), style.Align(style.Center)).Children(func() {
							previewAvatar := ""
							if winkfold.ValidRef(prev.Bot.AvatarRef) {
								previewAvatar = prev.Bot.AvatarRef
							}
							owner.roleAvatarView(nil, previewAvatar, "", prev.Bot.Name, prev.Bot.Color, compactBox(), nil)
							bodyText(prev.Bot.Name, style.FontWeight(style.Weight(fwMedium)))
							if prev.Bot.Agent != "" {
								mutedText(agentTitle(prev.Bot.Agent))
							}
							rolePermBadge(m, effPerm)
							fmtBadge := m.BotsImportFormatJSON()
							if prev.Format == "md" {
								fmtBadge = m.BotsImportFormatMD()
							}
							rolesSoftBadge(fmtBadge, style.Palette.Accent)
						})

						if prev.Bot.Description != "" {
							mutedText(prev.Bot.Description, style.MaxLines(3))
						}

						if prev.Bot.Soul != "" {
							owner.botImportInspectRow("soul", m.BotsImportSoulLabel(), prev.Bot.Soul)
						}

						if strings.TrimSpace(prev.Memory) != "" {
							ui.Checkbox(ptrSignal(&st.importMemory, owner.markRolesDirty), m.BotsImportMemoryCheck(formatCompactBytes(int64(len(prev.Memory))))).Key("bot-imp-mem")
							owner.botImportInspectRow("memory", "MEMORY.md", prev.Memory)
						}

						if len(prev.Bot.ReadOnlyHosts) > 0 || len(prev.Bot.AllowedMCPServers) > 0 {
							ui.Column().Style(style.Gap(4)).Children(func() {
								ui.Checkbox(ptrSignal(&st.importAllowlists, owner.markRolesDirty), m.BotsImportAllowlistsCheck()).Key("bot-imp-allow")
								mutedText(m.BotsImportAllowlistsSub())
								if len(prev.Bot.ReadOnlyHosts) > 0 {
									smallText("HTTPS: "+strings.Join(prev.Bot.ReadOnlyHosts, ", "), style.Palette.Text, style.Font(monoFont))
								}
								if len(prev.Bot.AllowedMCPServers) > 0 {
									smallText("MCP: "+strings.Join(prev.Bot.AllowedMCPServers, ", "), style.Palette.Text, style.Font(monoFont))
								}
							})
						}

						if len(prev.Bot.WritePaths) > 0 && effPerm != store.BotPermReadOnly {
							smallText(m.BotsImportWritePathsLabel()+": "+strings.Join(prev.Bot.WritePaths, ", "), style.Palette.TextMuted, style.Font(monoFont))
						}

						// 随包技能选项与逐文件源码审查
						if len(prev.Skills) > 0 {
							segmented(&st.importSkillMode, m.BotsImportSkillsLabel(len(prev.Skills)), m.BotsImportSkillBundle(), m.BotsImportSkillReuse(), m.BotsImportSkillNone()).OnChange(owner.markRolesDirty)
							ui.Column().Style(style.Gap(4)).Children(func() {
								for _, sk := range prev.Skills {
									for _, f := range sk.Files {
										key := "skill:" + sk.Name + "/" + f.Path
										owner.botImportInspectRow(key, sk.Name+"/"+f.Path, f.Content)
									}
								}
							})
						}

						// 随包脚本勾选与逐文件源码审查
						if len(prev.Scripts) > 0 {
							ui.Checkbox(ptrSignal(&st.importScripts, owner.markRolesDirty), m.BotsImportScriptsCheck(len(prev.Scripts))).Key("bot-imp-scripts")
							ui.Column().Style(style.Gap(4)).Children(func() {
								for _, sf := range prev.Scripts {
									owner.botImportInspectRow("script:"+sf.Path, sf.Path, sf.Content)
								}
							})
						}

						if skipDown {
							smallText(m.BotsImportSkipDowngrade(), p.honey)
						}
						if roDown {
							smallText(m.BotsImportReadOnlyDowngrade(agentTitle(prev.Bot.Agent)), p.honey)
						}
						if collided {
							smallText(m.BotsImportConflictRename(finalName), p.honey)
						}
						if len(paths) > 0 {
							smallText(m.BotsImportPathWarn(len(paths)), p.honey)
						}
						if prev.Hints != nil && prev.Hints.HadTrustedScripts {
							mutedText(m.BotsImportTrustedScriptsHint())
						}
						if prev.Hints != nil && prev.Hints.HadCustomAvatar {
							mutedText(m.BotsImportCustomAvatarHint())
						}
					})
				})

				// 可选默认工作区（用于还原 {{POSSE_WORKSPACE}}）
				var wsChoices []workspaceChoice
				wsChoices = append(wsChoices, workspaceChoice{id: "", value: "", title: m.BotsImportWorkspaceNone()})
				for _, proj := range owner.projects {
					for _, w := range owner.byProject[proj.ID] {
						wsChoices = append(wsChoices, workspaceChoice{id: w.ID, value: w.ID, title: owner.workspaceLabel(m, w)})
					}
				}
				ui.Column().Style(style.Gap(4)).Children(func() {
					mutedText(m.BotsImportWorkspaceLabel())
					chooseWorkspaceTitle(&st.importWorkspace, wsChoices, owner.markRolesDirty)
				})

				fieldInputSig(nameSig, m.BotsImportNameHint()).Key("bot-import-name")
			})

			ui.Watch(owner.sigs.rolesSig().Get, func(_, _ uint64) {
				if !st.importing {
					return
				}
				changed := false
				if rawSig.Peek() != st.importRaw {
					rawSig.Set(st.importRaw)
					changed = true
				}
				if nameSig.Peek() != st.importName {
					nameSig.Set(st.importName)
					changed = true
				}
				if changed {
					bumpForm()
				}
			})

			ready := func() bool {
				_, _, status := parseBotBundlePreview(st.importRaw, st.importFilename)
				return !st.importBusy && owner.c != nil && status == botPreviewOK
			}
			dialogFooter(m.CommonCancel(), func() {
				owner.closeBotImportDialog()
				openSig.Set(false)
			}, func() {
				pressable(accentButton(m.BotsImportSubmit()).Disabled(func() bool {
					formRev.Get()
					return !ready()
				})).OnClick(func() {
					if ready() {
						owner.submitBotImport()
					}
				})
			})
		})
	})
}

func (a *app) botImportInspectRow(key, label, content string) {
	owner := a.rolesOwner()
	_, p := curPalette()
	m := L()
	st := &owner.rolesWin.share
	expanded := st.importInspectKey == key
	ui.Column().Key("bot-imp-asset-"+key).Style(style.Background(p.card), style.Radius(rRow), style.Padding(6, 8), style.Gap(6)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			smallText(label, style.Palette.Text, style.Font(monoFont), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
			mutedText(formatCompactBytes(int64(len(content))), style.FontFeatures("tnum"), style.NoShrink(true))
			ui.Spacer()
			btnLbl := m.SchedImportInspectCode()
			if expanded {
				btnLbl = m.SchedImportHideCode()
			}
			pressable(textButton(btnLbl)).Style(style.NoShrink(true)).OnClick(func() {
				if st.importInspectKey == key {
					st.importInspectKey = ""
				} else {
					st.importInspectKey = key
				}
				owner.markRolesDirty()
			})
		})
		if expanded {
			preview := truncate(content, 4000)
			ui.ScrollView().Style(style.MaxHeight(180), style.Background(p.code), style.Radius(rSmall), style.Padding(8, 12)).Children(func() {
				ui.Text(preview).Style(style.FontSize(fsSmall), style.Font(monoFont), style.LineHeight(1.4)).Selectable()
			})
		}
	})
}

// botImportWarningsBanner 在刚导入的机器人详情顶部展示可关闭的多行导入提示，承载无法放进顶栏单行胶囊的告警。
func (a *app) botImportWarningsBanner(m locales.Messages, botID string) {
	owner := a.rolesOwner()
	st := &owner.rolesWin.share
	if botID == "" || st.importWarnBotID != botID || len(st.importWarnings) == 0 {
		return
	}
	t, p := curPalette()
	ui.Column().Key("bot-import-warnings").Style(style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, p.honey)), style.Gap(6)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			smallText(m.BotsImportWarningsTitle(), p.honey, style.FontWeight(style.Weight(fwMedium)))
			ui.Spacer()
			pressable(textButton(m.BotsGotIt())).OnClick(func() {
				st.importWarnBotID = ""
				st.importWarnings = nil
				owner.markRolesDirty()
			})
		})
		for i, w := range st.importWarnings {
			smallText("• "+w, style.Palette.Text).Key(fmt.Sprintf("bot-imp-warn-%d", i))
		}
	})
}
