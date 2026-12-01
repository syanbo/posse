package androiddevice

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// 真实 toc 由 bundletool 1.18.3 build-apks 产生；期望值分别用该版本 extract-apks 和完整 device-spec 得出。
func TestBundleTOCAgainstOfficialExtract(t *testing.T) {
	raw, err := os.ReadFile("testdata/bundletool-1.18.3-toc.pb")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		spec bundleDeviceSpec
		want []string
	}{
		{bundleDeviceSpec{SDK: 30, Density: 480, ABIs: []string{"arm64-v8a", "armeabi-v7a"}, Locales: []string{"zh-CN"}}, []string{"splits/base-arm64_v8a_2.apk", "splits/base-master_2.apk", "splits/base-xxhdpi_2.apk", "splits/base-zh_2.apk"}},
		{bundleDeviceSpec{SDK: 19, Density: 160, ABIs: []string{"armeabi-v7a"}, Locales: []string{"fr-FR"}}, []string{"standalones/standalone-armeabi_v7a_mdpi.apk"}},
	} {
		got, err := bundleAPKPaths(raw, tc.spec)
		slices.Sort(got)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Fatalf("SDK %d selected %q, %v", tc.spec.SDK, got, err)
		}
	}
}
func tocFixture(descriptions ...[]byte) []byte {
	meta := bytes.Join([][]byte{targetField(1, []byte("base")), targetNumber(6, 1)}, nil)
	set := targetField(1, meta)
	for _, d := range descriptions {
		set = append(set, targetField(2, d)...)
	}
	return targetField(1, targetField(2, set))
}
func tocDescription(name string, kind int) []byte {
	var marker []byte
	if kind == 3 {
		marker = targetNumber(2, 1)
	}
	return append(targetField(2, []byte(name)), targetField(kind, marker)...)
}
func TestAndroidBundleSingleSelectionAndErrors(t *testing.T) {
	spec := bundleDeviceSpec{SDK: 34, Density: 480, ABIs: []string{"arm64-v8a"}, Locales: []string{"zh-CN"}}
	standalone := tocDescription("universal.apk", 4)
	split := tocDescription("splits/base.apk", 3)
	if !unconditionalUniversal(tocFixture(standalone)) || unconditionalUniversal(tocFixture(split, standalone)) {
		t.Fatal("unverified universal APK")
	}
	for _, tc := range []struct {
		raw []byte
		err error
	}{
		{tocFixture(standalone, split), errUnsupportedBundle},
		{tocFixture(append(targetField(1, targetField(6, nil)), split...)), errUnsupportedBundle},
		{tocFixture(tocDescription("../base.apk", 3)), errInvalidBundle},
		{append(tocFixture(split), tocFixture(split)...), errUnsupportedBundle},
		{[]byte{0xff, 0x01, 0xff, 0xff}, errInvalidBundle},
	} {
		if _, err := bundleAPKPaths(tc.raw, spec); !errors.Is(err, tc.err) {
			t.Fatalf("malformed/unknown selection got %v want %v", err, tc.err)
		}
	}
}
func configuredDevice() Device {
	return fakeDevice(func(_ context.Context, args ...string) (string, error) {
		switch args[len(args)-1] {
		case "ro.product.cpu.abilist":
			return "arm64-v8a,armeabi-v7a", nil
		case "ro.build.version.sdk":
			return "30", nil
		case "system_locales":
			return "zh-CN", nil
		case "density":
			return "Physical density: 400\nOverride density: 480", nil
		}
		return "", errors.New("unexpected device command")
	})
}
func TestBundleArchiveOnlyExtractsReferencedMembers(t *testing.T) {
	raw, err := os.ReadFile("testdata/bundletool-1.18.3-toc.pb")
	if err != nil {
		t.Fatal(err)
	}
	entries := map[string]string{"toc.pb": string(raw), "universal.apk": "unreferenced decoy"}
	for _, n := range []string{"base-arm64_v8a_2.apk", "base-master_2.apk", "base-xxhdpi_2.apk", "base-zh_2.apk"} {
		entries["splits/"+n] = n
	}
	run := func() (paths []string, err error) {
		p := testPackageArchive(t, entries)
		paths, _, clean, err := configuredDevice().expandAndroidPackages(t.Context(), []string{p})
		if clean != nil {
			defer clean()
		}
		if err == nil {
			for _, f := range paths {
				v, e := os.ReadFile(f)
				if e != nil || string(v) != filepath.Base(f) || strings.Contains(f, "universal") {
					t.Fatal("wrong extracted bytes", f, e)
				}
			}
		}
		return paths, err
	}
	if paths, err := run(); err != nil || len(paths) != 4 {
		t.Fatalf("selected %v, %v", paths, err)
	}
	delete(entries, "splits/base-master_2.apk")
	if _, err := run(); !errors.Is(err, errInvalidBundle) {
		t.Fatal("missing member accepted", err)
	}
}

func TestBundleUsesOfficialToolForUnknownDimensions(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bundletool")
	const script = `#!/bin/sh
set -eu
[ "$1" = extract-apks ]
for arg in "$@"; do
    case "$arg" in --output-dir=*) out=${arg#*=};; --device-spec=*) spec=${arg#*=};; esac
done
/usr/bin/grep -q '"sdkVersion":30' "$spec"
/usr/bin/grep -q '"zh-CN"' "$spec"
/bin/mkdir "$out"
printf base > "$out/base.apk"
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(bin))
	desc := append(targetField(1, targetField(6, nil)), tocDescription("base.apk", 3)...)
	p := testPackageArchive(t, map[string]string{"toc.pb": string(tocFixture(desc)), "base.apk": "base"})
	got, _, clean, err := configuredDevice().expandAndroidPackages(t.Context(), []string{p})
	if err != nil {
		t.Fatal(err)
	}
	defer clean()
	if len(got) != 1 || filepath.Base(got[0]) != "base.apk" {
		t.Fatal("official fallback did not select APK", got)
	}
}

func FuzzBundleInstallTOC(f *testing.F) {
	raw, err := os.ReadFile("testdata/bundletool-1.18.3-toc.pb")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(raw)
	f.Add(tocFixture(tocDescription("universal.apk", 4)))
	f.Add([]byte{0xff, 0, 0xf8, 0xff})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 8<<20 {
			return
		}
		files, err := bundleAPKPaths(data, bundleDeviceSpec{SDK: 30, Density: 480, ABIs: []string{"arm64-v8a"}, Locales: []string{"ja-JP"}})
		if err == nil && len(files) == 0 {
			t.Fatal("accepted an empty install set")
		}
	})
}
