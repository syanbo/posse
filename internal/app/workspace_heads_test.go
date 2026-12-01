package app

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkspaceHeadsSlowDisk(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &workspaceHeadCache{}
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var slowCalls, active, peak, result atomic.Int32
	read := func(path string) (string, bool) {
		n := active.Add(1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		defer active.Add(-1)
		if path == "/slow" {
			if slowCalls.Add(1) == 1 {
				close(entered)
			}
			<-release
			return "late", false
		}
		if path == "/multi" || path == "/missing" {
			t.Errorf("unneeded HEAD read for %s", path)
		}
		if path == "/folder" {
			return "deadbeef", true
		}
		return fmt.Sprintf("branch-%d", result.Load()), false
	}
	list := func() []workspace {
		ws := []workspace{{Kind: "main", Path: "/slow", ProjectID: "p", Branch: "registered"}, {Kind: "folder", Path: "/folder", ProjectID: "p", Branch: "registered"}, {Path: "/multi", Branch: "multi", Repos: []wsRepo{{}}}, {Path: "/missing", Missing: true}}
		for i := range 10 {
			ws = append(ws, workspace{Path: fmt.Sprintf("/repo-%d", i), Branch: "registered"})
		}
		return ws
	}
	first := list()
	applied := make(chan struct{})
	go func() { c.apply(ctx, first, read); close(applied) }()
	select {
	case <-applied:
	case <-time.After(time.Second):
		t.Fatal("waiting for disk before first poll")
	}
	for _, w := range first {
		if w.Branch != "registered" && w.Branch != "multi" && !w.Missing {
			t.Fatal("changed daemon branch on first poll")
		}
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("slow path never started")
	}
	poll := func(want string) {
		t.Helper()
		end := time.Now().Add(2 * time.Second)
		for time.Now().Before(end) {
			ws := list()
			c.apply(ctx, ws, read)
			if ws[0].Branch != "registered" || ws[2].Branch != "multi" || ws[3].Branch != "" {
				t.Fatal("fallback was lost")
			}
			ready := ws[1].Branch == "deadbeef" && ws[1].Shown == ""
			for _, w := range ws[4:] {
				ready = ready && w.Branch == want
			}
			if ready {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("healthy paths did not advance to %s", want)
	}
	poll("branch-0")
	result.Store(1)
	poll("branch-1")
	for range 20 {
		c.apply(ctx, nil, read)
		c.apply(ctx, list(), read)
	}
	cancel()
	c.apply(ctx, list(), read)
	if slowCalls.Load() != 1 || peak.Load() > workspaceHeadWorkers {
		t.Fatalf("duplicate/overlapping probes: slow=%d peak=%d", slowCalls.Load(), peak.Load())
	}
}
