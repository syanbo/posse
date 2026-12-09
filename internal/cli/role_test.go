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

	roles := map[string]store.Role{}
	memories := map[string]string{}
	souls := map[string]string{}
	srv := rpc.NewServer()
	srv.Handle("role.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		list := make([]store.Role, 0, len(roles))
		for _, r := range roles {
			list = append(list, r)
		}
		return map[string]any{"roles": list}, nil
	})
	srv.Handle("role.get", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct{ Role string }
		_ = json.Unmarshal(raw, &p)
		for _, r := range roles {
			if r.ID == p.Role || strings.EqualFold(r.Name, p.Role) {
				return r, nil
			}
		}
		return nil, rpc.Errorf(rpc.CodeNotFound, "role %q not found", p.Role)
	})
	srv.Handle("role.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			store.Role
			AvatarPath   string `json:"avatarPath"`
			AvatarRemove bool   `json:"avatarRemove"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		r := p.Role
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
	srv.Handle("role.delete", func(_ context.Context, raw json.RawMessage) (any, error) {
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
	srv.Handle("role.presets", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"added": []store.Role{}, "roles": []store.Role{}}, nil
	})
	srv.Handle("role.memory.get", func(_ context.Context, raw json.RawMessage) (any, error) {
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
	srv.Handle("role.memory.set", func(_ context.Context, raw json.RawMessage) (any, error) {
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
	srv.Handle("role.soul.get", func(_ context.Context, raw json.RawMessage) (any, error) {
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
	srv.Handle("role.soul.set", func(_ context.Context, raw json.RawMessage) (any, error) {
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
	srv.Handle("role.detail", func(_ context.Context, raw json.RawMessage) (any, error) {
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
						"roleId": id,
						"squads": []store.RoleSquadUsage{{ID: "sq_1", Name: "Core Squad", Mode: "pipeline", IsLead: true}},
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

	// 1. 新增角色（含技能、可写路径、只读主机与受信脚本）
	out, errOut, code := run(true, "role", "add",
		"--name", "Ops",
		"--desc", "Read-only ops",
		"--agent", "antigravity",
		"--model", "gemini-4-neon",
		"--effort", "high",
		"--permission", "ask",
		"--color", "5",
		"--avatar", "/tmp/ops.png",
		"--skill", "code-review",
		"--write-path", "internal/app/**",
		"--read-only-host", "sentry.example.com",
		"--trusted-script", "/usr/local/bin/diag.sh",
	)
	if code != 0 {
		t.Fatalf("role add failed (%d): out=%s err=%s", code, out, errOut)
	}
	var addResp struct {
		OK     bool       `json:"ok"`
		Result store.Role `json:"result"`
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
		OK     bool       `json:"ok"`
		Result store.Role `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &editResp); err != nil || !editResp.OK {
		t.Fatalf("unexpected edit response: %s (%v)", out, err)
	}
	got := editResp.Result
	if got.Description != "Updated desc" || got.Agent != "codex" || got.Model != "" || got.Effort != "" || got.Color != 2 || len(got.ReadOnlyHosts) != 0 || !slices.Equal(got.TrustedScripts, []string{"/usr/local/bin/diag.sh"}) || !slices.Equal(got.Skills, []string{"code-review"}) || !slices.Equal(got.WritePaths, []string{"internal/app/**"}) {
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
	if out, errOut, code := run(false, "role", "show", "Ops"); code != 0 || !strings.Contains(out, "color:       2") || !strings.Contains(out, "avatar:      sha_ops.png") || !strings.Contains(out, "skills:      code-review") || !strings.Contains(out, "writePaths:  internal/app/**") || !strings.Contains(out, "squads:      Core Squad [lead]") {
		t.Fatalf("role show failed (%d): out=%s err=%s", code, out, errOut)
	}
	// 清除头像
	if out, errOut, code := run(true, "role", "edit", "Ops", "--clear-avatar"); code != 0 || strings.Contains(out, `"avatar":`) {
		t.Fatalf("role clear-avatar failed (%d): out=%s err=%s", code, out, errOut)
	}
	// 6. 角色长期记忆、SOUL.md、--self 互斥校验与 learn-guide
	if out, errOut, code := run(false, "role", "memory", "Ops", "--set", "- keep read-only"); code != 0 || !strings.Contains(out, "- keep read-only") {
		t.Fatalf("role memory --set failed (%d): out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := run(false, "role", "memory", "Ops", "--append", "check locks"); code != 0 || !strings.Contains(out, "- keep read-only\n- check locks") {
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
	if out, errOut, code := run(false, "role", "learn-guide"); code != 0 || !strings.Contains(out, "Posse Learn") {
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
	srv.Handle("role.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"roles": []store.Role{{ID: "role_1", Name: "Dev", Agent: "claude", Permission: "ask"}}}, nil
	})
	srv.Handle("role.chat.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"items": []map[string]any{{
				"role":          store.Role{ID: "role_1", Name: "Dev"},
				"directChat":    store.DiscussionSummary{Discussion: store.Discussion{Key: "self/d_1", Title: "Dev"}},
				"larkDmAppName": "Main App",
			}},
		}, nil
	})
	srv.Handle("role.chat.open", func(_ context.Context, raw json.RawMessage) (any, error) {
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
	srv.Handle("role.chat.reset", func(_ context.Context, _ json.RawMessage) (any, error) {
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
