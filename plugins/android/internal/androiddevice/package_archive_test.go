package androiddevice

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func testPackageArchive(t *testing.T, entries map[string]string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "example.xapk")
	out, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(out)
	for k, v := range entries {
		w, e := writer.Create(k)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = w.Write([]byte(v)); e != nil {
			t.Fatal(e)
		}
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
	return file
}
func TestAndroidArchiveSelectionAndCleanup(t *testing.T) {
	p := testPackageArchive(t, map[string]string{"splits/base.apk": "base", "splits/config.arm64.apk": "split", "Android/obb/com.example.app/main.7.com.example.app.obb": "expansion"})
	d := Device{}
	apks, obbs, clean, err := d.expandAndroidPackages(t.Context(), []string{p})
	if err != nil {
		t.Fatal(err)
	}
	if len(apks) != 2 || len(obbs["com.example.app"]) != 1 {
		t.Fatalf("apks: %d, expansion groups: %d", len(apks), len(obbs))
	}
	content, err := os.ReadFile(obbs["com.example.app"][0])
	if err != nil || string(content) != "expansion" {
		t.Fatal("expansion lost")
	}
	clean()
	if _, e := os.Stat(apks[0]); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("extracted APK outlived its install session")
	}

	for _, name := range []string{"../base.apk", "/base.apk", `sub\file.apk`, "wrong.obb"} {
		p := testPackageArchive(t, map[string]string{"base.apk": "a", name: "bad"})
		if _, _, _, err := d.expandAndroidPackages(t.Context(), []string{p}); err == nil {
			t.Errorf("invalid entry %q accepted", name)
		}
	}
	p = testPackageArchive(t, map[string]string{"universal.apk": "universal", "splits/base.apk": "split", "toc.pb": string(tocFixture(tocDescription("universal.apk", 4)))})
	apks, _, clean, err = d.expandAndroidPackages(t.Context(), []string{p})
	if err != nil {
		t.Fatal(err)
	}
	defer clean()
	if len(apks) != 1 || filepath.Base(apks[0]) != "universal.apk" {
		t.Fatal(apks)
	}
}

func TestCopyArchiveMemberEnforcesActualByteLimit(t *testing.T) {
	p := testPackageArchive(t, map[string]string{"base.apk": "0123456789"})
	r, err := zip.OpenReader(p)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	dir := t.TempDir()
	remaining := int64(5)
	if dst, err := copyArchiveMember(t.Context(), dir, r.File[0], &remaining); err == nil || dst != "" {
		t.Fatalf("exceeded byte limit returned (%q, %v)", dst, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "base.apk")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("oversized extracted member was not removed")
	}
}
