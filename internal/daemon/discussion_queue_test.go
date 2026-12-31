package daemon

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"image"
	pngenc "image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

func writeTinyPNG(t *testing.T, dir, name string) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	if err := pngenc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p, buf.Bytes()
}

func TestDiscQueueEnqueueIdempotencySymlinkRemoveRecallAndMobile(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.disc.settle = 0
	m := addMember(t, d, disc, "Alice", "claude")

	// 让成员先处于忙碌运行中，确保后续入队留在预发送队列而不是立刻提升。
	firstPost := postTo(t, d, disc, "busy turn", m.ID, "p-busy")
	waitExec(t, d, firstPost.Execution.ID, store.ExecRunning)

	srcDir := t.TempDir()
	img1Path, img1Bytes := writeTinyPNG(t, srcDir, "one.png")
	img2Path, _ := writeTinyPNG(t, srcDir, "two.png")

	// 1. 拒绝符号链接附件（enqueue 与 post 均严格用 os.Lstat 拒绝）
	symPath := filepath.Join(srcDir, "sym.png")
	if err := os.Symlink(img1Path, symPath); err != nil {
		t.Fatal(err)
	}
	if _, err := callErr(d.discQueueEnqueue, map[string]any{
		"discussion":  disc.Key,
		"target":      m.ID,
		"body":        "symlink test",
		"attachments": []any{map[string]any{"path": symPath, "name": "sym.png"}},
	}); err == nil {
		t.Fatal("enqueue accepted symlink attachment")
	}
	if _, err := callErr(d.discPost, map[string]any{
		"discussion":  disc.Key,
		"target":      m.ID,
		"body":        "symlink post",
		"attachments": []any{map[string]any{"path": symPath, "name": "sym.png"}},
	}); err == nil {
		t.Fatal("post accepted symlink attachment")
	}

	// 2. 正常入队（含 2 张图片）+ 同 clientId 幂等去重 + 推进 discSeq
	seqBefore, _ := d.store.DiscussionSeq()
	enqRes := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"clientId":   "dq-cid-1",
		"body":       "queued with two pics",
		"syncToLark": true,
		"attachments": []any{
			map[string]any{"path": img1Path, "name": "one.png"},
			map[string]any{"path": img2Path, "name": "two.png"},
		},
	}).(discQueueResult)
	if enqRes.Duplicate || enqRes.Item == nil || len(enqRes.QueuedDrafts) != 1 {
		t.Fatalf("unexpected enqueue result: %+v", enqRes)
	}
	if len(enqRes.Item.Attachments) != 2 {
		t.Fatalf("expected 2 attachments, got %+v", enqRes.Item.Attachments)
	}
	seqAfter, _ := d.store.DiscussionSeq()
	if seqAfter <= seqBefore {
		t.Fatalf("discSeq did not advance: %d -> %d", seqBefore, seqAfter)
	}
	enqDup := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"clientId":   "dq-cid-1",
		"body":       "queued with two pics",
		"attachments": []any{
			map[string]any{"path": img1Path, "name": "one.png"},
		},
	}).(discQueueResult)
	if !enqDup.Duplicate || enqDup.Item == nil || enqDup.Item.ID != enqRes.Item.ID {
		t.Fatalf("expected idempotent dedup, got %+v", enqDup)
	}

	// 3. 手机端凭 queueId 读取排队附件缩略图与原图（不暴露 path）
	att1 := enqRes.Item.Attachments[0]
	att2 := enqRes.Item.Attachments[1]
	thQ := mustMobileDisc(t, d, "phone-q", "attachment.thumb", map[string]any{
		"discussion": disc.Key,
		"queueId":    enqRes.Item.ID,
		"attachment": att1.ID,
	})
	if thQ["width"] != 16 || thQ["height"] != 16 {
		t.Fatalf("unexpected queue thumb: %+v", thQ)
	}
	readQ := mustMobileDisc(t, d, "phone-q", "attachment.read", map[string]any{
		"discussion": disc.Key,
		"queueId":    enqRes.Item.ID,
		"attachment": att1.ID,
	})
	if !bytes.Equal(readQ["content"].([]byte), img1Bytes) {
		t.Fatalf("queue attachment bytes mismatch")
	}

	// 4. remove 单删单张图片（att2 物理目录删除，att1 与整条队列项保留）
	att2Dir := filepath.Join(disc.ProjectPath, filepath.Dir(att2.Path))
	rmRes := call(t, d.discQueueRemove, map[string]any{
		"discussion":   disc.Key,
		"id":           enqRes.Item.ID,
		"attachmentId": att2.ID,
	}).(discQueueResult)
	if len(rmRes.QueuedDrafts) != 1 || len(rmRes.QueuedDrafts[0].Attachments) != 1 || rmRes.QueuedDrafts[0].Attachments[0].ID != att1.ID {
		t.Fatalf("unexpected drafts after single attachment remove: %+v", rmRes.QueuedDrafts)
	}
	if _, err := os.Stat(att2Dir); !os.IsNotExist(err) {
		t.Fatalf("expected removed unreferenced attachment dir %s to be deleted, err=%v", att2Dir, err)
	}

	// 5. recall 召回编辑 + 手机端凭 recalledToken 看缩略图并免重传复用附件重新入队 & 发帖
	recRes := call(t, d.discQueueRecall, map[string]any{
		"discussion": disc.Key,
		"id":         enqRes.Item.ID,
	}).(discQueueRecallResult)
	if recRes.RecalledToken == "" || len(recRes.QueuedDrafts) != 0 {
		t.Fatalf("unexpected recall result: %+v", recRes)
	}
	// queueId 已召回，不能再按 queueId 读取，但可按 recalledToken 读取
	if _, err := mobileDiscCall(d, "phone-q", "attachment.thumb", map[string]any{
		"discussion": disc.Key,
		"queueId":    enqRes.Item.ID,
		"attachment": att1.ID,
	}); err == nil {
		t.Fatal("recalled draft should not be readable via queueId")
	}
	thRec := mustMobileDisc(t, d, "phone-q", "attachment.thumb", map[string]any{
		"discussion":    disc.Key,
		"recalledToken": recRes.RecalledToken,
		"attachment":    att1.ID,
	})
	if thRec["width"] != 16 {
		t.Fatalf("unexpected recalled thumb: %+v", thRec)
	}
	// P2-3：同时传入 queueId 与 recalledToken 时应优先走 recalledToken 分支成功返回缩略图，不误报 404
	thBoth := mustMobileDisc(t, d, "phone-q", "attachment.thumb", map[string]any{
		"discussion":    disc.Key,
		"queueId":       enqRes.Item.ID,
		"recalledToken": recRes.RecalledToken,
		"attachment":    att1.ID,
	})
	if thBoth["width"] != 16 {
		t.Fatalf("expected thumb with both queueId+recalledToken to succeed, got %+v", thBoth)
	}

	// 移动端通过 discussion.queue.enqueue 免重传复用 recalledAttachments（同时验证出参剥离 path）
	mobEnq := mustMobileDisc(t, d, "phone-q", "queue.enqueue", map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"clientId":   "mob-re-enq",
		"body":       "edited from phone",
		"recalledAttachments": []any{
			map[string]any{"token": recRes.RecalledToken, "attachmentId": att1.ID},
		},
	})
	mobItem := mobEnq["item"].(map[string]any)
	mobAtt := mobItem["attachments"].([]any)[0].(map[string]any)
	if mobAtt["id"] != att1.ID {
		t.Fatalf("mobile reused attachment id = %v, want %s", mobAtt["id"], att1.ID)
	}
	if _, leaked := mobAtt["path"]; leaked {
		t.Fatalf("mobile queue.enqueue leaked host path: %+v", mobAtt)
	}

	// discussion.post 同样支持 recalledAttachments 免重传复用
	postReuse := call(t, d.discPost, map[string]any{
		"discussion": disc.Key,
		"body":       "direct post reusing recalled pic",
		"clientId":   "post-reuse-1",
		"recalledAttachments": []any{
			map[string]any{"token": recRes.RecalledToken, "attachmentId": att1.ID},
		},
	}).(discPostResult)
	if len(postReuse.Message.Attachments) != 1 || postReuse.Message.Attachments[0].ID != att1.ID {
		t.Fatalf("discPost recalledAttachments failed: %+v", postReuse.Message.Attachments)
	}

	// 6. worker 身份调用 5 个队列 RPC 均被 userOnly 拒绝
	runningX := waitExec(t, d, firstPost.Execution.ID, store.ExecRunning)
	for _, fn := range []func(context.Context, json.RawMessage) (any, error){
		d.discQueueEnqueue, d.discQueueRecall, d.discQueueRemove, d.discQueueSendNow, d.discQueueResume,
	} {
		if _, err := callErr(fn, map[string]any{"discussion": disc.Key, "caller": runningX.Worker}); err == nil {
			t.Fatal("task worker caller should be rejected on queue RPC")
		}
	}

	// 7. 孤儿附件目录清扫：人工创建未引用目录 a_orphan01，确认清扫只删孤儿、不删被引用的 att1
	orphanDir := filepath.Join(disc.ProjectPath, store.AttachmentDir(disc.LocalID), "a_orphan01")
	if err := os.MkdirAll(orphanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphanDir, "x.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := d.sweepOrphanDiscAttachments(0); n != 1 {
		t.Fatalf("sweepOrphanDiscAttachments = %d, want 1", n)
	}
	if _, err := os.Stat(orphanDir); !os.IsNotExist(err) {
		t.Fatalf("orphan dir still exists")
	}
	if _, err := os.Stat(filepath.Join(disc.ProjectPath, att1.Path)); err != nil {
		t.Fatalf("referenced attachment att1 should survive orphan sweep: %v", err)
	}
}

