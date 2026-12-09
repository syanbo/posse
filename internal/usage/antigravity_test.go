package usage

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAntigravityCreditsQuery(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		exit         int
		known, fail  bool
	}{
		{"zero balance", `{"status":"SUCCESS","num_turns":0,"command":{"name":"credits","data":{"remaining_credits":0}}}`, 0, true, false},
		{"no wallet reading", `{"status":"ERROR","num_turns":0,"error":"/credits failed: retrieving credits: no credits info found"}`, 1, false, false},
		{"missing balance", `{"status":"SUCCESS","num_turns":0,"command":{"name":"credits","data":{}}}`, 0, false, true},
		{"model turn", `{"status":"SUCCESS","num_turns":1,"command":{"name":"credits","data":{"remaining_credits":0}}}`, 0, false, true},
		{"other command", `{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"remaining_credits":0}}}`, 0, false, true},
		{"query failed", `{"status":"ERROR","num_turns":0,"error":"timeout"}`, 1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "agy")
			script := fmt.Sprintf("#!/bin/sh\n[ \"$4\" = /credits ] || exit 2\ncat <<'JSON'\n%s\nJSON\nexit %d\n", tc.output, tc.exit)
			if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			got, err := FetchAntigravityCredits(t.Context(), exe, nil, now)
			if (err != nil) != tc.fail || (got != nil) != tc.known {
				t.Fatalf("credits=%+v, err=%v", got, err)
			}
			if got != nil && (got.Remaining != 0 || got.At != now.UnixMilli()) {
				t.Fatalf("credits=%+v", got)
			}
		})
	}
}

func TestAntigravityCreditsSurviveQuotaRefresh(t *testing.T) {
	home := t.TempDir()
	store := Open(home)
	now := time.Now()
	credits := &AICredits{Remaining: 42, At: now.UnixMilli()}
	store.UpdateAntigravityCredits(credits)
	window := Window{QuotaID: "quota", Percent: 72}
	store.Update(Usage{Agent: "antigravity", Windows: []Window{window}, UpdatedAt: now.Add(time.Minute).UnixMilli()})
	store = Open(home)
	got := store.List(now)[0]
	if got.AICredits == nil || *got.AICredits != *credits || len(got.Windows) != 1 || got.Windows[0] != window {
		t.Fatalf("unexpected persisted balance or quota: %+v", got)
	}
	store.UpdateAntigravityCredits(nil)
	got = store.List(now)[0]
	if got.AICredits != nil || len(got.Windows) != 1 || got.Windows[0] != window {
		t.Fatalf("credit clearing changed the quota: %+v", got)
	}
}

