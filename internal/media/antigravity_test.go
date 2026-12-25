package media

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/history"
)

func TestAntigravityArtifacts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "brain", "session")
	transcript := filepath.Join(root, ".system_generated", "logs", "transcript.jsonl")
	for _, name := range []string{".user_uploaded/paste.png", "result/clip.mp4", "result/photo.png", ".hidden/skip.png", ".system_generated/logs/media/skip.png"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "result", "photo.png"), filepath.Join(root, "alias.png")); err != nil {
		t.Fatal(err)
	}
	pasted, made, err := antigravityMedia(context.Background(), transcript)
	if err != nil || len(pasted) != 1 || len(made) != 2 || pasted[0].Tag != TagPasted {
		t.Fatal(pasted, made, err)
	}
	made = append(made, Item{Tool: &history.ToolImage{Path: pasted[0].Path, OnDisk: true}})
	pasted, made = uniqueAntigravityMedia(pasted, made)
	if len(pasted) != 1 || len(made) != 2 {
		t.Fatal(pasted, made)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := antigravityMedia(ctx, transcript); err != context.Canceled {
		t.Fatal(err)
	}
}

func TestAntigravityUploadsNewestFirst(t *testing.T) {
	root := filepath.Join(t.TempDir(), "brain", "session")
	transcript := filepath.Join(root, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, ".user_uploaded")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"a.png", "b.png"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(100+int64(i), 0)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	s := NewScanner("antigravity", "session", transcript)
	pasted, _ := s.Scan()
	if len(pasted) != 2 || pasted[0].Label != "b.png" {
		t.Fatalf("uploads: %+v", pasted)
	}
	pasted, _, err := s.ScanContext(context.Background())
	if err != nil || len(pasted) != 2 || pasted[0].Label != "b.png" {
		t.Fatalf("context uploads: %+v, %v", pasted, err)
	}
}

func TestAntigravityBarePathMedia(t *testing.T) {
	root := filepath.Join(t.TempDir(), "brain", "session")
	transcript := filepath.Join(root, ".system_generated", "logs", "transcript.jsonl")
	uploadPath := filepath.Join(root, ".user_uploaded", "uploaded_1.png")
	tempMediaPath := filepath.Join(root, ".tempmediaStorage", "media_1.png")
	unreferencedPath := filepath.Join(root, ".tempmediaStorage", "unused.png")
	clipPath := filepath.Join(root, ".tempmediaStorage", "clip.mp4")
	for _, p := range []string{uploadPath, tempMediaPath, unreferencedPath, clipPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-25T01:00:00Z","content":"hi","media":[{"mime_type":"image/png","uri":"` + uploadPath + `"}]}` + "\n" +
		`{"step_index":2,"type":"GENERIC","created_at":"2026-12-25T01:00:01Z","media":[{"mime_type":"image/png","uri":"` + tempMediaPath + `"},{"mime_type":"video/mp4","uri":"` + clipPath + `"}]}` + "\n"
	if err := os.WriteFile(transcript, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	check := func(name string, pasted, made []Item) {
		t.Helper()
		if len(pasted) != 1 || pasted[0].Path != uploadPath || pasted[0].Tag != TagPasted {
			t.Fatalf("%s pasted = %+v", name, pasted)
		}
		if len(made) != 2 {
			t.Fatalf("%s made = %+v, want 2 items (image + video)", name, made)
		}
		var sawImg, sawVid bool
		for _, it := range made {
			switch it.Path {
			case tempMediaPath:
				sawImg = !it.Video
			case clipPath:
				sawVid = it.Video
			case unreferencedPath:
				t.Fatalf("%s unexpectedly included unreferenced %s", name, unreferencedPath)
			}
		}
		if !sawImg || !sawVid {
			t.Fatalf("%s missing expected media: sawImg=%v sawVid=%v made=%+v", name, sawImg, sawVid, made)
		}
	}

	s1 := NewScanner("antigravity", "session", transcript)
	p1, m1 := s1.Scan()
	check("Scan", p1, m1)

	s2 := NewScanner("antigravity", "session", transcript)
	p2, m2, err := s2.ScanContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	check("ScanContext", p2, m2)
}
