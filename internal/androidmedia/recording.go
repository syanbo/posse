package androidmedia

import (
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"golang.org/x/image/draw"
)

type movieWriter interface {
	video(*image.RGBA, int64) error
	audio([]byte, int64) error
	finish(*image.RGBA, int64) error
	close()
}

type recording struct {
	video    chan frame
	sound    chan sample
	done     chan struct{}
	hasAudio bool
	end      time.Time
	err      error
}

func newRecording(path string, first frame, sound bool) (*recording, error) {
	if path == "" || first.pixels == nil {
		return nil, errors.New("invalid Android recording destination or first frame")
	}
	old, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if old != nil && !old.Mode().IsRegular() {
		return nil, errors.New("invalid Android recording destination or first frame")
	}
	dir, err := os.MkdirTemp(filepath.Dir(path), ".posse-recording-")
	if err != nil {
		return nil, err
	}
	r := &recording{video: make(chan frame, 2), sound: make(chan sample, 128), done: make(chan struct{}), hasAudio: sound}
	ready := make(chan error, 1)
	go func() {
		defer close(r.done)
		defer os.RemoveAll(dir)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		stage := filepath.Join(dir, "capture.mov")
		begin := time.Now()
		size := first.pixels.Bounds().Size()
		writer, err := openMovie(stage, size, sound)
		if err == nil {
			defer writer.close()
			err = writer.video(first.pixels, 0)
		}
		ready <- err
		if err != nil {
			r.err = err
			return
		}
		base := first.pts + begin.Sub(first.at).Microseconds()
		stamp := func(pts int64, arrival time.Time) int64 {
			expected := arrival.Sub(begin).Microseconds()
			elapsed := pts - base
			// 某些编码器重启时会重置时钟，跳变后用该包的主机到达时间。
			if delta := expected - elapsed; delta > 1000000 || delta < -1000000 {
				return max(0, expected)
			}
			return max(0, elapsed)
		}
		var canvas *image.RGBA
		v, a := r.video, r.sound
		lastFrame := first.pixels
		var lastVideo, lastAudio int64 = 0, -1
		for v != nil || a != nil {
			select {
			case f, ok := <-v:
				if !ok {
					v = nil
					continue
				}
				t := max(lastVideo+1, stamp(f.pts, f.at))
				pixels := f.pixels
				if pixels.Bounds().Size() != size {
					if canvas == nil {
						canvas = image.NewRGBA(image.Rectangle{Max: size})
					}
					fitFrame(canvas, pixels)
					pixels = canvas
				}
				r.err = writer.video(pixels, t)
				lastFrame = pixels
				lastVideo = t
			case p, ok := <-a:
				if !ok {
					a = nil
					continue
				}
				t := max(lastAudio, stamp(p.pts, p.at))
				r.err = writer.audio(p.pcm, t)
				lastAudio = t + int64(len(p.pcm)/4)*1000000/48000
			}
			if r.err != nil {
				return
			}
		}
		duration := max(r.end.Sub(begin).Microseconds(), lastVideo+1, lastAudio, int64(1000))
		if r.err = writer.finish(lastFrame, duration); r.err == nil {
			r.err = installMovie(stage, path, old)
		}
	}()
	if err := <-ready; err != nil {
		<-r.done
		return nil, err
	}
	return r, nil
}

func installMovie(stage, path string, before os.FileInfo) error {
	if before == nil {
		if err := moveNewMovie(stage, path); !os.IsExist(err) {
			return err
		}
	} else {
		current, err := os.Lstat(path)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if current != nil && os.SameFile(before, current) && current.Size() == before.Size() && current.ModTime().Equal(before.ModTime()) {
			return os.Rename(stage, path)
		}
	}
	// 一段录制可能很长。目标在保存框关闭后被别的软件占用或改写时，两份都保留。
	file, err := os.CreateTemp(filepath.Dir(path), "Android-recording-*.mov")
	if err != nil {
		return err
	}
	alt := file.Name()
	if err = file.Close(); err == nil {
		err = os.Rename(stage, alt)
	}
	if err != nil {
		_ = os.Remove(alt)
		return err
	}
	return fmt.Errorf("Android recording target changed; recording saved to %s", alt)
}

func fitFrame(dst, src *image.RGBA) {
	clear(dst.Pix)
	to, from := dst.Bounds().Size(), src.Bounds().Size()
	w, h := to.X, to.X*from.Y/from.X
	if h > to.Y {
		w, h = to.Y*from.X/from.Y, to.Y
	}
	x, y := (to.X-w)/2, (to.Y-h)/2
	draw.ApproxBiLinear.Scale(dst, image.Rect(x, y, x+w, y+h), src, src.Bounds(), draw.Src, nil)
}
