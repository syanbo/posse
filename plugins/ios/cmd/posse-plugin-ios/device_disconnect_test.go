package main

import (
	"context"
	"encoding/json"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"posse/internal/deviceui"
	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iossim"
)

type fakeLogStream struct {
	closed atomic.Bool
}

func (f *fakeLogStream) ProcessFilter() string { return "" }
func (f *fakeLogStream) Close()                { f.closed.Store(true) }

func TestIOSReleaseDeviceResourcesClearsOnlyTarget(t *testing.T) {
	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()

	log1 := &fakeLogStream{}
	log2 := &fakeLogStream{}

	srv := &iosPluginServer{
		surfaces: map[string]*iosSurface{
			"ios_1": {
				id:        "ios_1",
				udid:      "00008140-0011223344556677",
				ctx:       ctx1,
				cancel:    cancel1,
				lastFrame: image.NewRGBA(image.Rect(0, 0, 8, 8)),
			},
			"ios_2": {
				id:        "ios_2",
				udid:      "SIM-OTHER-UDID",
				ctx:       ctx2,
				cancel:    cancel2,
				lastFrame: image.NewRGBA(image.Rect(0, 0, 8, 8)),
			},
		},
		snaps: map[string]*deviceui.SnapshotStore{
			"000081400011223344556677": {},
			"SIM-OTHER-UDID":           {},
		},
		simEnv: map[string]simEnvState{
			"00008140-0011223344556677": {StatusClean: true},
			"SIM-OTHER-UDID":            {StatusClean: true},
		},
		logStreams: map[string]logStreamHandle{
			"000081400011223344556677": log1,
			"SIM-OTHER-UDID":           log2,
		},
		recorders:       map[string]*iosRecorder{},
		recByID:         map[string]*iosRecorder{},
		disconnectedUSB: map[string]bool{},
	}

	surf1 := srv.surfaces["ios_1"]
	srv.releaseDeviceResources("00008140-0011223344556677")

	if _, ok := srv.surfaces["ios_1"]; ok {
		t.Fatal("expected target surface ios_1 to be closed and removed")
	}
	if _, ok := srv.surfaces["ios_2"]; !ok {
		t.Fatal("expected unrelated surface ios_2 to remain open")
	}
	if ctx1.Err() == nil {
		t.Fatal("expected target surface context to be canceled")
	}
	if ctx2.Err() != nil {
		t.Fatal("expected unrelated surface context to remain active")
	}
	if surf1.lastFrame != nil {
		t.Fatal("expected target surface lastFrame to be cleared")
	}
	if !log1.closed.Load() {
		t.Fatal("expected target logStream to be closed")
	}
	if log2.closed.Load() {
		t.Fatal("expected unrelated logStream to remain open")
	}
	if _, ok := srv.snaps["000081400011223344556677"]; ok {
		t.Fatal("expected target snapshot cache to be deleted")
	}
	if _, ok := srv.snaps["SIM-OTHER-UDID"]; !ok {
		t.Fatal("expected unrelated snapshot cache to remain")
	}
	if _, ok := srv.simEnv["00008140-0011223344556677"]; ok {
		t.Fatal("expected target simEnv state to be deleted")
	}
	if _, ok := srv.simEnv["SIM-OTHER-UDID"]; !ok {
		t.Fatal("expected unrelated simEnv state to remain")
	}
}

func TestIOSUSBDisconnectConnectAndPrune(t *testing.T) {
	srv := &iosPluginServer{
		surfaces:        map[string]*iosSurface{},
		snaps:           map[string]*deviceui.SnapshotStore{},
		logStreams:      map[string]logStreamHandle{},
		simEnv:          map[string]simEnvState{},
		recorders:       map[string]*iosRecorder{},
		recByID:         map[string]*iosRecorder{},
		disconnectedUSB: map[string]bool{},
	}

	udid := "00008140-0011223344556677"
	srv.setUSBDisconnected(udid, true)
	if !srv.isUSBDisconnected("000081400011223344556677") {
		t.Fatal("expected normalized UDID lookup to report disconnected")
	}

	// 设备仍插着线时，prune 保留断开标记
	srv.pruneDisconnectedUSB([]iosdevice.Device{{UDID: udid}})
	if !srv.isUSBDisconnected(udid) {
		t.Fatal("expected disconnected flag to persist while USB cable stays attached")
	}

	// 设备拔出后，prune 自动清除标记以便再次插线时恢复在线
	srv.pruneDisconnectedUSB(nil)
	if srv.isUSBDisconnected(udid) {
		t.Fatal("expected disconnected flag to clear after physical unplug")
	}

	// handleDeviceConnect 清除断开标记并校验空参数
	srv.setUSBDisconnected(udid, true)
	if _, err := srv.handleDeviceConnect(context.Background(), json.RawMessage(`{"deviceId":"`+udid+`"}`)); err != nil {
		t.Fatalf("handleDeviceConnect: %v", err)
	}
	if srv.isUSBDisconnected(udid) {
		t.Fatal("expected handleDeviceConnect to clear disconnected flag")
	}
	if _, err := srv.handleDeviceConnect(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error for empty handleDeviceConnect payload")
	}
	if _, err := srv.handleDeviceDisconnect(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error for empty handleDeviceDisconnect payload")
	}
	if _, err := srv.handleDeviceShutdown(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error for empty handleDeviceShutdown payload")
	}
}

