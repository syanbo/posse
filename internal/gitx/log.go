package gitx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// LogFilter 是日志的筛选。Branches 为空时看所有分支、远端分支和标签，否则看这几个引用上的提交。
type LogFilter struct {
	Branches []string
	Author   string
	Text     string // 提交信息里的文字，或提交哈希的开头
	Path     string // 只看改过这个文件的提交（文件历史），相对仓库根目录
}

// Log 读日志，按拓扑顺序（画提交图要的顺序），跳过 skip 个，最多 limit 个。
func Log(ctx context.Context, dir string, f LogFilter, skip, limit int) ([]CommitInfo, error) {
	args := []string{"log", commitFormat, "--date-order", "-n", strconv.Itoa(limit), "--skip", strconv.Itoa(skip)}
	if f.Author != "" {
		// 按字面匹配：作者框里敲到一半的 "a[" 当正则会报错
		args = append(args, "--author="+f.Author, "--regexp-ignore-case", "--fixed-strings")
	}
	text := strings.TrimSpace(f.Text)
	if looksLikeHashPrefix(text) && skip == 0 {
		// 像哈希的开头：先只看这一个提交；对不上（纯数字的日期、单号也像哈希）再按提交信息搜
		hash := append(slices.Clone(args), "--no-walk", strings.ToLower(text), "--")
		if f.Path != "" {
			hash = append(hash, literal(f.Path)...)
		}
		if out, err := runRaw(ctx, dir, nil, nil, hash...); err == nil {
			if list := parseCommits(out); len(list) > 0 {
				return list, nil
			}
		}
	}
	if text != "" {
		args = append(args, "--grep="+text, "--regexp-ignore-case", "--fixed-strings")
	}
	revs := f.Branches
	if len(revs) == 0 {
		revs = []string{"--branches", "--remotes", "--tags", "HEAD"}
	}
	logRevs := func(revs []string) ([]byte, error) {
		a := append(slices.Clone(args), revs...)
		a = append(a, "--")
		if f.Path != "" {
			a = append(a, literal(f.Path)...)
		}
		return runRaw(ctx, dir, nil, nil, a...)
	}
	out, err := logRevs(revs)
	if err != nil && slices.Contains(revs, "HEAD") && unbornHead(ctx, dir) {
		// 还没有提交的仓库里 HEAD 解析不了，git 报 bad revision：去掉 HEAD 再读，别的分支照样列出，一个都没有就是空的
		revs = slices.DeleteFunc(slices.Clone(revs), func(r string) bool { return r == "HEAD" })
		if len(revs) == 0 {
			return nil, nil
		}
		out, err = logRevs(revs)
	}
	if err != nil {
		return nil, err
	}
	return parseCommits(out), nil
}

// unbornHead 确认 dir 是正常的仓库、HEAD 指向一个还不存在的分支（git init 后还没有提交）。
// 取消、不是仓库、读不了等其他失败都不算，调用方照常报错。
func unbornHead(ctx context.Context, dir string) bool {
	if ctx.Err() != nil {
		return false
	}
	ref, err := runRaw(ctx, dir, nil, nil, "symbolic-ref", "-q", "HEAD")
	name := strings.TrimSpace(string(ref))
	if err != nil || !strings.HasPrefix(name, "refs/heads/") {
		return false
	}
	// for-each-ref 对不存在的引用成功且什么都不输出，出错时才失败
	out, err := runRaw(ctx, dir, nil, nil, "for-each-ref", "--format=%(refname)", name)
	return err == nil && strings.TrimSpace(string(out)) == ""
}

