package iossim

import (
	"bytes"
	"math"
	"testing"
)

func TestClampHingeAngleAndPose(t *testing.T) {
	if got := ClampHingeAngle(math.NaN()); got != 0 {
		t.Fatalf("ClampHingeAngle(NaN) = %v, want 0", got)
	}
	if got := ClampHingeAngle(math.Inf(1)); got != 0 {
		t.Fatalf("ClampHingeAngle(+Inf) = %v, want 0", got)
	}
	if got := ClampHingeAngle(-15); got != 0 {
		t.Fatalf("ClampHingeAngle(-15) = %v, want 0", got)
	}
	if got := ClampHingeAngle(220); got != 180 {
		t.Fatalf("ClampHingeAngle(220) = %v, want 180", got)
	}

	cases := []struct {
		deg  float64
		want string
	}{
		{0, FoldPoseClosed},
		{24.9, FoldPoseClosed},
		{25, FoldPoseHalf},
		{90, FoldPoseHalf},
		{154, FoldPoseHalf},
		{154.5, FoldPoseOpen},
		{180, FoldPoseOpen},
	}
	for _, tc := range cases {
		if got := FoldPoseFromAngle(tc.deg); got != tc.want {
			t.Errorf("FoldPoseFromAngle(%v) = %q, want %q", tc.deg, got, tc.want)
		}
	}
}

