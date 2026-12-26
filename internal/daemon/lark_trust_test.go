package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/history"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestExecutionTrustPersistenceRetryAndMentionGuard(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	id, err := d.identity()
	if err != nil {
		t.Fatal(err)
	}
	addPermMember := func(name, perm string) store.Member {
		t.Helper()
		mid, _, err := d.store.AddMemberOnce(store.Member{
			ID:          store.NewID("mb_"),
			Discussion:  disc.Key,
			Name:        name,
			Agent:       "claude",
			WorkspaceID: w.ID,
			Permission:  perm,
			Owner:       id.ID,
			CreatedAt:   time.Now(),
		}, "")
		if err != nil {
			t.Fatalf("add member %s: %v", name, err)
		}
		m, err := d.store.Member(mid)
		if err != nil {
			t.Fatalf("load member %s: %v", name, err)
		}
		return m
	}

	roMember := addPermMember("ReadOnlyBot", store.BotPermReadOnly)
	skipMember := addPermMember("SkipBot", store.BotPermSkip)
	roPeer := addPermMember("PeerRO", store.BotPermReadOnly)

	host := larkHost{d: d}
	binding := store.LarkBinding{
		ID:            "lb_trust",
		BotID:         "lbot_1",
		ChatID:        "oc_grp",
		ChatType:      "group",
		DiscussionKey: disc.Key,
		MemberID:      roMember.ID,
		WorkspaceID:   w.ID,
		Agent:         "claude",
		Active:        true,
	}

	// 1. 主人发起的轮次落库 TrustOwner；若由外部同事点击重试，新轮次信任级别必须降级为 TrustExternal（只降不升）
	ownerIDs, err := host.PostFromLarkCaller(binding, "owner ask", "[Feishu]", nil, nil, true, "ou_owner", "", "邓博")
	if err != nil || len(ownerIDs) != 1 {
		t.Fatalf("PostFromLarkCaller owner: ids=%v err=%v", ownerIDs, err)
	}
	ownerExec := waitExec(t, d, ownerIDs[0], store.ExecRunning)
	if ownerExec.Trust != store.TrustOwner || ownerExec.CallerOpenID != "ou_owner" {
		t.Fatalf("owner exec trust/caller = (%q, %q), want (%q, ou_owner)", ownerExec.Trust, ownerExec.CallerOpenID, store.TrustOwner)
	}
	ownerMsg, err := d.store.DiscMessage(ownerExec.Message)
	if err != nil {
		t.Fatal(err)
	}
	if ownerMsg.AuthorID != id.ID || ownerMsg.AuthorName != "邓博" {
		t.Fatalf("owner message author = (%q, %q), want (%q, 邓博)", ownerMsg.AuthorID, ownerMsg.AuthorName, id.ID)
	}
	if err := host.StopExecution(ownerExec.ID); err != nil {
		t.Fatalf("StopExecution owner exec: %v", err)
	}
	retryID, err := host.RetryExecutionCaller(ownerExec.ID, false, "ou_colleague", "")
	if err != nil {
		t.Fatalf("RetryExecutionCaller by colleague: %v", err)
	}
	retryExec := waitExec(t, d, retryID, store.ExecRunning)
	if retryExec.Trust != store.TrustExternal || retryExec.CallerOpenID != "ou_colleague" {
		t.Fatalf("colleague retry must downgrade trust: got (%q, %q), want (%q, ou_colleague)", retryExec.Trust, retryExec.CallerOpenID, store.TrustExternal)
	}
	// 停止 retryExec 以便下一轮外部执行正常进入 running
	if err := host.StopExecution(retryExec.ID); err != nil {
		t.Fatalf("StopExecution retry exec: %v", err)
	}

	// 2. 外部轮次在 running 态调用 discMention：禁止 @ 非只读成员（skipMember），允许 @ 只读成员并继承 TrustExternal
	extIDs, err := host.PostFromLarkCaller(binding, "colleague ask", "[Feishu]", nil, nil, false, "ou_colleague", "", "张三")
	if err != nil || len(extIDs) != 1 {
		t.Fatalf("PostFromLarkCaller external: ids=%v err=%v", extIDs, err)
	}
	extExec := waitExec(t, d, extIDs[0], store.ExecRunning)
	if extExec.Trust != store.TrustExternal || extExec.CallerOpenID != "ou_colleague" {
		t.Fatalf("ext exec trust/caller = (%q, %q), want (%q, ou_colleague)", extExec.Trust, extExec.CallerOpenID, store.TrustExternal)
	}
	extMsg, err := d.store.DiscMessage(extExec.Message)
	if err != nil {
		t.Fatal(err)
	}
	if extMsg.AuthorID != "lark:ou_colleague" || extMsg.AuthorName != "张三" {
		t.Fatalf("colleague message author = (%q, %q), want (lark:ou_colleague, 张三)", extMsg.AuthorID, extMsg.AuthorName)
	}
	readAll(t, d, extExec)

	_, err = callErr(d.discMention, map[string]any{
		"execution": extExec.ID,
		"to":        skipMember.Name,
		"body":      "please run write command",
		"caller":    extExec.Worker,
	})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("external execution mentioning skip member = %v, want permission_denied", err)
	}

	res, err := callErr(d.discMention, map[string]any{
		"execution": extExec.ID,
		"to":        roPeer.Name,
		"body":      "please inspect logs",
		"caller":    extExec.Worker,
	})
	if err != nil {
		t.Fatalf("external execution mentioning readonly member failed: %v", err)
	}
	mentioned := res.(discPostResult).Execution
	if mentioned == nil || mentioned.Trust != store.TrustExternal || mentioned.CallerOpenID != "ou_colleague" {
		t.Fatalf("mentioned execution must inherit external trust: %+v", mentioned)
	}

	// 3. 结果卡快捷操作按钮同样按主人/同事正确落库 AuthorID 与 AuthorName
	if err := host.StopExecution(extExec.ID); err != nil {
		t.Fatalf("StopExecution ext exec: %v", err)
	}
	actOwnerIDs, err := host.PostResultActionCaller(binding, ownerExec.ID, "继续排查", "[Feishu]", true, "ou_owner", "", "邓博")
	if err != nil || len(actOwnerIDs) != 1 {
		t.Fatalf("PostResultActionCaller owner: ids=%v err=%v", actOwnerIDs, err)
	}
	actOwnerExec, err := d.store.Execution(actOwnerIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	actOwnerMsg, err := d.store.DiscMessage(actOwnerExec.Message)
	if err != nil {
		t.Fatal(err)
	}
	if actOwnerMsg.AuthorID != id.ID || actOwnerMsg.AuthorName != "邓博" {
		t.Fatalf("result action owner msg author = (%q, %q), want (%q, 邓博)", actOwnerMsg.AuthorID, actOwnerMsg.AuthorName, id.ID)
	}

	actExtIDs, err := host.PostResultActionCaller(binding, extExec.ID, "确认回填", "[Feishu]", false, "ou_colleague", "", "张三")
	if err != nil || len(actExtIDs) != 1 {
		t.Fatalf("PostResultActionCaller external: ids=%v err=%v", actExtIDs, err)
	}
	actExtExec, err := d.store.Execution(actExtIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	actExtMsg, err := d.store.DiscMessage(actExtExec.Message)
	if err != nil {
		t.Fatal(err)
	}
	if actExtMsg.AuthorID != "lark:ou_colleague" || actExtMsg.AuthorName != "张三" {
		t.Fatalf("result action external msg author = (%q, %q), want (lark:ou_colleague, 张三)", actExtMsg.AuthorID, actExtMsg.AuthorName)
	}
}

func TestExternalCallerAllowsStatuslineAndBlocksSpoofing(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	id, err := d.identity()
	if err != nil {
		t.Fatal(err)
	}
	mid, _, err := d.store.AddMemberOnce(store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        "ExtStatusBot",
		Agent:       "claude",
		WorkspaceID: w.ID,
		Permission:  store.BotPermReadOnly,
		Owner:       id.ID,
		CreatedAt:   time.Now(),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	hostAdapter := larkHost{d: d}
	binding := store.LarkBinding{
		ID:            "lb_ext_sl",
		BotID:         "lbot_1",
		ChatID:        "oc_ext_sl",
		ChatType:      "group",
		DiscussionKey: disc.Key,
		MemberID:      mid,
		WorkspaceID:   w.ID,
		Agent:         "claude",
		Active:        true,
	}
	ids, err := hostAdapter.PostFromLarkCaller(binding, "colleague ask", "[Feishu]", nil, nil, false, "ou_colleague", "", "张三")
	if err != nil || len(ids) != 1 {
		t.Fatalf("PostFromLarkCaller: ids=%v err=%v", ids, err)
	}
	extExec := waitExec(t, d, ids[0], store.ExecRunning)
	defer func() { _ = hostAdapter.StopExecution(extExec.ID) }()

	s := d.liveSession(extExec.Worker)
	if s == nil {
		t.Fatalf("missing live session for %s", extExec.Worker)
	}
	const ownSID = "sess-ext-own"
	const otherSID = "sess-other-victim"
	transcriptPath := filepath.Join(t.TempDir(), ownSID+".jsonl")
	if err := os.WriteFile(transcriptPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.agent = "claude"
	s.mu.Unlock()
	s.SetAgent(host.AgentState{
		Status:         "working",
		SessionID:      ownSID,
		TranscriptPath: transcriptPath,
		At:             time.Now(),
	})

	extCtx := rpc.WithPeerPID(context.Background(), s.Pid())

	// 1. 外部轮次白名单放行 statusline.antigravity 与 usage.report，同时继续拒绝非白名单 RPC
	for _, allowed := range []string{"statusline.antigravity", "usage.report"} {
		if err := d.authorizeExternalCallerRPC(extCtx, allowed, false); err != nil {
			t.Fatalf("authorizeExternalCallerRPC(%q) = %v, want nil", allowed, err)
		}
	}
	for _, denied := range []string{"history.list", "usage.refresh"} {
		if err := d.authorizeExternalCallerRPC(extCtx, denied, false); err == nil {
			t.Fatalf("authorizeExternalCallerRPC(%q) = nil, want permission_denied", denied)
		}
	}

	// 2. 伪造其他 terminal ID 上报 statusline.antigravity 必须被内核 peerPID 拦截
	spoofRaw, _ := json.Marshal(map[string]any{
		"terminal": "t_other_terminal",
		"at":       time.Now(),
		"payload": map[string]any{
			"product":         "antigravity",
			"conversation_id": ownSID,
		},
	})
	if _, err := d.antigravityStatusline(extCtx, spoofRaw); err == nil {
		t.Fatal("antigravityStatusline with spoofed terminal ID must fail")
	}

	// 3. Claude 外部轮次仅允许写入本终端匹配 session_id 的上下文读数，伪造其他 session_id 不落盘
	otherRaw, _ := json.Marshal(map[string]any{
		"agent":    "claude",
		"terminal": extExec.Worker,
		"payload": map[string]any{
			"session_id":      otherSID,
			"transcript_path": transcriptPath,
			"context_window": map[string]any{
				"context_window_size": 100000,
				"used_percentage":     91.0,
				"current_usage":       map[string]any{"input_tokens": 91000},
			},
		},
	})
	if _, err := d.usageReport(extCtx, otherRaw); err != nil {
		t.Fatalf("usageReport mismatched session: %v", err)
	}
	if _, ok := history.ReadReportedContext(d.cfg.Home, "claude", otherSID, transcriptPath); ok {
		t.Fatal("external caller must not write context for another session_id")
	}

	ownRaw, _ := json.Marshal(map[string]any{
		"agent":    "claude",
		"terminal": extExec.Worker,
		"payload": map[string]any{
			"session_id":      ownSID,
			"transcript_path": transcriptPath,
			"context_window": map[string]any{
				"context_window_size": 100000,
				"used_percentage":     42.0,
				"current_usage":       map[string]any{"input_tokens": 42000},
			},
		},
	})
	if _, err := d.usageReport(extCtx, ownRaw); err != nil {
		t.Fatalf("usageReport own session: %v", err)
	}
	gotCtx, ok := history.ReadReportedContext(d.cfg.Home, "claude", ownSID, transcriptPath)
	if !ok || gotCtx.Percent() != 42 {
		t.Fatalf("ReadReportedContext(ownSID) = (%+v, %v), want 42%%", gotCtx, ok)
	}
}
