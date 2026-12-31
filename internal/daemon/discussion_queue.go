package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"posse/internal/rpc"
	"posse/internal/store"
)

type discQueueEnqueueParams struct {
	Discussion          string                        `json:"discussion"`
	Body                string                        `json:"body"`
	Quote               string                        `json:"quote,omitempty"`
	Target              string                        `json:"target,omitempty"`
	ClientID            string                        `json:"clientId,omitempty"`
	Attachments         []discAttachIn                `json:"attachments,omitempty"`
	RecalledAttachments []store.RecalledAttachmentRef `json:"recalledAttachments,omitempty"`
	SyncToLark          bool                          `json:"syncToLark,omitempty"`
}

// discQueueItemParams 用于 recall / remove / sendNow 等单条队列项操作：
// 规范主键字段为 id（对齐 session.chat.queue.*），queueId 仅作兼容别名保留。
type discQueueItemParams struct {
	Discussion   string `json:"discussion"`
	ID           string `json:"id"`
	QueueID      string `json:"queueId,omitempty"`
	AttachmentID string `json:"attachmentId,omitempty"`
}

type discQueueResumeParams struct {
	Discussion string `json:"discussion"`
}

type discQueueResult struct {
	Discussion       string                    `json:"discussion"`
	Item             *store.DiscQueuedMessage  `json:"item,omitempty"`
	Duplicate        bool                      `json:"duplicate,omitempty"`
	QueuedDrafts     []store.DiscQueuedMessage `json:"queuedDrafts"`
	QueuePaused      bool                      `json:"queuePaused,omitempty"`
	QueuePauseReason string                    `json:"queuePauseReason,omitempty"`
	QueuePauseError  string                    `json:"queuePauseError,omitempty"`
}

type discQueueRecallResult struct {
	Discussion       string                    `json:"discussion"`
	Item             store.DiscQueuedMessage   `json:"item"`
	RecalledToken    string                    `json:"recalledToken"`
	QueuedDrafts     []store.DiscQueuedMessage `json:"queuedDrafts"`
	QueuePaused      bool                      `json:"queuePaused,omitempty"`
	QueuePauseReason string                    `json:"queuePauseReason,omitempty"`
	QueuePauseError  string                    `json:"queuePauseError,omitempty"`
}

type discQueueSendNowResult struct {
	Discussion       string                    `json:"discussion"`
	Message          store.DiscMessage         `json:"message"`
	Execution        *store.Execution          `json:"execution,omitempty"`
	Executions       []store.Execution         `json:"executions,omitempty"`
	QueuedDrafts     []store.DiscQueuedMessage `json:"queuedDrafts"`
	QueuePaused      bool                      `json:"queuePaused,omitempty"`
	QueuePauseReason string                    `json:"queuePauseReason,omitempty"`
	QueuePauseError  string                    `json:"queuePauseError,omitempty"`
}

// discQueueNow 供单测覆盖租约过期校验时钟。
var discQueueNow = time.Now

// holdDiscDispatch 在 sendNow 停前序与提升期间抑制指定讨论的后台派发：
// 当 drain 为 true 时执行一次 d.disc.mu 栅栏锁同步，确保已越过 isDiscDispatchHeld 的在途 dispatchMember 完整退出；
// 若目标成员已处于 ExecStarting（其 startRound 正持 d.disc.mu 等待 discLaunch），调用方传 drain=false 避免阻塞。
func (d *Daemon) holdDiscDispatch(discKey string, drain bool) func() {
	if discKey == "" {
		return func() {}
	}
	d.disc.promoteHoldMu.Lock()
	if d.disc.promoteHold == nil {
		d.disc.promoteHold = map[string]int{}
	}
	d.disc.promoteHold[discKey]++
	d.disc.promoteHoldMu.Unlock()
	if drain {
		d.disc.mu.Lock()
		d.disc.mu.Unlock()
	}
	released := false
	return func() {
		if released {
			return
		}
		released = true
		d.disc.promoteHoldMu.Lock()
		if n := d.disc.promoteHold[discKey]; n <= 1 {
			delete(d.disc.promoteHold, discKey)
		} else {
			d.disc.promoteHold[discKey] = n - 1
		}
		d.disc.promoteHoldMu.Unlock()
	}
}

