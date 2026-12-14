package client

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureDaemonCancelledBeforeStart(t *testing.T) {
	home := filepath.Join(t.TempDir(), "unused-home")
	c := &Client{Home: home, Socket: filepath.Join(home, "s")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.EnsureDaemonContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("ensure cancelled = %v", err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("cancelled startup created the daemon home")
	}
}

func TestEnsureDaemonRefusesTestBinary(t *testing.T) {
	home := filepath.Join(t.TempDir(), "test-daemon-home")
	c := &Client{Home: home, Socket: filepath.Join(home, "missing.sock")}
	err := c.EnsureDaemonContext(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refusing to start daemon from test binary") {
		t.Fatalf("EnsureDaemonContext in test binary = %v", err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("refused test startup created the daemon home")
	}
}

func TestIsTestExecutable(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/tmp/go-build123/b001/app.test", true},
		{"/tmp/go-build123/b001/client.TEST.exe", true},
		{"/Applications/Posse.app/Contents/MacOS/Posse", false},
		{"/Users/dengbo/Desktop/AI/Apps/posse/bin/posse", false},
	} {
		if got := isTestExecutable(tc.path); got != tc.want {
			t.Errorf("isTestExecutable(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
