package androidmirror

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestParseDevicesTransportAndStates(t *testing.T) {
	raw := `List of devices attached
* daemon started successfully
25113PN0EC             device usb:1-1 product:xiaomi model:25113PN0EC device:x transport_id:1
192.168.1.25:5555      device product:panther model:Pixel_7 device:panther transport_id:2
adb-ABC-123._adb-tls-connect._tcp device product:foo model:Galaxy_S24 transport_id:3
USB_UNAUTH             unauthorized usb:1-2 transport_id:4
10.0.0.8:41234         offline transport_id:5
emulator-5554          device product:sdk model:Android_SDK transport_id:6
`
	got := parseDevices(raw)
	want := []Device{
		{ID: "25113PN0EC", Name: "25113PN0EC", State: "device", Transport: TransportUSB},
		{ID: "192.168.1.25:5555", Name: "Pixel 7", State: "device", Transport: TransportWiFi},
		{ID: "adb-ABC-123._adb-tls-connect._tcp", Name: "Galaxy S24", State: "device", Transport: TransportWiFi},
		{ID: "USB_UNAUTH", Name: "USB_UNAUTH", State: "unauthorized", Transport: TransportUSB},
		{ID: "10.0.0.8:41234", Name: "10.0.0.8:41234", State: "offline", Transport: TransportWiFi},
		{ID: "emulator-5554", Name: "Android SDK", State: "device", Transport: TransportEmulator},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("parseDevices = %+v\nwant %+v", got, want)
	}
	if !got[0].Ready() || got[0].Wireless() {
		t.Fatalf("usb device flags wrong: %+v", got[0])
	}
	if !got[1].Wireless() || !got[2].Wireless() {
		t.Fatalf("wifi devices not detected: %+v %+v", got[1], got[2])
	}
	if !got[3].Unauthorized() || !got[4].Offline() {
		t.Fatalf("state helpers wrong: %+v %+v", got[3], got[4])
	}
}

func TestTrackDevicesStreamsUpdates(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	frames := []string{
		"25113PN0EC unauthorized usb:1-1 transport_id:1\n",
		"25113PN0EC device usb:1-1 model:25113PN0EC transport_id:1\n192.168.1.10:5555 device model:Pixel_8 transport_id:2\n",
		"",
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var lenBuf [4]byte
				if _, err := io.ReadFull(c, lenBuf[:]); err != nil {
					return
				}
				var n int
				_, _ = fmt.Sscanf(string(lenBuf[:]), "%04x", &n)
				req := make([]byte, n)
				if _, err := io.ReadFull(c, req); err != nil {
					return
				}
				switch string(req) {
				case "host:version":
					_, _ = io.WriteString(c, "OKAY00040029")
				case "host:track-devices-l":
					_, _ = io.WriteString(c, "OKAY")
					for _, f := range frames {
						_, _ = fmt.Fprintf(c, "%04x%s", len(f), f)
					}
					// 保持连接直到客户端取消
					_, _ = io.Copy(io.Discard, c)
				}
			}(conn)
		}
	}()
	t.Cleanup(func() { ln.Close(); <-done })

	c := Client{bridgePort: ln.Addr().(*net.TCPAddr).Port}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var snapshots [][]Device
	err = c.TrackDevices(ctx, func(ds []Device) {
		snapshots = append(snapshots, ds)
		if len(snapshots) == len(frames) {
			cancel()
		}
	})
	if err != context.Canceled {
		t.Fatalf("TrackDevices err = %v, want context.Canceled", err)
	}
	if len(snapshots) != 3 {
		t.Fatalf("got %d snapshots, want 3: %+v", len(snapshots), snapshots)
	}
	if len(snapshots[0]) != 1 || !snapshots[0][0].Unauthorized() {
		t.Fatalf("snapshot[0] = %+v", snapshots[0])
	}
	if len(snapshots[1]) != 2 || !snapshots[1][0].Ready() || !snapshots[1][1].Wireless() || snapshots[1][1].Name != "Pixel 8" {
		t.Fatalf("snapshot[1] = %+v", snapshots[1])
	}
	if len(snapshots[2]) != 0 {
		t.Fatalf("snapshot[2] = %+v, want empty", snapshots[2])
	}
}

func TestTrackDevicesRejectsIncompatibleBridge(t *testing.T) {
	c := Client{bridgePort: fakeBridgeVersion(t, "002a")}
	if err := c.TrackDevices(context.Background(), nil); err == nil {
		t.Fatal("TrackDevices accepted incompatible bridge")
	}
}

func TestWirelessPairConnectDisconnect(t *testing.T) {
	dir := t.TempDir()
	adbPath := filepath.Join(dir, "adb")
	const script = `#!/bin/sh
set -eu
[ "$1" = -L ]
shift 2
case "$1" in
  connect)
    case "$2" in
      192.168.1.9:5555) echo "connected to 192.168.1.9:5555" ;;
      192.168.1.9:9999) echo "failed to connect to 192.168.1.9:9999" ;;
      *) exit 1 ;;
    esac
    ;;
  pair)
    case "$2:$3" in
      192.168.1.9:37123:123456) echo "Successfully paired to 192.168.1.9:37123 [guid=adb-test]" ;;
      *) echo "Failed: Unable to start pairing client." ;;
    esac
    ;;
  disconnect)
    echo "disconnected $2"
    ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(adbPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	c := Client{ADBPath: adbPath, bridgePort: fakeBridgeVersion(t, "0029")}
	ctx := context.Background()

	if err := c.Connect(ctx, "192.168.1.9:5555"); err != nil {
		t.Fatalf("Connect valid failed: %v", err)
	}
	if err := c.Connect(ctx, "192.168.1.9:9999"); err == nil {
		t.Fatal("Connect accepted adb stdout failure")
	}
	if err := c.Connect(ctx, "-bad"); err == nil {
		t.Fatal("Connect accepted leading dash")
	}
	if err := c.Pair(ctx, "192.168.1.9:37123", "123456"); err != nil {
		t.Fatalf("Pair valid failed: %v", err)
	}
	if err := c.Pair(ctx, "192.168.1.9:37123", "000000"); err == nil {
		t.Fatal("Pair accepted adb stdout failure")
	}
	if err := c.Disconnect(ctx, "192.168.1.9:5555"); err != nil {
		t.Fatalf("Disconnect failed: %v", err)
	}
}