func TestAntigravityQuotaWindows(t *testing.T) {
	now := time.Date(2026, 11, 23, 5, 0, 0, 0, time.UTC)
	u, err := parseAntigravityUsage([]byte(`{
		"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[
			{"name":"Gemini Models","buckets":[
				{"id":"gemini-week","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.75,"reset_time":"2026-11-24T05:00:00Z"},
				{"id":"gemini-5h","name":"Limit Remaining","window":"five_hours","remaining_fraction":0.5},
				{"id":"disabled","remaining_fraction":0,"disabled":true},
				{"id":"missing","name":"Missing Fraction"}
			]},
			{"name":"Claude and GPT models","buckets":[
				{"id":"other-week","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0}
			]}
		]}}}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if u.Agent != "antigravity" || len(u.Windows) != 3 || u.UpdatedAt != now.UnixMilli() {
		t.Fatalf("invalid reading: %+v", u)
	}
	if w := u.Windows[0]; w.Name != "Gemini Models" || w.Percent != 25 || w.Minutes != 10080 || w.ResetsAt != now.Add(24*time.Hour).UnixMilli() {
		t.Fatalf("invalid window: %+v", w)
	}
	store := Open(t.TempDir())
	store.Update(u)
	got := store.List(now.Add(25 * time.Hour))[0]
	if len(got.Windows) != 3 || !got.Windows[0].Unknown || got.Windows[1].Minutes != 300 || got.Windows[2].Percent != 100 {
		t.Fatalf("window lost or reset incorrectly: %+v", got.Windows)
	}
}

func TestAntigravityRejectsUnrelatedOutput(t *testing.T) {
	for _, raw := range []string{
		`{"status":"SUCCESS","num_turns":1,"command":{"name":"usage"}}`,
		`{"status":"SUCCESS","num_turns":0,"response":"No quota data"}`,
		`{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[]}}}`,
	} {
		if u, err := parseAntigravityUsage([]byte(raw), time.Now()); err == nil || u.Agent != "" {
			t.Fatalf("unexpected reading from %s: %+v, %v", raw, u, err)
		}
	}
}

func TestAntigravityStatusQuotaPreservesOtherWindows(t *testing.T) {
	s := Open(t.TempDir())
	now := time.Now().Truncate(time.Second)
	reset := now.Add(time.Hour)
	s.Update(Usage{Agent: "antigravity", UpdatedAt: now.UnixMilli(), Windows: []Window{
		{QuotaID: "a", Name: "Gemini", Percent: 10, Minutes: 10080, ResetsAt: reset.UnixMilli()},
		{QuotaID: "b", Name: "Claude and GPT", Percent: 20, Minutes: 300, ResetsAt: reset.UnixMilli()},
	}})
	remaining := 0.75
	update := map[string]AntigravityStatusQuota{"a": {Remaining: &remaining, Reset: reset.Format(time.RFC3339)}}
	if !s.UpdateAntigravityStatusQuota(update, now.Add(time.Second)) {
		t.Fatal("new quota was ignored")
	}
	remaining = 0.875
	if s.UpdateAntigravityStatusQuota(update, now.Add(2*time.Second)) {
		t.Fatal("another process's cached quota reversed the reading")
	}
	windows := s.List(now)[0].Windows
	if len(windows) != 2 || windows[0].Name != "Gemini" || windows[0].Percent != 25 || windows[1].Percent != 20 {
		t.Fatalf("partial status line replaced named windows: %+v", windows)
	}
}

func TestAntigravityPlanSurvivesQuotaRefresh(t *testing.T) {
	home := t.TempDir()
	store := Open(home)
	now := time.Now()
	// 状态栏在首次 /usage 之前先报出 plan_tier，后续 /usage 刷新应保留该套餐名。
	if !store.UpdateAntigravityStatusPlan("Google AI Ultra", now) {
		t.Fatal("initial plan_tier update should persist")
	}
	if store.UpdateAntigravityStatusPlan("Google AI Ultra", now) {
		t.Fatal("duplicate plan_tier update should be a no-op")
	}
	store.UpdateAntigravityCredits(nil)
	store.Update(Usage{
		Agent:     "antigravity",
		Windows:   []Window{{QuotaID: "gemini-weekly", Name: "Gemini Models", Percent: 12, Minutes: 10080}},
		UpdatedAt: now.UnixMilli(),
	})
	store = Open(home)
	got := store.List(now)[0]
	if got.Plan != "Google AI Ultra" || len(got.Windows) != 1 || got.Windows[0].Percent != 12 {
		t.Fatalf("plan lost after /usage refresh: %+v", got)
	}
	// 更旧时间戳的状态栏上报不应覆盖较新的套餐名
	if store.UpdateAntigravityStatusPlan("Google AI Pro", now.Add(-time.Minute)) {
		t.Fatal("stale status line timestamp should not overwrite plan_tier")
	}
	// 切换档位且时间戳不早于读数时间时应更新
	if !store.UpdateAntigravityStatusPlan("Google AI Pro", now.Add(time.Second)) {
		t.Fatal("changed plan_tier should update")
	}
	if got := store.List(now)[0]; got.Plan != "Google AI Pro" {
		t.Fatalf("plan = %q, want Google AI Pro", got.Plan)
	}
}

func TestAntigravityAccountAndSwitch(t *testing.T) {
	home := t.TempDir()
	if got := AntigravityAccount(home); got != "" {
		t.Fatalf("missing auth file = %q", got)
	}
	authPath := AntigravityAuthPath(home)
	if err := os.MkdirAll(filepath.Dir(authPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authPath, []byte(`{"id_token_email":"  alice@gmail.com  "}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := AntigravityAccount(home); got != "alice@gmail.com" {
		t.Fatalf("account = %q, want alice@gmail.com", got)
	}

	store := Open(t.TempDir())
	now := time.Now()
	store.Update(Usage{
		Agent:     "antigravity",
		Plan:      "Google AI Ultra",
		Windows:   []Window{{QuotaID: "gemini-weekly", Name: "Gemini Models", Percent: 18, Minutes: 10080}},
		UpdatedAt: now.UnixMilli(),
	})
	store.UpdateAntigravityCredits(&AICredits{Remaining: 500, At: now.UnixMilli()})

	// 首次补齐账号保留现有套餐、窗口和积分。
	if store.SyncAntigravityAccount("alice@gmail.com") {
		t.Fatal("initial account fill reported switch")
	}
	got := store.List(now)[0]
	if got.Account != "alice@gmail.com" || got.Plan != "Google AI Ultra" || len(got.Windows) != 1 || got.AICredits == nil || got.AICredits.Remaining != 500 {
		t.Fatalf("after initial fill = %+v", got)
	}

	// 大小写不敏感视为同一账号。
	if store.SyncAntigravityAccount("ALICE@gmail.com") {
		t.Fatal("case-only difference reported switch")
	}

	// 切换账号后清空旧账号的套餐、窗口与积分，避免新账号名配旧额度。
	if !store.SyncAntigravityAccount("bob@company.com") {
		t.Fatal("account switch not detected")
	}
	got = store.List(now)[0]
	if got.Account != "bob@company.com" || got.Plan != "" || len(got.Windows) != 0 || got.AICredits != nil || got.UpdatedAt != 0 {
		t.Fatalf("after switch = %+v", got)
	}

	// 旧账号晚到的积分写回被丢弃。
	store.UpdateAntigravityCreditsFor("alice@gmail.com", &AICredits{Remaining: 999, At: now.Add(time.Second).UnixMilli()})
	if got := store.List(now)[0]; got.AICredits != nil || got.Account != "bob@company.com" {
		t.Fatalf("stale credits polluted new account: %+v", got)
	}

	// 新账号写入读数后，merge 遇到不同账号不沿用旧账号数据，更旧读数也不能覆盖新账号。
	store.Update(Usage{
		Agent:     "antigravity",
		Account:   "bob@company.com",
		Plan:      "Google AI Pro",
		Windows:   []Window{{QuotaID: "gemini-weekly", Name: "Gemini Models", Percent: 4, Minutes: 10080}},
		UpdatedAt: now.Add(2 * time.Second).UnixMilli(),
	})
	store.UpdateAntigravityCreditsFor("bob@company.com", &AICredits{Remaining: 120, At: now.Add(2 * time.Second).UnixMilli()})
	// 更旧的账号 A 读数不得覆盖账号 B
	if store.Update(Usage{
		Agent:     "antigravity",
		Account:   "alice@gmail.com",
		Plan:      "Google AI Ultra",
		Windows:   []Window{{QuotaID: "gemini-weekly", Name: "Gemini Models", Percent: 90, Minutes: 10080}},
		UpdatedAt: now.UnixMilli(),
	}) {
		t.Fatal("older reading from previous account overwrote current account")
	}
	// 更新的账号 C 读数不继承账号 B 的 Plan 和 AICredits
	if !store.Update(Usage{
		Agent:     "antigravity",
		Account:   "carol@gmail.com",
		Windows:   []Window{{QuotaID: "gemini-weekly", Name: "Gemini Models", Percent: 1, Minutes: 10080}},
		UpdatedAt: now.Add(5 * time.Second).UnixMilli(),
	}) {
		t.Fatal("newer reading from new account was rejected")
	}
	got = store.List(now)[0]
	if got.Account != "carol@gmail.com" || got.Plan != "" || got.AICredits != nil || got.Windows[0].Percent != 1 {
		t.Fatalf("after merge switch = %+v", got)
	}
}

