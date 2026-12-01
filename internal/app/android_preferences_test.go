package app

import (
	"image"
	"testing"
	"time"
)

func TestAndroidDeviceSettingsInheritIndependently(t *testing.T) {
	a := &app{}
	rate, vol, fps := 0.5, 40, 30
	a.saveAndroidPreference("", androidPreference{Rate: &rate, Volume: &vol})
	before := a.state.AndroidMirrors
	a.saveAndroidPreference("test", androidPreference{FPS: &fps})
	want := resolveAndroidPreference(a.state.AndroidMirrors, "test")
	if want.quality() != (androidQuality{1280, 30, .5}) || *want.Volume != 40 || want.quality().options().BitRate != 500000 {
		t.Fatal("per-device inheritance failed")
	}
	if len(before) != 1 {
		t.Fatal("changed in-flight preferences snapshot")
	}
	a.saveAndroidPreference("test", androidPreference{})
	if *resolveAndroidPreference(a.state.AndroidMirrors, "test").FPS != 60 {
		t.Fatal("clearing device settings did not restore global defaults")
	}
}
func TestAndroidRecordingFeedbackPreservesLiveFrame(t *testing.T) {
	im := image.NewRGBA(image.Rect(0, 0, 40, 60))
	m := androidTouchMark{point: image.Pt(18, 30), size: im.Bounds().Size(), generation: 2}
	got := m.recordFrame(im)
	if got == im || got.RGBAAt(22, 30).R != 255 || im.RGBAAt(22, 30).R != 0 {
		t.Fatal("recording overlay mutated or omitted")
	}
	now := time.Now()
	m.until = now.Add(-time.Second)
	if m.visible(2, now) || m.visible(3, now) {
		t.Fatal("stale feedback visible")
	}
}
