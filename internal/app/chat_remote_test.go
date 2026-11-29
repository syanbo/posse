package app

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"posse/internal/agent"
	"posse/internal/rpc"
)

func TestHostChatViewerAndDiscovery(t *testing.T) {
	a, f := requestTestApp(t, "remote")
	a.home, a.loaded = t.TempDir(), true
	local := filepath.Join(a.home, "local-chat")
	if err := agent.SetChatDir(a.home, local); err != nil {
		t.Fatal(err)
	}
	if a.chatPath() != "" || a.chatWorkspace() != nil {
		t.Fatal("remote chat fell back to local settings")
	}
	target := filepath.Join(t.TempDir(), "not-on-client")
	location := rpc.ChatLocation{Path: target, WorkspaceID: "target-w"}
	var writes atomic.Int32
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		if write, _ := rpc.DesktopMethod(p.Method); write {
			writes.Add(1)
		}
		switch p.Method {
		case "daemon.status":
			return daemonStatus{Chat: &location}, nil
		case "workspace.list":
			return []workspace{{ID: location.WorkspaceID, Kind: "main", Path: "/target/alias"}}, nil
		default:
			return nil, nil
		}
	}
	f.mu.Unlock()
	a.openChat(appL(), false)
	a.runPending()
	if writes.Load() != 0 || a.chatAdding != nil {
		t.Fatal("viewer created chat")
	}
	a.refresh()
	a.runPending()
	if a.chatPath() != target || a.chatWorkspace() == nil {
		t.Fatal("target chat metadata was not applied")
	}
	a.openChat(appL(), false)
	if a.selected != location.WorkspaceID || writes.Load() != 0 {
		t.Fatal("viewer could not select existing target chat")
	}
	for _, path := range []string{local, target} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("client touched %s: %v", path, err)
		}
	}
}

func TestHostChatCreateResult(t *testing.T) {
	// 仅切换到未创建的草稿页不发 chat.ensure、不提前写盘。
	{
		a, f := requestTestApp(t, "remote")
		takeRequestTestControl(t, a)
		a.loaded = true
		a.chatDir = filepath.Join(t.TempDir(), "not-on-client")
		var writes atomic.Int32
		f.mu.Lock()
		f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
			if write, _ := rpc.DesktopMethod(p.Method); write {
				writes.Add(1)
			}
			return nil, nil
		}
		f.mu.Unlock()
		a.openChat(appL(), false)
		a.runPending()
		if writes.Load() != 0 || a.chatAdding != nil || a.selected != chatVirtualID {
			t.Fatalf("selecting empty remote drafts wrote to target: writes=%d adding=%v sel=%q", writes.Load(), a.chatAdding != nil, a.selected)
		}
	}

	for _, mode := range []string{"success", "fresh", "unknown", "late"} {
		t.Run(mode, func(t *testing.T) {
			a, f := requestTestApp(t, "remote")
			takeRequestTestControl(t, a)
			a.loaded = true
			a.selected = historyBoardID
			a.chatDir = filepath.Join(t.TempDir(), "not-on-client")
			location := rpc.ChatLocation{Path: a.chatDir, WorkspaceID: "created-w"}
			identity := *a.request().client.Desktop
			entered, finish := make(chan struct{}), make(chan struct{})
			defer close(finish)
			var writes atomic.Int32
			f.mu.Lock()
			f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
				switch p.Method {
				case "chat.ensure":
					writes.Add(1)
					var body rpc.ChatEnsureParams
					if err := rpc.Decode(p.Params, &body); err != nil || body.ExpectedPath != location.Path || p.Desktop != identity {
						t.Error("chat target or identity changed")
					}
					close(entered)
					<-finish
					if mode == "unknown" {
						return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "desktop operation response was lost; inspect its status before trying again")
					}
					return location, nil
				case "daemon.status":
					return daemonStatus{Chat: &location}, nil
				case "workspace.list":
					return []workspace{{ID: location.WorkspaceID, Path: location.Path, Kind: "main"}}, nil
				default:
					return nil, nil
				}
			}
			f.mu.Unlock()
			// a.c 故意为空，调用必须使用捕获的 host Client。
			if mode == "fresh" {
				a.openChat(appL(), true)
			} else {
				a.ensureChatAnd(appL(), nil)
			}
			waitConnectionEvent(t, entered)
			a.openChat(appL(), true)
			if mode == "late" {
				takeRequestTestControl(t, a)
			}
			finish <- struct{}{}
			for a.chatAdding != nil {
				awaitHostUpdate(t, a)
			}
			if writes.Load() != 1 {
				t.Fatal("chat creation was replayed")
			}
			success := mode == "success" || mode == "fresh"
			if success && a.selected != location.WorkspaceID {
				t.Fatal("created chat was not selected")
			}
			if !success && a.selected != historyBoardID {
				t.Fatal("failed or stale result selected chat")
			}
			if picker := a.chatPicker; (picker != nil) != (mode == "fresh") || picker != nil && (!picker.launch || picker.workspace != location.WorkspaceID) {
				t.Fatalf("unexpected picker after creating chat: %+v", picker)
			}
			if mode == "unknown" && a.err == "" {
				t.Fatal("unknown outcome was hidden")
			}
			if mode == "late" && a.err != "" {
				t.Fatal("stale result reported an error")
			}
			if _, err := os.Stat(location.Path); !os.IsNotExist(err) {
				t.Fatalf("client created target directory: %v", err)
			}
		})
	}
}

func TestHostChatFolderMenu(t *testing.T) {
	a, f := requestTestApp(t, "remote")
	a.chatDir = "/target/chat"
	term := terminalInfo{Dir: "/target/chat/1114-1234"}
	var writes atomic.Int32
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) { writes.Add(1); return nil, nil }
	f.mu.Unlock()

	// 只读查看端既不提供本机访达入口，也隐藏「转为项目」写入口。
	seq := 0
	viewerMenu := newPopMenu(&seq, -1)
	a.chatFolderMenu(appL(), viewerMenu, term)
	if len(viewerMenu.items) != 0 {
		t.Fatalf("viewer saw remote chat folder actions: %+v", viewerMenu.items)
	}

	// 接管控制权后显示「转为项目」，仍不提供本机访达入口。
	takeRequestTestControl(t, a)
	seq = 0
	menu := newPopMenu(&seq, -1)
	a.chatFolderMenu(appL(), menu, term)
	var convert int
	for _, item := range menu.items {
		if item.label == appL().ChatOpenFolder() {
			t.Fatal("remote path offered a local Finder action")
		}
		if item.label == appL().ChatConvertProject() {
			convert = item.seq
		}
	}
	if convert == 0 {
		t.Fatal("convert action missing for controller")
	}
}
