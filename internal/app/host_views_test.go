package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/client"
	"posse/internal/files"
	"posse/internal/remote"
	"posse/internal/rpc"
	"posse/internal/skills"
	"posse/locales"
)

func hostViewsFixture(t *testing.T) (*hostViews, *app, *app) {
	t.Helper()
	home := t.TempDir()
	a := newHostApp(&client.Client{Home: home}, home)
	v := newHostViews(a)
	b := v.forHost(newHostSession("remote", "Remote"), &client.Client{Home: "/remote/home", Remote: true})
	t.Cleanup(func() {
		// 同步写入较新的序号，排队的旧保存不会在临时目录清理后重新创建文件。
		for _, x := range []*app{a, b} {
			if err := saveUIState(x.home, x.state); err != nil {
				t.Error(err)
			}
		}
	})
	return v, a, b
}

func hostDirtyDoc(path, text string) *fileDoc {
	b := editor.NewBuffer("base")
	b.Set(text)
	return &fileDoc{fileDocument: &fileDocument{path: path, kind: docText, base: files.Stamp{Missing: true}}, ed: editor.State{Buffer: b}}
}

func TestHostViewsKeepDocumentsAndLayout(t *testing.T) {
	v, a, b := hostViewsFixture(t)
	da, db := hostDirtyDoc("/same/path.txt", "host a"), hostDirtyDoc("/same/path.txt", "host b")
	for i, x := range []*app{a, b} {
		d := []*fileDoc{da, db}[i]
		x.selected = "same-w"
		x.activeTerm["same-w"] = "same-t"
		x.state.TermOrder = map[string][]string{"same-w": {"same-t", "other-t"}}
		x.state.LastWorkspace = "same-w"
		x.state.Panes = map[string]layoutState{"same-w": {Root: paneNode{Split: splitH, Kids: []paneNode{
			{ID: "a", Tabs: []string{"same-t"}, Active: "same-t"},
			{ID: "b", Tabs: []string{d.path}, Active: d.path},
		}}, Focus: "b"}}
		x.files = map[string]*filesView{"same-w": {wsID: "same-w", docs: []*fileDoc{d}, cur: d}}
	}
	layout := a.state.Panes["same-w"].clone()
	before := a.request()
	before.update(func() { a.selected = "stale" })
	if !v.activate("remote") || a.displayed() != b {
		t.Fatal("remote view not activated")
	}
	if before.current() || a.files["same-w"].cur != da || b.files["same-w"].cur != db {
		t.Fatal("state owner changed")
	}
	if !v.activate(localHostID) {
		t.Fatal("local view not restored")
	}
	a.runPending()
	if a.selected != "same-w" || before.current() {
		t.Fatal("switching back revived an old callback")
	}
	if !reflect.DeepEqual(layout, a.state.Panes["same-w"]) || a.activeTerm["same-w"] != "same-t" {
		t.Fatal("layout lost")
	}
	if da.ed.Buffer.String() != "host a" || db.ed.Buffer.String() != "host b" || !da.isModified() || !db.isModified() {
		t.Fatal("dirty content lost")
	}
	if docs := a.allDirtyDocs(); !slices.Equal(docs, []*fileDoc{da, db}) {
		t.Fatalf("dirty docs = %v", docs)
	}
	if a.documentOwner(da) != a || a.documentOwner(db) != b {
		t.Fatal("same path merged document ownership")
	}
	waitState(t, a.home, func(s uiState) bool { return s.Selected == "same-w" })
	waitState(t, b.home, func(s uiState) bool { return s.Selected == "same-w" })
}

type hostViewConn struct {
	closed chan struct{}
	once   sync.Once
}

func (c *hostViewConn) Read([]byte) (int, error)    { <-c.closed; return 0, io.EOF }
func (c *hostViewConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *hostViewConn) Close() error                { c.once.Do(func() { close(c.closed) }); return nil }

