package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"posse/internal/buildinfo"
)

// 自动更新按 mygo.json 的 version 比较新旧，CLI 和设置页显示的是 Version：发布前两处要一起改。
func TestVersionMatchesPackage(t *testing.T) {
	b, err := os.ReadFile("../../mygo.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Version != buildinfo.Version {
		t.Fatalf("mygo.json version %q, buildinfo.Version %q", cfg.Version, buildinfo.Version)
	}
	if Version != buildinfo.Version {
		t.Fatalf("daemon.Version %q != buildinfo.Version %q", Version, buildinfo.Version)
	}
}

// TestMacOSAudioVideoPermissionsDeclared 确保 macOS 正式包与开发包均声明相机与麦克风用途描述及
// Hardened Runtime entitlements，避免通过 Posse 终端拉起的音视频开发应用被 TCC 拒绝或强杀。
func TestMacOSAudioVideoPermissionsDeclared(t *testing.T) {
	b, err := os.ReadFile("../../mygo.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		MacOS struct {
			Entitlements string         `json:"entitlements"`
			InfoPlist    map[string]any `json:"infoPlist"`
		} `json:"macos"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"NSCameraUsageDescription", "NSMicrophoneUsageDescription"} {
		v, _ := cfg.MacOS.InfoPlist[key].(string)
		if strings.TrimSpace(v) == "" {
			t.Fatalf("mygo.json macos.infoPlist missing non-empty %s", key)
		}
	}
	if strings.TrimSpace(cfg.MacOS.Entitlements) == "" {
		t.Fatal("mygo.json macos.entitlements must be set")
	}
	entBytes, err := os.ReadFile(filepath.Join("../..", cfg.MacOS.Entitlements))
	if err != nil {
		t.Fatalf("read entitlements %q: %v", cfg.MacOS.Entitlements, err)
	}
	ent := string(entBytes)
	for _, key := range []string{"com.apple.security.device.camera", "com.apple.security.device.audio-input"} {
		if !strings.Contains(ent, "<key>"+key+"</key>") {
			t.Fatalf("%s missing entitlement %s", cfg.MacOS.Entitlements, key)
		}
	}
}
