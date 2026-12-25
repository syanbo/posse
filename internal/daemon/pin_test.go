package daemon

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/store"
)

func fakeAgentScript(name string) string {
	oscApp := map[string]string{
		"claude":      "claude-code",
		"codex":       "codex",
		"grok":        "grok-build",
		"antigravity": "antigravity",
	}[name]
	if oscApp != "" {
		return "#!/bin/sh\nprintf '\\033]7501;state=done:app=" + oscApp + "\\007'\nexec sleep 30\n"
	}
	return "#!/bin/sh\nexec sleep 30\n"
}

func installFakeAgent(t *testing.T, name string) {
	t.Helper()
	bin := t.TempDir()
	cmd := agent.Command[name]
	if cmd == "" {
		cmd = name
	}
	p := filepath.Join(bin, cmd)
	if err := os.WriteFile(p, []byte(fakeAgentScript(name)), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
}

func TestPinParkRestoreAndUnpin(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	installFakeAgent(t, "claude")
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	// 普通 shell 拒绝固定
	plain, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	rawPinPlain, _ := json.Marshal(map[string]any{"terminal": plain.ID, "pinned": true})
	if _, err := d.terminalPin(context.Background(), rawPinPlain); err == nil {
		t.Fatal("expected shell pin to fail")
	}

	// Agent 会话可以固定、改名，并在关闭后进入 parked 休眠态
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-pin-1"})
	call(t, d.terminalRename, map[string]any{"terminal": s.ID, "name": "Sticky Session"})

	info := call(t, d.terminalPin, map[string]any{"terminal": s.ID, "pinned": true}).(terminalInfo)
	if !info.Pinned || info.Parked {
		t.Fatalf("after pin = %+v", info)
	}

	// 关闭已固定会话：进程结束，转为 parked 保留在 workspaceList，不出现在 CLI terminalList
	res := call(t, d.terminalClose, map[string]any{"terminal": s.ID}).(map[string]any)
	if res["parked"] != true {
		t.Fatalf("close pinned result = %+v", res)
	}
	if d.liveSession(s.ID) != nil {
		t.Fatal("expected live session to be removed after close")
	}

	cliList := call(t, d.terminalList, map[string]any{"workspace": w.ID}).([]terminalInfo)
	for _, item := range cliList {
		if item.ID == s.ID {
			t.Fatalf("parked terminal should not appear in CLI terminalList: %+v", item)
		}
	}

	wsList := call(t, d.workspaceList, map[string]any{}).([]workspaceInfo)
	var found *terminalInfo
	for _, wi := range wsList {
		if wi.ID == w.ID {
			for i := range wi.Terminals {
				if wi.Terminals[i].ID == s.ID {
					found = &wi.Terminals[i]
				}
			}
		}
	}
	if found == nil || !found.Pinned || !found.Parked || found.Lost || found.Running || found.SessionID != "sid-pin-1" || found.Name != "Sticky Session" {
		t.Fatalf("parked terminal in workspaceList = %+v", found)
	}

	// 休眠态可以重命名，不会拉起进程
	renamed := call(t, d.terminalRename, map[string]any{"terminal": s.ID, "name": "Renamed Sticky"}).(terminalInfo)
	if !renamed.Parked || !renamed.Pinned || renamed.Name != "Renamed Sticky" {
		t.Fatalf("renamed parked = %+v", renamed)
	}
	if d.liveSession(s.ID) != nil {
		t.Fatal("rename should not restore parked terminal")
	}

	// 手机端 State 能看到 parked 项且携带 pinned/parked 标记
	mState := mobileHost{d}.State()
	var mFound bool
	for _, mw := range mState.Workspaces {
		if mw.ID == w.ID {
			for _, mt := range mw.Terminals {
				if mt.ID == s.ID {
					mFound = true
					if !mt.Pinned || !mt.Parked || mt.Lost || mt.Running || mt.Title != "Renamed Sticky" {
						t.Fatalf("mobile parked terminal = %+v", mt)
					}
				}
			}
		}
	}
	if !mFound {
		t.Fatal("parked terminal missing from mobile State")
	}

	// restoreAll 只恢复 lost，不拉起 parked
	d.restoreAll()
	if d.liveSession(s.ID) != nil {
		t.Fatal("restoreAll should not restore parked terminal")
	}

	// 模拟常驻进程重启与 PruneTerminals：parked 记录保留
	if _, err := d.store.MarkRunningLost(nil); err != nil {
		t.Fatal(err)
	}
	if err := d.store.PruneTerminals(); err != nil {
		t.Fatal(err)
	}
	stored, err := d.store.DormantTerminal(s.ID)
	if err != nil || stored.State != "parked" || !stored.Pinned {
		t.Fatalf("after restart prune: %+v, err=%v", stored, err)
	}

	// 通用 restoreTerminal 只恢复 lost，绝不隐式唤醒 parked
	if _, err := d.restoreTerminal(s.ID, 80, 24); err == nil {
		t.Fatal("restoreTerminal must not implicitly wake parked terminal")
	}

	// 显式 terminal.resume 恢复：复用原 ID、名称、保持 pinned=true
	resumedInfo := call(t, d.terminalResume, map[string]any{"terminal": s.ID, "cols": 80, "rows": 24}).(terminalInfo)
	if resumedInfo.ID != s.ID || !resumedInfo.Pinned || resumedInfo.Parked || resumedInfo.Name != "Renamed Sticky" {
		t.Fatalf("resumed terminalInfo = %+v", resumedInfo)
	}
	revived := d.liveSession(s.ID)
	if revived == nil || !revived.isPinned() || revived.userName() != "Renamed Sticky" {
		t.Fatalf("revived session = %+v", revived)
	}

	// 再次关闭进入 parked，然后取消固定彻底移除
	call(t, d.terminalClose, map[string]any{"terminal": s.ID})
	unpinRes := call(t, d.terminalPin, map[string]any{"terminal": s.ID, "pinned": false}).(map[string]any)
	if unpinRes["removed"] != s.ID {
		t.Fatalf("unpin parked result = %+v", unpinRes)
	}
	if _, err := d.store.DormantTerminal(s.ID); err != store.ErrNotFound {
		t.Fatalf("expected ErrNotFound after unpin parked, got %v", err)
	}
}

func TestCloseWithPinAndChatFolderProtection(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", "/usr/bin:/bin")
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	// 模拟聊天子文件夹
	chatDir := filepath.Join(w.Path, "0615-1200")
	if err := os.MkdirAll(chatDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: chatDir})
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-chat-1"})
	d.saveResume(s, false)
	if err := d.store.SetTerminalResume(s.ID, "claude", "sid-chat-1", chatDir, "", ""); err != nil {
		t.Fatal(err)
	}

	// 独立 RPC terminal.park 一步「固定并关闭」
	res := call(t, d.terminalPark, map[string]any{"terminal": s.ID}).(map[string]any)
	if res["parked"] != true {
		t.Fatalf("terminal.park result = %+v", res)
	}
	// 聊天子目录应当被保留，不能被删除
	if _, err := os.Stat(chatDir); err != nil {
		t.Fatalf("chat folder should be kept while parked: %v", err)
	}

	// 重复对已休眠项调用普通 terminal.close 保持幂等，绝不删除记录或聊天目录
	res2 := call(t, d.terminalClose, map[string]any{"terminal": s.ID}).(map[string]any)
	if res2["parked"] != true {
		t.Fatalf("repeated close on parked = %+v, want parked=true", res2)
	}
	stored, err := d.store.ParkedTerminal(s.ID)
	if err != nil || stored.State != "parked" || !stored.Pinned {
		t.Fatalf("stored after repeated close = %+v, err=%v", stored, err)
	}
	if _, err := os.Stat(chatDir); err != nil {
		t.Fatalf("chat folder should survive repeated close while parked: %v", err)
	}

	// 只有显式取消固定（移除休眠项）后，空的聊天子目录才被清理
	call(t, d.terminalPin, map[string]any{"terminal": s.ID, "pinned": false})
	if _, err := os.Stat(chatDir); !os.IsNotExist(err) {
		t.Fatalf("chat folder should be removed after unpinning parked terminal, err=%v", err)
	}

	// 对普通 shell 使用 terminal.park 应拒绝
	plain, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"terminal": plain.ID})
	_, err = d.terminalPark(context.Background(), raw)
	if err == nil {
		t.Fatal("expected terminal.park on shell to fail")
	}
	var re *rpc.Error
	if !rpcErrorCode(err, rpc.CodeBadRequest, &re) {
		t.Fatalf("expected bad_request error, got %v", err)
	}
}

