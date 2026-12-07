package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/usage"
)

// 关掉套餐用量后，statusLine 报上来的读数不记、也不给界面；重新打开后照常记。
func TestUsageOff(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("CODEX_HOME", home)
	t.Setenv("GROK_HOME", home)
	d := &Daemon{cfg: Config{Home: home}}
	// 重新打开用量会在后台补查，测试结束后环境会恢复，必须隔离 daemon 自己的搜索路径。
	d.agents.path = home
	d.usage.store = usage.Open(home)
	d.usage.store.SetGrokCloudOff(true)
	d.usage.store.SetCodexOff(true)
	d.usage.grok = usage.NewGrokLog(usage.GrokLogPath())
	d.usage.codexAt = map[string]time.Time{}
	report := func() bool {
		raw, _ := json.Marshal(usageReportParams{Agent: "claude", Payload: json.RawMessage(`{"rate_limits":{"five_hour":{"used_percentage":15,"resets_at":4102444800}}}`)})
		res, err := d.usageReport(context.Background(), raw)
		if err != nil {
			t.Fatal(err)
		}
		return res.(map[string]bool)["updated"]
	}
	set := func(off bool) {
		raw, _ := json.Marshal(map[string]bool{"off": off})
		if _, err := d.usageSet(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
	}

	set(true)
	if report() {
		t.Fatal("report recorded while off")
	}
	if st := d.usageStatus(); !st.Off || len(st.Usages) != 0 {
		t.Fatalf("status while off: %+v", st)
	}
	if st, err := d.usageRefresh(context.Background(), nil); err != nil || !st.(*usageStatus).Off {
		t.Fatalf("refresh while off: %+v %v", st, err)
	}

	set(false)
	if !report() {
		t.Fatal("report not recorded after turning back on")
	}
	if st := d.usageStatus(); st.Off || len(st.Usages) != 1 {
		t.Fatalf("status after on: %+v", st)
	}
}

// 设置里关掉的 agent：它的读数不记、也不给界面；重新打开后照常记，之前记下的也重新给出。
func TestUsageAgentDisabled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("CODEX_HOME", home)
	t.Setenv("GROK_HOME", home)
	d := &Daemon{cfg: Config{Home: home}}
	d.agents.path = home
	d.usage.store = usage.Open(home)
	d.usage.store.SetGrokCloudOff(true)
	d.usage.store.SetCodexOff(true)
	d.usage.grok = usage.NewGrokLog(usage.GrokLogPath())
	d.usage.codexAt = map[string]time.Time{}
	d.usage.store.Update(usage.Usage{Agent: "codex", Windows: []usage.Window{{Percent: 3, Minutes: 300}}, UpdatedAt: time.Now().UnixMilli()})
	report := func() bool {
		raw, _ := json.Marshal(usageReportParams{Agent: "claude", Payload: json.RawMessage(`{"rate_limits":{"five_hour":{"used_percentage":15,"resets_at":4102444800}}}`)})
		res, err := d.usageReport(context.Background(), raw)
		if err != nil {
			t.Fatal(err)
		}
		return res.(map[string]bool)["updated"]
	}
	agents := func(st *usageStatus) []string {
		var out []string
		for _, u := range st.Usages {
			out = append(out, u.Agent)
		}
		return out
	}

	for _, n := range []string{"claude", "codex"} {
		if err := agent.SetEnabled(home, n, false); err != nil {
			t.Fatal(err)
		}
	}
	if report() {
		t.Fatal("report recorded while claude is disabled")
	}
	if got := agents(d.usageStatus()); len(got) != 0 {
		t.Fatalf("status while disabled: %v", got)
	}

	if err := agent.SetEnabled(home, "claude", true); err != nil {
		t.Fatal(err)
	}
	if !report() {
		t.Fatal("report not recorded after enabling claude")
	}
	if got := agents(d.usageStatus()); !slices.Equal(got, []string{"claude"}) {
		t.Fatalf("status with codex disabled: %v", got)
	}
	if err := agent.SetEnabled(home, "codex", true); err != nil {
		t.Fatal(err)
	}
	if got := agents(d.usageStatus()); len(got) != 2 {
		t.Fatalf("status after enabling codex: %v", got)
	}
}

// Codex 的 PostToolUse 按会话文件限频：间隔内的同一个文件不再读；过了间隔的旧文件记录被清掉，不一直攒着。
func TestCodexUsageThrottlePrunes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home)
	d := &Daemon{}
	d.cfg.Home = home
	d.usage.store = usage.Open(home)
	d.usage.codexAt = map[string]time.Time{}
	old := time.Now().Add(-codexEvery - time.Second)
	for _, p := range []string{"/old/a.jsonl", "/old/b.jsonl"} {
		d.usage.codexAt[p] = old
	}
	hook := func(path string) {
		d.usageHook("codex", "PostToolUse", json.RawMessage(`{"transcript_path":"`+path+`"}`))
	}
	hook("/new/c.jsonl")
	d.usage.mu.Lock()
	first, kept := d.usage.codexAt["/new/c.jsonl"], len(d.usage.codexAt)
	d.usage.mu.Unlock()
	if first.IsZero() || kept != 1 {
		t.Fatalf("after first hook: %v", d.usage.codexAt)
	}
	hook("/new/c.jsonl")
	d.usage.mu.Lock()
	again := d.usage.codexAt["/new/c.jsonl"]
	d.usage.mu.Unlock()
	if !again.Equal(first) {
		t.Fatal("hook within the interval read again")
	}
}

