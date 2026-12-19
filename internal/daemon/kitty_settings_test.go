package daemon

import (
	"context"
	"testing"

	"posse/internal/agent"
	"posse/internal/term"
)

func TestKittyQueryReplyFilteredFromUserInput(t *testing.T) {
	cases := []struct {
		name      string
		payload   string
		isReply   bool
		interrupt bool
		typing    bool
	}{
		{"kitty OK", "\x1b_Gi=31;OK\x1b\\", true, false, false},
		{"kitty EINVAL", "\x1b_Gi=33;EINVAL:unsupported medium\x1b\\", true, false, false},
		{"DA1 plus kitty OK", "\x1b[?62;22c\x1b_Gi=31;OK\x1b\\", true, false, false},
		{"kitty OK plus Esc", "\x1b_Gi=31;OK\x1b\\\x1b", false, true, false},
		{"kitty OK plus typing", "\x1b_Gi=31;OK\x1b\\hi", false, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTerminalQueryReply([]byte(tc.payload)); got != tc.isReply {
				t.Fatalf("isTerminalQueryReply(%q) = %v, want %v", tc.payload, got, tc.isReply)
			}
			intr, typ := classifyTerminalUserInput([]byte(tc.payload))
			if intr != tc.interrupt || typ != tc.typing {
				t.Fatalf("classifyTerminalUserInput(%q) = (%v, %v), want (%v, %v)", tc.payload, intr, typ, tc.interrupt, tc.typing)
			}
		})
	}
}

func TestInlineImagesStatusSyncPersistsAndUpdatesSessions(t *testing.T) {
	d, w := newTestDaemon(t)
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "sleep 30"}, "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(0) })

	if !agent.InlineImages(d.cfg.Home) || s.ImageLimit() != term.DefaultKittyImageLimit {
		t.Fatalf("initial state: enabled=%v limit=%d", agent.InlineImages(d.cfg.Home), s.ImageLimit())
	}

	d.desktopInlineImagesReported(context.Background(), false)
	if agent.InlineImages(d.cfg.Home) {
		t.Fatal("agents.json did not persist inlineImages=false")
	}
	if s.ImageLimit() != 0 {
		t.Fatalf("live session ImageLimit() = %d, want 0", s.ImageLimit())
	}

	d.desktopInlineImagesReported(context.Background(), true)
	if !agent.InlineImages(d.cfg.Home) {
		t.Fatal("agents.json did not persist inlineImages=true")
	}
	if s.ImageLimit() != term.DefaultKittyImageLimit {
		t.Fatalf("live session ImageLimit() = %d, want %d", s.ImageLimit(), term.DefaultKittyImageLimit)
	}
}