// lockDiscAttachments 按讨论串行化召回附件复用（校验→写库）与物理附件目录清理（零引用复核→os.RemoveAll），
// 消除跨事务 TOCTOU 删掉刚提交正式消息/队列项附件的窗口；锁序严格位于 withWorkspaceOp 内、store.withTx 外。
func (d *Daemon) lockDiscAttachments(discKey string) func() {
	if discKey == "" {
		return func() {}
	}
	d.disc.attLockMu.Lock()
	if d.disc.attLocks == nil {
		d.disc.attLocks = map[string]*termLockEntry{}
	}
	e := d.disc.attLocks[discKey]
	if e == nil {
		e = &termLockEntry{}
		d.disc.attLocks[discKey] = e
	}
	e.refs++
	d.disc.attLockMu.Unlock()
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		d.disc.attLockMu.Lock()
		e.refs--
		if e.refs == 0 && d.disc.attLocks[discKey] == e {
			delete(d.disc.attLocks, discKey)
		}
		d.disc.attLockMu.Unlock()
	}
}

func (d *Daemon) isDiscDispatchHeld(discKey string) bool {
	if discKey == "" {
		return false
	}
	d.disc.promoteHoldMu.Lock()
	n := d.disc.promoteHold[discKey]
	d.disc.promoteHoldMu.Unlock()
	return n > 0
}

func (d *Daemon) authorizeDiscQueueMutation(ctx context.Context, raw json.RawMessage, method string) error {
	if err := d.deskRejectTerminalPeer(ctx, method); err != nil {
		return err
	}
	if err := d.userOnly(raw); err != nil {
		return err
	}
	return d.rejectReadOnlyBotMutation(ctx, "")
}

func (d *Daemon) buildDiscQueueResult(ctx context.Context, discKey string, item *store.DiscQueuedMessage, dup bool) (discQueueResult, error) {
	drafts, paused, reason, pauseErr, err := d.store.DiscQueueSnapshot(ctx, discKey)
	if err != nil {
		return discQueueResult{}, discError(err)
	}
	if drafts == nil {
		drafts = []store.DiscQueuedMessage{}
	}
	return discQueueResult{
		Discussion:       discKey,
		Item:             item,
		Duplicate:        dup,
		QueuedDrafts:     drafts,
		QueuePaused:      paused,
		QueuePauseReason: reason,
		QueuePauseError:  pauseErr,
	}, nil
}

func (d *Daemon) discProjectRoot(disc store.Discussion) string {
	if d.store != nil && disc.ProjectID != "" {
		if proj, err := d.store.FindProject(disc.ProjectID); err == nil && proj.Path != "" {
			return proj.Path
		}
	}
	return disc.ProjectPath
}

// validateDiscAttachmentOnDisk 校验附件路径严格位于讨论附件目录内且为普通文件（拒绝符号链接逃逸）。
func (d *Daemon) validateDiscAttachmentOnDisk(disc store.Discussion, a store.Attachment) (string, error) {
	root := d.discProjectRoot(disc)
	if root == "" {
		return "", rpc.Errorf(rpc.CodeNotFound, "discussion attachment not found")
	}
	rel := filepath.Join(store.AttachmentDir(disc.LocalID), a.ID, safeFileName(a.Name))
	if filepath.Clean(a.Path) != rel {
		return "", rpc.Errorf(rpc.CodeBadRequest, "invalid discussion attachment path")
	}
	full := filepath.Join(root, rel)
	lst, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return "", rpc.Errorf(rpc.CodeNotFound, "discussion attachment not found")
		}
		return "", err
	}
	if lst.Mode()&os.ModeSymlink != 0 || !lst.Mode().IsRegular() {
		return "", rpc.Errorf(rpc.CodeBadRequest, "invalid discussion attachment path")
	}
	if lst.Size() > discMaxAttachSize {
		return "", rpc.Errorf(rpc.CodeBadRequest, "invalid discussion attachment range")
	}
	dir := filepath.Join(root, filepath.Dir(rel))
	realDir, e1 := filepath.EvalSymlinks(dir)
	realName, e2 := filepath.EvalSymlinks(full)
	realRoot, e3 := filepath.EvalSymlinks(root)
	contained := func(base, path string) bool {
		r, e := filepath.Rel(base, path)
		return e == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
	}
	if e1 != nil || e2 != nil || e3 != nil {
		return "", rpc.Errorf(rpc.CodeNotFound, "discussion attachment not found")
	}
	if realDir != filepath.Join(realRoot, filepath.Dir(rel)) || !contained(realDir, realName) {
		return "", rpc.Errorf(rpc.CodeBadRequest, "invalid discussion attachment path")
	}
	return realName, nil
}

