package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"posse/internal/rpc"
)

func TestAppMemoryCLIWritesHeapProfileAndPrintsStats(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "posse-cli-appmem-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })

	ln, err := net.Listen("unix", rpc.AppCtlSocket(home))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		ln.Close()
	})

	fakeProfile := []byte("fake-pprof-payload")
	var gotGC, gotInclude bool
	srv := rpc.NewServer()
	srv.Handle("app.memory", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			GC                 bool `json:"gc"`
			IncludeHeapProfile bool `json:"includeHeapProfile"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		gotGC, gotInclude = p.GC, p.IncludeHeapProfile
		res := map[string]any{
			"pid":               12345,
			"footprintKB":       102400,
			"memoryLimitBytes":  512 << 20,
			"heapAllocBytes":    20 << 20,
			"heapInuseBytes":    30 << 20,
			"heapIdleBytes":     10 << 20,
			"heapReleasedBytes": 8 << 20,
			"heapSysBytes":      40 << 20,
			"heapObjects":       50000,
			"stackInuseBytes":   2 << 20,
			"numGC":             7,
			"goroutines":        25,
		}
		if p.IncludeHeapProfile {
			res["heapProfileB64"] = base64.StdEncoding.EncodeToString(fakeProfile)
		}
		return res, nil
	})
	go srv.Serve(ctx, ln)

	profPath := filepath.Join(home, "out", "heap.pb.gz")
	code, out, errOut := runCLI(t, home, "app", "memory", "--gc", "--heap-profile", profPath)
	if code != 0 {
		t.Fatalf("app memory failed (%d): %s %s", code, out, errOut)
	}
	if !gotGC || !gotInclude {
		t.Fatalf("expected gc=true includeHeapProfile=true, got gc=%v include=%v", gotGC, gotInclude)
	}
	if !strings.Contains(out, "footprint=100.0 MB") || !strings.Contains(out, "memlimit=512.0 MB") || !strings.Contains(out, "alloc=20.0 MB") {
		t.Fatalf("unexpected human output:\n%s", out)
	}
	written, err := os.ReadFile(profPath)
	if err != nil {
		t.Fatalf("read written profile: %v", err)
	}
	if string(written) != string(fakeProfile) {
		t.Fatalf("written profile mismatch: got %q", written)
	}

	// --json 模式在写入文件后不应把大块 base64 吐回 stdout，而是返回 heapProfilePath。
	profPath2 := filepath.Join(home, "out", "heap2.pb.gz")
	code, out, errOut = runCLI(t, home, "app", "memory", "--heap-profile", profPath2, "--json")
	if code != 0 {
		t.Fatalf("app memory --json failed (%d): %s %s", code, out, errOut)
	}
	if strings.Contains(out, "heapProfileB64") || !strings.Contains(out, "heapProfilePath") {
		t.Fatalf("unexpected json output:\n%s", out)
	}
}
