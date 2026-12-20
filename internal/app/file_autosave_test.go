package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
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

func TestAutoSaveSkipsDuringIMEComposing(t *testing.T) {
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
	d.ed.Select(0, 0)
	tt.Frame()

	// 输入法组合态（未上屏拼音）期间，空闲和失焦自动保存都不得把未上屏内容写入磁盘
	tt.Compose("nihao", 5)
	if !d.anyViewComposing() {
		t.Fatal("expected editor to be in IME composing state")
	}
	a.autoSaveDocOnBlur(d)
	pass(tt, 80*time.Millisecond)
	if got, _ := os.ReadFile(path); string(got) != sampleGo {
		t.Fatalf("IME composing text leaked to disk: %q", got)
	}

	// 上屏提交后自动保存正常落盘
	tt.Type("你好")
	until(t, tt, "auto save after IME commit", func() bool {
		return !d.anyViewComposing() && d.save == nil && !d.isModified()
	})
	if got, _ := os.ReadFile(path); string(got) != "你好"+sampleGo {
		t.Fatalf("disk after IME commit = %q", got)
	}
}

func TestAutoSaveCheckSaveUnknownNoErrorNoFalseConflictAndNoHang(t *testing.T) {
	a, f, d := saveFixture(t)
	a.state.AutoSave = true
	v := a.files["w"]
	base := d.baseVersion

	// 1. 后台自动保存遇到 CodeOutcomeUnknown，不污染 a.err
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		if p.Method == "files.version" {
			return base, nil
		}
		return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost reply")
	}
	f.mu.Unlock()

	if waitSave(t, []*app{a}, func(done func(bool)) { a.request().autoSaveDoc(appL(), d, done) }) {
		t.Fatal("unknown outcome should not report saved")
	}
	if a.err != "" || d.save == nil || !d.save.auto {
		t.Fatalf("err=%q save=%+v", a.err, d.save)
	}

	// 2. 后台核对进行中触发 closeDoc：核对发现磁盘已落盘为 s.hash 时，waiters 被正常唤醒并关闭标签
	checkEntered, checkRelease := make(chan struct{}), make(chan struct{})
	f.mu.Lock()
	f.operation = func(got rpc.DesktopOperationRef) (any, error) {
		close(checkEntered)
		<-checkRelease
		return rpc.DesktopOperation{DesktopOperationRef: got, State: "unknown"}, nil
	}
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		if p.Method == "files.version" {
			return fileSaveVersion(base.Path, "submitted"), nil
		}
		return nil, rpc.Errorf(rpc.CodeUnknown, "unexpected")
	}
	f.mu.Unlock()

	a.request().checkSave(appL(), d, d.save, nil)
	pumpSaves(t, []*app{a}, func() bool {
		select {
		case <-checkEntered:
			return true
		default:
			return false
		}
	})
	a.closeDoc(v, d)
	close(checkRelease)
	pumpSaves(t, []*app{a}, func() bool { return len(v.docs) == 0 })
	if a.err != "" || a.unsaved != nil {
		t.Fatalf("after reconciled close: err=%q unsaved=%v", a.err, a.unsaved)
	}

	// 3. 自动保存遇到 CodeOutcomeUnknown 且请求未触达磁盘（磁盘仍是 baseVersion）：核对后仅清 d.save，不误标 conflict、不刷 a.err
	a2, f2, d2 := saveFixture(t)
	a2.state.AutoSave = true
	base2 := d2.baseVersion
	f2.mu.Lock()
	f2.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		if p.Method == "files.version" {
			return base2, nil
		}
		return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "timeout")
	}
	f2.mu.Unlock()
	waitSave(t, []*app{a2}, func(done func(bool)) { a2.request().autoSaveDoc(appL(), d2, done) })
	f2.mu.Lock()
	f2.operation = func(got rpc.DesktopOperationRef) (any, error) {
		return rpc.DesktopOperation{DesktopOperationRef: got, State: "unknown"}, nil
	}
	f2.mu.Unlock()
	waitSave(t, []*app{a2}, func(done func(bool)) { a2.request().checkSave(appL(), d2, d2.save, done) })
	if a2.err != "" || d2.save != nil || d2.conflict || !d2.isModified() {
		t.Fatalf("unreached auto save check: err=%q save=%v conflict=%v mod=%v", a2.err, d2.save, d2.conflict, d2.isModified())
	}
}

