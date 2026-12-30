package main

import (
	"context"
	"encoding/json"
	"image"
	"testing"

	"posse/internal/deviceui"
	"posse/plugins/android/internal/androiddevice"
	"posse/plugins/android/internal/androidmirror"
	"posse/plugins/android/internal/androidruntime"
)

func TestAndroidReleaseDeviceResourcesAndUSBDisconnectReconnect(t *testing.T) {
	rt := androidruntime.NewRuntime(t.TempDir(), func() (androidmirror.Client, error) {
		return androidmirror.Client{}, nil
	}, nil)

	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()

	srv := &androidPluginServer{
		rt: rt,
		surfaces: map[string]*androidSurface{
			"and_1": {
				id:        "and_1",
				serial:    "USB_SERIAL_1",
				cancel:    cancel1,
				lastFrame: image.NewRGBA(image.Rect(0, 0, 8, 8)),
			},
			"and_2": {
				id:        "and_2",
				serial:    "USB_SERIAL_2",
				cancel:    cancel2,
				lastFrame: image.NewRGBA(image.Rect(0, 0, 8, 8)),
			},
		},
		hds: map[string]*androiddevice.HierarchyDaemon{
			"USB_SERIAL_1": androiddevice.NewHierarchyDaemon(nil, "USB_SERIAL_1"),
			"USB_SERIAL_2": androiddevice.NewHierarchyDaemon(nil, "USB_SERIAL_2"),
		},
		snaps: map[string]*deviceui.SnapshotStore{
			"USB_SERIAL_1": {},
			"USB_SERIAL_2": {},
		},
		recorders: map[string]*androidRecorder{},
		recByID:   map[string]*androidRecorder{},
	}

	surf1 := srv.surfaces["and_1"]
	if _, err := srv.handleDeviceDisconnect(context.Background(), json.RawMessage(`{"deviceId":"USB_SERIAL_1"}`)); err != nil {
		t.Fatalf("handleDeviceDisconnect USB: %v", err)
	}
	if !rt.IsDisconnected("USB_SERIAL_1") {
		t.Fatal("expected USB_SERIAL_1 to be marked disconnected")
	}
	if rt.IsDisconnected("USB_SERIAL_2") {
		t.Fatal("expected USB_SERIAL_2 to remain connected")
	}
	if _, ok := srv.surfaces["and_1"]; ok {
		t.Fatal("expected surface and_1 to be closed")
	}
	if _, ok := srv.surfaces["and_2"]; !ok {
		t.Fatal("expected unrelated surface and_2 to stay open")
	}
	if ctx1.Err() == nil {
		t.Fatal("expected surface and_1 context to be canceled")
	}
	if ctx2.Err() != nil {
		t.Fatal("expected surface and_2 context to stay active")
	}
	if surf1.lastFrame != nil {
		t.Fatal("expected surface and_1 lastFrame to be cleared")
	}
	if _, ok := srv.hds["USB_SERIAL_1"]; ok {
		t.Fatal("expected hierarchy daemon for USB_SERIAL_1 to be closed and removed")
	}
	if _, ok := srv.hds["USB_SERIAL_2"]; !ok {
		t.Fatal("expected hierarchy daemon for USB_SERIAL_2 to remain")
	}
	if _, ok := srv.snaps["USB_SERIAL_1"]; ok {
		t.Fatal("expected snaps for USB_SERIAL_1 to be cleared")
	}
	if _, ok := srv.snaps["USB_SERIAL_2"]; !ok {
		t.Fatal("expected snaps for USB_SERIAL_2 to remain")
	}

	// 重新连接 USB 真机
	if _, err := srv.handleDeviceConnect(context.Background(), json.RawMessage(`{"deviceId":"USB_SERIAL_1"}`)); err != nil {
		t.Fatalf("handleDeviceConnect USB: %v", err)
	}
	if rt.IsDisconnected("USB_SERIAL_1") {
		t.Fatal("expected handleDeviceConnect to clear disconnected flag")
	}

	// 空参数校验
	if _, err := srv.handleDeviceDisconnect(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error for empty handleDeviceDisconnect payload")
	}
	if _, err := srv.handleDeviceShutdown(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error for empty handleDeviceShutdown payload")
	}
}

func TestParseAndroidEmulatorSerialAndDeviceMemory(t *testing.T) {
	if got := parseAndroidEmulatorSerial([]string{"qemu-system-aarch64", "-avd", "Pixel", "-port", "5554"}); got != "emulator-5554" {
		t.Fatalf("parseAndroidEmulatorSerial -port = %q, want emulator-5554", got)
	}
	if got := parseAndroidEmulatorSerial([]string{"qemu-system-aarch64", "-ports", "5556,5557"}); got != "emulator-5556" {
		t.Fatalf("parseAndroidEmulatorSerial -ports = %q, want emulator-5556", got)
	}

	srv := &androidPluginServer{
		surfaces: map[string]*androidSurface{
			"and_1": {
				id:        "and_1",
				serial:    "emulator-5554",
				lastFrame: image.NewRGBA(image.Rect(0, 0, 512, 512)), // 1 MiB
			},
		},
		hds: map[string]*androiddevice.HierarchyDaemon{},
	}
	gotKB := srv.deviceMemoryKB(context.Background(), "emulator-5554", map[string]uint64{"emulator-5554": 2 * 1024 * 1024})
	wantKB := uint64(2*1024*1024 + 1024)
	if gotKB != wantKB {
		t.Fatalf("deviceMemoryKB = %d KB, want %d KB", gotKB, wantKB)
	}
}
