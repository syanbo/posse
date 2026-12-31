// Package chatfeed 提供跨手机端与桌面端共用的会话 transcript 增量跟随引擎。
// 它封装了路径重判（Grok / 延迟落盘）、OpenCode SQLite 路径、inode/截短/头尾指纹复核、
// 半行回退以及 Antigravity step_index 回退检测，只负责纯读盘与状态演进，不持有任何 daemon 锁。
package chatfeed

import (
	"errors"
	"os"
	"strings"
	"time"

	"posse/internal/history"
)

const (
	DefaultPoll    = 500 * time.Millisecond
	DefaultPollMax = 5 * time.Second
	DefaultLimit   = 60
)

// Kind 表示单次 Tick 产出的同步事件类型。
type Kind uint8

const (
	KindNone Kind = iota
	KindPending
	KindSnapshot
	KindReplacement
	KindAppended
	KindError
)

// Config 描述一个会话跟随器的初始参数。
type Config struct {
	Agent          string
	SessionID      string
	TranscriptPath string
	Limit          int
	Budget         history.ChatPageBudget
	// InitialFrom > 0 且目标为普通 JSONL 时，若该偏移在文件内且位于行首，
	// Follower 直接从该偏移续跟增量，避免重复下发客户端已通过分页拉取的消息。
	InitialFrom int64
	Poll        time.Duration
	PollMax     time.Duration
}

// Result 是单次 Tick 的输出。
type Result struct {
	Kind         Kind
	Messages     []history.ChatMessage
	BeforeOffset int64
	EndOffset    int64
	HasMore      bool
	Wait         time.Duration
	Err          error
}

// Follower 跟踪单个会话 transcript 文件的新增、替换与回退。
type Follower struct {
	cfg       Config
	path      string
	pos       int64
	inode     uint64
	mark      history.FileMark
	hasMark   bool
	cursor    history.ChatCursor
	announced bool
	ready     bool
	delay     time.Duration
	seeded    bool
}

// New 创建新的会话跟随器。
func New(cfg Config) *Follower {
	if cfg.Limit <= 0 {
		cfg.Limit = DefaultLimit
	}
	if cfg.Poll <= 0 {
		cfg.Poll = DefaultPoll
	}
	if cfg.PollMax <= 0 {
		cfg.PollMax = DefaultPollMax
	}
	return &Follower{
		cfg:   cfg,
		path:  cfg.TranscriptPath,
		delay: cfg.Poll,
	}
}

// Path 返回当前正在跟踪的 transcript 路径。
func (f *Follower) Path() string { return f.path }

// Offset 返回当前已跟进到的偏移位置。
func (f *Follower) Offset() int64 { return f.pos }

// Ready 报告跟随器是否已至少完成一次有效对齐（首帧快照或从 InitialFrom 续跟）。
func (f *Follower) Ready() bool { return f.ready }

// ResetSession 切换跟随目标会话（如终端内执行 /clear 或 /resume），清空所有文件状态以便整页重拉。
func (f *Follower) ResetSession(agent, sessionID, transcriptPath string) {
	f.cfg.Agent = agent
	f.cfg.SessionID = sessionID
	f.cfg.TranscriptPath = transcriptPath
	f.cfg.InitialFrom = 0
	f.path = transcriptPath
	f.pos = 0
	f.inode = 0
	f.mark = history.FileMark{}
	f.hasMark = false
	f.cursor = history.ChatCursor{}
	f.ready = false
	f.announced = false
	f.seeded = false
	f.delay = f.cfg.Poll
}

// UpdateHint 在会话未变化时补充后续发现的 transcriptPath（例如首轮尚为空路径）。
func (f *Follower) UpdateHint(transcriptPath string) {
	if transcriptPath == "" {
		return
	}
	if f.cfg.TranscriptPath == "" {
		f.cfg.TranscriptPath = transcriptPath
	}
	if f.path == "" {
		f.path = transcriptPath
	}
}