func TestDiscQueueSoftStopPauseVsExternalLarkStop(t *testing.T) {
	d, _, disc, m, getTerms := setupNativeStopHarness(t, "claude")

	// 发第一轮让原生 Claude 机器人进入运行中
	p1 := postTo(t, d, disc, "round one", m.ID, "r1")
	x1 := waitExec(t, d, p1.Execution.ID, store.ExecRunning)
	// 入队待发消息
	enq := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"body":       "queued after r1",
	}).(discQueueResult)
	if enq.Item == nil {
		t.Fatal("enqueue failed")
	}

	// 1. 房主点 discussion.stop：原生 Claude 走单 Esc 软停，且同一事务原子暂停本地预发送队列
	call(t, d.discStop, map[string]any{"execution": x1.ID})
	gotD, _ := d.store.Discussion(disc.Key)
	if !gotD.QueuePaused || gotD.QueuePauseReason != store.DiscQueuePauseUserStop {
		t.Fatalf("owner stop must pause local queue atomically, got paused=%v reason=%q", gotD.QueuePaused, gotD.QueuePauseReason)
	}
	terms := getTerms()
	if len(terms) != 1 || terms[0].escCount() != 1 {
		t.Fatalf("expected single Esc soft stop, got terms=%d esc=%d", len(terms), terms[0].escCount())
	}
	// 模拟 worker 回到空闲，验证暂停态下队列不会偷跑
	s := d.liveSession(x1.Worker)
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, Event: "Stop", At: time.Now()})
	d.dispatchAll()
	rem, _ := d.store.ListQueuedDiscMessages(disc.Key)
	if len(rem) != 1 || rem[0].ID != enq.Item.ID {
		t.Fatalf("paused draft must not auto-promote when worker becomes idle: %+v", rem)
	}

	// 2. resume 解除暂停后立刻触发提升并派发
	call(t, d.discQueueResume, map[string]any{"discussion": disc.Key})
	deadline := time.Now().Add(3 * time.Second)
	var promotedExec store.Execution
	for time.Now().Before(deadline) {
		xs, _ := d.store.Executions(disc.Key)
		for _, x := range xs {
			if x.ID != x1.ID && x.State == store.ExecRunning {
				promotedExec = x
				break
			}
		}
		if promotedExec.ID != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if promotedExec.ID == "" {
		t.Fatal("expected queued draft to promote and run after resume")
	}

	// 3. 飞书远端他人触发 StopExecutionBy 时，不得误暂停房主的本地预发送队列
	enq2 := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"body":       "owner queued while lark stops",
	}).(discQueueResult)
	if err := (larkHost{d: d}).StopExecutionBy(promotedExec.ID, "ou_colleague", "同事"); err != nil {
		t.Fatalf("lark StopExecutionBy: %v", err)
	}
	gotD, _ = d.store.Discussion(disc.Key)
	if gotD.QueuePaused {
		t.Fatalf("external Feishu /stop must NOT pause owner's local queue, got paused=%v reason=%q", gotD.QueuePaused, gotD.QueuePauseReason)
	}
	// worker 回到空闲后应自动派发 enq2
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, Event: "Stop", At: time.Now()})
	d.dispatchAll()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := d.store.ListQueuedDiscMessages(disc.Key)
		if len(list) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if list, _ := d.store.ListQueuedDiscMessages(disc.Key); len(list) != 0 {
		t.Fatalf("expected enq2 (%s) to auto-promote after external lark stop, still queued: %+v", enq2.Item.ID, list)
	}
}