func TestAutoSaveHostSwitchAndBackgroundIdle(t *testing.T) {
	// 1. 后台自动保存飞行期间发生 viewGeneration 切换（如 hostViews.show 切走主机），仍能正常落盘并清空 d.save
	a, f, d := saveFixture(t)
	a.state.AutoSave = true
	base := d.baseVersion
	entered, release := make(chan struct{}), make(chan struct{})
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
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

	a.request().autoSaveDoc(appL(), d, nil)
	pumpSaves(t, []*app{a}, func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})
	a.viewGeneration.Add(1)
	close(release)
	pumpSaves(t, []*app{a}, func() bool { return d.save == nil && !d.isModified() })

	// 2. 非前台主机的空闲自动保存计时器在后台同样生效
	local, _, _, ld, lpath := localAutoSaveFixture(t, "local base\n")
	local.state.AutoSave = true
	local.autoSaveDelayOverride = 25 * time.Millisecond
	other := &app{viewID: "remote-1"}
	views := &hostViews{
		local: local,
		all:   map[string]*app{localHostID: local, "remote-1": other},
		order: []string{localHostID, "remote-1"},
	}
	views.active.Store(other) // 模拟前台正停留在远端主机
	local.views, other.views = views, views

	ld.ed.Buffer.Set("local edited in background\n")
	local.syncAutoSaveTimers()
	pumpSaves(t, []*app{local}, func() bool { return ld.save == nil && !ld.isModified() })
	if got, _ := os.ReadFile(lpath); string(got) != "local edited in background\n" {
		t.Fatalf("background host idle save failed: disk = %q", got)
	}
}

func TestAutoSaveManualSaveDuringInFlightAutoSave(t *testing.T) {
	a, f, d := saveFixture(t)
	a.state.AutoSave = true
	base := d.baseVersion
	var mu sync.Mutex
	curVer := base
	var savedBodies []string
	firstEntered, firstRelease := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32

	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		switch p.Method {
		case "files.version":
			mu.Lock()
			v := curVer
			mu.Unlock()
			return v, nil
		case "files.save":
			var args rpc.FileSaveParams
			_ = json.Unmarshal(p.Params, &args)
			if calls.Add(1) == 1 {
				close(firstEntered)
				<-firstRelease
			}
			next := fileSaveVersion(base.Path, string(args.Data))
			mu.Lock()
			curVer = next
			savedBodies = append(savedBodies, string(args.Data))
			mu.Unlock()
			return rpc.FileSaveResult{Version: next, Revision: args.Revision}, nil
		}
		return nil, rpc.Errorf(rpc.CodeUnknown, "unexpected")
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

	// 后台自动保存飞行期间用户又输入了新字并按下 ⌘S：不能报"仍在保存"，应等待并接续保存最新正文
	d.ed.Buffer.Set("manual latest")
	manualDone, manualOK := false, false
	a.saveDoc(appL(), d, func(ok bool) { manualDone, manualOK = true, ok })
	if a.err != "" {
		t.Fatalf("manual save during auto save set error: %q", a.err)
	}
	close(firstRelease)
	pumpSaves(t, []*app{a}, func() bool { return manualDone })
	if !manualOK || a.err != "" || d.isModified() {
		t.Fatalf("manualOK=%v err=%q mod=%v", manualOK, a.err, d.isModified())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(savedBodies) != 2 || savedBodies[1] != "manual latest" {
		t.Fatalf("savedBodies = %q, want second write 'manual latest'", savedBodies)
	}
}

func TestAutoSaveCloseTabDoesNotClobberWindowClose(t *testing.T) {
	a, f, d := saveFixture(t)
	a.state.AutoSave = true
	v := a.files["w"]
	entered, release := make(chan struct{}), make(chan struct{})
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		if p.Method == "files.version" {
			close(entered)
			<-release
			// 模拟外部修改冲突，迫使保存回退到确认框
			return fileSaveVersion(d.baseVersion.Path, "external conflict"), nil
		}
		return nil, rpc.Errorf(rpc.CodeUnknown, "unexpected")
	}
	f.mu.Unlock()

	a.quitting.Store(true)
	a.handleWindowCloseDirty()
	pumpSaves(t, []*app{a}, func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})
	// 关窗自动保存飞行期间又触发关闭标签
	a.closeDoc(v, d)
	close(release)
	pumpSaves(t, []*app{a}, func() bool { return a.unsaved != nil })
	if !a.unsaved.windowClose {
		t.Fatal("tab close waiter clobbered windowClose unsaved dialog")
	}
}

