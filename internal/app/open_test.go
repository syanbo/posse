package app

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui/editor"

	"posse/internal/client"
	"posse/internal/cliinstall"
	"posse/internal/files"
	"posse/internal/rpc"
)

func startOpenMockDaemon(t *testing.T, srv *rpc.Server) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "posse-app-open-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "possed.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		ln.Close()
		<-done
	})
	return &client.Client{Home: dir, Socket: sock}
}

func newOpenTestApp(t *testing.T, c *client.Client) *app {
	t.Helper()
	if c == nil {
		home := t.TempDir()
		c = &client.Client{Home: home, Socket: filepath.Join(home, "possed.sock")}
	}
	a := newHostApp(c, c.Home)
	a.loaded = true
	a.mainUpdate = func(fn func()) { fn() }
	a.views = newHostViews(a)
	return a
}

func TestCtlOpenDirectoryExistingAndNewWithNameRetry(t *testing.T) {
	base := t.TempDir()
	existingDir := filepath.Join(base, "demo")
	dupDir := filepath.Join(base, "other", "demo")
	if err := os.MkdirAll(existingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(base, "demo-link")
	if err := os.Symlink(existingDir, linkDir); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	projects := []project{{ID: "p1", Name: "demo", Path: existingDir, Kind: "folder"}}
	workspaces := []workspace{{ID: "w1", ProjectID: "p1", Name: "main", Path: existingDir, Kind: "main", Project: "demo"}}
	var addCalls atomic.Int32
	var termCreateCalls atomic.Int32

	srv := rpc.NewServer()
	srv.Handle("project.add", func(_ context.Context, raw json.RawMessage) (any, error) {
		addCalls.Add(1)
		var p struct {
			Path string `json:"path"`
			Name string `json:"name"`
		}
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		name := p.Name
		if name == "" {
			name = filepath.Base(p.Path)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, cur := range projects {
			if strings.EqualFold(cur.Name, name) {
				return nil, rpc.Errorf(rpc.CodeConflict, "project name %q already used", name)
			}
		}
		pr := project{ID: "p2", Name: name, Path: p.Path, Kind: "folder"}
		ws := workspace{ID: "w2", ProjectID: "p2", Name: "main", Path: p.Path, Kind: "main", Project: name}
		projects = append(projects, pr)
		workspaces = append(workspaces, ws)
		return pr, nil
	})
	srv.Handle("project.list", func(context.Context, json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		return append([]project(nil), projects...), nil
	})
	srv.Handle("workspace.list", func(context.Context, json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		return append([]workspace(nil), workspaces...), nil
	})
	srv.Handle("terminal.create", func(context.Context, json.RawMessage) (any, error) {
		termCreateCalls.Add(1)
		return nil, nil
	})

	a := newOpenTestApp(t, startOpenMockDaemon(t, srv))
	a.projects = append([]project(nil), projects...)
	a.workspaces = append([]workspace(nil), workspaces...)
	a.indexWorkspaces()
	a.selected = settingsBoardID

	// 1. 打开已有项目的软链接别名：直接切到 w1，不调 project.add，不建终端。
	raw, _ := json.Marshal(appOpenParams{Items: []cliinstall.OpenItem{{Path: linkDir}}})
	resAny, err := a.ctlOpen(t.Context(), raw)
	if err != nil {
		t.Fatalf("ctlOpen existing symlink failed: %v", err)
	}
	res := resAny.(appOpenResult)
	if a.selected != "w1" || addCalls.Load() != 0 || res.Results[0].Created {
		t.Fatalf("expected switch to w1 with 0 project.add, got selected=%q addCalls=%d res=%+v", a.selected, addCalls.Load(), res)
	}

	// 2. 打开同名新目录 other/demo：首次 basename 重名后自动避让并添加为 p2，仅切到主工作区 w2、不新建终端。
	raw2, _ := json.Marshal(appOpenParams{Items: []cliinstall.OpenItem{{Path: dupDir}}})
	resAny2, err := a.ctlOpen(t.Context(), raw2)
	if err != nil {
		t.Fatalf("ctlOpen new duplicate-name dir failed: %v", err)
	}
	res2 := resAny2.(appOpenResult)
	if a.selected != "w2" || !res2.Results[0].Created || res2.Results[0].WorkspaceID != "w2" {
		t.Fatalf("expected created project switching to w2, got selected=%q res=%+v", a.selected, res2)
	}
	if addCalls.Load() != 2 {
		t.Fatalf("expected 2 project.add calls (initial + renamed retry), got %d", addCalls.Load())
	}
	if termCreateCalls.Load() != 0 {
		t.Fatalf("must not create a terminal when opening a project, got %d calls", termCreateCalls.Load())
	}
}

func TestOpenWorkspaceFileAndExternalTemporaryPreview(t *testing.T) {
	home := t.TempDir()
	outer := filepath.Join(home, "repo")
	inner := filepath.Join(outer, "worktree-sub")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{outer, inner, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	innerFile := filepath.Join(inner, "app.go")
	extMD := filepath.Join(outside, "note.md")
	extTXT := filepath.Join(outside, "draft.txt")
	if err := os.WriteFile(innerFile, []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extMD, []byte("# Title\n\nhello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extTXT, []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	a := newOpenTestApp(t, nil)
	a.home = t.TempDir()
	a.projects = []project{{ID: "p1", Name: "repo", Path: outer, Kind: "git"}}
	a.workspaces = []workspace{
		{ID: "w_outer", ProjectID: "p1", Name: "main", Path: outer, Kind: "main"},
		{ID: "w_inner", ProjectID: "p1", Name: "sub", Path: inner, Kind: "worktree"},
	}
	a.indexWorkspaces()
	a.selected = "w_outer"

	// 1. 嵌套工作区内的文件命中路径最深的 w_inner，并带跳行。
	raw, _ := json.Marshal(appOpenParams{Items: []cliinstall.OpenItem{{Path: innerFile, Line: 2, Col: 5}}})
	resAny, err := a.ctlOpen(t.Context(), raw)
	if err != nil {
		t.Fatalf("ctlOpen workspace file failed: %v", err)
	}
	res := resAny.(appOpenResult)
	if a.selected != "w_inner" || res.Results[0].Kind != "file" || res.Results[0].WorkspaceID != "w_inner" {
		t.Fatalf("expected file opened in w_inner, got selected=%q res=%+v", a.selected, res)
	}
	fv := a.files["w_inner"]
	if fv == nil || fv.cur == nil || fv.cur.path != innerFile || fv.cur.gotoLine != 2 || fv.cur.gotoSpan != [2]int{4, 4} {
		t.Fatalf("unexpected opened doc state: %+v", fv)
	}

	// 2. 打开外部 Markdown 与文本文件：走独立临时预览板，不新增项目，不写入 ui.json。
	rawExt, _ := json.Marshal(appOpenParams{Items: []cliinstall.OpenItem{{Path: extMD}, {Path: extTXT}}})
	resExtAny, err := a.ctlOpen(t.Context(), rawExt)
	if err != nil {
		t.Fatalf("ctlOpen external files failed: %v", err)
	}
	resExt := resExtAny.(appOpenResult)
	if a.selected != previewBoardID || len(a.projects) != 1 {
		t.Fatalf("expected previewBoardID with 1 project, got selected=%q projects=%d", a.selected, len(a.projects))
	}
	if a.lastWS != "w_inner" {
		t.Fatalf("expected lastWS=w_inner before entering preview, got %q", a.lastWS)
	}
	if len(resExt.Results) != 2 || resExt.Results[0].Kind != "preview" || resExt.Results[1].Kind != "preview" {
		t.Fatalf("unexpected external results: %+v", resExt)
	}
	if a.preview == nil || len(a.preview.docs) != 2 {
		t.Fatalf("expected 2 docs in preview view, got %+v", a.preview)
	}

	// 校验 revealable 与 pollFiles 在 v.root=="" / v.tree==nil 下不误判、不崩溃。
	if revealable(a.preview, a.preview.cur) {
		t.Fatal("revealable must be false for temporary preview view")
	}
	a.pollFiles(a.preview)

	// 在真实 UI 帧中渲染临时预览板（含 Markdown 只读预览与实时编辑切换），确认无 panic 且不写 ui.json。
	tt := newTester(a.build, 1200, 780)
	a.preview.cur = a.preview.docs[0] // note.md
	a.applyContent(a.preview.cur, files.Content{Text: "# Title\n\nhello\n"}, nil)
	a.preview.cur.mdReadOnly = true
	tt.Frame()
	a.preview.cur.mdReadOnly = false
	tt.Frame()
	if a.state.Selected == previewBoardID {
		t.Fatal("previewBoardID must never be persisted to state.Selected")
	}
	if _, ok := a.state.Files[previewBoardID]; ok {
		t.Fatal("previewBoardID must never be persisted to state.Files")
	}

	// 校验 dirtyDocs 与 documentOwner 覆盖临时预览中的未保存文档。
	doc := a.preview.docs[1]
	a.applyContent(doc, files.Content{Text: "hello world\n"}, nil)
	doc.ed.Buffer.Edit(editor.Edit{Start: 0, End: 0, Text: "edited "})
	if !doc.needsSave() {
		t.Fatal("expected edited preview doc to need save")
	}
	if len(a.dirtyDocs()) == 0 || a.documentOwner(doc) != a {
		t.Fatalf("expected preview dirty doc to be tracked by dirtyDocs/documentOwner")
	}
	// 清掉修改后再测 ⌘W 逐个关闭并自动回到 w_inner。
	a.applyContent(doc, files.Content{Text: "hello world\n"}, nil)
	a.preview.cur = a.preview.docs[1]
	a.closeTab(appL())
	if a.selected != previewBoardID || len(a.preview.docs) != 1 {
		t.Fatalf("closing 1 of 2 preview tabs should stay on preview board, selected=%q len=%d", a.selected, len(a.preview.docs))
	}
	a.closeTab(appL())
	if a.selected != "w_inner" || len(a.preview.docs) != 0 {
		t.Fatalf("closing last preview tab should return to w_inner, got selected=%q len=%d", a.selected, len(a.preview.docs))
	}
}

func TestOpenExternalFileWithZeroProjects(t *testing.T) {
	f := filepath.Join(t.TempDir(), "readme.md")
	if err := os.WriteFile(f, []byte("# Zero projects\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := newOpenTestApp(t, nil)
	a.projects = nil
	a.workspaces = nil
	a.selected = ""

	res := a.openLocalFile(f, 0, [2]int{})
	if res.Kind != "preview" || a.selected != previewBoardID || a.preview == nil || len(a.preview.docs) != 1 {
		t.Fatalf("expected zero-project external file preview, got res=%+v selected=%q", res, a.selected)
	}
	tt := newTester(a.build, 1100, 720)
	tt.Frame()
}

func TestOpenReadOnlyViewerPolicy(t *testing.T) {
	dir := t.TempDir()
	extFile := filepath.Join(t.TempDir(), "view.txt")
	if err := os.WriteFile(extFile, []byte("readonly ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := newOpenTestApp(t, nil)
	a.host = newHostSession(localHostID, "test")
	// 连接为只读查看端（Connected=true, Controlled=false）。
	baseClient := &client.Client{Socket: "/tmp/nonexistent"}
	a.host.base = baseClient
	if !a.host.publish(0, baseClient, rpc.DesktopState{InstanceID: "inst1"}, false) {
		t.Fatal("failed to publish viewer snapshot")
	}

	// 新目录需要写 project.add，必须拒绝并返回 CodeReadOnly。
	rawDir, _ := json.Marshal(appOpenParams{Items: []cliinstall.OpenItem{{Path: dir}}})
	_, err := a.ctlOpen(t.Context(), rawDir)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeReadOnly {
		t.Fatalf("expected CodeReadOnly for new dir in viewer mode, got %v", err)
	}

	// 外部临时预览只读查看，必须正常放行。
	rawFile, _ := json.Marshal(appOpenParams{Items: []cliinstall.OpenItem{{Path: extFile}}})
	resAny, err := a.ctlOpen(t.Context(), rawFile)
	if err != nil {
		t.Fatalf("expected external file preview allowed in viewer mode, got %v", err)
	}
	if resAny.(appOpenResult).Results[0].Kind != "preview" {
		t.Fatalf("unexpected result: %+v", resAny)
	}
}

func TestOpenURLNewDirRequiresConfirmationAndColdStartQueue(t *testing.T) {
	dir := t.TempDir()
	a := newOpenTestApp(t, nil)
	a.loaded = false

	// 冷启动在 loaded=false 前收到 posse://open?path=<newDir>，应先排队不执行。
	a.handleOSOpenURL("posse://open?path=" + dir)
	a.openMu.Lock()
	queued := len(a.pendingOpens)
	a.openMu.Unlock()
	if queued != 1 {
		t.Fatalf("expected 1 pending cold-start open, got %d", queued)
	}

	// 首轮同步完成后自动排空队列，对 posse:// 新目录弹出确认框而不是静默添加。
	a.loaded = true
	a.notifyOpenReady()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if a.confirming {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !a.confirming {
		t.Fatal("expected confirmation dialog for unadded directory opened via posse:// URL")
	}
}

func TestSettingsCLIInstallAndUninstall(t *testing.T) {
	home := t.TempDir()
	exe := filepath.Join(t.TempDir(), "Posse.app", "Contents", "MacOS", "Posse")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dev := false
	a := newOpenTestApp(t, nil)
	a.cliInstallOpts = func() cliinstall.Options {
		return cliinstall.Options{
			UserHome: home,
			ExePath:  exe,
			PATH:     filepath.Join(home, ".local", "bin"),
			Dev:      &dev,
		}
	}
	a.openSettings()

	tt := newTester(a.build, 1100, 720)
	tt.Frame()
	a.installCLICommand(true)
	if !a.confirming || a.confirmDo != nil {
		t.Fatalf("expected single-button info dialog after install, confirming=%v confirmDo=%v", a.confirming, a.confirmDo != nil)
	}
	if a.cliInfo.State != cliinstall.StateInstalled {
		t.Fatalf("expected StateInstalled, got %+v", a.cliInfo)
	}
	tt.Frame()

	a.uninstallCLICommand()
	if a.cliInfo.State != cliinstall.StateNotInstalled {
		t.Fatalf("expected StateNotInstalled after uninstall, got %+v", a.cliInfo)
	}
}
