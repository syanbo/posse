package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui/editor"

	"posse/internal/files"
	"posse/internal/rpc"
)

func localAutoSaveFixture(t *testing.T, text string) (*app, *workspace, *filesView, *fileDoc, string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "note.txt")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	ver, err := files.ReadVersion(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	w := workspace{ID: "w1", Path: root}
	a := &app{
		workspaces: []workspace{w},
		selected:   "w1",
		activeTerm: map[string]string{"w1": filesTabID},
		files:      map[string]*filesView{},
	}
	a.indexWorkspaces()
	wp := a.workspace("w1")
	d := &fileDoc{
		fileDocument: &fileDocument{
			path:        path,
			kind:        docText,
			base:        ver.Stamp,
			seen:        ver.Stamp,
			baseVersion: ver,
		},
		ed: editor.State{Buffer: editor.NewBuffer(text)},
	}
	v := &filesView{wsID: wp.ID, root: root, docs: []*fileDoc{d}, cur: d}
	a.files[wp.ID] = v
	return a, wp, v, d, path
}

func TestAutoSaveIdleDebounceAndUndo(t *testing.T) {
	a, _, _, d, path := localAutoSaveFixture(t, "hello\n")
	a.autoSaveDelayOverride = 30 * time.Millisecond

	// 默认关闭时不触发自动保存
	if a.autoSaveEnabled() {
		t.Fatal("autoSave should be disabled by default")
	}
	d.ed.Buffer.Set("draft 1\n")
	a.scheduleAutoSave(d)
	time.Sleep(60 * time.Millisecond)
	a.runPending()
	if !d.isModified() {
		t.Fatal("disabled autoSave should not save file")
	}
	if got, _ := os.ReadFile(path); string(got) != "hello\n" {
		t.Fatalf("disk changed while disabled: %q", got)
	}

	// 开启后连续编辑应防抖，只在停止编辑后写入一次，且保留撤销栈
	a.state.AutoSave = true
	a.scheduleAutoSave(d)
	time.Sleep(15 * time.Millisecond)
	d.ed.Buffer.Set("draft 2\n")
	a.scheduleAutoSave(d)

	pumpSaves(t, []*app{a}, func() bool {
		return d.save == nil && !d.isModified()
	})
	if got, _ := os.ReadFile(path); string(got) != "draft 2\n" {
		t.Fatalf("disk = %q, want %q", got, "draft 2\n")
	}
	if !d.ed.Buffer.CanUndo() {
		t.Fatal("undo stack should be preserved after auto save")
	}
	if !d.ed.Buffer.Undo() || d.ed.Buffer.String() != "draft 1\n" || !d.isModified() {
		t.Fatalf("undo after auto save failed: text=%q modified=%v", d.ed.Buffer.String(), d.isModified())
	}

	// 撤销回已保存内容后取消挂起的空闲自动保存
	d.ed.Buffer.Redo()
	a.scheduleAutoSave(d)
	if d.autoSaveTimer != nil {
		t.Fatal("clean document should not keep a pending autoSave timer")
	}
}

