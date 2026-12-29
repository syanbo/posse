package iosdevice

import (
	"archive/zip"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestNormalizeAndSameUDID(t *testing.T) {
	if got := NormalizeUDID("00008120-000a084c01a1a01e"); got != "00008120000A084C01A1A01E" {
		t.Fatalf("NormalizeUDID = %q", got)
	}
	if !SameUDID("00008120-000A084C01A1A01E", "00008120000a084c01a1a01e") {
		t.Fatal("SameUDID should match across hyphen and case differences")
	}
	if SameUDID("", "") {
		t.Fatal("empty UDIDs must not match")
	}
}

func TestParseDevicectlUSBDevices(t *testing.T) {
	raw := []byte(`{
	  "result": {
	    "devices": [
	      {
	        "identifier": "SIM-ID",
	        "connectionProperties": {"transportType": "sameMachine", "pairingState": "paired"},
	        "deviceProperties": {"name": "iPhone 18 Pro", "osVersionNumber": "27.2", "provider": "com.apple.CoreSimulator.SimulatorCoreDevicePlugin"},
	        "hardwareProperties": {"udid": "B5FE03A4-8473-4725-87ED-3A03895C5F9E", "platform": "iOS"}
	      },
	      {
	        "identifier": "WIFI-ID",
	        "connectionProperties": {"transportType": "localNetwork", "pairingState": "paired"},
	        "deviceProperties": {"name": "WiFi Phone", "osVersionNumber": "18.6"},
	        "hardwareProperties": {"udid": "00008110-000650201E61401E", "platform": "iOS"}
	      },
	      {
	        "identifier": "USB-ID",
	        "connectionProperties": {"transportType": "wired", "pairingState": "paired"},
	        "deviceProperties": {"name": "iPhone (2)", "osVersionNumber": "18.5", "developerModeStatus": "enabled"},
	        "hardwareProperties": {"udid": "00008120-000A084C01A1A01E", "marketingName": "iPhone 15", "platform": "iOS"}
	      }
	    ]
	  }
	}`)
	devs, err := parseDevicectlUSBDevices(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 1 || devs[0].UDID != "00008120-000A084C01A1A01E" || devs[0].DisplayName() != "iPhone (2) (iPhone 15)" {
		t.Fatalf("unexpected devices: %+v", devs)
	}
}

func TestParseDevicectlFilesImmediateChildren(t *testing.T) {
	raw := []byte(`{
	  "result": {
	    "files": [
	      {"name": "Documents", "relativePath": "Documents", "metadata": {"size": 64}, "resources": {"isDirectory": true}},
	      {"name": "db.sqlite", "relativePath": "Documents/db.sqlite", "metadata": {"size": 4096}, "resources": {"isDirectory": false}},
	      {"name": "a.ips", "relativePath": "a.ips", "metadata": {"size": 1024}, "resources": {"isDirectory": false}}
	    ]
	  }
	}`)
	root, err := parseDevicectlFiles(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(root) != 2 || root[0].Name != "Documents" || !root[0].IsDir || root[1].Name != "a.ips" {
		t.Fatalf("unexpected root entries: %+v", root)
	}
	sub, err := parseDevicectlFiles(raw, "Documents")
	if err != nil {
		t.Fatal(err)
	}
	if len(sub) != 1 || sub[0].Name != "db.sqlite" || sub[0].Path != "Documents/db.sqlite" {
		t.Fatalf("unexpected sub entries: %+v", sub)
	}
}

func TestExtractIPA(t *testing.T) {
	ipaPath := filepath.Join(t.TempDir(), "Demo.ipa")
	f, err := os.Create(ipaPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("Payload/Demo.app/Info.plist")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("plist-data"))
	_ = zw.Close()
	_ = f.Close()

	appDir, cleanup, err := extractIPA(ipaPath)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if filepath.Base(appDir) != "Demo.app" {
		t.Fatalf("unexpected appDir: %q", appDir)
	}
	data, err := os.ReadFile(filepath.Join(appDir, "Info.plist"))
	if err != nil || string(data) != "plist-data" {
		t.Fatalf("extracted Info.plist = %q, %v", string(data), err)
	}
}

func TestParseSyslogLine(t *testing.T) {
	e := parseSyslogLine("Dec 17 17:50:12 iPhone SpringBoard(UIKitCore)[62] <Error>: failed to open")
	if e.Time != "17:50:12" || e.Process != "SpringBoard" || e.Level != "error" || e.Message != "failed to open" {
		t.Fatalf("unexpected syslog entry: %+v", e)
	}
	// 短数字主机名（与日期数字重叠）不得误切时间戳。
	e2 := parseSyslogLine("Dec 17 17:50:12 17 MyApp[99] <Warning>: disk low")
	if e2.Time != "17:50:12" || e2.Process != "MyApp" || e2.Level != "warn" || e2.Message != "disk low" {
		t.Fatalf("numeric hostname syslog entry mismatch: %+v", e2)
	}
}

func TestSplitSyslogChunk(t *testing.T) {
	lines, rem := splitSyslogChunk("partial", []byte("-end\nline2\x00line3\r\ntail"))
	if !slices.Equal(lines, []string{"partial-end", "line2", "line3"}) || rem != "tail" {
		t.Fatalf("splitSyslogChunk = (%v, %q)", lines, rem)
	}
	oversized := strings.Repeat("a", maxSyslogPendingBytes+16)
	lines2, rem2 := splitSyslogChunk("", []byte(oversized))
	if len(lines2) != 1 || len(lines2[0]) != maxSyslogPendingBytes || rem2 != "" {
		t.Fatalf("expected oversized pending flush at cap, got len=%d first=%d rem=%d", len(lines2), len(lines2[0]), len(rem2))
	}
}

func TestExtractIPASymlinkZipSlipRejected(t *testing.T) {
	makeIPA := func(t *testing.T, writeEntries func(zw *zip.Writer)) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "evil.ipa")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		writeEntries(zw)
		_ = zw.Close()
		_ = f.Close()
		return p
	}

	// 1. 绝对路径软链逃逸必须拒绝
	absIPA := makeIPA(t, func(zw *zip.Writer) {
		h := &zip.FileHeader{Name: "Payload/Evil.app/out", Method: zip.Deflate}
		h.SetMode(os.ModeSymlink | 0o777)
		w, _ := zw.CreateHeader(h)
		_, _ = w.Write([]byte("/etc"))
	})
	if _, cleanup, err := extractIPA(absIPA); err == nil {
		if cleanup != nil {
			cleanup()
		}
		t.Fatal("expected absolute symlink ipa to be rejected")
	}

	// 2. 相对路径越界软链必须拒绝
	relIPA := makeIPA(t, func(zw *zip.Writer) {
		h := &zip.FileHeader{Name: "Payload/Evil.app/out", Method: zip.Deflate}
		h.SetMode(os.ModeSymlink | 0o777)
		w, _ := zw.CreateHeader(h)
		_, _ = w.Write([]byte("../../../outside"))
	})
	if _, cleanup, err := extractIPA(relIPA); err == nil {
		if cleanup != nil {
			cleanup()
		}
		t.Fatal("expected escaping relative symlink ipa to be rejected")
	}

	// 3. 合法包内相对软链与 0 权限普通文件归一化
	okIPA := makeIPA(t, func(zw *zip.Writer) {
		h1 := &zip.FileHeader{Name: "Payload/Demo.app/Info.plist", Method: zip.Deflate}
		h1.SetMode(0) // perm == 0
		w1, _ := zw.CreateHeader(h1)
		_, _ = w1.Write([]byte("ok"))

		h2 := &zip.FileHeader{Name: "Payload/Demo.app/DemoBin", Method: zip.Deflate}
		h2.SetMode(0o755)
		w2, _ := zw.CreateHeader(h2)
		_, _ = w2.Write([]byte("#!/bin/sh"))

		h3 := &zip.FileHeader{Name: "Payload/Demo.app/Current", Method: zip.Deflate}
		h3.SetMode(os.ModeSymlink | 0o777)
		w3, _ := zw.CreateHeader(h3)
		_, _ = w3.Write([]byte("Info.plist"))
	})
	appDir, cleanup, err := extractIPA(okIPA)
	if err != nil {
		t.Fatalf("expected safe ipa to succeed, got %v", err)
	}
	defer cleanup()
	if fi, err := os.Stat(filepath.Join(appDir, "Info.plist")); err != nil || fi.Mode().Perm() != fs.FileMode(0o644) {
		t.Fatalf("expected 0644 sanitized perm, got %v err=%v", fi, err)
	}
	if fi, err := os.Stat(filepath.Join(appDir, "DemoBin")); err != nil || fi.Mode().Perm() != fs.FileMode(0o755) {
		t.Fatalf("expected 0755 executable perm, got %v err=%v", fi, err)
	}
}

func TestExtractIPABlocksLexicalCollapseAndForwardSymlinkEscape(t *testing.T) {
	makeIPA := func(t *testing.T, links [][2]string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "escape.ipa")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		hInfo := &zip.FileHeader{Name: "Payload/Evil.app/Info.plist", Method: zip.Deflate}
		wInfo, _ := zw.CreateHeader(hInfo)
		_, _ = wInfo.Write([]byte("ok"))
		for _, l := range links {
			h := &zip.FileHeader{Name: l[0], Method: zip.Store}
			h.SetMode(os.ModeSymlink | 0o777)
			w, _ := zw.CreateHeader(h)
			_, _ = w.Write([]byte(l[1]))
		}
		_ = zw.Close()
		_ = f.Close()
		return p
	}

	t.Run("in-order lexical collapse", func(t *testing.T) {
		ipa := makeIPA(t, [][2]string{
			{"Payload/Evil.app/up", "../.."},
			{"Payload/Evil.app/escape", "up/.."},
		})
		if appDir, cleanup, err := extractIPA(ipa); err == nil {
			realEsc, _ := filepath.EvalSymlinks(filepath.Join(appDir, "escape"))
			if cleanup != nil {
				cleanup()
			}
			t.Fatalf("extractIPA allowed lexical-collapse symlink escape (resolved=%q)", realEsc)
		}
	})

	t.Run("reverse-order forward symlink", func(t *testing.T) {
		ipa := makeIPA(t, [][2]string{
			{"Payload/Evil.app/escape", "up/.."},
			{"Payload/Evil.app/up", "../.."},
		})
		if appDir, cleanup, err := extractIPA(ipa); err == nil {
			realEsc, _ := filepath.EvalSymlinks(filepath.Join(appDir, "escape"))
			if cleanup != nil {
				cleanup()
			}
			t.Fatalf("extractIPA allowed forward-reference symlink escape (resolved=%q)", realEsc)
		}
	})

	t.Run("escape app bundle root into Payload", func(t *testing.T) {
		ipa := makeIPA(t, [][2]string{
			{"Payload/Evil.app/out", ".."},
		})
		if _, cleanup, err := extractIPA(ipa); err == nil {
			if cleanup != nil {
				cleanup()
			}
			t.Fatal("extractIPA allowed symlink escaping Payload/*.app into Payload")
		}
	})

	t.Run("lexical collapse escape app bundle root", func(t *testing.T) {
		ipa := makeIPA(t, [][2]string{
			{"Payload/Evil.app/sub/up", ".."},
			{"Payload/Evil.app/sub/escape", "up/.."},
		})
		if _, cleanup, err := extractIPA(ipa); err == nil {
			if cleanup != nil {
				cleanup()
			}
			t.Fatal("extractIPA allowed lexical-collapse symlink escaping Payload/*.app")
		}
	})

	t.Run("app entry itself is symlink", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "symapp.ipa")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		h := &zip.FileHeader{Name: "Payload/Evil.app", Method: zip.Store}
		h.SetMode(os.ModeSymlink | 0o777)
		w, _ := zw.CreateHeader(h)
		_, _ = w.Write([]byte(".."))
		_ = zw.Close()
		_ = f.Close()
		if _, cleanup, err := extractIPA(p); err == nil {
			if cleanup != nil {
				cleanup()
			}
			t.Fatal("extractIPA accepted Payload/Evil.app symlink as app bundle")
		}
	})

	t.Run("symlink cycle rejected", func(t *testing.T) {
		ipa := makeIPA(t, [][2]string{
			{"Payload/Evil.app/a", "b"},
			{"Payload/Evil.app/b", "a"},
		})
		if _, cleanup, err := extractIPA(ipa); err == nil {
			if cleanup != nil {
				cleanup()
			}
			t.Fatal("extractIPA allowed cyclic symlink chain")
		}
	})

	t.Run("valid framework symlink chain allowed", func(t *testing.T) {
		ipa := makeIPA(t, [][2]string{
			{"Payload/Evil.app/Frameworks/A.framework/Versions/Current", "A"},
			{"Payload/Evil.app/Frameworks/A.framework/A", "Versions/Current/A"},
			{"Payload/Evil.app/sub/info", "../Info.plist"},
		})
		_, cleanup, err := extractIPA(ipa)
		if err != nil {
			t.Fatalf("extractIPA rejected valid in-bundle framework symlinks: %v", err)
		}
		cleanup()
	})
}