func TestParkedOldExitAfterReviveDoesNotClobberRunning(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	installFakeAgent(t, "claude")
	oldSettle := resumeSettle
	resumeSettle = 80 * time.Millisecond
	t.Cleanup(func() { resumeSettle = oldSettle })

	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-revive-gen"})

	// 固定并休眠（旧 PTY 退出会排期 resumeSettle 后的 onExitGen）
	call(t, d.terminalPark, map[string]any{"terminal": s.ID})
	// 在 resumeSettle 触发前立刻恢复同一终端 ID
	call(t, d.terminalResume, map[string]any{"terminal": s.ID, "cols": 80, "rows": 24})

	// 等旧进程的延迟退出回调跑完
	time.Sleep(160 * time.Millisecond)

	// 新进程仍为 running，MarkRunningLost 必须能标成 lost（不能被旧回调改成 exited）
	n, err := d.store.MarkRunningLost(nil)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("MarkRunningLost affected %d rows, want 1 (old exit callback clobbered revived terminal)", n)
	}
}

func TestParkedReadAndSubscribeDoNotWake(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", "/usr/bin:/bin")
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-read-nowake"})
	call(t, d.terminalPark, map[string]any{"terminal": s.ID})

	rawRead, _ := json.Marshal(map[string]any{"terminal": s.ID})
	if _, err := d.terminalRead(context.Background(), rawRead); err == nil {
		t.Fatal("terminal.read must not wake parked terminal")
	}
	if _, err := d.terminalShow(context.Background(), rawRead); err == nil {
		t.Fatal("terminal.show must not wake parked terminal")
	}
	if got := (mobileHost{d}).Restore(s.ID); got != nil {
		t.Fatal("mobileHost.Restore must not wake parked terminal")
	}
	if d.liveSession(s.ID) != nil {
		t.Fatal("parked terminal was unexpectedly woken")
	}
}

func TestParkedDisabledAgentKeepsRecordAndReturnsError(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", "/usr/bin:/bin")
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-disabled-keep"})
	call(t, d.terminalPark, map[string]any{"terminal": s.ID})

	// 禁用 claude，模拟 Agent 不可用
	if err := agent.SetEnabled(d.cfg.Home, "claude", false); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(map[string]any{"terminal": s.ID})
	if _, err := d.terminalResume(context.Background(), raw); err == nil {
		t.Fatal("expected terminal.resume to fail when agent is disabled")
	}
	if d.liveSession(s.ID) != nil {
		t.Fatal("disabled agent resume must not launch a fallback shell")
	}
	stored, err := d.store.ParkedTerminal(s.ID)
	if err != nil {
		t.Fatalf("parked record should be preserved on failed resume: %v", err)
	}
	if stored.Agent != "claude" || stored.SessionID != "sid-disabled-keep" || !stored.Pinned {
		t.Fatalf("parked record corrupted after failed resume: %+v", stored)
	}
}

func TestChatFolderProtectionAcrossDormantAndOriginalDir(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", "/usr/bin:/bin")
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	chatA := filepath.Join(w.Path, "0615-1201")
	chatB := filepath.Join(w.Path, "0615-1202")
	for _, dir := range []string{chatA, chatB} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 场景 1：父会话在 chatA 休眠后，同目录的 worker 关闭不能删掉 chatA
	parent, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: chatA})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: chatA})
	if err != nil {
		t.Fatal(err)
	}
	call(t, d.terminalPark, map[string]any{"terminal": parent.ID})
	call(t, d.terminalClose, map[string]any{"terminal": worker.ID})
	if _, err := os.Stat(chatA); err != nil {
		t.Fatalf("chatA should be kept while parked parent references it: %v", err)
	}

	// 场景 2：父会话原始归属在 chatA，但前台 cwd 切到了 chatB；取消固定时应删 chatA、保留 chatB
	if err := d.store.SetTerminalResume(parent.ID, "claude", "sid-chat-ab", chatB, "", ""); err != nil {
		t.Fatal(err)
	}
	call(t, d.terminalPin, map[string]any{"terminal": parent.ID, "pinned": false})
	if _, err := os.Stat(chatA); !os.IsNotExist(err) {
		t.Fatalf("chatA should be removed after unpinning its owner, err=%v", err)
	}
	if _, err := os.Stat(chatB); err != nil {
		t.Fatalf("chatB must NOT be deleted when unpinning chatA owner: %v", err)
	}
}