func TestHostViewsCloseOnlyRenderingConnection(t *testing.T) {
	v, a, b := hostViewsFixture(t)
	conn := &hostViewConn{closed: make(chan struct{})}
	term, err := terminal.New(terminal.Options{Conn: conn, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { term.Close() })
	view := &termView{id: "same-t", term: term}
	a.panes[0] = view
	a.activeTerm["w"], b.activeTerm["w"] = "same-t", "same-t"
	v.activate("remote")
	select {
	case <-conn.closed:
	default:
		t.Fatal("rendering connection left open")
	}
	if a.live(view) || b.live(view) || a.panes[0] != nil || b.panes[0] != nil {
		t.Fatal("renderer reused across hosts")
	}
	if a.activeTerm["w"] != "same-t" || b.activeTerm["w"] != "same-t" {
		t.Fatal("closing renderer removed tab selection")
	}
}

func TestHostViewsPreferencesAndStorage(t *testing.T) {
	v, a, b := hostViewsFixture(t)
	a.state.Theme, a.state.FontSize = "dark", 17
	a.state.Keys = map[string][]string{"closeTab": {"Super+k"}}
	a.state.NavigationOrder = []string{"workspaces", "discussions"}
	a.state.DiscRead = map[string]int64{"room": 8}
	a.state.PinnedWorkspaces = []string{"local-w"}
	b.state.PinnedWorkspaces = []string{"remote-w"}
	v.activate("remote")
	if b.fontSize != 17 || b.state.Theme != "dark" || b.state.Keys["closeTab"][0] != "Super+k" {
		t.Fatal("window preferences did not follow view")
	}
	if b.state.DiscRead != nil || !slices.Equal(b.state.PinnedWorkspaces, []string{"remote-w"}) {
		t.Fatal("local resources copied to remote")
	}
	b.state.FontSize = 19
	b.state.Keys["closeTab"][0] = "Super+j"
	if a.state.Keys["closeTab"][0] != "Super+k" {
		t.Fatal("key binding slices aliased")
	}
	b.saveState()
	if a.state.FontSize != 19 || a.state.Keys["closeTab"][0] != "Super+j" {
		t.Fatal("window preferences not persisted locally")
	}
	v.activate(localHostID)
	if a.fontSize != 19 || a.state.DiscRead["room"] != 8 || a.state.PinnedWorkspaces[0] != "local-w" {
		t.Fatal("local state not restored")
	}
	waitState(t, a.home, func(s uiState) bool { return s.FontSize == 19 })
	waitState(t, b.home, func(s uiState) bool { return s.FontSize == 19 })
	if b.home == b.c.Home || b.home == a.home {
		t.Fatal("remote state uses target home")
	}
	for _, id := range []string{"../outside", "A", "a", "/absolute"} {
		p := hostUIHome(a.home, id)
		if !stringsInsideHostUI(p, a.home) {
			t.Fatalf("unsafe UI path: %s", p)
		}
	}
	if hostUIHome(a.home, "A") == hostUIHome(a.home, "a") || hostUIHome(a.home, localHostID) != a.home {
		t.Fatal("state identity or local compatibility changed")
	}
}

func stringsInsideHostUI(path, home string) bool {
	return filepath.Dir(path) == filepath.Join(home, "host-ui")
}

func TestHostViewsUnsavedUsesOriginalOwners(t *testing.T) {
	v, a, b := hostViewsFixture(t)
	path := filepath.Join(t.TempDir(), "same.txt")
	if err := os.WriteFile(path, []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	da, db := hostDirtyDoc(path, "local edit"), hostDirtyDoc(path, "remote edit")
	da.base = files.StatFile(path)
	a.files = map[string]*filesView{"w": {docs: []*fileDoc{da}}}
	b.files = map[string]*filesView{"w": {docs: []*fileDoc{db}}}
	v.activate("remote")
	b.askUnsaved(b.allDirtyDocs(), func() { t.Fatal("must not finish closing") })
	u := b.unsaved
	if u.requests[da].app != a || u.requests[db].app != b {
		t.Fatal("save-all rebound documents to current host")
	}
	if waitSave(t, []*app{a, b}, func(done func(bool)) { b.saveUnsaved(appL(), u, done) }) {
		t.Fatal("disconnected documents reported saved")
	}
	text, err := os.ReadFile(path)
	if err != nil || string(text) != "local edit" || da.isModified() || !db.isModified() {
		t.Fatal("save-all wrote a different host's local path")
	}
	v.activate(localHostID)
	if waitSave(t, []*app{a, b}, func(done func(bool)) { a.saveUnsaved(appL(), u, done) }) {
		t.Fatal("switching back revived old save confirmation")
	}
	waitState(t, b.home, func(s uiState) bool { return s.Selected == "" })
}

func TestHostViewsSaveHiddenLocalDocument(t *testing.T) {
	v, a, b := hostViewsFixture(t)
	path := filepath.Join(t.TempDir(), "local.txt")
	d := hostDirtyDoc(path, "local edit")
	a.files = map[string]*filesView{"w": {docs: []*fileDoc{d}}}
	v.activate("remote")
	b.askUnsaved(b.allDirtyDocs(), func() {})
	if !waitSave(t, []*app{a, b}, func(done func(bool)) { b.saveUnsaved(appL(), b.unsaved, done) }) {
		t.Fatalf("hidden local save failed: %s", b.err)
	}
	if text, err := os.ReadFile(path); err != nil || string(text) != "local edit" || d.isModified() {
		t.Fatal("local document not saved through its owner")
	}
}

func TestHostViewsHiddenConflictConfirmation(t *testing.T) {
	for _, switchBack := range []bool{false, true} {
		t.Run(fmt.Sprint(switchBack), func(t *testing.T) {
			v, a, b := hostViewsFixture(t)
			path := filepath.Join(t.TempDir(), "local.txt")
			if err := os.WriteFile(path, []byte("base"), 0o600); err != nil {
				t.Fatal(err)
			}
			d := hostDirtyDoc(path, "edit")
			d.base = files.StatFile(path)
			a.files = map[string]*filesView{"w": {docs: []*fileDoc{d}}}
			if err := os.WriteFile(path, []byte("external"), 0o600); err != nil {
				t.Fatal(err)
			}
			v.activate("remote")
			b.askUnsaved(b.allDirtyDocs(), func() {})
			finished := false
			b.saveUnsaved(appL(), b.unsaved, func(bool) { finished = true })
			pumpSaves(t, []*app{a, b}, func() bool { return b.confirming })
			if finished || a.confirming {
				t.Fatal("conflict confirmation hidden with its owner")
			}
			confirm := b.confirmDo
			want := "edit"
			if switchBack {
				v.activate(localHostID)
				want = "external"
			}
			confirm()
			pumpSaves(t, []*app{a, b}, func() bool { return d.save == nil })
			if text, err := os.ReadFile(path); err != nil || string(text) != want {
				t.Fatalf("confirmed content=%q err=%v", text, err)
			}
		})
	}
}

func TestHostViewsWindowStateRouting(t *testing.T) {
	v, a, b := hostViewsFixture(t)
	a.locale = "en"
	a.seenFor, a.viewing = "same-t", "same-t"
	a.workspaces = []workspace{{ID: "w", Terminals: []terminalInfo{{ID: "same-t", Agent: "claude", AgentState: &agentState{Status: "waiting"}}}}}
	var badges []int
	a.setBadge = func(n int) { badges = append(badges, n) }
	a.updateBadge()
	v.activate("remote")
	if a.seenFor != "" {
		t.Fatal("cancelled seen request remained cached")
	}
	b.rememberLocale("zh-Hans")
	b.selected = "remote-workspace"
	b.openSettings()
	// 设置改为独立窗口：打开设置不切走主窗口里的远端视图，只在本机 windowOwner 上打开设置窗
	if v.active.Load() != b || !a.settingsOpen() || b.selected != "remote-workspace" {
		t.Fatal("settings disturbed active remote view or did not open locally")
	}
	if a.locale != "zh-Hans" || a.seenFor != "" {
		t.Fatal("window locale or seen cache not restored")
	}
	v.activate("remote")
	if b.locale != "zh-Hans" {
		t.Fatal("old local locale replaced window choice")
	}
	b.openAbout()
	if v.active.Load() != b || !a.settingsOpen() || a.settingsRoute() != settingsRouteAbout {
		t.Fatal("about page not routed to local standalone settings window")
	}
	if !slices.Equal(badges, []int{1, 0}) {
		t.Fatalf("system badge updates = %v", badges)
	}
	a.updateBadge()
	if len(badges) != 2 {
		t.Fatal("hidden view changed global badge")
	}
}

func TestHostViewsRenderSwitch(t *testing.T) {
	for _, dark := range []bool{false, true} {
		t.Run(fmt.Sprint(dark), func(t *testing.T) {
			a, b := previewApp(t), previewApp(t)
			offlineClient(t, a)
			offlineClient(t, b)
			a.home, b.home = "", ""
			a.selected, b.selected = "w9", "w9"
			a.projects[0].Name, b.projects[0].Name = "Local machine", "Other machine"
			v := newHostViews(a)
			if !v.add("other", b) {
				t.Fatal("add view")
			}
			a.files = map[string]*filesView{"same": {docs: []*fileDoc{hostDirtyDoc("/same/file", "a")}}}
			b.files = map[string]*filesView{"same": {docs: []*fileDoc{hostDirtyDoc("/same/file", "b")}}}
			tt := newTester(v.build, 1200, 760)
			tt.SetDark(dark)
			settle(tt)
			if !tt.HasText("Local machine") || tt.HasText("Other machine") {
				t.Fatal("wrong initial host")
			}
			v.activate("other")
			settle(tt)
			if !tt.HasText("Other machine") || tt.HasText("Local machine") {
				t.Fatal("old host UI survived switch")
			}
			if a.dirtyCount.Load() != 2 {
				t.Fatalf("window dirty count = %d", a.dirtyCount.Load())
			}
			if os.Getenv("POSSE_PREVIEW_DIR") != "" {
				savePNG(t, tt, fmt.Sprintf("host-view-switch-%t.png", dark))
			}
			v.activate(localHostID)
			settle(tt)
			if !tt.HasText("Local machine") || tt.HasText("Other machine") || a.selected != "w9" {
				t.Fatal("original view did not return")
			}
		})
	}
}

func TestHostViewsLegacyUIStateLoadsLocally(t *testing.T) {
	home := t.TempDir()
	original := uiState{Selected: "w", LastWorkspace: "w", TermOrder: map[string][]string{"w": {"t"}}, PinnedWorkspaces: []string{"w"}}
	if err := saveUIState(home, original); err != nil {
		t.Fatal(err)
	}
	a := newHostApp(&client.Client{Home: home}, home)
	v := newHostViews(a)
	b := v.forHost(newHostSession("other", "Other"), &client.Client{Remote: true})
	if a.selected != "w" || !slices.Equal(a.state.TermOrder["w"], []string{"t"}) {
		t.Fatal("legacy local state lost")
	}
	if b.selected != "" || len(b.state.TermOrder) != 0 || len(b.state.PinnedWorkspaces) != 0 {
		t.Fatal("legacy local resources assigned to remote")
	}
	if v.forHost(b.host, b.c) != b {
		t.Fatal("reopening host replaced document owner")
	}
}

func TestRemoteStage5CapabilitiesAndHostShortcut(t *testing.T) {
	k, a, b, _, _, _ := connectionFixture(t)
	var seenRequired []string
	oldDial := k.dial
	k.dial = func(ctx context.Context, h remote.Host, opts remote.Options) (hostTransport, error) {
		seenRequired = slices.Clone(opts.Required)
		return oldDial(ctx, h, opts)
	}
	a.selectRemoteHost(remoteTestHost("remote"))
	awaitHostUpdate(t, b)
	if !slices.Equal(seenRequired, rpc.RemoteCapabilities) {
		t.Fatalf("connectRemote required = %v, want %v", seenRequired, rpc.RemoteCapabilities)
	}

	tt := newTester(func() { a.displayed().build() }, 1200, 760)
	tt.Frame()
	tt.Key(ui.Ctrl|ui.Alt, ui.KeyH)
	tt.Frame()
	if !tt.HasText(locales.In("zh-Hans").HostDisconnect()) {
		t.Fatalf("switchHost shortcut did not open host menu: %v", tt.Texts())
	}
}

func TestRemoteStage5SidebarDropAndWorkspaceRemove(t *testing.T) {
	a, f := requestTestApp(t, "remote")
	takeRequestTestControl(t, a)
	localDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(localDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	a.projects = []project{{ID: "p1", Name: "proj", Path: "/remote/proj", Kind: "git"}}
	a.workspaces = []workspace{
		{ID: "w_main", ProjectID: "p1", Project: "proj", Name: "main", Path: "/remote/proj", Kind: "main"},
		{ID: "w_wt", ProjectID: "p1", Project: "proj", Name: "feat", Path: localDir, Kind: "worktree", Terminals: []terminalInfo{{ID: "t1", Running: true}}},
	}
	a.selected = "w_main"
	a.loaded = true
	a.sectionsOpen = map[string]*bool{}
	a.indexWorkspaces()

	var addCalls, rmCalls atomic.Int32
	var dirty bool
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		switch p.Method {
		case "project.add":
			addCalls.Add(1)
			return nil, nil
		case "workspace.rm":
			rmCalls.Add(1)
			var q map[string]any
			json.Unmarshal(p.Params, &q)
			if q["closeTerminals"] != true || q["force"] != false {
				t.Errorf("unexpected workspace.rm params: %+v", q)
			}
			if dirty {
				return nil, rpc.Errorf(rpc.CodeConflict, "worktree has uncommitted changes; pass force to discard:\n M a.go")
			}
			return map[string]any{"removed": "w_wt"}, nil
		case "project.list", "workspace.list", "task.list":
			return []any{}, nil
		}
		return map[string]any{}, nil
	}
	f.mu.Unlock()

	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	tt.DropFiles(ui.Point{X: 140, Y: 200}, localDir)
	tt.Frame()
	if addCalls.Load() != 0 || a.err != locales.In("zh-Hans").SidebarDropRemoteUnsupported() {
		t.Fatalf("remote project drop: addCalls=%d err=%q", addCalls.Load(), a.err)
	}

	a.err = ""
	dirty = true
	a.askRemoveWorkspace(appL(), a.workspaces[1])
	if !a.confirming {
		t.Fatal("missing workspace remove confirmation")
	}
	a.confirming = false
	a.confirmDo()
	a.runPending()
	if rmCalls.Load() != 1 || a.err != appL().TracesRemoveDirty(displayName(&a.workspaces[1])) {
		t.Fatalf("dirty worktree remove: rmCalls=%d err=%q", rmCalls.Load(), a.err)
	}

	a.err = ""
	dirty = false
	a.askRemoveWorkspace(appL(), a.workspaces[1])
	a.confirming = false
	a.confirmDo()
	a.runPending()
	if rmCalls.Load() != 2 || a.err != "" {
		t.Fatalf("clean worktree remove: rmCalls=%d err=%q", rmCalls.Load(), a.err)
	}
}

func TestRemoteStage5SkillsMemoryLinksAndControls(t *testing.T) {
	a, f := requestTestApp(t, "remote")
	decoyWs := t.TempDir()
	// 在本机同路径放一份假技能和假文件，确保远端绝不读取本机同名文件
	if err := os.MkdirAll(filepath.Join(decoyWs, ".claude", "skills", "local-decoy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(decoyWs, ".claude", "skills", "local-decoy", "SKILL.md"), []byte("---\nname: local-decoy\ndescription: local poison\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	localOnlyFile := filepath.Join(decoyWs, "local-only.txt")
	if err := os.WriteFile(localOnlyFile, []byte("local"), 0o600); err != nil {
		t.Fatal(err)
	}

	a.projects = []project{{ID: "p1", Name: "proj", Path: decoyWs, Kind: "git"}}
	a.workspaces = []workspace{{
		ID: "w1", ProjectID: "p1", Project: "proj", Name: "main", Path: decoyWs, Kind: "main",
		Terminals: []terminalInfo{{ID: "t1", Pid: os.Getpid(), Running: true, Dir: decoyWs}},
	}}
	a.selected = "w1"
	a.loaded = true
	a.sectionsOpen = map[string]*bool{}
	a.activeTerm = map[string]string{"w1": filesTabID}
	a.daemon.FootprintKB = 24 * 1024
	a.daemon.Running = 1
	a.daemon.Awake = &awakeStatus{Mode: "auto"}
	a.state.FilesPanelShared = true
	a.state.FilesPanelOn = true
	a.state.FilesPanelTab = tabSkills
	a.indexWorkspaces()

	skillText := "---\nname: remote-deploy\ndescription: Deploy on remote host\n---\n# Remote\n"
	skillPath := filepath.Join(decoyWs, ".agents", "skills", "remote-deploy", "SKILL.md")
	skillSum := files.Stamp{Ino: 7, Size: int64(len(skillText)), Mode: 0o644}
	var writeCalls atomic.Int32
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		switch p.Method {
		case "files.readDirs":
			var q rpc.FilePathsParams
			json.Unmarshal(p.Params, &q)
			out := make([]rpc.FileDirectoryResult, len(q.Paths))
			for i, path := range q.Paths {
				if path == filepath.Join(decoyWs, ".agents", "skills") {
					out[i] = rpc.FileDirectoryResult{Path: path, Entries: []files.Entry{{Name: "remote-deploy", Dir: true}}}
				} else {
					out[i] = rpc.FileDirectoryResult{Path: path, Error: rpc.Errorf(rpc.CodeNotFound, "missing")}
				}
			}
			return out, nil
		case "files.stat":
			var q rpc.FilePathsParams
			json.Unmarshal(p.Params, &q)
			if len(q.Paths) == 1 && q.Paths[0] == skillPath {
				return []rpc.FileStatResult{{Path: skillPath, Stamp: skillSum}}, nil
			}
			return []rpc.FileStatResult{{Path: q.Paths[0], Stamp: files.Stamp{Missing: true}}}, nil
		case "files.readRange":
			return rpc.FileRangeResult{Data: []byte(skillText), Stamp: skillSum, EOF: true}, nil
		case "awake.set", "usage.refresh":
			writeCalls.Add(1)
			return map[string]any{}, nil
		case "project.list", "workspace.list", "task.list":
			return []any{}, nil
		}
		return map[string]any{}, nil
	}
	f.mu.Unlock()

	// 查看端：防休眠与用量刷新不发送
	a.setAwake("display")
	a.refreshPlan(appL())
	a.runPending()
	if writeCalls.Load() != 0 {
		t.Fatalf("viewer triggered write RPCs: %d", writeCalls.Load())
	}

	tt := newTester(a.build, 1200, 760)
	until(t, tt, "remote skills scanned", func() bool { return !a.skillsTab.poll.at.IsZero() })
	tt.Frame()
	if tt.HasText("local-decoy") || !tt.HasText("remote-deploy") {
		t.Fatalf("remote skills panel read wrong host: %v", tt.Texts())
	}

	// 远端内存浮窗不拿 os.Getpid() 查本机进程树
	a.loadMemory()
	if a.mem.terms != 0 || len(a.mem.rows) != 0 {
		t.Fatalf("remote loadMemory inspected local PIDs: terms=%d rows=%v", a.mem.terms, a.mem.rows)
	}

	// 远端链接卡片不读本机同名文件，也不展示访达或默认应用
	v := &termView{id: "t1", dir: decoyWs}
	if p, local := a.linkPath(v, "~/secret.txt"); !local || p != "" {
		t.Fatalf("remote tilde link resolved locally: %q", p)
	}
	p, local := a.linkPath(v, "sub/file.go:12")
	if !local || p != filepath.Join(decoyWs, "sub", "file.go") {
		t.Fatalf("remote relative link = %q, want remote path", p)
	}
	card := a.newLinkCard(localOnlyFile, 1)
	card.ws = &a.workspaces[0]
	a.showLinkCard(card)
	tt.Frame()
	if tt.HasText(locales.In("zh-Hans").CommonRevealInFinder()) || tt.HasText(locales.In("zh-Hans").CommonOpenInFinder()) {
		t.Fatalf("remote link card exposed Finder actions: %v", tt.Texts())
	}

	// 受控端允许 awake.set 与 usage.refresh
	a.linkCard = nil
	takeRequestTestControl(t, a)
	a.setAwake("display")
	a.refreshPlan(appL())
	pumpSaves(t, []*app{a}, func() bool { return writeCalls.Load() == 2 && !a.planBusy })
}

func TestPreviewRemoteStage5(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		suffix := "light"
		if dark {
			suffix = "dark"
		}
		t.Run("skills-and-memory-"+suffix, func(t *testing.T) {
			home := t.TempDir()
			local := newHostApp(&client.Client{Home: home}, home)
			local.selfKB = 42 * 1024
			views := newHostViews(local)
			a := views.forHost(newHostSession("office", "Posse"), &client.Client{Remote: true, Desktop: &rpc.DesktopIdentity{ClientID: "c", InstanceID: "i", Epoch: 1}})
			views.active.Store(a)
			views.target = a
			h := remoteTestHost("office")
			h.Name = "Office Mac"
			writeHostMenuConfig(t, local, h)
			a.loadHostMenu()
			a.c = nil
			a.host.current = hostSnapshot{
				HostID: "office", Connected: true, Controlled: true,
				Desktop: rpc.DesktopState{InstanceID: "i", Epoch: 1, Owner: a.host.controllerID, Label: "Posse"},
			}
			a.projects = []project{{ID: "p1", Name: "posse", Path: "/Users/office/posse", Kind: "git"}}
			a.workspaces = []workspace{{ID: "w1", ProjectID: "p1", Project: "posse", Name: "main", Path: "/Users/office/posse", Kind: "main"}}
			a.selected = "w1"
			a.loaded = true
			a.daemon.FootprintKB = 28 * 1024
			a.daemon.Running = 3
			a.daemon.Awake = &awakeStatus{Mode: "auto", Active: true}
			a.selfKB = 42 * 1024
			a.state.FilesPanelShared = true
			a.state.FilesPanelOn = true
			a.state.FilesPanelTab = tabSkills
			a.indexWorkspaces()
			v := a.filesFor(&a.workspaces[0])
			v.list = &files.List{}
			v.listAt = time.Now()
			v.poll.at = time.Now().Add(time.Hour)
			a.skillsTab = skillsPanelView{
				key:  "/Users/office/posse",
				real: "/Users/office/posse",
				cat: skills.Catalog{Skills: []skills.Skill{
					{Name: "deploy-prod", Description: "Deploy release artifacts on Office Mac", Dir: "/Users/office/posse/.agents/skills/deploy-prod", File: "/Users/office/posse/.agents/skills/deploy-prod/SKILL.md", Scope: skills.ScopeProject},
				}},
			}
			a.skillsTab.poll.done()
			a.mem.open = true

			tt := newTester(views.build, 1100, 680)
			tt.SetTitleBar(ui.TitleBar{Height: 40, Left: 70})
			tt.SetDark(dark)
			tt.SetScale(2)
			settleMenu(tt)
			savePNG(t, tt, "remote-stage5-"+suffix+".png")
		})
	}
}
