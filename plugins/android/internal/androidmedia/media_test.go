package androidmedia

import (
	"testing"

	"github.com/egoist/mygo/audio"
	"posse/plugins/android/internal/androidmirror"
)

func TestLocalPlaybackVolume(t *testing.T) {
	m := New(t.Context(), androidmirror.Client{}, "phone")
	defer m.Close()
	if m.volume != 100 {
		t.Fatal("initial volume is not full")
	}
	m.SetVolume(-1)
	if m.volume != 0 || m.player != nil {
		t.Fatal("volume started playback")
	}
	m.speaker = newPCMSource()
	m.player = audio.NewPlayer(m.speaker)
	global := audio.Volume()
	for _, v := range []int{140, 35, 0} {
		m.SetVolume(v)
		want := min(v, 100)
		if m.volume != want || m.player.Volume() != float64(want)/100 || audio.Volume() != global {
			t.Fatalf("volume %d affected the wrong output", v)
		}
	}
}
