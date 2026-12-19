package agent

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOpenCodeLaunchAndResume(t *testing.T) {
	home := t.TempDir()
	l := Launcher{Exe: "/usr/local/bin/posse", Home: home}

	if err := l.ValidateLaunch("opencode", Model{Name: "google/gemini-2.5-pro", Effort: "high"}, ""); err != nil {
		t.Fatalf("ValidateLaunch valid: %v", err)
	}
	fastOn := true
	if err := l.ValidateLaunch("opencode", Model{Name: "google/gemini-2.5-pro", Fast: &fastOn}, ""); err == nil {
		t.Fatal("ValidateLaunch expected error for fast mode")
	}
	if err := l.ValidateLaunch("opencode", Model{Effort: "high"}, ""); err == nil {
		t.Fatal("ValidateLaunch expected error for effort without model")
	}

	got, err := l.Launch("opencode", Model{
		Name:       "google/gemini-2.5-pro",
		Effort:     "high",
		Permission: PermissionSkip,
		RoleBrief:  "You are a reviewer.",
	}, "check repo")
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if !strings.HasPrefix(got.SessionID, "ses_") {
		t.Fatalf("SessionID = %q, want ses_ prefix", got.SessionID)
	}
	if !strings.Contains(got.Command, "OPENCODE_CONFIG_CONTENT=") {
		t.Fatalf("Command missing OPENCODE_CONFIG_CONTENT: %s", got.Command)
	}
	if !strings.Contains(got.Command, "opencode --standalone --session '"+got.SessionID+"'") {
		t.Fatalf("Command missing standalone/session: %s", got.Command)
	}
	if !strings.Contains(got.Command, "--auto") || !strings.Contains(got.Command, "--prompt 'check repo'") {
		t.Fatalf("Command missing --auto or --prompt: %s", got.Command)
	}
	if !strings.Contains(got.Command, `"model":"google/gemini-2.5-pro#high"`) {
		t.Fatalf("Command missing model#variant in OPENCODE_CONFIG_CONTENT: %s", got.Command)
	}
	if _, err := os.Stat(filepath.Join(OpenCodeHookDir(home), "package.json")); err != nil {
		t.Fatalf("missing hook package.json: %v", err)
	}
	idxBytes, err := os.ReadFile(filepath.Join(OpenCodeHookDir(home), "index.js"))
	if err != nil {
		t.Fatalf("missing hook index.js: %v", err)
	}
	idxSrc := string(idxBytes)
	for _, want := range []string{`{ sessionID: cur }`, `sendHook("SessionStart", {})`, `hasPendingBlocker`, `clearRootBlockers`, `__posseOpencodeStarted`} {
		if !strings.Contains(idxSrc, want) {
			t.Fatalf("opencode hook index.js missing %q", want)
		}
	}

	res, err := l.ResumeWithModel("opencode", got.SessionID, "/tmp/work", Model{Name: "opencode/big-pickle", Permission: PermissionAsk})
	if err != nil {
		t.Fatalf("ResumeWithModel: %v", err)
	}
	if !strings.HasPrefix(res.Command, "cd '/tmp/work' && OPENCODE_CONFIG_CONTENT=") {
		t.Fatalf("Resume command = %s", res.Command)
	}
	if strings.Contains(res.Command, "--auto") {
		t.Fatalf("Resume ask mode should not pass --auto: %s", res.Command)
	}
}

func TestOpenCodeManualArgsAndEnv(t *testing.T) {
	home := t.TempDir()
	if err := SetPermissionMode(home, PermissionSkip); err != nil {
		t.Fatal(err)
	}
	l := Launcher{Exe: "/usr/local/bin/posse", Home: home}

	// 顶层 -p 是 --prompt（交互式初始提问），不能放行 passthrough
	args, err := l.ManualArgs("opencode", []string{"-p", "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "--standalone") || !slices.Contains(args, "--auto") {
		t.Fatalf("ManualArgs(-p) = %v, want --standalone and --auto", args)
	}
	// 非交互子命令 run / models / mini 原样放行
	if got, err := l.ManualArgs("opencode", []string{"run", "hi"}); err != nil || !slices.Equal(got, []string{"run", "hi"}) {
		t.Fatalf("ManualArgs(run) = %v, %v", got, err)
	}
	if got, err := l.ManualArgs("opencode", []string{"mini"}); err != nil || !slices.Equal(got, []string{"mini"}) {
		t.Fatalf("ManualArgs(mini) = %v, %v", got, err)
	}
	if env, err := l.ManualEnv("opencode", []string{"run", "hi"}, nil); err != nil || len(env) != 0 {
		t.Fatalf("ManualEnv(run) = %v, %v", env, err)
	}
	// 显式 --server 时不补 --standalone 也不注入 OPENCODE_CONFIG_CONTENT
	if got, err := l.ManualArgs("opencode", []string{"--server", "http://127.0.0.1:49374"}); err != nil || slices.Contains(got, "--standalone") {
		t.Fatalf("ManualArgs(--server) = %v, %v", got, err)
	}
	if env, err := l.ManualEnv("opencode", []string{"--server", "http://127.0.0.1:49374"}, nil); err != nil || len(env) != 0 {
		t.Fatalf("ManualEnv(--server) = %v, %v", env, err)
	}
	// 合并用户已有的 OPENCODE_CONFIG_CONTENT
	env, err := l.ManualEnv("opencode", []string{"."}, []string{`OPENCODE_CONFIG_CONTENT={"theme":"dark","plugins":["my-plugin"]}`})
	if err != nil || len(env) != 1 {
		t.Fatalf("ManualEnv = %v, %v", env, err)
	}
	raw := strings.TrimPrefix(env[0], "OPENCODE_CONFIG_CONTENT=")
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("invalid merged json: %v (%s)", err, raw)
	}
	if doc["theme"] != "dark" {
		t.Fatalf("lost user theme: %+v", doc)
	}
	plugins, _ := doc["plugins"].([]any)
	if len(plugins) != 2 || plugins[0] != "my-plugin" {
		t.Fatalf("plugins = %+v", plugins)
	}
}

