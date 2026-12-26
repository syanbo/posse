package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"posse/internal/rpc"
	"posse/internal/store"
)

func TestRoleCLICommands(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "pr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	sock := filepath.Join(home, "possed.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		ln.Close()
	})

	roles := map[string]store.Bot{}
	memories := map[string]string{}
	souls := map[string]string{}
	srv := rpc.NewServer()
	srv.Handle("bot.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		list := make([]store.Bot, 0, len(roles))
		for _, r := range roles {
			list = append(list, r)
		}
		return map[string]any{"bots": list}, nil
	})
	srv.Handle("bot.get", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct{ Role string }
		_ = json.Unmarshal(raw, &p)
		for _, r := range roles {
			if r.ID == p.Role || strings.EqualFold(r.Name, p.Role) {
				return r, nil
			}
		}
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", p.Role)
	})
	srv.Handle("bot.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			store.Bot
			AvatarPath   string `json:"avatarPath"`
			AvatarRemove bool   `json:"avatarRemove"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		r := p.Bot
		if r.ID == "" {
			r.ID = "role_ops1"
		}
		switch {
		case p.AvatarRemove:
			r.Avatar = ""
		case p.AvatarPath != "":
			r.Avatar = "sha_" + filepath.Base(p.AvatarPath)
		}
		roles[r.ID] = r
		return r, nil
	})
	srv.Handle("bot.delete", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct{ Role string }
		_ = json.Unmarshal(raw, &p)
		for id, r := range roles {
			if id == p.Role || strings.EqualFold(r.Name, p.Role) {
				delete(roles, id)
				return map[string]any{"deleted": id}, nil
			}
		}
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", p.Role)
	})
	srv.Handle("bot.presets", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"added": []store.Bot{}, "bots": []store.Bot{}}, nil
	})
	srv.Handle("bot.memory.get", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID     string `json:"id"`
			Role   string `json:"role"`
			Self   bool   `json:"self"`
			Caller string `json:"caller"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.Self {
			for id := range roles {
				c := memories[id]
				return map[string]any{"id": id, "content": c, "bytes": len(c)}, nil
			}
		}
		for id, r := range roles {
			if id == p.ID || id == p.Role || strings.EqualFold(r.Name, p.Role) {
				c := memories[id]
				return map[string]any{"id": id, "content": c, "bytes": len(c)}, nil
			}
		}
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", p.Role)
	})
	srv.Handle("bot.memory.set", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID      string `json:"id"`
			Role    string `json:"role"`
			Self    bool   `json:"self"`
			Mode    string `json:"mode"`
			Content string `json:"content"`
		}
		_ = json.Unmarshal(raw, &p)
		var targetID string
		if p.Self {
			for id := range roles {
				targetID = id
				break
			}
		} else {
			for id, r := range roles {
				if id == p.ID || id == p.Role || strings.EqualFold(r.Name, p.Role) {
					targetID = id
					break
				}
			}
		}
		if targetID == "" {
			return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", p.Role)
		}
		c := strings.TrimSpace(p.Content)
		if p.Mode == "append" {
			if !strings.HasPrefix(c, "- ") && !strings.HasPrefix(c, "* ") {
				c = "- " + c
			}
			if cur := memories[targetID]; cur != "" {
				c = cur + "\n" + c
			}
		}
		memories[targetID] = c
		return map[string]any{"id": targetID, "content": c, "bytes": len(c)}, nil
	})
	srv.Handle("bot.soul.get", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Role string `json:"role"`
		}
		_ = json.Unmarshal(raw, &p)
		for id, r := range roles {
			if id == p.Role || strings.EqualFold(r.Name, p.Role) {
				c := souls[id]
				return map[string]any{"id": id, "content": c, "bytes": len(c)}, nil
			}
		}
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", p.Role)
	})
	srv.Handle("bot.soul.set", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		_ = json.Unmarshal(raw, &p)
		for id, r := range roles {
			if id == p.Role || strings.EqualFold(r.Name, p.Role) {
				c := strings.TrimSpace(p.Content)
				souls[id] = c
				return map[string]any{"id": id, "content": c, "bytes": len(c)}, nil
			}
		}
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", p.Role)
	})
	srv.Handle("bot.detail", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct{ Role string }
		_ = json.Unmarshal(raw, &p)
		for id, r := range roles {
			if id == p.Role || strings.EqualFold(r.Name, p.Role) {
				return map[string]any{
					"role":        r,
					"soul":        souls[id],
					"soulBytes":   len(souls[id]),
					"memory":      memories[id],
					"memoryBytes": len(memories[id]),
					"usage": map[string]any{
						"botId": id,
					},
				}, nil
			}
		}
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", p.Role)
	})
	go srv.Serve(ctx, ln)

	run := func(jsonOut bool, args ...string) (string, string, int) {
		var out, errOut bytes.Buffer
		e := &env{home: home, socket: sock, json: jsonOut, out: &out, errOut: &errOut}
		cmd, cargs := lookup(args)
		if cmd == nil {
			t.Fatalf("unknown command: %v", args)
		}
		if err := cmd.run(e, cargs); err != nil {
			code := e.fail(err)
			return out.String(), errOut.String(), code
		}
		return out.String(), errOut.String(), 0
	}

	// 1. 新增角色（含可写路径、只读主机与受信脚本）
	out, errOut, code := run(true, "role", "add",
		"--name", "Ops",
		"--desc", "Read-only ops",
		"--agent", "antigravity",
		"--model", "gemini-4-neon",
		"--effort", "high",
		"--permission", "ask",
		"--color", "5",
		"--avatar", "/tmp/ops.png",
		"--write-path", "internal/app/**",
		"--read-only-host", "sentry.example.com",
		"--trusted-script", "/usr/local/bin/diag.sh",
	)
	if code != 0 {
		t.Fatalf("role add failed (%d): out=%s err=%s", code, out, errOut)
	}
	var addResp struct {
		OK     bool      `json:"ok"`
		Result store.Bot `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &addResp); err != nil || !addResp.OK || addResp.Result.ID == "" || addResp.Result.Avatar != "sha_ops.png" {
		t.Fatalf("unexpected add response: %s (%v)", out, err)
	}

	// 2. 交错参数编辑：位置参数 <role> 在 flag 之前，切换 agent 自动清空旧 model/effort
	out, errOut, code = run(true, "role", "edit", "Ops",
		"--desc", "Updated desc",
		"--agent", "codex",
		"--color", "2",
		"--clear-read-only-hosts",
	)
	if code != 0 {
		t.Fatalf("role edit failed (%d): out=%s err=%s", code, out, errOut)
	}
	var editResp struct {
		OK     bool      `json:"ok"`
		Result store.Bot `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &editResp); err != nil || !editResp.OK {
		t.Fatalf("unexpected edit response: %s (%v)", out, err)
	}
	got := editResp.Result
	if got.Description != "Updated desc" || got.Agent != "codex" || got.Model != "" || got.Effort != "" || got.Color != 2 || len(got.ReadOnlyHosts) != 0 || !slices.Equal(got.TrustedScripts, []string{"/usr/local/bin/diag.sh"}) || !slices.Equal(got.WritePaths, []string{"internal/app/**"}) {
		t.Fatalf("unexpected edited role: %+v", got)
	}

	// 3. 未知 flag 在 --json 下走 JSON 错误而不是写 stderr
	out, errOut, code = run(true, "role", "list", "--unknown-flag")
	if code == 0 || strings.TrimSpace(errOut) != "" || !strings.Contains(out, `"ok":false`) {
		t.Fatalf("bad flag with --json: code=%d out=%q err=%q", code, out, errOut)
	}

	// 4. 多余位置参数报错
	_, _, code = run(false, "role", "list", "extra")
	if code == 0 {
		t.Fatal("expected error for extra positional arg on role list")
	}

	// 5. init-presets 与 show / rm
	if out, errOut, code := run(false, "role", "init-presets"); code != 0 {
		t.Fatalf("init-presets failed (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run(false, "role", "show", "Ops"); code != 0 || !strings.Contains(out, "color:       2") || !strings.Contains(out, "avatar:      sha_ops.png") || !strings.Contains(out, "writePaths:  internal/app/**") {
		t.Fatalf("role show failed (%d): out=%s err=%s", code, out, errOut)
	}
	// 清除头像
	if out, errOut, code := run(true, "role", "edit", "Ops", "--clear-avatar"); code != 0 || strings.Contains(out, `"avatar":`) {
		t.Fatalf("role clear-avatar failed (%d): out=%s err=%s", code, out, errOut)
	}
	// 6. 角色长期记忆、SOUL.md、--self 互斥校验与 learn-guide
	if out, errOut, code := run(false, "role", "memory", "Ops", "--set", "- keep read-only"); code != 0 || !strings.Contains(out, "- keep read-only") || !strings.Contains(errOut, "lack L2 provenance refs") {
		t.Fatalf("role memory --set failed (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run(false, "role", "memory", "Ops", "--set", "- [2026-12-26] keep read-only (ref: internal/daemon/bot_p2.go)"); code != 0 || !strings.Contains(out, "bot_p2.go") || strings.Contains(errOut, "lack L2 provenance refs") {
		t.Fatalf("anchored role memory --set should emit no unanchored tip (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run(false, "role", "memory", "Ops", "--append", "check locks"); code != 0 || !strings.Contains(out, "bot_p2.go)\n- check locks") || !strings.Contains(errOut, "1/2 memory entries lack L2 provenance refs") {
		t.Fatalf("role memory --append failed (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run(false, "role", "memory", "--self", "--append", "self note"); code != 0 || !strings.Contains(out, "- self note") {
		t.Fatalf("role memory --self --append failed (%d): out=%s err=%s", code, out, errOut)
	}
	if _, _, code := run(false, "role", "memory", "--self", "Ops", "--append", "bad"); code == 0 {
		t.Fatal("expected error when combining --self with explicit role")
	}
	if out, errOut, code := run(false, "role", "memory", "Ops", "--clear"); code != 0 || !strings.Contains(out, "(empty)") {
		t.Fatalf("role memory --clear failed (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run(false, "role", "soul", "Ops", "--set", "# Soul: Ops"); code != 0 || !strings.Contains(out, "# Soul: Ops") {
		t.Fatalf("role soul --set failed (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run(false, "role", "soul", "Ops"); code != 0 || !strings.Contains(out, "# Soul: Ops") {
		t.Fatalf("role soul get failed (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run(false, "role", "learn-guide"); code != 0 || !strings.Contains(out, "Posse Learn") || !strings.Contains(out, "(ref:") || !strings.Contains(out, "4000 bytes") {
		t.Fatalf("role learn-guide failed (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run(false, "role", "rm", "Ops"); code != 0 {
		t.Fatalf("role rm failed (%d): out=%s err=%s", code, out, errOut)
	}
}

func TestBotCLICommandsAndChat(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "pb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	sock := filepath.Join(home, "possed.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		ln.Close()
	})

	srv := rpc.NewServer()
	srv.Handle("bot.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"bots": []store.Bot{{ID: "role_1", Name: "Dev", Agent: "claude", Permission: "ask"}}}, nil
	})
	srv.Handle("bot.chat.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"items": []map[string]any{{
				"role":          store.Bot{ID: "role_1", Name: "Dev"},
				"directChat":    store.DiscussionSummary{Discussion: store.Discussion{Key: "self/d_1", Title: "Dev"}},
				"larkDmAppName": "Main App",
			}},
		}, nil
	})
	srv.Handle("bot.chat.open", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Role string `json:"role"`
		}
		_ = rpc.Decode(raw, &p)
		return map[string]any{
			"discussion": store.Discussion{Key: "self/d_1", Title: p.Role},
			"member":     store.Member{ID: "mb_1"},
			"created":    false,
		}, nil
	})
	srv.Handle("bot.chat.reset", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"archived":   "self/d_1",
			"discussion": store.Discussion{Key: "self/d_2", Title: "Dev"},
			"member":     store.Member{ID: "mb_2"},
		}, nil
	})
	go srv.Serve(ctx, ln)

	run := func(args ...string) (string, string, int) {
		var out, errOut bytes.Buffer
		e := &env{home: home, socket: sock, out: &out, errOut: &errOut}
		cmd, cargs := lookup(args)
		if cmd == nil {
			t.Fatalf("command not found: %v", args)
		}
		if err := cmd.run(e, cargs); err != nil {
			return out.String(), err.Error(), 1
		}
		return out.String(), errOut.String(), 0
	}

	if out, errOut, code := run("bot", "list"); code != 0 || !strings.Contains(out, "Dev") {
		t.Fatalf("bot list failed (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run("bot", "chat"); code != 0 || !strings.Contains(out, "self/d_1") || !strings.Contains(out, "lark_dm=Main App") {
		t.Fatalf("bot chat list failed (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run("bot", "chat", "Dev"); code != 0 || !strings.Contains(out, "self/d_1") {
		t.Fatalf("bot chat open failed (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run("bot", "chat", "reset", "Dev"); code != 0 || !strings.Contains(out, "self/d_1 -> self/d_2") {
		t.Fatalf("bot chat reset failed (%d): out=%s err=%s", code, out, errOut)
	}
}

func TestBotExportAndImportCLI(t *testing.T) {
	home := shortTempDir(t)
	sock := filepath.Join(home, "possed.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		ln.Close()
	})

	var gotImport map[string]any
	srv := rpc.NewServer()
	srv.Handle("bot.export", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Bot    string `json:"bot"`
			Format string `json:"format"`
		}
		_ = rpc.Decode(raw, &p)
		if p.Format == "md" {
			return map[string]any{
				"format":   "md",
				"filename": "reviewer.md",
				"content":  "---\nname: Reviewer\npermission: readonly\n---\n\nCheck diffs.\n",
			}, nil
		}
		return map[string]any{
			"schema":  "posse.bot.v1",
			"version": 1,
			"bot": map[string]any{
				"name":       p.Bot,
				"permission": "readonly",
				"soul":       "Check diffs.",
			},
		}, nil
	})
	srv.Handle("bot.import", func(_ context.Context, raw json.RawMessage) (any, error) {
		gotImport = nil
		_ = json.Unmarshal(raw, &gotImport)
		return map[string]any{
			"bot":              store.Bot{ID: "bot_new", Name: "Reviewer (2)", Permission: "ask"},
			"format":           "json",
			"renamedFrom":      "Reviewer",
			"installedSkills":  []string{"audit"},
			"installedScripts": []string{"/tmp/check.sh"},
			"warnings":         []string{"downgraded skip to ask"},
		}, nil
	})
	go srv.Serve(ctx, ln)

	run := func(jsonOut bool, args ...string) (string, string, int) {
		var out, errOut bytes.Buffer
		e := &env{home: home, socket: sock, out: &out, errOut: &errOut, json: jsonOut}
		cmd, cargs := lookup(args)
		if cmd == nil {
			t.Fatalf("command not found: %v", args)
		}
		if err := cmd.run(e, cargs); err != nil {
			return out.String(), err.Error(), 1
		}
		return out.String(), errOut.String(), 0
	}

	// 1. JSON 导出到文件
	jsonPath := filepath.Join(t.TempDir(), "reviewer.posse-bot.json")
	if out, errOut, code := run(false, "bot", "export", "Reviewer", "-o", jsonPath); code != 0 || !strings.Contains(out, jsonPath) {
		t.Fatalf("bot export -o failed (%d): out=%s err=%s", code, out, errOut)
	}
	if data, err := os.ReadFile(jsonPath); err != nil || !strings.Contains(string(data), `"posse.bot.v1"`) {
		t.Fatalf("exported json content mismatch: %q (%v)", string(data), err)
	}

	// 2. Markdown 导出 + --include-memory 互斥报错
	if _, errOut, code := run(false, "bot", "export", "Reviewer", "--format", "md", "--include-memory"); code == 0 || !strings.Contains(errOut, "include-memory") {
		t.Fatalf("expected conflict error for --format md --include-memory, got code=%d err=%q", code, errOut)
	}
	mdPath := filepath.Join(t.TempDir(), "reviewer.md")
	if out, errOut, code := run(false, "bot", "export", "Reviewer", "--format", "md", "-o", mdPath); code != 0 || !strings.Contains(out, mdPath) {
		t.Fatalf("bot export --format md -o failed (%d): out=%s err=%s", code, out, errOut)
	}

	// 3. 导入 JSON 文件并校验参数传递与输出
	out, errOut, code := run(false, "bot", "import", jsonPath, "--on-conflict", "fail", "--skill-mode", "reuse", "--no-scripts", "--no-memory", "--no-allowlists")
	if code != 0 || !strings.Contains(out, "imported bot bot_new") || !strings.Contains(out, "warning: downgraded skip to ask") {
		t.Fatalf("bot import json failed (%d): out=%s err=%s", code, out, errOut)
	}
	if gotImport["onConflict"] != "fail" || gotImport["skillMode"] != "reuse" || gotImport["importScripts"] != false || gotImport["importMemory"] != false || gotImport["importAllowlists"] != false {
		t.Fatalf("unexpected import RPC params: %+v", gotImport)
	}

	// 4. 导入 Markdown 文件自动走 markdown 字段并带 filename
	if _, errOut, code := run(false, "bot", "import", mdPath); code != 0 {
		t.Fatalf("bot import md failed (%d): err=%s", code, errOut)
	}
	if md, ok := gotImport["markdown"].(string); !ok || gotImport["filename"] != "reviewer.md" || !strings.Contains(md, "name: Reviewer") {
		t.Fatalf("unexpected markdown import params: %+v", gotImport)
	}
}

func TestDiscussionRestartFreshCLI(t *testing.T) {
	home := shortTempDir(t)
	sock := filepath.Join(home, "possed.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := rpc.NewServer()
	var gotParams []map[string]any
	srv.Handle("discussion.restart_session", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		gotParams = append(gotParams, p)
		return map[string]any{"discussion": "self/d_triage", "restarted": 1, "stopped": 0}, nil
	})
	go srv.Serve(ctx, ln)

	run := func(args ...string) (string, string, int) {
		var out, errOut bytes.Buffer
		e := &env{home: home, socket: sock, out: &out, errOut: &errOut}
		cmd, cargs := lookup(args)
		if cmd == nil {
			t.Fatalf("command not found: %v", args)
		}
		if err := cmd.run(e, cargs); err != nil {
			return out.String(), err.Error(), 1
		}
		return out.String(), errOut.String(), 0
	}

	if out, errOut, code := run("discussion", "restart", "--fresh", "d_triage"); code != 0 || !strings.Contains(out, "restarted 1 session(s)") {
		t.Fatalf("discussion restart --fresh discussion failed (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run("discussion", "restart", "--fresh", "--force", "mb_mark"); code != 0 {
		t.Fatalf("discussion restart --fresh --force member failed (%d): out=%s err=%s", code, out, errOut)
	}
	if len(gotParams) != 2 {
		t.Fatalf("expected 2 RPC calls, got %d", len(gotParams))
	}
	if gotParams[0]["discussion"] != "d_triage" || gotParams[0]["force"] != false {
		t.Fatalf("unexpected first call params: %+v", gotParams[0])
	}
	if gotParams[1]["member"] != "mb_mark" || gotParams[1]["force"] != true {
		t.Fatalf("unexpected second call params: %+v", gotParams[1])
	}
}
