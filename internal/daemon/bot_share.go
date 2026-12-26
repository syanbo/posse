package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/internal/winkfold"
)

const (
	botBundleSchema  = "posse.bot.v1"
	botBundleVersion = 1
)

// BotBundle 是面向跨设备/跨用户完整分享的机器人自包含配置包：
// 包含机器人配置、SOUL.md、可选 MEMORY.md、可选随包技能目录与脚本文本、内置 Winkfold 头像引用，
// 自动将本机路径重写为可移植占位符，并剔除本机 ID、自定义上传头像、信任脚本白名单与飞书绑定。
type BotBundle struct {
	Schema     string             `json:"schema"`
	Version    int                `json:"version"`
	ExportedAt time.Time          `json:"exportedAt"`
	Bot        BotBundleSpec      `json:"bot"`
	Memory     string             `json:"memory,omitempty"`
	Skills     []ShareBundleSkill `json:"skills,omitempty"`
	Scripts    []ShareBundleFile  `json:"scripts,omitempty"`
	Hints      *BotBundleHints    `json:"hints,omitempty"`
}

// BotBundleSpec 保存机器人可跨设备复用的全部配置与 SOUL.md。
type BotBundleSpec struct {
	Name              string   `json:"name"`
	Description       string   `json:"description,omitempty"`
	Agent             string   `json:"agent,omitempty"`
	Model             string   `json:"model,omitempty"`
	Effort            string   `json:"effort,omitempty"`
	Permission        string   `json:"permission"` // readonly | ask | skip
	Color             int      `json:"color"`
	AvatarRef         string   `json:"avatarRef,omitempty"` // 仅内置 wf:<pack>/<slug>；自定义头像不导出
	WritePaths        []string `json:"writePaths,omitempty"`
	ReadOnlyHosts     []string `json:"readOnlyHosts,omitempty"`
	AllowedMCPServers []string `json:"allowedMcpServers,omitempty"`
	Soul              string   `json:"soul,omitempty"`
}

// BotBundleHints 提示导入方源机器人的上下文与需适配项。
type BotBundleHints struct {
	DefaultWorkspaceName string   `json:"defaultWorkspaceName,omitempty"`
	HadCustomAvatar      bool     `json:"hadCustomAvatar,omitempty"`
	HadTrustedScripts    bool     `json:"hadTrustedScripts,omitempty"`
	DetectedLocalPaths   []string `json:"detectedLocalPaths,omitempty"`
}

type botExportPreviewParams struct {
	ID     string `json:"id,omitempty"`
	Bot    string `json:"bot,omitempty"`
	Role   string `json:"role,omitempty"`
	Caller string `json:"caller,omitempty"`
}

type botExportPreviewResult struct {
	BotID             string                `json:"botId"`
	BotName           string                `json:"botName"`
	Agent             string                `json:"agent,omitempty"`
	Permission        string                `json:"permission"`
	Color             int                   `json:"color"`
	AvatarRef         string                `json:"avatarRef,omitempty"`
	HasSoul           bool                  `json:"hasSoul,omitempty"`
	SoulBytes         int                   `json:"soulBytes,omitempty"`
	HasMemory         bool                  `json:"hasMemory,omitempty"`
	MemoryBytes       int                   `json:"memoryBytes,omitempty"`
	HasCustomAvatar   bool                  `json:"hasCustomAvatar,omitempty"`
	HasTrustedScripts bool                  `json:"hasTrustedScripts,omitempty"`
	WritePaths        []string              `json:"writePaths,omitempty"`
	ReadOnlyHosts     []string              `json:"readOnlyHosts,omitempty"`
	AllowedMCPServers []string              `json:"allowedMcpServers,omitempty"`
	Skills            []shareAssetCandidate `json:"skills,omitempty"`
	Scripts           []shareAssetCandidate `json:"scripts,omitempty"`
	UnbundledPaths    []string              `json:"unbundledPaths,omitempty"`
}

type botExportParams struct {
	ID             string   `json:"id,omitempty"`
	Bot            string   `json:"bot,omitempty"`
	Role           string   `json:"role,omitempty"`
	Format         string   `json:"format,omitempty"` // json (default) | md
	IncludeMemory  bool     `json:"includeMemory,omitempty"`
	IncludeSkills  []string `json:"includeSkills,omitempty"`
	IncludeScripts []string `json:"includeScripts,omitempty"`
	AutoAssets     bool     `json:"autoAssets,omitempty"`
	Caller         string   `json:"caller,omitempty"`
}

type botMarkdownExportResult struct {
	Format   string          `json:"format"`
	Filename string          `json:"filename"`
	Content  string          `json:"content"`
	Hints    *BotBundleHints `json:"hints,omitempty"`
}

type botImportParams struct {
	Bundle           json.RawMessage `json:"bundle,omitempty"`
	Markdown         string          `json:"markdown,omitempty"`
	Filename         string          `json:"filename,omitempty"`
	Name             string          `json:"name,omitempty"`
	Workspace        string          `json:"workspace,omitempty"`
	OnConflict       string          `json:"onConflict,omitempty"`       // rename (default) | fail
	SkillMode        string          `json:"skillMode,omitempty"`        // bundle (default) | reuse | none
	ImportScripts    *bool           `json:"importScripts,omitempty"`    // 默认 true
	ImportMemory     *bool           `json:"importMemory,omitempty"`     // 默认 true
	ImportAllowlists *bool           `json:"importAllowlists,omitempty"` // 默认 true
	Caller           string          `json:"caller,omitempty"`
}