func TestSelectIOSMuxedCandidateMultiDevice(t *testing.T) {
	cands := []muxedCandidate{
		{uniqueID: "00008120-000A084C01A1A01E", name: "iPhone 15", modelID: "iOS Device"},
	}
	// 指定另一台尚未就绪的 iPhone B 时，严禁串台命中 iPhone A。
	if idx, ok := selectIOSMuxedCandidate(cands, "00008110-000650201E61401E", "iPhone 15"); ok || idx != -1 {
		t.Fatalf("must not hijack other iPhone UDID, got idx=%d ok=%v", idx, ok)
	}
	// 归一化 UDID 精确命中。
	if idx, ok := selectIOSMuxedCandidate(cands, "00008120000a084c01a1a01e", ""); !ok || idx != 0 {
		t.Fatalf("expected normalized UDID match, got idx=%d ok=%v", idx, ok)
	}
	// 同名前缀不得误匹配，仅允许唯一精确名匹配。
	twoUnknown := []muxedCandidate{
		{uniqueID: "", name: "iPhone 16 Pro", modelID: "iOS Device"},
		{uniqueID: "", name: "iPhone 16", modelID: "iOS Device"},
	}
	if idx, ok := selectIOSMuxedCandidate(twoUnknown, "", "iPhone"); ok || idx != -1 {
		t.Fatalf("prefix name must not match multiple devices, got idx=%d ok=%v", idx, ok)
	}
	if idx, ok := selectIOSMuxedCandidate(twoUnknown, "", "iPhone 16"); !ok || idx != 1 {
		t.Fatalf("exact unique name match failed, got idx=%d ok=%v", idx, ok)
	}
	// macOS com.apple.cmio.guid.substitute 将硬件 UDID 替换为 32 位随机 RFC 4122 UUID 时，
	// 单机场景必须正常命中，多机场景通过 lockdownd 补充名匹配且不得盲兜底串台。
	if !looksLikeHardwareIOSUDID("00008120-000A084C01A1A01E") || !looksLikeHardwareIOSUDID("2b6f0cc904d137be2e1730235f5664094b831186") {
		t.Fatal("expected valid hardware UDIDs to be recognized")
	}
	if looksLikeHardwareIOSUDID("647D3324-FA36-44D6-BDF7-F7C3BACFB076") {
		t.Fatal("substituted CMIO UUID must not be treated as a hardware UDID")
	}
	subCand := []muxedCandidate{
		{uniqueID: "647D3324-FA36-44D6-BDF7-F7C3BACFB076", name: "iPhone (5)", modelID: "iOS Device"},
	}
	if idx, ok := selectIOSMuxedCandidateWithHint(subCand, "00008120-000A084C01A1A01E", "iPhone (2)", []string{"iPhone (5)"}, 1); !ok || idx != 0 {
		t.Fatalf("single USB iPhone with substituted CMIO UUID should match, got idx=%d ok=%v", idx, ok)
	}
	if idx, ok := selectIOSMuxedCandidateWithHint(subCand, "00008110-000650201E61401E", "iPhone B", nil, 2); ok || idx != -1 {
		t.Fatalf("multi-USB iPhone B must not hijack substituted CMIO device A, got idx=%d ok=%v", idx, ok)
	}
	twoSub := []muxedCandidate{
		{uniqueID: "647D3324-FA36-44D6-BDF7-F7C3BACFB076", name: "iPhone (5)", modelID: "iOS Device"},
		{uniqueID: "99887766-1122-4333-8444-555566667777", name: "QA iPhone", modelID: "iOS Device"},
	}
	if idx, ok := selectIOSMuxedCandidateWithHint(twoSub, "00008120-000A084C01A1A01E", "iPhone (2)", []string{"iPhone (5)"}, 2); !ok || idx != 0 {
		t.Fatalf("multi-USB substituted CMIO should match via lockdownd name, got idx=%d ok=%v", idx, ok)
	}
	// usbCount 未知(-1)时对指定 UDID 必须 fail-closed，且非 iOS 采集卡绝不能被盲选为目标 iPhone。
	if idx, ok := selectIOSMuxedCandidateWithHint(subCand, "00008110-000650201E61401E", "Other", nil, -1); ok || idx != -1 {
		t.Fatalf("unknown usbCount must fail-closed, got idx=%d ok=%v", idx, ok)
	}
	nonIOS := []muxedCandidate{{uniqueID: "USB-CAPTURE-CARD-1", name: "Elgato HD60 X", modelID: "UVC Video"}}
	if idx, ok := selectIOSMuxedCandidateWithHint(nonIOS, "00008120-000A084C01A1A01E", "iPhone (2)", nil, 1); ok || idx != -1 {
		t.Fatalf("non-iOS capture card must not be selected for target UDID, got idx=%d ok=%v", idx, ok)
	}
	// 实时 lockdownd 名称优先级高于可能过期的 devicectl 缓存名。
	renamed := []muxedCandidate{
		{uniqueID: "647D3324-FA36-44D6-BDF7-F7C3BACFB076", name: "iPhone (5)", modelID: "iOS Device"},
		{uniqueID: "99887766-1122-4333-8444-555566667777", name: "iPhone (2)", modelID: "iOS Device"},
	}
	if idx, ok := selectIOSMuxedCandidateWithHint(renamed, "00008120-000A084C01A1A01E", "iPhone (2)", []string{"iPhone (5)"}, 2); !ok || idx != 0 {
		t.Fatalf("live lockdownd name should beat stale devicectl name, got idx=%d ok=%v", idx, ok)
	}
}

