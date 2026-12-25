package nativechat

import "testing"

func TestPendingSubmittedInput(t *testing.T) {
	const (
		nudgeMsg  = "Posse: k_123 finished. Run `posse task inbox` to read."
		multiText = "请帮我检查 auth.go 的鉴权边界\n再补充一条回归测试"
	)

	cases := []struct {
		name   string
		agent  string
		screen []string
		sent   string
		want   bool
	}{
		{
			name:  "claude slash command pending",
			agent: "claude",
			screen: []string{
				"⏺ 上一轮已完成",
				"──────────────────────────────",
				"❯ /compact focus on auth",
				"──────────────────────────────",
				"  ? for shortcuts",
			},
			sent: "/compact focus on auth",
			want: true,
		},
		{
			name:  "claude wrapped nudge pending",
			agent: "claude",
			screen: []string{
				"──────────────────────────────",
				"❯ Posse: k_123 finished. Run",
				"  `posse task inbox` to read.",
				"──────────────────────────────",
			},
			sent: nudgeMsg,
			want: true,
		},
		{
			name:  "claude multiline first line prefix match",
			agent: "claude",
			screen: []string{
				"──────────────────────────────",
				"❯ 请帮我检查 auth.go 的鉴权边界",
				"──────────────────────────────",
			},
			sent: multiText,
			want: true,
		},
		{
			name:  "claude narrow truncated prefix match",
			agent: "claude",
			screen: []string{
				"──────────────────────────────",
				"❯ Posse: k_123 finished. Run…",
				"──────────────────────────────",
			},
			sent: nudgeMsg,
			want: true,
		},
		{
			name:  "claude already submitted empty prompt",
			agent: "claude",
			screen: []string{
				"──────────────────────────────",
				"❯ ",
				"──────────────────────────────",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "claude busy status line returns false",
			agent: "claude",
			screen: []string{
				"✻ Puzzling… (12s · ↓ 1.2k tokens)",
				"──────────────────────────────",
				"❯ /compact",
				"──────────────────────────────",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "claude unrelated user draft returns false",
			agent: "claude",
			screen: []string{
				"──────────────────────────────",
				"❯ 帮我改一下 README",
				"──────────────────────────────",
			},
			sent: nudgeMsg,
			want: false,
		},
		{
			name:  "claude short partial prefix fails closed",
			agent: "claude",
			screen: []string{
				"──────────────────────────────",
				"❯ /com",
				"──────────────────────────────",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "claude mixed user prefix fails closed",
			agent: "claude",
			screen: []string{
				"──────────────────────────────",
				"❯ draft /compact",
				"──────────────────────────────",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "claude partial prefix without ellipsis fails closed",
			agent: "claude",
			screen: []string{
				"──────────────────────────────",
				"❯ Posse: k_123 finished",
				"──────────────────────────────",
			},
			sent: nudgeMsg,
			want: false,
		},
		{
			name:  "claude busy footer esc to interrupt fails closed",
			agent: "claude",
			screen: []string{
				"──────────────────────────────",
				"❯ /compact",
				"──────────────────────────────",
				"  esc to interrupt · tab to queue",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "claude confirm prompt above input fails closed",
			agent: "claude",
			screen: []string{
				"Do you want to proceed?",
				"──────────────────────────────",
				"❯ /compact",
				"──────────────────────────────",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "claude default placeholder collision fails closed",
			agent: "claude",
			screen: []string{
				"──────────────────────────────",
				"❯\u00a0Try \"how does main.go work?\"",
				"──────────────────────────────",
			},
			sent: `Try "how does main.go work?"`,
			want: false,
		},
		{
			name:  "claude missing bottom rule fails closed",
			agent: "claude",
			screen: []string{
				"──────────────────────────────",
				"❯ /compact",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "codex single line pending with footer",
			agent: "codex",
			screen: []string{
				"• Done",
				"› /compact",
				"  gpt-5.4 · 92% left · ~/repo",
			},
			sent: "/compact",
			want: true,
		},
		{
			name:  "codex idle footer context used window warning",
			agent: "codex",
			screen: []string{
				"• Done",
				"› /compact",
				"  ⚠ 85% used · context window",
			},
			sent: "/compact",
			want: true,
		},
		{
			name:  "codex slash command skips candidate menu lines",
			agent: "codex",
			screen: []string{
				"• Done",
				"› /compact",
				"  /compact   Summarize conversation to save context",
				"  /clear     Clear conversation",
				"  gpt-5.4 · 92% left · ~/repo",
			},
			sent: "/compact",
			want: true,
		},
		{
			name:  "codex history echo followed by output line fails closed",
			agent: "codex",
			screen: []string{
				"  Worked for 12s • 02:02",
				"› /compact",
				"• Compacting conversation…",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "codex history echo followed by worked line fails closed",
			agent: "codex",
			screen: []string{
				"",
				"› /compact",
				"  Worked for 12s • 02:02",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "codex history echo far above screen bottom fails closed",
			agent: "codex",
			screen: []string{
				"",
				"› /compact",
				"", "", "", "", "", "", "", "", "", "", "", "",
				"  ? for shortcuts",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "codex busy footer esc to interrupt fails closed",
			agent: "codex",
			screen: []string{
				"• Streaming",
				"› /compact",
				"  esc to interrupt · tab to queue",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "codex default placeholder collision fails closed",
			agent: "codex",
			screen: []string{
				"• Done",
				"› Ask Codex to do anything",
				"  ? for shortcuts",
			},
			sent: "Ask Codex to do anything",
			want: false,
		},
		{
			name:  "codex wrapped multiline pending",
			agent: "codex",
			screen: []string{
				"• Done",
				"› 请帮我检查 auth.go 的鉴权边界",
				"  再补充一条回归测试",
				"  ? for shortcuts",
			},
			sent: multiText,
			want: true,
		},
		{
			name:  "codex empty prompt already submitted",
			agent: "codex",
			screen: []string{
				"• Done",
				"› ",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "codex working status line returns false",
			agent: "codex",
			screen: []string{
				"• Working (4s • esc to interrupt)",
				"› /compact",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "codex unrelated draft returns false",
			agent: "codex",
			screen: []string{
				"• Done",
				"› fix another issue",
			},
			sent: nudgeMsg,
			want: false,
		},
		{
			name:  "antigravity single line pending",
			agent: "antigravity",
			screen: []string{
				"Done.",
				"────────────────────────────────────────",
				"> /compact",
				"────────────────────────────────────────",
			},
			sent: "/compact",
			want: true,
		},
		{
			name:  "antigravity extra rule below input still finds prompt",
			agent: "antigravity",
			screen: []string{
				"Done.",
				"────────────────────────────────────────",
				"> /compact",
				"────────────────────────────────────────",
				"  /compact  Compress conversation",
				"────────────────────────────────────────",
			},
			sent: "/compact",
			want: true,
		},
		{
			name:  "antigravity alias agy normalized",
			agent: "agy",
			screen: []string{
				"────────────────────────────────────────",
				"> 请帮我检查 auth.go 的鉴权边界",
				"  再补充一条回归测试",
				"────────────────────────────────────────",
			},
			sent: multiText,
			want: true,
		},
		{
			name:  "antigravity placeholder empty returns false",
			agent: "antigravity",
			screen: []string{
				"────────────────────────────────────────",
				"> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)",
				"────────────────────────────────────────",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "antigravity busy running above prompt returns false",
			agent: "antigravity",
			screen: []string{
				"● Running (go test ./...) (ctrl+o to expand)",
				"⣷  Running command...",
				"────────────────────────────────────────",
				"> /compact",
				"────────────────────────────────────────",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "antigravity confirmation footer below prompt returns false",
			agent: "antigravity",
			screen: []string{
				"────────────────────────────────────────",
				"> /compact",
				"────────────────────────────────────────",
				"Enter to confirm · Esc to cancel",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "antigravity sent text containing busy words does not false-block",
			agent: "antigravity",
			screen: []string{
				"────────────────────────────────────────",
				"> check esc to cancel handling",
				"────────────────────────────────────────",
			},
			sent: "check esc to cancel handling",
			want: true,
		},
		{
			name:  "antigravity unrelated draft returns false",
			agent: "antigravity",
			screen: []string{
				"────────────────────────────────────────",
				"> my own draft",
				"────────────────────────────────────────",
			},
			sent: nudgeMsg,
			want: false,
		},
		{
			name:  "grok fails closed",
			agent: "grok",
			screen: []string{
				"──────────────────────────────",
				"❯ /compact",
				"──────────────────────────────",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "opencode fails closed",
			agent: "opencode",
			screen: []string{
				"• Done",
				"› /compact",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:  "unknown agent fails closed",
			agent: "mystery-cli",
			screen: []string{
				"──────────────────────────────",
				"❯ /compact",
				"──────────────────────────────",
			},
			sent: "/compact",
			want: false,
		},
		{
			name:   "blank screen fails closed",
			agent:  "claude",
			screen: nil,
			sent:   "/compact",
			want:   false,
		},
		{
			name:  "empty sent text fails closed",
			agent: "claude",
			screen: []string{
				"──────────────────────────────",
				"❯ /compact",
				"──────────────────────────────",
			},
			sent: "   ",
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := PendingSubmittedInput(tc.agent, tc.screen, tc.sent); got != tc.want {
				t.Fatalf("PendingSubmittedInput(%q, screen, %q) = %v, want %v", tc.agent, tc.sent, got, tc.want)
			}
		})
	}
}
