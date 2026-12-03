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

// ModelVariant 描述某个展示模型组对应的真实 CLI 模型 ID（主要用于 Cursor 聚合变体反查）。
type ModelVariant struct {
	ID     string `json:"id"`
	Effort string `json:"effort,omitempty"` // 空表示该模型不带档位后缀的变体
	Fast   bool   `json:"fast,omitempty"`
}

// ModelOption 描述某家 agent 的一个可选模型及其支持的思考深度与快速模式能力。
type ModelOption struct {
	ID            string         `json:"id"`
	Label         string         `json:"label"`
	Aliases       []string       `json:"aliases,omitempty"` // 兼容旧短别名（如 Claude 的 "opus"）
	Description   string         `json:"description,omitempty"`
	Efforts       []string       `json:"efforts,omitempty"`
	DefaultEffort string         `json:"defaultEffort,omitempty"`
	Default       bool           `json:"default,omitempty"`
	SupportsFast  bool           `json:"supportsFast,omitempty"`
	FastUnknown   bool           `json:"fastUnknown,omitempty"` // 仅从配置文件补入、未由目录探明快速能力的条目
	Variants      []ModelVariant `json:"variants,omitempty"`
}

// ModelList 是本机发现的某家 agent 可用模型与兜底思考深度列表。
type ModelList struct {
	Agent         string        `json:"agent"`
	Models        []ModelOption `json:"models,omitempty"`
	Groups        []ModelOption `json:"groups,omitempty"` // Cursor 等按系列聚合后的展示目录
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
	effortOrder    = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"}
	agyEfforts     = []string{"low", "medium", "high", "xhigh", "max"}
	claudeEfforts  = []string{"low", "medium", "high", "xhigh", "max"}
	codexEfforts   = []string{"low", "medium", "high", "xhigh", "max", "ultra"}
	grokEfforts    = []string{"low", "medium", "high", "xhigh"}
	agyEffortLabel = map[string]string{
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
	if n == "agy" {
		return "antigravity"
	}
	return n
}

// DefaultEfforts 返回某家 agent 在使用自定义模型或未指定模型时可选的思考深度列表。
// cursor 不提供独立思考深度，返回 nil。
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

// ParseCursorModels 解析 `cursor-agent models` 输出为平铺列表，清理零宽字符并跳过标题行。
func ParseCursorModels(out string) []ModelOption {
	var models []ModelOption
	seen := map[string]bool{}
	for _, rawLine := range strings.Split(out, "\n") {
		line := cleanZeroWidth(strings.TrimSpace(rawLine))
		if line == "" || strings.EqualFold(line, "Available models") {
			continue
		}
		id, label, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		id = strings.TrimSpace(id)
		label = strings.TrimSpace(label)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		isDef := strings.HasSuffix(strings.ToLower(label), "(default)")
		models = append(models, ModelOption{
			ID:      id,
			Label:   label,
			Default: isDef,
		})
	}
	return models
}

// cursorEffortSuffixes 按长后缀优先顺序排列，避免 -high 在 -xhigh / -extra-high 之前误匹配。
var cursorEffortSuffixes = []struct {
	suffix string
	effort string
}{
	{"-extra-high", "xhigh"},
	{"-minimal", "minimal"},
	{"-medium", "medium"},
	{"-xhigh", "xhigh"},
	{"-none", "none"},
	{"-high", "high"},
	{"-low", "low"},
	{"-max", "max"},
}

// splitCursorVariant 将 Cursor 平铺模型 ID 拆解为聚合组 ID、规范化档位与是否快速变体。
// 支持末尾 -fast、全量档位后缀以及倒装 -<effort>-thinking（归一为 <base>-thinking）。
func splitCursorVariant(id string) (groupID, effort string, fast bool) {
	cur := strings.TrimSpace(id)
	low := strings.ToLower(cur)
	if strings.HasSuffix(low, "-fast") && len(cur) > len("-fast") {
		fast = true
		cur = cur[:len(cur)-len("-fast")]
		low = low[:len(low)-len("-fast")]
	}
	// 倒装后缀：如 claude-4.6-opus-high-thinking -> group=claude-4.6-opus-thinking, effort=high
	thinking := false
	if strings.HasSuffix(low, "-thinking") && len(cur) > len("-thinking") {
		withoutThink := cur[:len(cur)-len("-thinking")]
		lowWithout := low[:len(low)-len("-thinking")]
		for _, s := range cursorEffortSuffixes {
			if strings.HasSuffix(lowWithout, s.suffix) && len(withoutThink) > len(s.suffix) {
				effort = s.effort
				cur = withoutThink[:len(withoutThink)-len(s.suffix)] + "-thinking"
				thinking = true
				break
			}
		}
	}
	if !thinking {
		for _, s := range cursorEffortSuffixes {
			if strings.HasSuffix(low, s.suffix) && len(cur) > len(s.suffix) {
				effort = s.effort
				cur = cur[:len(cur)-len(s.suffix)]
				break
			}
		}
	}
	return cur, effort, fast
}

// GroupCursorModels 将 Cursor 平铺模型列表按系列聚合成展示组，保留精确变体映射供启动反查。
// 绝不合成不存在的裸基础 ID；组内默认档位从真实变体推导，确保任何选择都映射到有效变体。
func GroupCursorModels(flat []ModelOption) []ModelOption {
	if len(flat) == 0 {
		return nil
	}
	type groupAcc struct {
		opt          ModelOption
		rawLabels    []string
		rawEfforts   []string
		rawIsDefault bool
	}
	var order []string
	byGroup := map[string]*groupAcc{}
	for _, m := range flat {
		gid, ef, fast := splitCursorVariant(m.ID)
		acc, ok := byGroup[gid]
		if !ok {
			acc = &groupAcc{opt: ModelOption{ID: gid}}
			byGroup[gid] = acc
			order = append(order, gid)
		}
		acc.opt.Variants = append(acc.opt.Variants, ModelVariant{ID: m.ID, Effort: ef, Fast: fast})
		acc.rawLabels = append(acc.rawLabels, m.Label)
		acc.rawEfforts = append(acc.rawEfforts, ef)
		if m.Default {
			acc.opt.Default = true
			acc.rawIsDefault = true
		}
		if ef != "" && !slices.Contains(acc.opt.Efforts, ef) {
			acc.opt.Efforts = append(acc.opt.Efforts, ef)
		}
		if fast {
			acc.opt.SupportsFast = true
		}
	}

	out := make([]ModelOption, 0, len(order))
	for _, gid := range order {
		acc := byGroup[gid]
		opt := acc.opt
		if len(opt.Efforts) > 1 {
			sortEfforts(opt.Efforts)
		}
		// 单变体且非快速/无档位时直接使用其原 ID 与去 (default) 后的清晰标签
		if len(opt.Variants) == 1 && !opt.Variants[0].Fast && len(opt.Efforts) == 0 {
			opt.ID = opt.Variants[0].ID
			opt.Label = cleanCursorGroupLabel(acc.rawLabels[0])
			out = append(out, opt)
			continue
		}
		opt.DefaultEffort = pickCursorDefaultEffort(opt.Variants, acc.rawLabels)
		opt.Label = pickCursorGroupLabel(gid, acc.rawLabels)
		out = append(out, opt)
	}
	return out
}

func pickCursorDefaultEffort(variants []ModelVariant, labels []string) string {
	// 1. 存在无后缀基础变体（Effort == "" 且非 fast），默认即 ""
	for _, v := range variants {
		if v.Effort == "" && !v.Fast {
			return ""
		}
	}
	for _, v := range variants {
		if v.Effort == "" {
			return ""
		}
	}
	// 2. 显示名去除 (NO ZDR) / (default) 后不含档位词的非 fast 变体视为该组默认档位
	for i, v := range variants {
		if v.Fast {
			continue
		}
		if i < len(labels) && !cursorLabelHasEffortWord(labels[i]) {
			return v.Effort
		}
	}
	// 3. 优先 medium，再 high，最后首变体
	for _, want := range []string{"medium", "high"} {
		for _, v := range variants {
			if v.Effort == want && !v.Fast {
				return want
			}
		}
	}
	if len(variants) > 0 {
		return variants[0].Effort
	}
	return ""
}

func cursorLabelHasEffortWord(label string) bool {
	s := stripCursorLabelParens(label)
	fields := strings.Fields(strings.ToLower(s))
	for i, f := range fields {
		switch f {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max":
			return true
		case "extra":
			if i+1 < len(fields) && fields[i+1] == "high" {
				return true
			}
		}
	}
	return false
}

func stripCursorLabelParens(label string) string {
	s := strings.TrimSpace(label)
	for {
		low := strings.ToLower(s)
		switch {
		case strings.HasSuffix(low, "(default)"):
			s = strings.TrimSpace(s[:len(s)-len("(default)")])
		case strings.HasSuffix(low, "(no zdr)"):
			s = strings.TrimSpace(s[:len(s)-len("(no zdr)")])
		default:
			return s
		}
	}
}

func cleanCursorGroupLabel(label string) string {
	s := strings.TrimSpace(label)
	if strings.HasSuffix(strings.ToLower(s), "(default)") {
		s = strings.TrimSpace(s[:len(s)-len("(default)")])
	}
	// 保留 (NO ZDR) 后缀（若存在）
	suffix := ""
	if strings.HasSuffix(strings.ToLower(s), "(no zdr)") {
		suffix = " " + s[len(s)-len("(no zdr)"):]
		s = strings.TrimSpace(s[:len(s)-len("(no zdr)")])
	}
	// 规整多余空格
	fields := strings.Fields(s)
	// 从末尾剥离 Fast 及档位词（保留 Thinking）
	stripTail := func(fs []string) []string {
		for len(fs) > 1 {
			last := strings.ToLower(fs[len(fs)-1])
			if last == "fast" {
				fs = fs[:len(fs)-1]
				continue
			}
			if len(fs) >= 2 && strings.ToLower(fs[len(fs)-2]) == "extra" && last == "high" {
				fs = fs[:len(fs)-2]
				continue
			}
			if last == "none" || last == "minimal" || last == "low" || last == "medium" || last == "high" || last == "xhigh" || last == "max" {
				fs = fs[:len(fs)-1]
				continue
			}
			break
		}
		return fs
	}
	// 若以 Thinking 结尾，先暂存再剥离 Thinking 前的档位词（如 "Claude Opus 5 1M Extra High Thinking"）
	tailThinking := ""
	if len(fields) > 1 && strings.EqualFold(fields[len(fields)-1], "fast") {
		fields = fields[:len(fields)-1]
	}
	if len(fields) > 1 && strings.EqualFold(fields[len(fields)-1], "thinking") {
		tailThinking = " " + fields[len(fields)-1]
		fields = fields[:len(fields)-1]
	}
	fields = stripTail(fields)
	return strings.TrimSpace(strings.Join(fields, " ") + tailThinking + suffix)
}

func pickCursorGroupLabel(gid string, labels []string) string {
	best := ""
	for _, raw := range labels {
		c := cleanCursorGroupLabel(raw)
		if c == "" {
			continue
		}
		if best == "" || len(c) < len(best) {
			best = c
		}
	}
	if best != "" {
		return best
	}
	return gid
}

// DisplayModels 返回用于启动器展示的模型列表（有聚合 Groups 时优先 Groups，否则 Models）。
func DisplayModels(list ModelList) []ModelOption {
	if len(list.Groups) > 0 {
		return list.Groups
	}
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

// FindDisplayModel 在展示目录中按 ID（或别名 / Cursor 变体 ID）查找对应模型项。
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
		for _, v := range models[i].Variants {
			if strings.EqualFold(v.ID, want) {
				return &models[i]
			}
		}
	}
	return nil
}

