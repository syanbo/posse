package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/store"
)

func TestAgentModelsRPCCacheRefreshSingleflightAndCancel(t *testing.T) {
	binDir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "calls.log")
	fakeAgy := filepath.Join(binDir, "agy")
	script := `#!/bin/sh
echo "call" >> "` + counterFile + `"
if [ "$1" = "models" ]; then
  sleep 0.15
  printf 'Fetching available models...\n'
  printf 'gemini-4-neon-high\tGemini 4 Neon (High)\n'
  printf 'gemini-4-neon-low\tGemini 4 Neon (Low)\n'
  exit 0
fi
exit 1
`
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	d, _ := newTestDaemon(t)
	d.agents.mu.Lock()
	d.agents.installed = []string{"antigravity"}
	d.agents.path = binDir + ":" + os.Getenv("PATH")
	d.agents.mu.Unlock()

	// 1. 并发 singleflight 合并：两次并发调用只执行一次假 CLI
	var wg sync.WaitGroup
	results := make([]agent.ModelList, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = d.fetchAgentModels(context.Background(), "antigravity", false)
		}(i)
	}
	wg.Wait()
	for i, r := range results {
		if r.Error != "" || len(r.Models) != 1 || r.Models[0].ID != "gemini-4-neon" {
			t.Fatalf("result[%d] unexpected: %+v", i, r)
		}
	}
	rawCount, _ := os.ReadFile(counterFile)
	if calls := countLines(string(rawCount)); calls != 1 {
		t.Fatalf("expected 1 CLI call from concurrent singleflight, got %d", calls)
	}

	// 2. 缓存命中：再次调用不触发 CLI
	cached := d.fetchAgentModels(context.Background(), "antigravity", false)
	if len(cached.Models) != 1 {
		t.Fatalf("cached result unexpected: %+v", cached)
	}
	rawCount, _ = os.ReadFile(counterFile)
	if calls := countLines(string(rawCount)); calls != 1 {
		t.Fatalf("expected cache hit without CLI call, got %d calls", calls)
	}

	// 3. refresh=true 绕过缓存
	refreshed := d.fetchAgentModels(context.Background(), "antigravity", true)
	if len(refreshed.Models) != 1 {
		t.Fatalf("refreshed result unexpected: %+v", refreshed)
	}
	rawCount, _ = os.ReadFile(counterFile)
	if calls := countLines(string(rawCount)); calls != 2 {
		t.Fatalf("expected refresh to invoke CLI (2 total), got %d", calls)
	}

	// 4. ctx 取消时及时中断慢子进程
	slowScript := "#!/bin/sh\nsleep 30\n"
	if err := os.WriteFile(fakeAgy, []byte(slowScript), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	start := time.Now()
	res := d.fetchAgentModels(ctx, "antigravity", true)
	elapsed := time.Since(start)
	if res.Error == "" {
		t.Fatalf("expected error on cancelled ctx")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("ctx cancel took too long: %v", elapsed)
	}
}