func TestAutoSaveNavigationPathsAndTerminalSwitch(t *testing.T) {
	// 1. 两个终端之间切换时，不应误触发后台 v.cur 的失焦保存
	a, w, _, d, path := localAutoSaveFixture(t, "v1\n")
	a.state.AutoSave = true
	a.state.AutoSaveIdleOff = true
	a.activeTerm[w.ID] = "t_1" // 当前激活的是终端，不是文件
	d.ed.Buffer.Set("background draft\n")
	a.selectKey(w, "t_2", true)
	a.runPending()
	if !d.isModified() {
		t.Fatal("switching between terminals should not blur-save background doc")
	}
	if got, _ := os.ReadFile(path); string(got) != "v1\n" {
		t.Fatalf("disk = %q, want %q", got, "v1\n")
	}

	// 2. 临时预览板切标签触发失焦保存
	a2, _, _, pd1, p1 := localAutoSaveFixture(t, "p1\n")
	a2.state.AutoSave = true
	a2.state.AutoSaveIdleOff = true
	p2 := filepath.Join(filepath.Dir(p1), "p2.txt")
	_ = os.WriteFile(p2, []byte("p2\n"), 0o644)
	v2, _ := files.ReadVersion(context.Background(), p2)
	pd2 := &fileDoc{fileDocument: &fileDocument{path: p2, kind: docText, base: v2.Stamp, seen: v2.Stamp, baseVersion: v2}, ed: editor.State{Buffer: editor.NewBuffer("p2\n")}}
	a2.preview = &filesView{wsID: previewBoardID, docs: []*fileDoc{pd1, pd2}, cur: pd1}
	delete(a2.files, "w1")
	pd1.ed.Buffer.Set("p1 updated\n")
	a2.stepPreviewTab(1)
	pumpSaves(t, []*app{a2}, func() bool { return pd1.save == nil && !pd1.isModified() })
	if got, _ := os.ReadFile(p1); string(got) != "p1 updated\n" {
		t.Fatalf("stepPreviewTab did not blur-save previous doc: %q", got)
	}

	// 3. 讨论会话关闭已修改的文件子标签时自动保存并关闭
	a3, w3, v3, d3, p3 := localAutoSaveFixture(t, "disc v1\n")
	a3.state.AutoSave = true
	st := a3.discTabsFor("room-1")
	dk := docKey(d3)
	st.tabs = []discSubTab{{key: dk, wsID: w3.ID}}
	st.active = dk
	d3.ed.Buffer.Set("disc v2\n")
	a3.closeDiscSubTab("room-1", dk)
	pumpSaves(t, []*app{a3}, func() bool { return len(v3.docs) == 0 })
	if got, _ := os.ReadFile(p3); string(got) != "disc v2\n" {
		t.Fatalf("closeDiscSubTab did not auto-save doc: %q", got)
	}
}

