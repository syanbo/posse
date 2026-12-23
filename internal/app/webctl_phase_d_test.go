package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"posse/internal/rpc"
)

func TestWebCloseDormantAndAppSelect(t *testing.T) {
	a, w, _ := webReturnTestApp(t)
	a.mainUpdate = func(fn func()) { fn() }
	w.ProjectID = "p1"
	w.Terminals = append(w.Terminals, terminalInfo{
		ID:          "t_parked",
		WorkspaceID: "w1",
		Agent:       "claude",
		Pinned:      true,
		Parked:      true,
	})
	a.indexWorkspaces()

	// 1. 创建一个休眠网页标签，验证 web.close 不会为关闭它而唤醒 WebView，且能正常关闭
	v := a.showFiles(w)
	wd := &webDoc{id: 42, url: "https://example.com", dormant: true}
	doc := &fileDoc{fileDocument: &fileDocument{path: "web:42", started: true}, web: wd}
	v.insertDoc(doc)
	if len(a.webDocs(w)) != 1 {
		t.Fatalf("expected 1 web doc, got %d", len(a.webDocs(w)))
	}

	raw, _ := json.Marshal(map[string]any{"workspace": "w1", "tab": 42})
	res, err := a.webClose(context.Background(), raw)
	if err != nil {
		t.Fatalf("webClose: %v", err)
	}
	if m := res.(map[string]any); m["closed"] != 42 || m["workspace"] != "w1" {
		t.Fatalf("unexpected webClose result: %+v", m)
	}
	if len(a.webDocs(w)) != 0 {
		t.Fatalf("expected 0 web docs after close, got %d", len(a.webDocs(w)))
	}

	// 2. app.select 拒绝隐式唤醒 parked 终端
	parkedRaw, _ := json.Marshal(map[string]any{"terminal": "t_parked"})
	_, err = a.ctlSelect(context.Background(), parkedRaw)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
		t.Fatalf("expected CodeConflict for parked terminal, got %v", err)
	}

	// 3. app.select 正常选中运行中终端并打开 files 面板
	selRaw, _ := json.Marshal(map[string]any{"terminal": "t1", "panel": "files"})
	selRes, err := a.ctlSelect(context.Background(), selRaw)
	if err != nil {
		t.Fatalf("ctlSelect: %v", err)
	}
	sr := selRes.(appSelectResult)
	if sr.Workspace != "w1" || sr.Terminal != "t1" || sr.Panel != "files" {
		t.Fatalf("unexpected select result: %+v", sr)
	}
	if a.selected != "w1" || a.activeTerm["w1"] != "t1" {
		t.Fatalf("app state mismatch: selected=%q activeTerm=%q", a.selected, a.activeTerm["w1"])
	}

	// 4. 屏保激活时 web.focus 与 app.select 必须返回 permission_denied
	a.screenSaver.active = true
	_, err = a.ctlSelect(context.Background(), selRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("expected CodePermissionDenied when screen saver active (select), got %v", err)
	}
	_, err = a.webFocus(context.Background(), raw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("expected CodePermissionDenied when screen saver active (web.focus), got %v", err)
	}
}