func TestAgentModelsStaleWhileRevalidateAndDiskLastGood(t *testing.T) {
	binDir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "calls.log")
	fakeAgy := filepath.Join(binDir, "agy")
	writeFakeAgy := func(body string) {
		t.Helper()
		if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\necho call >> \""+counterFile+"\"\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFakeAgy(`printf 'gemini-4-neon-high\tGemini 4 Neon (High)\n'`)

	d, _ := newTestDaemon(t)
	d.agents.mu.Lock()
	d.agents.installed = []string{"antigravity"}
	d.agents.path = binDir + ":" + os.Getenv("PATH")
	d.agents.mu.Unlock()

	// 1. 首次冷启动同步拉取，并落盘 models.json
	first := d.fetchAgentModels(context.Background(), "antigravity", false)
	if first.Error != "" || len(first.Models) != 1 || first.Models[0].ID != "gemini-4-neon" {
		t.Fatalf("initial fetch unexpected: %+v", first)
	}

	// 2. 缓存过期后非强制拉取应立刻返回 lastGood（不阻塞等慢 CLI），同时后台静默刷新出新模型
	writeFakeAgy(`sleep 0.2
printf 'gemini-4-neon-high\tGemini 4 Neon (High)\n'
printf 'gemini-4-carbon-high\tGemini 4 Carbon (High)\n'`)
	d.models.mu.Lock()
	c := d.models.cache["antigravity"]
	c.expires = time.Now().Add(-time.Second)
	d.models.cache["antigravity"] = c
	d.models.mu.Unlock()

	start := time.Now()
	stale := d.fetchAgentModels(context.Background(), "antigravity", false)
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("stale-while-revalidate blocked for %v, want immediate return", elapsed)
	}
	if len(stale.Models) != 1 || stale.Models[0].ID != "gemini-4-neon" {
		t.Fatalf("stale response unexpected: %+v", stale)
	}
	// 等待后台刷新完成，再次查询应命中包含 2 个模型的新缓存
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur := d.fetchAgentModels(context.Background(), "antigravity", false)
		if len(cur.Models) == 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	fresh := d.fetchAgentModels(context.Background(), "antigravity", false)
	if len(fresh.Models) != 2 {
		t.Fatalf("background refresh did not update cache: %+v", fresh)
	}
	// saveLastGood 在释放内存锁后异步写盘，等待 models.json 落盘完成再模拟重启。
	diskSaved := false
	diskDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(diskDeadline) {
		raw, err := os.ReadFile(filepath.Join(d.cfg.Home, "models.json"))
		if err == nil && strings.Contains(string(raw), "gemini-4-carbon") {
			diskSaved = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !diskSaved {
		t.Fatal("models.json did not persist refreshed models in time")
	}

	// 3. 模拟 daemon 重启（新建 Daemon 指向同一 Home）：从 models.json 载入 lastGood，首次拉取立刻返回不阻塞
	d2 := &Daemon{cfg: Config{Home: d.cfg.Home}}
	t.Cleanup(d2.closeModels)
	d2.agents.installed = []string{"antigravity"}
	d2.agents.path = binDir + ":" + os.Getenv("PATH")
	writeFakeAgy(`sleep 0.25
printf 'gemini-4-neon-high\tGemini 4 Neon (High)\n'
printf 'gemini-4-carbon-high\tGemini 4 Carbon (High)\n'`)

	waitInflight := func(dm *Daemon, name string) {
		t.Helper()
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			dm.models.mu.Lock()
			busy := dm.models.inflight[name] != nil || dm.models.inflightRefresh[name] != nil
			dm.models.mu.Unlock()
			if !busy {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("inflight %s did not settle", name)
	}

	start = time.Now()
	fromDisk := d2.fetchAgentModels(context.Background(), "antigravity", false)
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("disk lastGood fetch blocked for %v, want immediate return", elapsed)
	}
	if fromDisk.Error != "" || len(fromDisk.Models) != 2 {
		t.Fatalf("disk lastGood unexpected: %+v", fromDisk)
	}
	waitInflight(d2, "antigravity")

	// 4. 真实后台刷新失败（exit 1）进入 30s 退避：非强制拉取仍返回 lastGood，且退避期内不再拉起 CLI
	writeFakeAgy(`echo "boom" >&2; exit 1`)
	d2.models.mu.Lock()
	c2 := d2.models.cache["antigravity"]
	c2.expires = time.Now().Add(-time.Second)
	d2.models.cache["antigravity"] = c2
	d2.models.mu.Unlock()

	if got := d2.fetchAgentModels(context.Background(), "antigravity", false); got.Error != "" || len(got.Models) != 2 {
		t.Fatalf("expected lastGood when triggering failing background refresh, got: %+v", got)
	}
	waitInflight(d2, "antigravity")
	rawBefore, _ := os.ReadFile(counterFile)
	callsBefore := countLines(string(rawBefore))
	fallback := d2.fetchAgentModels(context.Background(), "antigravity", false)
	if fallback.Error != "" || len(fallback.Models) != 2 {
		t.Fatalf("expected lastGood during real error backoff, got: %+v", fallback)
	}
	rawAfter, _ := os.ReadFile(counterFile)
	if callsAfter := countLines(string(rawAfter)); callsAfter != callsBefore {
		t.Fatalf("error backoff unexpectedly invoked CLI: %d -> %d", callsBefore, callsAfter)
	}

	// 5. cachedAgentModels 首次从磁盘懒加载 lastGood 并触发非阻塞后台刷新
	d3 := &Daemon{cfg: Config{Home: d.cfg.Home}}
	t.Cleanup(d3.closeModels)
	d3.agents.installed = []string{"antigravity"}
	d3.agents.path = binDir + ":" + os.Getenv("PATH")
	if got, ok := d3.cachedAgentModels("antigravity"); !ok || len(got.Models) != 2 {
		t.Fatalf("cachedAgentModels did not lazy-load models.json: ok=%v got=%+v", ok, got)
	}
	waitInflight(d3, "antigravity")

	// 6. Claude CLI 失败回退 static 不得覆盖已有 cli lastGood，退避期内仍返回真实 cli 目录
	d4 := &Daemon{cfg: Config{Home: t.TempDir()}}
	t.Cleanup(d4.closeModels)
	fakeClaude := filepath.Join(binDir, "claude")
	if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d4.agents.installed = []string{"claude"}
	d4.agents.path = binDir + ":" + os.Getenv("PATH")
	cliGood := agent.ModelList{
		Agent:  "claude",
		Source: "cli",
		Models: []agent.ModelOption{{ID: "claude-opus-5-5", Label: "Opus 5.5", SupportsFast: true}},
	}
	d4.models.mu.Lock()
	d4.models.loaded = true
	d4.models.lastGood = map[string]agent.ModelList{"claude": cliGood}
	d4.models.mu.Unlock()
	if got := d4.fetchAgentModels(context.Background(), "claude", false); got.Source != "cli" || len(got.Models) != 1 {
		t.Fatalf("expected existing cli lastGood on stale fetch, got: %+v", got)
	}
	waitInflight(d4, "claude")
	if got := d4.fetchAgentModels(context.Background(), "claude", false); got.Source != "cli" || len(got.Models) != 1 || got.Models[0].ID != "claude-opus-5-5" {
		t.Fatalf("static fallback polluted claude lastGood: %+v", got)
	}
	if got, ok := d4.cachedAgentModels("claude"); !ok || got.Source != "cli" {
		t.Fatalf("cachedAgentModels returned static over cli lastGood: ok=%v got=%+v", ok, got)
	}
}

func countLines(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			n++
		}
	}
	return n
}