func TestParkedCacheInvalidationDedupAndHandoffGuards(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", "/usr/bin:/bin")
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	// 1. 先查空列表触发 noParked 缓存，再休眠新会话必须立即可见
	if got := d.parkedIn(""); len(got) != 0 {
		t.Fatalf("initial parkedIn = %d, want 0", len(got))
	}
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	// 2. terminalInfos 必须按 ID 去重
	dup := d.terminalInfos([]*session{s}, []store.Terminal{{ID: s.ID, WorkspaceID: w.ID, State: "parked", Pinned: true}})
	if len(dup) != 1 {
		t.Fatalf("terminalInfos duplicated same ID: got %d entries", len(dup))
	}

	// 3. 交接封锁期（desktop.blocked=true），手机端 pin/park/close/resume/rename/restart 全部返回 CodeBusy
	d.desktop.mu.Lock()
	d.desktop.blocked = true
	d.desktop.mu.Unlock()
	mh := mobileHost{d: d}
	for name, opErr := range map[string]error{
		"PinTerminal":     mh.PinTerminal(s.ID, true, false),
		"ParkTerminal":    mh.ParkTerminal(s.ID),
		"CloseTerminal":   mh.CloseTerminal(s.ID),
		"ResumeTerminal":  mh.ResumeTerminal(s.ID),
		"RenameTerminal":  mh.RenameTerminal(s.ID, "New Name"),
		"RestartTerminal": mh.RestartTerminal(t.Context(), s.ID),
	} {
		var re *rpc.Error
		if !rpcErrorCode(opErr, rpc.CodeBusy, &re) {
			t.Fatalf("%s during handoff = %v, want CodeBusy", name, opErr)
		}
	}
	d.desktop.mu.Lock()
	d.desktop.blocked = false
	d.desktop.mu.Unlock()

	// 解除封锁后正常 park，且 parkedIn 能立即查到
	if err := mh.ParkTerminal(s.ID); err != nil {
		t.Fatalf("mh.ParkTerminal failed: %v", err)
	}
	if got := d.parkedIn(""); len(got) != 1 || got[0].ID != s.ID {
		t.Fatalf("parkedIn after park = %+v, want [%s]", got, s.ID)
	}
}

func TestPinnedNaturalExitCanStillParkAndSurviveRestart(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	installFakeAgent(t, "claude")
	oldSettle := resumeSettle
	resumeSettle = 40 * time.Millisecond
	t.Cleanup(func() { resumeSettle = oldSettle })

	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	// 启动后很快自然退出的已固定会话
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "sleep 0.05"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-nat-exit"})
	call(t, d.terminalPin, map[string]any{"terminal": s.ID, "pinned": true})

	// 等 PTY 自然退出并且超过 resumeSettle
	time.Sleep(180 * time.Millisecond)

	// 桌面随后关闭这个已退出标签，必须成功收进 parked 且不能报 terminal state changed
	res := call(t, d.terminalClose, map[string]any{"terminal": s.ID}).(map[string]any)
	if res["parked"] != true {
		t.Fatalf("close naturally-exited pinned terminal = %+v, want parked=true", res)
	}
	if err := d.store.PruneTerminals(); err != nil {
		t.Fatal(err)
	}
	stored, err := d.store.ParkedTerminal(s.ID)
	if err != nil || stored.State != "parked" || !stored.Pinned {
		t.Fatalf("parked record lost after natural exit + prune: %+v err=%v", stored, err)
	}
}