func TestAngleForFoldPose(t *testing.T) {
	cases := []struct {
		in   string
		want float64
		ok   bool
	}{
		{"closed", 0, true},
		{"cover", 0, true},
		{"half", 130, true},
		{"half-open", 130, true},
		{"open", 180, true},
		{"flat", 180, true},
		{"invalid", 0, false},
	}
	for _, tc := range cases {
		got, ok := AngleForFoldPose(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("AngleForFoldPose(%q) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestFoldAxisForDisplay(t *testing.T) {
	cases := []struct {
		name string
		disp DisplayInfo
		want string
	}{
		{"outer upright", DisplayInfo{Primary: true, Orientation: "rot0"}, FoldAxisVertical},
		{"outer upside down", DisplayInfo{Primary: true, Orientation: "rot180"}, FoldAxisVertical},
		{"outer landscape left", DisplayInfo{Primary: true, Orientation: "rot90"}, FoldAxisHorizontal},
		{"outer landscape right", DisplayInfo{Primary: true, Orientation: "rot270"}, FoldAxisHorizontal},
		{"inner default landscape", DisplayInfo{Primary: false, Orientation: "rot90"}, FoldAxisVertical},
		{"inner landscape 270", DisplayInfo{Primary: false, Orientation: "rot270"}, FoldAxisVertical},
		{"inner rotated portrait", DisplayInfo{Primary: false, Orientation: "rot0"}, FoldAxisHorizontal},
		{"inner rotated portrait 180", DisplayInfo{Primary: false, Orientation: "rot180"}, FoldAxisHorizontal},
	}
	for _, tc := range cases {
		if got := FoldAxisForDisplay(tc.disp); got != tc.want {
			t.Errorf("%s: FoldAxisForDisplay(%+v) = %q, want %q", tc.name, tc.disp, got, tc.want)
		}
	}
}

func TestComputeFoldStateAndExternalSwitchCorrection(t *testing.T) {
	single := []DisplayInfo{
		{DisplayID: 1, Name: "LCD", Primary: true, Active: true, Orientation: "rot0"},
	}
	if st := ComputeFoldState(single, single[0], 90, true); st.Foldable {
		t.Fatalf("single display should not be foldable: %+v", st)
	}

	outer := DisplayInfo{DisplayID: 1, Name: "LCD", Primary: true, Orientation: "rot0"}
	inner := DisplayInfo{DisplayID: 3, Name: "LCD-1", Primary: false, Orientation: "rot90"}
	duo := []DisplayInfo{outer, inner}

	// 未追踪角度时，按当前活跃屏推导（外屏=0°，内屏=180°）。
	if st := ComputeFoldState(duo, outer, 0, false); !st.Foldable || st.Pose != FoldPoseClosed || st.Angle != 0 || st.Axis != FoldAxisVertical || st.Inner {
		t.Fatalf("untracked outer state = %+v", st)
	}
	if st := ComputeFoldState(duo, inner, 0, false); !st.Foldable || st.Pose != FoldPoseOpen || st.Angle != 180 || st.Axis != FoldAxisVertical || !st.Inner {
		t.Fatalf("untracked inner state = %+v", st)
	}

	// 内屏半折 110° 保持精确角度。
	if st := ComputeFoldState(duo, inner, 110, true); !st.Foldable || st.Pose != FoldPoseHalf || st.Angle != 110 || !st.Inner {
		t.Fatalf("tracked half state = %+v", st)
	}

	// 外部合盖使外屏亮起，即使本地仍记录 120° 也会自动回正为 0°。
	if st := ComputeFoldState(duo, outer, 120, true); st.Pose != FoldPoseClosed || st.Angle != 0 || st.Inner {
		t.Fatalf("external close correction = %+v", st)
	}

	// 外部展平使内屏亮起，即使本地仍记录 0° 也会自动回正为 180°。
	if st := ComputeFoldState(duo, inner, 0, true); st.Pose != FoldPoseOpen || st.Angle != 180 || !st.Inner {
		t.Fatalf("external open correction = %+v", st)
	}
}

func TestActiveDisplayFoldTransitions(t *testing.T) {
	// 过渡态 1：外屏 active 仍为 true 但背光已灭，内屏背光已亮（iPhone Duo 展开瞬间真实抓包）。
	openingRaw := []byte(`{
  "result": {
    "displays": [
      {"displayId":1,"uniqueId":"u-outer","name":"LCD","type":{"integrated":{}},"primary":true,"active":true,"backlightState":"off","pointScale":3,"currentOrientation":"rot0","nativeSize":[1398,2034]},
      {"displayId":3,"uniqueId":"u-inner","name":"LCD-1","type":{"integrated":{}},"primary":false,"active":false,"backlightState":"activeOn","pointScale":3,"currentOrientation":"rot90","nativeSize":[2007,2853]}
    ]
  }
}`)
	displays, err := parseDevicectlDisplays(openingRaw)
	if err != nil {
		t.Fatalf("parseDevicectlDisplays(opening): %v", err)
	}
	if !IsFoldableDisplays(displays) {
		t.Fatalf("expected foldable displays: %+v", displays)
	}
	act, ok := ActiveDisplay(displays)
	if !ok || act.DisplayID != 3 || act.Name != "LCD-1" {
		t.Fatalf("ActiveDisplay(opening) = (%+v, %v), want LCD-1 (id=3)", act, ok)
	}

	// 过渡态 2：合盖后外屏 active=true 且背光亮，内屏背光标志尚未清零，应优先选外屏。
	closingRaw := []byte(`{
  "result": {
    "displays": [
      {"displayId":1,"uniqueId":"u-outer","name":"LCD","primary":true,"active":true,"backlightState":"activeOn","pointScale":3,"currentOrientation":"rot0","nativeSize":[1398,2034]},
      {"displayId":3,"uniqueId":"u-inner","name":"LCD-1","primary":false,"active":false,"backlightState":"activeOn","pointScale":3,"currentOrientation":"rot90","nativeSize":[2007,2853]}
    ]
  }
}`)
	displays2, err := parseDevicectlDisplays(closingRaw)
	if err != nil {
		t.Fatalf("parseDevicectlDisplays(closing): %v", err)
	}
	act2, ok := ActiveDisplay(displays2)
	if !ok || act2.DisplayID != 1 || act2.Name != "LCD" {
		t.Fatalf("ActiveDisplay(closing) = (%+v, %v), want LCD (id=1)", act2, ok)
	}
}

func TestBuildDTUHIDVendorDefinedWire(t *testing.T) {
	payload := []byte{0x01, 0x02, 0x03, 0x04}
	env := buildDTUHIDVendorDefinedWire(HingeUsagePage, HingeUsage, HingeVersion, payload)
	if env.MessageType != dtuhidMsgVendorDefined {
		t.Fatalf("MessageType = %q, want %q", env.MessageType, dtuhidMsgVendorDefined)
	}
	if env.IsBarrier {
		t.Fatalf("IsBarrier = true, want false")
	}
	if env.FeatureIdentifier != dtuhidServiceVendorDefined {
		t.Fatalf("FeatureIdentifier = %q, want %q", env.FeatureIdentifier, dtuhidServiceVendorDefined)
	}
	fields := map[string]wireField{}
	for _, f := range env.Payload {
		fields[f.Key] = f
	}
	if got := fields["usagePage"]; got.Kind != wireUint64 || got.U64 != uint64(HingeUsagePage) {
		t.Fatalf("usagePage = %+v", got)
	}
	if got := fields["usage"]; got.Kind != wireUint64 || got.U64 != uint64(HingeUsage) {
		t.Fatalf("usage = %+v", got)
	}
	if got := fields["version"]; got.Kind != wireUint64 || got.U64 != uint64(HingeVersion) {
		t.Fatalf("version = %+v", got)
	}
	if got := fields["data"]; got.Kind != wireBytes || !bytes.Equal(got.Bytes, payload) {
		t.Fatalf("data = %+v", got)
	}
}

func TestFoldOrientationHelpers(t *testing.T) {
	// 内屏原生方向与物理竖屏相差 90°：rot90 -> 0(portrait), rot180 -> 1(landscape-right), rot270 -> 2(pud), rot0 -> 3(landscape-left)
	if got := FoldOrientIndexFromDisplay(DisplayInfo{Primary: false, Orientation: "rot90"}); got != 0 {
		t.Fatalf("inner rot90 idx = %d, want 0", got)
	}
	if got := FoldOrientIndexFromDisplay(DisplayInfo{Primary: false, Orientation: "rot180"}); got != 1 {
		t.Fatalf("inner rot180 idx = %d, want 1", got)
	}
	if got := FoldOrientIndexFromDisplay(DisplayInfo{Primary: false, Orientation: "rot270"}); got != 2 {
		t.Fatalf("inner rot270 idx = %d, want 2", got)
	}
	if got := FoldOrientIndexFromDisplay(DisplayInfo{Primary: false, Orientation: "rot0"}); got != 3 {
		t.Fatalf("inner rot0 idx = %d, want 3", got)
	}

	// 内屏顺时针旋转走完整 4 步（不跳过 pud）
	idx, val, ok := StepFoldOrientation(0, "right", false)
	if !ok || idx != 1 || val != "landscape-right" {
		t.Fatalf("step 0 right = (%d, %q, %v)", idx, val, ok)
	}
	idx, val, ok = StepFoldOrientation(1, "right", false)
	if !ok || idx != 2 || val != "pud" {
		t.Fatalf("step 1 right (inner) = (%d, %q, %v)", idx, val, ok)
	}

	// 外屏合盖顺时针跳过 pud，保证每次点击都产生可见旋转
	idx, val, ok = StepFoldOrientation(1, "right", true)
	if !ok || idx != 3 || val != "landscape-left" {
		t.Fatalf("step 1 right (cover) = (%d, %q, %v)", idx, val, ok)
	}
	idx, val, ok = StepFoldOrientation(3, "left", true)
	if !ok || idx != 1 || val != "landscape-right" {
		t.Fatalf("step 3 left (cover) = (%d, %q, %v)", idx, val, ok)
	}

	if i, v, ok := FoldOrientationValue("landscapeRight"); !ok || i != 1 || v != "landscape-right" {
		t.Fatalf("FoldOrientationValue(landscapeRight) = (%d, %q, %v)", i, v, ok)
	}
}
