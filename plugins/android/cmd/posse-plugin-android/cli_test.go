package main

import (
	"encoding/json"
	"testing"

	"posse/internal/deviceui"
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