type botImportResult struct {
	Bot              store.Bot `json:"bot"`
	Format           string    `json:"format"` // json | md
	RenamedFrom      string    `json:"renamedFrom,omitempty"`
	InstalledSkills  []string  `json:"installedSkills,omitempty"`
	ReusedSkills     []string  `json:"reusedSkills,omitempty"`
	InstalledScripts []string  `json:"installedScripts,omitempty"`
	Warnings         []string  `json:"warnings,omitempty"`
}

func (d *Daemon) botWorkspaceInfo(wsID string) (dir string, label string) {
	wsID = strings.TrimSpace(wsID)
	if wsID == "" || d.store == nil {
		return "", ""
	}
	w, err := d.store.Workspace(wsID)
	if err != nil {
		return "", ""
	}
	return w.Path, d.workspaceLabel(w)
}

func safeBotExportFileStem(name string) string {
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
		return "bot"
	}
	return s
}

func formatYAMLQuoted(s string) string {
	return strconv.Quote(s)
}

func formatYAMLScalar(s string) string {
	if s == "" {
		return `""`
	}
	// 包含换行、控制字符、前导/尾随空白或 YAML 语法敏感字符时统一用单行 strconv.Quote 编码，避免误触 --- 或断行
	if strings.TrimSpace(s) != s || strings.ContainsAny(s, "\r\n\t:#{}[]&*!|>'\"%@`?,\\") {
		return strconv.Quote(s)
	}
	switch strings.ToLower(s) {
	case "true", "false", "null", "yes", "no", "on", "off", "~":
		return strconv.Quote(s)
	}
	if s[0] == '-' {
		return strconv.Quote(s)
	}
	return s
}

// formatBotMarkdown 将可移植机器人定义渲染为标准 YAML frontmatter + SOUL.md 正文（兼容 .posse/bots/*.md）。
func formatBotMarkdown(spec BotBundleSpec) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %s\n", formatYAMLScalar(spec.Name))
	if spec.Description != "" {
		fmt.Fprintf(&b, "description: %s\n", formatYAMLScalar(spec.Description))
	}
	if spec.Agent != "" {
		fmt.Fprintf(&b, "agent: %s\n", formatYAMLScalar(spec.Agent))
	}
	if spec.Model != "" {
		fmt.Fprintf(&b, "model: %s\n", formatYAMLScalar(spec.Model))
	}
	if spec.Effort != "" {
		fmt.Fprintf(&b, "effort: %s\n", formatYAMLScalar(spec.Effort))
	}
	if spec.Permission != "" {
		fmt.Fprintf(&b, "permission: %s\n", formatYAMLScalar(spec.Permission))
	}
	fmt.Fprintf(&b, "color: %d\n", store.NormalizeBotColor(spec.Color))
	if winkfold.ValidRef(spec.AvatarRef) {
		fmt.Fprintf(&b, "avatar: %s\n", formatYAMLScalar(spec.AvatarRef))
	}
	writeYAMLList := func(key string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "%s:\n", key)
		for _, item := range items {
			fmt.Fprintf(&b, "  - %s\n", formatYAMLQuoted(item))
		}
	}
	writeYAMLList("writePaths", spec.WritePaths)
	writeYAMLList("readOnlyHosts", spec.ReadOnlyHosts)
	writeYAMLList("allowedMcpServers", spec.AllowedMCPServers)
	b.WriteString("---\n")
	if soul := normalizeRoleText(spec.Soul); soul != "" {
		b.WriteString("\n")
		b.WriteString(soul)
		b.WriteString("\n")
	}
	return b.String()
}

// botExportPreview 扫描机器人关联的 SOUL/MEMORY、白名单及 SOUL 引用的本地技能与脚本，供桌面端分享弹窗勾选确认。
func (d *Daemon) botExportPreview(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[botExportPreviewParams](raw)
	if err != nil {
		return nil, err
	}
	info, err := d.resolveRoleCaller(ctx, p.Caller)
	if err != nil {
		return nil, err
	}
	if info.Trust == store.TrustExternal {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "external caller session cannot export bots")
	}
	r, err := d.resolveRoleByParams(p.ID, cmp.Or(p.Bot, p.Role))
	if err != nil {
		return nil, err
	}
	soul, _, err := d.readRoleSoulStrict(r.ID)
	if err != nil {
		if errors.Is(err, errRoleFileTooLarge) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "role soul is too long")
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "read role soul: %v", err)
	}
	mem, _, err := d.readRoleMemoryStrict(r.ID)
	if err != nil {
		if errors.Is(err, errRoleFileTooLarge) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "role memory is too long")
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "read role memory: %v", err)
	}

	var avatarRef string
	hasCustomAvatar := false
	if av := strings.TrimSpace(r.Avatar); av != "" {
		if winkfold.ValidRef(av) {
			avatarRef = av
		} else {
			hasCustomAvatar = true
		}
	}

	res := botExportPreviewResult{
		BotID:             r.ID,
		BotName:           r.Name,
		Agent:             agent.NormalizeName(r.Agent),
		Permission:        cmp.Or(r.Permission, store.BotPermAsk),
		Color:             store.NormalizeBotColor(r.Color),
		AvatarRef:         avatarRef,
		HasSoul:           soul != "",
		SoulBytes:         len(soul),
		HasMemory:         mem != "",
		MemoryBytes:       len(mem),
		HasCustomAvatar:   hasCustomAvatar,
		HasTrustedScripts: len(r.TrustedScripts) > 0,
		WritePaths:        slices.Clone(r.WritePaths),
		ReadOnlyHosts:     slices.Clone(r.ReadOnlyHosts),
		AllowedMCPServers: slices.Clone(r.AllowedMCPServers),
	}

	// 只读调用方不得触发宿主机文件资产扫描；资产扫描仅覆盖 description 与 SOUL.md（绝不扫描 MEMORY.md）
	if !info.IsReadOnly {
		baseDir, _ := d.botWorkspaceInfo(r.DefaultWorkspaceID)
		assets := discoverTextAssets(baseDir, r.Description, soul)
		for _, sk := range assets.skills {
			res.Skills = append(res.Skills, shareAssetCandidate{
				ID:         sk.name,
				Kind:       "skill",
				Label:      sk.name,
				SourcePath: sk.dir,
				FileCount:  len(sk.files),
				Bytes:      sk.totalBytes,
				Selected:   true,
			})
		}
		for _, sf := range assets.scripts {
			res.Scripts = append(res.Scripts, shareAssetCandidate{
				ID:         sf.absPath,
				Kind:       "script",
				Label:      sf.relPath,
				SourcePath: sf.absPath,
				FileCount:  1,
				Bytes:      sf.size,
				Selected:   true,
			})
		}
		res.UnbundledPaths = assets.unbundledPaths
	}
	return res, nil
}

