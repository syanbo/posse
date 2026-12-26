package plugin

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExtractArchiveBlocksSymlinkChainEscape(t *testing.T) {
	t.Run("tar.gz", func(t *testing.T) {
		outer := t.TempDir()
		dst := filepath.Join(outer, "stage", "extract")
		if err := os.MkdirAll(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		archive := filepath.Join(outer, "evil.tar.gz")
		f, err := os.Create(archive)
		if err != nil {
			t.Fatal(err)
		}
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		writeHdr := func(h *tar.Header, body string) {
			t.Helper()
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if body != "" {
				if _, err := tw.Write([]byte(body)); err != nil {
					t.Fatal(err)
				}
			}
		}
		writeHdr(&tar.Header{
			Name:     "sub/d1/d2/d3/d4/d5/link1",
			Typeflag: tar.TypeSymlink,
			Linkname: "../../../../..",
			Mode:     0o777,
		}, "")
		writeHdr(&tar.Header{
			Name:     "sub/d1/d2/d3/d4/d5/link1/escape",
			Typeflag: tar.TypeSymlink,
			Linkname: "../../../../..",
			Mode:     0o777,
		}, "")
		writeHdr(&tar.Header{
			Name:     "sub/escape/pwned.txt",
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len("pwned")),
		}, "pwned")
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		if err := extractTarGz(archive, dst); err == nil {
			t.Fatal("extractTarGz unexpectedly allowed symlink-chain escape")
		}
		if _, err := os.Stat(filepath.Join(outer, "pwned.txt")); !os.IsNotExist(err) {
			t.Fatalf("escaped file exists outside dst: %v", err)
		}
	})

	t.Run("zip", func(t *testing.T) {
		outer := t.TempDir()
		dst := filepath.Join(outer, "stage", "extract")
		if err := os.MkdirAll(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		archive := filepath.Join(outer, "evil.zip")
		f, err := os.Create(archive)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		addSymlink := func(name, target string) {
			t.Helper()
			hdr := &zip.FileHeader{Name: name, Method: zip.Store}
			hdr.SetMode(os.ModeSymlink | 0o777)
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(target)); err != nil {
				t.Fatal(err)
			}
		}
		addSymlink("sub/d1/d2/d3/d4/d5/link1", "../../../../..")
		addSymlink("sub/d1/d2/d3/d4/d5/link1/escape", "../../../../..")
		w, err := zw.Create("sub/escape/pwned.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("pwned")); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		if err := extractZip(archive, dst); err == nil {
			t.Fatal("extractZip unexpectedly allowed symlink-chain escape")
		}
		if _, err := os.Stat(filepath.Join(outer, "pwned.txt")); !os.IsNotExist(err) {
			t.Fatalf("escaped file exists outside dst: %v", err)
		}
	})
}

func TestManagerDoesNotPoisonRunningOnStartupCrash(t *testing.T) {
	home := t.TempDir()
	plugDir := filepath.Join(home, "plugins", "crash.init")
	binDir := filepath.Join(plugDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	flagFile := filepath.Join(t.TempDir(), "should-crash")
	if err := os.WriteFile(flagFile, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 首次启动握手 hello 后在收到 plugin.init 时立即崩溃退出；删掉标志文件后第二次启动应可正常恢复响应。
	script := `#!/usr/bin/env python3
import json, os, socket, sys
fd = int(os.environ["POSSE_PLUGIN_FD"])
sock = socket.fromfd(fd, socket.AF_UNIX, socket.SOCK_STREAM)
f = sock.makefile("rwb", buffering=0)
hello = {"type":"hello","protocol":1,"id":"crash.init","version":"0.1.0"}
f.write((json.dumps(hello) + "\n").encode())
for raw in f:
    msg = json.loads(raw.decode())
    if msg.get("method") == "plugin.init":
        if os.path.exists(` + `"` + flagFile + `"` + `):
            sys.exit(1)
        f.write((json.dumps({"id": msg["id"], "result": {}}) + "\n").encode())
    elif msg.get("method") == "ping":
        f.write((json.dumps({"id": msg["id"], "result": {"pong": True}}) + "\n").encode())
    elif msg.get("method") == "plugin.shutdown":
        f.write((json.dumps({"id": msg["id"], "result": {}}) + "\n").encode())
        sys.exit(0)
`
	binPath := filepath.Join(binDir, "run.py")
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"schemaVersion":1,"id":"crash.init","name":"CrashInit","version":"0.1.0","runtime":{"type":"rpc","command":"bin/run.py"}}`
	if err := os.WriteFile(filepath.Join(plugDir, ManifestFilename), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := NewRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.UpdateEntry("crash.init", func(e *EntryState) { e.Enabled = true }); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(reg, ManagerOptions{Home: home})
	t.Cleanup(func() { mgr.Shutdown(context.Background()) })

	// 第一次调用：插件在 plugin.init 阶段崩溃，EnsureRunning 绝不能将死连接塞进 m.running 毒化后续调用。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = mgr.EnsureRunning(ctx, "crash.init")
	if err == nil {
		t.Fatal("expected EnsureRunning to fail when plugin crashes during plugin.init")
	}

	// 移除崩溃开关后再次调用必须自动拉起新进程并成功返回，而非永远报 "plugin connection closed"。
	if err := os.Remove(flagFile); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Pong bool `json:"pong"`
	}
	if err := mgr.Call(ctx, "crash.init", "ping", nil, &out); err != nil {
		t.Fatalf("plugin remained poisoned after startup crash: %v", err)
	}
	if !out.Pong {
		t.Fatalf("unexpected ping response: %+v", out)
	}

	// 确认状态字符串里不含永久残留错误
	for _, st := range mgr.Statuses(ctx) {
		if st.ID == "crash.init" && (!st.Running || strings.Contains(st.LastError, "exited")) {
			t.Fatalf("unexpected status after recovery: %+v", st)
		}
	}
}