// resolveRecalledAttachments 在事务外校验 24h 召回附件租约并复核磁盘文件仍存在且未越界，供桌面与移动端免重传复用。
func (d *Daemon) resolveRecalledAttachments(disc store.Discussion, refs []store.RecalledAttachmentRef) ([]store.Attachment, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if len(refs) > discMaxAttachments {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "at most %d attachments per message", discMaxAttachments)
	}
	atts, err := d.store.LookupRecalledAttachments(disc.Key, refs, discQueueNow())
	if err != nil {
		return nil, discError(err)
	}
	for _, a := range atts {
		if _, err := d.validateDiscAttachmentOnDisk(disc, a); err != nil {
			return nil, err
		}
	}
	return atts, nil
}

// removeDiscAttachmentDirs 在按讨论加锁并再次核验数据库零引用后，删除未引用附件目录（仅限 AttachmentDir(localID)/a_* 真实目录）。
func (d *Daemon) removeDiscAttachmentDirs(disc store.Discussion, attIDs []string) {
	if len(attIDs) == 0 || disc.LocalID == "" {
		return
	}
	root := d.discProjectRoot(disc)
	if root == "" {
		return
	}
	unlockAtt := d.lockDiscAttachments(disc.Key)
	defer unlockAtt()

	var refs map[string]bool
	if d.store != nil {
		var err error
		refs, err = d.store.ReferencedAttachmentIDs(disc.Key)
		if err != nil {
			// 复核失败时宁可留待启动清扫，也不冒误删正式附件的风险。
			return
		}
	}
	base := filepath.Join(root, store.AttachmentDir(disc.LocalID))
	for _, attID := range attIDs {
		if attID == "" || refs[attID] || !strings.HasPrefix(attID, "a_") || filepath.Base(attID) != attID || strings.ContainsAny(attID, `/\`) {
			continue
		}
		dir := filepath.Join(base, attID)
		fi, err := os.Lstat(dir)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			continue
		}
		_ = os.RemoveAll(dir)
	}
}

func (d *Daemon) removeDiscAttachmentDirsByKey(discKey string, attIDs []string) {
	if len(attIDs) == 0 || discKey == "" || d.store == nil {
		return
	}
	if disc, err := d.store.Discussion(discKey); err == nil {
		d.removeDiscAttachmentDirs(disc, attIDs)
	}
}

// purgeExpiredDiscRecalls 清理已超过 24h TTL 的召回记录并回收其零引用附件目录。
func (d *Daemon) purgeExpiredDiscRecalls() {
	if d.store == nil || !d.canDispatch() {
		return
	}
	cutoff := discQueueNow().Add(-store.DiscQueueRecallTTL)
	cleanup, err := d.store.PurgeExpiredRecalledDiscMessages(cutoff)
	if err != nil {
		log.Printf("discussion queue recall purge: %v", err)
		return
	}
	for discKey, attIDs := range cleanup {
		d.removeDiscAttachmentDirsByKey(discKey, attIDs)
	}
}

// sweepOrphanDiscAttachments 在守护进程启动时清扫既不被 disc_messages 也不被 disc_queued_messages 引用的孤儿附件目录。
// minAge > 0 时跳过最近刚落盘的目录，避免与并发入队/发帖事务产生磁盘竞态。
func (d *Daemon) sweepOrphanDiscAttachments(minAge time.Duration) int {
	if d.store == nil {
		return 0
	}
	discs, err := d.store.Discussions()
	if err != nil {
		return 0
	}
	now := discQueueNow()
	removed := 0
	for _, disc := range discs {
		if disc.LocalID == "" {
			continue
		}
		root := d.discProjectRoot(disc)
		if root == "" {
			continue
		}
		base := filepath.Join(root, store.AttachmentDir(disc.LocalID))
		unlockAtt := d.lockDiscAttachments(disc.Key)
		entries, rerr := os.ReadDir(base)
		if rerr != nil || len(entries) == 0 {
			unlockAtt()
			continue
		}
		refs, rerr := d.store.ReferencedAttachmentIDs(disc.Key)
		if rerr != nil {
			unlockAtt()
			continue
		}
		for _, ent := range entries {
			name := ent.Name()
			if !strings.HasPrefix(name, "a_") || ent.Type()&os.ModeSymlink != 0 || !ent.IsDir() {
				continue
			}
			if refs[name] {
				continue
			}
			dir := filepath.Join(base, name)
			fi, lerr := os.Lstat(dir)
			if lerr != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
				continue
			}
			if minAge > 0 && now.Sub(fi.ModTime()) < minAge {
				continue
			}
			if os.RemoveAll(dir) == nil {
				removed++
			}
		}
		unlockAtt()
	}
	return removed
}

// discQueueEnqueue 将待发消息写入 disc_queued_messages 持久化预发送队列：
// 事务外完成本地文件 Lstat 校验与附件落盘（或复用 24h 内召回附件），事务内仅做纯 SQL 写入、租约复核与幂等去重；
// 入队阶段不落 disc_messages，不触发飞书外发。
func (d *Daemon) discQueueEnqueue(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeDiscQueueMutation(ctx, raw, "discussion.queue.enqueue"); err != nil {
		return nil, err
	}
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		var p discQueueEnqueueParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		disc, err := d.discussion(p.Discussion)
		if err != nil {
			return nil, err
		}
		if disc.Status != store.DiscussionActive {
			return nil, discError(store.ErrArchived)
		}
		p.Body = strings.TrimSpace(p.Body)
		if p.Body == "" && len(p.Attachments) == 0 && len(p.RecalledAttachments) == 0 {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "message text required")
		}
		if len(p.Body) > discMaxBody {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "message is longer than %d KiB; attach it as a file", discMaxBody>>10)
		}
		if !utf8.ValidString(p.Body) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "message is not valid UTF-8")
		}
		if len(p.Attachments)+len(p.RecalledAttachments) > discMaxAttachments {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "at most %d attachments per message", discMaxAttachments)
		}
		p.ClientID = strings.TrimSpace(p.ClientID)
		if p.ClientID != "" {
			if old, gerr := d.store.DiscQueuedMessageByClientID(disc.Key, p.ClientID); gerr == nil {
				switch old.State {
				case store.DiscQueueStateQueued, store.DiscQueueStatePromoting, store.DiscQueueStatePromoted:
					return d.buildDiscQueueResult(opCtx, disc.Key, &old, true)
				default:
					return nil, rpc.Errorf(rpc.CodeConflict, "queued message was already %s", old.State)
				}
			}
		}

		targetID := ""
		if rawTarget := strings.TrimSpace(p.Target); rawTarget != "" {
			t, ferr := d.findMember(disc, rawTarget, "")
			if ferr != nil {
				return nil, ferr
			}
			targetID = t.ID
		} else if tid, derr := d.defaultDirectBotTarget(opCtx, disc); derr != nil {
			return nil, derr
		} else {
			targetID = tid
		}

		// 事务外落盘新附件到正式 AttachmentDir(disc.LocalID)/<attID>/<safeName>；
		// 涉及召回附件复用时在讨论级附件锁内完成租约/磁盘校验与入库，阻断并发过期清扫删盘窗口。
		copiedAtts, cleanup, err := d.copyAttachments(disc, p.Attachments)
		if err != nil {
			return nil, err
		}
		var unlockAtt func()
		var recalledAtts []store.Attachment
		if len(p.RecalledAttachments) > 0 {
			unlockAtt = d.lockDiscAttachments(disc.Key)
			recalledAtts, err = d.resolveRecalledAttachments(disc, p.RecalledAttachments)
			if err != nil {
				unlockAtt()
				cleanup()
				return nil, err
			}
		}
		atts := make([]store.Attachment, 0, len(recalledAtts)+len(copiedAtts))
		atts = append(atts, recalledAtts...)
		atts = append(atts, copiedAtts...)

		item, dup, err := d.store.EnqueueDiscMessage(store.EnqueueDiscMessageInput{
			Discussion:          disc.Key,
			ClientID:            p.ClientID,
			Target:              targetID,
			Body:                p.Body,
			Quote:               strings.TrimSpace(p.Quote),
			Attachments:         atts,
			RecalledAttachments: p.RecalledAttachments,
			SyncToLark:          p.SyncToLark,
			At:                  discQueueNow(),
		})
		if unlockAtt != nil {
			unlockAtt()
		}
		if err != nil || dup {
			cleanup()
		}
		if err != nil {
			return nil, discError(err)
		}
		d.taskNotify()
		if !dup {
			d.discKick()
		}
		return d.buildDiscQueueResult(opCtx, disc.Key, &item, dup)
	})
}

// discQueueRecall 将一条 queued 预发送项原子转为 state='recalled' 并签发 24h 召回令牌，
// 保留磁盘附件目录供前端免重传编辑复用；若并发时已被提升或正在 sendNow 预占返回 409 Conflict。
func (d *Daemon) discQueueRecall(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeDiscQueueMutation(ctx, raw, "discussion.queue.recall"); err != nil {
		return nil, err
	}
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		var p discQueueItemParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		qid := cmp.Or(strings.TrimSpace(p.ID), strings.TrimSpace(p.QueueID))
		if qid == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "queue id required")
		}
		disc, err := d.discussion(p.Discussion)
		if err != nil {
			return nil, err
		}
		recalled, err := d.store.RecallDiscQueuedMessage(disc.Key, qid, discQueueNow())
		if err != nil {
			return nil, discError(err)
		}
		d.taskNotify()
		snap, err := d.buildDiscQueueResult(opCtx, disc.Key, nil, false)
		if err != nil {
			return nil, err
		}
		return discQueueRecallResult{
			Discussion:       disc.Key,
			Item:             recalled,
			RecalledToken:    recalled.RecalledToken,
			QueuedDrafts:     snap.QueuedDrafts,
			QueuePaused:      snap.QueuePaused,
			QueuePauseReason: snap.QueuePauseReason,
			QueuePauseError:  snap.QueuePauseError,
		}, nil
	})
}

// discQueueRemove 删除整条预发送项，或在传入 attachmentId 时仅移除该条中的单张附件（删空时自动删整条），
// 并在事务外安全清理零引用附件目录。
func (d *Daemon) discQueueRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeDiscQueueMutation(ctx, raw, "discussion.queue.remove"); err != nil {
		return nil, err
	}
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		var p discQueueItemParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		qid := cmp.Or(strings.TrimSpace(p.ID), strings.TrimSpace(p.QueueID))
		if qid == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "queue id required")
		}
		disc, err := d.discussion(p.Discussion)
		if err != nil {
			return nil, err
		}
		removed, deleteAttIDs, err := d.store.RemoveDiscQueuedMessage(disc.Key, qid, strings.TrimSpace(p.AttachmentID))
		if err != nil {
			return nil, discError(err)
		}
		d.removeDiscAttachmentDirs(disc, deleteAttIDs)
		d.taskNotify()
		return d.buildDiscQueueResult(opCtx, disc.Key, removed, false)
	})
}

// discQueueSendNow 立即提升并发送指定预发送项：
// 1. 校验目标成员归属（d.mine）、未暂停且队首无 held/blocked 栅栏；
// 2. 停前序前先以 CAS 预占 queued→promoting 防止并发 recall/remove/双发 sendNow 误杀前序轮次；
// 3. 抑制并排空在途 dispatchMember 后中止前序运行轮次（含 starting，running 态原生 claude/codex 优先软停）；
// 4. 原子提升为正式消息并置顶 QueueOrder，有余项时保留原 queue_paused 状态，仅队列变空才清零。
func (d *Daemon) discQueueSendNow(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeDiscQueueMutation(ctx, raw, "discussion.queue.sendNow"); err != nil {
		return nil, err
	}
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		var p discQueueItemParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		qid := cmp.Or(strings.TrimSpace(p.ID), strings.TrimSpace(p.QueueID))
		if qid == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "queue id required")
		}
		disc, err := d.discussion(p.Discussion)
		if err != nil {
			return nil, err
		}
		if disc.Status != store.DiscussionActive {
			return nil, discError(store.ErrArchived)
		}
		q, err := d.store.DiscQueuedMessage(qid)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				if _, _, merr := d.store.MessageByClientIDMulti(disc.Key, "discq-"+qid); merr == nil {
					return nil, rpc.Errorf(rpc.CodeConflict, "queued message already promoted")
				}
			}
			return nil, discError(err)
		}
		if q.Discussion != disc.Key {
			return nil, rpc.Errorf(rpc.CodeNotFound, "queued message %s not found", qid)
		}
		if q.State != store.DiscQueueStateQueued {
			return nil, rpc.Errorf(rpc.CodeConflict, "queued message %s is %s", qid, q.State)
		}

		targetID := strings.TrimSpace(q.Target)
		if targetID == "" {
			tid, derr := d.defaultDirectBotTarget(opCtx, disc)
			if derr != nil {
				return nil, derr
			}
			targetID = tid
		}

		checkMember := func() (active *store.Execution, hasStarting bool, cerr error) {
			if targetID == "" {
				return nil, false, nil
			}
			m, merr := d.store.Member(targetID)
			if merr != nil {
				return nil, false, discError(merr)
			}
			if m.RemovedAt != nil {
				return nil, false, rpc.Errorf(rpc.CodeNotFound, "member %s was removed", m.ID)
			}
			if !d.mine(m.Owner) {
				return nil, false, notYours(m.Name)
			}
			if m.Paused != "" {
				return nil, false, rpc.Errorf(rpc.CodeConflict, "member %s is paused (%s)", m.Name, m.Paused)
			}
			mq, qerr := d.store.MemberQueue(m.ID)
			if qerr != nil {
				return nil, false, discError(qerr)
			}
			for i := range mq {
				switch mq[i].State {
				case store.ExecHeld, store.ExecBlocked:
					return nil, false, rpc.Errorf(rpc.CodeConflict, "member %s has a %s execution ahead in queue", m.Name, mq[i].State)
				case store.ExecStarting:
					hasStarting = true
					if active == nil {
						if !d.mine(mq[i].Owner) {
							return nil, false, notYours(m.Name)
						}
						x := mq[i]
						active = &x
					}
				case store.ExecRunning, store.ExecWaiting:
					if active == nil {
						if !d.mine(mq[i].Owner) {
							return nil, false, notYours(m.Name)
						}
						x := mq[i]
						active = &x
					}
				}
			}
			return active, hasStarting, nil
		}

		_, preStarting, err := checkMember()
		if err != nil {
			return nil, err
		}

		// 先对目标条目做 queued→promoting 原子预占，确保停前序窗口内不会被并发 recall/remove/重复 sendNow 抢占。
		if _, berr := d.store.BeginPromoteDiscQueuedMessage(disc.Key, q.ID); berr != nil {
			return nil, discError(berr)
		}
		finalized := false
		defer func() {
			if !finalized {
				_ = d.store.AbortPromoteDiscQueuedMessage(disc.Key, q.ID)
			}
		}()

		// 抑制后台派发并排空已进入的 dispatchMember（当前已处于 ExecStarting 时不等待持锁中的 discLaunch，防止阻塞）。
		releaseHold := d.holdDiscDispatch(disc.Key, !preStarting)
		defer releaseHold()

		// 排空在途 dispatchMember 后重新核验成员状态与最新活跃轮次。
		activeExec, _, err := checkMember()
		if err != nil {
			return nil, err
		}
		if activeExec != nil {
			if serr := d.stopActiveExecution(opCtx, *activeExec, stopExecOptions{
				mode:            stopExecUser,
				rejectStarting:  false,
				pauseLocalQueue: false,
				skipKick:        true,
			}); serr != nil {
				return nil, serr
			}
		}

		promoted, err := d.store.PromoteDiscQueuedMessage(store.PromoteDiscQueuedInput{
			Discussion:      disc.Key,
			QueueID:         q.ID,
			ResolvedTarget:  targetID,
			FrontOfQueue:    true,
			RequireUnpaused: false,
			FromPromoting:   true,
			At:              discQueueNow(),
		})
		if err != nil {
			return nil, discError(err)
		}
		finalized = true
		releaseHold()

		if promoted.WasEmptyBefore && disc.BotID != "" && promoted.Message.Body != "" {
			d.maybeAutoTitleBotChat(disc, promoted.Message.Body)
		}
		d.taskNotify()
		d.larkOnDesktopUserMessage(disc.Key, promoted.Message.Body, promoted.Draft.SyncToLark)
		if len(promoted.Executions) > 0 {
			d.discKick()
		}

		snap, err := d.buildDiscQueueResult(opCtx, disc.Key, nil, false)
		if err != nil {
			return nil, err
		}
		res := discQueueSendNowResult{
			Discussion:       disc.Key,
			Message:          promoted.Message,
			Executions:       promoted.Executions,
			QueuedDrafts:     snap.QueuedDrafts,
			QueuePaused:      snap.QueuePaused,
			QueuePauseReason: snap.QueuePauseReason,
			QueuePauseError:  snap.QueuePauseError,
		}
		if len(promoted.Executions) > 0 {
			first := promoted.Executions[0]
			res.Execution = &first
		}
		return res, nil
	})
}

// discQueueResume 解除讨论预发送队列的暂停状态并唤醒调度器继续按序发送。
func (d *Daemon) discQueueResume(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeDiscQueueMutation(ctx, raw, "discussion.queue.resume"); err != nil {
		return nil, err
	}
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		var p discQueueResumeParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		disc, err := d.discussion(p.Discussion)
		if err != nil {
			return nil, err
		}
		if err := d.store.ResumeDiscQueue(disc.Key); err != nil {
			return nil, discError(err)
		}
		d.taskNotify()
		d.discKick()
		return d.buildDiscQueueResult(opCtx, disc.Key, nil, false)
	})
}
