//go:build !darwin

package media

import (
	"errors"
	"image"
	"time"
)

// ErrUnsupportedVideo 表示当前平台或文件不支持视频预览。
var ErrUnsupportedVideo = errors.New("unsupported video format")

// VideoInfo 是视频探测得到的基础元数据。
type VideoInfo struct {
	Size     image.Point
	Frame    image.Point
	Duration time.Duration
	Format   string
	HasAudio bool
}

// ProbeVideo 在非 macOS 平台上返回 ErrUnsupportedVideo。
func ProbeVideo(path string, maxPixels int) (VideoInfo, *image.RGBA, error) {
	return VideoInfo{}, nil, ErrUnsupportedVideo
}

// VideoSession 在非 macOS 平台上是空桩实现。
type VideoSession struct{}

// OpenVideoSession 在非 macOS 平台上返回 ErrUnsupportedVideo。
func OpenVideoSession(path string, frameSize image.Point) (*VideoSession, error) {
	return nil, ErrUnsupportedVideo
}

func (s *VideoSession) Play(rate float32)    {}
func (s *VideoSession) Pause()               {}
func (s *VideoSession) Seek(d time.Duration) {}
func (s *VideoSession) SetMuted(muted bool)  {}
func (s *VideoSession) Muted() bool          { return false }
func (s *VideoSession) Position(duration time.Duration, wantPlay bool) (time.Duration, bool, bool, bool) {
	return 0, false, false, false
}
func (s *VideoSession) ReadFrame(dst *image.RGBA) bool { return false }
func (s *VideoSession) Close()                         {}
