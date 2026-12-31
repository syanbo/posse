package history

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadSessionLiveMeta(t *testing.T) {
	dir := t.TempDir()

	t.Run("claude", func(t *testing.T) {
		p := filepath.Join(dir, "claude.jsonl")
		content := "" +
			`{"type":"user","permissionMode":"default","message":{"role":"user","content":"hi"}}` + "\n" +
			`{"type":"assistant","effort":"medium","message":{"role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}]}}` + "\n" +
			`{"type":"user","permissionMode":"plan","message":{"role":"user","content":"plan it"}}` + "\n" +
			`{"type":"assistant","isSidechain":true,"effort":"low","message":{"role":"assistant","model":"claude-haiku-4-5","content":[{"type":"text","text":"sub"}]}}` + "\n" +
			`{"type":"assistant","effort":"high","message":{"role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"done"}]}}` + "\n" +
			`{"type":"assistant","message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"err"}]}}` + "\n"
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ReadSessionLiveMeta("claude", p)
		if got.Model != "claude-opus-4-6" || got.Effort != "high" || got.PermissionMode != "plan" {
			t.Fatalf("claude live meta = %+v", got)
		}
	})

	t.Run("codex", func(t *testing.T) {
		p := filepath.Join(dir, "codex.jsonl")
		content := "" +
			`{"type":"turn_context","payload":{"model":"gpt-5.3","effort":"medium"}}` + "\n" +
			`{"type":"turn_context","payload":{"model":"gpt-5.4","collaboration_mode":{"settings":{"reasoning_effort":"xhigh"}}}}` + "\n"
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ReadSessionLiveMeta("codex", p)
		if got.Model != "gpt-5.4" || got.Effort != "xhigh" {
			t.Fatalf("codex live meta = %+v", got)
		}
	})

	t.Run("grok", func(t *testing.T) {
		gdir := filepath.Join(dir, "grok-s1")
		if err := os.MkdirAll(gdir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(gdir, "transcript.jsonl")
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gdir, "grok-session-effort"), []byte("grok-4.7\nxhigh\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ReadSessionLiveMeta("grok", p)
		if got.Model != "grok-4.7" || got.Effort != "xhigh" {
			t.Fatalf("grok live meta = %+v", got)
		}
	})

	t.Run("grok_host_native_layout", func(t *testing.T) {
		sid := "5ab87a0f-a693-4ccf-8da3-970400ba0af6"
		trDir := filepath.Join(dir, ".grok", "agent-host", "projects", "repo", "agent-transcripts", sid)
		metaDir := filepath.Join(dir, ".grok", "agent-host", "sessions", sid)
		if err := os.MkdirAll(trDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(metaDir, 0o700); err != nil {
			t.Fatal(err)
		}
		trPath := filepath.Join(trDir, sid+".jsonl")
		if err := os.WriteFile(trPath, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(metaDir, "grok-session-model"), []byte("grok-4.7\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(metaDir, "grok-session-effort"), []byte("grok-4.7\nhigh\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ReadSessionLiveMeta("grok", trPath)
		if got.Model != "grok-4.7" || got.Effort != "high" {
			t.Fatalf("grok host-native live meta = %+v", got)
		}
	})

	t.Run("antigravity", func(t *testing.T) {
		p := filepath.Join(dir, "agy.jsonl")
		content := "" +
			`{"type":"USER_INPUT","content":"hi"}` + "\n" +
			`{"type":"PLANNER_RESPONSE","model":"gemini-4-neon-xhigh","input_tokens":3583,"cache_read_tokens":134096}` + "\n"
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ReadSessionLiveMeta("antigravity", p)
		if got.Model != "gemini-4-neon" || got.Effort != "xhigh" {
			t.Fatalf("antigravity live meta = %+v", got)
		}
	})
}

func TestReadContextBreakdown(t *testing.T) {
	dir := t.TempDir()

	t.Run("codex_no_double_count", func(t *testing.T) {
		p := filepath.Join(dir, "codex-bd.jsonl")
		line := `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":163594,"cached_input_tokens":162967,"cache_write_input_tokens":0,"output_tokens":114,"reasoning_output_tokens":6,"total_tokens":163708},"model_context_window":258400}}}` + "\n"
		if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		bd, ok := ReadContextBreakdown("codex", p, "")
		if !ok || !bd.HasSplit() {
			t.Fatalf("codex breakdown = %+v, ok=%v", bd, ok)
		}
		if bd.Used != 163708 || bd.Window != 258400 || bd.CachedInput != 162967 || bd.NewInput != 627 || bd.Output != 108 || bd.Reasoning != 6 {
			t.Fatalf("codex breakdown fields = %+v", bd)
		}
	})

	t.Run("antigravity_split", func(t *testing.T) {
		p := filepath.Join(dir, "agy-bd.jsonl")
		line := `{"type":"PLANNER_RESPONSE","model":"gemini-4-neon-xhigh","input_tokens":3583,"cache_read_tokens":134096,"output_tokens":908}` + "\n"
		if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		bd, ok := ReadContextBreakdown("antigravity", p, "")
		if !ok || !bd.HasSplit() {
			t.Fatalf("agy breakdown = %+v, ok=%v", bd, ok)
		}
		if bd.Used != 137679 || bd.CachedInput != 134096 || bd.NewInput != 3583 || bd.Output != 0 {
			t.Fatalf("agy breakdown fields = %+v", bd)
		}
	})
}