func TestOpenCodeProcessAndHooks(t *testing.T) {
	if got := fromProcess("/opt/homebrew/bin/opencode", []string{"opencode", "--standalone"}); got != "opencode" {
		t.Fatalf("fromProcess = %q", got)
	}
	if got := SessionFromArgs("opencode", []string{"opencode", "--standalone", "-s", "ses_abc123456"}); got != "ses_abc123456" {
		t.Fatalf("SessionFromArgs = %q", got)
	}
	if got := SessionFromArgs("opencode", []string{"opencode", "--session=not-valid"}); got != "" {
		t.Fatalf("SessionFromArgs invalid = %q", got)
	}

	st, ok := MapEvent("opencode", "SessionBusy", json.RawMessage(`{"session_id":"ses_abc123456"}`))
	if !ok || st.Status != StatusWorking || st.SessionID != "ses_abc123456" {
		t.Fatalf("SessionBusy = %+v, %v", st, ok)
	}
	st, ok = MapEvent("opencode", "PermissionRequest", json.RawMessage(`{"session_id":"ses_abc123456","tool_name":"shell","tool_input":{"command":"rm -rf tmp"}}`))
	if !ok || st.Status != StatusWaiting || st.ToolName != "shell" || st.ToolInput != "rm -rf tmp" {
		t.Fatalf("PermissionRequest = %+v, %v", st, ok)
	}
	st, ok = MapEvent("opencode", "PreToolUse", json.RawMessage(`{"session_id":"ses_abc123456","tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"Pick one"}]}}`))
	if !ok || st.Status != StatusWaiting || !strings.Contains(st.Prompt, "Pick one") {
		t.Fatalf("AskUserQuestion = %+v, %v", st, ok)
	}
	st, ok = MapEvent("opencode", "Stop", json.RawMessage(`{"session_id":"ses_abc123456","last_assistant_message":"Done!"}`))
	if !ok || st.Status != StatusIdle || st.Message != "Done!" {
		t.Fatalf("Stop = %+v, %v", st, ok)
	}
}

func TestOpenCodeModelsAndCatalog(t *testing.T) {
	parsed := ParseOpenCodeModels("opencode/big-pickle\ngoogle/gemini-2.5-pro\ninvalid line\n")
	if len(parsed) != 2 || parsed[0].ID != "opencode/big-pickle" || parsed[1].ID != "google/gemini-2.5-pro" {
		t.Fatalf("ParseOpenCodeModels = %+v", parsed)
	}

	payload := `[{"info":{"id":"google"},"models":[{"id":"gemini-2.5-pro","providerID":"google","name":"Gemini 2.5 Pro","variants":[{"id":"high"},{"id":"low"}],"limit":{"context":1048576}}]}]`
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(payload))
	_ = zw.Close()
	kvVal, _ := json.Marshal(map[string]any{"base": base64.StdEncoding.EncodeToString(gz.Bytes())})
	cat := ParseOpenCodeCatalogKV(kvVal)
	meta, ok := cat["google/gemini-2.5-pro"]
	if !ok || meta.Name != "Gemini 2.5 Pro" || meta.ContextLimit != 1048576 || !slices.Equal(meta.Variants, []string{"low", "high"}) {
		t.Fatalf("ParseOpenCodeCatalogKV = %+v, %v", meta, ok)
	}

	cfgDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cfgDir, "opencode.jsonc"), []byte("{\n  // default model\n  \"model\": \"google/gemini-2.5-pro#high\",\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	list := EnrichOpenCodeModels(parsed, cat, cfgDir, "cli")
	if list.DefaultModel != "google/gemini-2.5-pro" || list.DefaultEffort != "high" {
		t.Fatalf("DefaultModel/Effort = %q / %q", list.DefaultModel, list.DefaultEffort)
	}
	if list.Models[1].Label != "Gemini 2.5 Pro (google)" || !list.Models[1].Default || !slices.Equal(list.Models[1].Efforts, []string{"low", "high"}) {
		t.Fatalf("Enriched model = %+v", list.Models[1])
	}

	// 订阅型 provider（如 google-ai-plan/*）与裸 modelID 均应回退匹配 catalog 元信息
	planList := EnrichOpenCodeModels([]ModelOption{{ID: "google-ai-plan/gemini-2.5-pro", Label: "google-ai-plan/gemini-2.5-pro"}}, cat, "", "cli")
	if len(planList.Models) != 1 || planList.Models[0].Label != "Gemini 2.5 Pro (google-ai-plan)" || !slices.Equal(planList.Models[0].Efforts, []string{"low", "high"}) {
		t.Fatalf("plan fallback model = %+v", planList.Models)
	}
	if bare, ok := LookupOpenCodeCatalogMeta(cat, "gemini-2.5-pro"); !ok || bare.ContextLimit != 1048576 {
		t.Fatalf("bare model lookup = %+v, %v", bare, ok)
	}
}
