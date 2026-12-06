package rpc

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestUnixConnPeerPID(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "test.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	srv := NewServer()
	var gotPID int
	var gotOK bool
	srv.Handle("ping", func(ctx context.Context, _ json.RawMessage) (any, error) {
		gotPID, gotOK = PeerPID(ctx)
		return map[string]int{"pid": gotPID}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)

	var out map[string]int
	if err := Call(ctx, sock, "ping", nil, &out); err != nil {
		t.Fatalf("rpc call: %v", err)
	}
	if !gotOK || gotPID != os.Getpid() {
		t.Fatalf("PeerPID = (%d, %v), want (%d, true)", gotPID, gotOK, os.Getpid())
	}
}
