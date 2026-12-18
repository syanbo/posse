package devicemedia

import (
	"context"
	"errors"
	"image"
	"io"
	"sync"
	"time"

	"github.com/egoist/mygo/audio"
)

// AudioPacket 是一帧 48kHz 双声道 16-bit 小端交错 LPCM 音频数据。
type AudioPacket struct {
	Data []byte
	PTS  int64
}

// AudioStream 是按需打开的实时设备音频流。
type AudioStream interface {
	NextAudio() (AudioPacket, error)
	Close() error
}

// AudioOpener 按需打开设备音频流；为 nil 表示当前设备仅支持视频录屏。
type AudioOpener func(ctx context.Context) (AudioStream, error)

type frame struct {
	pixels *image.RGBA
	pts    int64
	at     time.Time
}

type sample struct {
	pcm []byte
	pts int64
	at  time.Time
}

// Media 统一管理设备投屏音频回放与本地 .mov 录屏，供 Android 与 iOS 插件共用。
type Media struct {
	openAudio AudioOpener
	ctx       context.Context
	cancel    context.CancelFunc
	op        sync.Mutex
	mu        sync.Mutex
	latest    frame
	sound     AudioStream
	player    *audio.Player
	volume    int
	speaker   *pcmSource
	recording *recording
	recStart  time.Time
	overlays  overlayTracker
	notices   chan error
	closed    bool
}

// New 创建设备媒体控制器；openAudio 可为 nil（无音频设备，例如 iOS 模拟器）。
func New(ctx context.Context, openAudio AudioOpener) *Media {
	life, cancel := context.WithCancel(ctx)
	return &Media{
		openAudio: openAudio,
		ctx:       life,
		cancel:    cancel,
		volume:    100,
		notices:   make(chan error, 4),
	}
}

func (m *Media) Notices() <-chan error { return m.notices }

func (m *Media) notify(err error) {
	select {
	case m.notices <- err:
	default:
	}
}

func (m *Media) Status() (playing, recording bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.player != nil, m.recording != nil
}

// RecordingElapsedSec 返回当前录屏已进行秒数；未录屏时为 0。
func (m *Media) RecordingElapsedSec() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.recording == nil || m.recStart.IsZero() {
		return 0
	}
	return int(time.Since(m.recStart).Seconds())
}

// SetCursor 更新 AI 模拟鼠标动作状态；录屏开启时将自动叠录到视频画面中。
func (m *Media) SetCursor(ev CursorOverlay) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.overlays.setCursor(ev, time.Now())
	r := m.recording
	m.mu.Unlock()
	if r != nil {
		r.wakeOverlay()
	}
}

// SetTouch 更新用户本地触控反馈状态；录屏开启且 Enabled=true 时同步叠录触点与轨迹。
func (m *Media) SetTouch(ev TouchOverlay) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.overlays.setTouch(ev, time.Now())
	r := m.recording
	m.mu.Unlock()
	if r != nil {
		r.wakeOverlay()
	}
}

// ClearOverlays 清除当前 AI 光标与触控叠加层。
func (m *Media) ClearOverlays() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.overlays.clearAll(time.Now())
	r := m.recording
	m.mu.Unlock()
	if r != nil {
		r.wakeOverlay()
	}
}

func (m *Media) overlaySnapshotAt(now time.Time) overlaySnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.overlays.snapshot(now)
}

// Frame 投递最新画面帧；pts 为微秒时间戳。
func (m *Media) Frame(img *image.RGBA, pts int64) {
	if img == nil {
		return
	}
	f := frame{img, pts, time.Now()}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.latest = f
	if r := m.recording; r != nil {
		// 显示和控制不能等磁盘。写视频跟不上时允许跳帧，音频走独立队列。
		select {
		case r.video <- f:
		default:
		}
	}
}

func (m *Media) ensureAudio() error {
	if m.openAudio == nil {
		return errors.New("device playback audio capture is unavailable")
	}
	m.mu.Lock()
	have := m.sound != nil
	m.mu.Unlock()
	if have {
		return nil
	}
	if err := m.ctx.Err(); err != nil {
		return err
	}
	s, err := m.openAudio(m.ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.sound = s
	m.mu.Unlock()
	go m.receive(s)
	return nil
}

func (m *Media) receive(s AudioStream) {
	defer s.Close()
	for {
		p, err := s.NextAudio()
		m.mu.Lock()
		if m.sound != s {
			m.mu.Unlock()
			return
		}
		if err != nil {
			m.sound = nil
			m.stopPlayerLocked()
			m.mu.Unlock()
			if m.ctx.Err() == nil {
				m.notify(errors.New("device playback audio capture ended"))
			}
			return
		}
		if m.speaker != nil {
			m.speaker.push(p.Data)
		}
		if r := m.recording; r != nil && r.hasAudio {
			select {
			case r.sound <- sample{p.Data, p.PTS, time.Now()}:
			default:
			}
		}
		m.mu.Unlock()
	}
}

func (m *Media) stopPlayerLocked() {
	if m.player != nil {
		m.speaker.close()
		m.player.Close()
		m.speaker = nil
		m.player = nil
	}
}

func (m *Media) Volume() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.volume
}

