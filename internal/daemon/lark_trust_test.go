package daemon

import (
	"errors"
	"testing"
	"time"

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
	ownerIDs, err := host.PostFromLarkCaller(binding, "owner ask", "[Feishu]", nil, nil, true, "ou_owner", "")
	if err != nil || len(ownerIDs) != 1 {
		t.Fatalf("PostFromLarkCaller owner: ids=%v err=%v", ownerIDs, err)
	}
	ownerExec := waitExec(t, d, ownerIDs[0], store.ExecRunning)
	if ownerExec.Trust != store.TrustOwner || ownerExec.CallerOpenID != "ou_owner" {
		t.Fatalf("owner exec trust/caller = (%q, %q), want (%q, ou_owner)", ownerExec.Trust, ownerExec.CallerOpenID, store.TrustOwner)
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
	extIDs, err := host.PostFromLarkCaller(binding, "colleague ask", "[Feishu]", nil, nil, false, "ou_colleague", "")
	if err != nil || len(extIDs) != 1 {
		t.Fatalf("PostFromLarkCaller external: ids=%v err=%v", extIDs, err)
	}
	extExec := waitExec(t, d, extIDs[0], store.ExecRunning)
	if extExec.Trust != store.TrustExternal || extExec.CallerOpenID != "ou_colleague" {
		t.Fatalf("ext exec trust/caller = (%q, %q), want (%q, ou_colleague)", extExec.Trust, extExec.CallerOpenID, store.TrustExternal)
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
}
