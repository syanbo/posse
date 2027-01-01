package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetryParams(t *testing.T) {
	old := taskInfo{ID: "k_1", Title: "fix login", Spec: "do it", Agent: "codex", WorkspaceID: "w_1", Status: "failed"}
	p, err := retryParams(old, "", "", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if p["agent"] != "codex" || p["spec"] != "do it" || p["workspace"] != "w_1" || p["title"] != "fix login (retry)" {
		t.Fatalf("params %v", p)
	}
	// 再重试一次不会叠加后缀
	old.Title = "fix login (retry)"
	if p, _ := retryParams(old, "", "", nil, "", ""); p["title"] != "fix login (retry)" {
		t.Fatalf("title %v", p["title"])
	}
	// 可以换一份说明
	f := filepath.Join(t.TempDir(), "spec.md")
	os.WriteFile(f, []byte("new spec"), 0o644)
	if p, _ := retryParams(old, "", "", nil, "", f); p["spec"] != "new spec" {
		t.Fatalf("spec %v", p["spec"])
	}
	// 沿用原来的模型、思考深度与快速模式，也可以只换其中一项
	fastTrue := true
	fastFalse := false
	old.Model, old.Effort, old.Fast = "gpt-5.5", "high", &fastTrue
	if p, _ := retryParams(old, "", "", nil, "", ""); p["model"] != "gpt-5.5" || p["effort"] != "high" || p["fast"] != true {
		t.Fatalf("model %v effort %v fast %v", p["model"], p["effort"], p["fast"])
	}
	if p, _ := retryParams(old, "", "xhigh", &fastFalse, "", ""); p["model"] != "gpt-5.5" || p["effort"] != "xhigh" || p["fast"] != false {
		t.Fatalf("model %v effort %v fast %v", p["model"], p["effort"], p["fast"])
	}
	if got := agentLabel(old); got != "codex:gpt-5.5/high+fast" {
		t.Fatalf("agentLabel = %q", got)
	}
	for _, status := range []string{"running", "done"} {
		old.Status = status
		if _, err := retryParams(old, "", "", nil, "", ""); err == nil || !strings.Contains(err.Error(), "can be retried") {
			t.Errorf("%s task retried: %v", status, err)
		}
	}
	old.Status, old.Agent = "exited", ""
	if _, err := retryParams(old, "", "", nil, "", ""); err == nil {
		t.Error("command task retried")
	}
	if _, err := parseFastFlag(true, true); err == nil {
		t.Error("expected error when both --fast and --no-fast are set")
	}
}

// 正文是协调方当场要读的，保持短；命令表里有的子命令正文都要提到
func TestTaskGuide(t *testing.T) {
	if n := strings.Count(taskGuide, "\n"); n > 80 {
		t.Fatalf("guide is %d lines", n)
	}
	for _, sub := range []string{"start", "wait", "inbox", "reply", "send", "retry", "close", "list", "show"} {
		if !strings.Contains(taskGuide, "posse task "+sub) {
			t.Errorf("guide does not mention posse task %s", sub)
		}
	}
}

func TestCmdTaskStartDispatchBlocksSpecFilePath(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "id_rsa")
	if err := os.WriteFile(secret, []byte("PRIVATE KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := &env{out: &strings.Builder{}, errOut: &strings.Builder{}}
	for _, args := range [][]string{
		{"--dispatch", "--bot", "review", "--spec-file", secret},
		{"--dispatch", "--bot", "review", "--spec-file=" + secret},
		{"--dispatch", "--bot", "review", "-spec-file", secret},
	} {
		err := cmdTaskStart(e, args)
		if err == nil || !strings.Contains(err.Error(), "--spec-file") {
			t.Fatalf("cmdTaskStart(%v) err = %v, want --spec-file rejection", args, err)
		}
	}
}
