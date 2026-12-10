package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestLookupThreeWordCommands(t *testing.T) {
	cmd, rest := lookup([]string{"lark", "chat", "set", "lbot_1", "oc_1"})
	if cmd == nil || cmd.name != "lark chat set" || len(rest) != 2 {
		t.Fatalf("lookup lark chat set = %v %v", cmd, rest)
	}
	cmd, rest = lookup([]string{"lark", "edit", "lbot_1"})
	if cmd == nil || cmd.name != "lark edit" || len(rest) != 1 {
		t.Fatalf("lookup lark edit = %v %v", cmd, rest)
	}
}

func TestCmdLarkRoleAndChatBindings(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "plarkc-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	five := 5
	oldModel := "gpt-x"
	storedBot := lark.BotConfig{
		ID: "lbot_1", Name: "Ops", Profile: "p_1", Enabled: true, TargetBotID: "role_old",
		Chats: []lark.ChatOverride{{ChatID: "oc_keep", Name: "Keep", Agent: "codex", Model: &oldModel, GroupContextCount: &five}},
	}
	var rev int64 = 7
	var lastSaveParams, lastChatParams map[string]json.RawMessage
	roles := []store.Bot{{ID: "role_ops", Name: "Ops Helper"}, {ID: "role_old", Name: "Old"}}

	srv := rpc.NewServer()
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
	srv.Handle("bot.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"bots": roles}, nil
	})
	srv.Handle("lark.bots.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"revision": rev, "bots": []lark.BotConfig{storedBot}}, nil
	})
	srv.Handle("lark.bots.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		_ = json.Unmarshal(raw, &lastSaveParams)
		var p struct {
			Bot           lark.BotConfig `json:"bot"`
			PreserveChats bool           `json:"preserveChats"`
		}
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.PreserveChats {
			p.Bot.Chats = storedBot.Chats
		}
		storedBot = p.Bot
		rev++
		return storedBot, nil
	})
	srv.Handle("lark.bots.chat.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		_ = json.Unmarshal(raw, &lastChatParams)
		var p struct {
			BotID string            `json:"botId"`
			Chat  lark.ChatOverride `json:"chat"`
		}
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		replaced := false
		for i := range storedBot.Chats {
			if storedBot.Chats[i].ChatID == p.Chat.ChatID {
				storedBot.Chats[i] = p.Chat
				replaced = true
			}
		}
		if !replaced {
			storedBot.Chats = append(storedBot.Chats, p.Chat)
		}
		rev++
		return storedBot, nil
	})
	srv.Handle("lark.bots.chat.delete", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ChatID string `json:"chatId"`
		}
		_ = json.Unmarshal(raw, &p)
		out := storedBot.Chats[:0]
		for _, c := range storedBot.Chats {
			if c.ChatID != p.ChatID {
				out = append(out, c)
			}
		}
		storedBot.Chats = out
		rev++
		return storedBot, nil
	})
	srv.Handle("lark.bots.chats", func(_ context.Context, _ json.RawMessage) (any, error) {
		return lark.ChatListResult{Chats: []lark.ChatInfo{{ChatID: "oc_keep", Name: "Keep"}, {ChatID: "oc_new", Name: "New"}}}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)

	var out *bytes.Buffer
	newEnv := func(jsonOut bool) *env {
		out = &bytes.Buffer{}
		return &env{home: sockDir, socket: sock, out: out, errOut: &bytes.Buffer{}, json: jsonOut}
	}

	// edit 按名字解析角色，带上 expectedRev 和 preserveChats，群绑定不丢
	if err := cmdLarkEdit(newEnv(false), []string{"Ops", "--role-id", "ops helper", "--discussion", "mb_1"}); err != nil {
		t.Fatalf("edit role-id: %v", err)
	}
	if storedBot.TargetBotID != "role_ops" || storedBot.DiscussionKey != "mb_1" || len(storedBot.Chats) != 1 {
		t.Fatalf("edit role-id result: %+v", storedBot)
	}
	if string(lastSaveParams["preserveChats"]) != "true" || string(lastSaveParams["expectedRev"]) != "7" {
		t.Fatalf("save params: %v", lastSaveParams)
	}
	// 未传的旗标不动，显式空串清除
	if err := cmdLarkEdit(newEnv(false), []string{"lbot_1", "--role-id", "", "--name", "Ops2"}); err != nil {
		t.Fatalf("edit clear role: %v", err)
	}
	if storedBot.TargetBotID != "" || storedBot.DiscussionKey != "mb_1" || storedBot.Name != "Ops2" {
		t.Fatalf("edit clear result: %+v", storedBot)
	}
	// 未知角色报错且不保存
	if err := cmdLarkEdit(newEnv(false), []string{"lbot_1", "--role-id", "nobody"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected role not found, got %v", err)
	}
	// add --id 未传 --role-id/--discussion 时保留现值
	if err := cmdLarkAdd(newEnv(false), []string{"--id", "lbot_1", "--profile", "p_1", "--name", "Ops2"}); err != nil {
		t.Fatalf("add --id: %v", err)
	}
	if storedBot.DiscussionKey != "mb_1" {
		t.Fatalf("add --id dropped discussion: %+v", storedBot)
	}

	// chat set 只改显式字段；绑了角色后旧版覆写字段由常驻进程规整清掉
	if err := cmdLarkChatSet(newEnv(false), []string{"p_1", "oc_keep", "--role-id", "Ops Helper", "--no-mention", "true"}); err != nil {
		t.Fatalf("chat set: %v", err)
	}
	keep, _ := storedBot.ChatOverrideOf("oc_keep")
	if keep.TargetBotID != "role_ops" || !keep.NoMention || keep.Name != "Keep" || keep.Agent != "" ||
		keep.Model != nil || keep.GroupContextCount == nil || *keep.GroupContextCount != 5 {
		t.Fatalf("chat set merged badly: %+v", keep)
	}
	if !strings.Contains(out.String(), "Ops Helper(role_ops)") {
		t.Fatalf("chat set output: %s", out.String())
	}
	// group-context 空串恢复继承
	if err := cmdLarkChatSet(newEnv(false), []string{"lbot_1", "oc_keep", "--group-context", ""}); err != nil {
		t.Fatalf("chat set inherit ctx: %v", err)
	}
	if keep, _ = storedBot.ChatOverrideOf("oc_keep"); keep.GroupContextCount != nil {
		t.Fatalf("group context should inherit: %+v", keep)
	}
	// 新建绑定
	if err := cmdLarkChatSet(newEnv(false), []string{"lbot_1", "oc_new", "--trigger", "group", "--group-context", "0", "--workspace", "ws1"}); err != nil {
		t.Fatalf("chat set new: %v", err)
	}
	nw, ok := storedBot.ChatOverrideOf("oc_new")
	if !ok || nw.TriggerPolicy != "group" || nw.WorkspaceID != "ws1" || nw.GroupContextCount == nil || *nw.GroupContextCount != 0 {
		t.Fatalf("new chat binding: %+v", nw)
	}
	if string(lastChatParams["botId"]) != `"lbot_1"` || len(lastChatParams["expectedRev"]) == 0 {
		t.Fatalf("chat save params: %v", lastChatParams)
	}
	// 三态免 @ + 免 @ 白名单 + 群级触发白名单设置与清空
	if err := cmdLarkChatSet(newEnv(false), []string{
		"lbot_1", "oc_new",
		"--no-mention", "allowlist",
		"--no-mention-user", "cli_bitable",
		"--no-mention-user", "ou_vip",
		"--allow-user", "ou_a",
	}); err != nil {
		t.Fatalf("chat set allowlists: %v", err)
	}
	nw, _ = storedBot.ChatOverrideOf("oc_new")
	if nw.EffectiveNoMentionPolicy() != lark.NoMentionAllowlist || len(nw.NoMentionAllowlist) != 2 ||
		len(nw.AllowedUsers) != 1 || nw.AllowedUsers[0] != "ou_a" {
		t.Fatalf("chat set allowlists unexpected: %+v", nw)
	}
	if err := cmdLarkChatSet(newEnv(false), []string{"lbot_1", "oc_new", "--clear-allow-users", "--clear-no-mention-users", "--no-mention", "off"}); err != nil {
		t.Fatalf("chat clear allowlists: %v", err)
	}
	nw, _ = storedBot.ChatOverrideOf("oc_new")
	if nw.EffectiveNoMentionPolicy() != lark.NoMentionOff || len(nw.NoMentionAllowlist) != 0 || len(nw.AllowedUsers) != 0 {
		t.Fatalf("chat clear allowlists unexpected: %+v", nw)
	}
	// 参数校验
	for _, bad := range [][]string{
		{"lbot_1", "oc_x", "--trigger", "all"},
		{"lbot_1", "oc_x", "--group-context", "99"},
		{"lbot_1", "oc_x", "--no-mention", "maybe"},
		{"lbot_1"},
		{"nobot", "oc_x"},
	} {
		if err := cmdLarkChatSet(newEnv(false), bad); err == nil {
			t.Fatalf("expected error for %v", bad)
		}
	}

	// chat list 人类可读与 JSON
	if err := cmdLarkChatList(newEnv(false), []string{"Ops2"}); err != nil {
		t.Fatalf("chat list: %v", err)
	}
	if !strings.Contains(out.String(), "oc_keep") || !strings.Contains(out.String(), "oc_new") {
		t.Fatalf("chat list output: %s", out.String())
	}
	if err := cmdLarkChatList(newEnv(true), []string{"lbot_1"}); err != nil {
		t.Fatalf("chat list json: %v", err)
	}
	var listed struct {
		OK     bool
		Result struct {
			BotID string        `json:"botId"`
			Chats []larkChatRow `json:"chats"`
		}
	}
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil || !listed.OK || len(listed.Result.Chats) != 2 || listed.Result.Chats[0].RoleName != "Ops Helper" {
		t.Fatalf("chat list json: %v %s", err, out.String())
	}
	if err := cmdLarkChatList(newEnv(false), []string{"lbot_1", "--joined"}); err != nil {
		t.Fatalf("chat list joined: %v", err)
	}
	if !strings.Contains(out.String(), "* oc_keep") {
		t.Fatalf("joined output: %s", out.String())
	}

	// chat rm
	if err := cmdLarkChatRemove(newEnv(false), []string{"lbot_1", "oc_new"}); err != nil {
		t.Fatalf("chat rm: %v", err)
	}
	if _, ok := storedBot.ChatOverrideOf("oc_new"); ok {
		t.Fatal("chat rm did not remove binding")
	}
	if err := cmdLarkChatRemove(newEnv(false), []string{"lbot_1", "oc_new"}); err == nil {
		t.Fatal("expected error removing missing binding")
	}
}
