package client_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/client"
	"posse/internal/rpc"
)

func TestClientSessionChatOpenAndCallPaths(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "posse-cli-sc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "sc.sock")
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
	srv.HandleStream("session.chat.subscribe", func(_ context.Context, raw json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
		var p rpc.SessionChatSubscribeParams
		if err := rpc.Decode(raw, &p); err != nil {
			return err
		}
		if p.Desktop == nil || p.Desktop.ClientID != "desk-c" {
			return rpc.Errorf(rpc.CodeReadOnly, "missing desktop identity")
		}
		rpc.WriteResult(conn, rpc.SessionChatSubscribeInit{
			Subscribed: true,
			Terminal:   p.Terminal,
			Agent:      "claude",
			SessionID:  "s1",
		})
		b, _ := json.Marshal(rpc.SessionChatFrame{
			Type:      rpc.ChatFrameTick,
			SessionID: "s1",
			EndOffset: 128,
		})
		_, _ = conn.Write(append(b, '\n'))
		return nil
	})
	go srv.Serve(ctx, ln)

	// 1. 远端连接未绑定 Desktop 身份必须被 client.Open 拒绝
	remoteNoDesk := &client.Client{Socket: sock, Remote: true}
	if _, err := remoteNoDesk.OpenSessionChat(ctx, rpc.SessionChatSubscribeParams{Terminal: "t1"}); err == nil {
		t.Fatal("expected read_only error for remote client without desktop identity")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeReadOnly {
			t.Fatalf("err = %v, want read_only", err)
		}
	}

	// 2. 绑定 Desktop 身份后 OpenSessionChat 正常注入 desktop 字段并读到 tick 帧
	deskClient := (&client.Client{Socket: sock, Remote: true}).WithDesktop(rpc.DesktopIdentity{
		ClientID:   "desk-c",
		InstanceID: "inst-1",
		Epoch:      1,
	})
	stream, err := deskClient.OpenSessionChat(ctx, rpc.SessionChatSubscribeParams{Terminal: "t1", From: 64})
	if err != nil {
		t.Fatalf("OpenSessionChat: %v", err)
	}
	defer stream.Close()
	if !stream.Init.Subscribed || stream.Init.Terminal != "t1" {
		t.Fatalf("unexpected init: %+v", stream.Init)
	}
	frame, err := stream.Next(ctx, 2*time.Second)
	if err != nil {
		t.Fatalf("stream.Next: %v", err)
	}
	if frame.Type != rpc.ChatFrameTick || frame.EndOffset != 128 {
		t.Fatalf("unexpected frame: %+v", frame)
	}
}