func TestAntigravityLogAccountAndErrorDetail(t *testing.T) {
	t.Run("extracts live account from agy log file", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "agy")
		script := `#!/bin/sh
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
  cat <<'LOG' >"$log"
I1209 15:25:40.894220 1 auth.go:180] ChainedAuth: authenticated via keyring (effective: keyring)
I1209 15:25:40.894269 1 server_oauth.go:251] applyAuthResult: email=keychain.user@gmail.com, authMethod=consumer, quotaProject=
I1209 15:25:40.894290 1 server_oauth.go:258] OAuth: authenticated successfully as keychain.user@gmail.com
LOG
fi
cat <<'JSON'
{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.85}]}]}}}
JSON
`
		if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		u, err := FetchAntigravity(t.Context(), exe, nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if u.Account != "keychain.user@gmail.com" {
			t.Fatalf("account = %q, want keychain.user@gmail.com", u.Account)
		}
	})

	t.Run("includes stderr and log diagnostics on exit failure", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "agy")
		script := `#!/bin/sh
echo "authentication expired: please re-login" >&2
exit 1
`
		if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := FetchAntigravity(t.Context(), exe, nil, time.Now())
		if err == nil {
			t.Fatal("expected error")
		}
		if got := err.Error(); got == "" || !containsAll(got, "exit status 1", "authentication expired: please re-login") {
			t.Fatalf("err = %q, want stderr detail included", got)
		}
	})

	t.Run("falls back to glog error line when stderr empty", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "agy")
		script := `#!/bin/sh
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
  echo "E1209 15:25:40.123456 1 errorreport.go:282] dial tcp: i/o timeout" >"$log"
fi
exit 1
`
		if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		_, _, err := FetchAntigravityCreditsAccount(t.Context(), exe, nil, time.Now())
		if err == nil {
			t.Fatal("expected error")
		}
		if got := err.Error(); !containsAll(got, "exit status 1", "dial tcp: i/o timeout") {
			t.Fatalf("err = %q, want glog error detail included", got)
		}
	})

	t.Run("redacts tokens and preserves log account when /usage fails", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "agy")
		script := `#!/bin/sh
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
  echo "I1209 15:25:40.894269 1 server_oauth.go:251] applyAuthResult: email=free.user@gmail.com, authMethod=consumer, quotaProject=" >"$log"
fi
echo "Authorization: Bearer secret_jwt_val ya29.a0AfB_secret refresh_token=1//0g_secret_tok&foo=bar" >&2
exit 1
`
		if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		_, acct, err := FetchAntigravityAccount(t.Context(), exe, nil, time.Now())
		if err == nil {
			t.Fatal("expected error")
		}
		if acct != "free.user@gmail.com" {
			t.Fatalf("log account = %q, want free.user@gmail.com", acct)
		}
		got := err.Error()
		for _, leaked := range []string{"secret_jwt_val", "ya29.a0AfB_secret", "1//0g_secret_tok"} {
			if containsAll(got, leaked) {
				t.Fatalf("sensitive token leaked in error: %q", got)
			}
		}
		if !containsAll(got, "Bearer [REDACTED]", "refresh_token=[REDACTED]") {
			t.Fatalf("redacted markers missing in %q", got)
		}
	})
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
