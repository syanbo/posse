package term

import (
	"testing"
	"time"
)

func TestAttachDesktopMultiClientSizing(t *testing.T) {
	tm, err := Start(Options{
		ID:      "t_multi",
		Command: []string{"/bin/sh", "-c", "sleep 30"},
		Cols:    80,
		Rows:    24,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)

	// 桌面 A 先接入：成为主权端，驱动尺寸并负责查询应答
	_, subA, gcA, grA, heldA, ansA, ownerA := tm.AttachDesktop(DesktopClient{Key: "mini", Label: "Mac mini"}, 120, 40)
	if heldA || !ansA || gcA != 120 || grA != 40 {
		t.Fatalf("client A: %dx%d held=%v ans=%v, want 120x40 false true", gcA, grA, heldA, ansA)
	}
	if ownerA.Kind != "desktop" || ownerA.Key != "mini" || ownerA.Label != "Mac mini" {
		t.Fatalf("ownerA = %+v", ownerA)
	}
	if c, r := tm.Size(); c != 120 || r != 40 {
		t.Fatalf("size after A attach = %dx%d, want 120x40", c, r)
	}

	// 桌面 B 后接入同一终端：不改 PTY 尺寸，标记 held=true 且不应答查询
	_, subB, gcB, grB, heldB, ansB, ownerB := tm.AttachDesktop(DesktopClient{Key: "mbp", Label: "MacBook Pro"}, 90, 30)
	if !heldB || ansB || gcB != 120 || grB != 40 {
		t.Fatalf("client B: %dx%d held=%v ans=%v, want 120x40 true false", gcB, grB, heldB, ansB)
	}
	if ownerB.Kind != "desktop" || ownerB.Key != "mini" || ownerB.Label != "Mac mini" {
		t.Fatalf("ownerB = %+v", ownerB)
	}

	// 非主权端 B 调整尺寸只记期望，不改 PTY，也不踢 A
	tm.ResizeDesktop("mbp", 96, 32)
	if c, r := tm.Size(); c != 120 || r != 40 {
		t.Fatalf("size after B resize = %dx%d, want 120x40", c, r)
	}
	if subA.Kicked() {
		t.Fatal("non-owner resize should not kick owner A")
	}

	// B 显式收回尺寸主权：PTY 切到 B 记录的 96x32，并踢掉 A 与 B 重连刷新状态
	tm.ReclaimSizeBy(DesktopClient{Key: "mbp", Label: "MacBook Pro"}, 0, 0)
	if c, r := tm.Size(); c != 96 || r != 32 {
		t.Fatalf("size after B reclaim = %dx%d, want 96x32", c, r)
	}
	if !subA.Kicked() || !subB.Kicked() {
		t.Fatalf("expected both subs kicked on reclaim: A=%v B=%v", subA.Kicked(), subB.Kicked())
	}
	tm.Detach(subA)
	tm.Detach(subB)

	// 双方重连：B 现在是主权端，A 变成非主权端
	_, subB2, _, _, heldB2, ansB2, ownerB2 := tm.AttachDesktop(DesktopClient{Key: "mbp", Label: "MacBook Pro"}, 96, 32)
	if heldB2 || !ansB2 || ownerB2.Key != "mbp" {
		t.Fatalf("B reattach: held=%v ans=%v owner=%+v", heldB2, ansB2, ownerB2)
	}
	_, subA2, _, _, heldA2, ansA2, ownerA2 := tm.AttachDesktop(DesktopClient{Key: "mini", Label: "Mac mini"}, 130, 42)
	if !heldA2 || ansA2 || ownerA2.Key != "mbp" || ownerA2.Label != "MacBook Pro" {
		t.Fatalf("A reattach: held=%v ans=%v owner=%+v", heldA2, ansA2, ownerA2)
	}

	// B 断开连接：主权自动交接给仍在看的 A，并按 A 的期望尺寸 130x42 重排且踢 A 重连
	tm.Detach(subB2)
	if c, r := tm.Size(); c != 130 || r != 42 {
		t.Fatalf("size after B detach = %dx%d, want 130x42", c, r)
	}
	if !subA2.Kicked() {
		t.Fatal("expected A kicked to upgrade to owner after B detached")
	}
	if got := tm.SizeOwner(); got.Key != "mini" {
		t.Fatalf("owner after B detach = %+v, want mini", got)
	}
	tm.Detach(subA2)

	// A 重连后拿到主权，再正常退出时主权清空
	_, subA3, _, _, heldA3, ansA3, ownerA3 := tm.AttachDesktop(DesktopClient{Key: "mini", Label: "Mac mini"}, 130, 42)
	if heldA3 || !ansA3 || ownerA3.Key != "mini" {
		t.Fatalf("A upgrade reattach: held=%v ans=%v owner=%+v", heldA3, ansA3, ownerA3)
	}
	tm.Detach(subA3)
	if got := tm.SizeOwner(); got.Kind != "" {
		t.Fatalf("owner after all detach = %+v, want empty", got)
	}
}

func TestAttachDesktopKickedOwnerGraceTimeoutHandoff(t *testing.T) {
	orig := deskOwnerGrace
	deskOwnerGrace = 40 * time.Millisecond
	t.Cleanup(func() { deskOwnerGrace = orig })

	tm, err := Start(Options{
		ID:      "t_grace",
		Command: []string{"/bin/sh", "-c", "sleep 30"},
		Cols:    80,
		Rows:    24,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)

	_, subA, _, _, _, _, _ := tm.AttachDesktop(DesktopClient{Key: "mini", Label: "Mac mini"}, 120, 40)
	_, subB, _, _, _, _, _ := tm.AttachDesktop(DesktopClient{Key: "mbp", Label: "MacBook Pro"}, 92, 28)

	// 手机占尺寸踢掉 A 和 B；B 随后重连，而 A 掉线不再重连
	tm.HoldSize("phone", 60, 20)
	tm.Detach(subA)
	tm.Detach(subB)
	tm.ReleaseSize("phone")

	// B 重连时宽限期尚未结束，先拿到 B 的连接；宽限期到期后应自动把主权交接给 B，避免 A 成为永久幽灵主权
	_, subB2, _, _, _, _, _ := tm.AttachDesktop(DesktopClient{Key: "mbp", Label: "MacBook Pro"}, 92, 28)
	defer tm.Detach(subB2)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if tm.SizeOwner().Key == "mbp" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := tm.SizeOwner(); got.Key != "mbp" {
		t.Fatalf("expected ghost owner mini to hand off to mbp after grace, got %+v", got)
	}
	if c, r := tm.Size(); c != 92 || r != 28 {
		t.Fatalf("size after grace handoff = %dx%d, want 92x28", c, r)
	}
}