// Tick 检查一次 transcript 文件状态并返回增量或整页事件。
func (f *Follower) Tick() Result {
	reported := f.cfg.TranscriptPath
	if f.path != "" {
		reported = f.path
	}
	watch := f.path
	if f.cfg.Agent == "grok" || f.path == "" {
		watch = history.ChatWatchPath(f.cfg.Agent, f.cfg.SessionID, reported)
	}
	if watch != f.path {
		if f.ready {
			f.inode = 0
			f.pos = 0
			f.hasMark = false
		}
		f.path = watch
		f.cursor = history.ChatCursor{}
	}

	if dbPath, _, ok := history.OpenCodeSource(f.path); ok {
		return f.tickOpenCode(dbPath)
	}
	return f.tickFile()
}

func (f *Follower) tickOpenCode(dbPath string) Result {
	fi, err := os.Stat(dbPath)
	if err != nil || fi.IsDir() {
		return f.pendingResult()
	}
	f.delay = f.cfg.Poll
	ino := fileInode(fi)
	if !f.ready || ino != f.inode {
		page, err := history.ReadChatTailBudget(f.cfg.Agent, f.cfg.SessionID, f.path, f.cfg.Limit, 0, f.cfg.Budget)
		if err != nil {
			if errors.Is(err, history.ErrChatNotFound) {
				if !f.announced {
					f.announced = true
					return Result{Kind: KindPending, Messages: []history.ChatMessage{}, Wait: f.cfg.Poll}
				}
				return Result{Kind: KindNone, Wait: f.cfg.Poll}
			}
			return Result{Kind: KindError, Err: err, Wait: f.cfg.Poll}
		}
		if page.Messages == nil {
			page.Messages = []history.ChatMessage{}
		}
		kind := KindSnapshot
		if f.ready {
			kind = KindReplacement
		}
		f.ready = true
		f.announced = true
		f.inode = ino
		f.cursor.SeedOpenCode(f.path, page.Messages)
		if n := len(page.Messages); n > 0 {
			f.pos = page.Messages[n-1].Offset + 1
		} else {
			f.pos = 0
		}
		return Result{
			Kind:         kind,
			Messages:     page.Messages,
			BeforeOffset: page.BeforeOffset,
			EndOffset:    f.pos,
			HasMore:      page.HasMore,
			Wait:         f.cfg.Poll,
		}
	}
	msgs, next, err := f.cursor.ReadNew(f.cfg.Agent, f.path, f.pos)
	if err != nil {
		return Result{Kind: KindError, Err: err, Wait: f.cfg.Poll}
	}
	f.pos = next
	if len(msgs) == 0 {
		return Result{Kind: KindNone, EndOffset: f.pos, Wait: f.cfg.Poll}
	}
	return Result{Kind: KindAppended, Messages: msgs, EndOffset: f.pos, Wait: f.cfg.Poll}
}

func (f *Follower) tickFile() Result {
	fi, err := os.Stat(f.path)
	if err != nil || fi.IsDir() {
		return f.pendingResult()
	}
	f.delay = f.cfg.Poll
	ino := fileInode(fi)

	// 桌面端已通过 session.chat.page 拉取到 InitialFrom 时，验证其仍对齐当前普通 JSONL 文件行首后直接进入增量跟随，
	// 避免订阅建立瞬间把同一页历史重复推一遍。
	if !f.ready && !f.seeded && f.cfg.InitialFrom > 0 {
		f.seeded = true
		if f.trySeedFrom(fi, ino, f.cfg.InitialFrom) {
			if fi.Size() == f.pos {
				return Result{Kind: KindNone, EndOffset: f.pos, Wait: f.cfg.Poll}
			}
		}
	}

	needFull := !f.ready || ino != f.inode || fi.Size() < f.pos || (f.hasMark && !f.mark.Still(f.path))
	if needFull {
		return f.readFull(fi, ino)
	}
	if fi.Size() == f.pos {
		return Result{Kind: KindNone, EndOffset: f.pos, Wait: f.cfg.Poll}
	}
	msgs, next, err := f.cursor.ReadNew(f.cfg.Agent, f.path, f.pos)
	if err != nil {
		if errors.Is(err, history.ErrChatRewound) {
			// Antigravity step_index 回退：立刻用最新分支整页替换，清除废弃条目。
			f.pos = 0
			f.inode = 0
			f.hasMark = false
			f.cursor = history.ChatCursor{}
			if fi2, serr := os.Stat(f.path); serr == nil && !fi2.IsDir() {
				return f.readFull(fi2, fileInode(fi2))
			}
			return Result{Kind: KindError, Err: err, Wait: f.cfg.Poll}
		}
		return Result{Kind: KindError, Err: err, Wait: f.cfg.Poll}
	}
	f.pos = next
	f.updateFileMark()
	if len(msgs) == 0 {
		return Result{Kind: KindNone, EndOffset: f.pos, Wait: f.cfg.Poll}
	}
	return Result{Kind: KindAppended, Messages: msgs, EndOffset: f.pos, Wait: f.cfg.Poll}
}