func TestParkedOldMetadataMissingCLIDupSessionAndExplicitBool(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	installFakeAgent(t, "claude")
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	// 1. 休眠后恢复到第 2 代，第 1 代的旧 SetTerminalResumeGen 绝不能覆写第 2 代会话 ID
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-gen1"})
	call(t, d.terminalPark, map[string]any{"terminal": s.ID})
	call(t, d.terminalResume, map[string]any{"terminal": s.ID, "cols": 80, "rows": 24})
	s2 := d.liveSession(s.ID)
	if s2 == nil || s2.runGen <= 1 {
		t.Fatalf("expected revived runGen > 1, got %+v", s2)
	}
	ok, err := d.store.SetTerminalResumeGen(s.ID, s2.runGen, "claude", "sid-gen2", w.Path, "", "")
	if err != nil || !ok {
		t.Fatalf("update gen2 resume failed: ok=%v err=%v", ok, err)
	}
	okOld, err := d.store.SetTerminalResumeGen(s.ID, 1, "claude", "sid-stale", w.Path, "", "")
	if err != nil || okOld {
		t.Fatalf("stale gen1 update should be rejected: ok=%v err=%v", okOld, err)
	}
	rec, err := d.store.TerminalResume(s.ID)
	if err != nil || rec.SessionID != "sid-gen2" {
		t.Fatalf("gen2 session_id clobbered: %+v err=%v", rec, err)
	}

	// 2. 缺少 pinned 或 pinned=null 时 terminal.pin 必须报 bad_request 且保留休眠项；
	// ifNotParked=true 对已休眠项取消固定必须返回 conflict 而不误删休眠记录。
	call(t, d.terminalPark, map[string]any{"terminal": s.ID})
	for _, body := range []string{`{"terminal":"` + s.ID + `"}`, `{"terminal":"` + s.ID + `","pinned":null}`} {
		_, err := d.terminalPin(context.Background(), json.RawMessage(body))
		var re *rpc.Error
		if !rpcErrorCode(err, rpc.CodeBadRequest, &re) {
			t.Fatalf("terminal.pin(%s) = %v, want bad_request", body, err)
		}
	}
	{
		rawGuard, _ := json.Marshal(map[string]any{"terminal": s.ID, "pinned": false, "ifNotParked": true})
		_, err := d.terminalPin(context.Background(), rawGuard)
		var re *rpc.Error
		if !rpcErrorCode(err, rpc.CodeConflict, &re) {
			t.Fatalf("terminal.pin(ifNotParked=true) on parked = %v, want conflict", err)
		}
	}
	if _, err := d.store.ParkedTerminal(s.ID); err != nil {
		t.Fatalf("parked record deleted by malformed or guarded terminal.pin: %v", err)
	}

	// 3. 另一终端已在运行同 Agent + 同会话 ID 时，terminal.resume 必须拒绝并保留休眠记录
	other, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, other.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-gen2"})
	rawResume, _ := json.Marshal(map[string]any{"terminal": s.ID})
	_, err = d.terminalResume(context.Background(), rawResume)
	var re *rpc.Error
	if !rpcErrorCode(err, rpc.CodeConflict, &re) {
		t.Fatalf("duplicate session resume = %v, want conflict", err)
	}
	if d.liveSession(s.ID) != nil {
		t.Fatal("duplicate session resume unexpectedly launched second terminal")
	}
	call(t, d.terminalClose, map[string]any{"terminal": other.ID})

	// 4. 卸载的 Agent（即便安装缓存仍是正命中，只要 PATH 与隔离后的 shell 里已无该命令）恢复必须失败且保留休眠记录
	emptyHome := t.TempDir()
	isoShell := filepath.Join(emptyHome, "iso-sh")
	if err := os.WriteFile(isoShell, []byte("#!/bin/sh\nwhile [ \"$#\" -gt 0 ]; do case \"$1\" in -c) shift; exec /bin/sh -c \"$1\" ;; *) shift ;; esac; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", isoShell)
	t.Setenv("HOME", emptyHome)
	t.Setenv("ZDOTDIR", emptyHome)
	t.Setenv("PATH", "/usr/bin:/bin")
	d.userZdotdir = emptyHome
	d.agents.mu.Lock()
	d.agents.installed = []string{"claude"}
	d.agents.path = "/usr/bin:/bin"
	d.agents.mu.Unlock()
	if _, err := d.terminalResume(context.Background(), rawResume); err == nil {
		t.Fatal("expected resume of uninstalled claude CLI (despite stale cache) to fail")
	}
	if d.liveSession(s.ID) != nil {
		t.Fatal("missing CLI resume must not open shell")
	}
	if stored, err := d.store.ParkedTerminal(s.ID); err != nil || stored.Agent != "claude" || stored.SessionID != "sid-gen2" {
		t.Fatalf("parked record lost after missing CLI resume: %+v err=%v", stored, err)
	}
}

func TestNaturalExitMobileResumeAndExitDelayChatDirProtection(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	installFakeAgent(t, "claude")
	oldSettle := resumeSettle
	resumeSettle = 500 * time.Millisecond
	t.Cleanup(func() { resumeSettle = oldSettle })

	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	chatDir := filepath.Join(w.Path, "0615-1401")
	if err := os.MkdirAll(chatDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A 是固定会话，很快自然退出；B 与 A 共用 chatDir，在 A 退出后的 5 秒等待期内关闭 B，不能删掉 chatDir
	sA, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "sleep 0.04"}, "claude", 80, 24, store.Terminal{Cwd: chatDir})
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, sA.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-nat-mobile"})
	call(t, d.terminalPin, map[string]any{"terminal": sA.ID, "pinned": true})

	sB, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: chatDir})
	if err != nil {
		t.Fatal(err)
	}
	// 轮询等 A 自然退出，再在 resumeSettle 等待期内关闭 B
	exitDeadline := time.Now().Add(3 * time.Second)
	for sA.Running() {
		if time.Now().After(exitDeadline) {
			t.Fatal("expected sA to have exited naturally")
		}
		time.Sleep(10 * time.Millisecond)
	}
	call(t, d.terminalClose, map[string]any{"terminal": sB.ID})
	if _, err := os.Stat(chatDir); err != nil {
		t.Fatalf("chatDir deleted during pinned terminal exit delay: %v", err)
	}

	// 等超过 resumeSettle：A 在库里转为 parked，带 ifNotParked 的旧运行态取消固定必须拒绝且不清空休眠记录
	parkDeadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := d.store.ParkedTerminal(sA.ID); err == nil {
			break
		}
		if time.Now().After(parkDeadline) {
			t.Fatal("expected sA to transition to parked after resumeSettle")
		}
		time.Sleep(20 * time.Millisecond)
	}
	{
		rawGuard, _ := json.Marshal(map[string]any{"terminal": sA.ID, "pinned": false, "ifNotParked": true})
		_, err := d.terminalPin(context.Background(), rawGuard)
		var re *rpc.Error
		if !rpcErrorCode(err, rpc.CodeConflict, &re) {
			t.Fatalf("guarded unpin on naturally-exited parked terminal = %v, want conflict", err)
		}
		if _, err := d.store.ParkedTerminal(sA.ID); err != nil {
			t.Fatalf("guarded unpin cleared naturally-exited parked row: %v", err)
		}
	}
	// 手机 ResumeTerminal 必须拉起新运行中进程并释放旧实例资源（0x0）
	mh := mobileHost{d: d}
	if err := mh.ResumeTerminal(sA.ID); err != nil {
		t.Fatalf("mh.ResumeTerminal on naturally-exited parked session failed: %v", err)
	}
	live := d.liveSession(sA.ID)
	if live == nil || !live.Running() || live == sA {
		t.Fatalf("expected fresh running session after mobile resume, got live=%+v running=%v same=%v", live, live != nil && live.Running(), live == sA)
	}
	if cols, rows := sA.Size(); cols != 0 || rows != 0 {
		t.Fatalf("expected replaced naturally-exited terminal to be closed (0x0), got %dx%d", cols, rows)
	}
}

func TestParkedResumeUsesTargetDirShellEnvironment(t *testing.T) {
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	dirWithCLI := filepath.Join(w.Path, "with-cli")
	dirWithoutCLI := filepath.Join(w.Path, "without-cli")
	cliBin := filepath.Join(t.TempDir(), "bin")
	for _, p := range []string{dirWithCLI, dirWithoutCLI, cliBin} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cliBin, "claude"), []byte(fakeAgentScript("claude")), 0o755); err != nil {
		t.Fatal(err)
	}
	// 自定义 shell：仅当工作目录为 dirWithCLI 时才把 cliBin 加入 PATH
	dirAwareShell := filepath.Join(t.TempDir(), "dir-aware-sh")
	script := "#!/bin/sh\n" +
		"export PATH=/usr/bin:/bin\n" +
		"if [ \"$(pwd -P)\" = \"$(cd '" + dirWithCLI + "' && pwd -P)\" ]; then export PATH='" + cliBin + "':\"$PATH\"; fi\n" +
		"while [ \"$#\" -gt 0 ]; do case \"$1\" in -c) shift; exec /bin/sh -c \"$1\" ;; *) shift ;; esac; done\n"
	if err := os.WriteFile(dirAwareShell, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", dirAwareShell)
	t.Setenv("PATH", "/usr/bin:/bin")

	// 1. 目标目录无 CLI（即便全局安装缓存说有 claude）：恢复必须失败并保留 parked 记录
	d.agents.mu.Lock()
	d.agents.installed = []string{"claude"}
	d.agents.mu.Unlock()
	sNo, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: dirWithoutCLI})
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, sNo.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-no-cli"})
	call(t, d.terminalPark, map[string]any{"terminal": sNo.ID})
	if err := d.store.SetTerminalResume(sNo.ID, "claude", "sid-no-cli", dirWithoutCLI, "", ""); err != nil {
		t.Fatal(err)
	}
	rawNo, _ := json.Marshal(map[string]any{"terminal": sNo.ID})
	if _, err := d.terminalResume(context.Background(), rawNo); err == nil {
		t.Fatal("expected resume in dirWithoutCLI to fail")
	}
	if _, err := d.store.ParkedTerminal(sNo.ID); err != nil {
		t.Fatalf("parked row lost when target dir lacks CLI: %v", err)
	}

	// 2. 目标目录有 CLI（即便全局安装缓存没有 claude）：恢复必须成功
	d.agents.mu.Lock()
	d.agents.installed = []string{"codex"}
	d.agents.mu.Unlock()
	sYes, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: dirWithCLI})
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, sYes.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-yes-cli"})
	call(t, d.terminalPark, map[string]any{"terminal": sYes.ID})
	if err := d.store.SetTerminalResume(sYes.ID, "claude", "sid-yes-cli", dirWithCLI, "", ""); err != nil {
		t.Fatal(err)
	}
	resumed := call(t, d.terminalResume, map[string]any{"terminal": sYes.ID, "cols": 80, "rows": 24}).(terminalInfo)
	if !resumed.Running {
		t.Fatalf("expected resume in dirWithCLI to succeed, got %+v", resumed)
	}
}

