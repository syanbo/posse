package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openNativeSyncTestStore(t *testing.T) (*Store, Discussion, Member) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	now := time.Now()
	p := Project{ID: "p_ns", Name: "proj", Path: t.TempDir(), Kind: "dir", CreatedAt: now}
	if err := st.AddProject(p); err != nil {
		t.Fatalf("AddProject: %v", err)
	}
	w := Workspace{ID: "w_ns", ProjectID: p.ID, Name: "main", Path: p.Path, Kind: "main", CreatedAt: now}
	if err := st.AddWorkspace(w); err != nil {
		t.Fatalf("AddWorkspace: %v", err)
	}
	bot, err := st.SaveBot(Bot{Name: "SyncBot", Agent: "claude", DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatalf("SaveBot: %v", err)
	}
	d := Discussion{
		Key: "self/d_ns", Host: "self", LocalID: "d_ns", Title: "Native Sync",
		ProjectID: p.ID, ProjectName: p.Name, ProjectPath: p.Path, WorkspaceID: w.ID,
		BotID: bot.ID, CreatedAt: now,
	}
	if _, err := st.CreateDiscussion(d, ""); err != nil {
		t.Fatalf("CreateDiscussion: %v", err)
	}
	m := Member{
		ID: "mb_ns", Discussion: d.Key, Name: bot.Name, Agent: "claude",
		WorkspaceID: w.ID, BotID: bot.ID, Owner: "self", CreatedAt: now,
	}
	if _, _, err := st.AddMemberOnce(m, ""); err != nil {
		t.Fatalf("AddMemberOnce: %v", err)
	}
	d, _ = st.Discussion(d.Key)
	m, _ = st.Member(m.ID)
	return st, d, m
}

func TestTaskOriginLocalOnlyPersistenceAndClientIDHelpers(t *testing.T) {
	st, d, m := openNativeSyncTestStore(t)
	now := time.Now()

	tLocal := Task{
		ID: "k_local001", Title: "local sub", Spec: "do work",
		Coordinator: "t_bot_1", WorkspaceID: m.WorkspaceID, Worker: "t_sub_1",
		Agent: "claude", Status: TaskRunning, CreatedAt: now,
	}
	if err := st.AddTaskWithOrigin(tLocal, &TaskOrigin{
		DiscussionKey: d.Key, MemberID: m.ID, OriginExec: "x_1",
		ReplyTo: "", Trust: TrustOwner, LocalOnly: true, CreatedAt: now,
	}); err != nil {
		t.Fatalf("AddTaskWithOrigin(local): %v", err)
	}

	tDispatch := Task{
		ID: "k_disp0001", Title: "dispatch sub", Spec: "readonly check",
		Coordinator: "t_bot_1", WorkspaceID: m.WorkspaceID, Worker: "t_sub_2",
		Agent: "claude", Status: TaskRunning, CreatedAt: now,
	}
	if err := st.AddTaskWithOrigin(tDispatch, &TaskOrigin{
		DiscussionKey: d.Key, MemberID: m.ID, OriginExec: "x_1",
		ReplyTo: "om_123", Trust: TrustExternal, LocalOnly: false, CreatedAt: now,
	}); err != nil {
		t.Fatalf("AddTaskWithOrigin(dispatch): %v", err)
	}

	gotLocal, err := st.TaskOrigin(tLocal.ID)
	if err != nil || !gotLocal.LocalOnly || gotLocal.ReplyTo != "" {
		t.Fatalf("TaskOrigin(local) = %+v, err=%v", gotLocal, err)
	}
	gotDisp, err := st.TaskOrigin(tDispatch.ID)
	if err != nil || gotDisp.LocalOnly || gotDisp.ReplyTo != "om_123" {
		t.Fatalf("TaskOrigin(dispatch) = %+v, err=%v", gotDisp, err)
	}

	if !IsLocalOriginClientID("origin-local-k_local001-done") || IsLocalOriginClientID("origin-result-k_disp0001-done") {
		t.Fatal("IsLocalOriginClientID mismatch")
	}
	if !IsUnmergeableClientID("origin-local-k_local001-done") {
		t.Fatal("origin-local- must be unmergeable")
	}
	if got := OriginResultTaskID("origin-local-k_local001-stopped"); got != "k_local001" {
		t.Fatalf("OriginResultTaskID(local) = %q, want k_local001", got)
	}
	if got := OriginResultTaskID("origin-result-k_disp0001-done"); got != "k_disp0001" {
		t.Fatalf("OriginResultTaskID(result) = %q, want k_disp0001", got)
	}
}

