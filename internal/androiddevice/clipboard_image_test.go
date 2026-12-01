package androiddevice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"image"
	"image/png"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type clipboardImageBridge struct {
	t        *testing.T
	expect   []byte
	uploaded string
	reply    string
	calls    int
}

func (b *clipboardImageBridge) DeviceInput(_ context.Context, serial string, data []byte, args ...string) ([]byte, error) {
	b.t.Helper()
	b.calls++
	if serial != "test-device" {
		b.t.Fatalf("wrong device %q", serial)
	}
	if b.calls == 1 {
		if len(args) != 3 || args[0] != "shell" || args[1] != "-T" || !bytes.HasPrefix(data, []byte("dex\n")) || !bytes.Contains(data, []byte("Lcom/posse/device/ClipboardImage;")) {
			b.t.Fatal("missing Android image clipboard entry point")
		}
		_, b.uploaded, _ = strings.Cut(args[2], "chmod 400 ")
		if !strings.HasPrefix(b.uploaded, "/data/local/tmp/posse-device-") {
			b.t.Fatal("helper not deployed in private temp file")
		}
		return nil, nil
	}
	want := []string{"shell", "-T", "CLASSPATH=" + b.uploaded, "app_process", "/", "com.posse.device.ClipboardImage", strconv.Itoa(len(b.expect))}
	if !slices.Equal(args, want) || sha256.Sum256(data) != sha256.Sum256(b.expect) {
		b.t.Fatalf("incorrect helper command or image payload: %q", args)
	}
	return []byte(b.reply), nil
}
func (b *clipboardImageBridge) DeviceCommand(_ context.Context, serial string, args ...string) (string, error) {
	b.t.Helper()
	if serial != "test-device" || !slices.Equal(args, []string{"shell", "rm", "-f", b.uploaded}) || b.uploaded == "" {
		b.t.Fatalf("incorrect cleanup: %q", args)
	}
	b.uploaded = ""
	return "", nil
}

func TestClipboardImage(t *testing.T) {
	var raw bytes.Buffer
	if err := png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, 4, 3))); err != nil {
		t.Fatal(err)
	}
	data := raw.Bytes()
	for _, tc := range []struct{ response, err string }{{"ok\n", ""}, {"permission", "denied"}, {"storage", "store"}, {"unconfirmed", "confirm"}, {"unsupported", "unavailable"}, {"bogus", "unavailable"}} {
		b := &clipboardImageBridge{t: t, expect: data, reply: tc.response}
		d := Device{Bridge: b, Serial: "test-device"}
		err := d.SetClipboardImage(t.Context(), data)
		if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) || b.uploaded != "" || b.calls != 2 {
			t.Fatalf("response %q = %v; %d calls, leftover %q", tc.response, err, b.calls, b.uploaded)
		}
	}
	badCRC := bytes.Clone(data)
	badCRC[len(badCRC)-1] ^= 255
	b := &clipboardImageBridge{t: t}
	d := Device{Bridge: b, Serial: "test-device"}
	for _, invalid := range [][]byte{nil, []byte("private text"), data[:len(data)-12], badCRC, append(bytes.Clone(data), 0), make([]byte, MaxClipboardImage+1)} {
		if err := d.SetClipboardImage(t.Context(), invalid); err == nil || b.calls != 0 {
			t.Fatal("invalid image reached device")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := d.SetClipboardImage(ctx, data); !errors.Is(err, context.Canceled) || b.calls != 0 {
		t.Fatal("canceled image reached device")
	}
}
