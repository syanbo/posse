package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// 切号工具只切了系统钥匙串/桌面登录态、未更新 antigravity-oauth-token 里的 id_token_email 时，
// 应以 agy 实际运行日志认证出的邮箱为准，且后续快照与冷重启不得被旧文件覆写回去。
func TestAntigravityLogAccountOverridesStaleAuthFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	authPath := usage.AntigravityAuthPath(home)
	if err := os.MkdirAll(filepath.Dir(authPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authPath, []byte(`{"id_token_email":"stale@gmail.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	_ = os.Chtimes(authPath, past, past)

	binDir := filepath.Join(home, "fakebin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeAgy := filepath.Join(binDir, "agy")
	script := `#!/bin/sh
cmd="$4"
log=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--log-file" ]; then
    log="$2"
    shift 2
    continue
  fi
  shift
done
if [ -n "$log" ]; then
  echo "I1209 15:25:40.894269 1 server_oauth.go:251] applyAuthResult: email=live@gmail.com, authMethod=consumer, quotaProject=" >"$log"
fi
if [ "$cmd" = /usage ]; then
  cat <<'JSON'
{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.85}]}]}}}
JSON
  exit 0
fi
if [ "$cmd" = /credits ]; then
  cat <<'JSON'
{"status":"SUCCESS","num_turns":0,"command":{"name":"credits","data":{"remaining_credits":12}}}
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
	oldAt := time.Now().Add(-time.Minute).UnixMilli()
	d.usage.store.Update(usage.Usage{
		Agent:     "antigravity",
		Account:   "stale@gmail.com",
		Plan:      "Google AI Ultra",
		Windows:   []usage.Window{{QuotaID: "gemini-5h", Name: "Gemini Models", Percent: 50, Minutes: 300}},
		UpdatedAt: oldAt,
	})

	d.antigravityAsk(context.Background(), true)
	list := d.usage.store.List(time.Now())
	if len(list) != 1 || list[0].Account != "live@gmail.com" || list[0].Plan != "" || len(list[0].Windows) != 1 || list[0].AICredits == nil || list[0].AICredits.Remaining != 12 {
		t.Fatalf("after live refresh = %+v", list)
	}

	// 后续快照刷新时，旧文件未变更，不得把 live@gmail.com 覆盖回 stale@gmail.com。
	st := d.usageSnapshot(true)
	if len(st.Usages) != 1 || st.Usages[0].Account != "live@gmail.com" || len(st.Usages[0].Windows) != 1 {
		t.Fatalf("snapshot reverted live account to stale file: %+v", st.Usages)
	}

	// 模拟常驻进程重启（冷启动），旧文件 mtime 早于最近读数，也不得清空 live@gmail.com。
	d2 := &Daemon{cfg: Config{Home: home, HistoryRoots: &history.Roots{Home: home}}}
	d2.agents.path = binDir
	d2.usage.store = usage.Open(home)
	d2.usage.store.SetGrokCloudOff(true)
	d2.usage.store.SetCodexOff(true)
	st2 := d2.usageSnapshot(false)
	if len(st2.Usages) != 1 || st2.Usages[0].Account != "live@gmail.com" || len(st2.Usages[0].Windows) != 1 {
		t.Fatalf("cold restart reverted live account to stale file: %+v", st2.Usages)
	}

	// 一旦本地 OAuth 文件真的被更新为另一个新账号，应立即感知切号。
	if err := os.WriteFile(authPath, []byte(`{"id_token_email":"third@gmail.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(authPath, future, future)
	st3 := d2.usageSnapshot(false)
	if len(st3.Usages) != 1 || st3.Usages[0].Account != "third@gmail.com" || len(st3.Usages[0].Windows) != 0 {
		t.Fatalf("updated auth file did not trigger switch: %+v", st3.Usages)
	}

	// 场景补充 1：切回旧文件原账号 stale@gmail.com（mtime 推进）时，必须清除 live 缓存并识别为切号。
	d.antigravityAsk(context.Background(), true) // d.live 仍为 live@gmail.com
	if err := os.WriteFile(authPath, []byte(`{"id_token_email":"stale@gmail.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	future2 := time.Now().Add(4 * time.Second)
	_ = os.Chtimes(authPath, future2, future2)
	if got := d.activeAntigravityAccount(); got != "stale@gmail.com" {
		t.Fatalf("rewriting auth file back to original email = %q, want stale@gmail.com", got)
	}

	// 场景补充 2：先删除凭据文件再重建为另一个账号，必须清除 live 缓存并感知新文件。
	d.antigravityAsk(context.Background(), true)
	_ = os.Remove(authPath)
	_ = d.activeAntigravityAccount()
	if err := os.WriteFile(authPath, []byte(`{"id_token_email":"recreated@gmail.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	future3 := time.Now().Add(6 * time.Second)
	_ = os.Chtimes(authPath, future3, future3)
	if got := d.activeAntigravityAccount(); got != "recreated@gmail.com" {
		t.Fatalf("recreated auth file = %q, want recreated@gmail.com", got)
	}
}

// /usage 失败（如无百分比配额桶）而 /credits 返回无积分钱包时，不得因旧文件账号与钥匙串账号不同触发无限重查。
func TestAntigravityUsageFailWithKeychainCreditsDoesNotLoop(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	authPath := usage.AntigravityAuthPath(home)
	if err := os.MkdirAll(filepath.Dir(authPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authPath, []byte(`{"id_token_email":"stale@gmail.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	_ = os.Chtimes(authPath, past, past)

	countFile := filepath.Join(home, "calls.log")
	binDir := filepath.Join(home, "fakebin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeAgy := filepath.Join(binDir, "agy")
	script := `#!/bin/sh
cmd="$4"
echo "$cmd" >> "` + countFile + `"
log=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--log-file" ]; then
    log="$2"
    shift 2
    continue
  fi
  shift
done
if [ -n "$log" ]; then
  echo "I1209 15:25:40.894269 1 server_oauth.go:251] applyAuthResult: email=live@gmail.com, authMethod=consumer, quotaProject=" >"$log"
fi
if [ "$cmd" = /usage ]; then
  echo '{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[]}}}'
  exit 0
fi
if [ "$cmd" = /credits ]; then
  echo '{"status":"ERROR","num_turns":0,"error":"/credits failed: retrieving credits: no credits info found"}'
  exit 1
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
	d.usage.store.Update(usage.Usage{
		Agent:     "antigravity",
		Account:   "stale@gmail.com",
		Windows:   []usage.Window{{QuotaID: "gemini-5h", Name: "Gemini Models", Percent: 10, Minutes: 300}},
		UpdatedAt: time.Now().Add(-time.Minute).UnixMilli(),
	})

	d.antigravityAsk(context.Background(), true)
	time.Sleep(150 * time.Millisecond)

	b, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected exactly 2 calls (/usage + /credits), got %d: %v", len(lines), lines)
	}
	if got := d.activeAntigravityAccount(); got != "live@gmail.com" {
		t.Fatalf("active account = %q, want live@gmail.com", got)
	}
}