func TestDiscQueueSendNowPreservesPauseCutsAheadOfLarkAndSkipsSettle(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	// 故意保留完整 1200ms discSettle，证明 sendNow 提升的消息带 "discq-" 前缀会跳过防抖立即派发。
	d.disc.settle = discSettle
	m := addMember(t, d, disc, "Alice", "claude")

	// 起一轮运行中任务
	p1 := postTo(t, d, disc, "first", m.ID, "lark-run-1")
	x1 := waitExec(t, d, p1.Execution.ID, store.ExecRunning)

	// 再排一条外部飞书 ExecQueued（创建时间更早）
	larkPost := postTo(t, d, disc, "external lark queued", m.ID, "lark-ext-queued")

	// 入队两条房主草稿，然后房主停止 x1 使队列进入暂停态
	q1 := call(t, d.discQueueEnqueue, map[string]any{"discussion": disc.Key, "target": m.ID, "body": "draft 1"}).((discQueueResult))
	q2 := call(t, d.discQueueEnqueue, map[string]any{"discussion": disc.Key, "target": m.ID, "body": "draft 2"}).((discQueueResult))
	call(t, d.discStop, map[string]any{"execution": x1.ID})

	gotD, _ := d.store.Discussion(disc.Key)
	if !gotD.QueuePaused {
		t.Fatal("expected queue paused after stop")
	}

	// 此时 larkPost 已被派发运行中；再对其点击 sendNow(q2)：
	// 1. 先中止前序运行中轮次（含 starting/running）
	// 2. 弹出 q2，保留 queue_paused=true（因 q1 仍在队列）
	// 3. 新执行 QueueOrder 置顶，并跳过 1200ms discSettle 快速进入 running（< 800ms）
	waitExec(t, d, larkPost.Execution.ID, store.ExecRunning)
	// 再插入一条新的飞书排队项验证置顶排序
	larkPost2 := postTo(t, d, disc, "external lark queued 2", m.ID, "lark-ext-queued-2")

	startAt := time.Now()
	snRes := call(t, d.discQueueSendNow, map[string]any{
		"discussion": disc.Key,
		"id":         q2.Item.ID,
	}).(discQueueSendNowResult)
	if !snRes.QueuePaused || len(snRes.QueuedDrafts) != 1 || snRes.QueuedDrafts[0].ID != q1.Item.ID {
		t.Fatalf("sendNow with remaining q1 must preserve paused=true, got paused=%v drafts=%+v", snRes.QueuePaused, snRes.QueuedDrafts)
	}
	if snRes.Execution == nil {
		t.Fatal("sendNow returned nil execution")
	}
	waitExec(t, d, snRes.Execution.ID, store.ExecRunning)
	if elapsed := time.Since(startAt); elapsed >= 900*time.Millisecond {
		t.Fatalf("sendNow waited for discSettle (%v), expected immediate dispatch", elapsed)
	}
	// larkPost2 仍排在 queued 之后未被抢跑
	lp2, _ := d.store.Execution(larkPost2.Execution.ID)
	if lp2.State != store.ExecQueued {
		t.Fatalf("expected larkPost2 to stay queued behind sendNow, got %s", lp2.State)
	}

	// 对仅剩的 q1 执行 sendNow：清空队列并清零 queue_paused
	snRes2 := call(t, d.discQueueSendNow, map[string]any{
		"discussion": disc.Key,
		"id":         q1.Item.ID,
	}).(discQueueSendNowResult)
	if snRes2.QueuePaused || len(snRes2.QueuedDrafts) != 0 {
		t.Fatalf("sendNow emptying queue must clear queue_paused, got paused=%v drafts=%+v", snRes2.QueuePaused, snRes2.QueuedDrafts)
	}
}

func TestDiscQueueRecallConcurrentWithDiscKickCAS(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.disc.settle = 0
	m := addMember(t, d, disc, "Alice", "claude")

	for i := range 6 {
		// 先暂停队列避免入队瞬间被踢走，再同步并发 resume/kick 与 recall。
		if err := d.store.SetDiscQueuePaused(disc.Key, true, store.DiscQueuePauseUserStop, ""); err != nil {
			t.Fatal(err)
		}
		enq := call(t, d.discQueueEnqueue, map[string]any{
			"discussion": disc.Key,
			"target":     m.ID,
			"body":       "cas msg",
		}).(discQueueResult)
		if err := d.store.ResumeDiscQueue(disc.Key); err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		var recErr error
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, recErr = callErr(d.discQueueRecall, map[string]any{"discussion": disc.Key, "id": enq.Item.ID})
		}()
		go func() {
			defer wg.Done()
			<-start
			d.dispatchAll()
		}()
		close(start)
		wg.Wait()

		_, _, msgErr := d.store.MessageByClientIDMulti(disc.Key, "discq-"+enq.Item.ID)
		if recErr == nil {
			if msgErr == nil {
				t.Fatalf("iter %d: both recall and promote succeeded!", i)
			}
		} else {
			var re *rpc.Error
			if !errors.As(recErr, &re) || re.Code != rpc.CodeConflict {
				t.Fatalf("iter %d: expected rpc Conflict when promoted first, got %v", i, recErr)
			}
			if msgErr != nil {
				t.Fatalf("iter %d: recall got conflict but promoted message not found: %v", i, msgErr)
			}
			// 停掉刚提升的执行以便下一轮干净重测
			xs, _ := d.store.MemberQueue(m.ID)
			for _, x := range xs {
				if store.ExecActive(x.State) {
					_ = d.stopActiveExecution(context.Background(), x, stopExecOptions{mode: stopExecForceHard})
				}
			}
		}
	}
}