func TestParkedResumeUsesActualPTYShellEnvironment(t *testing.T) {
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	cliBin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(cliBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cliBin, "claude"), []byte(fakeAgentScript("claude")), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. 仅在真实 PTY（[ -t 0 ]）里可见 CLI：恢复必须成功
	ttyOnlyShell := filepath.Join(t.TempDir(), "tty-only-sh")
	ttyOnlyScript := "#!/bin/sh\n" +
		"export PATH=/usr/bin:/bin\n" +
		"if [ -t 0 ]; then export PATH='" + cliBin + "':\"$PATH\"; fi\n" +
		"while [ \"$#\" -gt 0 ]; do case \"$1\" in -c) shift; exec /bin/sh -c \"$1\" ;; *) shift ;; esac; done\n"
	if err := os.WriteFile(ttyOnlyShell, []byte(ttyOnlyScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", ttyOnlyShell)
	t.Setenv("PATH", "/usr/bin:/bin")

	s1, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, s1.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-tty-only"})
	call(t, d.terminalPark, map[string]any{"terminal": s1.ID})
	resumed := call(t, d.terminalResume, map[string]any{"terminal": s1.ID, "cols": 80, "rows": 24}).(terminalInfo)
	if !resumed.Running {
		t.Fatalf("expected resume with TTY-only CLI to succeed, got %+v", resumed)
	}

	// 2. 仅在无 PTY（[ ! -t 0 ]）里可见 CLI：恢复必须失败，且完整保留原休眠记录
	nonTTYOnlyShell := filepath.Join(t.TempDir(), "nontty-only-sh")
	nonTTYOnlyScript := "#!/bin/sh\n" +
		"export PATH=/usr/bin:/bin\n" +
		"if [ ! -t 0 ]; then export PATH='" + cliBin + "':\"$PATH\"; fi\n" +
		"while [ \"$#\" -gt 0 ]; do case \"$1\" in -c) shift; exec /bin/sh -c \"$1\" ;; *) shift ;; esac; done\n"
	if err := os.WriteFile(nonTTYOnlyShell, []byte(nonTTYOnlyScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", nonTTYOnlyShell)
	t.Setenv("PATH", "/usr/bin:/bin")

	s2, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, s2.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-nontty-only"})
	call(t, d.terminalPark, map[string]any{"terminal": s2.ID})
	raw2, _ := json.Marshal(map[string]any{"terminal": s2.ID})
	if _, err := d.terminalResume(context.Background(), raw2); err == nil {
		t.Fatal("expected resume with non-TTY-only CLI to fail")
	}
	if d.liveSession(s2.ID) != nil {
		t.Fatal("failed TTY receipt must not register live session")
	}
	if stored, err := d.store.ParkedTerminal(s2.ID); err != nil || stored.SessionID != "sid-nontty-only" || stored.RunGen != 1 {
		t.Fatalf("parked row must stay untouched after failed TTY receipt: %+v err=%v", stored, err)
	}
}

func TestChatFolderCleanupPreservesOtherResumeCwdAndTaskCloseHandoff(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", "/usr/bin:/bin")
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	chatA := filepath.Join(w.Path, "0615-1301")
	chatB := filepath.Join(w.Path, "0615-1302")
	for _, dir := range []string{chatA, chatB} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// A 原始目录在 chatA，但恢复目录 Cwd 移到 chatB；B 拥有 chatB
	sA, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: chatA})
	if err != nil {
		t.Fatal(err)
	}
	sB, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: chatB})
	if err != nil {
		t.Fatal(err)
	}
	call(t, d.terminalPark, map[string]any{"terminal": sA.ID})
	if err := d.store.SetTerminalResume(sA.ID, "claude", "sid-a", chatB, "", ""); err != nil {
		t.Fatal(err)
	}
	call(t, d.terminalPark, map[string]any{"terminal": sB.ID})

	// 取消 B 的固定：因为 A 的恢复 Cwd 仍指向 chatB，chatB 不能被删掉
	call(t, d.terminalPin, map[string]any{"terminal": sB.ID, "pinned": false})
	if _, err := os.Stat(chatB); err != nil {
		t.Fatalf("chatB should be preserved while parked A has Cwd=chatB: %v", err)
	}

	// task.close 在交接封锁期必须返回 CodeBusy，解除后彻底销毁已固定 worker
	worker, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	call(t, d.terminalPin, map[string]any{"terminal": worker.ID, "pinned": true})
	taskID := store.NewID("k_")
	if err := d.store.AddTask(store.Task{
		ID: taskID, Title: "test worker", WorkspaceID: w.ID, Worker: worker.ID,
		Agent: "claude", Status: store.TaskRunning, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	d.desktop.mu.Lock()
	d.desktop.blocked = true
	d.desktop.mu.Unlock()
	rawTaskClose, _ := json.Marshal(map[string]any{"task": taskID})
	_, err = d.taskClose(context.Background(), rawTaskClose)
	var re *rpc.Error
	if !rpcErrorCode(err, rpc.CodeBusy, &re) {
		t.Fatalf("task.close during handoff = %v, want CodeBusy", err)
	}
	if d.liveSession(worker.ID) == nil {
		t.Fatal("worker should remain alive when task.close is blocked by handoff")
	}

	d.desktop.mu.Lock()
	d.desktop.blocked = false
	d.desktop.mu.Unlock()
	call(t, d.taskClose, map[string]any{"task": taskID})
	if d.liveSession(worker.ID) != nil {
		t.Fatal("worker should be stopped after task.close")
	}
	if _, err := d.store.ParkedTerminal(worker.ID); err != store.ErrNotFound {
		t.Fatalf("task.close should destroy worker rather than leaving orphaned parked record, err=%v", err)
	}
}

func TestParkedResumeNonExecutableCLIStaysParked(t *testing.T) {
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	cases := []struct {
		name   string
		script string
	}{
		{"bad-interpreter", "#!/nonexistent/posse-missing-node\nexec sleep 30\n"},
		{"bad-env-interpreter", "#!/usr/bin/env posse-missing-node-xyz\nexec sleep 30\n"},
		{"delayed-wrapper-missing-interpreter", "#!/bin/sh\nsleep 0.65\nexec /nonexistent/posse-missing-node\n"},
		{"delayed-perl-wrapper-missing-interpreter", "#!/usr/bin/perl\nselect(undef, undef, undef, 0.65);\nexec('/nonexistent/posse-missing-node') or die \"No such file or directory\\n\";\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cliBin := filepath.Join(t.TempDir(), "bin")
			if err := os.MkdirAll(cliBin, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cliBin, "claude"), []byte(tc.script), 0o755); err != nil {
				t.Fatal(err)
			}
			isoShell := filepath.Join(t.TempDir(), "iso-sh")
			isoScript := "#!/bin/sh\nexport PATH='" + cliBin + ":/usr/bin:/bin'\nwhile [ \"$#\" -gt 0 ]; do case \"$1\" in -c) shift; exec /bin/sh -c \"$1\" ;; *) shift ;; esac; done\n"
			if err := os.WriteFile(isoShell, []byte(isoScript), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SHELL", isoShell)
			t.Setenv("PATH", "/usr/bin:/bin")

			s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
			if err != nil {
				t.Fatal(err)
			}
			hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-" + tc.name})
			call(t, d.terminalPark, map[string]any{"terminal": s.ID})

			raw, _ := json.Marshal(map[string]any{"terminal": s.ID, "cols": 80, "rows": 24})
			if _, err := d.terminalResume(context.Background(), raw); err == nil {
				t.Fatalf("expected non-executable CLI (%s) to fail resume", tc.name)
			}
			if d.liveSession(s.ID) != nil {
				t.Fatal("failed resume must not register live session")
			}
			if stored, err := d.store.ParkedTerminal(s.ID); err != nil || stored.SessionID != "sid-"+tc.name || stored.RunGen != 1 {
				t.Fatalf("parked row must remain intact: %+v err=%v", stored, err)
			}
		})
	}
}

func TestParkedResumeStartupHookReachesResumedSession(t *testing.T) {
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}
	origSettle := resumeExecSettle
	resumeExecSettle = 2 * time.Second
	t.Cleanup(func() { resumeExecSettle = origSettle })

	sock := SocketPath(d.cfg.Home)
	srv := rpc.NewServer()
	srv.Handle("hook.event", d.hookEvent)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srvCtx, cancelSrv := context.WithCancel(context.Background())
	defer cancelSrv()
	go srv.Serve(srvCtx, ln)

	hookOut := filepath.Join(t.TempDir(), "hook-resp.json")
	cliBin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(cliBin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeClaude := "#!/bin/sh\n" +
		"python3 - \"$POSSE_SOCKET\" \"$POSSE_TERMINAL_ID\" \"$POSSE_TERMINAL_GEN\" \"$POSSE_RESUME_TOKEN\" '" + hookOut + "' <<'PY'\n" +
		"import json, os, socket, sys\n" +
		"sock_path, tid, gen, tok, out_path = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4], sys.argv[5]\n" +
		"req = {'method': 'hook.event', 'params': {'terminalId': tid, 'runGen': gen, 'resumeToken': tok, 'parentPid': os.getppid(), 'agent': 'claude', 'event': 'SessionStart', 'payload': {'session_id': 'sid-startup-hook', 'source': 'resume'}}}\n" +
		"s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)\n" +
		"s.connect(sock_path)\n" +
		"s.sendall((json.dumps(req) + '\\n').encode())\n" +
		"resp = s.recv(4096).decode()\n" +
		"s.close()\n" +
		"with open(out_path + '.tmp', 'w') as f: f.write(resp)\n" +
		"os.replace(out_path + '.tmp', out_path)\n" +
		"PY\n" +
		"exec sleep 30\n"
	if err := os.WriteFile(filepath.Join(cliBin, "claude"), []byte(fakeClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	isoShell := filepath.Join(t.TempDir(), "iso-sh")
	isoScript := "#!/bin/sh\nexport PATH='" + cliBin + ":/usr/bin:/bin'\nwhile [ \"$#\" -gt 0 ]; do case \"$1\" in -c) shift; exec /bin/sh -c \"$1\" ;; *) shift ;; esac; done\n"
	if err := os.WriteFile(isoShell, []byte(isoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", isoShell)
	t.Setenv("PATH", "/usr/bin:/bin")

	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-startup-hook"})
	call(t, d.terminalPark, map[string]any{"terminal": s.ID})

	resumed := call(t, d.terminalResume, map[string]any{"terminal": s.ID, "cols": 80, "rows": 24}).(terminalInfo)
	if !resumed.Running || resumed.RunGen != 2 {
		t.Fatalf("unexpected resumed terminal: %+v", resumed)
	}
	var b []byte
	deadline := time.Now().Add(2 * time.Second)
	for {
		b, err = os.ReadFile(hookOut)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("read hook response: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if strings.Contains(string(b), "not_found") || strings.Contains(string(b), `"error"`) {
		t.Fatalf("startup hook failed before session registration: %s", string(b))
	}
	live := d.liveSession(s.ID)
	if live == nil {
		t.Fatal("expected live session after resume")
	}
	if got := live.Agent(); got.Status != agent.StatusIdle || got.SessionID != "sid-startup-hook" {
		t.Fatalf("startup hook state not applied to resumed session: %+v", got)
	}
}

func TestParkedResumeOldSessionEndCannotConfirmNewPTY(t *testing.T) {
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	gate := filepath.Join(t.TempDir(), "release")
	reached := filepath.Join(t.TempDir(), "reached")
	pausedShell := filepath.Join(t.TempDir(), "paused-sh")
	pausedScript := "#!/bin/sh\n" +
		"export PATH=/usr/bin:/bin\n" +
		"printf '1\\n' > '" + reached + "'\n" +
		"while [ ! -f '" + gate + "' ]; do sleep 0.02; done\n" +
		"while [ \"$#\" -gt 0 ]; do case \"$1\" in -c) shift; exec /bin/sh -c \"$1\" ;; *) shift ;; esac; done\n"
	if err := os.WriteFile(pausedShell, []byte(pausedScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", pausedShell)
	t.Setenv("PATH", "/usr/bin:/bin")

	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-old-end"})
	call(t, d.terminalPark, map[string]any{"terminal": s.ID})

	resumeDone := make(chan error, 1)
	go func() {
		raw, _ := json.Marshal(map[string]any{"terminal": s.ID, "cols": 80, "rows": 24})
		_, err := d.terminalResume(context.Background(), raw)
		resumeDone <- err
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(reached); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("paused shell did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 新 PTY 尚未检查 PATH/进入 exec 时投递上一代的 SessionEnd，绝不能误确认恢复。
	oldEnd, _ := json.Marshal(map[string]any{
		"terminalId": s.ID,
		"agent":      "claude",
		"event":      "SessionEnd",
		"payload":    map[string]any{"session_id": "sid-old-end"},
	})
	_, _ = d.hookEvent(context.Background(), oldEnd)

	select {
	case err := <-resumeDone:
		t.Fatalf("resume returned early after stale SessionEnd: err=%v", err)
	case <-time.After(150 * time.Millisecond):
	}

	if err := os.WriteFile(gate, []byte("go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-resumeDone; err == nil {
		t.Fatal("expected resume without claude to fail after gate release")
	}
	if d.liveSession(s.ID) != nil {
		t.Fatal("failed resume must not register live session")
	}
	if stored, err := d.store.ParkedTerminal(s.ID); err != nil || stored.SessionID != "sid-old-end" || stored.RunGen != 1 {
		t.Fatalf("parked row must remain intact: %+v err=%v", stored, err)
	}
}

func TestParkedResumeLegacyStopHookCannotConfirmNewPTY(t *testing.T) {
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	gate := filepath.Join(t.TempDir(), "release")
	reached := filepath.Join(t.TempDir(), "reached")
	cliBin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(cliBin, 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := "#!/bin/sh\n" +
		"printf '1\\n' > '" + reached + "'\n" +
		"while [ ! -f '" + gate + "' ]; do sleep 0.02; done\n" +
		"exec /nonexistent/posse-missing-node\n"
	if err := os.WriteFile(filepath.Join(cliBin, "claude"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	isoShell := filepath.Join(t.TempDir(), "iso-sh")
	isoScript := "#!/bin/sh\nexport PATH='" + cliBin + ":/usr/bin:/bin'\nwhile [ \"$#\" -gt 0 ]; do case \"$1\" in -c) shift; exec /bin/sh -c \"$1\" ;; *) shift ;; esac; done\n"
	if err := os.WriteFile(isoShell, []byte(isoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", isoShell)
	t.Setenv("PATH", "/usr/bin:/bin")

	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-legacy-stop"})
	call(t, d.terminalPark, map[string]any{"terminal": s.ID})

	resumeDone := make(chan error, 1)
	go func() {
		raw, _ := json.Marshal(map[string]any{"terminal": s.ID, "cols": 80, "rows": 24})
		_, err := d.terminalResume(context.Background(), raw)
		resumeDone <- err
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(reached); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("wrapper did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 模拟热交接前旧终端的无 runGen/无 resumeToken 延迟 Stop 事件：即便新 PTY 已进入包装器，也绝不能误确认恢复。
	legacyStop, _ := json.Marshal(map[string]any{
		"terminalId": s.ID,
		"agent":      "claude",
		"event":      "Stop",
		"payload":    map[string]any{"session_id": "sid-legacy-stop"},
	})
	_, _ = d.hookEvent(context.Background(), legacyStop)

	select {
	case err := <-resumeDone:
		t.Fatalf("resume confirmed prematurely by legacy Stop hook: err=%v", err)
	case <-time.After(150 * time.Millisecond):
	}

	if err := os.WriteFile(gate, []byte("go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-resumeDone; err == nil {
		t.Fatal("expected failing wrapper to reject resume after gate release")
	}
	if d.liveSession(s.ID) != nil {
		t.Fatal("failed resume must not register live session")
	}
	if stored, err := d.store.ParkedTerminal(s.ID); err != nil || stored.SessionID != "sid-legacy-stop" || stored.RunGen != 1 {
		t.Fatalf("parked row must remain intact: %+v err=%v", stored, err)
	}
}

func TestParkedResumeShellFunctionHelperAndLegacyStartupAndHandoffToken(t *testing.T) {
	// 1. Shell 函数里先运行 /bin/sleep 0.65 再调用缺失运行时：sleep 绝不能被当成目标 Agent 确认。
	t.Run("shell-function-helper", func(t *testing.T) {
		d, w := newTestDaemon(t)
		d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

		fnShell := filepath.Join(t.TempDir(), "fn-sh")
		fnScript := "#!/bin/sh\n" +
			"export PATH=/usr/bin:/bin\n" +
			"while [ \"$#\" -gt 0 ]; do case \"$1\" in -c) shift; exec /bin/sh -c 'claude() { /bin/sleep 0.65; /nonexistent/posse-missing-runtime; }; '\"$1\" ;; *) shift ;; esac; done\n"
		if err := os.WriteFile(fnShell, []byte(fnScript), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SHELL", fnShell)
		t.Setenv("PATH", "/usr/bin:/bin")

		s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
		if err != nil {
			t.Fatal(err)
		}
		hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-fn-helper"})
		call(t, d.terminalPark, map[string]any{"terminal": s.ID})

		raw, _ := json.Marshal(map[string]any{"terminal": s.ID, "cols": 80, "rows": 24})
		if _, err := d.terminalResume(context.Background(), raw); err == nil {
			t.Fatal("expected shell function helper failing after sleep to reject resume")
		}
		if d.liveSession(s.ID) != nil {
			t.Fatal("failed resume must not register live session")
		}
		if stored, err := d.store.ParkedTerminal(s.ID); err != nil || stored.SessionID != "sid-fn-helper" || stored.RunGen != 1 {
			t.Fatalf("parked row must remain intact: %+v err=%v", stored, err)
		}
	})

	// 1b. Shell 函数用 exec 原地替换当前 Shell 为无 hook/无 OSC 的原生目标 Agent 进程：必须识别成功。
	t.Run("shell-function-execs-native-agent", func(t *testing.T) {
		d, w := newTestDaemon(t)
		d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

		nativeDir := t.TempDir()
		nativeClaude := filepath.Join(nativeDir, "claude")
		if err := os.Symlink("/bin/sleep", nativeClaude); err != nil {
			t.Fatal(err)
		}
		fnShell := filepath.Join(t.TempDir(), "fn-exec-sh")
		fnScript := "#!/bin/sh\n" +
			"export PATH=/usr/bin:/bin\n" +
			"while [ \"$#\" -gt 0 ]; do case \"$1\" in -c) shift; exec /bin/sh -c 'claude() { exec \"" + nativeClaude + "\" 30; }; '\"$1\" ;; *) shift ;; esac; done\n"
		if err := os.WriteFile(fnShell, []byte(fnScript), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SHELL", fnShell)
		t.Setenv("PATH", "/usr/bin:/bin")

		s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
		if err != nil {
			t.Fatal(err)
		}
		hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-fn-exec"})
		call(t, d.terminalPark, map[string]any{"terminal": s.ID})

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		raw, _ := json.Marshal(map[string]any{"terminal": s.ID, "cols": 80, "rows": 24})
		res, err := d.terminalResume(ctx, raw)
		if err != nil {
			t.Fatalf("expected in-place exec native agent to succeed: %v", err)
		}
		info := res.(terminalInfo)
		if !info.Running || info.RunGen != 2 {
			t.Fatalf("unexpected resumed info: %+v", info)
		}
	})

	// 2. 候选阶段拒绝缺少身份字段的旧 SessionStart。
	t.Run("legacy-session-start-needs-identity", func(t *testing.T) {
		d, w := newTestDaemon(t)
		d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

		gate := filepath.Join(t.TempDir(), "release")
		reached := filepath.Join(t.TempDir(), "reached")
		cliBin := filepath.Join(t.TempDir(), "bin")
		if err := os.MkdirAll(cliBin, 0o755); err != nil {
			t.Fatal(err)
		}
		wrapper := "#!/bin/sh\n" +
			"printf '1\\n' > '" + reached + "'\n" +
			"while [ ! -f '" + gate + "' ]; do sleep 0.02; done\n" +
			"exec /nonexistent/posse-missing-node\n"
		if err := os.WriteFile(filepath.Join(cliBin, "claude"), []byte(wrapper), 0o755); err != nil {
			t.Fatal(err)
		}
		isoShell := filepath.Join(t.TempDir(), "iso-sh")
		isoScript := "#!/bin/sh\nexport PATH='" + cliBin + ":/usr/bin:/bin'\nwhile [ \"$#\" -gt 0 ]; do case \"$1\" in -c) shift; exec /bin/sh -c \"$1\" ;; *) shift ;; esac; done\n"
		if err := os.WriteFile(isoShell, []byte(isoScript), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SHELL", isoShell)
		t.Setenv("PATH", "/usr/bin:/bin")

		s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
		if err != nil {
			t.Fatal(err)
		}
		hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-legacy-start"})
		call(t, d.terminalPark, map[string]any{"terminal": s.ID})

		resumeDone := make(chan error, 1)
		go func() {
			raw, _ := json.Marshal(map[string]any{"terminal": s.ID, "cols": 80, "rows": 24})
			_, err := d.terminalResume(context.Background(), raw)
			resumeDone <- err
		}()
		deadline := time.Now().Add(3 * time.Second)
		for {
			if _, err := os.Stat(reached); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("wrapper did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
		legacyStart, _ := json.Marshal(map[string]any{
			"terminalId": s.ID,
			"agent":      "claude",
			"event":      "SessionStart",
			"payload":    map[string]any{"session_id": "sid-legacy-start"},
		})
		_, _ = d.hookEvent(context.Background(), legacyStart)
		select {
		case err := <-resumeDone:
			t.Fatalf("legacy SessionStart without identity confirmed pending resume: err=%v", err)
		case <-time.After(150 * time.Millisecond):
		}
		if err := os.WriteFile(gate, []byte("go\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := <-resumeDone; err == nil {
			t.Fatal("expected failing wrapper to reject resume")
		}
	})

	// 3. 热交接（含旧版丢字段后经共享库恢复）必须保留 resumeToken，继续拒收同代次旧尝试的 SessionEnd。
	t.Run("handoff-retains-resume-token", func(t *testing.T) {
		t.Setenv("SHELL", "/bin/sh")
		installFakeAgent(t, "claude")
		d, w := newTestDaemon(t)
		d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

		s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24)
		if err != nil {
			t.Fatal(err)
		}
		hook(t, d, s.ID, "UserPromptSubmit", map[string]any{"session_id": "sid-handoff-tok"})
		call(t, d.terminalPark, map[string]any{"terminal": s.ID})
		call(t, d.terminalResume, map[string]any{"terminal": s.ID, "cols": 80, "rows": 24})

		live := d.liveSession(s.ID)
		if live == nil || live.resumeToken == "" {
			t.Fatalf("expected resumed session with resumeToken, got %+v", live)
		}
		wantTok := live.resumeToken
		wantGen := live.runGen

		ht, f, err := pauseForHandoff(live)
		if err != nil {
			t.Fatal(err)
		}
		rawHT, err := json.Marshal(ht)
		if err != nil {
			t.Fatal(err)
		}
		var decoded handoffTerm
		if err := json.Unmarshal(rawHT, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.ResumeToken != wantTok {
			t.Fatalf("handoff JSON lost ResumeToken: got %q, want %q", decoded.ResumeToken, wantTok)
		}
		// 模拟经过旧版中转丢掉 JSON 字段后，仍能从共享 SQLite 恢复同代次的 resumeToken。
		decoded.ResumeToken = ""
		d2 := &Daemon{cfg: d.cfg, store: d.store, terms: map[string]*session{}, tchanged: make(chan struct{}), launcher: d.launcher}
		if err := d2.adopt(&incoming{batch: handoffBatch{Version: handoffVersion, Terms: []handoffTerm{decoded}}, ptys: []*os.File{f}}); err != nil {
			t.Fatal(err)
		}
		adopted := d2.liveSession(s.ID)
		if adopted == nil || adopted.resumeToken != wantTok || adopted.runGen != wantGen {
			t.Fatalf("adopted session lost token/gen: tok=%q gen=%d", adopted.resumeToken, adopted.runGen)
		}
		adopted.Resume()
		d.mu.Lock()
		delete(d.terms, s.ID)
		d.mu.Unlock()
		// 同一测试进程里旧端与接管端同时持有同一子进程：清理时唤醒旧端读协程并与接管端并发回收，避免旧端停在 park 阻塞退出。
		t.Cleanup(func() {
			done := make(chan struct{})
			go func() {
				live.Resume()
				live.Close(0)
				close(done)
			}()
			d2.closeAll()
			<-done
		})
		staleEnd, _ := json.Marshal(map[string]any{
			"terminalId":  s.ID,
			"runGen":      wantGen,
			"resumeToken": "r_stale_attempt",
			"agent":       "claude",
			"event":       "SessionEnd",
			"payload":     map[string]any{"session_id": "sid-handoff-tok"},
		})
		if _, err := d2.hookEvent(context.Background(), staleEnd); err == nil {
			t.Fatal("stale-token SessionEnd must be rejected after handoff")
		}
		if adopted.agentName() != "claude" {
			t.Fatalf("stale-token SessionEnd cleared agent: %q", adopted.agentName())
		}
	})
}

func rpcErrorCode(err error, want string, out **rpc.Error) bool {
	if re, ok := err.(*rpc.Error); ok {
		*out = re
		return re.Code == want
	}
	return false
}