func (m *Media) SetVolume(percent int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.volume = min(100, max(0, percent))
	if m.player != nil {
		m.player.SetVolume(float64(m.volume) / 100)
	}
}

func (m *Media) SetPlayback(on bool) error {
	m.op.Lock()
	defer m.op.Unlock()
	if err := m.ctx.Err(); err != nil {
		return err
	}
	if on {
		if err := m.ensureAudio(); err != nil {
			return err
		}
	}
	m.mu.Lock()
	if on && m.player == nil {
		if m.sound == nil {
			m.mu.Unlock()
			return errors.New("device playback audio capture ended")
		}
		m.speaker = newPCMSource()
		m.player = audio.NewPlayer(m.speaker)
		m.player.SetVolume(float64(m.volume) / 100)
		m.player.Play()
	} else if !on {
		m.stopPlayerLocked()
	}
	s := m.unusedAudioLocked()
	m.mu.Unlock()
	if s != nil {
		s.Close()
	}
	return nil
}

func (m *Media) unusedAudioLocked() AudioStream {
	if m.player != nil || m.recording != nil {
		return nil
	}
	s := m.sound
	m.sound = nil
	return s
}

func (m *Media) StartRecording(path string) error {
	m.op.Lock()
	defer m.op.Unlock()
	if err := m.ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	running := m.recording != nil
	haveFrame := m.latest.pixels != nil
	m.mu.Unlock()
	if running {
		return errors.New("device recording is already in progress")
	}
	if !haveFrame {
		return errors.New("wait for a device video frame before recording")
	}
	if m.openAudio != nil {
		audioErr := m.ensureAudio()
		if err := m.ctx.Err(); err != nil {
			return err
		}
		if audioErr != nil {
			m.notify(errors.New("device recording has no audio; playback capture is unavailable"))
		}
	}
	m.mu.Lock()
	first := m.latest
	withAudio := m.sound != nil
	m.mu.Unlock()
	r, err := newRecording(path, first, withAudio, m.overlaySnapshotAt)
	if err != nil {
		m.mu.Lock()
		s := m.unusedAudioLocked()
		m.mu.Unlock()
		if s != nil {
			s.Close()
		}
		return err
	}
	m.mu.Lock()
	m.recording = r
	m.recStart = time.Now()
	m.mu.Unlock()
	go func() {
		<-r.done
		m.mu.Lock()
		unexpected := m.recording == r
		var s AudioStream
		if unexpected {
			m.recording = nil
			m.recStart = time.Time{}
			s = m.unusedAudioLocked()
		}
		m.mu.Unlock()
		if s != nil {
			s.Close()
		}
		if unexpected && r.err != nil {
			m.notify(r.err)
		}
	}()
	return nil
}

func (m *Media) StopRecording() error {
	m.op.Lock()
	defer m.op.Unlock()
	return m.stopRecording()
}

func (m *Media) stopRecording() error {
	m.mu.Lock()
	r := m.recording
	m.recording = nil
	m.recStart = time.Time{}
	if r != nil {
		r.end = time.Now()
		close(r.video)
		close(r.sound)
	}
	s := m.unusedAudioLocked()
	m.mu.Unlock()
	if s != nil {
		s.Close()
	}
	if r != nil {
		<-r.done
		return r.err
	}
	return nil
}

func (m *Media) Close() error {
	m.cancel()
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	m.closed = true
	m.latest = frame{}
	m.stopPlayerLocked()
	m.mu.Unlock()
	return m.stopRecording()
}

type pcmSource struct {
	packets chan []byte
	done    chan struct{}
	pending []byte
}

func newPCMSource() *pcmSource {
	return &pcmSource{packets: make(chan []byte, 4), done: make(chan struct{})}
}
func (s *pcmSource) close() { close(s.done) }
func (s *pcmSource) push(p []byte) {
	select {
	case s.packets <- p:
	default:
		select {
		case <-s.packets:
		default:
		}
		select {
		case s.packets <- p:
		default:
		}
	}
}
func (s *pcmSource) SampleRate() int         { return 48000 }
func (s *pcmSource) Channels() int           { return 2 }
func (s *pcmSource) Len() int64              { return -1 }
func (s *pcmSource) SetPosition(int64) error { return errors.New("device sound is live") }
func (s *pcmSource) Read(dst []float32) (int, error) {
	if len(s.pending) == 0 {
		select {
		case <-s.done:
			return 0, io.EOF
		case s.pending = <-s.packets:
		}
	}
	n := min(len(s.pending)/4, len(dst)/2)
	for i := 0; i < 2*n; i++ {
		dst[i] = float32(int16(uint16(s.pending[i*2])|uint16(s.pending[i*2+1])<<8)) / 32768
	}
	s.pending = s.pending[n*4:]
	return 2 * n, nil
}