func TestDiscQueueForceArchiveAndRestartAndSendFailed(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.disc.settle = 0
	m := addMember(t, d, disc, "Alice", "claude")

	// 让成员先跑一轮保持忙碌
	p1 := postTo(t, d, disc, "busy", m.ID, "b1")
	x1 := waitExec(t, d, p1.Execution.ID, store.ExecRunning)

	srcDir := t.TempDir()
	imgPath, _ := writeTinyPNG(t, srcDir, "cleanup.png")
	enq := call(t, d.discQueueEnqueue, map[string]any{
		"discussion":  disc.Key,
		"target":      m.ID,
		"body":        "will be cleaned",
		"attachments": []any{map[string]any{"path": imgPath, "name": "cleanup.png"}},
	}).(discQueueResult)
	attDir := filepath.Join(disc.ProjectPath, filepath.Dir(enq.Item.Attachments[0].Path))

	// 停止 x1（使队列暂停，无活跃执行），验证非强制 archive 与非强制 restart_session 均拒绝
	call(t, d.discStop, map[string]any{"execution": x1.ID})
	if _, err := callErr(d.discArchive, map[string]any{"discussion": disc.Key, "archived": true}); err == nil {
		t.Fatal("non-force archive should reject when queued drafts exist")
	}
	if _, err := callErr(d.discRestartSession, map[string]any{"discussion": disc.Key, "force": false}); err == nil {
		t.Fatal("non-force restart_session should reject when queued drafts exist")
	}

	// 强制归档应清理队列记录与零引用附件目录
	call(t, d.discArchive, map[string]any{"discussion": disc.Key, "archived": true, "force": true})
	if _, err := os.Stat(attDir); !os.IsNotExist(err) {
		t.Fatalf("force archive must remove unreferenced queue attachment dir %s", attDir)
	}
	if list, _ := d.store.ListQueuedDiscMessages(disc.Key); len(list) != 0 {
		t.Fatalf("expected empty queue after force archive, got %+v", list)
	}

	// 恢复讨论测试提升失败置 send_failed 暂停并保留原条目（队列项含失效 quote 导致 postMessageMultiTx 失败）。
	call(t, d.discArchive, map[string]any{"discussion": disc.Key, "archived": false})
	m2 := addMember(t, d, disc, "Bob", "claude")
	basePost := postTo(t, d, disc, "quote target", "", "q-base")
	if err := d.store.SetDiscQueuePaused(disc.Key, true, store.DiscQueuePauseUserStop, ""); err != nil {
		t.Fatal(err)
	}
	failDraft := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m2.ID,
		"body":       "draft with quote that disappears",
		"quote":      basePost.Message.ID,
	}).(discQueueResult)
	// 模拟引用目标在提升前失效（脏数据/异常）：先保持暂停态删掉被引用消息，再解除暂停并触发 dispatchAll，
	// 验证 dispatchMember 将队列置为 send_failed 暂停并完整保留原条目不丢数据。
	rawDB, err := sql.Open("sqlite", "file:"+filepath.Join(d.cfg.Home, "posse.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`DELETE FROM disc_messages WHERE id=?`, basePost.Message.ID); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	_ = rawDB.Close()
	if _, _, err := d.store.RemoveMemberWithCleanup(m.ID, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := d.store.SetDiscQueuePaused(disc.Key, false, "", ""); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	gotFailedDisc, _ := d.store.Discussion(disc.Key)
	if !gotFailedDisc.QueuePaused || gotFailedDisc.QueuePauseReason != store.DiscQueuePauseSendFailed || gotFailedDisc.QueuePauseError == "" {
		t.Fatalf("expected send_failed pause with error, got paused=%v reason=%q err=%q", gotFailedDisc.QueuePaused, gotFailedDisc.QueuePauseReason, gotFailedDisc.QueuePauseError)
	}
	keptDrafts, _ := d.store.ListQueuedDiscMessages(disc.Key)
	if len(keptDrafts) != 1 || keptDrafts[0].ID != failDraft.Item.ID {
		t.Fatalf("expected failed draft %s to be preserved, got %+v", failDraft.Item.ID, keptDrafts)
	}
	// 复核：用 Force RestartDiscussionSessions(force=true) 清理队列与附件
	srcDir2 := t.TempDir()
	imgPath2, _ := writeTinyPNG(t, srcDir2, "restart-clean.png")
	rstDraft := call(t, d.discQueueEnqueue, map[string]any{
		"discussion":  disc.Key,
		"target":      m2.ID,
		"body":        "cleaned by force restart",
		"attachments": []any{map[string]any{"path": imgPath2, "name": "restart-clean.png"}},
	}).(discQueueResult)
	rstAttDir := filepath.Join(disc.ProjectPath, filepath.Dir(rstDraft.Item.Attachments[0].Path))
	call(t, d.discRestartSession, map[string]any{"discussion": disc.Key, "force": true})
	if _, err := os.Stat(rstAttDir); !os.IsNotExist(err) {
		t.Fatalf("force restart_session must remove unreferenced queue attachment dir %s", rstAttDir)
	}
	if list, _ := d.store.ListQueuedDiscMessages(disc.Key); len(list) != 0 {
		t.Fatalf("expected empty queue after force restart_session, got %+v", list)
	}
}

func TestDiscQueueSendNowInterruptsStartingExecution(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.disc.settle = 0
	m := addMember(t, d, disc, "Starter", "claude")

	// 让第一次 launch 阻塞在 ExecStarting，直到 sendNow 中止前序后再放行，验证 sendNow 允许中断 starting 态且孤儿终端不覆盖新轮。
	startedCh := make(chan struct{})
	releaseFirst := make(chan struct{})
	origLaunch := d.disc.launch
	var launchMu sync.Mutex
	launchCount := 0
	d.disc.launch = func(w store.Workspace, name string, mod agent.Model, prompt string, env ...string) (*session, error) {
		launchMu.Lock()
		launchCount++
		n := launchCount
		launchMu.Unlock()
		if n == 1 {
			close(startedCh)
			<-releaseFirst
		}
		return origLaunch(w, name, mod, prompt, env...)
	}

	p1 := postTo(t, d, disc, "slow start", m.ID, "start-1")
	<-startedCh
	// 此时 startRound 正在 discLaunch 阻塞（持 d.disc.mu），直接查库确认处于 starting（不可调会锁 d.disc.mu 的 waitExec）。
	x1, err := d.store.Execution(p1.Execution.ID)
	if err != nil || x1.State != store.ExecStarting {
		t.Fatalf("expected starting execution, got %+v err=%v", x1, err)
	}

	enq := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"body":       "interrupt starting turn",
	}).(discQueueResult)

	snRes := call(t, d.discQueueSendNow, map[string]any{
		"discussion": disc.Key,
		"id":         enq.Item.ID,
	}).(discQueueSendNowResult)
	close(releaseFirst)

	gotX1, _ := d.store.Execution(x1.ID)
	if gotX1.State != store.ExecStopped {
		t.Fatalf("expected starting execution %s to be stopped by sendNow, got %s", x1.ID, gotX1.State)
	}
	if snRes.Execution == nil {
		t.Fatal("sendNow returned nil execution")
	}
	waitExec(t, d, snRes.Execution.ID, store.ExecRunning)
}

func TestDiscQueueMergedSchedulingOrderAndAutoTitle(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	d.disc.settle = 0
	// 创建机器人及两条并行会话（第二条会话支持首条消息自动命名）
	bot, err := d.store.SaveBot(store.Bot{Name: "Keke", Agent: "claude", Permission: store.BotPermAsk})
	if err != nil {
		t.Fatal(err)
	}
	c1 := call(t, d.botChatCreate, map[string]any{"id": bot.ID, "workspaceId": w.ID}).(map[string]any)
	_ = c1
	c2 := call(t, d.botChatCreate, map[string]any{"id": bot.ID, "workspaceId": w.ID}).(map[string]any)
	disc2 := c2["discussion"].(store.Discussion)
	mem2 := c2["member"].(store.Member)

	// 先暂停队列，写入一条较早的预发送草稿，再写入一条较晚的外部飞书 ExecQueued（暂停成员防止立即派发）
	if err := d.store.SetMemberPaused(mem2.ID, "hold for test"); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().Add(-10 * time.Second)
	origNow := discQueueNow
	discQueueNow = func() time.Time { return t0 }
	enq := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc2.Key,
		"body":       "自动标题首条排队消息",
	}).(discQueueResult)
	discQueueNow = origNow

	// 解暂停成员并触发一次派发：预发送草稿先于任何后续消息被提升，且触发 maybeAutoTitleBotChat
	if err := d.store.SetMemberPaused(mem2.ID, ""); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()

	gotD, _ := d.store.Discussion(disc2.Key)
	if gotD.Title != "自动标题首条排队消息" {
		t.Fatalf("expected auto title on promoted first bot chat message, got %q", gotD.Title)
	}
	if _, xs, err := d.store.MessageByClientIDMulti(disc2.Key, "discq-"+enq.Item.ID); err != nil || len(xs) != 1 {
		t.Fatalf("expected promoted message and execution, err=%v xs=%+v", err, xs)
	}
}

