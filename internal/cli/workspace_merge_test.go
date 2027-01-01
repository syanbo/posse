package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWorkspaceMergeCleanupFlag(t *testing.T) {
	t.Run("cleaned", func(t *testing.T) {
		home, calls := startMockDaemon(t, map[string]func(json.RawMessage) (any, error){
			"workspace.merge": func(raw json.RawMessage) (any, error) {
				return map[string]any{
					"merged":  "feat-1",
					"into":    "main",
					"cleaned": true,
				}, nil
			},
		})
		code, stdout, stderr := runCLI(t, home, "workspace", "merge", "demo/feat-1", "--cleanup")
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if len(*calls) != 1 || (*calls)[0].Params["workspace"] != "demo/feat-1" || (*calls)[0].Params["cleanup"] != true {
			t.Fatalf("unexpected rpc calls: %+v", *calls)
		}
		if !strings.Contains(stdout, "merged feat-1 into main\n") || !strings.Contains(stdout, "removed worktree and branch feat-1\n") {
			t.Fatalf("unexpected stdout: %q", stdout)
		}
	})

	t.Run("cleanup_skipped", func(t *testing.T) {
		home, calls := startMockDaemon(t, map[string]func(json.RawMessage) (any, error){
			"workspace.merge": func(raw json.RawMessage) (any, error) {
				return map[string]any{
					"merged":       "feat-2",
					"into":         "main",
					"cleaned":      false,
					"cleanupError": "workspace has 1 running terminals; pass force to close them",
				}, nil
			},
		})
		code, stdout, stderr := runCLI(t, home, "workspace", "merge", "--cleanup", "demo/feat-2")
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if len(*calls) != 1 || (*calls)[0].Params["cleanup"] != true {
			t.Fatalf("unexpected rpc calls: %+v", *calls)
		}
		if !strings.Contains(stdout, "merged feat-2 into main\n") || !strings.Contains(stdout, "cleanup skipped: workspace has 1 running terminals") {
			t.Fatalf("unexpected stdout: %q", stdout)
		}
	})
}