func TestContextReportWithoutPlanUsage(t *testing.T) {
	d := &Daemon{cfg: Config{Home: t.TempDir()}}
	d.usage.store = usage.Open(d.cfg.Home)
	d.usage.store.SetOff(true)
	raw, _ := json.Marshal(usageReportParams{Agent: "claude", Payload: json.RawMessage(`{"session_id":"s","context_window":{"context_window_size":1000000,"used_percentage":16.8}}`)})
	if _, err := d.usageReport(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if c, ok := history.ReadReportedContext(d.cfg.Home, "claude", "s", ""); !ok || c.Percent() != 17 {
		t.Fatalf("context with usage off: %+v %v", c, ok)
	}
	if len(d.usage.store.List(time.Now())) != 0 {
		t.Fatal("plan usage recorded while off")
	}
}

func TestContextWriteFailureKeepsPlanUsage(t *testing.T) {
	d := &Daemon{cfg: Config{Home: t.TempDir()}}
	d.usage.store = usage.Open(d.cfg.Home)
	d.usage.claudeAt = time.Now()
	if err := os.WriteFile(filepath.Join(d.cfg.Home, "session-context"), []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(usageReportParams{Agent: "claude", Payload: json.RawMessage(`{"session_id":"s","context_window":{"used_percentage":17},"rate_limits":{"five_hour":{"used_percentage":20}}}`)})
	if _, err := d.usageReport(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	got := d.usage.store.List(time.Now())
	if len(got) != 1 || got[0].Windows[0].Percent != 20 {
		t.Fatalf("plan usage lost: %+v", got)
	}
}

// 桌面在 ui.json 调整过的 usageOrder 会同步到常驻进程输出的套餐列表顺序，未列出的项保持原顺序排在后面。
func TestUsageOrderFromUIState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	d := &Daemon{cfg: Config{Home: home}}
	d.agents.path = home
	d.usage.store = usage.Open(home)
	d.usage.store.SetGrokCloudOff(true)
	d.usage.store.SetCodexOff(true)
	now := time.Now().UnixMilli()
	for _, name := range []string{"claude", "codex", "grok", "antigravity"} {
		d.usage.store.Update(usage.Usage{
			Agent:     name,
			Windows:   []usage.Window{{Percent: 10, Minutes: 300}},
			UpdatedAt: now,
		})
	}
	uiJSON := `{"usageOrder":["antigravity","grok","unknown","antigravity"]}`
	if err := os.WriteFile(filepath.Join(home, "ui.json"), []byte(uiJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	st := d.usageSnapshot(false)
	var got []string
	for _, u := range st.Usages {
		got = append(got, u.Agent)
	}
	want := []string{"antigravity", "grok", "claude", "codex"}
	if !slices.Equal(got, want) {
		t.Fatalf("usage order = %v, want %v", got, want)
	}
}

// Antigravity 本地 OAuth 凭据切换账号后，快照检测会立即清空旧账号数据并自动触发一次强制刷新，拉回新账号额度。
func TestAntigravityAccountSwitchTriggersRefresh(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	authPath := usage.AntigravityAuthPath(home)
	if err := os.MkdirAll(filepath.Dir(authPath), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAuth := func(email string) {
		t.Helper()
		if err := os.WriteFile(authPath, []byte(`{"id_token_email":"`+email+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		// 推动 mtime 避免部分文件系统秒级精度导致同秒覆写未感知
		future := time.Now().Add(2 * time.Second)
		_ = os.Chtimes(authPath, future, future)
	}
	writeAuth("alice@gmail.com")

	binDir := filepath.Join(home, "fakebin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeAgy := filepath.Join(binDir, "agy")
	script := `#!/bin/sh
if [ "$4" = /usage ]; then
  cat <<'JSON'
{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"plan_tier":"Google AI Pro","groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.75}]}]}}}
JSON
  exit 0
fi
if [ "$4" = /credits ]; then
  cat <<'JSON'
{"status":"SUCCESS","num_turns":0,"command":{"name":"credits","data":{"remaining_credits":77}}}
JSON
  exit 0
fi
exit 2
`
	if err := os.WriteFile(fakeAgy, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	d := &Daemon{cfg: Config{Home: home, HistoryRoots: &history.Roots{Home: home}}}
	d.agents.path = binDir
	d.usage.store = usage.Open(home)
	d.usage.store.SetGrokCloudOff(true)
	d.usage.store.SetCodexOff(true)
	// 预设旧账号读数与刚刷过的时间戳（在 5 分钟节流期内），验证切号会跳过节流自动重拉。
	now := time.Now()
	d.usage.antigravityAt = now
	d.usage.store.Update(usage.Usage{
		Agent:     "antigravity",
		Account:   "alice@gmail.com",
		Plan:      "Google AI Ultra",
		Windows:   []usage.Window{{QuotaID: "gemini-weekly", Name: "Gemini Models", Percent: 80, Minutes: 10080}},
		UpdatedAt: now.UnixMilli(),
	})
	d.usage.store.UpdateAntigravityCreditsFor("alice@gmail.com", &usage.AICredits{Remaining: 999, At: now.UnixMilli()})

	// 切换到新账号
	writeAuth("bob@company.com")
	st := d.usageSnapshot(true)
	if len(st.Usages) != 1 || st.Usages[0].Account != "bob@company.com" || len(st.Usages[0].Windows) != 0 || st.Usages[0].AICredits != nil {
		t.Fatalf("snapshot right after switch leaked old account data: %+v", st.Usages)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		list := d.usage.store.List(time.Now())
		if len(list) == 1 && list[0].Account == "bob@company.com" && len(list[0].Windows) == 1 && list[0].AICredits != nil {
			u := list[0]
			if u.Plan != "Google AI Pro" || u.Windows[0].Percent != 25 || u.AICredits.Remaining != 77 {
				t.Fatalf("refreshed usage mismatch: %+v", u)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for switched account refresh; store=%+v", d.usage.store.List(time.Now()))
}
