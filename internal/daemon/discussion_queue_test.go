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
	if _, _, err := d.store.RemoveMemberWithCleanup(m.ID, time.Now()); err != nil {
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
