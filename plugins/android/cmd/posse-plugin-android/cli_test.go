package main

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"testing"
	"time"

	"posse/internal/deviceui"
	"posse/plugins/android/internal/androidmirror"
)

func TestAndroidCLIFlagHelpers(t *testing.T) {
	if !isElementRef("e1") || !isElementRef("E42") || isElementRef("e") || isElementRef("12") || isElementRef("abc") {
		t.Fatal("isElementRef mismatch")
	}
	code, ok := parseAndroidKeyCode("back")
	if !ok || code != 4 {
		t.Fatalf("parseAndroidKeyCode(back) = %d, %v", code, ok)
	}
	if _, ok := parseAndroidKeyCode("nonexistent"); ok {
		t.Fatal("expected unknown key to fail")
	}
	x1, y1, x2, y2, ok := directionSwipeCoords("up", 1000, 2000)
	if !ok || x1 != 500 || y1 <= y2 || x2 != 500 {
		t.Fatalf("directionSwipeCoords(up) = (%d,%d)->(%d,%d) ok=%v", x1, y1, x2, y2, ok)
	}
	cond, err := parseWaitCondition("text=Submit,type=Button")
	if err != nil || cond.Text != "Submit" || cond.Type != "Button" {
		t.Fatalf("parseWaitCondition = %+v, %v", cond, err)
	}
	plain, err := parseWaitCondition("Welcome")
	if err != nil || plain.Text != "Welcome" {
		t.Fatalf("parseWaitCondition plain = %+v, %v", plain, err)
	}
	if got := escapeADBInputText("hi there & $1"); got != `hi%sthere%s\&%s\$1` {
		t.Fatalf("escapeADBInputText = %q", got)
	}
}

func TestAndroidPrefsTool(t *testing.T) {
	srv := &androidPluginServer{
		maxSize: 1280,
		fps:     60,
		bitrate: 8,
		snaps:   map[string]*deviceui.SnapshotStore{},
	}
	data, _ := json.Marshal(map[string]any{"maxSize": 1080, "fps": 30, "bitrateMbps": 6.0, "audio": true})
	res, err := srv.handlePrefsTool(deviceToolRequest{Tool: "prefs", Action: "set", Data: data})
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["maxSize"] != 1080 || m["fps"] != 30 || m["bitrateMbps"] != 6.0 || m["audio"] != true {
		t.Fatalf("unexpected prefs result: %#v", m)
	}
}

func TestSleepCtxAndObserveDarkFrameWakeTail(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := sleepCtx(ctx, 5*time.Second); err == nil {
		t.Fatal("expected canceled error from sleepCtx")
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("sleepCtx did not return promptly on canceled ctx: %v", time.Since(start))
	}

	// 亮屏静态尾帧落在 500ms 采样节流窗内时，非 normal 态必须立刻恢复为 normal，不能卡在息屏浮卡
	darkImg := image.NewRGBA(image.Rect(0, 0, 32, 32))
	brightImg := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			brightImg.SetRGBA(x, y, color.RGBA{R: 220, G: 220, B: 220, A: 255})
		}
	}
	srv := &androidPluginServer{}
	surf := &androidSurface{id: "s1", screenState: "waking"}
	t0 := time.Now()
	srv.observeDarkFrame(context.Background(), androidmirror.Client{}, surf, darkImg, t0)
	// 仅过 50ms 收到亮屏尾帧，必须突破 500ms 节流并恢复 normal
	srv.observeDarkFrame(context.Background(), androidmirror.Client{}, surf, brightImg, t0.Add(50*time.Millisecond))
	surf.stateMu.Lock()
	gotState := surf.screenState
	surf.stateMu.Unlock()
	if gotState != "normal" {
		t.Fatalf("expected screenState normal after bright wake frame within 50ms, got %q", gotState)
	}
}