// botExport 导出脱敏且自包含的机器人分享包（json）或仓库兼容定义（md）。
func (d *Daemon) botExport(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[botExportParams](raw)
	if err != nil {
		return nil, err
	}
	info, err := d.resolveRoleCaller(ctx, p.Caller)
	if err != nil {
		return nil, err
	}
	if info.Trust == store.TrustExternal {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "external caller session cannot export bots")
	}
	if info.IsReadOnly && (p.AutoAssets || len(p.IncludeSkills) > 0 || len(p.IncludeScripts) > 0) {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "read-only session cannot bundle local files in bot export")
	}

	format := strings.ToLower(strings.TrimSpace(p.Format))
	if format == "" {
		format = "json"
	}
	if format == "markdown" {
		format = "md"
	}
	if format != "json" && format != "md" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unsupported export format %q (json, md)", p.Format)
	}
	if format == "md" && p.IncludeMemory {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "cannot use includeMemory with markdown export format")
	}

	r, err := d.resolveRoleByParams(p.ID, cmp.Or(p.Bot, p.Role))
	if err != nil {
		return nil, err
	}
	soul, _, err := d.readRoleSoulStrict(r.ID)
	if err != nil {
		if errors.Is(err, errRoleFileTooLarge) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "role soul is too long")
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "read role soul: %v", err)
	}
	var mem string
	if p.IncludeMemory {
		mem, _, err = d.readRoleMemoryStrict(r.ID)
		if err != nil {
			if errors.Is(err, errRoleFileTooLarge) {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "role memory is too long")
			}
			return nil, rpc.Errorf(rpc.CodeInternal, "read role memory: %v", err)
		}
	}

	var avatarRef string
	hadCustomAvatar := false
	if av := strings.TrimSpace(r.Avatar); av != "" {
		if winkfold.ValidRef(av) {
			avatarRef = av
		} else {
			hadCustomAvatar = true
		}
	}

	baseDir, wsLabel := d.botWorkspaceInfo(r.DefaultWorkspaceID)
	spec := BotBundleSpec{
		Name:              r.Name,
		Description:       r.Description,
		Agent:             agent.NormalizeName(r.Agent),
		Model:             r.Model,
		Effort:            r.Effort,
		Permission:        cmp.Or(r.Permission, store.BotPermAsk),
		Color:             store.NormalizeBotColor(r.Color),
		AvatarRef:         avatarRef,
		WritePaths:        slices.Clone(r.WritePaths),
		ReadOnlyHosts:     slices.Clone(r.ReadOnlyHosts),
		AllowedMCPServers: slices.Clone(r.AllowedMCPServers),
		Soul:              soul,
	}

	if format == "md" {
		reps := workspacePathReplacements(baseDir)
		sort.Slice(reps, func(i, j int) bool { return len(reps[i].old) > len(reps[j].old) })
		if len(reps) > 0 {
			spec.Description = applyPathReplacements(spec.Description, reps)
			spec.Soul = applyPathReplacements(spec.Soul, reps)
		}
		detected := detectLocalPaths(spec.Description, spec.Soul)
		hints := &BotBundleHints{
			DefaultWorkspaceName: wsLabel,
			HadCustomAvatar:      hadCustomAvatar,
			HadTrustedScripts:    len(r.TrustedScripts) > 0,
			DetectedLocalPaths:   detected,
		}
		if hints.DefaultWorkspaceName == "" && !hints.HadCustomAvatar && !hints.HadTrustedScripts && len(hints.DetectedLocalPaths) == 0 {
			hints = nil
		}
		return botMarkdownExportResult{
			Format:   "md",
			Filename: safeBotExportFileStem(r.Name) + ".md",
			Content:  formatBotMarkdown(spec),
			Hints:    hints,
		}, nil
	}

	bundle := BotBundle{
		Schema:     botBundleSchema,
		Version:    botBundleVersion,
		ExportedAt: time.Now().UTC(),
		Bot:        spec,
		Memory:     mem,
	}

	wantSkills := map[string]bool{}
	for _, s := range p.IncludeSkills {
		wantSkills[strings.TrimSpace(s)] = true
	}
	wantScripts := map[string]bool{}
	for _, s := range p.IncludeScripts {
		wantScripts[filepath.Clean(strings.TrimSpace(s))] = true
	}

	var reps []pathReplacement
	if p.AutoAssets || len(wantSkills) > 0 || len(wantScripts) > 0 {
		// 仅从 description 与 SOUL.md 扫描资产，绝不扫描 MEMORY.md（避免将溯源锚点或私密引用打包）
		assets := discoverTextAssets(baseDir, r.Description, soul)
		for _, sk := range assets.skills {
			if !p.AutoAssets && !wantSkills[sk.name] {
				continue
			}
			ph := skillPlaceholder(sk.name)
			reps = append(reps, pathReplacement{old: sk.dir, new: ph})
			for _, alias := range sk.rawAliases {
				reps = append(reps, pathReplacement{old: alias, new: ph})
			}
			bundle.Skills = append(bundle.Skills, ShareBundleSkill{
				Name:  sk.name,
				Files: slices.Clone(sk.files),
			})
		}
		for _, sf := range assets.scripts {
			if !p.AutoAssets && !wantScripts[sf.absPath] {
				continue
			}
			ph := scriptPlaceholder(sf.relPath)
			reps = append(reps, pathReplacement{old: sf.absPath, new: ph})
			for _, alias := range sf.rawAliases {
				reps = append(reps, pathReplacement{old: alias, new: ph})
			}
			bundle.Scripts = append(bundle.Scripts, ShareBundleFile{
				Path:       sf.relPath,
				Content:    sf.content,
				Executable: sf.executable,
			})
		}
	}
	reps = append(reps, workspacePathReplacements(baseDir)...)
	sort.Slice(reps, func(i, j int) bool { return len(reps[i].old) > len(reps[j].old) })

	if len(reps) > 0 {
		bundle.Bot.Description = applyPathReplacements(bundle.Bot.Description, reps)
		bundle.Bot.Soul = applyPathReplacements(bundle.Bot.Soul, reps)
		if bundle.Memory != "" {
			bundle.Memory = applyPathReplacements(bundle.Memory, reps)
		}
		for i := range bundle.Skills {
			for j := range bundle.Skills[i].Files {
				bundle.Skills[i].Files[j].Content = applyPathReplacements(bundle.Skills[i].Files[j].Content, reps)
			}
		}
		for i := range bundle.Scripts {
			bundle.Scripts[i].Content = applyPathReplacements(bundle.Scripts[i].Content, reps)
		}
	}

	scanTexts := []string{bundle.Bot.Description, bundle.Bot.Soul, bundle.Memory}
	for _, sk := range bundle.Skills {
		scanTexts = append(scanTexts, sk.filesForScan()...)
	}
	for _, sf := range bundle.Scripts {
		scanTexts = append(scanTexts, sf.Content)
	}
	detected := detectLocalPaths(scanTexts...)
	hints := &BotBundleHints{
		DefaultWorkspaceName: wsLabel,
		HadCustomAvatar:      hadCustomAvatar,
		HadTrustedScripts:    len(r.TrustedScripts) > 0,
		DetectedLocalPaths:   detected,
	}
	if hints.DefaultWorkspaceName != "" || hints.HadCustomAvatar || hints.HadTrustedScripts || len(hints.DetectedLocalPaths) > 0 {
		bundle.Hints = hints
	}
	return bundle, nil
}

