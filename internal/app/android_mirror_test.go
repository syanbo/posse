package app

import (
	"context"
	"errors"
	"image"

	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestAndroidMirrorTab(t *testing.T) {
	a, w := columnsApp()
	w.Path = t.TempDir()
	a.activeTerm[w.ID] = "t2"
	frame(a, w)
	a.openAndroidMirror(w, 0)
	frame(a, w)
	d := a.files[w.ID].cur
	if !d.android || !d.virtual() || len(a.cols) != 2 || a.cols[0].active != "t2" || a.cols[1].active != docKey(d) {
		t.Fatalf("mirror did not open alongside the selected terminal: %+v", a.cols)
	}
	a.selectKey(w, "t1", true)
	frame(a, w)
	a.openAndroidMirror(w, 0)
	frame(a, w)
	if len(a.files[w.ID].docs) != 1 || len(a.cols) != 2 || a.pane != 1 {
		t.Fatalf("opening again did not select the original tab: %+v", a.cols)
	}

	a, w = columnsApp()
	w.Path = t.TempDir()
	w.Terminals = nil
	frame(a, w)
	a.openAndroidMirror(w, 0)
	frame(a, w)
	if len(a.cols) != 1 || a.cols[0].active != docKey(a.files[w.ID].cur) {
		t.Fatalf("empty workspace did not open the mirror in place: %+v", a.cols)
	}
	a, w = columnsApp()
	a.viewID = "remote"
	frame(a, w)
	a.openAndroidMirror(w, 0)
	if len(a.files) != 0 {
		t.Fatal("remote workspace opened the local device")
	}
}

func testAndroidStream(a *app, d *fileDoc, cancel context.CancelFunc) *androidMirrorStream {
	return &androidMirrorStream{doc: d, request: a.request(), cancel: cancel, inputs: newAndroidInputs(), idle: time.AfterFunc(time.Hour, func() {})}
}

func TestAndroidMirrorRetry(t *testing.T) {
	a := &app{}
	d := &fileDoc{}
	ctx, cancel := context.WithCancel(context.Background())
	a.androidMirror = testAndroidStream(a, d, cancel)
	a.androidMirror.err = errors.New("the selected Android device is offline")
	tt := newTester(func(c *ui.Context) { a.androidMirrorView(c, d) }, 500, 350)
	tt.Frame()
	if !tt.HasText("用 USB 连接手机，并在手机上允许 USB 调试。") {
		t.Fatal("missing instructions to open the mirror")
	}
	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if ctx.Err() == nil || a.androidMirror != nil {
		t.Fatal("retry did not release the failed stream")
	}
}

func TestAndroidMirrorReadOnlyMenu(t *testing.T) {
	a, _ := requestTestApp(t, localHostID)
	a.selected = "local-w"
	a.activeTerm = make(map[string]string)
	a.workspaces = []workspace{{ID: a.selected, Path: t.TempDir()}}
	w := &a.workspaces[0]
	a.files = map[string]*filesView{w.ID: {root: w.Path, wsID: w.ID}}
	a.syncColumns(w)
	tt := newTester(func(c *ui.Context) {
		ui.Box(c).Fill().Padding(cardPad).Children(func() { a.newTerminalButton(c, w, 0) })
	}, 700, 420)
	tt.Frame()
	if a.request().canWrite() || a.remoteHost() {
		t.Fatal("expected local view-only workspace")
	}
	if err := tt.Click("新建"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText("Claude") || tt.HasText("新建终端") {
		t.Fatal("view-only menu exposed a terminal action")
	}
	if err := tt.Click("Android 真机画面"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if d := a.files[w.ID].cur; d == nil || !d.android {
		t.Fatal("view-only workspace failed to open the mirror")
	}
}

func TestAndroidMirrorCloseAndReopen(t *testing.T) {
	a, w := columnsApp()
	w.Path = t.TempDir()
	a.activeTerm[w.ID] = "t1"
	frame(a, w)
	a.openAndroidMirror(w, 0)
	frame(a, w)
	v := a.files[w.ID]
	first := v.cur
	ctx, cancel := context.WithCancel(context.Background())
	active := testAndroidStream(a, first, cancel)
	active.bitmap = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 32)))
	a.androidMirror = active
	a.dropDoc(v, first)
	frame(a, w)
	if ctx.Err() == nil || a.androidMirror != nil || active.bitmap != nil || active.latest.Load() != nil || len(a.cols) != 1 {
		t.Fatal("closing did not release the stream and its pane")
	}
	a.openAndroidMirror(w, 0)
	frame(a, w)
	if v.cur == first || !v.cur.android || len(a.cols) != 2 {
		t.Fatal("reopening reused a closed mirror")
	}
}

func TestAndroidMirrorVisibleTabOnly(t *testing.T) {
	for _, hide := range []string{"workspace", "tab"} {
		t.Run(hide, func(t *testing.T) {
			a := previewApp(t)
			a.selected = "w1"
			w := a.workspace(a.selected)
			w.Path = t.TempDir()
			tt := newPreviewTester(a, false)
			a.cellSize[0] = ui.Point{X: colMinWidth(), Y: rowMinHeight()}
			a.openAndroidMirror(w, 0)
			ctx, cancel := context.WithCancel(context.Background())
			s := testAndroidStream(a, a.files[w.ID].cur, cancel)
			a.androidMirror = s
			t.Cleanup(a.stopAndroidMirror)
			s.latest.Store(&androidPicture{image: image.NewRGBA(image.Rect(0, 0, 30, 60))})
			tt.Frame()
			if s.bitmap == nil || !s.drawn || ctx.Err() != nil {
				t.Fatal("visible mirror was stopped or did not consume the new frame")
			}
			if hide == "workspace" {
				a.selected = "w3"
			} else {
				a.selectKey(w, w.Terminals[0].ID, true)
			}
			tt.Frame()
			if ctx.Err() == nil || a.androidMirror != nil || s.bitmap != nil || s.latest.Load() != nil {
				t.Fatal("hidden mirror retained the capture or pixels")
			}
		})
	}
}