func TestLarkModelValidationReconcileAndSwitchAgent(t *testing.T) {
	d, w := newTestDaemon(t)

	// 1. larkBotSave 拒绝 antigravity 模型后缀与 effort 冲突
	badPayload, _ := json.Marshal(map[string]any{
		"bot": lark.BotConfig{
			Profile: "p1",
			Agent:   "antigravity",
			Model:   "gemini-4-neon-high",
			Effort:  "low",
		},
	})
	if _, err := d.larkBotSave(context.Background(), badPayload); err == nil {
		t.Fatalf("expected larkBotSave to reject antigravity model/effort conflict")
	}

	// 2. 正常保存机器人后，测试 SwitchAgent 跨 Agent 时清空旧模型与思考深度
	okPayload, _ := json.Marshal(map[string]any{
		"bot": lark.BotConfig{
			ID:      "lbot_m1",
			Name:    "Bot",
			Profile: "p1",
			Agent:   "claude",
			Model:   "opus",
			Effort:  "high",
		},
	})
	if _, err := d.larkBotSave(context.Background(), okPayload); err != nil {
		t.Fatalf("larkBotSave: %v", err)
	}

	host := larkHost{d: d}
	b, err := host.EnsureDiscussion(lark.BotConfig{
		ID:          "lbot_m1",
		Name:        "Bot",
		Agent:       "claude",
		Model:       "opus",
		Effort:      "high",
		WorkspaceID: w.ID,
	}, "oc_switch", "group", "Demo", true)
	if err != nil {
		t.Fatalf("EnsureDiscussion: %v", err)
	}
	d.agents.mu.Lock()
	d.agents.installed = []string{"claude", "codex"}
	d.agents.mu.Unlock()
	if _, err := host.SwitchAgent(b, "codex", ""); err != nil {
		t.Fatalf("SwitchAgent: %v", err)
	}
	m, err := d.store.Member(b.MemberID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Agent != "codex" || m.Model != "" || m.Effort != "" {
		t.Fatalf("SwitchAgent across agents must clear old model/effort, got: %+v", m)
	}

	// 3. 群分身把 model 从 nil 改成显式 ""（恢复 Agent 默认）：留在原群聊里就地更新接待成员，不退役绑定
	empty := ""
	chatPayload, _ := json.Marshal(map[string]any{
		"botId": "lbot_m1",
		"chat": lark.ChatOverride{
			ChatID: "oc_switch",
			Model:  &empty,
		},
	})
	if _, err := d.larkBotChatSave(context.Background(), chatPayload); err != nil {
		t.Fatalf("larkBotChatSave: %v", err)
	}
	nb, err := d.store.ActiveLarkBinding("lbot_m1", "oc_switch")
	if err != nil || nb.DiscussionKey != b.DiscussionKey {
		t.Fatalf("expected binding kept in the same group chat after model override change, got %+v err=%v", nb, err)
	}
	if nm, _ := d.store.Member(nb.MemberID); nm.Model != "" {
		t.Fatalf("expected member model reset to agent default, got %+v", nm)
	}

	// 4. B1 回归：已缓存目录知晓 gemini-4-carbon 不支持 xhigh 时，群分身继承父级 xhigh 必须被拒绝
	d.models.mu.Lock()
	if d.models.cache == nil {
		d.models.cache = map[string]cachedModelList{}
	}
	d.models.cache["antigravity"] = cachedModelList{
		list: agent.ModelList{
			Agent: "antigravity",
			Models: []agent.ModelOption{
				{ID: "gemini-4-neon", Label: "Gemini 4 Neon", Efforts: []string{"low", "medium", "high", "xhigh"}},
				{ID: "gemini-4-carbon", Label: "Gemini 4 Carbon", Efforts: []string{"low", "medium", "high"}},
			},
		},
		expires: time.Now().Add(time.Minute),
	}
	d.models.mu.Unlock()
	agyBotPayload, _ := json.Marshal(map[string]any{
		"bot": lark.BotConfig{
			ID:      "lbot_agy",
			Name:    "AgyBot",
			Profile: "p1",
			Agent:   "antigravity",
			Model:   "gemini-4-neon",
			Effort:  "xhigh",
		},
	})
	if _, err := d.larkBotSave(context.Background(), agyBotPayload); err != nil {
		t.Fatalf("larkBotSave agy: %v", err)
	}
	carbon := "gemini-4-carbon"
	badChatPayload, _ := json.Marshal(map[string]any{
		"botId": "lbot_agy",
		"chat": lark.ChatOverride{
			ChatID: "oc_carbon",
			Agent:  "antigravity",
			Model:  &carbon,
			Effort: nil, // 继承父级 xhigh -> 与 carbon 冲突
		},
	})
	if _, err := d.larkBotChatSave(context.Background(), badChatPayload); err == nil {
		t.Fatalf("expected larkBotChatSave to reject inherited xhigh on gemini-4-carbon")
	}

	// 5. 同 Agent 的 SwitchAgent 传新模型时必须清空旧档位
	b2, err := host.EnsureDiscussion(lark.BotConfig{
		ID:          "lbot_agy",
		Name:        "AgyBot",
		Agent:       "antigravity",
		Model:       "gemini-4-neon",
		Effort:      "xhigh",
		WorkspaceID: w.ID,
	}, "oc_same_ag", "group", "SameAg", true)
	if err != nil {
		t.Fatalf("EnsureDiscussion same agent: %v", err)
	}
	d.agents.mu.Lock()
	d.agents.installed = []string{"antigravity", "claude", "codex"}
	d.agents.mu.Unlock()
	if _, err := host.SwitchAgent(b2, "antigravity", "gpt-oss-120b"); err != nil {
		t.Fatalf("SwitchAgent same agent new model: %v", err)
	}
	m2, err := d.store.Member(b2.MemberID)
	if err != nil {
		t.Fatal(err)
	}
	if m2.Model != "gpt-oss-120b" || m2.Effort != "" {
		t.Fatalf("SwitchAgent same agent with new model must clear old effort, got: %+v", m2)
	}
}

func TestClaudeModelsCLIProbeEnterpriseRetryAndFallback(t *testing.T) {
	binDir := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "claude.args")
	fakeClaude := filepath.Join(binDir, "claude")
	// 首次带 --strict-mcp-config 时模拟企业策略拒绝，第二次去掉后返回 control_response
	script := `#!/bin/sh
echo "$@" >> "` + logFile + `"
for arg in "$@"; do
  if [ "$arg" = "--strict-mcp-config" ]; then
    echo "You cannot use --strict-mcp-config when an enterprise MCP config is present" >&2
    exit 1
  fi
done
cat >/dev/null
printf '{"type":"control_response","response":{"subtype":"success","request_id":"posse-models","response":{"models":[{"value":"default","resolvedModel":"claude-opus-5-5"},{"value":"opus","resolvedModel":"claude-opus-5-5","displayName":"Opus","description":"Opus 5.5 · Best","supportsEffort":true,"supportedEffortLevels":["low","high"],"supportsFastMode":true}]}}}\n'
`
	if err := os.WriteFile(fakeClaude, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	d, _ := newTestDaemon(t)
	d.agents.mu.Lock()
	d.agents.installed = []string{"claude"}
	d.agents.path = binDir + ":" + os.Getenv("PATH")
	d.agents.mu.Unlock()

	res := d.fetchAgentModels(context.Background(), "claude", true)
	if res.Error != "" || res.Source != "cli" || len(res.Models) != 1 || res.Models[0].ID != "claude-opus-5-5" || !res.Models[0].SupportsFast {
		t.Fatalf("expected enterprise retry to succeed: %+v", res)
	}
	rawLog, _ := os.ReadFile(logFile)
	if countLines(string(rawLog)) != 2 {
		t.Fatalf("expected 2 invocations (strict then fallback), got:\n%s", string(rawLog))
	}

	// CLI 彻底失败时应回退静态列表而非阻断界面
	if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fb := d.fetchAgentModels(context.Background(), "claude", true)
	if fb.Error != "" || fb.Source != "static" || len(fb.Models) < 4 {
		t.Fatalf("expected static fallback when CLI fails: %+v", fb)
	}

	// 内部探测超时（DeadlineExceeded）应回退静态列表而非返回空目录
	if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\nsleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	timeoutCtx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	timedOut := d.queryClaudeModels(timeoutCtx, d.agentDataHome())
	if timedOut.Error != "" || timedOut.Source != "static" || len(timedOut.Models) < 4 {
		t.Fatalf("expected static fallback on probe timeout: %+v", timedOut)
	}
}

func TestLaunchRejectsInvalidFastBeforeCreatingWorkspaceOrTask(t *testing.T) {
	d, w := newTestDaemon(t)
	d.agents.mu.Lock()
	d.agents.installed = []string{"claude", "grok"}
	d.agents.mu.Unlock()
	d.models.mu.Lock()
	if d.models.cache == nil {
		d.models.cache = map[string]cachedModelList{}
	}
	d.models.cache["claude"] = cachedModelList{
		list: agent.ModelList{
			Agent:        "claude",
			DefaultModel: "claude-sonnet-5-5",
			Models: []agent.ModelOption{
				{ID: "claude-sonnet-5-5", Label: "Sonnet 5.5", Default: true, SupportsFast: false},
			},
		},
		expires: time.Now().Add(time.Minute),
	}
	d.models.mu.Unlock()

	fastOn := true
	// 1. 已知不支持 fast 的显式模型与默认模型均在启动前被拒
	if err := d.validateLaunchConfig("claude", agent.Model{Name: "claude-sonnet-5-5", Fast: &fastOn}, ""); err == nil {
		t.Fatal("expected explicit non-fast model to be rejected")
	}
	if err := d.validateLaunchConfig("claude", agent.Model{Fast: &fastOn}, ""); err == nil {
		t.Fatal("expected default non-fast model to be rejected")
	}
	// 2. workspace.create 传入无效 fast 不得残留工作区记录
	rawWS, _ := json.Marshal(map[string]any{"project": w.ProjectID, "name": "bad-fast-ws", "mode": "folder", "agent": "grok", "fast": true})
	if _, err := d.workspaceCreate(context.Background(), rawWS); err == nil {
		t.Fatal("expected workspaceCreate to reject grok fast=true")
	}
	wsList, err := d.store.Workspaces(w.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range wsList {
		if item.Name == "bad-fast-ws" {
			t.Fatalf("failed workspaceCreate left dangling workspace: %+v", item)
		}
	}
	// 3. task.start 传入无效 fast 不得残留任务记录
	rawTask, _ := json.Marshal(map[string]any{"workspace": w.ID, "agent": "grok", "fast": true, "spec": "do it"})
	if _, err := d.taskStart(context.Background(), rawTask); err == nil {
		t.Fatal("expected taskStart to reject grok fast=true without a model")
	}
	tasks, err := d.store.Tasks(store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 0 {
		t.Fatalf("failed taskStart left dangling tasks: %+v", tasks)
	}
}

func TestStoreTaskFastRoundTrip(t *testing.T) {
	d, w := newTestDaemon(t)
	fastTrue, fastFalse := true, false
	for _, tc := range []struct {
		id   string
		fast *bool
	}{
		{"k_nil", nil},
		{"k_on", &fastTrue},
		{"k_off", &fastFalse},
	} {
		if err := d.store.AddTask(store.Task{
			ID: tc.id, Title: tc.id, Spec: "spec", WorkspaceID: w.ID, Worker: "t_1",
			Agent: "codex", Model: "gpt-6.2-sol", Effort: "high", Fast: tc.fast,
			Status: store.TaskRunning, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		got, err := d.store.Task(tc.id)
		if err != nil {
			t.Fatal(err)
		}
		if (tc.fast == nil) != (got.Fast == nil) || (tc.fast != nil && *tc.fast != *got.Fast) {
			t.Fatalf("%s: fast mismatch got=%v want=%v", tc.id, got.Fast, tc.fast)
		}
	}
}

func TestLoadLastGoodSkipsLegacyCursorAndFlatGrokCLI(t *testing.T) {
	d, _ := newTestDaemon(t)
	grokHome := t.TempDir()
	t.Setenv("GROK_HOME", grokHome)
	cacheDir := filepath.Join(grokHome, "agent-host")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cacheJSON := `{
		"models": {
			"grok-4.7": {
				"name": "grok-4.7",
				"clientDisplayName": "Grok 4.7",
				"parameterDefinitions": [
					{"id": "reasoning_effort", "parameterType": {"enumParameter": {"values": [{"value": "low"}, {"value": "high"}]}}},
					{"id": "fast", "parameterType": {"booleanParameter": {"values": [{"value": "true"}]}}}
				]
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(cacheDir, "models_cache.json"), []byte(cacheJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	// 写入升级前残留的 cursor 与扁平 grok (source=cli) 缓存。
	stale := map[string]agent.ModelList{
		"cursor": {Agent: "cursor", Source: "cli", Models: []agent.ModelOption{{ID: "old-cursor"}}},
		"grok":   {Agent: "grok", Source: "cli", Models: []agent.ModelOption{{ID: "old-flat"}}},
	}
	raw, _ := json.Marshal(stale)
	if err := os.WriteFile(filepath.Join(d.cfg.Home, "models.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	d.agents.mu.Lock()
	d.agents.installed = []string{"grok"}
	d.agents.mu.Unlock()

	got := d.fetchAgentModels(context.Background(), "grok", false)
	if got.Source != "cache" || len(got.Models) != 1 || got.Models[0].ID != "grok-4.7" || !got.Models[0].SupportsFast {
		t.Fatalf("expected cold-start grok fetch to read models_cache.json instead of stale cli cache, got: %+v", got)
	}
}
