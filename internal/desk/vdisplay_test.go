package desk

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestSelectMatchingDisplayModeHiDPIAndRefresh(t *testing.T) {
	candidates := []DisplayModeSpec{
		{ID: 1, Width: 1728, Height: 1117, PixelWidth: 1728, PixelHeight: 1117, RefreshRate: 60, Usable: true},
		{ID: 2, Width: 1728, Height: 1117, PixelWidth: 3456, PixelHeight: 2234, RefreshRate: 60, Usable: true},
		{ID: 3, Width: 1728, Height: 1117, PixelWidth: 3456, PixelHeight: 2234, RefreshRate: 120, Usable: true},
		{ID: 4, Width: 1728, Height: 1117, PixelWidth: 3456, PixelHeight: 2234, RefreshRate: 120, Usable: false},
	}
	got, ok := SelectMatchingDisplayMode(candidates, 1728, 1117, true, 120)
	if !ok || got.ID != 3 {
		t.Fatalf("got (%+v, %v), want ID=3", got, ok)
	}
	got, ok = SelectMatchingDisplayMode(candidates, 1728, 1117, true, 60)
	if !ok || got.ID != 2 {
		t.Fatalf("got (%+v, %v), want ID=2", got, ok)
	}
	got, ok = SelectMatchingDisplayMode(candidates, 1728, 1117, false, 60)
	if !ok || got.ID != 1 {
		t.Fatalf("got (%+v, %v), want ID=1", got, ok)
	}
}

func TestDisplayRestoreStoreAndOnlyIfUnchanged(t *testing.T) {
	dir := t.TempDir()
	store := NewDisplayRestoreStore(dir)
	orig := DisplayModeSpec{ID: 10, Width: 2560, Height: 1440, PixelWidth: 5120, PixelHeight: 2880, RefreshRate: 60}
	applied1 := DisplayModeSpec{ID: 11, Width: 1728, Height: 1117, PixelWidth: 3456, PixelHeight: 2234, RefreshRate: 60}
	applied2 := DisplayModeSpec{ID: 12, Width: 1512, Height: 982, PixelWidth: 3024, PixelHeight: 1964, RefreshRate: 60}
	manual := DisplayModeSpec{ID: 13, Width: 1920, Height: 1080, PixelWidth: 3840, PixelHeight: 2160, RefreshRate: 60}

	if err := store.Record("uuid-1", orig, applied1); err != nil {
		t.Fatalf("Record 1: %v", err)
	}
	// 第二次 Match 必须保留最初的 Original，不覆盖成 applied1。
	if err := store.Record("uuid-1", applied1, applied2); err != nil {
		t.Fatalf("Record 2: %v", err)
	}
	gotOrig, gotApplied, ok := store.Get("uuid-1")
	if !ok || !gotOrig.Matches(orig) || !gotApplied.Matches(applied2) {
		t.Fatalf("Get = (%+v, %+v, %v)", gotOrig, gotApplied, ok)
	}

	if !ShouldRestore(applied2, gotOrig, gotApplied, true) {
		t.Fatal("ShouldRestore should be true when current matches applied")
	}
	if ShouldRestore(manual, gotOrig, gotApplied, true) {
		t.Fatal("ShouldRestore must be false when user manually changed mode")
	}
	if !ShouldRestore(manual, gotOrig, gotApplied, false) {
		t.Fatal("ShouldRestore should be true when onlyIfUnchanged is false")
	}

	if err := store.Clear("uuid-1"); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if _, _, ok := NewDisplayRestoreStore(filepath.Clean(dir)).Get("uuid-1"); ok {
		t.Fatal("entry still present after Clear")
	}
}

