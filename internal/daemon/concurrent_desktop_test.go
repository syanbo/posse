package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/vt"
)

func TestConcurrentDesktopSessionsAndProjectOrder(t *testing.T) {
	ctx := context.Background()
	d, _ := newTestDaemon(t)
	socket := desktopServer(t, d)

	// 再加两个项目，凑齐三个供排序验证
	for _, name := range []string{"beta", "gamma"} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := rpc.Call(ctx, socket, "project.add", projectAddParams{Path: dir, Name: name}, nil); err != nil {
			t.Fatal(err)
		}
	}

	var status rpc.DesktopState
	if err := rpc.Call(ctx, socket, "desktop.status", nil, &status); err != nil {
		t.Fatal(err)
	}
	if !status.Concurrent {
		t.Fatal("expected daemon desktop.status to advertise Concurrent=true")
	}

	// 两台并发桌面端 A 和 B 同时注册，互不抢占、互不踢线
	var stA, stB rpc.DesktopState
	if err := rpc.Call(ctx, socket, "desktop.take", rpc.DesktopRequest{
		InstanceID: status.InstanceID, ClientID: "desk-mini", Label: "Mac mini", Concurrent: true,
	}, &stA); err != nil {
		t.Fatalf("take A: %v", err)
	}
	if err := rpc.Call(ctx, socket, "desktop.take", rpc.DesktopRequest{
		InstanceID: status.InstanceID, ClientID: "desk-mbp", Label: "MacBook Pro", Concurrent: true,
	}, &stB); err != nil {
		t.Fatalf("take B: %v", err)
	}
	if stA.Owner != "desk-mini" || stB.Owner != "desk-mbp" || stA.Epoch == 0 || stB.Epoch == 0 || stA.Epoch == stB.Epoch {
		t.Fatalf("unexpected concurrent states: A=%+v B=%+v", stA, stB)
	}
	idA := stA.Identity("desk-mini")
	idB := stB.Identity("desk-mbp")

	// 各自独立心跳续租都应成功
	var hbA, hbB rpc.DesktopState
	if err := rpc.Call(ctx, socket, "desktop.heartbeat", idA, &hbA); err != nil {
		t.Fatalf("heartbeat A: %v", err)
	}
	if err := rpc.Call(ctx, socket, "desktop.heartbeat", idB, &hbB); err != nil {
		t.Fatalf("heartbeat B: %v", err)
	}

	// 两端分别以相同 Sequence=1 调 desktop.call 写操作，验证序号窗口按 ClientID 独立不碰撞
	var ps []projectInfo
	if err := rpc.Call(ctx, socket, "project.list", nil, &ps); err != nil {
		t.Fatal(err)
	}
	if len(ps) < 3 {
		t.Fatalf("projects = %d", len(ps))
	}
	orderA := []string{ps[2].ID, ps[0].ID, ps[1].ID}
	rawOrderA, _ := json.Marshal(projectReorderParams{Projects: orderA})
	if err := rpc.Call(ctx, socket, "desktop.call", rpc.DesktopCall{
		Desktop: idA, Sequence: 1, Method: "project.reorder", Params: rawOrderA,
	}, nil); err != nil {
		t.Fatalf("A project.reorder: %v", err)
	}
	orderB := []string{ps[1].ID, ps[2].ID, ps[0].ID}
	rawOrderB, _ := json.Marshal(projectReorderParams{Projects: orderB})
	var gotB []projectInfo
	if err := rpc.Call(ctx, socket, "desktop.call", rpc.DesktopCall{
		Desktop: idB, Sequence: 1, Method: "project.reorder", Params: rawOrderB,
	}, &gotB); err != nil {
		t.Fatalf("B project.reorder with same seq=1: %v", err)
	}
	if len(gotB) != len(ps) || gotB[0].ID != orderB[0] || gotB[1].ID != orderB[1] || gotB[2].ID != orderB[2] {
		t.Fatalf("reordered list = %+v, want %v", gotB, orderB)
	}

	// 另一端读 project.list 直接看到同一顺序
	var listed []projectInfo
	if err := rpc.Call(ctx, socket, "desktop.call", rpc.DesktopCall{
		Desktop: idA, Method: "project.list",
	}, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != len(ps) || listed[0].ID != orderB[0] || listed[1].ID != orderB[1] || listed[2].ID != orderB[2] {
		t.Fatalf("clientA project.list = %+v, want %v", listed, orderB)
	}

	// 只读查看端调 project.reorder 应返回 CodeReadOnly
	viewer := rpc.DesktopIdentity{ClientID: "viewer-only", InstanceID: status.InstanceID, Epoch: status.Epoch}
	err := rpc.Call(ctx, socket, "desktop.call", rpc.DesktopCall{
		Desktop: viewer, Sequence: 1, Method: "project.reorder", Params: rawOrderA,
	}, nil)
	desktopErrorCode(t, err, rpc.CodeReadOnly)

	// 创建两个终端：A 和 B 打开不同终端互不影响；同开一个终端时按单终端协商尺寸且两端均可输入
	var ws []workspaceInfo
	if err := rpc.Call(ctx, socket, "workspace.list", nil, &ws); err != nil || len(ws) == 0 {
		t.Fatalf("workspace.list: %v (%d)", err, len(ws))
	}
	rawCreate, _ := json.Marshal(map[string]any{"workspace": ws[0].ID, "command": []string{"/bin/sh", "-c", "cat"}})
	var t1, t2 terminalInfo
	if err := rpc.Call(ctx, socket, "desktop.call", rpc.DesktopCall{
		Desktop: idA, Sequence: 2, Method: "terminal.create", Params: rawCreate,
	}, &t1); err != nil {
		t.Fatalf("create t1: %v", err)
	}
	if err := rpc.Call(ctx, socket, "desktop.call", rpc.DesktopCall{
		Desktop: idB, Sequence: 2, Method: "terminal.create", Params: rawCreate,
	}, &t2); err != nil {
		t.Fatalf("create t2: %v", err)
	}

	// 1. A 接 t1、B 接 t2：各自独立尺寸、均非 Held、均可应答查询
	var resA1 terminalAttachResult
	connA1, rdA1, err := rpc.Open(ctx, socket, "terminal.attach", terminalAttachParams{
		Terminal: t1.ID, Cols: 120, Rows: 40, Desktop: &idA,
	}, &resA1)
	if err != nil {
		t.Fatalf("attach A1: %v", err)
	}
	defer connA1.Close()
	if _, _, err := rpc.ReadFrame(rdA1); err != nil {
		t.Fatal(err)
	}
	if resA1.ReadOnly || resA1.Held || resA1.AnswerQueries == nil || !*resA1.AnswerQueries || resA1.Cols != 120 || resA1.Rows != 40 {
		t.Fatalf("resA1 = %+v", resA1)
	}

	var resB2 terminalAttachResult
	connB2, rdB2, err := rpc.Open(ctx, socket, "terminal.attach", terminalAttachParams{
		Terminal: t2.ID, Cols: 88, Rows: 26, Desktop: &idB,
	}, &resB2)
	if err != nil {
		t.Fatalf("attach B2: %v", err)
	}
	defer connB2.Close()
	if _, _, err := rpc.ReadFrame(rdB2); err != nil {
		t.Fatal(err)
	}
	if resB2.ReadOnly || resB2.Held || resB2.AnswerQueries == nil || !*resB2.AnswerQueries || resB2.Cols != 88 || resB2.Rows != 26 {
		t.Fatalf("resB2 = %+v", resB2)
	}

	// 2. B 也接入 t1（与 A 同看 t1）：B 拿到 ReadOnly=false（可写输入）、Held=true、AnswerQueries=false、Owner="Mac mini"
	var resB1 terminalAttachResult
	connB1, rdB1, err := rpc.Open(ctx, socket, "terminal.attach", terminalAttachParams{
		Terminal: t1.ID, Cols: 90, Rows: 28, Desktop: &idB,
	}, &resB1)
	if err != nil {
		t.Fatalf("attach B1: %v", err)
	}
	defer connB1.Close()
	if _, _, err := rpc.ReadFrame(rdB1); err != nil {
		t.Fatal(err)
	}
	if resB1.ReadOnly || !resB1.Held || resB1.AnswerQueries == nil || *resB1.AnswerQueries ||
		resB1.Cols != 120 || resB1.Rows != 40 || resB1.SizeOwnerKind != "desktop" || resB1.SizeOwnerLabel != "Mac mini" {
		t.Fatalf("resB1 = %+v", resB1)
	}

	// B 在非尺寸主权下仍能正常往 t1 写输入
	if err := rpc.WriteFrame(connB1, rpc.FrameInput, []byte("hello-from-mbp\n")); err != nil {
		t.Fatalf("B write frame failed: %v", err)
	}
	waitFor(t, "shared terminal receives B input", func() bool {
		s := d.liveSession(t1.ID)
		return s != nil && s.ContainsText("hello-from-mbp")
	})

	// 3. B 调用 terminal.reclaimSize 收回 t1 尺寸主权，t1 立刻切到 B 的 90x28；非法尺寸应被拒绝
	rawBadReclaim, _ := json.Marshal(map[string]any{"terminal": t1.ID, "cols": 50000, "rows": 50000})
	err = rpc.Call(ctx, socket, "desktop.call", rpc.DesktopCall{
		Desktop: idB, Sequence: 3, Method: "terminal.reclaimSize", Params: rawBadReclaim,
	}, nil)
	desktopErrorCode(t, err, rpc.CodeBadRequest)

	rawReclaim, _ := json.Marshal(map[string]any{"terminal": t1.ID})
	var reclaimed terminalInfo
	if err := rpc.Call(ctx, socket, "desktop.call", rpc.DesktopCall{
		Desktop: idB, Sequence: 4, Method: "terminal.reclaimSize", Params: rawReclaim,
	}, &reclaimed); err != nil {
		t.Fatalf("B reclaimSize: %v", err)
	}
	if reclaimed.Cols != 90 || reclaimed.Rows != 28 || reclaimed.SizeOwnerID != "desk-mbp" || reclaimed.SizeOwnerLabel != "MacBook Pro" {
		t.Fatalf("reclaimed = %+v", reclaimed)
	}

	// 4. desktop.status 带 clientId 能查到对应并发会话（供 reconcileTake 清理孤儿租约）
	var queriedA rpc.DesktopState
	if err := rpc.Call(ctx, socket, "desktop.status", map[string]string{"clientId": "desk-mini"}, &queriedA); err != nil {
		t.Fatalf("status by clientId: %v", err)
	}
	if queriedA.Owner != "desk-mini" || queriedA.Epoch != stA.Epoch || !queriedA.Concurrent {
		t.Fatalf("queriedA = %+v, want owner=desk-mini epoch=%d", queriedA, stA.Epoch)
	}

	// 5. 释放 A 不影响 B 的心跳和写入
	if err := rpc.Call(ctx, socket, "desktop.release", idA, nil); err != nil {
		t.Fatalf("release A: %v", err)
	}
	if err := rpc.Call(ctx, socket, "desktop.heartbeat", idB, &hbB); err != nil {
		t.Fatalf("B heartbeat failed after A released: %v", err)
	}

	// 验证 d.store.Projects 与最终排序一致
	stored, err := d.store.Projects()
	if err != nil || len(stored) != len(ps) || stored[0].ID != orderB[0] {
		t.Fatalf("stored projects = %+v, err=%v", stored, err)
	}
}

