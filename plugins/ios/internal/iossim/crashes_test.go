package iossim

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sampleSimIPSWithASI = `{"app_name":"DemoApp","timestamp":"2026-12-22 15:20:00.00 +0800","app_version":"2.3.1","build_version":"42","platform":7,"bug_type":"309","os_version":"macOS 27.2.1 (26B131)","incident_id":"11111111-AAAA-BBBB-CCCC-000000000001","name":"DemoApp"}
{
  "pid": 43210,
  "cpuType": "ARM-64",
  "captureTime": "2026-12-22 15:20:00.1234 +0800",
  "incident": "11111111-AAAA-BBBB-CCCC-000000000001",
  "procName": "DemoApp",
  "procPath": "/Users/dev/Library/Developer/CoreSimulator/Devices/B5FE03A4-8473-4725-87ED-3A03895C5F9E/data/Containers/Bundle/Application/1234/DemoApp.app/DemoApp",
  "bundleInfo": {
    "CFBundleIdentifier": "com.example.demoapp",
    "CFBundleShortVersionString": "2.3.1",
    "CFBundleVersion": "42"
  },
  "coalitionName": "com.apple.CoreSimulator.SimDevice.B5FE03A4-8473-4725-87ED-3A03895C5F9E",
  "responsibleProc": "SimulatorTrampoline",
  "exception": {
    "type": "EXC_BAD_ACCESS",
    "signal": "SIGSEGV",
    "subtype": "KERN_INVALID_ADDRESS at 0x0000000000000010"
  },
  "termination": {
    "namespace": "SIGNAL",
    "code": 11,
    "indicator": "Segmentation fault: 11"
  },
  "asi": {
    "libswiftCore.dylib": ["DemoApp/HomeViewController.swift:42: Fatal error: Unexpectedly found nil"]
  },
  "faultingThread": 0,
  "lastExceptionBacktrace": [
    {"imageOffset": 164, "symbol": "__exceptionPreprocess", "symbolLocation": 164, "imageIndex": 1}
  ],
  "threads": [
    {
      "id": 1001,
      "queue": "com.apple.main-thread",
      "triggered": true,
      "frames": [
        {"imageOffset": 4096, "symbol": "HomeViewController.tapBuy()", "symbolLocation": 128, "imageIndex": 0, "sourceFile": "HomeViewController.swift", "sourceLine": 42},
        {"imageOffset": 8192, "symbol": "-[UIApplication sendAction:to:from:forEvent:]", "symbolLocation": 96, "imageIndex": 1},
        {"imageOffset": 12288, "symbol": "UIApplicationMain", "symbolLocation": 340, "imageIndex": 1}
      ]
    },
    {
      "id": 1002,
      "name": "com.apple.uikit.eventfetch-thread",
      "frames": [
        {"imageOffset": 512, "symbol": "mach_msg2_trap", "symbolLocation": 8, "imageIndex": 1}
      ]
    }
  ],
  "usedImages": [
    {"name": "DemoApp", "path": "/Users/dev/Library/Developer/CoreSimulator/Devices/B5FE03A4-8473-4725-87ED-3A03895C5F9E/data/Containers/Bundle/Application/1234/DemoApp.app/DemoApp", "base": 4294967296, "size": 65536},
    {"name": "UIKitCore", "path": "/Volumes/VOLUME/*/UIKitCore.framework/UIKitCore", "base": 6442450944, "size": 1048576}
  ]
}
`

const sampleMacHostIPS = `{"app_name":"node","timestamp":"2026-12-22 15:25:00.00 +0800","platform":1,"bug_type":"309","incident_id":"22222222-AAAA-BBBB-CCCC-000000000002","name":"node"}
{
  "pid": 9999,
  "captureTime": "2026-12-22 15:25:00.0000 +0800",
  "procName": "node",
  "procPath": "/opt/homebrew/bin/node",
  "exception": {"type": "EXC_CRASH", "signal": "SIGABRT"},
  "faultingThread": 0,
  "threads": [{"id": 1, "triggered": true, "frames": []}],
  "usedImages": []
}
`