func TestVirtualDisplaySpecValidationAndMoveFrame(t *testing.T) {
	if err := (VirtualDisplaySpec{}).Validate(); err != nil {
		t.Fatalf("destroy spec should validate: %v", err)
	}
	spec := VirtualDisplaySpec{Width: 480, Height: 1040, HiDPI: true, RefreshRate: 120, Primary: true}
	if err := spec.Validate(); err != nil {
		t.Fatalf("120Hz virtual spec should validate: %v", err)
	}
	if got := spec.NormalizedRefreshRate(); got != 120 {
		t.Fatalf("NormalizedRefreshRate = %v, want 120", got)
	}
	if got := (VirtualDisplaySpec{Width: 480, Height: 1040}).NormalizedRefreshRate(); got != 60 {
		t.Fatalf("default NormalizedRefreshRate = %v, want 60", got)
	}
	if err := (VirtualDisplaySpec{Width: 480, Height: 1040, RefreshRate: 240}).Validate(); err == nil {
		t.Fatal("expected error for 240Hz refresh rate")
	}
	if err := (VirtualDisplaySpec{Width: 480, Height: 1040, RefreshRate: 15}).Validate(); err == nil {
		t.Fatal("expected error for 15Hz refresh rate")
	}

	// Control 编码往返校验：CtrlVirtualDisplay（含 RefreshRate/Primary）与 CtrlMoveActiveWindow
	var buf bytes.Buffer
	if err := WriteControl(&buf, Control{Kind: CtrlVirtualDisplay, VirtualDisplay: &spec}); err != nil {
		t.Fatalf("WriteControl virtual: %v", err)
	}
	if err := WriteControl(&buf, Control{Kind: CtrlMoveActiveWindow}); err != nil {
		t.Fatalf("WriteControl moveActiveWindow: %v", err)
	}
	c1, err := ReadControl(&buf)
	if err != nil || c1.Kind != CtrlVirtualDisplay || c1.VirtualDisplay == nil ||
		c1.VirtualDisplay.RefreshRate != 120 || !c1.VirtualDisplay.Primary {
		t.Fatalf("ReadControl virtual = (%+v, %v)", c1, err)
	}
	c2, err := ReadControl(&buf)
	if err != nil || c2.Kind != CtrlMoveActiveWindow || c2.Window != 0 {
		t.Fatalf("ReadControl moveActiveWindow = (%+v, %v)", c2, err)
	}
	if err := WriteControl(&buf, Control{Kind: CtrlMoveActiveWindow, Window: 8899}); err != nil {
		t.Fatalf("WriteControl moveActiveWindow(8899): %v", err)
	}
	c3, err := ReadControl(&buf)
	if err != nil || c3.Kind != CtrlMoveActiveWindow || c3.Window != 8899 {
		t.Fatalf("ReadControl moveActiveWindow(8899) = (%+v, %v)", c3, err)
	}

	// KindMoveWindowResult 帧往返校验
	var fbuf bytes.Buffer
	wantRes := MoveWindowResult{OK: true, Window: 8899, App: "Simulator"}
	rawRes, _ := json.Marshal(wantRes)
	if err := WriteFrame(&fbuf, Frame{Kind: KindMoveWindowResult, Payload: rawRes}); err != nil {
		t.Fatalf("WriteFrame moveWindowResult: %v", err)
	}
	gotFrame, err := ReadFrame(&fbuf)
	if err != nil || gotFrame.Kind != KindMoveWindowResult {
		t.Fatalf("ReadFrame moveWindowResult = (%+v, %v)", gotFrame, err)
	}
	var gotRes MoveWindowResult
	if err := json.Unmarshal(gotFrame.Payload, &gotRes); err != nil || gotRes != wantRes {
		t.Fatalf("Unmarshal moveWindowResult = (%+v, %v), want %+v", gotRes, err, wantRes)
	}

	// ComputeMovedWindowFrame：超宽超高窗口应收敛到虚拟屏内部并避开顶部菜单栏
	x, y, w, h := ComputeMovedWindowFrame(1920, 0, 480, 1040, 1600, 1200)
	if x < 1920 || y < 28 || w > 480 || h > 1040-28 {
		t.Fatalf("clamped frame out of bounds: (%v, %v, %v, %v)", x, y, w, h)
	}
	// 小窗口应居中放置
	cx, cy, cw, ch := ComputeMovedWindowFrame(0, 0, 500, 900, 300, 400)
	if cw != 300 || ch != 400 || cx != 100 || cy < 28 {
		t.Fatalf("centered frame unexpected: (%v, %v, %v, %v)", cx, cy, cw, ch)
	}

	// 多屏 Primary 排布：无论虚拟屏竖屏（480）还是横屏旋转（1040），所有物理屏均应整体平移不重叠
	orig := []DisplayOrigin{
		{ID: 1, X: 0, Y: 0, Width: 1512},
		{ID: 2, X: -1920, Y: 100, Width: 1920},
	}
	shiftedPortrait := ComputePrimaryShiftOrigins(480, orig)
	if shiftedPortrait[0].X != 480+1920 || shiftedPortrait[1].X != 480 || shiftedPortrait[1].Y != 100 {
		t.Fatalf("shiftedPortrait = %+v", shiftedPortrait)
	}
	shiftedLandscape := ComputePrimaryShiftOrigins(1040, orig)
	if shiftedLandscape[0].X != 1040+1920 || shiftedLandscape[1].X != 1040 {
		t.Fatalf("shiftedLandscape = %+v", shiftedLandscape)
	}
	// 取消主屏时虚拟屏应放在全部物理屏最右侧，而非硬编码 1440
	if rightX := ComputeNonPrimaryVirtualX(orig); rightX != 1512 {
		t.Fatalf("ComputeNonPrimaryVirtualX = %d, want 1512", rightX)
	}
}