func (f *Follower) readFull(fi os.FileInfo, ino uint64) Result {
	page, err := history.ReadChatTailBudget(f.cfg.Agent, f.cfg.SessionID, f.path, f.cfg.Limit, 0, f.cfg.Budget)
	if err != nil {
		return Result{Kind: KindError, Err: err, Wait: f.cfg.Poll}
	}
	if page.Messages == nil {
		page.Messages = []history.ChatMessage{}
	}
	kind := KindSnapshot
	if f.ready {
		kind = KindReplacement
	}
	f.ready = true
	f.announced = true
	f.inode = ino
	f.cursor = history.ChatCursor{}
	endOffset := page.EndOffset
	switch {
	case f.isZst():
		// 压缩归档 rollout 不再追加；f.pos 记录磁盘压缩体积以对齐 tickFile 的 fi.Size() 判定，
		// Result.EndOffset 保留解压后偏移供翻页与前端追踪。
		f.pos = fi.Size()
		if endOffset <= 0 {
			endOffset = f.pos
		}
	case f.hasPhysicalByteOffset():
		f.pos = history.CompleteLineOffset(f.path, fi.Size())
		endOffset = f.pos
	default:
		if page.EndOffset > 0 {
			f.pos = page.EndOffset
		} else {
			f.pos = history.CompleteLineOffset(f.path, fi.Size())
		}
		endOffset = f.pos
	}
	if f.cfg.Agent == "antigravity" {
		f.cursor.SeedAntigravity(f.path, page.Messages)
	}
	f.updateFileMark()
	return Result{
		Kind:         kind,
		Messages:     page.Messages,
		BeforeOffset: page.BeforeOffset,
		EndOffset:    endOffset,
		HasMore:      page.HasMore,
		Wait:         f.cfg.Poll,
	}
}

func (f *Follower) trySeedFrom(fi os.FileInfo, ino uint64, from int64) bool {
	if !f.canSeedFromOffset() || from <= 0 || from > fi.Size() {
		return false
	}
	file, err := os.Open(f.path)
	if err != nil {
		return false
	}
	var prev [1]byte
	_, rerr := file.ReadAt(prev[:], from-1)
	file.Close()
	if rerr != nil || prev[0] != '\n' {
		return false
	}
	f.ready = true
	f.announced = true
	f.inode = ino
	f.pos = from
	f.updateFileMark()
	return true
}

func (f *Follower) isZst() bool {
	return strings.HasSuffix(strings.ToLower(f.path), ".zst")
}

func (f *Follower) canSeedFromOffset() bool {
	if f.cfg.Agent == "grok" || f.isZst() {
		return false
	}
	_, _, isOC := history.OpenCodeSource(f.path)
	return !isOC
}

func (f *Follower) hasPhysicalByteOffset() bool {
	if f.isZst() {
		return false
	}
	_, _, isOC := history.OpenCodeSource(f.path)
	return !isOC
}

func (f *Follower) updateFileMark() {
	if !f.hasPhysicalByteOffset() || f.pos <= 0 {
		f.hasMark = false
		return
	}
	if m, ok := history.MarkFile(f.path, f.pos); ok {
		f.mark = m
		f.hasMark = true
	} else {
		f.hasMark = false
	}
}

func (f *Follower) pendingResult() Result {
	wait := f.delay
	f.delay *= 2
	if f.delay > f.cfg.PollMax {
		f.delay = f.cfg.PollMax
	}
	if f.delay < f.cfg.Poll {
		f.delay = f.cfg.Poll
	}
	if !f.announced {
		f.announced = true
		return Result{Kind: KindPending, Messages: []history.ChatMessage{}, Wait: wait}
	}
	return Result{Kind: KindNone, Wait: wait}
}
