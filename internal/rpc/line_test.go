package rpc

import (
	"bufio"
	"bytes"
	"errors"
	"io"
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