func TestWindowColorsMultiClientNoFlap(t *testing.T) {
	var w windowColors
	dark := host.Colors{Foreground: vt.RGB{R: 240, G: 240, B: 240}, Background: vt.RGB{R: 20, G: 20, B: 20}}
	light := host.Colors{Foreground: vt.RGB{R: 20, G: 20, B: 20}, Background: vt.RGB{R: 250, G: 250, B: 250}}

	if !w.reportClient("desk-a", dark) {
		t.Fatal("first report should apply")
	}
	if w.reportClient("desk-b", light) {
		t.Fatal("second concurrent client initial report should not flap colors")
	}
	for range 3 {
		if w.reportClient("desk-a", dark) || w.reportClient("desk-b", light) {
			t.Fatal("repeated unchanged reports should not flap")
		}
	}
	custom := host.Colors{Foreground: vt.RGB{R: 200, G: 200, B: 200}, Background: vt.RGB{R: 30, G: 30, B: 30}}
	if !w.reportClient("desk-b", custom) {
		t.Fatal("explicit theme change from concurrent client should apply")
	}
	if cur := w.current(); cur == nil || *cur != custom {
		t.Fatalf("current colors = %+v, want %+v", cur, custom)
	}
	// A 和 B 释放后，新单端 C 上报浅色应立即生效，不被历史条目卡死
	w.forgetClient("desk-a")
	w.forgetClient("desk-b")
	if !w.reportClient("desk-c", light) {
		t.Fatal("single remaining client after forgetClient should apply its colors")
	}
	if cur := w.current(); cur == nil || *cur != light {
		t.Fatalf("current colors after forget = %+v, want %+v", cur, light)
	}
}
