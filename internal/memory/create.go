package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ExistsError 表示目标记忆文件已存在，不覆盖原文件。
type ExistsError string

func (e ExistsError) Error() string { return string(e) + " already exists" }

var slugRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func trimMDExt(s string) string {
	if strings.EqualFold(filepath.Ext(s), ".md") {
		return s[:len(s)-3]
	}
	return s
}

// ValidSlug 校验记忆文件短名（仅 ASCII 字母数字和 . _ -，不含路径分隔符或 ..，可省略大小写不敏感的 .md）。
func ValidSlug(raw string) bool {
	s := trimMDExt(strings.TrimSpace(raw))
	if s == "" || strings.Contains(s, "..") {
		return false
	}
	return slugRe.MatchString(s)
}

// CreateClaude 在 Claude 项目的 memory 目录新建主题记忆，写入标准 frontmatter 并追加到 MEMORY.md 索引。
// 若索引写入失败则回滚刚创建的文件，避免残留半成品导致重试报 ExistsError。
func CreateClaude(memoryDir, slug, memType, description string) (string, error) {
	if strings.TrimSpace(memoryDir) == "" {
		return "", errors.New("claude memory directory is empty")
	}
	if !ValidSlug(slug) {
		return "", errors.New("invalid memory filename")
	}
	base := trimMDExt(strings.TrimSpace(slug))
	memType = strings.TrimSpace(memType)
	if memType == "" {
		memType = TypeProject
	}
	if memType != TypeFeedback && memType != TypeProject && memType != TypeUser && memType != TypeReference {
		return "", fmt.Errorf("unknown claude memory type: %s", memType)
	}
	// 与 Claude 自动记忆命名保持一致：若用户没带类型前缀则自动补上 <type>-
	filename := base + ".md"
	prefix := memType + "-"
	if !strings.HasPrefix(strings.ToLower(base), prefix) && !strings.HasPrefix(strings.ToLower(base), memType+"_") {
		filename = prefix + base + ".md"
	}
	target := filepath.Join(memoryDir, filename)
	if _, err := os.Lstat(target); err == nil {
		return "", ExistsError(target)
	}
	if err := os.MkdirAll(memoryDir, 0o755); err != nil {
		return "", err
	}

	desc := strings.TrimSpace(description)
	nameKey := strings.TrimSuffix(filename, ".md")
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("name: " + yamlString(nameKey) + "\n")
	b.WriteString("description: " + yamlString(desc) + "\n")
	b.WriteString("type: " + memType + "\n")
	b.WriteString("---\n\n")
	if desc != "" {
		b.WriteString(desc + "\n")
	}

	if err := writeExclusive(target, b.String()); err != nil {
		return "", err
	}
	if err := appendClaudeIndex(memoryDir, base, filename, desc); err != nil {
		_ = os.Remove(target)
		return "", err
	}
	return target, nil
}

// CreateGrok 在 Grok memory-v2 的 topics 目录新建主题记忆（不修改自动生成的 MEMORY.md）。
func CreateGrok(topicsDir, slug, description string) (string, error) {
	if strings.TrimSpace(topicsDir) == "" {
		return "", errors.New("grok topics directory is empty")
	}
	if !ValidSlug(slug) {
		return "", errors.New("invalid memory filename")
	}
	base := trimMDExt(strings.TrimSpace(slug))
	target := filepath.Join(topicsDir, base+".md")
	if _, err := os.Lstat(target); err == nil {
		return "", ExistsError(target)
	}
	if err := os.MkdirAll(topicsDir, 0o755); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# " + base + "\n")
	if desc := strings.TrimSpace(description); desc != "" {
		b.WriteString(desc + "\n")
	}
	b.WriteString("\n")
	if err := writeExclusive(target, b.String()); err != nil {
		return "", err
	}
	return target, nil
}

// RemoveClaudeIndexLink 删除 Claude 主题记忆后，清理同目录 MEMORY.md 中指向该文件的 Markdown 链接行。
// 仅按 ](target) 精确比对目标文件名（兼容 ./ 前缀与可选标题），不误删描述里括号提到该文件名的其他条目。
func RemoveClaudeIndexLink(memoryDir, filename string) error {
	if memoryDir == "" || filename == "" || strings.EqualFold(filename, "MEMORY.md") {
		return nil
	}
	indexPath := filepath.Join(memoryDir, "MEMORY.md")
	data, err := os.ReadFile(indexPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	lines := strings.Split(string(data), "\n")
	kept := make([]string, 0, len(lines))
	changed := false
	for _, line := range lines {
		if lineLinksToFile(line, filename) {
			changed = true
			continue
		}
		kept = append(kept, line)
	}
	if !changed {
		return nil
	}
	out := strings.Join(kept, "\n")
	return atomicWrite(indexPath, []byte(out))
}

// lineLinksToFile 检查 Markdown 行内是否包含指向 filename 的 ](target) 链接。
func lineLinksToFile(line, filename string) bool {
	rest := line
	for {
		idx := strings.Index(rest, "](")
		if idx < 0 {
			return false
		}
		rest = rest[idx+2:]
		closeIdx := strings.IndexByte(rest, ')')
		if closeIdx < 0 {
			return false
		}
		target := strings.TrimSpace(rest[:closeIdx])
		// 去掉可选标题（例如 feedback-ui.md "UI"）与包裹尖括号
		if sp := strings.IndexAny(target, " \t"); sp > 0 {
			target = target[:sp]
		}
		target = strings.Trim(target, "<>")
		target = strings.TrimPrefix(target, "./")
		if target == filename {
			return true
		}
		rest = rest[closeIdx+1:]
	}
}

func appendClaudeIndex(memoryDir, title, filename, desc string) error {
	indexPath := filepath.Join(memoryDir, "MEMORY.md")
	existing, err := os.ReadFile(indexPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	text := string(existing)
	for _, line := range strings.Split(text, "\n") {
		if lineLinksToFile(line, filename) {
			return nil
		}
	}
	line := "- [" + title + "](" + filename + ")"
	if desc != "" {
		line += " — " + desc
	}
	var b strings.Builder
	b.WriteString(text)
	if len(text) > 0 && !strings.HasSuffix(text, "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(line + "\n")
	return atomicWrite(indexPath, []byte(b.String()))
}

func writeExclusive(path, content string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return ExistsError(path)
		}
		return err
	}
	_, werr := f.WriteString(content)
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func atomicWrite(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".posse-mem-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(data)
	cerr := errors.Join(tmp.Chmod(0o644), tmp.Close())
	if err := errors.Join(werr, cerr); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// yamlString 在包含 YAML 特殊前缀、转义字符或保留关键字时用 JSON 双引号安全编码（JSON 同时是合法 YAML）。
func yamlString(s string) string {
	if s == "" || strings.TrimSpace(s) != s {
		b, _ := json.Marshal(s)
		return string(b)
	}
	switch strings.ToLower(s) {
	case "true", "false", "null", "yes", "no", "on", "off", "~":
		b, _ := json.Marshal(s)
		return string(b)
	}
	first := s[0]
	if first == '-' || first == '?' || first == ',' || first == '[' || first == '{' ||
		first == '#' || first == '&' || first == '*' || first == '!' || first == '|' ||
		first == '>' || first == '\'' || first == '"' || first == '%' || first == '@' || first == '`' {
		b, _ := json.Marshal(s)
		return string(b)
	}
	if strings.ContainsAny(s, ":#{}[]&*!|>'\"%@`\n\r\\") {
		b, _ := json.Marshal(s)
		return string(b)
	}
	return s
}
