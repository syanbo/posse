package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestR2UploadBatchOrderCopyAndAuth(t *testing.T) {
	var (
		mu       sync.Mutex
		events   []string
		gotCopy  string
		gotCT    string
		gotCC    string
		gotAuth  bool
		gotBody  string
		attempts int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			gotAuth = true
		}
		if r.Method == http.MethodHead {
			events = append(events, "HEAD "+r.URL.Path)
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/posse-updates/Posse-0.1.92-arm64.dmg" {
			attempts++
			if attempts == 1 {
				// 首次返回 503 验证自动重试
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		if src := r.Header.Get("X-Amz-Copy-Source"); src != "" {
			gotCopy = src
			gotCT = r.Header.Get("Content-Type")
			gotCC = r.Header.Get("Cache-Control")
			events = append(events, "COPY "+r.URL.Path)
			w.WriteHeader(http.StatusOK)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/posse-updates/update-darwin-arm64.json" {
			gotBody = string(body)
		}
		events = append(events, "PUT "+r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dmg := filepath.Join(dir, "posse.dmg")
	manifest := filepath.Join(dir, "update.json")
	if err := os.WriteFile(dmg, []byte("dmg-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte(`{"version":"0.1.92"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("R2_ENDPOINT", srv.URL)
	t.Setenv("R2_ACCESS_KEY_ID", "test-access-key")
	t.Setenv("R2_SECRET_ACCESS_KEY", "test-secret-key")

	if err := run([]string{"--bucket", "posse-updates", "--check"}, strings.NewReader("")); err != nil {
		t.Fatalf("--check failed: %v", err)
	}

	batchInput := strings.Join([]string{
		"put\tPosse-0.1.92-arm64.dmg\t" + dmg + "\tapplication/x-apple-diskimage",
		"barrier",
		"copy\tPosse.dmg\tPosse-0.1.92-arm64.dmg\tapplication/x-apple-diskimage\tno-cache",
		"barrier",
		"put\tupdate-darwin-arm64.json\t" + manifest + "\tapplication/json\tno-cache",
	}, "\n")
	if err := run([]string{"--bucket", "posse-updates", "--concurrency", "4", "--batch"}, strings.NewReader(batchInput)); err != nil {
		t.Fatalf("--batch failed: %v", err)
	}

	if !gotAuth {
		t.Fatal("missing AWS4-HMAC-SHA256 Authorization header")
	}
	if gotCopy != "/posse-updates/Posse-0.1.92-arm64.dmg" {
		t.Fatalf("X-Amz-Copy-Source = %q", gotCopy)
	}
	if gotCT != "application/x-apple-diskimage" || gotCC != "no-cache" {
		t.Fatalf("copy headers CT=%q CC=%q", gotCT, gotCC)
	}
	if gotBody != `{"version":"0.1.92"}` {
		t.Fatalf("manifest body = %q", gotBody)
	}
	wantEvents := []string{
		"HEAD /posse-updates",
		"PUT /posse-updates/Posse-0.1.92-arm64.dmg",
		"COPY /posse-updates/Posse.dmg",
		"PUT /posse-updates/update-darwin-arm64.json",
	}
	if len(events) != len(wantEvents) {
		t.Fatalf("events = %v, want %v", events, wantEvents)
	}
	for i := range wantEvents {
		if events[i] != wantEvents[i] {
			t.Fatalf("events[%d] = %q, want %q (all=%v)", i, events[i], wantEvents[i], events)
		}
	}
}