func TestInsertLocalSyncedTurnsIdempotentCursorAndZeroExecutions(t *testing.T) {
	st, d, m := openNativeSyncTestStore(t)
	now := time.Now()
	seqBefore, err := st.DiscussionSeq()
	if err != nil {
		t.Fatalf("DiscussionSeq: %v", err)
	}
	revBefore := d.Rev

	// 预先存入一条待消费摘要，验证 InsertLocalSyncedTurns 在同一事务内原子消费摘要 + 写消息 + 推游标。
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, NativeSyncDigest("posse prompt"), "", "x_init", now); err != nil {
		t.Fatalf("RecordNativeSyncDigest: %v", err)
	}

	in := InsertLocalSyncedTurnsInput{
		Discussion: d.Key,
		MemberID:   m.ID,
		SessionID:  "sid-1",
		TurnKey:    "a:id:a1",
		Offset:     420,
		Turns: []LocalSyncedTurn{
			{Role: NativeSyncRoleUser, Body: "终端直输提问", ClientID: "nsync-m1-u1", CreatedAt: now},
			{Role: NativeSyncRoleAssistant, Body: "终端直输答复", ClientID: "nsync-m1-a1", CreatedAt: now.Add(time.Second)},
		},
		ConsumeDigests: []NativeSyncDigestMatch{
			{Role: NativeSyncRoleUser, Digest: NativeSyncDigest("posse prompt")},
		},
		At: now,
	}
	res1, err := st.InsertLocalSyncedTurns(in)
	if err != nil {
		t.Fatalf("InsertLocalSyncedTurns #1: %v", err)
	}
	if len(res1.Inserted) != 2 || res1.Skipped != 0 {
		t.Fatalf("res1 = %+v, want 2 inserted / 0 skipped", res1)
	}
	if res1.Inserted[0].Kind != DiscUser || res1.Inserted[0].AuthorID != d.Host || res1.Inserted[0].Target != m.ID || res1.Inserted[0].Execution != "" {
		t.Fatalf("unexpected user msg: %+v", res1.Inserted[0])
	}
	if res1.Inserted[1].Kind != DiscReply || res1.Inserted[1].AuthorMember != m.ID || res1.Inserted[1].Outcome != TaskDone || res1.Inserted[1].Execution != "" {
		t.Fatalf("unexpected assistant msg: %+v", res1.Inserted[1])
	}

	// 严禁创建 disc_executions
	if execs, err := st.Executions(d.Key); err != nil || len(execs) != 0 {
		t.Fatalf("InsertLocalSyncedTurns must create 0 disc_executions, got %d (err=%v)", len(execs), err)
	}
	// 必须推进 disc_meta(seq) 与 discussions.rev，且更新 disc_members 三元游标与 recv_seq
	seqAfter, _ := st.DiscussionSeq()
	dAfter, _ := st.Discussion(d.Key)
	if seqAfter <= seqBefore || dAfter.Rev <= revBefore {
		t.Fatalf("expected seq & rev bumped: seq %d->%d, rev %d->%d", seqBefore, seqAfter, revBefore, dAfter.Rev)
	}
	mAfter, _ := st.Member(m.ID)
	if mAfter.NativeSyncSessionID != "sid-1" || mAfter.NativeSyncTurnKey != "a:id:a1" || mAfter.NativeSyncOffset != 420 {
		t.Fatalf("cursor mismatch: %+v", mAfter)
	}
	if mAfter.RecvSeq != res1.Inserted[1].Seq {
		t.Fatalf("RecvSeq = %d, want %d", mAfter.RecvSeq, res1.Inserted[1].Seq)
	}
	if digs, _ := st.ListNativeSyncDigests(m.ID, now); len(digs) != 0 {
		t.Fatalf("expected digest consumed atomically, left=%+v", digs)
	}

	// 重复调用完全幂等：0 新插入，2 跳过，不空推 discussions.rev
	res2, err := st.InsertLocalSyncedTurns(in)
	if err != nil {
		t.Fatalf("InsertLocalSyncedTurns #2: %v", err)
	}
	if len(res2.Inserted) != 0 || res2.Skipped != 2 {
		t.Fatalf("res2 = %+v, want 0 inserted / 2 skipped", res2)
	}
	dAfter2, _ := st.Discussion(d.Key)
	if dAfter2.Rev != dAfter.Rev {
		t.Fatalf("idempotent retry must not bump rev: %d -> %d", dAfter.Rev, dAfter2.Rev)
	}

	// 非法 client_id（非 nsync- 前缀）必须拒绝
	if _, err := st.InsertLocalSyncedTurns(InsertLocalSyncedTurnsInput{
		Discussion: d.Key, MemberID: m.ID, SessionID: "sid-1",
		Turns: []LocalSyncedTurn{{Role: NativeSyncRoleUser, Body: "bad", ClientID: "plain-1"}},
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for non-nsync client_id, got %v", err)
	}

	// 归档后拒绝写入
	if _, _, _, err := st.ArchiveAndDrainDiscussion(d.Key, "done", now); err != nil {
		t.Fatalf("ArchiveAndDrainDiscussion: %v", err)
	}
	if _, err := st.InsertLocalSyncedTurns(InsertLocalSyncedTurnsInput{
		Discussion: d.Key, MemberID: m.ID, SessionID: "sid-1",
		Turns: []LocalSyncedTurn{{Role: NativeSyncRoleUser, Body: "late", ClientID: "nsync-late-1"}},
	}); !errors.Is(err, ErrArchived) {
		t.Fatalf("expected ErrArchived after archive, got %v", err)
	}
}