// TestDiscQueueRecallAttachmentPurgeTOCTOU 覆盖 P0-1：
//  1. 事务外完成 resolveRecalledAttachments 后，若后台过期清扫删掉了召回记录与附件目录，
//     EnqueueDiscMessage 与 PostMessageMulti 必须在事务内复核租约并返回 ErrNotFound，绝不产生悬空附件引用；
//  2. removeDiscAttachmentDirs 删除前在讨论级附件锁内复核 ReferencedAttachmentIDs，绝不误删已被新消息引用的目录。
func TestDiscQueueRecallAttachmentPurgeTOCTOU(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.disc.settle = 0
	m := addMember(t, d, disc, "Guard", "claude")

	// 保持成员忙，使草稿停留在预发送队列
	p0 := postTo(t, d, disc, "busy", m.ID, "toctou-busy")
	waitExec(t, d, p0.Execution.ID, store.ExecRunning)

	origNow := discQueueNow
	t.Cleanup(func() { discQueueNow = origNow })

	t0 := time.Now().Add(-24 * time.Hour)
	discQueueNow = func() time.Time { return t0 }

	srcDir := t.TempDir()
	imgPath, _ := writeTinyPNG(t, srcDir, "lease.png")
	enq := call(t, d.discQueueEnqueue, map[string]any{
		"discussion":  disc.Key,
		"target":      m.ID,
		"body":        "with image",
		"attachments": []any{map[string]any{"path": imgPath, "name": "lease.png"}},
	}).(discQueueResult)
	att := enq.Item.Attachments[0]
	attDir := filepath.Join(disc.ProjectPath, filepath.Dir(att.Path))

	rec := call(t, d.discQueueRecall, map[string]any{
		"discussion": disc.Key,
		"id":         enq.Item.ID,
	}).(discQueueRecallResult)
	ref := store.RecalledAttachmentRef{Token: rec.RecalledToken, AttachmentID: att.ID}

	// 1. 临近 24h 时协程 A 在事务外通过 resolveRecalledAttachments
	discQueueNow = func() time.Time { return t0.Add(store.DiscQueueRecallTTL - time.Minute) }
	recalledAtts, err := d.resolveRecalledAttachments(disc, []store.RecalledAttachmentRef{ref})
	if err != nil || len(recalledAtts) != 1 {
		t.Fatalf("resolveRecalledAttachments before expiry: (%+v, %v)", recalledAtts, err)
	}

	// 2. 协程 B 跨过 24h 边界执行后台清扫并物理删掉附件目录
	afterExpiry := t0.Add(store.DiscQueueRecallTTL + time.Minute)
	discQueueNow = func() time.Time { return afterExpiry }
	d.purgeExpiredDiscRecalls()
	if _, serr := os.Stat(attDir); !os.IsNotExist(serr) {
		t.Fatalf("expected expired attachment dir %s to be deleted by purge, err=%v", attDir, serr)
	}

	// 3. 放行协程 A 进入写事务：EnqueueDiscMessage 与 PostMessageMulti 均须因租约失效回滚并返回 ErrNotFound
	if _, _, err := d.store.EnqueueDiscMessage(store.EnqueueDiscMessageInput{
		Discussion:          disc.Key,
		Target:              m.ID,
		Body:                "stale reuse enqueue",
		Attachments:         recalledAtts,
		RecalledAttachments: []store.RecalledAttachmentRef{ref},
		At:                  afterExpiry,
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("EnqueueDiscMessage with purged recall ref: err=%v, want ErrNotFound", err)
	}
	if _, _, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion:          disc.Key,
		Body:                "stale reuse post",
		Target:              m.ID,
		Targets:             []string{m.ID},
		Attachments:         recalledAtts,
		RecalledAttachments: []store.RecalledAttachmentRef{ref},
		At:                  afterExpiry,
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("PostMessageMulti with purged recall ref: err=%v, want ErrNotFound", err)
	}
	if drafts, _ := d.store.ListQueuedDiscMessages(disc.Key); len(drafts) != 0 {
		t.Fatalf("expected 0 queued drafts after rejected TOCTOU enqueue, got %+v", drafts)
	}

	// 4. 验证 removeDiscAttachmentDirs 删盘前复核 ReferencedAttachmentIDs：仍在被引用的目录绝不删除
	imgPath2, _ := writeTinyPNG(t, srcDir, "keep.png")
	enq2 := call(t, d.discQueueEnqueue, map[string]any{
		"discussion":  disc.Key,
		"target":      m.ID,
		"body":        "active ref",
		"attachments": []any{map[string]any{"path": imgPath2, "name": "keep.png"}},
	}).(discQueueResult)
	att2 := enq2.Item.Attachments[0]
	att2Dir := filepath.Join(disc.ProjectPath, filepath.Dir(att2.Path))
	d.removeDiscAttachmentDirs(disc, []string{att2.ID})
	if _, serr := os.Stat(att2Dir); serr != nil {
		t.Fatalf("removeDiscAttachmentDirs deleted actively referenced attachment dir %s: %v", att2Dir, serr)
	}
}

// TestDiscQueueHandoffAndWaitLockGate 覆盖 P1-1：交接冻结与 waitLock 期间，5 个 discussion.queue.* RPC 全部返回 CodeBusy 且零写入。
func TestDiscQueueHandoffAndWaitLockGate(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.disc.settle = 0
	m := addMember(t, d, disc, "Gate", "claude")

	p0 := postTo(t, d, disc, "busy", m.ID, "gate-busy")
	waitExec(t, d, p0.Execution.ID, store.ExecRunning)

	q1 := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"body":       "existing draft",
	}).(discQueueResult)

	srcDir := t.TempDir()
	imgPath, _ := writeTinyPNG(t, srcDir, "blocked.png")
	attRoot := filepath.Join(disc.ProjectPath, store.AttachmentDir(disc.LocalID))

	assertAllBlocked := func(label string) {
		t.Helper()
		checks := []struct {
			name string
			fn   func(context.Context, json.RawMessage) (any, error)
			args map[string]any
		}{
			{"enqueue", d.discQueueEnqueue, map[string]any{
				"discussion":  disc.Key,
				"target":      m.ID,
				"body":        "should reject",
				"attachments": []any{map[string]any{"path": imgPath, "name": "blocked.png"}},
			}},
			{"recall", d.discQueueRecall, map[string]any{"discussion": disc.Key, "id": q1.Item.ID}},
			{"remove", d.discQueueRemove, map[string]any{"discussion": disc.Key, "id": q1.Item.ID}},
			{"sendNow", d.discQueueSendNow, map[string]any{"discussion": disc.Key, "id": q1.Item.ID}},
			{"resume", d.discQueueResume, map[string]any{"discussion": disc.Key}},
		}
		for _, tc := range checks {
			_, err := callErr(tc.fn, tc.args)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != rpc.CodeBusy {
				t.Fatalf("%s/%s: err=%v, want rpc.CodeBusy", label, tc.name, err)
			}
		}
		// 校验数据库与磁盘零写入
		drafts, _ := d.store.ListQueuedDiscMessages(disc.Key)
		if len(drafts) != 1 || drafts[0].ID != q1.Item.ID || drafts[0].State != store.DiscQueueStateQueued {
			t.Fatalf("%s: queue mutated unexpectedly: %+v", label, drafts)
		}
		if entries, _ := os.ReadDir(attRoot); len(entries) != 0 {
			t.Fatalf("%s: attachment dir should remain empty, got %d entries", label, len(entries))
		}
	}

	// 场景 A：新进程接管前 waitLock == true
	d.disc.waitLock.Store(true)
	assertAllBlocked("waitLock")
	d.disc.waitLock.Store(false)

	// 场景 B：交接进行中（desktop.blockHandoff）
	if err := d.desktop.blockHandoff(); err != nil {
		t.Fatal(err)
	}
	assertAllBlocked("handoff")
	d.desktop.unblock()
}