func TestParseLaunchdSimUDIDAndSurfaceMemory(t *testing.T) {
	udid := parseLaunchdSimUDID([]string{
		"launchd_sim",
		"/Users/tester/Library/Developer/CoreSimulator/Devices/B6EB7CA7-92C7-480B-AA5E-6B74CFAF57D1/data/var/run/launchd_bootstrap.plist",
	})
	if udid != "B6EB7CA7-92C7-480B-AA5E-6B74CFAF57D1" {
		t.Fatalf("parseLaunchdSimUDID = %q, want B6EB7CA7-92C7-480B-AA5E-6B74CFAF57D1", udid)
	}
	if got := parseLaunchdSimUDID([]string{"launchd_sim", "/tmp/other.plist"}); got != "" {
		t.Fatalf("unexpected UDID %q", got)
	}

	srv := &iosPluginServer{
		surfaces: map[string]*iosSurface{
			"ios_1": {
				id:        "ios_1",
				udid:      "00008140-0011223344556677",
				lastFrame: image.NewRGBA(image.Rect(0, 0, 100, 100)),
			},
		},
	}
	if got := srv.deviceSurfaceMemoryBytes("000081400011223344556677"); got != 100*100*4 {
		t.Fatalf("deviceSurfaceMemoryBytes = %d, want %d", got, 100*100*4)
	}
}

func makeFakeSimctlForHoldTests(t *testing.T, simUDID, simName, state string) (iossim.Toolchain, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fake simctl test requires unix")
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "simctl-calls.log")
	listJSON := `{"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-27-2":[{"udid":"` + simUDID + `","name":"` + simName + `","state":"` + state + `","isAvailable":true}]}}`
	fakeSimctl := filepath.Join(dir, "fake-simctl")
	script := `#!/bin/sh
set -e
if [ "$1" = "list" ] && [ "$2" = "devices" ]; then
  printf '%s\n' '` + listJSON + `'
  exit 0
fi
printf '%s\n' "$*" >> "` + logPath + `"
`
	if err := os.WriteFile(fakeSimctl, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return iossim.Toolchain{SimctlPath: fakeSimctl}, logPath
}

func TestCLIExecHoldEnforcement(t *testing.T) {
	const (
		simUDID       = "B5FE03A4-8473-4725-87ED-3A03895C5F9E"
		simCompactLow = "b5fe03a48473472587ed3a03895c5f9e"
		otherSimUDID  = "11111111-2222-3333-4444-555555555555"
		simName       = "iPhone 16 Pro"
		physUDID      = "00008140-0011223344556677"
		physName      = "Test iPhone"
	)
	tc, callLog := makeFakeSimctlForHoldTests(t, simUDID, simName, "Booted")

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	srv := &iosPluginServer{
		surfaces: map[string]*iosSurface{
			"ios_1": {id: "ios_1", udid: simUDID, ctx: ctx1, cancel: cancel1},
		},
		snaps:           map[string]*deviceui.SnapshotStore{},
		logStreams:      map[string]logStreamHandle{},
		simEnv:          map[string]simEnvState{},
		recorders:       map[string]*iosRecorder{},
		recByID:         map[string]*iosRecorder{},
		disconnectedUSB: map[string]bool{},
		discoverToolchainFn: func() (iossim.Toolchain, error) {
			return tc, nil
		},
		listUSBDevicesFn: func(context.Context) ([]iosdevice.Device, error) {
			return []iosdevice.Device{{UDID: physUDID, Name: physName}}, nil
		},
	}

	// checkSimTargetHold 覆盖 booted / all / 模拟器名 / 无连字符 UDID / 未知别名，并放行非 Hold 规范 UDID。
	holdCtx := withIOSHoldPolicy(context.Background(), true, []string{simUDID})
	for _, target := range []string{"booted", "all", simName, simCompactLow, "unknown-alias"} {
		if err := checkSimTargetHold(holdCtx, tc, target, true); !isManualControlError(err) {
			t.Fatalf("checkSimTargetHold(%q) = %v, want manual_control", target, err)
		}
	}
	if err := checkSimTargetHold(holdCtx, tc, otherSimUDID, true); err != nil {
		t.Fatalf("checkSimTargetHold(unheld canonical UDID) = %v, want nil", err)
	}

	// cli.exec 对 boot/shutdown 别名及 runner build/stop 在 Hold 下均返回 manual_control，且不释放画布、不调 simctl。
	for _, cliArgs := range [][]string{
		{"boot", "all"},
		{"boot", simName},
		{"shutdown", "booted"},
		{"shutdown", simName},
		{"runner", "build", "-u", physName},
		{"runner", "stop", "-u", physName},
	} {
		req, _ := json.Marshal(map[string]any{
			"args":        cliArgs,
			"json":        true,
			"mutating":    true,
			"heldDevices": []string{simUDID, physUDID},
		})
		resAny, err := srv.handleCLIExec(context.Background(), req)
		if err != nil {
			t.Fatalf("handleCLIExec(%v) rpc err: %v", cliArgs, err)
		}
		res := resAny.(map[string]any)
		if res["exitCode"].(int) == 0 || !strings.Contains(res["stdout"].(string), deviceui.ErrCodeManualControl) {
			t.Fatalf("handleCLIExec(%v) expected manual_control block, got: %+v", cliArgs, res)
		}
	}
	if _, stillOpen := srv.surfaces["ios_1"]; !stillOpen {
		t.Fatal("blocked cli.exec shutdown must not close held device surface")
	}
	if _, err := os.Stat(callLog); !os.IsNotExist(err) {
		raw, _ := os.ReadFile(callLog)
		t.Fatalf("simctl must not be invoked for held cli.exec calls, got:\n%s", raw)
	}
}
