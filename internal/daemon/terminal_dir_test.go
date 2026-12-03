package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/internal/store"
)

func addDirWorkspace(t *testing.T, d *Daemon, path string) store.Workspace {
	t.Helper()
	res := call(t, d.projectAdd, map[string]any{"path": path}).(projectInfo)
	ws, err := d.store.Workspaces(res.ID)
	if err != nil || len(ws) != 1 {
		t.Fatalf("workspaces(%s) = %v, %v", res.ID, ws, err)
	}
	return ws[0]
}

func TestTerminalCreateDirectoryValidation(t *testing.T) {
	d, _ := newTestDaemon(t)
	create := func(wsID string) (any, error) {
		raw, _ := json.Marshal(terminalCreateParams{Workspace: wsID, Command: []string{"/bin/sh", "-c", "true"}})
		return d.terminalCreate(context.Background(), raw)
	}

	t.Run("missing and replaced by file", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "ws-missing")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		w := addDirWorkspace(t, d, dir)

		if err := os.RemoveAll(w.Path); err != nil {
			t.Fatal(err)
		}
		_, err := create(w.ID)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeNotFound {
			t.Fatalf("missing err = %v, want rpc.CodeNotFound", err)
		}
		if got, want := errtext.TextIn(errtext.ZH, err), "目录 "+w.Path+" 已经不在了"; got != want {
			t.Fatalf("translated = %q, want %q", got, want)
		}

		if err := os.WriteFile(w.Path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err = create(w.ID)
		if !errors.As(err, &re) || re.Code != rpc.CodeBadRequest {
			t.Fatalf("file err = %v, want rpc.CodeBadRequest", err)
		}
		if got, want := errtext.TextIn(errtext.ZH, err), filepath.Clean(w.Path)+" 不是文件夹"; got != want {
			t.Fatalf("translated = %q, want %q", got, want)
		}
	})

	t.Run("parent replaced by file", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "parent")
		child := filepath.Join(parent, "ws-parent")
		if err := os.MkdirAll(child, 0o755); err != nil {
			t.Fatal(err)
		}
		w := addDirWorkspace(t, d, child)

		if err := os.RemoveAll(parent); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(parent, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := create(w.ID)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeBadRequest {
			t.Fatalf("enotdir err = %v, want rpc.CodeBadRequest", err)
		}
		if got, want := errtext.TextIn(errtext.ZH, err), filepath.Clean(w.Path)+" 不是文件夹"; got != want {
			t.Fatalf("translated = %q, want %q", got, want)
		}
	})

	t.Run("symlink valid and broken", func(t *testing.T) {
		base := t.TempDir()
		target := filepath.Join(base, "real")
		link := filepath.Join(base, "link")
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		w := addDirWorkspace(t, d, link)
		if _, err := create(w.ID); err != nil {
			t.Fatalf("valid symlink failed: %v", err)
		}

		// 断链应按目录不存在处理。
		if err := os.RemoveAll(target); err != nil {
			t.Fatal(err)
		}
		_, err := create(w.ID)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeNotFound {
			t.Fatalf("broken symlink err = %v, want rpc.CodeNotFound", err)
		}
	})

	t.Run("permission denied", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory permissions")
		}
		parent := filepath.Join(t.TempDir(), "locked-parent")
		child := filepath.Join(parent, "ws-perm")
		if err := os.MkdirAll(child, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			os.Chmod(parent, 0o755)
			os.Chmod(child, 0o755)
		})
		w := addDirWorkspace(t, d, child)

		// 目标目录本身无进入权限（x）：os.Stat 仍成功，但 unix.Access(X_OK) 应报 permission_denied。
		if err := os.Chmod(child, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := create(w.ID)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("no-exec dir err = %v, want rpc.CodePermissionDenied", err)
		}
		if got, want := errtext.TextIn(errtext.ZH, err), "没有权限访问 "+w.Path; got != want {
			t.Fatalf("translated = %q, want %q", got, want)
		}

		// 上级目录无穿透权限：os.Stat 直接返 EACCES，也应归为 permission_denied。
		if err := os.Chmod(child, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(parent, 0o000); err != nil {
			t.Fatal(err)
		}
		_, err = create(w.ID)
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("no-traverse parent err = %v, want rpc.CodePermissionDenied", err)
		}
		if got, want := errtext.TextIn(errtext.ZH, err), "没有权限访问 "+w.Path; got != want {
			t.Fatalf("translated = %q, want %q", got, want)
		}
	})
}
