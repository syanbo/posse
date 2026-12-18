package devicemedia

import (
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
	video       chan frame
	sound       chan sample
	overlayWake chan struct{}
	done        chan struct{}
	hasAudio    bool
	end         time.Time
	err         error
}

func (r *recording) wakeOverlay() {
	if r == nil || r.overlayWake == nil {
		return
	}
	select {
	case r.overlayWake <- struct{}{}:
	default:
	}
}

func newRecording(path string, first frame, sound bool, getOverlay func(time.Time) overlaySnapshot) (*recording, error) {
	if path == "" || first.pixels == nil {
		return nil, errors.New("invalid device recording destination or first frame")
	}
	old, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if old != nil && !old.Mode().IsRegular() {
		return nil, errors.New("invalid device recording destination or first frame")
	}
	dir, err := os.MkdirTemp(filepath.Dir(path), ".posse-recording-")
	if err != nil {
		return nil, err
	}
	r := &recording{
		video:       make(chan frame, 2),
		sound:       make(chan sample, 128),
		overlayWake: make(chan struct{}, 1),
		done:        make(chan struct{}),
		hasAudio:    sound,
	}
	ready := make(chan error, 1)
	go func() {
		defer close(r.done)
		defer os.RemoveAll(dir)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		ext := ".mov"
		if strings.EqualFold(filepath.Ext(path), ".mp4") {
			ext = ".mp4"
		}
		stage := filepath.Join(dir, "capture"+ext)
		begin := time.Now()
		size := first.pixels.Bounds().Size()
		contentRect := image.Rect(0, 0, size.X, size.Y)
		var compCanvas *image.RGBA
		renderOverlay := func(src *image.RGBA, rect image.Rectangle, now time.Time) (*image.RGBA, time.Duration) {
			if getOverlay == nil || src == nil {
				return src, 0
			}
			snap := getOverlay(now)
			if !snap.visible {
				return src, snap.nextWake
			}
			if compCanvas == nil {
				compCanvas = image.NewRGBA(image.Rect(0, 0, size.X, size.Y))
			}
			if src.Bounds() == compCanvas.Bounds() && src.Stride == compCanvas.Stride {
				copy(compCanvas.Pix, src.Pix)
			} else {
				draw.Draw(compCanvas, compCanvas.Bounds(), src, src.Bounds().Min, draw.Src)
			}
			snap.draw(compCanvas, rect)
			return compCanvas, snap.nextWake
		}

		writer, err := openMovie(stage, size, sound)
		var nextWake time.Duration
		if err == nil {
			defer writer.close()
			var firstOut *image.RGBA
			firstOut, nextWake = renderOverlay(first.pixels, contentRect, begin)
			err = writer.video(firstOut, 0)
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
		var animTimer *time.Timer
		var animCh <-chan time.Time
		stopAnim := func() {
			if animTimer != nil {
				animTimer.Stop()
				animTimer = nil
			}
			animCh = nil
		}
		defer stopAnim()
		armAnim := func(d time.Duration) {
			if d <= 0 || v == nil {
				stopAnim()
				return
			}
			if animTimer == nil {
				animTimer = time.NewTimer(d)
			} else {
				if !animTimer.Stop() {
					select {
					case <-animTimer.C:
					default:
					}
				}
				animTimer.Reset(d)
			}
			animCh = animTimer.C
		}
		armAnim(nextWake)
		var ovWake <-chan struct{} = r.overlayWake
		if getOverlay == nil {
			ovWake = nil
		}
		for v != nil || a != nil {
			select {
			case f, ok := <-v:
				if !ok {
					v = nil
					ovWake = nil
					stopAnim()
					continue
				}
				t := max(lastVideo+1, stamp(f.pts, f.at))
				pixels := f.pixels
				if pixels.Bounds().Size() != size {
					if canvas == nil {
						canvas = image.NewRGBA(image.Rectangle{Max: size})
					}
					contentRect = fitFrame(canvas, pixels)
					pixels = canvas
				} else {
					contentRect = image.Rect(0, 0, size.X, size.Y)
				}
				outPixels, wake := renderOverlay(pixels, contentRect, f.at)
				r.err = writer.video(outPixels, t)
				lastFrame = pixels
				lastVideo = t
				armAnim(wake)
			case <-ovWake:
				now := time.Now()
				t := max(lastVideo+1, now.Sub(begin).Microseconds())
				outPixels, wake := renderOverlay(lastFrame, contentRect, now)
				r.err = writer.video(outPixels, t)
				lastVideo = t
				armAnim(wake)
			case <-animCh:
				animCh = nil
				now := time.Now()
				t := max(lastVideo+1, now.Sub(begin).Microseconds())
				outPixels, wake := renderOverlay(lastFrame, contentRect, now)
				r.err = writer.video(outPixels, t)
				lastVideo = t
				armAnim(wake)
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
		finalOut, _ := renderOverlay(lastFrame, contentRect, r.end)
		if r.err = writer.finish(finalOut, duration); r.err == nil {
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
	ext := filepath.Ext(stage)
	if ext == "" {
		ext = ".mov"
	}
	file, err := os.CreateTemp(filepath.Dir(path), "device-recording-*"+ext)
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
	return fmt.Errorf("device recording target changed; recording saved to %s", alt)
}

func fitFrame(dst, src *image.RGBA) image.Rectangle {
	clear(dst.Pix)
	to, from := dst.Bounds().Size(), src.Bounds().Size()
	w, h := to.X, to.X*from.Y/from.X
	if h > to.Y {
		w, h = to.Y*from.X/from.Y, to.Y
	}
	x, y := (to.X-w)/2, (to.Y-h)/2
	rect := image.Rect(x, y, x+w, y+h)
	draw.ApproxBiLinear.Scale(dst, rect, src, src.Bounds(), draw.Src, nil)
	return rect
}
