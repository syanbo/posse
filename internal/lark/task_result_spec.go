package lark

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// TaskResultLink 表示 Agent 声明的一条飞书任务链接交付（写入 text_deliveries）。
type TaskResultLink struct {
	Title string `json:"title,omitempty"`
	URL   string `json:"url"`
}

// TaskResultSpec 表示回复末尾可选 ```posse-task JSON 块解析出的结构化任务结果。
// 解析失败时一律按无结构化块安全降级，绝不因格式偏差判定任务失败。
type TaskResultSpec struct {
	Status   string           `json:"status,omitempty"` // succeeded | need_help | failed
	Question string           `json:"question,omitempty"`
	Links    []TaskResultLink `json:"links,omitempty"`
	Files    []string         `json:"files,omitempty"`
}

type rawTaskResultSpec struct {
	Status   string            `json:"status,omitempty"`
	Question string            `json:"question,omitempty"`
	Links    []json.RawMessage `json:"links,omitempty"`
	Files    []string          `json:"files,omitempty"`
}

// ParseTaskResultSpec 解析并剥离回复末尾可选的 ```posse-task JSON 块。
// 未携带或 JSON 非法时原样返回正文与空 spec。
func ParseTaskResultSpec(raw string) (cleanBody string, spec TaskResultSpec, hasSpec bool) {
	prefix, jsonBlock, ok := splitTrailingFencedBlock(raw, "posse-task")
	if !ok {
		return raw, TaskResultSpec{}, false
	}
	var p rawTaskResultSpec
	if err := json.Unmarshal([]byte(jsonBlock), &p); err != nil {
		return raw, TaskResultSpec{}, false
	}
	switch strings.ToLower(strings.TrimSpace(p.Status)) {
	case "succeeded", "need_help", "failed":
		spec.Status = strings.ToLower(strings.TrimSpace(p.Status))
	}
	spec.Question = strings.TrimSpace(p.Question)

	seenLinks := map[string]bool{}
	for _, item := range p.Links {
		if len(spec.Links) >= 10 {
			break
		}
		var link TaskResultLink
		var plainURL string
		if json.Unmarshal(item, &plainURL) == nil && strings.TrimSpace(plainURL) != "" {
			link.URL = strings.TrimSpace(plainURL)
		} else if json.Unmarshal(item, &link) != nil {
			continue
		}
		link.URL = strings.TrimSpace(link.URL)
		link.Title = strings.TrimSpace(link.Title)
		if !isSafeDeliveryURL(link.URL) || seenLinks[link.URL] {
			continue
		}
		seenLinks[link.URL] = true
		spec.Links = append(spec.Links, link)
	}

	seenFiles := map[string]bool{}
	for _, fp := range p.Files {
		if len(spec.Files) >= 10 {
			break
		}
		fp = strings.TrimSpace(fp)
		if fp == "" || seenFiles[fp] {
			continue
		}
		seenFiles[fp] = true
		spec.Files = append(spec.Files, fp)
	}

	if spec.Status == "" && spec.Question == "" && len(spec.Links) == 0 && len(spec.Files) == 0 {
		return raw, TaskResultSpec{}, false
	}
	cleanBody = strings.TrimSpace(prefix)
	if cleanBody == "" && spec.Question != "" {
		cleanBody = spec.Question
	}
	return cleanBody, spec, true
}

// StripPartialTaskResultSpec 过滤草稿中尚未输出完毕的 ```posse-task 尾块。
func StripPartialTaskResultSpec(draft string) string {
	lines := strings.Split(draft, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if _, ok := parseTaggedFenceOpen(lines[i], "posse-task"); ok {
			return strings.TrimSpace(strings.Join(lines[:i], "\n"))
		}
	}
	return draft
}

func splitTrailingFencedBlock(raw, tag string) (prefix, content string, ok bool) {
	trimmed := strings.TrimRight(raw, " \t\r\n")
	if trimmed == "" {
		return raw, "", false
	}
	lines := strings.Split(trimmed, "\n")
	closeLine := strings.TrimSpace(lines[len(lines)-1])
	if len(closeLine) < 3 {
		return raw, "", false
	}
	fenceChar := closeLine[0]
	if fenceChar != '`' && fenceChar != '~' {
		return raw, "", false
	}
	for i := 0; i < len(closeLine); i++ {
		if closeLine[i] != fenceChar {
			return raw, "", false
		}
	}
	closeLen := len(closeLine)
	openIdx := -1
	for i := len(lines) - 2; i >= 0; i-- {
		if open, matched := parseTaggedFenceOpen(lines[i], tag); matched {
			if open.char == fenceChar && open.length <= closeLen {
				openIdx = i
			}
			break
		}
	}
	if openIdx < 0 {
		return raw, "", false
	}
	body := strings.TrimSpace(strings.Join(lines[openIdx+1:len(lines)-1], "\n"))
	if body == "" {
		return raw, "", false
	}
	return strings.Join(lines[:openIdx], "\n"), body, true
}

type fenceToken struct {
	char   byte
	length int
}

