//go:build !js

package mygo

import (
	"testing"

	"github.com/egoist/mygo/internal/appbackend"
	"github.com/egoist/mygo/internal/fake"
)

// Posse：验证 PageOptions.NoBridge 不注入 bridge.js 与 preferencesScript，
// 且 sendPreferences / pagesLocaleChanged 不会按 preferencesScriptIndex 覆写 PreloadScript 或重注入 bridge。
func TestPosseNoBridgeAndProgress(t *testing.T) {
	b := fake.New()
	appbackend.Once.Do(func() {})
	old := appbackend.Backend
	appbackend.Backend = b
	t.Cleanup(func() { appbackend.Backend = old })

	preload := "window.__posse = {};"
	w := newWindow(WindowOptions{
		Page: PageOptions{
			NoBridge:      true,
			PreloadScript: preload,
		},
	}, nil, nil, 0, nil)
	t.Cleanup(func() { w.close() })

	fw := w.native.(*fake.Window)
	if !fw.Opts.NoBridge {
		t.Fatal("platform WindowOptions.NoBridge = false, want true")
	}
	scripts := fw.UserScripts()
	if len(scripts) != 1 || scripts[0].Source != preload {
		t.Fatalf("initial scripts = %d, want only preload", len(scripts))
	}
	// 系统偏好与语言变化后，preload 不得被覆写，也不得重新注入 bridge。
	w.sendPreferences(ThemePreferences{}, "/* prefs */")
	pagesLocaleChanged("zh-Hans")
	scripts = fw.UserScripts()
	if len(scripts) != 1 || scripts[0].Source != preload {
		t.Fatalf("after prefs/locale change scripts = %#v, want only preload", scripts)
	}

	// NoBridge 下桥接事件不得积压到 w.held。
	w.enqueue(message{head: []byte("test")}, true)
	w.sendTitleBar()
	w.zoomChanged()
	w.outMu.Lock()
	held := len(w.held)
	w.outMu.Unlock()
	if held != 0 {
		t.Fatalf("NoBridge held events = %d, want 0", held)
	}

	var gotProg float64
	w.Page().OnProgressChanged(func(p float64) { gotProg = p })
	fw.SetProgress(0.65)
	if gotProg != 0.65 || w.Page().EstimatedProgress() != 0.65 {
		t.Fatalf("progress callback=%v getter=%v, want 0.65", gotProg, w.Page().EstimatedProgress())
	}
}
