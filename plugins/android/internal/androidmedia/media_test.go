package androidmedia

import (
	"testing"

	"posse/plugins/android/internal/androidmirror"
)

func TestAndroidMediaWrapper(t *testing.T) {
	m := New(t.Context(), androidmirror.Client{}, "phone")
	defer m.Close()
	if m.Volume() != 100 {
		t.Fatalf("initial volume = %d, want 100", m.Volume())
	}
	m.SetVolume(-5)
	if m.Volume() != 0 {
		t.Fatalf("clamped volume = %d, want 0", m.Volume())
	}
	m.SetVolume(150)
	if m.Volume() != 100 {
		t.Fatalf("clamped volume = %d, want 100", m.Volume())
	}
	playing, rec := m.Status()
	if playing || rec {
		t.Fatalf("unexpected initial status playing=%v rec=%v", playing, rec)
	}
}