// TestDiscQueueClientIDIdempotentAfterPromoteAndMobileStageRelease 覆盖 P1-2 与 Nit-1：
// 空闲自动提升后以同一 clientId 重试桌面与手机端 enqueue 均命中幂等（duplicate=true、仅 1 条消息），且手机端暂存目录被同步释放。
func TestDiscQueueClientIDIdempotentAfterPromoteAndMobileStageRelease(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.disc.settle = 0
	m := addMember(t, d, disc, "Idem", "claude")

	// 成员空闲时入队，立即自动提升为正式消息并开始执行
	enq := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"clientId":   "cid-auto-retry-1",
		"body":       "deploy once",
	}).(discQueueResult)
	if enq.Duplicate || enq.Item == nil {
		t.Fatalf("unexpected initial enqueue: %+v", enq)
	}

	// 等待自动提升落入 disc_messages 并进入 running
	deadline := time.Now().Add(5 * time.Second)
	var promotedExecID string
	for time.Now().Before(deadline) {
		if _, xs, err := d.store.MessageByClientIDMulti(disc.Key, "discq-"+enq.Item.ID); err == nil && len(xs) == 1 {
			promotedExecID = xs[0].ID
			break
		}
		d.dispatchAll()
		time.Sleep(15 * time.Millisecond)
	}
	if promotedExecID == "" {
		t.Fatal("draft was not auto-promoted")
	}
	waitExec(t, d, promotedExecID, store.ExecRunning)

	// 桌面端用同一 clientId 重试：返回 duplicate=true，disc_messages 仍仅 1 条
	retryDesktop := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"clientId":   "cid-auto-retry-1",
		"body":       "deploy once",
	}).(discQueueResult)
	if !retryDesktop.Duplicate || retryDesktop.Item == nil || retryDesktop.Item.ID != enq.Item.ID {
		t.Fatalf("expected desktop idempotent hit after promote, got %+v", retryDesktop)
	}

	// 手机端带暂存上传附件用同一 clientId 重试（Nit-1）：命中 promoted 幂等并释放暂存目录
	_, pngBytes := writeTinyPNG(t, t.TempDir(), "retry.png")
	const device = "phone-idem-retry"
	beg := mustMobileDisc(t, d, device, "upload.begin", map[string]any{
		"name": "retry.png",
		"size": int64(len(pngBytes)),
	})
	stagedID := beg["staged"].(string)
	mustMobileDisc(t, d, device, "upload.chunk", map[string]any{
		"staged":  stagedID,
		"offset":  0,
		"content": pngBytes,
	})
	mustMobileDisc(t, d, device, "upload.commit", map[string]any{"staged": stagedID})
	stageRoot, _ := d.mobileStage(device)
	stageDir := filepath.Join(stageRoot, stagedID)
	if _, err := os.Stat(stageDir); err != nil {
		t.Fatalf("expected stage dir %s before retry: %v", stageDir, err)
	}

	retryMobile := mustMobileDisc(t, d, device, "queue.enqueue", map[string]any{
		"discussion":  disc.Key,
		"target":      m.ID,
		"clientId":    "cid-auto-retry-1",
		"body":        "deploy once",
		"attachments": []any{map[string]any{"staged": stagedID, "name": "retry.png"}},
	})
	if dup, _ := retryMobile["duplicate"].(bool); !dup {
		t.Fatalf("expected mobile duplicate=true after promote, got %+v", retryMobile)
	}
	if _, err := os.Stat(stageDir); !os.IsNotExist(err) {
		t.Fatalf("expected mobile stage dir %s to be released on promoted idempotent hit, err=%v", stageDir, err)
	}
	msgs, _ := d.store.DiscMessages(disc.Key, 0, 20)
	if len(msgs) != 1 {
		t.Fatalf("expected exactly 1 formal message after retries, got %d (%+v)", len(msgs), msgs)
	}
}

