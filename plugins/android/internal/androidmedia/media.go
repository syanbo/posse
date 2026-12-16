package androidmedia

import (
	"context"
	"errors"
	"image"
	"io"
	"sync"
	"time"

	"github.com/egoist/mygo/audio"
	"posse/plugins/android/internal/androidmirror"
)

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

type Media struct {
	client    androidmirror.Client
	serial    string
	ctx       context.Context
	cancel    context.CancelFunc
	op        sync.Mutex
	mu        sync.Mutex
	latest    frame
	sound     *androidmirror.Session
	player    *audio.Player
	volume    int
	speaker   *pcmSource
	recording *recording
	notices   chan error
	closed    bool
}

func New(ctx context.Context, client androidmirror.Client, serial string) *Media {
	life, cancel := context.WithCancel(ctx)
	return &Media{client: client, serial: serial, ctx: life, cancel: cancel, volume: 100, notices: make(chan error, 4)}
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
	m.mu.Lock()
	have := m.sound != nil
	m.mu.Unlock()
	if have {
		return nil
	}
	if err := m.ctx.Err(); err != nil {
		return err
	}
	s, err := m.client.OpenAudio(m.ctx, m.serial)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.sound = s
	m.mu.Unlock()
	go m.receive(s)
	return nil
}

func (m *Media) receive(s *androidmirror.Session) {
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
				m.notify(errors.New("Android playback audio capture ended"))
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
			return errors.New("Android playback audio capture ended")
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

func (m *Media) unusedAudioLocked() *androidmirror.Session {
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
		return errors.New("Android recording is already in progress")
	}
	if !haveFrame {
		return errors.New("wait for an Android video frame before recording")
	}
	audioErr := m.ensureAudio()
	if err := m.ctx.Err(); err != nil {
		return err
	}
	if audioErr != nil {
		m.notify(errors.New("Android recording has no audio; playback capture is unavailable"))
	}
	m.mu.Lock()
	first := m.latest
	withAudio := m.sound != nil
	m.mu.Unlock()
	r, err := newRecording(path, first, withAudio)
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
	m.mu.Unlock()
	go func() {
		<-r.done
		m.mu.Lock()
		unexpected := m.recording == r
		var s *androidmirror.Session
		if unexpected {
			m.recording = nil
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

func (m *Media) StopRecording() error { m.op.Lock(); defer m.op.Unlock(); return m.stopRecording() }
func (m *Media) stopRecording() error {
	m.mu.Lock()
	r := m.recording
	m.recording = nil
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
func (s *pcmSource) SetPosition(int64) error { return errors.New("Android sound is live") }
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
