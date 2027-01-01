package agent

import "testing"

func TestWorkspaceTrustPrompt(t *testing.T) {
	cases := []struct {
		name   string
		agent  string
		screen []string
		want   bool
	}{
		{
			name:  "antigravity_boxed_trust_prompt",
			agent: "antigravity",
			screen: []string{
				"┌────────────────────────────────────────────────┐",
				"│ Trust this workspace?                          │",
				"│ /Users/alice/Posse/worktrees/demo/feat         │",
				"│                                                │",
				"│ Do you trust the contents of this project?     │",
				"│ ❯ 1. Yes, trust this workspace                 │",
				"│   2. No, exit                                  │",
				"│ Enter to confirm · Esc to cancel               │",
				"└────────────────────────────────────────────────┘",
			},
			want: true,
		},
		{
			name:  "claude_quick_safety_check",
			agent: "claude",
			screen: []string{
				"Accessing workspace:",
				"/Users/alice/Posse/worktrees/demo/feat",
				"",
				"Quick safety check: Is this a project you created or one you trust?",
				"Claude Code'll be able to read, edit, and execute files here.",
				"",
				"❯ 1. Yes, I trust this folder",
				"  2. No, exit",
				"",
				"Enter to confirm · Esc to cancel",
			},
			want: true,
		},
		{
			name:  "claude_legacy_folder_trust",
			agent: "claude",
			screen: []string{
				"Do you trust the files in this folder?",
				"/Users/alice/Posse/worktrees/demo/feat",
				"❯ 1. Yes, proceed",
				"  2. No, exit",
			},
			want: true,
		},
		{
			name:  "grok_directory_trust",
			agent: "grok",
			screen: []string{
				"Trust this directory?",
				"/Users/alice/Posse/worktrees/demo/feat",
				"❯ 1. Yes, trust this directory",
				"  2. Don't trust",
				"Enter to confirm",
			},
			want: true,
		},
		{
			name:  "codex_directory_trust",
			agent: "codex",
			screen: []string{
				"Do you trust the contents of this directory?",
				"1. Yes, continue",
				"2. No, quit",
				"Press enter to continue",
			},
			want: true,
		},
		{
			name:  "false_positive_plain_conversation_phrase",
			agent: "antigravity",
			screen: []string{
				"  Here is my review of the authentication flow.",
				"  Do you trust this library for production use?",
				"  Please check the security notes above.",
			},
			want: false,
		},
		{
			name:  "false_positive_trust_question_without_controls",
			agent: "claude",
			screen: []string{
				"The CLI asks: Do you trust the files in this folder?",
				"Once confirmed it stores the path in settings.",
			},
			want: false,
		},
		{
			name:  "false_positive_controls_above_question",
			agent: "claude",
			screen: []string{
				"Enter to confirm · Esc to cancel",
				"Some unrelated text discussing Trust this workspace",
			},
			want: false,
		},
		{
			name:  "false_positive_single_line_mentioning_both",
			agent: "antigravity",
			screen: []string{
				"We saw 'Trust this workspace? Yes, trust' in the docs.",
			},
			want: false,
		},
		{
			name:  "false_positive_active_antigravity_chat_screen",
			agent: "antigravity",
			screen: []string{
				"  Trust this workspace?",
				"  1. Yes, trust this workspace",
				"────────────────────────────────────────────────",
				"> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)",
				"────────────────────────────────────────────────",
			},
			want: false,
		},
		{
			name:  "false_positive_active_claude_chat_screen",
			agent: "claude",
			screen: []string{
				"Quick safety check: Is this a project you created or one you trust?",
				"1. Yes, I trust this folder",
				"────────────────────────────────────────────────",
				"❯ ",
				"────────────────────────────────────────────────",
				"? for shortcuts",
			},
			want: false,
		},
		{
			name:  "false_positive_running_spinner",
			agent: "antigravity",
			screen: []string{
				"Trust this workspace?",
				"Enter to confirm",
				"⣷  Running command...",
			},
			want: false,
		},
		{
			name:  "unsupported_agent",
			agent: "opencode",
			screen: []string{
				"Trust this workspace?",
				"❯ 1. Yes, trust this workspace",
				"Enter to confirm",
			},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := WorkspaceTrustPrompt(tc.agent, tc.screen); got != tc.want {
				t.Fatalf("WorkspaceTrustPrompt(%q) = %v, want %v", tc.agent, got, tc.want)
			}
		})
	}
}
