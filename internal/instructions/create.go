package instructions

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"posse/internal/skills"
)

// CreateKind 是工作区支持新建的指令/规则模板种类。
type CreateKind string

const (
	KindAgentsMD      CreateKind = "agents_md"
	KindClaudeMD      CreateKind = "claude_md"
	KindClaudeLocalMD CreateKind = "claude_local_md"
	KindGeminiMD      CreateKind = "gemini_md"
	KindClaudeRule    CreateKind = "claude_rule"
	KindGrokRule      CreateKind = "grok_rule"
	KindAgentsRule    CreateKind = "agents_rule"
)

// Template 描述一种可新建的指令文件模板及其生效 agent 列表。
type Template struct {
	Kind      CreateKind
	RelPath   string // 固定文件名模板为相对路径；规则目录模板为目录前缀（含末尾斜杠）
	NeedsName bool
	Agents    []skills.Agent
}

// Templates 按推荐顺序返回所有可新建的项目指令模板，覆盖 5 家 agent。
func Templates() []Template {
	return []Template{
		{Kind: KindAgentsMD, RelPath: "AGENTS.md", Agents: []skills.Agent{skills.Codex, skills.Grok, skills.Antigravity, skills.OpenCode}},
		{Kind: KindClaudeMD, RelPath: "CLAUDE.md", Agents: []skills.Agent{skills.Claude, skills.Grok, skills.OpenCode}},
		{Kind: KindClaudeLocalMD, RelPath: "CLAUDE.local.md", Agents: []skills.Agent{skills.Claude, skills.Grok}},
		{Kind: KindGeminiMD, RelPath: "GEMINI.md", Agents: []skills.Agent{skills.Antigravity}},
		{Kind: KindClaudeRule, RelPath: ".claude/rules/", NeedsName: true, Agents: []skills.Agent{skills.Claude, skills.Grok}},
		{Kind: KindGrokRule, RelPath: ".grok/rules/", NeedsName: true, Agents: []skills.Agent{skills.Grok}},
		{Kind: KindAgentsRule, RelPath: ".agents/rules/", NeedsName: true, Agents: []skills.Agent{skills.Antigravity}},
	}
}

// ExistsError 表示目标指令文件已存在，不覆盖。
type ExistsError string

func (e ExistsError) Error() string { return string(e) + " already exists" }

var ruleNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func trimMDExt(s string) string {
	if strings.EqualFold(filepath.Ext(s), ".md") {
		return s[:len(s)-3]
	}
	return s
}

// ValidRuleName 校验规则文件名（不含路径分隔符与 ..，可省略大小写不敏感的 .md 后缀）。
func ValidRuleName(raw string) bool {
	s := trimMDExt(strings.TrimSpace(raw))
	if s == "" || strings.Contains(s, "..") {
		return false
	}
	return ruleNameRe.MatchString(s)
}

// TargetPath 计算新建指令文件的目标路径；参数非法时返回错误。
func TargetPath(dir string, kind CreateKind, ruleName string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("workspace directory is empty")
	}
	switch kind {
	case KindAgentsMD:
		return filepath.Join(dir, "AGENTS.md"), nil
	case KindClaudeMD:
		return filepath.Join(dir, "CLAUDE.md"), nil
	case KindClaudeLocalMD:
		return filepath.Join(dir, "CLAUDE.local.md"), nil
	case KindGeminiMD:
		return filepath.Join(dir, "GEMINI.md"), nil
	case KindClaudeRule, KindGrokRule, KindAgentsRule:
		if !ValidRuleName(ruleName) {
			return "", errors.New("invalid rule filename")
		}
		base := trimMDExt(strings.TrimSpace(ruleName)) + ".md"
		var sub string
		switch kind {
		case KindClaudeRule:
			sub = filepath.Join(".claude", "rules")
		case KindGrokRule:
			sub = filepath.Join(".grok", "rules")
		case KindAgentsRule:
			sub = filepath.Join(".agents", "rules")
		}
		return filepath.Join(dir, sub, base), nil
	default:
		return "", fmt.Errorf("unknown instruction template: %s", kind)
	}
}

// Create 在工作区创建指令或规则文件；若已存在返回 ExistsError，不覆盖原文件。
func Create(dir string, kind CreateKind, ruleName string) (string, error) {
	target, err := TargetPath(dir, kind, ruleName)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(target); err == nil {
		return "", ExistsError(target)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	title := strings.TrimSuffix(filepath.Base(target), filepath.Ext(target))
	content := "# " + title + "\n\n"
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", ExistsError(target)
		}
		return "", err
	}
	_, werr := f.WriteString(content)
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(target)
		return "", err
	}
	return target, nil
}
