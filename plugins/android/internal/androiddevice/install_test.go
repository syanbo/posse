package androiddevice

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func apkFixture(t *testing.T, pkg, split, version, filename string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), filename)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	w, err := z.Create("AndroidManifest.xml")
	if err == nil {
		_, err = fmt.Fprintf(w, `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="%s" android:versionCode="%s" split="%s"/>`, pkg, version, split)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}
func TestAndroidInstallPackagesGroupsAndPartialResults(t *testing.T) {
	base := apkFixture(t, "com.example.video", "", "10", "base.apk")
	split := apkFixture(t, "com.example.video", "config.zh", "10", "locale.apk")
	notes := apkFixture(t, "com.example.notes", "", "3", "notes.apk")
	var cmds [][]string
	d := fakeDevice(func(ctx context.Context, args ...string) (string, error) {
		cmds = append(cmds, slices.Clone(args))
		if args[0] == "install" {
			return "Failure [INSTALL_FAILED_TEST]", nil
		}
		return "Performing Streamed Install\nSuccess\n", nil
	})
	var receipts []InstallResult
	err := d.InstallPackages(t.Context(), []string{split, notes, base}, func(r InstallResult) { receipts = append(receipts, r) })
	if err == nil || len(cmds) != 2 || !slices.Equal(cmds[0], []string{"install-multiple", "-r", base, split}) || !slices.Equal(cmds[1], []string{"install", "-r", notes}) {
		t.Fatalf("commands %#v, result %v", cmds, err)
	}
	if len(receipts) != 2 || receipts[0].Package != "com.example.video" || receipts[0].Err != nil || len(receipts[0].Files) != 2 || receipts[1].Package != "com.example.notes" || receipts[1].Err == nil || !strings.Contains(receipts[1].Err.Error(), "INSTALL_FAILED_TEST") {
		t.Fatal("missing per-package receipts", receipts)
	}
}
func TestAndroidInstallPackagesRejectsAmbiguousSplits(t *testing.T) {
	base := apkFixture(t, "com.example.app", "", "1", "main.apk")
	split := apkFixture(t, "com.example.app", "config.zh", "1", "zh.apk")
	old := apkFixture(t, "com.example.app", "config.de", "2", "de.apk")
	dup := apkFixture(t, "com.example.app", "", "1", "also-main.apk")
	d := fakeDevice(func(context.Context, ...string) (string, error) {
		t.Fatal("installed ambiguous APK set")
		return "", nil
	})
	for _, selection := range [][]string{{split}, {base, split, old}, {base, dup}} {
		var receipt InstallResult
		if err := d.InstallPackages(t.Context(), selection, func(r InstallResult) { receipt = r }); err == nil || receipt.Err == nil {
			t.Fatal("ambiguous split accepted", selection)
		}
	}
	junk := filepath.Join(t.TempDir(), "broken.apk")
	os.WriteFile(junk, []byte("not an APK"), 0600)
	if err := d.InstallPackages(t.Context(), []string{base, junk}, nil); err == nil {
		t.Fatal("partial preflight installed ambiguous base")
	}
}
func TestAndroidInstallPackagesStopBeforeNextGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	d := fakeDevice(func(context.Context, ...string) (string, error) { calls++; return "Success\n", nil })
	files := []string{apkFixture(t, "com.example.one", "", "1", "first.apk"), apkFixture(t, "com.example.two", "", "1", "second.apk")}
	err := d.InstallPackages(ctx, files, func(InstallResult) { cancel() })
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("canceled installation ran %d commands: %v", calls, err)
	}
}

func TestAndroidInstallPackagesSkipMatching(t *testing.T) {
	apk := apkFixture(t, "com.example.same", "", "5", "same.apk")
	info, err := os.Stat(apk)
	if err != nil {
		t.Fatal(err)
	}
	wantHash, ok := hashRegularFileStable(apk, info)
	if !ok {
		t.Fatal("failed to hash fixture apk")
	}

	// 1) SHA-256 匹配：跳过 pm install，且显式标注 appRestarted=false。
	installed := false
	dMatch := fakeDevice(func(ctx context.Context, args ...string) (string, error) {
		if len(args) >= 4 && args[0] == "shell" && args[1] == "pm" && args[2] == "path" {
			return "package:/data/app/~~abc==/com.example.same-1/base.apk\n", nil
		}
		if len(args) == 3 && args[0] == "shell" && args[1] == "sha256sum" {
			return wantHash + "  " + args[2] + "\n", nil
		}
		if args[0] == "install" {
			installed = true
		}
		return "Success\n", nil
	})
	var res []InstallResult
	if err := dMatch.InstallPackagesWithOptions(t.Context(), []string{apk}, InstallOptions{SkipMatching: true}, func(r InstallResult) {
		res = append(res, r)
	}); err != nil {
		t.Fatalf("InstallPackagesWithOptions(match) failed: %v", err)
	}
	if installed || len(res) != 1 || !res[0].Skipped || res[0].SkipReason != "matching_apk" || res[0].AppRestarted == nil || *res[0].AppRestarted {
		t.Fatalf("expected matching APK to skip install with appRestarted=false, installed=%v res=%+v", installed, res)
	}

	// 2) 设备缺 sha256sum 或返回不匹配：安全回退到正常 pm install。
	installed = false
	dNoSum := fakeDevice(func(ctx context.Context, args ...string) (string, error) {
		if len(args) >= 3 && args[0] == "shell" && args[1] == "pm" {
			return "package:/data/app/com.example.same/base.apk\n", nil
		}
		if len(args) >= 2 && args[0] == "shell" && args[1] == "sha256sum" {
			return "", errors.New("sha256sum: not found")
		}
		if args[0] == "install" {
			installed = true
			return "Success\n", nil
		}
		return "", nil
	})
	res = nil
	if err := dNoSum.InstallPackagesWithOptions(t.Context(), []string{apk}, InstallOptions{SkipMatching: true}, func(r InstallResult) {
		res = append(res, r)
	}); err != nil {
		t.Fatalf("InstallPackagesWithOptions(fallback) failed: %v", err)
	}
	if !installed || len(res) != 1 || res[0].Skipped {
		t.Fatalf("expected fallback install when sha256sum unavailable, installed=%v res=%+v", installed, res)
	}

	// 3) 设备端为 split 安装（pm path 返回多行）：不跳过，执行安装。
	installed = false
	dSplit := fakeDevice(func(ctx context.Context, args ...string) (string, error) {
		if len(args) >= 3 && args[0] == "shell" && args[1] == "pm" {
			return "package:/data/app/com.example.same/base.apk\npackage:/data/app/com.example.same/split_config.arm64.apk\n", nil
		}
		if args[0] == "install" {
			installed = true
			return "Success\n", nil
		}
		return "", nil
	})
	res = nil
	if err := dSplit.InstallPackagesWithOptions(t.Context(), []string{apk}, InstallOptions{SkipMatching: true}, func(r InstallResult) {
		res = append(res, r)
	}); err != nil {
		t.Fatalf("InstallPackagesWithOptions(split) failed: %v", err)
	}
	if !installed || len(res) != 1 || res[0].Skipped {
		t.Fatalf("expected split remote install not to skip, installed=%v res=%+v", installed, res)
	}
}