func TestAutoSaveMarkdownLiveEditCheckboxIMEAndFocusLeave(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "TODO.md")
	initial := "# 清单\n\n- [ ] 第一项\n- [x] 第二项\n"
	if err := os.WriteFile(mdPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	a.home = ""
	a.state.AutoSave = true
	a.autoSaveDelayOverride = 30 * time.Millisecond
	w := &a.workspaces[0]
	w.Path = root
	a.indexWorkspaces()
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})

	tt := newTester(a.build, 1100, 760)
	v := a.filesFor(w)
	v.cur.mdReadOnly = false
	a.markDirty()
	until(t, tt, "md live ready", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.ed.Buffer != nil && len(v.cur.mdLive.checkboxes) == 2 && v.cur.mdLive.ref.Bounds().W > 0 && v.cur.mdLive.ta != nil
	})
	d := v.cur

	// 1. 点击任务复选框后，经空闲自动保存直接落盘
	elRect := d.mdLive.ref.Bounds()
	cb := d.mdLive.checkboxes[0]
	ox, oy, _ := d.mdLive.lines.ContentOrigin()
	tt.ClickAt(ui.Point{X: elRect.X + ox + cb.rect.X + cb.rect.W/2, Y: elRect.Y + oy - d.mdLive.lines.Scroll() + cb.rect.Y + cb.rect.H/2})
	until(t, tt, "checkbox auto save", func() bool {
		return d.save == nil && !d.isModified()
	})
	if got, _ := os.ReadFile(mdPath); !strings.Contains(string(got), "- [x] 第一项") {
		t.Fatalf("disk after checkbox auto-save = %q", got)
	}

	// 2. Markdown 实时编辑下打字经空闲防抖落盘
	d.mdLive.ref.Focus()
	tt.Frame()
	tt.Type("LIVE_")
	until(t, tt, "mdlive typing auto save", func() bool {
		return d.save == nil && !d.isModified()
	})
	afterType, _ := os.ReadFile(mdPath)
	if !strings.Contains(string(afterType), "LIVE_") {
		t.Fatalf("disk after mdlive typing = %q", afterType)
	}

	// 3. Markdown 实时编辑处于 IME 组合态时，空闲与失焦自动保存都不得将未上屏拼音写盘
	tt.Compose("ceshi", 5)
	if !d.anyViewComposing() {
		t.Fatal("expected mdlive TextArea to report composing")
	}
	a.autoSaveDocOnBlur(d)
	pass(tt, 80*time.Millisecond)
	if got, _ := os.ReadFile(mdPath); string(got) != string(afterType) {
		t.Fatalf("mdlive IME composing leaked to disk: %q", got)
	}
	tt.Type("测试")
	until(t, tt, "mdlive save after IME commit", func() bool {
		return !d.anyViewComposing() && d.save == nil && !d.isModified()
	})
	if got, _ := os.ReadFile(mdPath); !strings.Contains(string(got), "测试") {
		t.Fatalf("disk after mdlive IME commit = %q", got)
	}

	// 4. 关闭空闲保存后，编辑并移走焦点（OnFocusLeave）立即触发失焦自动保存
	a.state.AutoSaveIdleOff = true
	d.mdLive.ref.Focus()
	tt.Frame()
	tt.Type("BLUR_")
	tt.Frame()
	if !d.isModified() {
		t.Fatal("expected dirty doc before blur")
	}
	if err := tt.Click("工作台"); err != nil {
		t.Fatalf("click outside mdlive to blur: %v", err)
	}
	until(t, tt, "mdlive focus-leave blur save", func() bool {
		return d.save == nil && !d.isModified()
	})
	if got, _ := os.ReadFile(mdPath); !strings.Contains(string(got), "BLUR_") {
		t.Fatalf("disk after mdlive OnFocusLeave = %q", got)
	}
}