func TestAutoSaveEditDuringFlightReschedules(t *testing.T) {
	a, f, d := saveFixture(t)
	a.state.AutoSave = true
	a.autoSaveDelayOverride = 20 * time.Millisecond

	base := d.baseVersion
	var mu sync.Mutex
	curVer := base
	var savedBodies []string
	firstEntered := make(chan struct{})
	firstRelease := make(chan struct{})
	var saveCalls atomic.Int32

	f.mu.Lock()
	f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
		switch p.Method {
		case "files.version":
			mu.Lock()
			v := curVer
			mu.Unlock()
			return v, nil
		case "files.save":
			var args rpc.FileSaveParams
			if err := json.Unmarshal(p.Params, &args); err != nil {
				return nil, err
			}
			n := saveCalls.Add(1)
			if n == 1 {
				close(firstEntered)
				select {
				case <-firstRelease:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			next := fileSaveVersion(base.Path, string(args.Data))
			mu.Lock()
			curVer = next
			savedBodies = append(savedBodies, string(args.Data))
			mu.Unlock()
			return rpc.FileSaveResult{Version: next, Revision: args.Revision}, nil
		}
		return nil, rpc.Errorf(rpc.CodeUnknown, "unexpected method")
	}
	f.mu.Unlock()

	a.request().autoSaveDoc(appL(), d, nil)
	pumpSaves(t, []*app{a}, func() bool {
		select {
		case <-firstEntered:
			return true
		default:
			return false
		}
	})

	// 异步写盘期间继续编辑，第一轮写完后应自动重排并落盘最新正文
	d.ed.Buffer.Set("typed while saving")
	close(firstRelease)

	pumpSaves(t, []*app{a}, func() bool {
		return saveCalls.Load() >= 2 && d.save == nil && !d.isModified()
	})
	mu.Lock()
	defer mu.Unlock()
	if len(savedBodies) != 2 || savedBodies[0] != "submitted" || savedBodies[1] != "typed while saving" {
		t.Fatalf("savedBodies = %q, want [submitted, typed while saving]", savedBodies)
	}
}

func TestAutoSaveBlurAndSwitchTab(t *testing.T) {
	a, w, _, d, path := localAutoSaveFixture(t, "v1\n")
	a.state.AutoSave = true
	a.state.AutoSaveIdleOff = true // 关闭空闲触发，仅验证切走与失焦保存

	// 切换到内置终端标签时立即保存
	d.ed.Buffer.Set("v2\n")
	a.selectKey(w, "t_1", true)
	pumpSaves(t, []*app{a}, func() bool { return d.save == nil && !d.isModified() })
	if got, _ := os.ReadFile(path); string(got) != "v2\n" {
		t.Fatalf("after switch to terminal: disk = %q, want %q", got, "v2\n")
	}

	// 窗口失焦时立即保存所有脏文档
	d.ed.Buffer.Set("v3\n")
	a.autoSaveOnBlur()
	pumpSaves(t, []*app{a}, func() bool { return d.save == nil && !d.isModified() })
	if got, _ := os.ReadFile(path); string(got) != "v3\n" {
		t.Fatalf("after window blur: disk = %q, want %q", got, "v3\n")
	}

	// 关闭「离开编辑器或切换应用时保存」后，切标签和窗口失焦均不触发保存
	a.state.AutoSaveBlurOff = true
	d.ed.Buffer.Set("v4\n")
	a.selectKey(w, "t_2", true)
	a.autoSaveOnBlur()
	a.runPending()
	if !d.isModified() {
		t.Fatal("blur auto-save should not run when AutoSaveBlurOff is true")
	}
	if got, _ := os.ReadFile(path); string(got) != "v3\n" {
		t.Fatalf("disk changed with AutoSaveBlurOff: %q", got)
	}
}

func TestAutoSaveConflictDeletedReadOnlyAndNoControlSilent(t *testing.T) {
	t.Run("conflict", func(t *testing.T) {
		a, _, _, d, path := localAutoSaveFixture(t, "base\n")
		a.state.AutoSave = true
		d.ed.Buffer.Set("mine\n")
		if err := os.WriteFile(path, []byte("external agent edit\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		ok := waitSave(t, []*app{a}, func(done func(bool)) {
			a.request().autoSaveDoc(appL(), d, done)
		})
		if ok {
			t.Fatal("conflicting auto save should not report success")
		}
		if !d.conflict || a.confirming || a.err != "" {
			t.Fatalf("conflict=%v confirming=%v err=%q", d.conflict, a.confirming, a.err)
		}
		if got, _ := os.ReadFile(path); string(got) != "external agent edit\n" {
			t.Fatalf("conflict overwrote external file: %q", got)
		}
	})

	t.Run("deleted", func(t *testing.T) {
		a, _, _, d, path := localAutoSaveFixture(t, "base\n")
		a.state.AutoSave = true
		d.ed.Buffer.Set("mine\n")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		ok := waitSave(t, []*app{a}, func(done func(bool)) {
			a.request().autoSaveDoc(appL(), d, done)
		})
		if ok {
			t.Fatal("deleted file auto save should not report success")
		}
		if !d.deleted || a.confirming || a.err != "" {
			t.Fatalf("deleted=%v confirming=%v err=%q", d.deleted, a.confirming, a.err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("auto save recreated deleted file: err=%v", err)
		}
	})

	t.Run("readonly and no control", func(t *testing.T) {
		a, _, _, d, _ := localAutoSaveFixture(t, "base\n")
		a.state.AutoSave = true
		d.readOnly = true
		d.ed.Buffer.Set("mine\n")
		ok := waitSave(t, []*app{a}, func(done func(bool)) {
			a.request().autoSaveDoc(appL(), d, done)
		})
		if ok || a.err != "" {
			t.Fatalf("readonly auto save: ok=%v err=%q", ok, a.err)
		}

		// 远端无写控制权静默跳过且不弹错
		ra, _, rd := saveFixture(t)
		ra.state.AutoSave = true
		ra.host.current.Controlled = false
		ok = waitSave(t, []*app{ra}, func(done func(bool)) {
			ra.request().autoSaveDoc(appL(), rd, done)
		})
		if ok || ra.err != "" {
			t.Fatalf("no-control auto save: ok=%v err=%q", ok, ra.err)
		}
	})

	t.Run("transient error silent", func(t *testing.T) {
		a, f, d := saveFixture(t)
		a.state.AutoSave = true
		f.mu.Lock()
		f.desktopCall = func(context.Context, rpc.DesktopCall) (any, error) {
			return nil, errors.New("temporary io error")
		}
		f.mu.Unlock()
		ok := waitSave(t, []*app{a}, func(done func(bool)) {
			a.request().autoSaveDoc(appL(), d, done)
		})
		if ok || a.err != "" || !d.isModified() {
			t.Fatalf("transient auto save error: ok=%v err=%q modified=%v", ok, a.err, d.isModified())
		}
	})
}

func TestAutoSaveCloseTabAndWindow(t *testing.T) {
	t.Run("close tab saves and drops without dialog", func(t *testing.T) {
		a, _, v, d, path := localAutoSaveFixture(t, "old\n")
		a.state.AutoSave = true
		d.ed.Buffer.Set("new\n")

		a.closeDoc(v, d)
		pumpSaves(t, []*app{a}, func() bool { return len(v.docs) == 0 })
		if a.unsaved != nil {
			t.Fatal("auto-saved closeDoc should not open unsaved dialog")
		}
		if got, _ := os.ReadFile(path); string(got) != "new\n" {
			t.Fatalf("disk = %q, want %q", got, "new\n")
		}
	})

	t.Run("close tab falls back to dialog on conflict", func(t *testing.T) {
		a, _, v, d, path := localAutoSaveFixture(t, "old\n")
		a.state.AutoSave = true
		d.ed.Buffer.Set("mine\n")
		if err := os.WriteFile(path, []byte("other\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		a.closeDoc(v, d)
		pumpSaves(t, []*app{a}, func() bool { return a.unsaved != nil })
		if len(v.docs) != 1 || !d.conflict {
			t.Fatalf("docs=%d conflict=%v", len(v.docs), d.conflict)
		}
		if got, _ := os.ReadFile(path); string(got) != "other\n" {
			t.Fatalf("disk overwritten on conflict close: %q", got)
		}
	})

	t.Run("close tab coalesces with in-flight auto save", func(t *testing.T) {
		a, f, d := saveFixture(t)
		a.state.AutoSave = true
		v := a.files["w"]
		base := d.baseVersion
		entered, release := make(chan struct{}), make(chan struct{})
		f.mu.Lock()
		f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
			switch p.Method {
			case "files.version":
				return base, nil
			case "files.save":
				var args rpc.FileSaveParams
				_ = json.Unmarshal(p.Params, &args)
				close(entered)
				<-release
				return rpc.FileSaveResult{Version: fileSaveVersion(base.Path, string(args.Data)), Revision: args.Revision}, nil
			}
			return nil, rpc.Errorf(rpc.CodeUnknown, "unexpected")
		}
		f.mu.Unlock()

		// 先发起自动保存，未完成时立即关闭标签
		a.request().autoSaveDoc(appL(), d, nil)
		pumpSaves(t, []*app{a}, func() bool {
			select {
			case <-entered:
				return true
			default:
				return false
			}
		})
		a.closeDoc(v, d)
		if a.unsaved != nil {
			t.Fatal("closing during in-flight save should wait instead of prompting immediately")
		}
		close(release)
		pumpSaves(t, []*app{a}, func() bool { return len(v.docs) == 0 })
		if a.unsaved != nil {
			t.Fatal("coalesced close should finish without unsaved dialog")
		}
	})

	t.Run("window close auto saves then finishes close", func(t *testing.T) {
		a, _, _, d, path := localAutoSaveFixture(t, "old\n")
		a.state.AutoSave = true
		d.ed.Buffer.Set("saved on quit\n")

		a.handleWindowCloseDirty()
		pumpSaves(t, []*app{a}, func() bool { return a.closeOK.Load() })
		if a.unsaved != nil {
			t.Fatal("window close with clean auto-save should not prompt")
		}
		if got, _ := os.ReadFile(path); string(got) != "saved on quit\n" {
			t.Fatalf("disk = %q, want %q", got, "saved on quit\n")
		}
	})

	t.Run("window close falls back to dialog on conflict or disabled", func(t *testing.T) {
		a, _, _, d, path := localAutoSaveFixture(t, "old\n")
		a.state.AutoSave = true
		d.ed.Buffer.Set("mine\n")
		if err := os.WriteFile(path, []byte("disk\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		a.handleWindowCloseDirty()
		pumpSaves(t, []*app{a}, func() bool { return a.unsaved != nil })
		if a.closeOK.Load() || !a.unsaved.windowClose {
			t.Fatalf("closeOK=%v windowClose=%v", a.closeOK.Load(), a.unsaved.windowClose)
		}

		// 关闭自动保存时保持原有直接弹窗行为
		b, _, _, bd, bpath := localAutoSaveFixture(t, "old\n")
		bd.ed.Buffer.Set("unsaved\n")
		b.handleWindowCloseDirty()
		if b.unsaved == nil || !b.unsaved.windowClose || b.closeOK.Load() {
			t.Fatalf("disabled autoSave window close: unsaved=%v closeOK=%v", b.unsaved, b.closeOK.Load())
		}
		if got, _ := os.ReadFile(bpath); string(got) != "old\n" {
			t.Fatalf("disabled autoSave wrote disk: %q", got)
		}
	})
}

func TestAutoSaveSettingsUIAndPreferencesSync(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	a.openSettingsRoute(settingsRouteTerminal)
	tt := newTester(a.settingsWindowView, settingsWindowWidth, 1200)
	tt.Frame()

	// 默认关闭，不展开子项
	if !tt.HasText("自动保存") || !tt.HasText("自动保存文件") {
		t.Fatalf("expected auto save settings card in terminal route")
	}
	if tt.HasText("离开编辑器或切换应用时保存") || tt.HasText("延迟时间") {
		t.Fatalf("sub-options should be hidden while auto save is disabled")
	}

	// 开启总开关后展开两项 WebStorm 式触发选项与延迟档位（默认 3 秒）
	a.settings.bodyScroll.state.ScrollTo(0, 600)
	settle(tt)
	if err := tt.Click("自动保存文件"); err != nil {
		t.Fatalf("click auto save switch: %v", err)
	}
	tt.Frame()
	if !a.state.AutoSave || a.autoSaveIdleSeconds() != 3 {
		t.Fatalf("AutoSave=%v idleSec=%d", a.state.AutoSave, a.autoSaveIdleSeconds())
	}
	if !tt.HasText("离开编辑器或切换应用时保存") || !tt.HasText("停止编辑后保存") || !tt.HasText("延迟时间") || !tt.HasText("15 秒") {
		t.Fatalf("expected auto save sub-options after enabling")
	}

	// 滚到底部并切换空闲延迟到 15 秒
	a.settings.bodyScroll.state.ScrollTo(0, 1200)
	settle(tt)
	if err := tt.Click("15 秒"); err != nil {
		t.Fatalf("click 15s delay: %v", err)
	}
	tt.Frame()
	if a.state.AutoSaveIdleSec != 15 {
		t.Fatalf("AutoSaveIdleSec = %d, want 15", a.state.AutoSaveIdleSec)
	}

	// 全局搜索可按中英文直达自动保存所在分组
	a.settings.search = "auto save"
	a.markDirty()
	tt.Frame()
	if !tt.HasText("自动保存") {
		t.Fatalf("expected search 'auto save' to match 自动保存")
	}
	if err := tt.Click("自动保存"); err != nil {
		t.Fatalf("click search result: %v", err)
	}
	tt.Frame()
	if a.settingsRoute() != settingsRouteTerminal {
		t.Fatalf("search jump route = %q, want %q", a.settingsRoute(), settingsRouteTerminal)
	}

	// copyWindowPreferences 同步所有自动保存偏好到远端主机视图
	src := uiState{AutoSave: true, AutoSaveBlurOff: true, AutoSaveIdleOff: true, AutoSaveIdleSec: 15}
	var dst uiState
	copyWindowPreferences(&dst, src)
	if dst.AutoSave != src.AutoSave || dst.AutoSaveBlurOff != src.AutoSaveBlurOff || dst.AutoSaveIdleOff != src.AutoSaveIdleOff || dst.AutoSaveIdleSec != src.AutoSaveIdleSec {
		t.Fatalf("copyWindowPreferences missed auto save fields: %+v", dst)
	}
}

func TestAutoSaveEditorTypingUI(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	a.state.AutoSave = true
	a.autoSaveDelayOverride = 30 * time.Millisecond
	root := filesWorkspace(t, a)
	tt := newTester(a.build, 1200, 760)
	tt.Frame()

	w := a.workspace(a.selected)
	path := filepath.Join(root, "main.go")
	a.openDoc(w, path, 0, [2]int{}, false)
	v := a.files[w.ID]
	until(t, tt, "doc loaded", func() bool {
		d := v.doc(path)
		return d != nil && d.kind == docText
	})
	d := v.doc(path)

	// 在真实编辑器视图中插入内容，不按 ⌘S，经 watchDocEditorVersion 自动防抖落盘
	d.ed.Select(0, 0)
	d.ed.Insert("// auto saved\n")
	until(t, tt, "idle auto save via editor watcher", func() bool {
		return d.save == nil && !d.isModified() && a.dirtyCount.Load() == 0
	})
	if got, _ := os.ReadFile(path); string(got) != "// auto saved\n"+sampleGo {
		t.Fatalf("disk = %q, want prefix %q", got, "// auto saved\n")
	}
}
