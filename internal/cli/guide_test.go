package cli

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	inlineBacktickPosseRe = regexp.MustCompile("`(posse [^`]+)`")
	multiSpaceSepRe       = regexp.MustCompile(`\s{2,}`)
)

// extractGuidePosseSnippets 从 guide 文本中提取所有独立的 `posse ...` 命令行与行内反引号命令片段。
func extractGuidePosseSnippets(text string) []string {
	var out []string
	for _, rawLine := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "posse ") {
			// overview 中的列对齐描述以两个及以上空格与命令分隔，仅保留左侧命令语法
			cmdPart := strings.TrimSpace(multiSpaceSepRe.Split(trimmed, 2)[0])
			out = append(out, cmdPart)
			continue
		}
		for _, m := range inlineBacktickPosseRe.FindAllStringSubmatch(rawLine, -1) {
			out = append(out, strings.TrimSpace(m[1]))
		}
	}
	return out
}

// splitTopLevelAlternatives 按顶层（不在 () / [] / <> 内部）的 " | " 拆分同一行里的多条并列子命令。
func splitTopLevelAlternatives(s string) []string {
	var (
		parts                 []string
		paren, bracket, angle int
		start                 int
	)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '<':
			angle++
		case '>':
			if angle > 0 {
				angle--
			}
		case '|':
			if paren == 0 && bracket == 0 && angle == 0 && i > 0 && i+1 < len(s) && s[i-1] == ' ' && s[i+1] == ' ' {
				parts = append(parts, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	parts = append(parts, strings.TrimSpace(s[start:]))
	return parts
}

// leadingCommandWords 提取命令片段开头的字面子命令词（遇到旗标或参数占位符即停止）。
func leadingCommandWords(part string) []string {
	fields := strings.Fields(part)
	var words []string
	for _, f := range fields {
		if !isCommandWord(f) {
			break
		}
		words = append(words, f)
	}
	return words
}

func isCommandWord(tok string) bool {
	if tok == "" {
		return false
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			continue
		}
		return false
	}
	return tok[0] >= 'a' && tok[0] <= 'z'
}

// stripLeadingGlobalFlags 剥离命令前缀中的 posse 与全局旗标（--json / --host <v>）。
func stripLeadingGlobalFlags(snippet string) (rest string, usesHost bool) {
	s := strings.TrimSpace(strings.TrimPrefix(snippet, "posse"))
	for {
		switch {
		case strings.HasPrefix(s, "--json ") || s == "--json":
			s = strings.TrimSpace(strings.TrimPrefix(s, "--json"))
		case strings.HasPrefix(s, "--host "):
			usesHost = true
			s = strings.TrimSpace(strings.TrimPrefix(s, "--host"))
			if idx := strings.IndexByte(s, ' '); idx >= 0 {
				s = strings.TrimSpace(s[idx+1:])
			} else {
				s = ""
			}
		case strings.HasPrefix(s, "--host="):
			usesHost = true
			if idx := strings.IndexByte(s, ' '); idx >= 0 {
				s = strings.TrimSpace(s[idx+1:])
			} else {
				s = ""
			}
		default:
			return s, usesHost
		}
	}
}

// matchConcreteCommand 要求命中真实分发树中的具体子命令，不允许落回泛化父入口（如 args == "<command>" 的 web）。
func matchConcreteCommand(tokens []string, minWords int) (*command, []string) {
	if len(tokens) == 0 {
		return nil, nil
	}
	cmd, cargs := lookup(tokens)
	if cmd == nil || cmd.args == "<command>" {
		return nil, nil
	}
	if len(strings.Fields(cmd.name)) < minWords {
		return nil, nil
	}
	return cmd, cargs
}

// validateGuideSnippet 校验单条 guide 命令（含顶层 " | " 缩写变体）是否全部对应真实 CLI 命令。
func validateGuideSnippet(snippet string, validTopics map[string]string) ([]string, error) {
	rest, usesHost := stripLeadingGlobalFlags(snippet)
	alts := splitTopLevelAlternatives(rest)
	var (
		matched     []string
		groupPrefix []string
	)
	for i, alt := range alts {
		words := leadingCommandWords(alt)
		if len(words) == 0 {
			return nil, fmt.Errorf("no command words in alternative %q of %q", alt, snippet)
		}
		var (
			cmd   *command
			cargs []string
		)
		if i == 0 {
			cmd, cargs = matchConcreteCommand(words, 1)
			if cmd == nil {
				return nil, fmt.Errorf("unknown command %q in %q", strings.Join(words, " "), snippet)
			}
			// 首个变体还有未消费的裸子命令词时，若它不是已知位置参数型命令（如 agent guide <topic>），需警惕失效子命令被父命令吞掉
			if len(cargs) > 0 {
				if cmd.name == "agent guide" {
					topic := cargs[0]
					if _, ok := validTopics[topic]; !ok {
						return nil, fmt.Errorf("unknown agent guide topic %q in %q", topic, snippet)
					}
				} else {
					return nil, fmt.Errorf("unresolved trailing subcommand %q after %q in %q", strings.Join(cargs, " "), cmd.name, snippet)
				}
			}
			cmdWords := strings.Fields(cmd.name)
			if len(cmdWords) >= 2 {
				groupPrefix = cmdWords[:len(cmdWords)-1]
			}
		} else {
			// 先尝试继承前一项的命令组前缀（如 lark chat list | set | rm），失败再尝试完整独立命令（如 trace list | trace forget 或 project list | workspace list）
			if len(groupPrefix) > 0 {
				candidate := append(slices.Clone(groupPrefix), words...)
				cmd, cargs = matchConcreteCommand(candidate, len(groupPrefix)+1)
				if cmd != nil && len(cargs) > 0 {
					cmd = nil
				}
			}
			if cmd == nil {
				cmd, cargs = matchConcreteCommand(words, 1)
				if cmd != nil && len(cargs) > 0 {
					cmd = nil
				}
			}
			if cmd == nil {
				return nil, fmt.Errorf("unknown command alternative %q (prefix %q) in %q", alt, strings.Join(groupPrefix, " "), snippet)
			}
		}
		if usesHost && !allowsRemoteHost(cmd.name) {
			return nil, fmt.Errorf("command %q in %q is documented with --host but not in allowsRemoteHost", cmd.name, snippet)
		}
		matched = append(matched, cmd.name)
	}
	return matched, nil
}

func TestGuidesMatchRegisteredCommands(t *testing.T) {
	topics := make([]string, 0, len(posseGuides))
	for topic := range posseGuides {
		topics = append(topics, topic)
	}
	slices.Sort(topics)

	totalMatched := 0
	for _, topic := range topics {
		text := posseGuides[topic]
		if strings.Contains(strings.ToLower(text), "squad") {
			t.Errorf("guide topic %q still references removed squad feature", topic)
		}
		snippets := extractGuidePosseSnippets(text)
		if len(snippets) == 0 {
			t.Errorf("guide topic %q has no posse command snippets", topic)
			continue
		}
		for _, snippet := range snippets {
			matched, err := validateGuideSnippet(snippet, posseGuides)
			if err != nil {
				t.Errorf("guide topic %q: %v", topic, err)
				continue
			}
			totalMatched += len(matched)
		}
	}
	if totalMatched < 60 {
		t.Fatalf("expected at least 60 validated command references across guides, got %d", totalMatched)
	}

	// overview 中应能发现所有非 overview 主题，防止新增主题漏挂入口
	overview := posseGuides["overview"]
	for _, topic := range topics {
		if topic == "overview" {
			continue
		}
		want := "posse agent guide " + topic
		if !strings.Contains(overview, want) {
			t.Errorf("overview guide missing discovery line %q", want)
		}
	}
}

func TestValidateGuideSnippetRejectsStaleCommands(t *testing.T) {
	stale := []string{
		"posse bot squad list | presets",
		"posse bot squad save --name N --bot B",
		"posse bot squad launch <squad> --workspace W",
		"posse bot squad rm <squad>",
		"posse discussion create --title T",
		"posse discussion add-member d --name N --agent claude",
		"posse discussion remove-member mb_1",
		"posse discussion mention --execution x --to Bob --body hi",
		"posse web nonexistent",
		"posse discussion list | nonexistent",
		"posse agent guide nonexistent-topic",
		"posse --host mac1 bot add --name x",
		"posse --host mac1 config set permissions ask",
	}
	for _, s := range stale {
		if matched, err := validateGuideSnippet(s, posseGuides); err == nil {
			t.Errorf("expected stale snippet %q to fail validation, but matched %v", s, matched)
		}
	}
}