func TestAutoSaveConflictKeepMineBanner(t *testing.T) {
	t.Run("autoSave enabled resolves conflict via explicit overwrite", func(t *testing.T) {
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
		d.ed.Select(0, 0)
		d.ed.Insert("// mine\n")
		if err := os.WriteFile(path, []byte("// agent change\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		a.request().autoSaveDoc(appL(), d, nil)
		until(t, tt, "conflict banner", func() bool { return d.conflict && tt.HasText("保留我的") })

		// 开启自动保存时点「保留我的」应触发显式覆盖确认，确认后更新基线且后续自动保存不再弹回冲突
		if err := tt.Click("保留我的"); err != nil {
			t.Fatalf("click keep mine: %v", err)
		}
		until(t, tt, "overwrite confirm", func() bool { return a.confirming })
		a.confirmDo()
		until(t, tt, "overwrite saved", func() bool { return d.save == nil && !d.conflict && !d.isModified() })
		if got, _ := os.ReadFile(path); string(got) != "// mine\n"+sampleGo {
			t.Fatalf("disk after keep mine = %q", got)
		}

		d.ed.Insert("// second\n")
		until(t, tt, "follow-up auto save clean", func() bool { return d.save == nil && !d.conflict && !d.isModified() })
		if got, _ := os.ReadFile(path); !strings.HasPrefix(string(got), "// mine\n// second\n") && !strings.HasPrefix(string(got), "// second\n// mine\n") {
			t.Fatalf("disk after second auto save = %q", got)
		}
	})

	t.Run("autoSave disabled keeps legacy dismiss-banner behavior", func(t *testing.T) {
		a := previewApp(t)
		a.home = ""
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
		d.ed.Select(0, 0)
		d.ed.Insert("// mine\n")
		d.conflict = true
		a.markDirty()
		until(t, tt, "conflict banner", func() bool { return tt.HasText("保留我的") })

		if err := tt.Click("保留我的"); err != nil {
			t.Fatalf("click keep mine: %v", err)
		}
		tt.Frame()
		if d.conflict || a.confirming || !d.isModified() {
			t.Fatalf("disabled keep mine: conflict=%v confirming=%v modified=%v", d.conflict, a.confirming, d.isModified())
		}
	})
}

func TestAutoSaveExtraNavigationPaths(t *testing.T) {
	// 1. openDocFrom 切到另一文件时立即保存原脏文件
	t.Run("openDocFrom", func(t *testing.T) {
		a, w, _, d1, p1 := localAutoSaveFixture(t, "doc1 v1\n")
		a.state.AutoSave = true
		a.state.AutoSaveIdleOff = true
		p2 := filepath.Join(filepath.Dir(p1), "other.txt")
		if err := os.WriteFile(p2, []byte("doc2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		d1.ed.Buffer.Set("doc1 v2\n")
		a.openDoc(w, p2, 0, [2]int{}, false)
		pumpSaves(t, []*app{a}, func() bool { return d1.save == nil && !d1.isModified() })
		if got, _ := os.ReadFile(p1); string(got) != "doc1 v2\n" {
			t.Fatalf("openDocFrom did not save previous doc: %q", got)
		}
	})

	// 2. stepTab 跨工作区切标签时立即保存原工作区激活文档
	t.Run("stepTab across workspaces", func(t *testing.T) {
		a, w1, _, d1, p1 := localAutoSaveFixture(t, "ws1 v1\n")
		a.state.AutoSave = true
		a.state.AutoSaveIdleOff = true
		w2Dir := t.TempDir()
		a.workspaces = append(a.workspaces, workspace{
			ID:        "w2",
			ProjectID: "p1",
			Path:      w2Dir,
			Terminals: []terminalInfo{{ID: "t_w2", WorkspaceID: "w2", Running: true}},
		})
		a.workspaces[0].ProjectID = "p1"
		a.projects = []project{{ID: "p1", Name: "p1"}}
		a.indexWorkspaces()
		w1 = a.workspace("w1")
		a.activeTerm["w2"] = "t_w2"

		d1.ed.Buffer.Set("ws1 v2\n")
		a.stepTab(w1, 1)
		pumpSaves(t, []*app{a}, func() bool { return d1.save == nil && !d1.isModified() })
		if a.selected != "w2" {
			t.Fatalf("selected = %q, want w2", a.selected)
		}
		if got, _ := os.ReadFile(p1); string(got) != "ws1 v2\n" {
			t.Fatalf("stepTab across workspace did not save doc: %q", got)
		}
	})

	// 3. openTerminal 与 openWebTabFrom / reuseWebTabFrom 离开文档时立即保存
	t.Run("openTerminal and openWebTab", func(t *testing.T) {
		a, w, _, d, p := localAutoSaveFixture(t, "v1\n")
		a.state.AutoSave = true
		a.state.AutoSaveIdleOff = true
		d.ed.Buffer.Set("before openTerminal\n")
		a.openTerminal(w.ID, "t_new")
		pumpSaves(t, []*app{a}, func() bool { return d.save == nil && !d.isModified() })
		if got, _ := os.ReadFile(p); string(got) != "before openTerminal\n" {
			t.Fatalf("openTerminal did not save active doc: %q", got)
		}

		// 切回文档，再打开网页标签
		a.selectKey(w, docKey(d), true)
		d.ed.Buffer.Set("before openWebTab\n")
		_, wd := a.openWebTab(w, "", true)
		pumpSaves(t, []*app{a}, func() bool { return d.save == nil && !d.isModified() })
		if got, _ := os.ReadFile(p); string(got) != "before openWebTab\n" {
			t.Fatalf("openWebTab did not save active doc: %q", got)
		}

		// 切回文档，再复用已有网页标签
		a.selectKey(w, docKey(d), true)
		d.ed.Buffer.Set("before reuseWebTab\n")
		a.reuseWebTabFrom(w, wd, "", "", true)
		pumpSaves(t, []*app{a}, func() bool { return d.save == nil && !d.isModified() })
		if got, _ := os.ReadFile(p); string(got) != "before reuseWebTab\n" {
			t.Fatalf("reuseWebTabFrom did not save active doc: %q", got)
		}
	})

	// 4. 讨论页 setDiscActiveTab 切回对话、及多讨论共用文件关闭其一时触发自动保存
	t.Run("disc tab switch and shared doc close", func(t *testing.T) {
		a, w, v, d, p := localAutoSaveFixture(t, "disc v1\n")
		a.state.AutoSave = true
		a.state.AutoSaveIdleOff = true
		dk := docKey(d)
		st1 := a.discTabsFor("room-1")
		st1.tabs = []discSubTab{{key: dk, wsID: w.ID}}
		st1.active = dk
		st2 := a.discTabsFor("room-2")
		st2.tabs = []discSubTab{{key: dk, wsID: w.ID}}
		st2.active = dk

		// 从文件子标签切回对话主标签
		d.ed.Buffer.Set("disc switch\n")
		a.setDiscActiveTab(st1, "")
		pumpSaves(t, []*app{a}, func() bool { return d.save == nil && !d.isModified() })
		if got, _ := os.ReadFile(p); string(got) != "disc switch\n" {
			t.Fatalf("setDiscActiveTab did not save doc: %q", got)
		}

		// 两个讨论共用同一文件，关闭 room-1 的子标签时文件保留在 v.docs 但仍触发失焦自动保存
		a.setDiscActiveTab(st1, dk)
		d.ed.Buffer.Set("disc shared close\n")
		a.closeDiscSubTab("room-1", dk)
		pumpSaves(t, []*app{a}, func() bool { return d.save == nil && !d.isModified() })
		if len(v.docs) != 1 {
			t.Fatalf("shared doc should remain in filesView, docs=%d", len(v.docs))
		}
		if got, _ := os.ReadFile(p); string(got) != "disc shared close\n" {
			t.Fatalf("closeDiscSubTab on shared doc did not save: %q", got)
		}
	})
}

func TestAutoSaveSettingsSubSwitchesAndCancelTimer(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	a.autoSaveDelayOverride = 200 * time.Millisecond
	root := t.TempDir()
	path := filepath.Join(root, "draft.txt")
	if err := os.WriteFile(path, []byte("orig\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ver, err := files.ReadVersion(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	d := &fileDoc{
		fileDocument: &fileDocument{path: path, kind: docText, base: ver.Stamp, seen: ver.Stamp, baseVersion: ver},
		ed:           editor.State{Buffer: editor.NewBuffer("orig\n")},
	}
	a.files = map[string]*filesView{a.workspaces[0].ID: {wsID: a.workspaces[0].ID, root: root, docs: []*fileDoc{d}, cur: d}}

	a.openSettingsRoute(settingsRouteTerminal)
	tt := newTester(a.settingsWindowView, settingsWindowWidth, 1200)
	tt.Frame()
	a.settings.bodyScroll.state.ScrollTo(0, 600)
	settle(tt)

	// 开启总开关并滚动到子开关可见区域
	if err := tt.Click("自动保存文件"); err != nil {
		t.Fatalf("enable autoSave: %v", err)
	}
	tt.Frame()
	a.settings.bodyScroll.state.ScrollTo(0, 1200)
	settle(tt)

	// 关闭「离开编辑器或切换应用时保存」
	if err := tt.Click("离开编辑器或切换应用时保存"); err != nil {
		t.Fatalf("toggle blur switch: %v", err)
	}
	tt.Frame()
	if !a.state.AutoSaveBlurOff {
		t.Fatal("expected AutoSaveBlurOff=true after clicking blur switch")
	}

	// 挂起空闲计时器后立刻关闭「停止编辑后保存」，计时器应立即取消且不落盘
	d.ed.Buffer.Set("dirty 1\n")
	a.scheduleAutoSave(d)
	if d.autoSaveTimer == nil {
		t.Fatal("expected pending idle timer")
	}
	if err := tt.Click("停止编辑后保存"); err != nil {
		t.Fatalf("toggle idle switch: %v", err)
	}
	tt.Frame()
	if !a.state.AutoSaveIdleOff || d.autoSaveTimer != nil || tt.HasText("延迟时间") {
		t.Fatalf("after disabling idle: idleOff=%v timer=%v hasDelay=%v", a.state.AutoSaveIdleOff, d.autoSaveTimer, tt.HasText("延迟时间"))
	}
	time.Sleep(240 * time.Millisecond)
	a.runPending()
	if got, _ := os.ReadFile(path); string(got) != "orig\n" {
		t.Fatalf("cancelled idle timer still wrote disk: %q", got)
	}

	// 重新打开空闲保存会立即重排计时器；再关总开关应再次立即停表不落盘
	if err := tt.Click("停止编辑后保存"); err != nil {
		t.Fatalf("re-enable idle switch: %v", err)
	}
	tt.Frame()
	if d.autoSaveTimer == nil {
		t.Fatal("expected timer rescheduled on re-enabling idle save")
	}
	if err := tt.Click("自动保存文件"); err != nil {
		t.Fatalf("disable master autoSave: %v", err)
	}
	tt.Frame()
	if a.state.AutoSave || d.autoSaveTimer != nil {
		t.Fatalf("after disabling master: autoSave=%v timer=%v", a.state.AutoSave, d.autoSaveTimer)
	}
	time.Sleep(240 * time.Millisecond)
	a.runPending()
	if got, _ := os.ReadFile(path); string(got) != "orig\n" {
		t.Fatalf("disabled master autoSave still wrote disk: %q", got)
	}
}

func TestAutoSaveSplitViewsSameDocument(t *testing.T) {
	a, _, v, d1, path := localAutoSaveFixture(t, "split v1\n")
	a.state.AutoSave = true
	a.autoSaveDelayOverride = 5 * time.Second
	d2 := d1.addView(1)
	v.docs = append(v.docs, d2)

	// 同一文档双分栏：只关闭第一个视图不应触发保存，也不应取消共享文档的计时器
	d1.ed.Buffer.Set("split v2\n")
	a.scheduleAutoSave(d1)
	if d1.autoSaveTimer == nil {
		t.Fatal("expected shared timer scheduled")
	}
	a.closeDoc(v, d1)
	if len(v.docs) != 1 || v.docs[0] != d2 {
		t.Fatalf("expected d2 to remain open, docs=%d", len(v.docs))
	}
	if d2.autoSaveTimer == nil {
		t.Fatal("closing non-last split view cancelled shared autoSaveTimer")
	}
	if got, _ := os.ReadFile(path); string(got) != "split v1\n" {
		t.Fatalf("closing non-last split view unexpectedly saved: %q", got)
	}

	// 关闭最后一个视图时自动落盘并清空计时器
	a.closeDoc(v, d2)
	pumpSaves(t, []*app{a}, func() bool { return len(v.docs) == 0 })
	if d2.autoSaveTimer != nil {
		t.Fatal("last view close left autoSaveTimer running")
	}
	if got, _ := os.ReadFile(path); string(got) != "split v2\n" {
		t.Fatalf("closing last split view did not save: %q", got)
	}
}
