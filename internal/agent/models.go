package agent

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// ModelOption 描述某家 agent 的一个可选模型及其支持的思考深度与快速模式能力。
type ModelOption struct {
	ID            string   `json:"id"`
	Label         string   `json:"label"`
	Aliases       []string `json:"aliases,omitempty"` // 兼容旧短别名（如 Claude 的 "opus"）
	Description   string   `json:"description,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"defaultEffort,omitempty"`
	Default       bool     `json:"default,omitempty"`
	SupportsFast  bool     `json:"supportsFast,omitempty"`
	FastUnknown   bool     `json:"fastUnknown,omitempty"` // 仅从配置文件补入、未由目录探明快速能力的条目
}

// ModelList 是本机发现的某家 agent 可用模型与兜底思考深度列表。
type ModelList struct {
	Agent         string        `json:"agent"`
	Models        []ModelOption `json:"models,omitempty"`
	Efforts       []string      `json:"efforts,omitempty"`
	DefaultModel  string        `json:"defaultModel,omitempty"`
	DefaultEffort string        `json:"defaultEffort,omitempty"`
	DefaultFast   bool          `json:"defaultFast,omitempty"`
	SupportsFast  bool          `json:"supportsFast,omitempty"`
	Source        string        `json:"source,omitempty"` // "cli" | "cache" | "static"
	Error         string        `json:"error,omitempty"`
}

const (
	// ClaudeListModelsStdin 通过 --print stream-json 控制协议查询模型列表，不触发 API 对话回合。
	ClaudeListModelsStdin = `{"type":"control_request","request_id":"posse-models","request":{"subtype":"list_models"}}` + "\n"
	// ClaudeEnterpriseMCPRefusal 是企业策略禁止 --strict-mcp-config 时 Claude CLI 的报错特征。
	ClaudeEnterpriseMCPRefusal = "You cannot use --strict-mcp-config when an enterprise MCP config is present"
)

// ClaudeListModelsArgs 构造无副作用查询 Claude 模型目录的 CLI 参数。
func ClaudeListModelsArgs(strictMCP bool) []string {
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose"}
	if strictMCP {
		args = append(args, "--strict-mcp-config")
	}
	args = append(args, "--settings", `{"disableAllHooks":true}`)
	return args
}

var (
	effortOrder     = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"}
	agyEfforts      = []string{"low", "medium", "high", "xhigh", "max"}
	claudeEfforts   = []string{"low", "medium", "high", "xhigh", "max"}
	codexEfforts    = []string{"low", "medium", "high", "xhigh", "max", "ultra"}
	grokEfforts     = []string{"low", "medium", "high", "xhigh"}
	opencodeEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	agyEffortLabel  = map[string]string{
		"low":    "(low)",
		"medium": "(medium)",
		"high":   "(high)",
		"xhigh":  "(xhigh)",
		"max":    "(max)",
	}
)

// NormalizeName 统一规范化 agent 标识（去空白、小写，agy 映射为 antigravity）。
func NormalizeName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	switch n {
	case "agy":
		return "antigravity"
	// Cursor CLI 已与 Grok CLI 合并，旧配置和记录里的 cursor 按 grok 处理
	case "cursor", "cursor-agent", "cursoragent":
		return "grok"
	}
	return n
}

// DefaultEfforts 返回某家 agent 在使用自定义模型或未指定模型时可选的思考深度列表。
func DefaultEfforts(agentName string) []string {
	switch NormalizeName(agentName) {
	case "antigravity":
		return slices.Clone(agyEfforts)
	case "claude":
		return slices.Clone(claudeEfforts)
	case "codex":
		return slices.Clone(codexEfforts)
	case "grok":
		return slices.Clone(grokEfforts)
	case "opencode":
		return slices.Clone(opencodeEfforts)
	default:
		return nil
	}
}

// SplitAntigravityModelEffort 将 agy 带档位后缀的模型 ID（如 gemini-4-neon-high）
// 拆为基础模型 ID 与档位；不带已知档位后缀时返回原值与 false。
func SplitAntigravityModelEffort(id string) (base, effort string, ok bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", "", false
	}
	low := strings.ToLower(id)
	for _, ef := range agyEfforts {
		suffix := "-" + ef
		if strings.HasSuffix(low, suffix) && len(id) > len(suffix) {
			return id[:len(id)-len(suffix)], ef, true
		}
	}
	return id, "", false
}

