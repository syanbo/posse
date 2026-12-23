package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

var errNoChange = errors.New("no change")

const (
	MaxChoices     = 10
	MaxChoiceLen   = 80
	NeedsWorkspace = "choose a workspace on this computer for this agent"
)

// Profile 是本机用户的显示名、头像摘要与资料版本（用于本地展示与手机同步）。
type Profile struct {
	Name   string
	Avatar string
	Rev    int64
}

// NormalizeChoices 去掉空的、重复的选项；太多或太长时报错。
func NormalizeChoices(in []string) ([]string, error) {
	var out []string
	for _, c := range in {
		c = strings.Join(strings.Fields(c), " ")
		if c == "" || slices.Contains(out, c) {
			continue
		}
		if utf8.RuneCountInString(c) > MaxChoiceLen {
			return nil, fmt.Errorf("a choice is longer than %d characters; keep choices short and put details in the question", MaxChoiceLen)
		}
		out = append(out, c)
	}
	if len(out) > MaxChoices {
		return nil, fmt.Errorf("at most %d choices per question", MaxChoices)
	}
	return out, nil
}

// ChoiceList 把选项写成正文里的一段（没有按钮的地方用）。
func ChoiceList(choices []string, multi bool) string {
	var b strings.Builder
	if multi {
		b.WriteString("Options (select one or more):")
	} else {
		b.WriteString("Options:")
	}
	for i, c := range choices {
		fmt.Fprintf(&b, "\n%d. %s", i+1, c)
	}
	return b.String()
}

// FormatMultiAnswer 按统一格式把多选勾选项与可选附言拼成最终答案（飞书与桌面端共用）。
// 仅选 1 项且无附言时返回原文；其余带勾选的情况每项占一行（"- <choice>"），若有附言空一行接在后面。
func FormatMultiAnswer(choices []string, selected []bool, note string) string {
	note = trimAnswerNote(note)
	var picked []string
	for i, c := range choices {
		if i < len(selected) && selected[i] {
			picked = append(picked, c)
		}
	}
	if len(picked) == 0 {
		return note
	}
	if len(picked) == 1 && note == "" {
		return picked[0]
	}
	var b strings.Builder
	for i, c := range picked {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("- ")
		b.WriteString(c)
	}
	if note != "" {
		b.WriteString("\n\n")
		b.WriteString(note)
	}
	return b.String()
}

// trimAnswerNote 剔除首尾 Unicode 空白及 BOM（U+FEFF），与 Dart String.trim() 行为一致。
func trimAnswerNote(s string) string {
	for {
		next := strings.TrimSpace(strings.Trim(s, "\uFEFF"))
		if next == s {
			return s
		}
		s = next
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// SafeName 去掉路径分隔、控制字符和 ..，防止附件文件名逃逸目录。
func SafeName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' || r < 0x20 || r == 0x7f {
			return '_'
		}
		return r
	}, strings.TrimSpace(name))
	if name == "" || name == "." || name == ".." {
		return "_"
	}
	if strings.HasPrefix(name, ".") {
		name = "_" + name[1:]
	}
	if len(name) > 200 {
		name = name[:200]
	}
	return name
}