func parseTaggedFenceOpen(line, tag string) (fenceToken, bool) {
	s := strings.TrimSpace(line)
	if len(s) < 3 {
		return fenceToken{}, false
	}
	ch := s[0]
	if ch != '`' && ch != '~' {
		return fenceToken{}, false
	}
	n := 0
	for n < len(s) && s[n] == ch {
		n++
	}
	if n < 3 {
		return fenceToken{}, false
	}
	info := strings.ToLower(strings.TrimSpace(s[n:]))
	if info != tag {
		return fenceToken{}, false
	}
	return fenceToken{char: ch, length: n}, true
}

func isSafeDeliveryURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	if u.User != nil || strings.TrimSpace(u.Hostname()) == "" {
		return false
	}
	for k := range u.Query() {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "token" || lk == "access_token" || lk == "api_key" || lk == "apikey" ||
			lk == "secret" || lk == "password" || lk == "sig" || lk == "signature" || lk == "auth" {
			return false
		}
	}
	return true
}

// StageTaskDeliveryFile 校验工作区交付文件边界后，在打开只读句柄下复核普通文件身份与大小，
// 并复制到受控私有临时目录再交给子进程上传，防止校验与上传之间被替换为符号链接或敏感文件（TOCTOU）。
func StageTaskDeliveryFile(rawPath string, allowedRoots []string) (stagedPath string, cleanup func(), err error) {
	safePath, err := ValidateTaskDeliveryFilePath(rawPath, allowedRoots)
	if err != nil {
		return "", nil, err
	}
	f, err := os.Open(safePath)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	if !fi.Mode().IsRegular() {
		return "", nil, fmt.Errorf("delivery file %q is not a regular file", rawPath)
	}
	if fi.Size() > MaxTaskAttachmentBytes {
		return "", nil, fmt.Errorf("delivery file %q exceeds 50MB limit", rawPath)
	}
	tmpDir, err := os.MkdirTemp("", "posse-task-stage-*")
	if err != nil {
		return "", nil, err
	}
	base := sanitizeTaskAttachmentFilename("deliv", filepath.Base(safePath))
	dstPath := filepath.Join(tmpDir, base)
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", nil, err
	}
	n, copyErr := io.Copy(dst, io.LimitReader(f, MaxTaskAttachmentBytes+1))
	closeErr := dst.Close()
	if copyErr != nil || closeErr != nil || n > MaxTaskAttachmentBytes {
		_ = os.RemoveAll(tmpDir)
		if copyErr != nil {
			return "", nil, copyErr
		}
		if closeErr != nil {
			return "", nil, closeErr
		}
		return "", nil, fmt.Errorf("delivery file %q exceeded 50MB limit", rawPath)
	}
	return dstPath, func() { _ = os.RemoveAll(tmpDir) }, nil
}

// ValidateTaskDeliveryFilePath 校验待上传的交付文件安全边界：
// 必须为普通文件（禁止符号链接）、体积 <= 50MB、真实路径落在允许根目录（工作区或 notes 目录）内，且不在敏感文件黑名单中。
func ValidateTaskDeliveryFilePath(rawPath string, allowedRoots []string) (string, error) {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return "", errors.New("delivery file path is empty")
	}
	if !filepath.IsAbs(p) && len(allowedRoots) > 0 && allowedRoots[0] != "" {
		p = filepath.Join(allowedRoots[0], p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("delivery path %q must not be a symlink", rawPath)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("delivery path %q is not a regular file", rawPath)
	}
	if info.Size() > MaxTaskAttachmentBytes {
		return "", fmt.Errorf("delivery file %q exceeds 50MB limit", rawPath)
	}
	realPath, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	if isSensitiveDeliveryPath(realPath) {
		return "", fmt.Errorf("delivery file %q matches sensitive file denylist", rawPath)
	}
	inAllowed := false
	for _, root := range allowedRoots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		realRoot, rerr := filepath.EvalSymlinks(root)
		if rerr != nil {
			realRoot, rerr = filepath.Abs(root)
			if rerr != nil {
				continue
			}
		}
		if pathWithinRoot(realPath, realRoot) {
			inAllowed = true
			break
		}
	}
	if !inAllowed {
		return "", fmt.Errorf("delivery file %q is outside allowed workspace roots", rawPath)
	}
	return realPath, nil
}

func pathWithinRoot(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func isSensitiveDeliveryPath(p string) bool {
	clean := filepath.ToSlash(strings.ToLower(p))
	parts := strings.Split(clean, "/")
	for _, seg := range parts {
		if seg == ".git" || seg == ".ssh" || seg == ".aws" || seg == ".gnupg" {
			return true
		}
	}
	base := strings.ToLower(filepath.Base(p))
	if base == ".env" || strings.HasPrefix(base, ".env.") ||
		strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") ||
		strings.HasSuffix(base, ".p12") || strings.HasSuffix(base, ".pfx") ||
		strings.HasPrefix(base, "id_rsa") || strings.HasPrefix(base, "id_ed25519") ||
		strings.HasPrefix(base, "id_ecdsa") || strings.HasPrefix(base, "id_dsa") ||
		base == "credentials.json" || base == "lark-bots.json" {
		return true
	}
	return false
}