// ParseAntigravityModels 解析 `agy models` 输出并按基础模型 ID 聚合档位。
// 仅当 ID 本身带档位后缀时才从显示名末尾去掉对应的 `(Low)` 等括号，保留 `Orchestrator (Neon)` 等非档位括号。
func ParseAntigravityModels(out string) []ModelOption {
	var order []string
	byBase := map[string]*ModelOption{}
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		id, label, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		id = strings.TrimSpace(id)
		label = strings.TrimSpace(label)
		if id == "" {
			continue
		}
		base, ef, hasEffort := SplitAntigravityModelEffort(id)
		if hasEffort {
			label = stripTrailingEffortLabel(label, ef)
		}
		if label == "" {
			label = base
		}
		opt, exists := byBase[base]
		if !exists {
			opt = &ModelOption{ID: base, Label: label}
			byBase[base] = opt
			order = append(order, base)
		} else if opt.Label == "" && label != "" {
			opt.Label = label
		}
		if hasEffort && !slices.Contains(opt.Efforts, ef) {
			opt.Efforts = append(opt.Efforts, ef)
		}
	}
	models := make([]ModelOption, 0, len(order))
	for _, base := range order {
		opt := byBase[base]
		if len(opt.Efforts) > 1 {
			sortEfforts(opt.Efforts)
		}
		models = append(models, *opt)
	}
	return models
}

func stripTrailingEffortLabel(label, effort string) string {
	want := agyEffortLabel[effort]
	if want == "" {
		return label
	}
	trimmed := strings.TrimSpace(label)
	if len(trimmed) > len(want) && strings.EqualFold(trimmed[len(trimmed)-len(want):], want) {
		return strings.TrimSpace(trimmed[:len(trimmed)-len(want)])
	}
	return label
}

func sortEfforts(efforts []string) {
	slices.SortFunc(efforts, func(a, b string) int {
		ia := slices.Index(effortOrder, a)
		ib := slices.Index(effortOrder, b)
		if ia == -1 {
			ia = len(effortOrder)
		}
		if ib == -1 {
			ib = len(effortOrder)
		}
		if ia != ib {
			return ia - ib
		}
		return strings.Compare(a, b)
	})
}