func TestNativeSyncDigestsMultisetAltDigestTTLAndResetCleanup(t *testing.T) {
	st, d, m := openNativeSyncTestStore(t)
	base := time.Now().Add(-1 * time.Minute)

	// 多重集语义：相同正文记录两次应存两条，消费一次余一条
	dig := NativeSyncDigest("继续")
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, dig, "", "x_1", base); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, dig, "", "x_2", base.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	// alt_digest 匹配同一行不残留
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, NativeSyncDigest("cold prompt full"), NativeSyncDigest("inner user text"), "x_3", base.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	// 过期旧摘要应被裁剪
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleAssistant, NativeSyncDigest("very old"), "", "x_old", base.Add(-30*time.Hour)); err != nil {
		t.Fatal(err)
	}

	recs, err := st.ListNativeSyncDigests(m.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 {
		t.Fatalf("expected 3 active digests, got %d: %+v", len(recs), recs)
	}

	// 消费一条 "继续" 与一条 alt_digest("inner user text")
	if _, err := st.InsertLocalSyncedTurns(InsertLocalSyncedTurnsInput{
		Discussion: d.Key, MemberID: m.ID, SessionID: "s1", TurnKey: "p:k1", Offset: 10,
		ConsumeDigests: []NativeSyncDigestMatch{
			{Role: NativeSyncRoleUser, Digest: dig},
			{Role: NativeSyncRoleUser, Digest: NativeSyncDigest("inner user text")},
		},
		At: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	recsAfter, _ := st.ListNativeSyncDigests(m.ID, time.Now())
	if len(recsAfter) != 1 || recsAfter[0].Digest != dig {
		t.Fatalf("expected 1 remaining '继续' digest, got %+v", recsAfter)
	}

	// RestartDiscussionSessions 必须同时清空 native_sync_* 游标与 disc_native_sync_digests
	if _, _, _, _, err := st.RestartDiscussionSessions(d.Key, []string{m.ID}, true, "reset", time.Now()); err != nil {
		t.Fatalf("RestartDiscussionSessions: %v", err)
	}
	mReset, _ := st.Member(m.ID)
	if mReset.NativeSyncSessionID != "" || mReset.NativeSyncTurnKey != "" || mReset.NativeSyncOffset != 0 {
		t.Fatalf("expected native_sync cursor cleared on restart, got %+v", mReset)
	}
	if digsAfter, _ := st.ListNativeSyncDigests(m.ID, time.Now()); len(digsAfter) != 0 {
		t.Fatalf("expected digests cleared on restart, got %+v", digsAfter)
	}
}

func TestNativeSyncQueryPlansUsePartialCoveringIndexes(t *testing.T) {
	st, d, m := openNativeSyncTestStore(t)

	explain := func(query string, args ...any) string {
		rows, err := st.reader().Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatalf("EXPLAIN %q: %v", query, err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, detail)
		}
		return strings.Join(lines, " | ")
	}

	p1 := explain(`SELECT client_id FROM disc_messages WHERE discussion=? AND client_id != '' AND client_id IN (?,?)`, d.Key, "nsync-1", "nsync-2")
	if !strings.Contains(p1, "disc_messages_client") || strings.Contains(p1, "SCAN ") {
		t.Fatalf("ExistingDiscMessageClientIDs plan did not hit disc_messages_client: %s", p1)
	}
	p2 := explain(`SELECT 1 FROM disc_messages WHERE discussion=? AND client_id != '' AND client_id=? LIMIT 1`, d.Key, "nsync-1")
	if !strings.Contains(p2, "disc_messages_client") || strings.Contains(p2, "SCAN ") {
		t.Fatalf("InsertLocalSyncedTurns dedup plan did not hit disc_messages_client: %s", p2)
	}
	p3 := explain(`SELECT COALESCE(MIN(id), 0) FROM disc_native_sync_digests WHERE member_id=? AND role=? AND digest=?`, m.ID, NativeSyncRoleUser, "abc")
	if !strings.Contains(p3, "disc_native_sync_digests_lookup") || strings.Contains(p3, "USE TEMP B-TREE") {
		t.Fatalf("consume primary digest plan inefficient: %s", p3)
	}
	p4 := explain(`SELECT COALESCE(MIN(id), 0) FROM disc_native_sync_digests WHERE member_id=? AND role=? AND alt_digest != '' AND alt_digest=?`, m.ID, NativeSyncRoleUser, "abc")
	if !strings.Contains(p4, "disc_native_sync_digests_alt") || strings.Contains(p4, "USE TEMP B-TREE") {
		t.Fatalf("consume alt digest plan inefficient: %s", p4)
	}
}

func TestNativeSyncUserDigestWindowActiveExecAndCleanup(t *testing.T) {
	st, d, m := openNativeSyncTestStore(t)
	now := time.Now()
	longAgo := now.Add(-2 * time.Hour)

	// 1. 孤立的 2 小时前 user 摘要超过 NativeSyncUserDigestWindow，必须被过滤（防跨小时误吞同文直输）
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, NativeSyncDigest("继续"), "", "", longAgo); err != nil {
		t.Fatal(err)
	}
	// 2. 2 小时前的 assistant 摘要仍在 24h TTL 内，必须保留
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleAssistant, NativeSyncDigest("旧回复"), "", "x_old_done", longAgo); err != nil {
		t.Fatal(err)
	}
	// 3. 绑定在仍在 running 的长轮次上的 2 小时前 user 摘要必须继续有效
	_, xs, _, err := st.PostMessageMulti(PostInput{
		Discussion: d.Key, Body: "长任务提示", Target: m.ID, Targets: []string{m.ID}, ClientID: "c_long", At: longAgo,
	})
	if err != nil || len(xs) != 1 {
		t.Fatalf("PostMessageMulti: %v", err)
	}
	if _, ok, err := st.ClaimExecution(ClaimInput{
		Exec: xs[0].ID, TaskID: "k_long", At: longAgo,
		Render: func(src ContextSource) (string, []ContextEnd) { return "长任务提示", nil },
	}); err != nil || !ok {
		t.Fatalf("ClaimExecution: ok=%v err=%v", ok, err)
	}
	if err := st.BindWorkerWithSync(xs[0].ID, Task{
		ID: "k_long", Title: "long", WorkspaceID: m.WorkspaceID, Worker: "t_long", Agent: "claude",
		Status: TaskRunning, DiscussionID: d.Key, CreatedAt: longAgo,
	}, NativeSyncDigest("长任务提示"), "", longAgo); err != nil {
		t.Fatalf("BindWorkerWithSync: %v", err)
	}

	got, err := st.ListNativeSyncDigests(m.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 valid digests (assistant + active exec user), got %d: %+v", len(got), got)
	}
	for _, r := range got {
		if r.Digest == NativeSyncDigest("继续") {
			t.Fatalf("expired orphan user digest must not be returned: %+v", r)
		}
	}

	// 4. DeleteNativeSyncUserDigestsByExec 仅删 user 保留 assistant；DeleteNativeSyncDigestsByExec 全删
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleAssistant, NativeSyncDigest("grok reply"), "", "x_grok", now); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, NativeSyncDigest("grok prompt"), "", "x_grok", now); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteNativeSyncUserDigestsByExec("x_grok"); err != nil {
		t.Fatal(err)
	}
	got2, _ := st.ListNativeSyncDigests(m.ID, now)
	hasGrokUser, hasGrokAsst := false, false
	for _, r := range got2 {
		if r.ExecID == "x_grok" && r.Role == NativeSyncRoleUser {
			hasGrokUser = true
		}
		if r.ExecID == "x_grok" && r.Role == NativeSyncRoleAssistant {
			hasGrokAsst = true
		}
	}
	if hasGrokUser || !hasGrokAsst {
		t.Fatalf("DeleteNativeSyncUserDigestsByExec mismatch: hasUser=%v hasAsst=%v", hasGrokUser, hasGrokAsst)
	}
	if err := st.DeleteNativeSyncDigestsByExec("x_grok"); err != nil {
		t.Fatal(err)
	}

	// 5. 结清活跃轮次后，UpdateMember 切 Agent / DrainMemberForReset / SetArchived(true) 均必须清理摘要
	if _, ok, err := st.StopRunningExecutionKeepWorker("k_long", xs[0].ID, "stop", false, now); err != nil || !ok {
		t.Fatalf("StopRunningExecutionKeepWorker: ok=%v err=%v", ok, err)
	}
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, NativeSyncDigest("before switch"), "", "x_sw", now); err != nil {
		t.Fatal(err)
	}
	mCur, _ := st.Member(m.ID)
	mCur.Agent = "codex"
	if _, err := st.UpdateMember(mCur); err != nil {
		t.Fatalf("UpdateMember: %v", err)
	}
	if left, _ := st.ListNativeSyncDigests(m.ID, now); len(left) != 0 {
		t.Fatalf("UpdateMember changing Agent must clear digests, got %+v", left)
	}

	// DrainMemberForReset 清理摘要
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, NativeSyncDigest("before drain"), "", "x_dr", now); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := st.DrainMemberForReset(m.ID, "reset", now); err != nil {
		t.Fatalf("DrainMemberForReset: %v", err)
	}
	if left, _ := st.ListNativeSyncDigests(m.ID, now); len(left) != 0 {
		t.Fatalf("DrainMemberForReset must clear digests, got %+v", left)
	}

	// 非强制 SetArchived(true) 清理摘要，且归档后游标更新/锚定返回 ErrArchived
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, NativeSyncDigest("before archive"), "", "x_ar", now); err != nil {
		t.Fatal(err)
	}
	if anchored, err := st.AnchorColdNativeSyncCursor(m.ID, "cold-sid-1"); err != nil || !anchored {
		t.Fatalf("AnchorColdNativeSyncCursor #1: anchored=%v err=%v", anchored, err)
	}
	if anchored, err := st.AnchorColdNativeSyncCursor(m.ID, "cold-sid-1"); err != nil || anchored {
		t.Fatalf("AnchorColdNativeSyncCursor repeat same sid should be no-op: anchored=%v err=%v", anchored, err)
	}
	if err := st.SetArchived(d.Key, true, now); err != nil {
		t.Fatalf("SetArchived: %v", err)
	}
	if left, _ := st.ListNativeSyncDigests(m.ID, now); len(left) != 0 {
		t.Fatalf("SetArchived(true) must clear digests, got %+v", left)
	}
	if err := st.UpdateMemberNativeSyncCursor(m.ID, "sid-archived", "k", 1); !errors.Is(err, ErrArchived) {
		t.Fatalf("UpdateMemberNativeSyncCursor on archived disc: err=%v, want ErrArchived", err)
	}
	if _, err := st.AnchorColdNativeSyncCursor(m.ID, "cold-sid-2"); !errors.Is(err, ErrArchived) {
		t.Fatalf("AnchorColdNativeSyncCursor on archived disc: err=%v, want ErrArchived", err)
	}
}

