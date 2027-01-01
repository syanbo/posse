package store

import (
	"errors"
	"path/filepath"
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
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, NativeSyncDigest("posse prompt"), "", now); err != nil {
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
	base := time.Now().Add(-2 * time.Hour)

	// 多重集语义：相同正文记录两次应存两条，消费一次余一条
	dig := NativeSyncDigest("继续")
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, dig, "", base); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, dig, "", base.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	// alt_digest 匹配同一行不残留
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleUser, NativeSyncDigest("cold prompt full"), NativeSyncDigest("inner user text"), base.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	// 过期旧摘要应被裁剪
	if err := st.RecordNativeSyncDigest(m.ID, NativeSyncRoleAssistant, NativeSyncDigest("very old"), "", base.Add(-30*time.Hour)); err != nil {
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