// ParseCodexModelsCache 解析 `~/.codex/models_cache.json`，仅保留 visibility=="list" 的模型。
func ParseCodexModelsCache(data []byte) ([]ModelOption, error) {
	var doc struct {
		Models []struct {
			Slug                     string `json:"slug"`
			DisplayName              string `json:"display_name"`
			Description              string `json:"description"`
			DefaultReasoningLevel    string `json:"default_reasoning_level"`
			Visibility               string `json:"visibility"`
			SupportedReasoningLevels []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_levels"`
			ServiceTiers []struct {
				ID string `json:"id"`
			} `json:"service_tiers"`
			AdditionalSpeedTiers []string `json:"additional_speed_tiers"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	out := make([]ModelOption, 0, len(doc.Models))
	for _, m := range doc.Models {
		if strings.TrimSpace(m.Visibility) != "list" {
			continue
		}
		slug := strings.TrimSpace(m.Slug)
		if slug == "" {
			continue
		}
		label := strings.TrimSpace(m.DisplayName)
		if label == "" {
			label = slug
		}
		var efforts []string
		for _, lv := range m.SupportedReasoningLevels {
			ef := strings.ToLower(strings.TrimSpace(lv.Effort))
			if ef != "" && !slices.Contains(efforts, ef) {
				efforts = append(efforts, ef)
			}
		}
		sortEfforts(efforts)
		supportsFast := false
		for _, st := range m.ServiceTiers {
			id := strings.ToLower(strings.TrimSpace(st.ID))
			if id == "priority" || id == "fast" {
				supportsFast = true
				break
			}
		}
		if !supportsFast {
			for _, st := range m.AdditionalSpeedTiers {
				id := strings.ToLower(strings.TrimSpace(st))
				if id == "priority" || id == "fast" {
					supportsFast = true
					break
				}
			}
		}
		out = append(out, ModelOption{
			ID:            slug,
			Label:         label,
			Description:   strings.TrimSpace(m.Description),
			Efforts:       efforts,
			DefaultEffort: strings.ToLower(strings.TrimSpace(m.DefaultReasoningLevel)),
			SupportsFast:  supportsFast,
		})
	}
	return out, nil
}

// CodexModels 从本机 `$CODEX_HOME/models_cache.json` 与 `config.toml` 读取 Codex 可用模型及默认配置。
func CodexModels(homeDir string) ModelList {
	codexDir := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if codexDir == "" && homeDir != "" {
		codexDir = filepath.Join(homeDir, ".codex")
	}
	list := ModelList{
		Agent:   "codex",
		Efforts: DefaultEfforts("codex"),
		Source:  "cache",
	}
	if codexDir == "" {
		return list
	}
	if data, err := os.ReadFile(filepath.Join(codexDir, "models_cache.json")); err == nil {
		models, err := ParseCodexModelsCache(data)
		if err != nil {
			list.Error = err.Error()
		} else {
			list.Models = models
		}
	} else if !os.IsNotExist(err) {
		list.Error = err.Error()
	}

	var cfg struct {
		Model                string `toml:"model"`
		ModelReasoningEffort string `toml:"model_reasoning_effort"`
		ServiceTier          string `toml:"service_tier"`
	}
	if _, err := toml.DecodeFile(filepath.Join(codexDir, "config.toml"), &cfg); err == nil {
		list.DefaultModel = strings.TrimSpace(cfg.Model)
		list.DefaultEffort = strings.ToLower(strings.TrimSpace(cfg.ModelReasoningEffort))
		tier := strings.ToLower(strings.TrimSpace(cfg.ServiceTier))
		list.DefaultFast = tier == "fast" || tier == "priority"
	}

	anySupportsFast := false
	matchedDefault := false
	defaultSupportsFast := false
	for i := range list.Models {
		if list.Models[i].SupportsFast {
			anySupportsFast = true
		}
		if list.DefaultModel != "" && strings.EqualFold(list.Models[i].ID, list.DefaultModel) {
			list.Models[i].Default = true
			if list.DefaultEffort != "" {
				list.Models[i].DefaultEffort = list.DefaultEffort
			}
			matchedDefault = true
			defaultSupportsFast = list.Models[i].SupportsFast
		}
	}
	switch {
	case matchedDefault:
		list.SupportsFast = defaultSupportsFast
	case len(list.Models) > 0:
		list.SupportsFast = anySupportsFast
	case list.DefaultModel != "":
		list.SupportsFast = list.DefaultFast
	}
	return list
}

// ParseClaudeListModels 解析 Claude `list_models` control_response，提取具体版本模型名、别名、档位与快速模式支持。
func ParseClaudeListModels(stdout string) []ModelOption {
	type rawModel struct {
		Value                 string   `json:"value"`
		ResolvedModel         string   `json:"resolvedModel"`
		DisplayName           string   `json:"displayName"`
		Description           string   `json:"description"`
		Disabled              bool     `json:"disabled"`
		SupportsEffort        bool     `json:"supportsEffort"`
		SupportedEffortLevels []string `json:"supportedEffortLevels"`
		SupportsFastMode      bool     `json:"supportsFastMode"`
	}
	for _, rawLine := range strings.Split(stdout, "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, "{") || !strings.Contains(line, "control_response") {
			continue
		}
		var env struct {
			Type     string `json:"type"`
			Response struct {
				Subtype  string `json:"subtype"`
				Response struct {
					Models []rawModel `json:"models"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(line), &env) != nil {
			continue
		}
		if env.Type != "control_response" || env.Response.Subtype != "success" || len(env.Response.Response.Models) == 0 {
			continue
		}
		defaultResolved := ""
		for _, m := range env.Response.Response.Models {
			if strings.EqualFold(strings.TrimSpace(m.Value), "default") {
				defaultResolved = strings.TrimSpace(m.ResolvedModel)
				break
			}
		}
		byID := map[string]int{}
		out := make([]ModelOption, 0, len(env.Response.Response.Models))
		for _, m := range env.Response.Response.Models {
			val := strings.TrimSpace(m.Value)
			if val == "" || m.Disabled || strings.EqualFold(val, "default") {
				continue
			}
			resolved := strings.TrimSpace(m.ResolvedModel)
			id := cmp.Or(resolved, val)
			lowID := strings.ToLower(id)
			var aliases []string
			if !strings.EqualFold(val, id) {
				aliases = []string{val}
			}
			var efforts []string
			if m.SupportsEffort {
				for _, ef := range m.SupportedEffortLevels {
					ef = strings.ToLower(strings.TrimSpace(ef))
					if ef != "" && !slices.Contains(efforts, ef) {
						efforts = append(efforts, ef)
					}
				}
				sortEfforts(efforts)
			}
			label := claudeVersionLabel(m.DisplayName, m.Description, id)
			isDef := defaultResolved != "" && (strings.EqualFold(resolved, defaultResolved) || strings.EqualFold(id, defaultResolved))
			if idx, exists := byID[lowID]; exists {
				existing := &out[idx]
				for _, al := range aliases {
					if !OptionMatchesID(*existing, al) {
						existing.Aliases = append(existing.Aliases, al)
					}
				}
				if isDef {
					existing.Default = true
				}
				if m.SupportsFastMode {
					existing.SupportsFast = true
				}
				if len(existing.Efforts) == 0 && len(efforts) > 0 {
					existing.Efforts = efforts
				}
				if existing.Description == "" && strings.TrimSpace(m.Description) != "" {
					existing.Description = strings.TrimSpace(m.Description)
				}
				if !hasDigit(existing.Label) && hasDigit(label) {
					existing.Label = label
				}
				continue
			}
			byID[lowID] = len(out)
			out = append(out, ModelOption{
				ID:           id,
				Label:        label,
				Aliases:      aliases,
				Description:  strings.TrimSpace(m.Description),
				Efforts:      efforts,
				Default:      isDef,
				SupportsFast: m.SupportsFastMode,
			})
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

// claudeVersionLabel 优先从 description 前段（如 "Opus 5.5 · ..."）或 resolvedModel 提取带版本号的展示名。
func claudeVersionLabel(displayName, description, id string) string {
	disp := strings.TrimSpace(displayName)
	desc := strings.TrimSpace(description)
	if desc != "" {
		head := strings.TrimSpace(strings.Split(desc, "·")[0])
		if head != "" && len(head) <= 32 && hasDigit(head) {
			if disp == "" || strings.HasPrefix(strings.ToLower(head), strings.ToLower(disp)) {
				return head
			}
		}
	}
	if lbl := formatClaudeModelID(id); lbl != "" && hasDigit(lbl) {
		return lbl
	}
	if disp != "" {
		return disp
	}
	return id
}

func hasDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

// formatClaudeModelID 将 claude-opus-5-5 / claude-fable-5-1 转成 "Opus 5.5" / "Fable 5.1"。
func formatClaudeModelID(id string) string {
	low := strings.ToLower(strings.TrimSpace(id))
	rest, ok := strings.CutPrefix(low, "claude-")
	if !ok || rest == "" {
		return ""
	}
	parts := strings.Split(rest, "-")
	if len(parts) < 2 {
		return ""
	}
	family := parts[0]
	if family == "" {
		return ""
	}
	family = strings.ToUpper(family[:1]) + family[1:]
	var nums []string
	i := 1
	for i < len(parts) && isNumericSegment(parts[i]) {
		// 跳过 8 位日期后缀（如 20251001）
		if len(parts[i]) >= 8 {
			break
		}
		nums = append(nums, parts[i])
		i++
	}
	if len(nums) == 0 {
		return ""
	}
	return family + " " + strings.Join(nums, ".")
}

func isNumericSegment(s string) bool {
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

func isCleanClaudeModelID(id string) bool {
	low := strings.ToLower(strings.TrimSpace(id))
	return strings.HasPrefix(low, "claude-") && !strings.Contains(low, "/") && !strings.ContainsAny(low, " \t\r\n")
}

// MergeClaudeUserSettings 将发现的 Claude 模型列表与 `~/.claude/settings.json` 中的默认模型、档位、快速模式和干净的历史 modelSettings 合并。
func MergeClaudeUserSettings(base []ModelOption, homeDir, source string) ModelList {
	models := slices.Clone(base)
	list := ModelList{
		Agent:   "claude",
		Efforts: DefaultEfforts("claude"),
		Source:  source,
	}
	claudeDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if claudeDir == "" && homeDir != "" {
		claudeDir = filepath.Join(homeDir, ".claude")
	}
	var defModel, defEffort string
	var defFast bool
	var histIDs []string
	histEfforts := map[string]string{}
	if claudeDir != "" {
		if raw, err := os.ReadFile(filepath.Join(claudeDir, "settings.json")); err == nil {
			var cfg struct {
				Model         string `json:"model"`
				EffortLevel   string `json:"effortLevel"`
				FastMode      bool   `json:"fastMode"`
				ModelSettings map[string]struct {
					EffortLevel string `json:"effortLevel"`
				} `json:"modelSettings"`
			}
			if json.Unmarshal(raw, &cfg) == nil {
				defModel = strings.TrimSpace(cfg.Model)
				defEffort = strings.ToLower(strings.TrimSpace(cfg.EffortLevel))
				defFast = cfg.FastMode
				for k, v := range cfg.ModelSettings {
					id := strings.TrimSpace(k)
					if !isCleanClaudeModelID(id) {
						continue
					}
					histIDs = append(histIDs, id)
					if ef := strings.ToLower(strings.TrimSpace(v.EffortLevel)); ef != "" {
						histEfforts[strings.ToLower(id)] = ef
					}
				}
			}
		}
	}
	// 对 modelSettings 收集到的历史官方模型按版本号降序稳定排序
	slices.SortFunc(histIDs, compareClaudeModelVersionDesc)

	if defModel != "" {
		matched := false
		for i := range models {
			if OptionMatchesID(models[i], defModel) {
				for j := range models {
					models[j].Default = false
				}
				models[i].Default = true
				if defEffort != "" {
					models[i].DefaultEffort = defEffort
				}
				matched = true
				break
			}
		}
		if !matched {
			for j := range models {
				models[j].Default = false
			}
			lbl := defModel
			if source == "cli" {
				if formatted := formatClaudeModelID(defModel); formatted != "" {
					lbl = formatted
				}
			}
			models = append([]ModelOption{{
				ID:            defModel,
				Label:         lbl,
				Efforts:       slices.Clone(claudeEfforts),
				DefaultEffort: defEffort,
				Default:       true,
				FastUnknown:   true,
			}}, models...)
		}
	}

	// 仅在 CLI 探测来源下追加历史 modelSettings 模型，保持静态兜底列表精简与既有单测稳定
	if source == "cli" {
		for _, id := range histIDs {
			exists := false
			for i := range models {
				if OptionMatchesID(models[i], id) {
					if ef := histEfforts[strings.ToLower(id)]; ef != "" && models[i].DefaultEffort == "" {
						models[i].DefaultEffort = ef
					}
					exists = true
					break
				}
			}
			if !exists {
				lbl := cmp.Or(formatClaudeModelID(id), id)
				models = append(models, ModelOption{
					ID:            id,
					Label:         lbl,
					Efforts:       slices.Clone(claudeEfforts),
					DefaultEffort: histEfforts[strings.ToLower(id)],
					FastUnknown:   true,
				})
			}
		}
	}

	list.Models = models
	list.DefaultEffort = defEffort
	list.DefaultFast = defFast
	for _, opt := range models {
		if opt.Default {
			list.DefaultModel = opt.ID
			if opt.DefaultEffort != "" && list.DefaultEffort == "" {
				list.DefaultEffort = opt.DefaultEffort
			}
			list.SupportsFast = opt.SupportsFast
			break
		}
	}
	if list.DefaultModel == "" && defModel != "" {
		list.DefaultModel = defModel
	}
	if !list.SupportsFast && list.DefaultModel == "" {
		for _, opt := range models {
			if opt.SupportsFast {
				list.SupportsFast = true
				break
			}
		}
	}
	return list
}

func compareClaudeModelVersionDesc(a, b string) int {
	va, vb := claudeVersionTuple(a), claudeVersionTuple(b)
	for i := 0; i < len(va) && i < len(vb); i++ {
		if va[i] != vb[i] {
			return vb[i] - va[i]
		}
	}
	if len(va) != len(vb) {
		return len(vb) - len(va)
	}
	return strings.Compare(strings.ToLower(a), strings.ToLower(b))
}

func claudeVersionTuple(id string) []int {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(id)), "-")
	var nums []int
	for _, p := range parts {
		if isNumericSegment(p) && len(p) < 8 {
			if n, err := strconv.Atoi(p); err == nil {
				nums = append(nums, n)
			}
		}
	}
	return nums
}

// ClaudeModels 返回 Claude 官方稳定别名，并结合 `~/.claude/settings.json` 中的当前默认模型标注 Default。
func ClaudeModels(homeDir string) ModelList {
	presets := []ModelOption{
		{ID: "opus", Label: "Opus", Efforts: slices.Clone(claudeEfforts), SupportsFast: true},
		{ID: "sonnet", Label: "Sonnet", Efforts: slices.Clone(claudeEfforts)},
		{ID: "haiku", Label: "Haiku", Efforts: slices.Clone(claudeEfforts)},
		{ID: "fable", Label: "Fable", Efforts: slices.Clone(claudeEfforts), SupportsFast: true},
	}
	return MergeClaudeUserSettings(presets, homeDir, "static")
}

// ParseGrokModels 解析 `grok models` 输出，仅提取 `Available models:` 下方的缩进行。
// 合并 Cursor 后的 2.x 每行以 `- ` 或 `* `（当前默认）开头，另有一项 `default` 是 Auto 路由。
func ParseGrokModels(out string) []ModelOption {
	inList := false
	var outModels []ModelOption
	seen := map[string]bool{}
	for _, rawLine := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if strings.EqualFold(trimmed, "Available models:") {
			inList = true
			continue
		}
		if !inList {
			continue
		}
		if trimmed == "" {
			if len(outModels) > 0 {
				break
			}
			continue
		}
		if !strings.HasPrefix(rawLine, " ") && !strings.HasPrefix(rawLine, "\t") {
			break
		}
		item := trimmed
		if strings.HasPrefix(item, "* ") || strings.HasPrefix(item, "- ") || item == "*" || item == "-" {
			item = strings.TrimSpace(item[1:])
		}
		isDef := false
		if strings.HasSuffix(item, "(default)") {
			isDef = true
			item = strings.TrimSpace(strings.TrimSuffix(item, "(default)"))
		}
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		opt := ModelOption{
			ID:      item,
			Label:   item,
			Efforts: slices.Clone(grokEfforts),
			Default: isDef,
		}
		if item == "default" {
			// Auto 由服务端选模型，没有可选的思考深度
			opt.Label, opt.Efforts = "Auto", nil
		}
		outModels = append(outModels, opt)
	}
	return outModels
}

// GrokHome 是 grok 的数据目录，设了 GROK_HOME 时用它。
func GrokHome(homeDir string) string {
	if dir := strings.TrimSpace(os.Getenv("GROK_HOME")); dir != "" {
		return dir
	}
	return filepath.Join(homeDir, ".grok")
}

// grokEffortParams 是模型目录里表示思考深度的参数名，各家模型叫法不同。
var grokEffortParams = map[string]bool{"reasoning_effort": true, "reasoning": true, "effort": true}

// ParseGrokModelsCache 解析 Grok 2.x 的模型目录缓存（agent-host/models_cache.json，来自 Cursor 的
// AvailableModels）：每个模型带参数定义，思考深度和快速模式按模型给出。按键名顺序即选择器顺序。
func ParseGrokModelsCache(raw []byte) []ModelOption {
	type enumValue struct {
		Value string `json:"value"`
	}
	var doc struct {
		Models map[string]struct {
			Name          string `json:"name"`
			DisplayName   string `json:"clientDisplayName"`
			SupportsAgent *bool  `json:"supportsAgent"`
			Params        []struct {
				ID   string `json:"id"`
				Type struct {
					Enum *struct {
						Values []enumValue `json:"values"`
					} `json:"enumParameter"`
					Bool *struct {
						Values []enumValue `json:"values"`
					} `json:"booleanParameter"`
				} `json:"parameterType"`
			} `json:"parameterDefinitions"`
		} `json:"models"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	keys := make([]string, 0, len(doc.Models))
	for k := range doc.Models {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var out []ModelOption
	seen := map[string]bool{}
	for _, k := range keys {
		m := doc.Models[k]
		id := strings.TrimSpace(m.Name)
		if id == "" || seen[id] || (m.SupportsAgent != nil && !*m.SupportsAgent) {
			continue
		}
		seen[id] = true
		opt := ModelOption{ID: id, Label: cmp.Or(strings.TrimSpace(cleanZeroWidth(m.DisplayName)), id)}
		if id == "default" {
			opt.Label = "Auto"
		}
		for _, p := range m.Params {
			switch {
			case grokEffortParams[p.ID] && p.Type.Enum != nil:
				for _, v := range p.Type.Enum.Values {
					if v.Value != "" && !slices.Contains(opt.Efforts, v.Value) {
						opt.Efforts = append(opt.Efforts, v.Value)
					}
				}
			case p.ID == "fast" && p.Type.Bool != nil:
				opt.SupportsFast = true
			}
		}
		out = append(out, opt)
	}
	return out
}

// splitGrokModelSpec 拆开 config.toml 里带参数的模型名：grok-4.7[fast=true] → grok-4.7 和参数表。
func splitGrokModelSpec(spec string) (string, map[string]string) {
	spec = strings.TrimSpace(spec)
	i := strings.Index(spec, "[")
	if i < 0 || !strings.HasSuffix(spec, "]") {
		return spec, nil
	}
	params := map[string]string{}
	for _, kv := range strings.Split(spec[i+1:len(spec)-1], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			params[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return strings.TrimSpace(spec[:i]), params
}

// GrokModels 读 Grok 2.x 的模型目录缓存和 config.toml 的默认模型；缓存没有或读不出时 Models 为空，
// 由调用方退回 `grok models`。
func GrokModels(homeDir string) ModelList {
	list := ModelList{Agent: "grok", Efforts: DefaultEfforts("grok"), Source: "cache"}
	home := GrokHome(homeDir)
	raw, err := os.ReadFile(filepath.Join(home, "agent-host", "models_cache.json"))
	if err != nil {
		return list
	}
	list.Models = ParseGrokModelsCache(raw)
	var cfg struct {
		Models struct {
			Default       string `toml:"default"`
			DefaultEffort string `toml:"default_reasoning_effort"`
		} `toml:"models"`
	}
	toml.DecodeFile(filepath.Join(home, "config.toml"), &cfg)
	base, params := splitGrokModelSpec(cfg.Models.Default)
	list.DefaultEffort = strings.ToLower(strings.TrimSpace(cfg.Models.DefaultEffort))
	list.DefaultFast = params["fast"] == "true"
	for i := range list.Models {
		if base != "" && OptionMatchesID(list.Models[i], base) {
			list.Models[i].Default = true
			list.Models[i].DefaultEffort = list.DefaultEffort
			list.DefaultModel = list.Models[i].ID
			list.SupportsFast = list.Models[i].SupportsFast
		}
	}
	return list
}

// ParseOpenCodeModels 解析 `opencode models --standalone` 输出（每行一个 provider/model）。
func ParseOpenCodeModels(out string) []ModelOption {
	var models []ModelOption
	seen := map[string]bool{}
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.ContainsAny(line, " \t") {
			continue
		}
		prov, mid, ok := strings.Cut(line, "/")
		if !ok || prov == "" || mid == "" {
			continue
		}
		if seen[line] {
			continue
		}
		seen[line] = true
		models = append(models, ModelOption{ID: line, Label: line})
	}
	return models
}

// EnrichOpenCodeModels 用 opencode.db 的 models-dev catalog 元信息与用户 opencode.json 默认配置
// 补全 `opencode models` 返回的模型显示名、思考档位（variants）与默认标记。
func EnrichOpenCodeModels(models []ModelOption, catalog map[string]OpenCodeModelMeta, configDir, source string) ModelList {
	list := ModelList{Agent: "opencode", Efforts: DefaultEfforts("opencode"), Source: source}
	defModel, defEffort := ReadOpenCodeDefaultModel(configDir)
	list.DefaultModel = defModel
	list.DefaultEffort = defEffort
	out := make([]ModelOption, 0, len(models))
	hasDef := false
	for _, m := range models {
		opt := m
		if meta, ok := LookupOpenCodeCatalogMeta(catalog, opt.ID); ok {
			if meta.Name != "" {
				prov, _, _ := strings.Cut(opt.ID, "/")
				if prov != "" && prov != "opencode" {
					opt.Label = meta.Name + " (" + prov + ")"
				} else {
					opt.Label = meta.Name
				}
			}
			if len(meta.Variants) > 0 {
				opt.Efforts = slices.Clone(meta.Variants)
			}
		}
		if defModel != "" && OptionMatchesID(opt, defModel) {
			opt.Default = true
			if defEffort != "" {
				opt.DefaultEffort = defEffort
			}
			list.DefaultModel = opt.ID
			hasDef = true
		}
		out = append(out, opt)
	}
	if defModel != "" && !hasDef {
		opt := ModelOption{ID: defModel, Label: defModel, Default: true, DefaultEffort: defEffort}
		if meta, ok := LookupOpenCodeCatalogMeta(catalog, defModel); ok {
			if meta.Name != "" {
				prov, _, _ := strings.Cut(defModel, "/")
				if prov != "" && prov != "opencode" {
					opt.Label = meta.Name + " (" + prov + ")"
				} else {
					opt.Label = meta.Name
				}
			}
			if len(meta.Variants) > 0 {
				opt.Efforts = slices.Clone(meta.Variants)
			}
		}
		out = append([]ModelOption{opt}, out...)
	}
	list.Models = out
	return list
}

// DisplayModels 返回用于启动器展示的模型列表。
func DisplayModels(list ModelList) []ModelOption {
	return list.Models
}

// OptionMatchesID 判断给定模型选项是否匹配指定模型 ID（含兼容旧短别名）。
func OptionMatchesID(opt ModelOption, id string) bool {
	want := strings.TrimSpace(id)
	if want == "" {
		return false
	}
	if strings.EqualFold(opt.ID, want) {
		return true
	}
	for _, al := range opt.Aliases {
		if strings.EqualFold(al, want) {
			return true
		}
	}
	return false
}

// FindDisplayModel 在展示目录中按 ID（或别名）查找对应模型项。
func FindDisplayModel(list ModelList, id string) *ModelOption {
	models := DisplayModels(list)
	want := strings.TrimSpace(id)
	if want == "" {
		return nil
	}
	for i := range models {
		if OptionMatchesID(models[i], want) {
			return &models[i]
		}
	}
	return nil
}

// OptionSupportsFast 报告在指定模型下是否支持快速模式；opt 为空时按目录整体的能力。
func OptionSupportsFast(list ModelList, opt *ModelOption, effort string) bool {
	if opt == nil {
		return list.SupportsFast
	}
	return opt.SupportsFast
}

// ResolveLaunchModel 将界面选择的模型、档位与快速模式解析为实际传给 daemon/CLI 的 agent.Model。
// Grok 的快速模式要写在模型名上：没选模型时用目录的默认模型。
func ResolveLaunchModel(agentName string, list ModelList, selID, effort string, fast *bool) Model {
	selID = strings.TrimSpace(selID)
	effort = strings.ToLower(strings.TrimSpace(effort))
	if NormalizeName(agentName) == "grok" && selID == "" && fast != nil {
		selID = strings.TrimSpace(list.DefaultModel)
		if selID == "" {
			fast = nil
		}
	}
	if NormalizeName(agentName) == "opencode" && selID == "" && effort != "" {
		selID = strings.TrimSpace(list.DefaultModel)
		if selID == "" {
			effort = ""
		}
	}
	m := Model{Name: selID, Effort: effort}
	if fast != nil {
		v := *fast
		m.Fast = &v
	}
	return m
}

// MatchModelSelection 将已保存或传入的 Model 反解为展示模型 ID、档位与快速模式态（兼容旧短别名）。
func MatchModelSelection(list ModelList, m Model) (selID, effort string, fast *bool) {
	selID = strings.TrimSpace(m.Name)
	effort = strings.ToLower(strings.TrimSpace(m.Effort))
	if m.Fast != nil {
		v := *m.Fast
		fast = &v
	}
	if selID == "" {
		return selID, effort, fast
	}
	for _, opt := range DisplayModels(list) {
		if OptionMatchesID(opt, selID) {
			return opt.ID, effort, fast
		}
	}
	return selID, effort, fast
}

func cleanZeroWidth(s string) string {
	return strings.NewReplacer("\u200b", "", "\u200c", "", "\u200d", "", "\ufeff", "").Replace(s)
}
