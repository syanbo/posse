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

	"posse/internal/rpc"
)

func TestRetiredDiscussionCommandsRemoved(t *testing.T) {
	retired := []string{
		"discussion create",
		"discussion add-member",
		"discussion remove-member",
		"discussion mention",
	}
	for _, name := range retired {
		if cmd, _ := lookup(strings.Fields(name)); cmd != nil && cmd.name == name {
			t.Errorf("retired command still registered: %s", name)
		}
	}

	active := []string{
		"discussion list",
		"discussion show",
		"discussion update",
		"discussion update-member",
		"discussion restart",
		"discussion post",
		"discussion wait",
		"discussion answer",
		"discussion read",
		"discussion pending",
		"discussion summarize",
		"discussion summary",
		"discussion search",
		"discussion key",
		"discussion cancel",
		"discussion stop",
		"discussion interrupt",
		"discussion reorder",
		"discussion trace",
		"discussion retry",
		"discussion confirm",
		"discussion isolate",
		"discussion archive",
		"discussion restore",
	}
	for _, name := range active {
		cmd, rest := lookup(strings.Fields(name))
		if cmd == nil || cmd.name != name || len(rest) != 0 {
			t.Errorf("expected active command %q to remain registered, got cmd=%v rest=%v", name, cmd, rest)
		}
	}
}

func TestPrintProfileAvatarFormatting(t *testing.T) {
	cases := []struct {
		name   string
		avatar string
		want   string
	}{
		{name: "empty", avatar: "", want: "avatar none"},
		{name: "builtin_wf_preserved", avatar: "wf:blocks/cheeky-bleb", want: "avatar wf:blocks/cheeky-bleb"},
		{name: "short_no_panic", avatar: "abc123", want: "avatar abc123"},
		{name: "sha_truncated_to_12", avatar: "0123456789abcdef0123456789abcdef", want: "avatar 0123456789ab"},
		{name: "multibyte_safe", avatar: "头像引用零一二三四五六七八九十", want: "avatar 头像引用零一二三四五六七"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			e := &env{out: &out}
			printProfile(e, profileOut{ID: "fp123", Name: "Alice", Avatar: tc.avatar})
			if !strings.Contains(out.String(), tc.want+" ") {
				t.Fatalf("printProfile output = %q, want substring %q", out.String(), tc.want)
			}
		})
	}
}

func TestCmdProfileSetAvatarRoutingAndValidation(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "profset")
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

	var calls []map[string]any
	srv := rpc.NewServer()
	srv.Handle("profile.set", func(_ context.Context, raw json.RawMessage) (any, error) {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		calls = append(calls, m)
		av, _ := m["avatar"].(string)
		return profileOut{ID: "fp123", Name: "Alice", Avatar: av}, nil
	})
	go srv.Serve(ctx, ln)

	run := func(args ...string) (string, error) {
		var out, errOut bytes.Buffer
		e := &env{home: home, socket: sock, out: &out, errOut: &errOut}
		err := cmdProfileSet(e, args)
		return out.String(), err
	}

	// 内置 wf: 头像（含首尾空白）必须走 params["avatar"] 且不传 path，输出完整保留。
	out, err := run("--avatar", "  wf:blocks/cheeky-bleb  ")
	if err != nil {
		t.Fatalf("wf avatar: %v", err)
	}
	if !strings.Contains(out, "avatar wf:blocks/cheeky-bleb ") {
		t.Fatalf("wf avatar output = %q", out)
	}
	if len(calls) != 1 || calls[0]["avatar"] != "wf:blocks/cheeky-bleb" || calls[0]["path"] != nil {
		t.Fatalf("wf avatar rpc params = %#v", calls)
	}

	// 本地相对文件路径必须转为绝对路径走 params["path"] 且不传 avatar。
	if _, err := run("--avatar", "avatar.png"); err != nil {
		t.Fatalf("file avatar: %v", err)
	}
	gotPath, _ := calls[1]["path"].(string)
	if !filepath.IsAbs(gotPath) || !strings.HasSuffix(gotPath, string(filepath.Separator)+"avatar.png") || calls[1]["avatar"] != nil {
		t.Fatalf("file avatar rpc params = %#v", calls[1])
	}

	// 非法空串、纯空白、互斥组合与无变更参数均在客户端直接拦截，不发 RPC。
	prevCalls := len(calls)
	for _, bad := range [][]string{
		{"--avatar", ""},
		{"--avatar", "   "},
		{"--avatar", "", "--no-avatar"},
		{"--avatar", "wf:blocks/cheeky-bleb", "--no-avatar"},
		{"--no-avatar=false"},
	} {
		if _, err := run(bad...); err == nil {
			t.Fatalf("expected error for args %v, got nil", bad)
		}
	}
	if len(calls) != prevCalls {
		t.Fatalf("invalid args should not trigger RPC, got %d extra calls", len(calls)-prevCalls)
	}
}
