package terminal

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// urlPattern finds the URLs programs print as text, which a Command+click
// opens as it does hyperlinks. A URL sends what is not ASCII encoded, so it
// ends at the first such character: the CJK text or full-width punctuation
// that often follows one without a space.
var urlPattern = regexp.MustCompile(`(?:(?:https?|ftp|file)://|mailto:)[^\s"'<>` + "`" + `\x00-\x1f\x7f-\x{10ffff}]+`)

// fullWidthPunct ends a path: Chinese and Japanese text puts its
// punctuation right after one, with no space, as "见 ~/a.md)，然后" does.
// (Posse)
const fullWidthPunct = "。，、；：！？（）【】「」『』〈〉《》…“”‘’"

// pathLineSuffix matches :line, :line:col, :line-line, :line:col-line:col, or #Lline / #Lline-Lline. (Posse)
const pathLineSuffix = `(?::\d+(?::\d+)?(?:-\d+(?::\d+)?)?|#[Ll]\d+(?:[Cc]\d+)?(?:-[Ll]?\d+(?:[Cc]\d+)?)?)?`

// pathPattern finds the file paths programs print as text: absolute, from
// ~, ./ or ../, with a slash, or a file name with an extension; each may end in
// :line, :line:col, :line-line, or #Lline-Lline. (Posse)
var pathPattern = regexp.MustCompile(`(?:(?:~|\.{1,2})?/[^\s"'<>` + "`" + `\x00-\x1f:` + fullWidthPunct + `]+|[\w.@+-]+(?:/[\w.@+-]+)+/?)` + pathLineSuffix + `|[\w@+-][\w.@+-]*\.\w+` + pathLineSuffix)

// urlAt returns the URL of text, a row whose runes are in columns cols, at
// column col, and the columns it spans, x0 up to x1, or "".
func urlAt(text []rune, cols []int, col int) (url string, x0, x1 int) {
	return matchAt(urlPattern, text, cols, col)
}

func matchAt(re *regexp.Regexp, text []rune, cols []int, col int) (string, int, int) {
	u, start, end := matchIndex(re, text, cols, col)
	if u == "" {
		return "", 0, 0
	}
	return u, cols[start], cols[end-1] + 1
}

// matchIndex returns the match of re in text at column col, as matchAt,
// and its runes, start up to end. (Posse)
func matchIndex(re *regexp.Regexp, text []rune, cols []int, col int) (string, int, int) {
	s := string(text)
	for _, m := range re.FindAllStringIndex(s, -1) {
		u := trimURL(s[m[0]:m[1]])
		if u == "" {
			continue
		}
		start := len([]rune(s[:m[0]]))
		end := start + len([]rune(u))
		if start < len(cols) && cols[start] <= col && col <= cols[end-1] {
			return u, start, end
		}
	}
	return "", 0, 0
}

// trimURL trims what likely ends the sentence around a URL rather than the
// URL: punctuation, and closing brackets that the URL did not open.
func trimURL(u string) string {
	for len(u) > 0 {
		// Posse: the full-width punctuation of Chinese and Japanese text
		// ends a sentence too, as "见 /tmp/a.png。" does.
		if r, n := utf8.DecodeLastRuneInString(u); strings.ContainsRune("。，、；：！？）】」』〉》…”’", r) {
			u = u[:len(u)-n]
			continue
		}
		switch last := u[len(u)-1]; last {
		case '.', ',', ';', ':', '!', '?':
			u = u[:len(u)-1]
			continue
		case ')', ']', '}':
			open := map[byte]string{')': "(", ']': "[", '}': "{"}[last]
			if strings.Count(u, open) < strings.Count(u, string(last)) {
				u = u[:len(u)-1]
				continue
			}
		}
		return u
	}
	return u
}