const sampleOtherSimIPS = `{"app_name":"OtherApp","timestamp":"2026-12-22 15:24:00.00 +0800","platform":7,"bug_type":"309","incident_id":"33333333-AAAA-BBBB-CCCC-000000000003","name":"OtherApp"}
{
  "pid": 8888,
  "captureTime": "2026-12-22 15:24:00.0000 +0800",
  "procName": "OtherApp",
  "coalitionName": "com.apple.CoreSimulator.SimDevice.99999999-8888-7777-6666-555555555555",
  "exception": {"type": "EXC_CRASH", "signal": "SIGABRT"},
  "faultingThread": 0,
  "threads": [{"id": 1, "triggered": true, "frames": []}],
  "usedImages": []
}
`

const sampleLegacySimCrash = `Incident Identifier: 44444444-AAAA-BBBB-CCCC-000000000004
Process:         LegacyApp [7777]
Path:            /Users/dev/Library/Developer/CoreSimulator/Devices/B5FE03A4-8473-4725-87ED-3A03895C5F9E/data/Containers/Bundle/Application/ABCD/LegacyApp.app/LegacyApp
Identifier:      com.example.legacy
Version:         1.0 (10)
Code Type:       ARM-64
Date/Time:       2026-12-22 14:10:00 +0800
OS Version:      iOS 17.5

Exception Type:  EXC_CRASH (SIGABRT)
Exception Codes: 0x0000000000000000, 0x0000000000000000
Crashed Thread:  0

Application Specific Information:
*** Terminating app due to uncaught exception 'NSRangeException'

Last Exception Backtrace:
0   CoreFoundation  0x0000000180001000 __exceptionPreprocess + 164

Thread 0 Crashed:
0   libsystem_kernel.dylib  0x0000000180002000 __pthread_kill + 8
1   LegacyApp               0x0000000100004000 main + 64

Thread 1:
0   libsystem_kernel.dylib  0x0000000180003000 mach_msg_trap + 8
`

