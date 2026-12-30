package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"posse/internal/store"
)

// TestReadOnlyHardExemptionAndLegacyGrokRejection 验证：
//  1. 两个独立 1:1 机器人会话共用同一工作区目录时，硬只读机器人（Codex readonly）与写入机器人并发不触发 held，
//     非只读机器人（Grok ask）仍触发同目录 concurrent held；
//  2. 历史遗留 grok+readonly 仍被 ensureBotMember 拒绝；
//  3. discussion.post 不再因未入群全局机器人 ID（target 或旧 botIds 字段）自动拉人入会话，也不再注入自然 @ 协作线索。
func TestReadOnlyHardExemptionAndLegacyGrokRejection(t *testing.T) {
	d, w, _ := newDiscDaemon(t)

	reviewer, err := d.store.SaveBot(store.Bot{
		Name:               "Reviewer",
		Description:        "Review code changes strictly in read-only mode",
		Agent:              "codex",
		Permission:         store.BotPermReadOnly,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	grokAsk, err := d.store.SaveBot(store.Bot{
		Name:               "GrokHelper",
		Description:        "Grok helper role",
		Agent:              "grok",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	grokRO, err := d.store.SaveBot(store.Bot{
		Name:               "LegacyGrokRO",
		Description:        "Legacy Grok read-only role without hard sandbox",
		Agent:              "grok",
		Permission:         store.BotPermReadOnly,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	architect, err := d.store.SaveBot(store.Bot{
		Name:               "Architect",
		Description:        "Design architecture and write plans",
		Agent:              "claude",
		Permission:         store.BotPermSkip,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	openChat := func(bot store.Bot) store.Discussion {
		t.Helper()
		disc, _, _, err := d.openOrCreateBotChat(context.Background(), bot, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		return disc
	}
	discArch := openChat(architect)
	discRev := openChat(reviewer)
	discGrok := openChat(grokAsk)

	// 1. 写入者 Architect 与硬只读 Reviewer 同目录并发启动，且正文中的 @GrokHelper 不注入跨机器人协作线索
	ra := postTo(t, d, discArch, "please design login flow and note @GrokHelper", "", "c-arch-1")
	rr := postTo(t, d, discRev, "review login flow", "", "c-rev-1")
	xa := waitExec(t, d, ra.Execution.ID, store.ExecRunning)
	_ = waitExec(t, d, rr.Execution.ID, store.ExecRunning)

	page := call(t, d.discRead, map[string]any{"execution": xa.ID, "caller": xa.Worker}).(store.ContextPage)
	if strings.Contains(page.Text, "Collaborators mentioned in this request") {
		t.Fatalf("retired collaborator mention hint should not appear in context:\n%s", page.Text)
	}

	// 2. 同目录启动非只读 GrokHelper：因 Architect 占用写锁必须进入 concurrent held
	rg := postTo(t, d, discGrok, "check docs", "", "c-grok-1")
	xg := waitExec(t, d, rg.Execution.ID, store.ExecHeld)
	if !strings.HasPrefix(xg.Reason, "concurrent:") {
		t.Fatalf("expected concurrent non-readonly grok role to be held, got %q", xg.Reason)
	}

	// 3. 历史 grok+readonly 在 ensureBotMember 中仍被硬拒绝
	if _, err := d.ensureBotMember(context.Background(), discArch, grokRO); err == nil || !strings.Contains(err.Error(), "strict read-only") {
		t.Fatalf("expected legacy grok+readonly to be rejected, got %v", err)
	}

	// 4. 向 Architect 会话传入外部全局机器人 ID 不应拉入会话
	badRaw, _ := json.Marshal(map[string]any{
		"discussion": discArch.Key,
		"body":       "try external bot",
		"target":     reviewer.ID,
		"clientId":   "c-no-auto-join",
	})
	if _, err := d.discPost(context.Background(), badRaw); err == nil {
		t.Fatal("expected external global bot target to be rejected")
	}
	if ms, err := d.store.Members(discArch.Key); err != nil || len(ms) != 1 {
		t.Fatalf("discArch should still have only 1 member, got %+v err=%v", ms, err)
	}
}