// TestDiscQueueSendNowConcurrentRecallAndDoubleSendNow 覆盖 P1-3：
// 1. 前序停止耗时 300ms 时，并发 sendNow(q) 与 recall(q) 严格互斥：若 recall 获胜则不误杀前序运行轮次，若 sendNow 获胜则 recall 返回 409；
// 2. 并发双发 sendNow(q) 仅一个成功，另一个返回 409 且仅生成 1 条正式消息；
// 3. reconcileDiscussions 在重启时自动将遗留 promoting 条目恢复为 queued。
func TestDiscQueueSendNowConcurrentRecallAndDoubleSendNow(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.disc.settle = 0
	m := addMember(t, d, disc, "Racer", "claude")

	// 让前序 worker 进程在收到 SIGTERM 时延迟 300ms 退出，拉宽 stopActiveExecution 窗口以压测并发竞态。
	d.disc.launch = func(w store.Workspace, _ string, _ agent.Model, _ string, env ...string) (*session, error) {
		return d.launchTerminalLocked(w, []string{"/bin/sh", "-c", `trap 'sleep 0.3; exit 0' TERM; while :; do sleep 0.05; done`}, "", 100, 20, store.Terminal{})
	}

	p1 := postTo(t, d, disc, "slow stop turn", m.ID, "race-p1")
	x1 := waitExec(t, d, p1.Execution.ID, store.ExecRunning)

	q2 := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"body":       "race sendNow vs recall",
	}).(discQueueResult)

	start := make(chan struct{})
	var wg sync.WaitGroup
	var snErr, recErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, snErr = callErr(d.discQueueSendNow, map[string]any{"discussion": disc.Key, "id": q2.Item.ID})
	}()
	go func() {
		defer wg.Done()
		<-start
		_, recErr = callErr(d.discQueueRecall, map[string]any{"discussion": disc.Key, "id": q2.Item.ID})
	}()
	close(start)
	wg.Wait()

	if (snErr == nil) == (recErr == nil) {
		t.Fatalf("expected exactly one of sendNow/recall to succeed: snErr=%v recErr=%v", snErr, recErr)
	}
	if recErr == nil {
		// recall 胜出：sendNow 在 BeginPromote 阶段即失败，前序轮次 x1 绝不可被误杀
		var re *rpc.Error
		if !errors.As(snErr, &re) || re.Code != rpc.CodeConflict {
			t.Fatalf("sendNow after recall won: err=%v, want CodeConflict", snErr)
		}
		gotX1, _ := d.store.Execution(x1.ID)
		if gotX1.State != store.ExecRunning {
			t.Fatalf("previous execution %s was killed despite recall winning: state=%s", x1.ID, gotX1.State)
		}
	} else {
		var re *rpc.Error
		if !errors.As(recErr, &re) || re.Code != rpc.CodeConflict {
			t.Fatalf("recall after sendNow won: err=%v, want CodeConflict", recErr)
		}
		if _, xs, err := d.store.MessageByClientIDMulti(disc.Key, "discq-"+q2.Item.ID); err != nil || len(xs) != 1 {
			t.Fatalf("expected promoted message for q2, err=%v xs=%+v", err, xs)
		}
	}

	// 场景 2：并发双发 sendNow(q3) 仅一个成功、另一个 409
	q3 := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"body":       "double sendNow",
	}).(discQueueResult)
	start2 := make(chan struct{})
	errs := make([]error, 2)
	wg.Add(2)
	for i := range 2 {
		go func(idx int) {
			defer wg.Done()
			<-start2
			_, errs[idx] = callErr(d.discQueueSendNow, map[string]any{"discussion": disc.Key, "id": q3.Item.ID})
		}(i)
	}
	close(start2)
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("double sendNow must have exactly one winner: errs=%v", errs)
	}
	loserErr := errs[0]
	if loserErr == nil {
		loserErr = errs[1]
	}
	var re *rpc.Error
	if !errors.As(loserErr, &re) || re.Code != rpc.CodeConflict {
		t.Fatalf("double sendNow loser: err=%v, want CodeConflict", loserErr)
	}

	// 场景 3：崩溃遗留 promoting 行在 reconcileDiscussions 时恢复为 queued
	qCrash := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"body":       "crash recovery",
	}).(discQueueResult)
	if _, err := d.store.BeginPromoteDiscQueuedMessage(disc.Key, qCrash.Item.ID); err != nil {
		t.Fatal(err)
	}
	d.reconcileDiscussions(true)
	gotCrash, _ := d.store.DiscQueuedMessage(qCrash.Item.ID)
	if gotCrash.State != store.DiscQueueStateQueued {
		t.Fatalf("expected reconcileDiscussions to recover promoting -> queued, got %s", gotCrash.State)
	}
}

// TestDiscQueueSendNowOwnerAndQueueBarriers 覆盖 P1-4：
// 非本机 Owner 拒绝；成员 Paused、队首存在 ExecHeld 或 ExecBlocked 时 sendNow 返回 409 Conflict 且保留草稿。
func TestDiscQueueSendNowOwnerAndQueueBarriers(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	d.disc.settle = 0
	m := addMember(t, d, disc, "LocalBot", "claude")

	// 1. 非本机 Owner 成员
	foreignID, _, err := d.store.AddMemberOnce(store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        "RemoteBot",
		Agent:       "claude",
		Owner:       "other-host-fingerprint",
		WorkspaceID: w.ID,
		CreatedAt:   time.Now(),
	}, "remote-1")
	if err != nil {
		t.Fatal(err)
	}
	qForeign := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     foreignID,
		"body":       "foreign sendNow",
	}).(discQueueResult)
	if _, err := callErr(d.discQueueSendNow, map[string]any{"discussion": disc.Key, "id": qForeign.Item.ID}); err == nil {
		t.Fatal("sendNow should reject foreign-owned member")
	}
	if cur, _ := d.store.DiscQueuedMessage(qForeign.Item.ID); cur.State != store.DiscQueueStateQueued {
		t.Fatalf("foreign draft must stay queued, got %s", cur.State)
	}

	// 2. 成员处于 Paused
	if err := d.store.SetMemberPaused(m.ID, "manual pause"); err != nil {
		t.Fatal(err)
	}
	qPaused := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"body":       "paused sendNow",
	}).(discQueueResult)
	if _, err := callErr(d.discQueueSendNow, map[string]any{"discussion": disc.Key, "id": qPaused.Item.ID}); err == nil {
		t.Fatal("sendNow should reject paused member")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
			t.Fatalf("paused sendNow err=%v, want CodeConflict", err)
		}
	}
	if cur, _ := d.store.DiscQueuedMessage(qPaused.Item.ID); cur.State != store.DiscQueueStateQueued {
		t.Fatalf("paused draft must stay queued, got %s", cur.State)
	}

	// 3. 队首存在 ExecHeld 时拒绝跨越栅栏
	if err := d.store.SetMemberPaused(m.ID, ""); err != nil {
		t.Fatal(err)
	}
	// 先暂停派发，写入一条 ExecHeld 执行
	if err := d.store.SetDiscQueuePaused(disc.Key, true, store.DiscQueuePauseUserStop, ""); err != nil {
		t.Fatal(err)
	}
	_, heldXs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key,
		Body:       "held msg",
		Target:     m.ID,
		Targets:    []string{m.ID},
		At:         time.Now(),
	})
	if err != nil || len(heldXs) != 1 {
		t.Fatalf("PostMessageMulti for held: (%+v, %v)", heldXs, err)
	}
	if _, err := d.store.HoldExecution(heldXs[0].ID, "concurrent:other"); err != nil {
		t.Fatal(err)
	}
	if _, err := callErr(d.discQueueSendNow, map[string]any{"discussion": disc.Key, "id": qPaused.Item.ID}); err == nil {
		t.Fatal("sendNow should reject when ExecHeld exists ahead in queue")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
			t.Fatalf("held sendNow err=%v, want CodeConflict", err)
		}
	}

	// 4. 队首存在 ExecBlocked 时同样拒绝跨越栅栏
	if _, err := d.store.ReleaseHold(heldXs[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.BlockExecution(heldXs[0].ID, m.ID, "", "worker crashed"); err != nil {
		t.Fatal(err)
	}
	if _, err := callErr(d.discQueueSendNow, map[string]any{"discussion": disc.Key, "id": qPaused.Item.ID}); err == nil {
		t.Fatal("sendNow should reject when ExecBlocked exists ahead in queue")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
			t.Fatalf("blocked sendNow err=%v, want CodeConflict", err)
		}
	}
	if cur, _ := d.store.DiscQueuedMessage(qPaused.Item.ID); cur.State != store.DiscQueueStateQueued {
		t.Fatalf("draft behind held/blocked must remain queued, got %s", cur.State)
	}
}