func TestListAndParseSimulatorCrashes(t *testing.T) {
	dir := t.TempDir()
	retired := filepath.Join(dir, "Retired")
	if err := os.MkdirAll(retired, 0o755); err != nil {
		t.Fatal(err)
	}

	writeFile := func(path, content string, mtime time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Date(2026, 12, 22, 15, 30, 0, 0, time.FixedZone("CST", 8*3600))
	writeFile(filepath.Join(dir, "DemoApp-2026-12-22-152000.ips"), sampleSimIPSWithASI, now.Add(-10*time.Minute))
	writeFile(filepath.Join(dir, "node-2026-12-22-152500.ips"), sampleMacHostIPS, now.Add(-5*time.Minute))
	writeFile(filepath.Join(dir, "OtherApp-2026-12-22-152400.ips"), sampleOtherSimIPS, now.Add(-6*time.Minute))
	writeFile(filepath.Join(dir, "LegacyApp_2026-12-22-141000.crash"), sampleLegacySimCrash, now.Add(-80*time.Minute))
	writeFile(filepath.Join(retired, "DemoApp-old.ips"), strings.ReplaceAll(sampleSimIPSWithASI, "000000000001", "000000000009"), now.Add(-3*time.Hour))

	targetUDID := "B5FE03A4-8473-4725-87ED-3A03895C5F9E"

	// 1. 严格 UDID 隔离：只命中目标模拟器的 2 份崩溃（DemoApp + LegacyApp），绝不混入 macOS node 或其他模拟器
	items, err := ListSimulatorCrashes(targetUDID, CrashListOptions{
		Dirs: []string{dir},
		Now:  now,
	})
	if err != nil {
		t.Fatalf("ListSimulatorCrashes: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 crashes for target sim, got %d: %+v", len(items), items)
	}
	if items[0].Process != "DemoApp" || items[1].Process != "LegacyApp" {
		t.Fatalf("unexpected sort order: %q, %q", items[0].Process, items[1].Process)
	}

	// 2. --since 过滤掉 80 分钟前的 LegacyApp
	recent, err := ListSimulatorCrashes(targetUDID, CrashListOptions{
		Dirs:  []string{dir},
		Since: 30 * time.Minute,
		Now:   now,
	})
	if err != nil || len(recent) != 1 || recent[0].Process != "DemoApp" {
		t.Fatalf("expected only DemoApp within 30m, got %+v (err=%v)", recent, err)
	}

	// 3. --process 按 bundleId 子串过滤
	byBundle, err := ListSimulatorCrashes(targetUDID, CrashListOptions{
		Dirs:    []string{dir},
		Process: "example.legacy",
		Now:     now,
	})
	if err != nil || len(byBundle) != 1 || byBundle[0].Process != "LegacyApp" {
		t.Fatalf("expected LegacyApp by bundleId filter, got %+v (err=%v)", byBundle, err)
	}

	// 4. 解析最新崩溃（截断到 2 帧）+ 验证符号化地址、源文件行号、ASI、LastExceptionBacktrace
	rep, err := ResolveSimulatorCrash(targetUDID, "latest", CrashListOptions{
		Dirs: []string{dir},
		Now:  now,
	}, CrashReadOptions{MaxFrames: 2})
	if err != nil {
		t.Fatalf("ResolveSimulatorCrash latest: %v", err)
	}
	if rep.Process != "DemoApp" || rep.BundleID != "com.example.demoapp" || rep.Version != "2.3.1 (42)" {
		t.Fatalf("unexpected metadata: %+v", rep.CrashSummary)
	}
	if rep.ExceptionType != "EXC_BAD_ACCESS" || rep.ExceptionSignal != "SIGSEGV" {
		t.Fatalf("unexpected exception: %s / %s", rep.ExceptionType, rep.ExceptionSignal)
	}
	if len(rep.ASI) != 1 || !strings.Contains(rep.ASI[0], "Unexpectedly found nil") {
		t.Fatalf("unexpected ASI: %+v", rep.ASI)
	}
	if len(rep.LastExceptionBacktrace) != 1 || rep.LastExceptionBacktrace[0].Symbol != "__exceptionPreprocess" {
		t.Fatalf("unexpected LastExceptionBacktrace: %+v", rep.LastExceptionBacktrace)
	}
	if len(rep.Threads) != 1 || !rep.Threads[0].Crashed || len(rep.Threads[0].Frames) != 2 || rep.Threads[0].TruncatedFrames != 1 {
		t.Fatalf("unexpected faulting thread: %+v", rep.Threads)
	}
	f0 := rep.Threads[0].Frames[0]
	if f0.Image != "DemoApp" || f0.Address != "0x0000000100001000" || f0.SourceFile != "HomeViewController.swift" || f0.SourceLine != 42 {
		t.Fatalf("unexpected frame 0: %+v", f0)
	}

	formatted := FormatCrashReport(rep)
	for _, want := range []string{
		"DemoApp [43210] (com.example.demoapp 2.3.1 (42))",
		"EXC_BAD_ACCESS (SIGSEGV)",
		"Fatal error: Unexpectedly found nil",
		"Last Exception Backtrace:",
		"Crashed Thread 0 (queue: com.apple.main-thread):",
		"HomeViewController.tapBuy() + 128 (HomeViewController.swift:42)",
		"1 more frames omitted",
	} {
		if !strings.Contains(formatted, want) {
			t.Fatalf("formatted report missing %q:\n%s", want, formatted)
		}
	}

	// 5. 按序号 "2" 读取旧式 .crash 文本报告并验证 AllThreads
	rep2, err := ResolveSimulatorCrash(targetUDID, "2", CrashListOptions{
		Dirs: []string{dir},
		Now:  now,
	}, CrashReadOptions{AllThreads: true})
	if err != nil {
		t.Fatalf("ResolveSimulatorCrash index 2: %v", err)
	}
	if rep2.Format != "crash" || rep2.Process != "LegacyApp" || len(rep2.Threads) != 2 {
		t.Fatalf("unexpected legacy crash parse: format=%q proc=%q threads=%d", rep2.Format, rep2.Process, len(rep2.Threads))
	}
	if !rep2.Threads[0].Crashed || len(rep2.Threads[0].Frames) != 2 || len(rep2.LastExceptionBacktrace) != 1 {
		t.Fatalf("unexpected legacy frames: %+v / %+v", rep2.Threads[0], rep2.LastExceptionBacktrace)
	}

	// 6. IncludeRetired 扫描 Retired 子目录
	withRetired, err := ListSimulatorCrashes(targetUDID, CrashListOptions{
		Dirs: []string{dir, retired},
		Now:  now,
	})
	if err != nil || len(withRetired) != 3 {
		t.Fatalf("expected 3 crashes with Retired, got %d (err=%v)", len(withRetired), err)
	}
}