// hasYAMLFrontmatter 判断文本是否以合法的 YAML frontmatter（--- 起止）开头。
func hasYAMLFrontmatter(src string) bool {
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

// parseBotMarkdownSpec 专为 bot.import 解析单个用户显式导入的 Markdown 机器人定义（独立于 bot.discover，不放宽仓库自动发现策略）。
func parseBotMarkdownSpec(content, filename string) (BotBundleSpec, error) {
	if len(content) > maxShareBundleBytes {
		return BotBundleSpec{}, rpc.Errorf(rpc.CodeBadRequest, "bot bundle is too large")
	}
	hasFM := hasYAMLFrontmatter(content)
	isMDFile := strings.HasSuffix(strings.ToLower(strings.TrimSpace(filename)), ".md")
	if !hasFM && !isMDFile {
		return BotBundleSpec{}, rpc.Errorf(rpc.CodeBadRequest, "invalid bot bundle format")
	}
	fields, lists, body := parseRoleFrontmatter(content)
	if !hasFM && strings.TrimSpace(body) == "" {
		return BotBundleSpec{}, rpc.Errorf(rpc.CodeBadRequest, "invalid bot bundle format")
	}

	baseFile := filepath.Base(strings.TrimSpace(filename))
	stem := strings.TrimSuffix(baseFile, filepath.Ext(baseFile))
	if stem == "." || stem == ".." {
		stem = ""
	}
	name := strings.TrimSpace(fields["name"])
	if name == "" {
		name = stem
	}
	if name == "" {
		return BotBundleSpec{}, rpc.Errorf(rpc.CodeBadRequest, "imported bot name required")
	}

	soul := normalizeRoleText(body)
	desc := strings.TrimSpace(fields["description"])
	if desc == "" && soul != "" {
		desc = firstRoleSummaryLine(soul)
	}

	perm := strings.ToLower(strings.TrimSpace(fields["permission"]))
	if perm == "" {
		perm = inferRepoRolePermission(fields, lists)
	}

	color := hashRoleColor(name)
	if rawColor := strings.TrimSpace(fields["color"]); rawColor != "" {
		if parsed, err := strconv.Atoi(rawColor); err == nil {
			color = store.NormalizeBotColor(parsed)
		}
	}

	model := strings.TrimSpace(fields["model"])
	if strings.EqualFold(model, "inherit") {
		model = ""
	}

	return BotBundleSpec{
		Name:              name,
		Description:       desc,
		Agent:             strings.TrimSpace(fields["agent"]),
		Model:             model,
		Effort:            strings.TrimSpace(fields["effort"]),
		Permission:        perm,
		Color:             color,
		AvatarRef:         strings.TrimSpace(cmp.Or(fields["avatar"], fields["avatarRef"])),
		WritePaths:        cleanStringSlice(collectFrontmatterList(fields, lists, "writePaths", "write_paths")),
		ReadOnlyHosts:     cleanStringSlice(collectFrontmatterList(fields, lists, "readOnlyHosts", "read_only_hosts")),
		AllowedMCPServers: cleanStringSlice(collectFrontmatterList(fields, lists, "allowedMcpServers", "allowed_mcp_servers")),
		Soul:              soul,
	}, nil
}

// parseBotImportPayload 采用“先解传输包装、再判内容格式”两步法解析 JSON 分享包或 Markdown 机器人定义。
func parseBotImportPayload(rawBundle json.RawMessage, markdownText, filename string) (bundle BotBundle, format string, err error) {
	text := strings.TrimSpace(markdownText)
	if text != "" {
		if len(text) > maxShareBundleBytes {
			return BotBundle{}, "", rpc.Errorf(rpc.CodeBadRequest, "bot bundle is too large")
		}
	} else {
		trimmed := strings.TrimSpace(string(rawBundle))
		if trimmed == "" {
			return BotBundle{}, "", rpc.Errorf(rpc.CodeBadRequest, "bot bundle required")
		}
		if len(trimmed) > maxShareBundleBytes {
			return BotBundle{}, "", rpc.Errorf(rpc.CodeBadRequest, "bot bundle is too large")
		}
		// 1. 解包 JSON 字符串包装
		if trimmed[0] == '"' {
			var s string
			if uerr := json.Unmarshal([]byte(trimmed), &s); uerr != nil {
				return BotBundle{}, "", rpc.Errorf(rpc.CodeBadRequest, "invalid bot bundle format")
			}
			trimmed = strings.TrimSpace(s)
			if trimmed == "" {
				return BotBundle{}, "", rpc.Errorf(rpc.CodeBadRequest, "bot bundle required")
			}
			if len(trimmed) > maxShareBundleBytes {
				return BotBundle{}, "", rpc.Errorf(rpc.CodeBadRequest, "bot bundle is too large")
			}
		}
		// 2. 兼容 CLI `--json` 外层信封 {"ok":true,"result":{...}}
		if trimmed[0] == '{' {
			var env struct {
				OK     bool            `json:"ok"`
				Result json.RawMessage `json:"result"`
			}
			if uerr := json.Unmarshal([]byte(trimmed), &env); uerr == nil && env.OK && len(env.Result) > 0 {
				trimmed = strings.TrimSpace(string(env.Result))
			}
			// 兼容 `posse bot export --format md --json` 的结果对象 {"format":"md","content":"..."}
			var mdEnv struct {
				Format   string          `json:"format"`
				Filename string          `json:"filename"`
				Content  string          `json:"content"`
				Hints    *BotBundleHints `json:"hints,omitempty"`
			}
			if uerr := json.Unmarshal([]byte(trimmed), &mdEnv); uerr == nil && (mdEnv.Format == "md" || mdEnv.Format == "markdown") && strings.TrimSpace(mdEnv.Content) != "" {
				fn := cmp.Or(strings.TrimSpace(filename), strings.TrimSpace(mdEnv.Filename))
				spec, merr := parseBotMarkdownSpec(mdEnv.Content, fn)
				if merr != nil {
					return BotBundle{}, "", merr
				}
				return BotBundle{Schema: botBundleSchema, Version: botBundleVersion, Bot: spec, Hints: mdEnv.Hints}, "md", nil
			}
		}
		text = trimmed
	}

	if text == "" {
		return BotBundle{}, "", rpc.Errorf(rpc.CodeBadRequest, "bot bundle required")
	}
	if text[0] == '{' {
		var b BotBundle
		if uerr := json.Unmarshal([]byte(text), &b); uerr != nil {
			return BotBundle{}, "", rpc.Errorf(rpc.CodeBadRequest, "invalid bot bundle format")
		}
		if b.Schema != botBundleSchema || b.Version != botBundleVersion {
			return BotBundle{}, "", rpc.Errorf(rpc.CodeBadRequest, "unsupported bot bundle version")
		}
		return b, "json", nil
	}

	spec, merr := parseBotMarkdownSpec(text, filename)
	if merr != nil {
		return BotBundle{}, "", merr
	}
	return BotBundle{Schema: botBundleSchema, Version: botBundleVersion, Bot: spec}, "md", nil
}

func (d *Daemon) prepareImportBot(spec BotBundleSpec, importAllowlists bool) (store.Bot, string, []string, error) {
	var warnings []string
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		return store.Bot{}, "", nil, rpc.Errorf(rpc.CodeBadRequest, "imported bot name required")
	}
	if utf8.RuneCountInString(name) > maxRoleNameRunes {
		return store.Bot{}, "", nil, rpc.Errorf(rpc.CodeBadRequest, "role name is too long")
	}
	desc := strings.TrimSpace(spec.Description)
	if len(desc) > maxRoleDescBytes {
		return store.Bot{}, "", nil, rpc.Errorf(rpc.CodeBadRequest, "role description is too long")
	}

	rawAg := strings.ToLower(strings.TrimSpace(spec.Agent))
	ag := ""
	if rawAg != "" {
		norm := agent.NormalizeName(rawAg)
		if slices.Contains(agent.Known, norm) && agent.CanJoinDiscussion(norm) {
			ag = norm
		} else {
			warnings = append(warnings, fmt.Sprintf("unknown or unsupported agent %q; cleared to default", spec.Agent))
		}
	}

	model := strings.TrimSpace(spec.Model)
	effort := strings.ToLower(strings.TrimSpace(spec.Effort))
	if ag == "" {
		model, effort = "", ""
	} else {
		if len(model) > maxRoleModelBytes || hasControlChar(model) || strings.HasPrefix(model, "-") {
			warnings = append(warnings, fmt.Sprintf("ignored invalid model %q", model))
			model, effort = "", ""
		}
		if len(effort) > maxRoleEffortBytes || hasControlChar(effort) || strings.HasPrefix(effort, "-") {
			warnings = append(warnings, fmt.Sprintf("ignored invalid effort %q", effort))
			effort = ""
		}
		if model != "" || effort != "" {
			var catPtr *agent.ModelList
			if cat, ok := d.cachedAgentModels(ag); ok {
				catPtr = &cat
			}
			if err := agent.ValidateModelWithCatalog(ag, agent.Model{Name: model, Effort: effort}, catPtr); err != nil {
				// 分级降级：若仅 effort 与本机目录不兼容，保留合法 model 仅清空 effort
				if effort != "" && model != "" && agent.ValidateModelWithCatalog(ag, agent.Model{Name: model}, catPtr) == nil {
					warnings = append(warnings, fmt.Sprintf("reasoning effort %q is not supported for %s/%s; cleared effort", effort, ag, model))
					effort = ""
				} else {
					warnings = append(warnings, fmt.Sprintf("model %q is not compatible with local %s; cleared to default", model, ag))
					model, effort = "", ""
				}
			}
		}
	}

	perm := strings.ToLower(strings.TrimSpace(spec.Permission))
	switch perm {
	case store.BotPermReadOnly:
	case store.BotPermSkip:
		perm = store.BotPermAsk
		warnings = append(warnings, fmt.Sprintf("imported bot %q had skip permission; downgraded to ask for safety", name))
	default:
		perm = store.BotPermAsk
	}
	if perm == store.BotPermReadOnly && ag != "" && !agent.SupportsHardReadOnly(ag) {
		perm = store.BotPermAsk
		warnings = append(warnings, fmt.Sprintf("%s does not support strict read-only mode; adjusted bot permission to ask", ag))
	}

	var avatarRef string
	if rawAv := strings.TrimSpace(spec.AvatarRef); rawAv != "" {
		if winkfold.ValidRef(rawAv) {
			avatarRef = rawAv
		} else {
			warnings = append(warnings, "ignored unrecognized avatar reference; using default avatar")
		}
	}

	rawHosts := cleanStringSlice(spec.ReadOnlyHosts)
	rawMCP := cleanStringSlice(spec.AllowedMCPServers)
	var hosts, mcpServers []string
	if importAllowlists {
		if err := lark.ValidateBotPolicy(rawHosts, nil); err != nil {
			return store.Bot{}, "", nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
		}
		hosts = rawHosts
		if len(rawMCP) > 0 {
			cleaned, ok := agent.CleanMCPServerNames(rawMCP)
			if !ok {
				return store.Bot{}, "", nil, rpc.Errorf(rpc.CodeBadRequest, "invalid allowedMcpServers entry (use exact MCP server name without wildcards)")
			}
			mcpServers = cleaned
		}
	} else if len(rawHosts) > 0 || len(rawMCP) > 0 {
		warnings = append(warnings, "skipped read-only host and MCP server allowlists as requested")
	}

	var writePaths []string
	if perm != store.BotPermReadOnly {
		writePaths = cleanStringSlice(spec.WritePaths)
		if len(writePaths) > maxRoleWritePaths {
			return store.Bot{}, "", nil, rpc.Errorf(rpc.CodeBadRequest, "role has too many write paths")
		}
		for _, wp := range writePaths {
			if !validRoleWritePath(wp) {
				return store.Bot{}, "", nil, rpc.Errorf(rpc.CodeBadRequest, "invalid role write path %q", wp)
			}
		}
	}

	color := store.NormalizeBotColor(spec.Color)
	soul := normalizeRoleText(spec.Soul)
	if len(soul) > maxRoleSoulBytes {
		return store.Bot{}, "", nil, rpc.Errorf(rpc.CodeBadRequest, "role SOUL.md is too long")
	}
	if len(soul) > maxRoleSoulInjectBytes {
		warnings = append(warnings, fmt.Sprintf("SOUL.md is %d/%d bytes; trailing content exceeds prompt injection budget", len(soul), maxRoleSoulInjectBytes))
	}

	return store.Bot{
		Name:              name,
		Description:       desc,
		Agent:             ag,
		Model:             model,
		Effort:            effort,
		Permission:        perm,
		Color:             color,
		Avatar:            avatarRef,
		ReadOnlyHosts:     hosts,
		WritePaths:        writePaths,
		AllowedMCPServers: mcpServers,
	}, soul, warnings, nil
}

