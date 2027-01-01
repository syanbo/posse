package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"posse/internal/agent"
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

func TestAppSelectSettingsAndConfigReload(t *testing.T) {
	a, _, _ := webReturnTestApp(t)
	a.mainUpdate = func(fn func()) { fn() }
	a.home = t.TempDir()
	a.selected = "w1"

	// 1. app.select --settings 可直达指定设置页并关闭设置窗
	rawAgent, _ := json.Marshal(map[string]any{"settings": "agent"})
	res, err := a.ctlSelect(context.Background(), rawAgent)
	if err != nil {
		t.Fatalf("ctlSelect settings=agent: %v", err)
	}
	if sr := res.(appSelectResult); sr.Settings != settingsRouteAgent {
		t.Fatalf("select result = %+v, want settings=agent", sr)
	}
	if !a.settingsOpen() || a.settingsRoute() != settingsRouteAgent {
		t.Fatalf("expected settings open on agent route, open=%v route=%q", a.settingsOpen(), a.settingsRoute())
	}

	rawClose, _ := json.Marshal(map[string]any{"settings": "close"})
	if _, err := a.ctlSelect(context.Background(), rawClose); err != nil {
		t.Fatalf("ctlSelect settings=close: %v", err)
	}
	if a.settingsOpen() {
		t.Fatal("expected settings closed after settings=close")
	}

	// 非法设置路由返回 CodeBadRequest
	rawBad, _ := json.Marshal(map[string]any{"settings": "bogus"})
	_, err = a.ctlSelect(context.Background(), rawBad)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeBadRequest {
		t.Fatalf("expected CodeBadRequest for invalid settings route, got %v", err)
	}

	// 2. config.reload 从磁盘热同步 agents.json 与 ui.json 偏好，且不回滚当前选中工作区
	if err := agent.SetPermissionMode(a.home, agent.PermissionAsk); err != nil {
		t.Fatalf("SetPermissionMode: %v", err)
	}
	if err := agent.SetHistoryRecall(a.home, true); err != nil {
		t.Fatalf("SetHistoryRecall: %v", err)
	}
	if err := agent.SetRestoreAll(a.home, true); err != nil {
		t.Fatalf("SetRestoreAll: %v", err)
	}
	if err := agent.SetDisabled(a.home, []string{"grok"}); err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	uiData := `{"defaultSessionView":"chat","autoSave":true,"autoSaveIdleSec":15,"closeNoConfirm":true,"notifyOff":true,"termCopyOnSelect":true,"termInlineImagesOff":true,"selected":"stale_ws"}`
	if err := os.WriteFile(filepath.Join(a.home, "ui.json"), []byte(uiData), 0o600); err != nil {
		t.Fatalf("write ui.json: %v", err)
	}
	beforeCardSig := a.sigs.cardModeSig().Peek()
	if _, err := a.ctlConfigReload(context.Background(), nil); err != nil {
		t.Fatalf("ctlConfigReload: %v", err)
	}
	if a.permission != agent.PermissionAsk || !a.historyRecall || !a.restoreAll || len(a.disabled) != 1 || a.disabled[0] != "grok" {
		t.Fatalf("agent settings not reloaded: perm=%q recall=%v restore=%v disabled=%v", a.permission, a.historyRecall, a.restoreAll, a.disabled)
	}
	if a.state.DefaultSessionView != sessionViewChat || !a.state.AutoSave || a.state.AutoSaveIdleSec != 15 || !a.state.CloseNoConfirm || !a.state.NotifyOff || !a.state.TermCopyOnSelect || !a.state.TermInlineImagesOff {
		t.Fatalf("ui preferences not reloaded: %+v", a.state)
	}
	if a.selected != "w1" {
		t.Fatalf("config.reload clobbered live selected workspace: got %q, want w1", a.selected)
	}
	if got := a.sigs.cardModeSig().Peek(); got <= beforeCardSig {
		t.Fatalf("config.reload changing DefaultSessionView did not bump cardModeSig: %d -> %d", beforeCardSig, got)
	}
}
