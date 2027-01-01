package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/host"
	"posse/internal/store"
)

type traceStubTerm struct {
	host.Terminal
	state host.AgentState
}

func (t traceStubTerm) Agent() host.AgentState { return t.state }

func TestClassifyTrace(t *testing.T) {
	old := traceSlack
	traceSlack = 0
	defer func() { traceSlack = old }()
	home := resolvePath(t.TempDir())
	mk := func(rel string) string {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write := func(rel string) string {
		p := filepath.Join(home, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ws := mk("Desktop/Works/proj")
	mk("Downloads")
	mk(".ssh")
	mk("Library/Caches/x")
	existing := write("Desktop/notes.md")
	time.Sleep(30 * time.Millisecond)
	sc := traceScope{home: home, inside: []string{ws}, since: time.Now()}
	time.Sleep(30 * time.Millisecond)
	apk := write("Downloads/ddt-apk/a/b.apk")
	sib := write("Desktop/Works/proj-wt/x.go")
	inWs := write("Desktop/Works/proj/out.log")
	cfg := write(".ssh/config.bak")
	cache := write("Library/Caches/x/y")
	os.WriteFile(existing, []byte("y"), 0o644)

	cases := []struct {
		path, want, kind string
	}{
		{apk, filepath.Join(home, "Downloads/ddt-apk"), "created"},
		{sib, filepath.Join(home, "Desktop/Works/proj-wt"), "created"},
		{existing, existing, "modified"},
		{cfg, cfg, "config"},
		{inWs, "", ""},
		{cache, "", ""},
		{filepath.Join(home, "Downloads/missing"), "", ""},
		{"/private/tmp", "", ""},
	}
	for _, c := range cases {
		got, kind, ok := classifyTrace(c.path, sc)
		if c.want == "" {
			if ok {
				t.Errorf("%s: recorded as %s %s", c.path, kind, got)
			}
			continue
		}
		if got != c.want || kind != c.kind {
			t.Errorf("%s: got %s %s, want %s %s", c.path, kind, got, c.kind, c.want)
		}
	}
}

func TestExpandHome(t *testing.T) {
	for in, want := range map[string]string{
		"~/a":        "/h/a",
		"$HOME/b":    "/h/b",
		"${HOME}/c":  "/h/c",
		"rel/x":      "/cwd/rel/x",
		"$OUT/x":     "",
		"/abs/*.png": "",
	} {
		if got := expandHome(in, "/h", "/cwd"); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestTraceGitIgnoresWorktreeRootAndRecordsExternalWorktree(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dailyHome := filepath.Join(home, ".posse")
	if err := os.MkdirAll(dailyHome, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dailyHome, "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	projDir := filepath.Join(home, "proj")
	managedWT := filepath.Join(home, "Posse", "worktrees", "proj", "feat-managed")
	agentWT := filepath.Join(projDir, ".claude", "worktrees", "wt-agent")
	for _, dir := range []string{projDir, managedWT, agentWT} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p := store.Project{ID: "p_trace", Name: "proj", Path: projDir, Kind: "git", CreatedAt: time.Now()}
	if err := st.AddProject(p); err != nil {
		t.Fatal(err)
	}
	w := store.Workspace{ID: "w_trace", ProjectID: p.ID, Name: "main", Path: projDir, Kind: "main", CreatedAt: time.Now()}
	if err := st.AddWorkspace(w); err != nil {
		t.Fatal(err)
	}

	s := &session{
		Terminal:    traceStubTerm{state: host.AgentState{SessionID: "s_trace"}},
		ID:          "t_trace",
		WorkspaceID: w.ID,
		Dir:         projDir,
		agent:       "claude",
	}
	d := &Daemon{
		cfg:   Config{Home: dailyHome},
		store: st,
		terms: map[string]*session{s.ID: s},
	}

	// Posse 受管根目录 ~/Posse/worktrees 下的 worktree 不记入外部痕迹
	d.traceGit(gitTraceRecord{Terminal: s.ID, Dir: projDir, Args: []string{"worktree", "add", managedWT, "-b", "feat-managed"}, Code: 0})
	// agent 在工作区内部自建的 .claude/worktrees 必须记入痕迹
	d.traceGit(gitTraceRecord{Terminal: s.ID, Dir: projDir, Args: []string{"worktree", "add", agentWT, "-b", "wt-agent"}, Code: 0})

	traces, err := st.Traces("", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(traces) != 1 || traces[0].Path != resolvePath(agentWT) || traces[0].Kind != "worktree" {
		t.Fatalf("traces = %+v, want only external agent worktree %s", traces, resolvePath(agentWT))
	}
}