// botImport 导入自包含机器人分享包（posse.bot.v1 JSON）或 Markdown 机器人定义：
// 始终以新建方式落库（不覆盖已有同名机器人），强制降级 skip 权限，并将随包技能/脚本落盘到 $POSSE_HOME/bots/<id>/。
func (d *Daemon) botImport(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[botImportParams](raw)
	if err != nil {
		return nil, err
	}
	if err := d.rejectReadOnlyRoleMutation(ctx, p.Caller); err != nil {
		return nil, err
	}

	bundle, format, err := parseBotImportPayload(p.Bundle, p.Markdown, p.Filename)
	if err != nil {
		return nil, err
	}

	onConflict := strings.ToLower(strings.TrimSpace(p.OnConflict))
	if onConflict == "" {
		onConflict = "rename"
	}
	if onConflict != "rename" && onConflict != "fail" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unsupported onConflict %q (rename, fail)", p.OnConflict)
	}

	skillMode := strings.ToLower(strings.TrimSpace(p.SkillMode))
	if skillMode == "" {
		skillMode = "bundle"
	}
	if skillMode != "bundle" && skillMode != "reuse" && skillMode != "none" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unsupported skillMode %q (bundle, reuse, none)", p.SkillMode)
	}

	importScripts := true
	if p.ImportScripts != nil {
		importScripts = *p.ImportScripts
	}
	importMemory := true
	if p.ImportMemory != nil {
		importMemory = *p.ImportMemory
	}
	importAllowlists := true
	if p.ImportAllowlists != nil {
		importAllowlists = *p.ImportAllowlists
	}

	cleanSkills, cleanScripts, err := validateImportAssets(bundle.Skills, bundle.Scripts)
	if err != nil {
		return nil, err
	}

	spec := bundle.Bot
	if overrideName := strings.TrimSpace(p.Name); overrideName != "" {
		spec.Name = overrideName
	}

	willWriteAssets := (len(cleanSkills) > 0 && skillMode != "none") || (len(cleanScripts) > 0 && importScripts)
	willImportAllowlists := importAllowlists && (len(cleanStringSlice(spec.ReadOnlyHosts)) > 0 || len(cleanStringSlice(spec.AllowedMCPServers)) > 0)
	if willWriteAssets || willImportAllowlists {
		if err := d.deskRejectTerminalPeer(ctx, "bot.import"); err != nil {
			return nil, rpc.Errorf(rpc.CodePermissionDenied, "managed terminal cannot import bundled assets or allowlists; import in Posse desktop or pass --skill-mode none --no-scripts --no-allowlists")
		}
	}

	var targetWS store.Workspace
	var targetProjPath string
	if wsSel := strings.TrimSpace(p.Workspace); wsSel != "" {
		w, werr := d.workspace(wsSel)
		if werr != nil {
			return nil, werr
		}
		targetWS = w
		if proj, perr := d.store.FindProject(w.ProjectID); perr == nil {
			targetProjPath = proj.Path
		}
	}

	newBotID := store.NewID("bot_")
	botDir := filepath.Join(d.cfg.Home, "bots", newBotID)
	skillsRoot := filepath.Join(botDir, "skills")
	scriptsRoot := filepath.Join(botDir, "scripts")

	var warnings []string
	var restoreReps []pathReplacement
	if targetWS.Path != "" {
		restoreReps = append(restoreReps, pathReplacement{old: sharePlaceholderWorkspace, new: targetWS.Path})
	} else {
		// 仅在导入文本或资产实际包含工作区占位符时提示用户补充路径
		hasWSPlaceholder := strings.Contains(spec.Description, sharePlaceholderWorkspace) ||
			strings.Contains(spec.Soul, sharePlaceholderWorkspace) ||
			(importMemory && strings.Contains(bundle.Memory, sharePlaceholderWorkspace))
		if !hasWSPlaceholder && skillMode != "none" {
			for _, sk := range cleanSkills {
				for _, f := range sk.Files {
					if strings.Contains(f.Content, sharePlaceholderWorkspace) {
						hasWSPlaceholder = true
						break
					}
				}
			}
		}
		if !hasWSPlaceholder && importScripts {
			for _, sf := range cleanScripts {
				if strings.Contains(sf.Content, sharePlaceholderWorkspace) {
					hasWSPlaceholder = true
					break
				}
			}
		}
		if hasWSPlaceholder {
			warnings = append(warnings, "no default workspace selected; {{POSSE_WORKSPACE}} placeholders were kept as-is")
		}
	}

	type skillInstallPlan struct {
		skill   ShareBundleSkill
		destDir string
		reused  bool
	}
	var skillPlans []skillInstallPlan
	if len(cleanSkills) > 0 {
		switch skillMode {
		case "none":
			warnings = append(warnings, fmt.Sprintf("skipped %d bundled skill(s); configure local skill paths manually if needed", len(cleanSkills)))
		case "reuse":
			for _, sk := range cleanSkills {
				if localDir := findExistingLocalSkill(sk.Name, targetWS.Path, targetProjPath); localDir != "" {
					restoreReps = append(restoreReps, pathReplacement{old: skillPlaceholder(sk.Name), new: localDir})
					skillPlans = append(skillPlans, skillInstallPlan{skill: sk, destDir: localDir, reused: true})
				} else {
					dest := filepath.Join(skillsRoot, sk.Name)
					restoreReps = append(restoreReps, pathReplacement{old: skillPlaceholder(sk.Name), new: dest})
					skillPlans = append(skillPlans, skillInstallPlan{skill: sk, destDir: dest, reused: false})
				}
			}
		case "bundle":
			for _, sk := range cleanSkills {
				dest := filepath.Join(skillsRoot, sk.Name)
				restoreReps = append(restoreReps, pathReplacement{old: skillPlaceholder(sk.Name), new: dest})
				skillPlans = append(skillPlans, skillInstallPlan{skill: sk, destDir: dest, reused: false})
			}
		}
	}

	if len(cleanScripts) > 0 {
		if !importScripts {
			warnings = append(warnings, fmt.Sprintf("skipped %d bundled script(s); update script paths manually if needed", len(cleanScripts)))
		} else {
			for _, sf := range cleanScripts {
				dest := filepath.Join(scriptsRoot, filepath.FromSlash(sf.Path))
				restoreReps = append(restoreReps, pathReplacement{old: scriptPlaceholder(sf.Path), new: dest})
			}
		}
	}

	// 先还原占位符再执行长度与策略校验，防止展开后超长漏检
	spec.Description = applyPathReplacements(spec.Description, restoreReps)
	spec.Soul = applyPathReplacements(spec.Soul, restoreReps)

	bot, soul, prepWarnings, err := d.prepareImportBot(spec, importAllowlists)
	if err != nil {
		return nil, err
	}
	bot.ID = newBotID
	bot.DefaultWorkspaceID = targetWS.ID
	warnings = append(warnings, prepWarnings...)

	var mem string
	if importMemory && strings.TrimSpace(bundle.Memory) != "" {
		mem = normalizeRoleMemoryContent(applyPathReplacements(bundle.Memory, restoreReps))
		if len(mem) > maxRoleMemoryBytes {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "role memory is too long")
		}
		if len(mem) > maxRoleMemoryInjectBytes {
			warnings = append(warnings, fmt.Sprintf("MEMORY.md is %d/%d bytes; older entries exceed prompt injection budget", len(mem), maxRoleMemoryInjectBytes))
		}
	}

	// 落盘随包技能与脚本（失败立即清理 botDir 并中断）
	var installedSkills, reusedSkills, installedScripts []string
	var scanInstalledContents []string
	cleanupBotDir := func() {
		_ = os.RemoveAll(botDir)
	}
	for _, plan := range skillPlans {
		if plan.reused {
			reusedSkills = append(reusedSkills, plan.skill.Name)
			continue
		}
		for _, f := range plan.skill.Files {
			body := applyPathReplacements(f.Content, restoreReps)
			if _, werr := writeAssetFileSafe(plan.destDir, f.Path, body, f.Executable); werr != nil {
				cleanupBotDir()
				return nil, rpc.Errorf(rpc.CodeInternal, "install bundled skill %q: %v", plan.skill.Name, werr)
			}
			scanInstalledContents = append(scanInstalledContents, body)
		}
		installedSkills = append(installedSkills, plan.skill.Name)
	}
	if importScripts {
		for _, sf := range cleanScripts {
			body := applyPathReplacements(sf.Content, restoreReps)
			full, werr := writeAssetFileSafe(scriptsRoot, sf.Path, body, sf.Executable)
			if werr != nil {
				cleanupBotDir()
				return nil, rpc.Errorf(rpc.CodeInternal, "install bundled script %q: %v", sf.Path, werr)
			}
			installedScripts = append(installedScripts, full)
			scanInstalledContents = append(scanInstalledContents, body)
		}
	}

	// 由唯一索引驱动插入与冲突重命名，避免预判 TOCTOU 竞态
	baseName := bot.Name
	var saved store.Bot
	var renamedFrom string
	maxAttempts := 1
	if onConflict == "rename" {
		maxAttempts = 20
	}
	var insertErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		candidate := bot
		candidate.Name = renameBotWithSuffix(baseName, attempt)
		saved, insertErr = d.store.InsertBot(candidate)
		if errors.Is(insertErr, store.ErrBotNameTaken) {
			continue
		}
		if insertErr == nil && attempt > 0 {
			renamedFrom = baseName
			warnings = append(warnings, fmt.Sprintf("bot %q already exists; imported as %q", baseName, saved.Name))
		}
		break
	}
	if insertErr != nil {
		cleanupBotDir()
		if errors.Is(insertErr, store.ErrBotNameTaken) {
			return nil, rpc.Errorf(rpc.CodeConflict, "role %q already exists", baseName)
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "import bot: %v", insertErr)
	}

	rollbackAll := func() {
		_ = d.store.DeleteBot(saved.ID)
		d.deleteRoleFiles(saved.ID)
	}
	if soul != "" {
		if _, _, serr := d.writeRoleSoul(saved.ID, soul); serr != nil {
			rollbackAll()
			return nil, serr
		}
	}
	if mem != "" {
		if _, _, merr := d.writeRoleMemory(saved.ID, mem); merr != nil {
			rollbackAll()
			return nil, merr
		}
	}

	// 扫描还原后仍残留在未打包路径中的源机绝对路径
	scanTexts := append([]string{saved.Description, soul, mem}, scanInstalledContents...)
	var residualPaths []string
	for _, lp := range detectLocalPaths(scanTexts...) {
		if strings.HasPrefix(lp, botDir) || (targetWS.Path != "" && strings.HasPrefix(lp, targetWS.Path)) {
			continue
		}
		matchedReused := false
		for _, plan := range skillPlans {
			if plan.reused && plan.destDir != "" && strings.HasPrefix(lp, plan.destDir) {
				matchedReused = true
				break
			}
		}
		if matchedReused {
			continue
		}
		residualPaths = append(residualPaths, lp)
	}
	if len(residualPaths) > 0 {
		warnings = append(warnings, fmt.Sprintf("detected %d source-machine path(s) (e.g. %s); update them to local paths if needed", len(residualPaths), residualPaths[0]))
	}
	if bundle.Hints != nil && bundle.Hints.HadTrustedScripts {
		warnings = append(warnings, "trusted script allowlist from the source bot was not imported for safety")
	}
	if bundle.Hints != nil && bundle.Hints.HadCustomAvatar {
		warnings = append(warnings, "custom uploaded avatar was not included in the shared bundle; using default avatar")
	}

	d.syncRolePolicies()
	d.taskNotify()
	return botImportResult{
		Bot:              saved,
		Format:           format,
		RenamedFrom:      renamedFrom,
		InstalledSkills:  installedSkills,
		ReusedSkills:     reusedSkills,
		InstalledScripts: installedScripts,
		Warnings:         warnings,
	}, nil
}