func TestDevicectlArgsAndPathSafety(t *testing.T) {
	got := buildDevicectlArgs([]string{"device", "process", "launch", "--device", "U1", "com.demo", "--", "-AppleLanguages", "(en)"}, "/tmp/out.json")
	want := []string{"-q", "device", "process", "launch", "--device", "U1", "com.demo", "-j", "/tmp/out.json", "--", "-AppleLanguages", "(en)"}
	if !slices.Equal(got, want) {
		t.Fatalf("buildDevicectlArgs = %v, want %v", got, want)
	}
	if err := validateNoLeadingDash("bundle id", "-l"); err == nil {
		t.Fatal("expected leading dash bundle id to fail")
	}
	if _, err := sanitizeDomainSourcePath("../etc/passwd"); err == nil {
		t.Fatal("expected .. path traversal to fail")
	}
	if clean, err := sanitizeDomainSourcePath("/Documents/a.sqlite"); err != nil || clean != "Documents/a.sqlite" {
		t.Fatalf("sanitizeDomainSourcePath = %q, %v", clean, err)
	}
	if got := normalizeDeviceFileURL("file:///private/var/containers/Bundle/My%20App.app/"); got != "/var/containers/Bundle/My App.app" {
		t.Fatalf("normalizeDeviceFileURL = %q", got)
	}
}