// looksLikeHashPrefix 至少 7 位才当哈希：短的像 "feed"、"cafe" 更可能是要搜的词。
func looksLikeHashPrefix(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

// CherryPick 按给出的顺序把提交应用到当前分支；冲突时停在进行中的状态，继续后接着应用剩下的。
func CherryPick(ctx context.Context, dir string, hashes ...string) error {
	_, err := runRaw(ctx, dir, nil, nil, append([]string{"cherry-pick"}, hashes...)...)
	return err
}

// RevertCommit 新建一个撤销 hash 的提交。
func RevertCommit(ctx context.Context, dir, hash string) error {
	_, err := runRaw(ctx, dir, nil, nil, "revert", "--no-edit", hash)
	return err
}

// Reset 把当前分支移到 hash；mode 是 soft、mixed、hard。
func Reset(ctx context.Context, dir, hash, mode string) error {
	switch mode {
	case "soft", "mixed", "hard":
	default:
		return errors.New("unknown reset mode " + mode)
	}
	_, err := runRaw(ctx, dir, nil, nil, "reset", "--"+mode, hash)
	return err
}

// RemotesContaining 列出包含 hash 的远端分支：改写它之后要强制推送。
func RemotesContaining(ctx context.Context, dir, hash string) []string {
	out, err := run(ctx, dir, "branch", "-r", "--contains", hash, "--format=%(refname)")
	if err != nil || out == "" {
		return nil
	}
	var list []string
	for _, l := range strings.Split(out, "\n") {
		// origin/HEAD 只是指针（短名字会缩成 origin，所以按完整引用名认）
		if l = strings.TrimSpace(l); l != "" && !strings.HasSuffix(l, "/HEAD") {
			list = append(list, strings.TrimPrefix(l, "refs/remotes/"))
		}
	}
	return list
}

// ErrRewriteMerges 表示要改写的历史里有合并提交：交互式 rebase 会把它们拉平，不做。
var ErrRewriteMerges = errors.New("this history contains merge commits; rewriting would flatten them, so posse does not rewrite it")

// ErrNotOnBranch 表示提交不在当前分支上。
var ErrNotOnBranch = errors.New("this commit is not on the current branch")

// rewriteBase 检查从 hash 到 HEAD 能不能改写，返回 rebase 的起点（hash 的父提交，根提交时为空）。
func rewriteBase(ctx context.Context, dir, hash string) (base string, err error) {
	if _, err := runRaw(ctx, dir, nil, nil, "merge-base", "--is-ancestor", hash, "HEAD"); err != nil {
		return "", ErrNotOnBranch
	}
	out, err := run(ctx, dir, "rev-list", "--merges", hash+"^@..HEAD")
	if err != nil {
		// 根提交没有父提交，^@ 为空，范围就是到 HEAD 为止的全部
		out, err = run(ctx, dir, "rev-list", "--merges", "HEAD")
		if err != nil {
			return "", err
		}
	}
	if strings.TrimSpace(out) != "" {
		return "", ErrRewriteMerges
	}
	parent, err := run(ctx, dir, "rev-parse", "--verify", "--quiet", hash+"^")
	if err != nil {
		return "", nil
	}
	return parent, nil
}

// rebaseTodo 用交互式 rebase 改写当前分支：actions 把提交（完整哈希）映射到 rebase 的动作（reword、squash、drop），
// message 非空时作为 reword 和 squash 要写的提交信息。由 posse 生成的脚本改写待办列表和提交信息，不打开编辑器。
func rebaseTodo(ctx context.Context, dir, from string, actions map[string]string, message string) error {
	before, _ := stashTop(ctx, dir)
	base, err := rewriteBase(ctx, dir, from)
	if err != nil {
		return err
	}
	if err := rebaseTodoAt(ctx, dir, base, actions, message, false, nil); err != nil {
		return err
	}
	return autostashLeft(ctx, dir, before)
}

// 起点已在调用方核对；这里只运行交互式 rebase，不替调用方回滚现场。
func rebaseTodoAt(ctx context.Context, dir, base string, actions map[string]string, message string, stdinMessage bool, started func()) error {
	tmp, err := os.MkdirTemp("", "posse-rebase-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	// 待办列表里是短哈希：完整哈希以它开头的就是要改的那个
	var rules strings.Builder
	for h, act := range actions {
		rules.WriteString(`if ($1 == "pick" && index("` + h + `", $2) == 1) $1 = "` + act + `"` + "\n")
	}
	seq := filepath.Join(tmp, "seq.sh")
	script := "#!/bin/sh\nawk '{\n" + rules.String() + "print }' \"$1\" > \"$1.posse\" && mv \"$1.posse\" \"$1\"\n"
	if err := os.WriteFile(seq, []byte(script), 0o755); err != nil {
		return err
	}
	edit := filepath.Join(tmp, "edit.sh")
	var stdin []byte
	script = "#!/bin/sh\ncat > \"$1\"\n"
	if stdinMessage {
		if message != "" {
			stdin = []byte(message + "\n")
		}
	} else {
		msgFile := filepath.Join(tmp, "message")
		if err := os.WriteFile(msgFile, []byte(message+"\n"), 0600); err != nil {
			return err
		}
		script = "#!/bin/sh\ncat '" + msgFile + "' > \"$1\"\n"
	}
	if err := os.WriteFile(edit, []byte(script), 0755); err != nil {
		return err
	}
	// 不受用户配置影响：commit.cleanup 默认会删掉 # 开头的行（#123 这类引用），
	// abbreviateCommands 让待办写成 "p <哈希>"、脚本认不出，autoSquash 会顺手并掉范围里无关的 fixup! 提交
	args := []string{"-c", "commit.cleanup=whitespace", "-c", "rebase.abbreviateCommands=false",
		"rebase", "-i", "--autostash", "--no-autosquash"}
	if base == "" {
		args = append(args, "--root")
	} else {
		args = append(args, base)
	}
	env := []string{"GIT_SEQUENCE_EDITOR=" + seq, "GIT_EDITOR=" + edit}
	if started != nil {
		started()
	}
	if _, err := runRaw(ctx, dir, stdin, env, args...); err != nil {
		return err
	}
	return nil
}

// Reword 改提交信息；是 HEAD 时直接 amend。
func Reword(ctx context.Context, dir, hash, message string) error {
	head, _ := run(ctx, dir, "rev-parse", "HEAD")
	if head == hash {
		_, err := runRaw(ctx, dir, []byte(message), nil, "commit", "--amend", "--only", "-F", "-")
		return err
	}
	return rebaseTodo(ctx, dir, hash, map[string]string{hash: "reword"}, message)
}

// SquashIntoParent 把 hash 和它的父提交合成一个提交，提交信息用 message。
func SquashIntoParent(ctx context.Context, dir, hash, message string) error {
	parent, err := run(ctx, dir, "rev-parse", "--verify", "--quiet", hash+"^")
	if err != nil {
		return errors.New("this is the first commit; there is no earlier commit to squash into")
	}
	return rebaseTodo(ctx, dir, parent, map[string]string{hash: "squash"}, message)
}

// Drop 从当前分支的历史里删掉一个提交。
func Drop(ctx context.Context, dir, hash string) error {
	return rebaseTodo(ctx, dir, hash, map[string]string{hash: "drop"}, "")
}

// FullMessage 是提交的完整信息。
func FullMessage(ctx context.Context, dir, hash string) string {
	out, err := runRaw(ctx, dir, nil, nil, "log", "-1", "--format=%B", hash)
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(out), "\n")
}

// BlameLine 是 Annotate 里的一行：最后改它的提交。
type BlameLine struct {
	Hash    string
	Author  string
	Time    time.Time
	Summary string
	Text    string
}

// Blame 逐行列出工作区里这个文件最后改它的提交；没提交的改动的哈希全是 0。
func Blame(ctx context.Context, dir, path string) ([]BlameLine, error) {
	out, err := runRaw(ctx, dir, nil, nil, "blame", "--porcelain", "--", path)
	if err != nil {
		return nil, normalizeBlameErr(err)
	}
	type meta struct {
		author, summary string
		time            time.Time
	}
	metas := map[string]*meta{}
	var lines []BlameLine
	var cur string
	for _, l := range strings.Split(string(out), "\n") {
		switch {
		case strings.HasPrefix(l, "\t"):
			m := metas[cur]
			bl := BlameLine{Hash: cur, Text: l[1:]}
			if m != nil {
				bl.Author, bl.Summary, bl.Time = m.author, m.summary, m.time
			}
			lines = append(lines, bl)
		case func() bool {
			h, ok := parseBlameCommitHash(l)
			if !ok {
				return false
			}
			cur = h
			if metas[cur] == nil {
				metas[cur] = &meta{}
			}
			return true
		}():
		case strings.HasPrefix(l, "author "):
			if m := metas[cur]; m != nil {
				m.author = l[len("author "):]
			}
		case strings.HasPrefix(l, "author-time "):
			if m := metas[cur]; m != nil {
				if sec, err := strconv.ParseInt(l[len("author-time "):], 10, 64); err == nil {
					m.time = time.Unix(sec, 0)
				}
			}
		case strings.HasPrefix(l, "summary "):
			if m := metas[cur]; m != nil {
				m.summary = l[len("summary "):]
			}
		}
	}
	return lines, nil
}

// parseBlameCommitHash 识别 git blame --porcelain 的提交首行哈希，兼容 SHA-1（40 位）与 SHA-256（64 位）。
func parseBlameCommitHash(line string) (string, bool) {
	head := line
	if idx := strings.IndexByte(line, ' '); idx >= 0 {
		head = line[:idx]
	}
	if len(head) != 40 && len(head) != 64 {
		return "", false
	}
	for i := 0; i < len(head); i++ {
		c := head[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return "", false
		}
	}
	return head, true
}
