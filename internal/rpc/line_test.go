package rpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
)

func TestReadBoundedLine(t *testing.T) {
	r := bufio.NewReaderSize(strings.NewReader("hello world\n"+strings.Repeat("a", 128)+"\n"), 16)
	line, err := ReadBoundedLine(r, 64)
	if err != nil || string(line) != "hello world" {
		t.Fatalf("line1 = (%q, %v), want (\"hello world\", nil)", string(line), err)
	}
	if _, err := ReadBoundedLine(r, 64); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("oversized line err = %v, want io.ErrShortBuffer", err)
	}
	// 无换行超大流同样立即截断
	r2 := bufio.NewReaderSize(bytes.NewReader(bytes.Repeat([]byte("x"), 200)), 16)
	if _, err := ReadBoundedLine(r2, 100); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("unterminated oversized stream err = %v, want io.ErrShortBuffer", err)
	}
}

func TestServeConnWithFilterRejectsOversizedLine(t *testing.T) {
	srv := NewServer()
	srv.Handle("daemon.info", func(context.Context, json.RawMessage) (any, error) {
		return map[string]bool{"ok": true}, nil
	})
	sConn, cConn := net.Pipe()
	defer cConn.Close()
	go srv.ServeConnWithFilter(context.Background(), sConn, func(method string, stream bool) bool {
		return !stream && method == "daemon.info"
	})
	go func() {
		chunk := bytes.Repeat([]byte("a"), 64*1024)
		for written := 0; written <= RestrictedFirstLineLimit+128*1024; written += len(chunk) {
			if _, err := cConn.Write(chunk); err != nil {
				return
			}
		}
	}()
	line, err := bufio.NewReader(cConn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("read error response: %v", err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("unmarshal resp: %v", err)
	}
	if resp.Error == nil || resp.Error.Code != CodeBadRequest {
		t.Fatalf("oversized line response = %+v, want CodeBadRequest", resp)
	}
}
