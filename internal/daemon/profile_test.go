package daemon

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/userprofile"
)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func testPNG(t *testing.T, w, h int, c color.Color) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// 只看资料不生成安装身份。
func TestProfileGetKeepsIdentity(t *testing.T) {
	d, _ := newTestDaemon(t)
	path := filepath.Join(d.cfg.Home, userprofile.FileName)
	os.Remove(path)
	if res := call(t, d.profileGet, map[string]any{}).(profileInfo); res.Name == "" {
		t.Fatalf("no default name: %+v", res)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("profile.get created the identity: %v", err)
	}
}

// 头像只收合格的图：不是 PNG/JPEG、摘要对不上的都拒绝；换头像后自动清理旧缓存。
func TestProfileAvatarValidationAndPrune(t *testing.T) {
	d, _ := newTestDaemon(t)
	if _, err := callErr(d.profileSet, map[string]any{"data": []byte("not an image")}); err == nil {
		t.Fatal("bad image accepted")
	}
	if _, err := callErr(d.profileSet, map[string]any{"name": ""}); err == nil {
		t.Fatal("empty name accepted")
	}
	img, err := userprofile.NormalizeAvatar(testPNG(t, 1000, 200, color.White))
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, _ := image.DecodeConfig(bytes.NewReader(img))
	if cfg.Width != 200 || cfg.Height != 200 {
		t.Fatalf("crop %dx%d", cfg.Width, cfg.Height)
	}
	if err := userprofile.CheckAvatar(img, "00"); err == nil {
		t.Fatal("bad sha accepted")
	}

	res1 := call(t, d.profileSet, map[string]any{"name": "Mei", "data": testPNG(t, 300, 300, color.RGBA{200, 0, 0, 255})}).(profileInfo)
	if res1.Name != "Mei" || !userprofile.HasAvatar(d.cfg.Home, res1.Avatar) {
		t.Fatalf("unexpected profile1: %+v", res1)
	}
	res2 := call(t, d.profileSet, map[string]any{"data": testPNG(t, 300, 300, color.RGBA{0, 200, 0, 255})}).(profileInfo)
	if userprofile.HasAvatar(d.cfg.Home, res1.Avatar) || !userprofile.HasAvatar(d.cfg.Home, res2.Avatar) {
		t.Fatalf("old avatar not pruned after replace: old=%s new=%s", res1.Avatar, res2.Avatar)
	}
	res3 := call(t, d.profileSet, map[string]any{"remove": true}).(profileInfo)
	if res3.Avatar != "" || userprofile.HasAvatar(d.cfg.Home, res2.Avatar) {
		t.Fatalf("avatar not removed: %+v", res3)
	}
}
