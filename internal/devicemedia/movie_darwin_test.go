package devicemedia

import (
	"bytes"
	"encoding/binary"
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMovieAudioAndRotatedVideo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.mov")
	original := []byte("prior file")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	f := image.NewRGBA(image.Rect(0, 0, 160, 96))
	for i := 0; i < len(f.Pix); i += 4 {
		f.Pix[i] = 255
		f.Pix[i+3] = 255
	}
	start := time.Now()
	r, err := newRecording(path, frame{f, 10000000, start}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if contents, err := os.ReadFile(path); err != nil || !bytes.Equal(contents, original) {
		t.Fatalf("destination changed before finish: %v", err)
	}
	portrait := image.NewRGBA(image.Rect(0, 0, 96, 160))
	for i := 0; i < len(portrait.Pix); i += 4 {
		portrait.Pix[i+1] = 255
		portrait.Pix[i+3] = 255
	}
	for i := 1; i < 25; i++ {
		pts := int64(i) * 20000
		pcm := make([]byte, 960*4)
		for j := 0; j < len(pcm); j += 4 {
			binary.LittleEndian.PutUint16(pcm[j:], uint16((j%128)*50))
			binary.LittleEndian.PutUint16(pcm[j+2:], uint16((j%128)*50))
		}
		select {
		case r.sound <- sample{pcm, 10000000 + pts, start.Add(time.Duration(pts) * time.Microsecond)}:
		case <-r.done:
			t.Fatal(r.err)
		}
		if i%2 != 0 {
			select {
			case r.video <- frame{portrait, 10000000 + pts, start.Add(time.Duration(pts) * time.Microsecond)}:
			case <-r.done:
				t.Fatal(r.err)
			}
		}
	}
	r.end = start.Add(500 * time.Millisecond)
	close(r.video)
	close(r.sound)
	<-r.done
	if r.err != nil {
		t.Fatal(r.err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"moov", "mdat", "avc1", "mp4a"} {
		if !bytes.Contains(data, []byte(tag)) {
			t.Fatalf("movie lacks %s", tag)
		}
	}
}

func TestMovieVideoOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "video-only.mov")
	m := New(t.Context(), nil)
	defer m.Close()
	f := image.NewRGBA(image.Rect(0, 0, 128, 128))
	for i := 0; i < len(f.Pix); i += 4 {
		f.Pix[i+2] = 255
		f.Pix[i+3] = 255
	}
	m.Frame(f, 0)
	if err := m.StartRecording(path); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		time.Sleep(15 * time.Millisecond)
		m.Frame(f, int64(i)*15000)
	}
	if err := m.StopRecording(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"moov", "mdat", "avc1"} {
		if !bytes.Contains(data, []byte(tag)) {
			t.Fatalf("video-only movie lacks %s", tag)
		}
	}

	// .mp4 目标路径应使用标准 MPEG-4 容器（ftyp mp42/isom），而非改后缀的 QuickTime .mov。
	mp4Path := filepath.Join(t.TempDir(), "video-only.mp4")
	if err := m.StartRecording(mp4Path); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	m.Frame(f, 100000)
	if err := m.StopRecording(); err != nil {
		t.Fatal(err)
	}
	mp4Data, err := os.ReadFile(mp4Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(mp4Data[:min(64, len(mp4Data))], []byte("mp4")) {
		t.Fatalf("expected MPEG-4 ftyp header for .mp4, got %q", mp4Data[:min(32, len(mp4Data))])
	}
}

func TestPCMScale(t *testing.T) {
	s := newPCMSource()
	defer s.close()
	s.push([]byte{0, 128, 255, 127, 0, 0, 0, 64})
	dst := make([]float32, 4)
	n, err := s.Read(dst)
	if n != 4 || err != nil || dst[0] != -1 || dst[1] <= 0.99 || dst[2] != 0 || dst[3] != 0.5 {
		t.Fatalf("PCM = %v, %d, %v", dst, n, err)
	}
}

func TestChangedRecordingTargetIsPreserved(t *testing.T) {
	for _, existing := range []bool{false, true} {
		dir := t.TempDir()
		target := filepath.Join(dir, "chosen.mov")
		stage := filepath.Join(dir, "encoded.mov")
		var before os.FileInfo
		if existing {
			if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			var err error
			before, err = os.Lstat(target)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(target, []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stage, []byte("movie"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := installMovie(stage, target, before); err == nil {
			t.Fatal("unreported change")
		}
		content, err := os.ReadFile(target)
		if err != nil || string(content) != "changed" {
			t.Fatal("replaced an unrelated target")
		}
		alts, err := filepath.Glob(filepath.Join(dir, "device-recording-*.mov"))
		if err != nil || len(alts) != 1 {
			t.Fatal("recording was not retained")
		}
		content, err = os.ReadFile(alts[0])
		if err != nil || string(content) != "movie" {
			t.Fatal("incorrect retained recording")
		}
	}
}
