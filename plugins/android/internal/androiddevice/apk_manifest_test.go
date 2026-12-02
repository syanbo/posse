package androiddevice

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Android SDK 36 的 aapt2 link 生成的真实 split manifest，测试不依赖 SDK。
//
//go:embed testdata/split_manifest.axml
var splitManifest []byte

func zippedManifest(t *testing.T, data []byte, copies int) string {
	t.Helper()
	var b bytes.Buffer
	archive := zip.NewWriter(&b)
	for range copies {
		entry, err := archive.Create("AndroidManifest.xml")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = entry.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "example.apk")
	if err := os.WriteFile(path, b.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAPKIdentity(t *testing.T) {
	plain := []byte(`<manifest xmlns:a="http://schemas.android.com/apk/res/android" xmlns:other="other" package="a.example" other:versionCode="999" a:versionCode="0x1f"/>`)
	for _, tt := range []struct {
		input []byte
		want  apkIdentity
	}{
		{splitManifest, apkIdentity{"com.posse.fixture", "config.arm64_v8a", "8589934634"}},
		{plain, apkIdentity{"a.example", "", "31"}},
		{[]byte(`<manifest package="android"/>`), apkIdentity{"android", "", "0"}},
	} {
		got, err := readAPKIdentity(zippedManifest(t, tt.input, 1))
		if err != nil || got != tt.want {
			t.Fatalf("manifest: got %#v (%v), want %#v", got, err, tt.want)
		}
	}
	for _, bad := range [][]byte{splitManifest[:45], []byte(`<application/>`), []byte(`<manifest package="a;bad"/>`), []byte(`<manifest package="a.b" package="a.c"/>`)} {
		if _, err := readAPKIdentity(zippedManifest(t, bad, 1)); err == nil {
			t.Fatal("invalid manifest accepted")
		}
	}
	for _, n := range []int{0, 2} {
		if _, err := readAPKIdentity(zippedManifest(t, plain, n)); err == nil {
			t.Fatal("ambiguous manifest accepted")
		}
	}
}

func TestAPKUTF8StringPool(t *testing.T) {
	text := strings.Repeat("x", 130)
	p := axmlPool{offsets: []byte{0, 0, 0, 0}, text: append(append([]byte{0x80, 130, 0x80, 130}, []byte(text)...), 0), utf8: true}
	if got, ok := p.get(0); !ok || got != text {
		t.Fatalf("extended UTF-8 string: %q %v", got, ok)
	}
	p.text = p.text[:len(p.text)-1]
	if _, ok := p.get(0); ok {
		t.Fatal("unterminated string accepted")
	}
}

func FuzzAPKManifestBounds(f *testing.F) {
	f.Add(splitManifest)
	f.Add([]byte(xml.Header + `<manifest package="some.app"/>`))
	f.Fuzz(func(t *testing.T, input []byte) { _, _ = manifestIdentity(input) })
}