func TestBuildDevicectlLaunchArgs(t *testing.T) {
	got, err := buildDevicectlLaunchArgs("U1", "com.demo", LaunchOptions{
		Terminate: true,
		Env:       map[string]string{"API_HOST": "http://127.0.0.1:8080"},
		Args:      []string{"-reset", "1"},
	})
	if err != nil {
		t.Fatalf("buildDevicectlLaunchArgs: %v", err)
	}
	want := []string{
		"device", "process", "launch", "--device", "U1",
		"--terminate-existing",
		"--environment-variables", `{"API_HOST":"http://127.0.0.1:8080"}`,
		"com.demo", "--", "-reset", "1",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestCaptureSessionOnDemandAudioLifecycle(t *testing.T) {
	var attached atomic.Bool
	var accessCount, attachCount, detachCount atomic.Int32

	cs := &CaptureSession{
		audioAllowed: true,
		audioAccessFn: func(context.Context) error {
			accessCount.Add(1)
			return nil
		},
		audioAttachFn: func() error {
			if attached.CompareAndSwap(false, true) {
				attachCount.Add(1)
			}
			return nil
		},
		audioDetachFn: func() {
			if attached.CompareAndSwap(true, false) {
				detachCount.Add(1)
			}
		},
	}

	// 1. 刚打开投屏会话时支持音频，但尚未挂载 AVCaptureAudioDataOutput（不触发麦克风指示灯）
	if !cs.HasAudio() {
		t.Fatal("expected HasAudio() == true when audioAllowed")
	}
	if attached.Load() || accessCount.Load() != 0 || attachCount.Load() != 0 {
		t.Fatalf("audio must stay detached before OpenAudioReader: attached=%v access=%d attach=%d", attached.Load(), accessCount.Load(), attachCount.Load())
	}

	// 2. 开启声音/录屏时按需挂载音频输出
	r1, err := cs.OpenAudioReader(context.Background())
	if err != nil {
		t.Fatalf("first OpenAudioReader err = %v", err)
	}
	if !attached.Load() || attachCount.Load() != 1 || detachCount.Load() != 0 {
		t.Fatalf("expected audio attached once: attached=%v attach=%d detach=%d", attached.Load(), attachCount.Load(), detachCount.Load())
	}

	// 3. 新流替换旧流时，关闭旧流不得误摘除正在使用的音频输出
	r2, err := cs.OpenAudioReader(context.Background())
	if err != nil {
		t.Fatalf("replacement OpenAudioReader err = %v", err)
	}
	if !attached.Load() || attachCount.Load() != 1 || detachCount.Load() != 0 {
		t.Fatalf("replacing audio reader must keep audio attached: attached=%v attach=%d detach=%d", attached.Load(), attachCount.Load(), detachCount.Load())
	}
	_ = r1.Close()
	if !attached.Load() || detachCount.Load() != 0 {
		t.Fatalf("closing superseded reader must not detach audio: attached=%v detach=%d", attached.Load(), detachCount.Load())
	}

	// 4. 关闭当前活跃流后立即卸载音频输出，熄灭麦克风指示灯
	if err := r2.Close(); err != nil {
		t.Fatalf("close active reader err = %v", err)
	}
	if attached.Load() || detachCount.Load() != 1 {
		t.Fatalf("expected audio detached after closing active reader: attached=%v detach=%d", attached.Load(), detachCount.Load())
	}

	// 5. 再次开启声音时可重新挂载，随后与 CaptureSession.Close 并发关闭无死锁/无重复释放
	r3, err := cs.OpenAudioReader(context.Background())
	if err != nil {
		t.Fatalf("re-open OpenAudioReader err = %v", err)
	}
	if !attached.Load() || attachCount.Load() != 2 {
		t.Fatalf("expected audio re-attached: attached=%v attach=%d", attached.Load(), attachCount.Load())
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = r3.Close()
	}()
	go func() {
		defer wg.Done()
		_ = cs.Close()
	}()
	wg.Wait()
	if attached.Load() || detachCount.Load() != 2 {
		t.Fatalf("expected clean detach on concurrent close: attached=%v detach=%d", attached.Load(), detachCount.Load())
	}
	if cs.HasAudio() {
		t.Fatal("closed session must report HasAudio() == false")
	}
}

func TestCaptureSessionOnDemandAudioDeniedAndDisabled(t *testing.T) {
	// 1. DisableAudio=true（audioAllowed=false）不触发权限或挂载
	disabled := &CaptureSession{audioAllowed: false}
	if disabled.HasAudio() {
		t.Fatal("disabled audio session must report HasAudio() == false")
	}
	if _, err := disabled.OpenAudioReader(context.Background()); err == nil {
		t.Fatal("expected OpenAudioReader error when audio is disabled")
	}

	// 2. 麦克风权限被拒时绝不挂载音频输出
	var attachCalled atomic.Bool
	denied := &CaptureSession{
		audioAllowed: true,
		audioAccessFn: func(context.Context) error {
			return errors.New("microphone permission denied")
		},
		audioAttachFn: func() error {
			attachCalled.Store(true)
			return nil
		},
	}
	if _, err := denied.OpenAudioReader(context.Background()); err == nil {
		t.Fatal("expected error when audio permission denied")
	}
	if attachCalled.Load() {
		t.Fatal("audioAttachFn must not run when permission check fails")
	}
}