// OptionSupportsFast 报告在指定模型与档位下是否支持快速模式。
// 对带 Variants 的聚合模型（Cursor），按 (effectiveEffort, Fast: true) 精确检查是否存在对应变体。
func OptionSupportsFast(list ModelList, opt *ModelOption, effort string) bool {
	if opt == nil {
		return list.SupportsFast
	}
	if len(opt.Variants) > 0 {
		eff := strings.ToLower(strings.TrimSpace(effort))
		if eff == "" {
			eff = opt.DefaultEffort
		}
		for _, v := range opt.Variants {
			if v.Effort == eff && v.Fast {
				return true
			}
		}
		return false
	}
	return opt.SupportsFast
}

// ResolveLaunchModel 将界面选择的模型、档位与快速模式解析为实际传给 daemon/CLI 的 agent.Model。
// 对 Cursor：若显式传入的是平铺变体 ID（非组 ID）且未附加档位/快速覆写，原样保留该变体 ID；
// 传入组 ID 时反查真实变体 ID 并返回 Model{Name: variantID}，绝不拼出不存在的裸基础 ID。
func ResolveLaunchModel(agentName string, list ModelList, selID, effort string, fast *bool) Model {
	name := NormalizeName(agentName)
	selID = strings.TrimSpace(selID)
	effort = strings.ToLower(strings.TrimSpace(effort))
	if name == "cursor" {
		lookupID := selID
		if lookupID == "" {
			if effort == "" && fast == nil {
				return Model{}
			}
			// 主机默认 Cursor 模型组支持档位/快速覆写时，按 DefaultModel 组反查真实变体 ID
			lookupID = strings.TrimSpace(list.DefaultModel)
			if lookupID == "" {
				return Model{}
			}
		}
		models := DisplayModels(list)
		// 1. 精确命中展示组 ID（含裸 ID 兼组 ID 的情况，如 gpt-5.3-codex）
		var opt *ModelOption
		for i := range models {
			if OptionMatchesID(models[i], lookupID) {
				opt = &models[i]
				break
			}
		}
		// 2. 未直接命中组 ID：检查是否是某个真实平铺变体 ID
		if opt == nil {
			for i := range models {
				for _, v := range models[i].Variants {
					if strings.EqualFold(v.ID, lookupID) {
						// 旧版平铺 ID 直传（未显式覆写档位或快速态）时原样保留
						if selID != "" && effort == "" && fast == nil {
							return Model{Name: v.ID}
						}
						opt = &models[i]
						if effort == "" {
							effort = v.Effort
						}
						if fast == nil {
							vf := v.Fast
							fast = &vf
						}
						break
					}
				}
				if opt != nil {
					break
				}
			}
		}
		if opt == nil || len(opt.Variants) == 0 {
			if selID == "" {
				return Model{}
			}
			return Model{Name: selID}
		}
		eff := effort
		if eff != "" {
			hasEff := false
			for _, v := range opt.Variants {
				if v.Effort == eff {
					hasEff = true
					break
				}
			}
			if !hasEff {
				eff = ""
			}
		}
		if eff == "" {
			eff = opt.DefaultEffort
		}
		wantFast := fast != nil && *fast
		if wantFast {
			for _, v := range opt.Variants {
				if v.Effort == eff && v.Fast {
					return Model{Name: v.ID}
				}
			}
		}
		for _, v := range opt.Variants {
			if v.Effort == eff && !v.Fast {
				return Model{Name: v.ID}
			}
		}
		for _, v := range opt.Variants {
			if v.Effort == eff {
				return Model{Name: v.ID}
			}
		}
		return Model{Name: opt.Variants[0].ID}
	}
	m := Model{Name: selID, Effort: effort}
	if fast != nil {
		v := *fast
		m.Fast = &v
	}
	return m
}

// MatchModelSelection 将已保存或传入的 Model 反解为展示组 ID、档位与快速模式态（兼容旧短别名与 Cursor 变体 ID）。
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
		for _, v := range opt.Variants {
			if strings.EqualFold(v.ID, selID) {
				ef := v.Effort
				if ef == opt.DefaultEffort && opt.DefaultEffort != "" && len(opt.Efforts) <= 1 {
					ef = ""
				}
				var f *bool
				if v.Fast {
					t := true
					f = &t
				}
				return opt.ID, ef, f
			}
		}
	}
	return selID, effort, fast
}

func cleanZeroWidth(s string) string {
	return strings.NewReplacer("\u200b", "", "\u200c", "", "\u200d", "", "\ufeff", "").Replace(s)
}