func TestNativeSyncTextCleaningAndUserDigestPair(t *testing.T) {
	// 1. 贴图路径剥离（前导独立图片行 + 行内 posse-paste-* 临时路径）
	if got := StripUserAttachedImagePaths("/tmp/screen.png\n看下这个报错"); got != "看下这个报错" {
		t.Fatalf("StripUserAttachedImagePaths leading = %q", got)
	}
	if got := StripUserAttachedImagePaths("帮我看下 /tmp/posse-paste-12345.png 报错原因"); got != "帮我看下 报错原因" {
		t.Fatalf("StripUserAttachedImagePaths inline paste = %q", got)
	}
	if got := StripUserAttachedImagePaths("检查 /etc/hosts 配置"); got != "检查 /etc/hosts 配置" {
		t.Fatalf("non-image path must stay intact, got %q", got)
	}

	// 2. Grok 清洗：成对块标签剥离，正文提及字面量标签名不被误清空
	literalTag := "帮我解释一下 <agents_md> 和 <rules> 以及 <user_info> 的作用"
	if got := CleanGrokSyncUserText(literalTag); got != literalTag {
		t.Fatalf("CleanGrokSyncUserText must preserve literal tag discussion, got %q", got)
	}
	pairedTags := "<user_info>secret</user_info>\n<agents_md>sys</agents_md>\n<rules>r</rules>\n实际问题正文"
	if got := CleanGrokSyncUserText(pairedTags); got != "实际问题正文" {
		t.Fatalf("CleanGrokSyncUserText paired block strip = %q", got)
	}
	tsMsg := "2026-12-30 10:00:00 panic in main"
	if got := CleanGrokSyncUserText(tsMsg); got != "panic in main" {
		t.Fatalf("CleanGrokSyncUserText timestamp strip = %q", got)
	}

	// 3. NativeSyncUserDigestPair 双摘要覆盖贴图与 Grok 时间戳
	d1, d2 := NativeSyncUserDigestPair("claude", "/tmp/posse-paste-1.png\n看下报错", "")
	if d1 != NativeSyncDigest("/tmp/posse-paste-1.png\n看下报错") || d2 != NativeSyncDigest("看下报错") {
		t.Fatalf("claude paste digest pair mismatch: d1=%s d2=%s", d1, d2)
	}
	gd1, gd2 := NativeSyncUserDigestPair("grok", tsMsg, "")
	if gd1 != NativeSyncDigest(tsMsg) || gd2 != NativeSyncDigest("panic in main") {
		t.Fatalf("grok timestamp digest pair mismatch: gd1=%s gd2=%s", gd1, gd2)
	}
}