// TestDiscQueueDraftWaitsWhenWorkspaceConcurrentBusy 覆盖 P1-5：
// 同一工作区目录上有其他讨论正在运行时，空闲成员的预发送草稿保持在 disc_queued_messages 不提前弹出外发；待工作区空闲后自动提升。
func TestDiscQueueDraftWaitsWhenWorkspaceConcurrentBusy(t *testing.T) {
	d, w, discA := newDiscDaemon(t)
	d.disc.settle = 0
	mA := addMember(t, d, discA, "WorkerA", "claude")

	// 同工作区新建讨论 B
	discB := createTestDisc(t, d, "Same Workspace B", w)
	mB := addMember(t, d, discB, "WorkerB", "claude")

	// 让讨论 A 的 mA 进入运行中占用工作区
	pA := postTo(t, d, discA, "busy on workspace", mA.ID, "ws-a-1")
	xA := waitExec(t, d, pA.Execution.ID, store.ExecRunning)

	// 向讨论 B 入队预发送草稿并主动运行 dispatchAll
	qB := call(t, d.discQueueEnqueue, map[string]any{
		"discussion": discB.Key,
		"target":     mB.ID,
		"body":       "wait for workspace",
		"syncToLark": true,
	}).(discQueueResult)
	d.dispatchAll()

	// 草稿必须留在 disc_queued_messages，discB 零正式消息
	if cur, _ := d.store.DiscQueuedMessage(qB.Item.ID); cur.State != store.DiscQueueStateQueued {
		t.Fatalf("draft promoted prematurely while workspace busy: state=%s", cur.State)
	}
	if msgsB, _ := d.store.DiscMessages(discB.Key, 0, 10); len(msgsB) != 0 {
		t.Fatalf("discB should have 0 formal messages while workspace busy, got %+v", msgsB)
	}

	// 结束讨论 A 的执行后再次派发：讨论 B 的草稿自动提升并运行
	d.store.EndTask(xA.TaskID, store.TaskDone, nil, store.ExecDone, "", false, time.Now())
	d.dispatchAll()
	if _, xsB, err := d.store.MessageByClientIDMulti(discB.Key, "discq-"+qB.Item.ID); err != nil || len(xsB) != 1 {
		t.Fatalf("expected discB draft to promote once workspace freed, err=%v xs=%+v", err, xsB)
	}
}

// TestDiscQueueSharedLarkGroupEmptyTargetRoutingAndReset 覆盖 P1-6：
// 共享飞书群（bot_id==""）存在双活跃绑定 m1（默认）、m2 时，target=="" 草稿仅归属唯一默认成员 m1：
// m2 空闲时不抢领，非默认 m2 重置不误判忙，默认 m1 重置会一并清理该空 target 草稿。
func TestDiscQueueSharedLarkGroupEmptyTargetRoutingAndReset(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.disc.settle = 0
	m1 := addMember(t, d, disc, "LeadBot", "claude")
	m2 := addMember(t, d, disc, "HelperBot", "claude")

	if err := d.store.SaveLarkBinding(store.LarkBinding{
		ID:            "lb_helper",
		BotID:         "bot_helper",
		ChatID:        "oc_shared_grp",
		ChatType:      "group",
		DiscussionKey: disc.Key,
		MemberID:      m2.ID,
		Active:        true,
	}); err != nil {
		t.Fatal(err)
	}
	// SaveLarkBinding 按当前毫秒写 updated_at，间隔 5ms 确保 m1 绑定严格晚于 m2。
	time.Sleep(5 * time.Millisecond)
	if err := d.store.SaveLarkBinding(store.LarkBinding{
		ID:            "lb_lead",
		BotID:         "bot_lead",
		ChatID:        "oc_shared_grp",
		ChatType:      "group",
		DiscussionKey: disc.Key,
		MemberID:      m1.ID,
		Active:        true,
	}); err != nil {
		t.Fatal(err)
	}
	if defID, err := d.store.DefaultQueueTargetMemberID(disc.Key); err != nil || defID != m1.ID {
		t.Fatalf("DefaultQueueTargetMemberID = (%q, %v), want %q", defID, err, m1.ID)
	}

	// 暂停默认成员 m1，保持 m2 空闲；直接写入一条 target="" 的预发送草稿
	if err := d.store.SetMemberPaused(m1.ID, "paused lead"); err != nil {
		t.Fatal(err)
	}
	qEmpty, _, err := d.store.EnqueueDiscMessage(store.EnqueueDiscMessageInput{
		Discussion: disc.Key,
		Target:     "",
		Body:       "default bound target only",
		At:         time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()

	// 1. m2 空闲绝不能抢领空 target 草稿
	if cur, _ := d.store.DiscQueuedMessage(qEmpty.ID); cur.State != store.DiscQueueStateQueued {
		t.Fatalf("non-default bound member m2 stole empty-target draft: state=%s", cur.State)
	}

	// 2. RestartDiscussionSessions(force=false) 仅对 m1 报 ErrBusyDiscuss，不对 m2 误报
	if _, _, _, _, err := d.store.RestartDiscussionSessions(disc.Key, []string{m1.ID}, false, "check", time.Now()); !errors.Is(err, store.ErrBusyDiscuss) {
		t.Fatalf("RestartDiscussionSessions([m1], force=false): err=%v, want ErrBusyDiscuss", err)
	}
	if _, _, _, _, err := d.store.RestartDiscussionSessions(disc.Key, []string{m2.ID}, false, "check", time.Now()); err != nil {
		t.Fatalf("RestartDiscussionSessions([m2], force=false) unexpected err=%v", err)
	}

	// 3. DrainMemberForReset(m1.ID) 精准清理空 target 草稿
	if _, _, _, err := d.store.DrainMemberForReset(m1.ID, "reset lead", time.Now()); err != nil {
		t.Fatalf("DrainMemberForReset(m1): %v", err)
	}
	if rem, _ := d.store.ListQueuedDiscMessages(disc.Key); len(rem) != 0 {
		t.Fatalf("expected empty-target draft to be cleared by m1 reset, got %+v", rem)
	}

	// 4. 解除 m1 暂停后再次写入空 target 草稿：由 m1 提升执行
	if err := d.store.SetMemberPaused(m1.ID, ""); err != nil {
		t.Fatal(err)
	}
	qEmpty2, _, err := d.store.EnqueueDiscMessage(store.EnqueueDiscMessageInput{
		Discussion: disc.Key,
		Target:     "",
		Body:       "promoted by lead m1",
		At:         time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	_, xs, err := d.store.MessageByClientIDMulti(disc.Key, "discq-"+qEmpty2.ID)
	if err != nil || len(xs) != 1 || xs[0].Member != m1.ID {
		t.Fatalf("expected empty-target draft promoted to m1 (%s), err=%v xs=%+v", m1.ID, err, xs)
	}
}
