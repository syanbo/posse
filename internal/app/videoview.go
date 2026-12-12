package app

import (
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/media"
)

const (
	// videoMaxPixels 是视频解码输出帧的像素上限（约 16 MiB/帧），防止 4K/8K 视频占用过多内存。
	videoMaxPixels  = 4 << 20
	videoScrubStep  = 5 * time.Second
	videoTick       = 16 * time.Millisecond
	videoSeekFrames = 20
	videoClickSlop  = 4
	videoTrackH     = 4
	videoThumbD     = 10
)

var (
	videoSpeeds      = []float32{0.5, 1, 1.25, 1.5, 2}
	errVideoTooLarge = errors.New("video exceeds size limit")
)

// videoSession 抽象原生视频播放会话，由 *media.VideoSession 实现，测试中可注入假帧源。
type videoSession interface {
	Play(rate float32)
	Pause()
	Seek(d time.Duration)
	SetMuted(muted bool)
	Position(duration time.Duration, wantPlay bool) (pos time.Duration, playing, ended, failed bool)
	ReadFrame(dst *image.RGBA) bool
	Close()
}

var openVideoSession = func(path string, frameSize image.Point) (videoSession, error) {
	return media.OpenVideoSession(path, frameSize)
}

// isVideoPath 报告路径扩展名是否属于需要按视频预览处理的常见视频容器。
func isVideoPath(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".mp4", ".mov", ".m4v", ".webm", ".mkv", ".avi", ".mpg", ".mpeg", ".3gp":
		return true
	}
	return false
}

// videoView 是每个文件视图私有的视频交互状态，分栏打开同一视频时各自独立，避免进度条宽度与拖拽状态串扰。
type videoView struct {
	trackW       float32
	clickPending bool
	downX, downY float32
	moved        bool
	scrubbing    bool
}

// videoPlayer 管理一个视频文档的解码帧双缓冲、播放控制状态与惰性原生会话。
type videoPlayer struct {
	bm          *ui.Bitmap
	bufs        [2]*image.RGBA
	bufIdx      int
	info        media.VideoInfo
	playPath    string
	tempDir     string
	session     videoSession
	pos         time.Duration
	wantPlay    bool
	ended       bool
	muted       bool
	loop        bool
	speed       float32
	scrubCount  int
	seekPending int
	lastFrame   uint64
	shownSec    int
	stepFrame   uint64
	stepNow     time.Time
	failed      bool
}

func newVideoPlayer(info media.VideoInfo, first *image.RGBA, playPath, tempDir string) *videoPlayer {
	second := image.NewRGBA(first.Rect)
	copy(second.Pix, first.Pix)
	return &videoPlayer{
		bm:       ui.NewBitmap(first),
		bufs:     [2]*image.RGBA{first, second},
		info:     info,
		playPath: playPath,
		tempDir:  tempDir,
		speed:    1,
	}
}

func (vp *videoPlayer) ensureSession(hasWin bool) bool {
	if vp.session != nil {
		return true
	}
	if !hasWin || vp.playPath == "" {
		return false
	}
	s, err := openVideoSession(vp.playPath, vp.info.Frame)
	if err != nil {
		vp.failed = true
		return false
	}
	vp.session = s
	if vp.muted {
		s.SetMuted(true)
	}
	if vp.pos > 0 {
		s.Seek(vp.pos)
	}
	return true
}

func (vp *videoPlayer) play(hasWin bool) {
	restart := vp.ended || (vp.info.Duration > 0 && vp.pos >= vp.info.Duration-50*time.Millisecond)
	if restart {
		vp.pos = 0
		vp.ended = false
	}
	vp.wantPlay = true
	if vp.ensureSession(hasWin) {
		if restart {
			vp.session.Seek(0)
		}
		vp.session.Play(vp.speed)
	}
}

func (vp *videoPlayer) pause() {
	vp.wantPlay = false
	if vp.session != nil {
		vp.session.Pause()
	}
}

func (vp *videoPlayer) togglePlay(hasWin bool) {
	if vp.wantPlay {
		vp.pause()
		return
	}
	vp.play(hasWin)
}

func (vp *videoPlayer) seek(d time.Duration, hasWin bool) {
	if d < 0 {
		d = 0
	}
	if vp.info.Duration > 0 && d > vp.info.Duration {
		d = vp.info.Duration
	}
	vp.pos = d
	vp.ended = false
	if vp.ensureSession(hasWin) {
		vp.session.Seek(d)
		vp.seekPending = videoSeekFrames
	}
}

func (vp *videoPlayer) seekRatio(x, w float32, hasWin bool) {
	if w <= 0 || vp.info.Duration <= 0 {
		return
	}
	frac := min(max(x/w, 0), 1)
	target := time.Duration(math.Round(float64(vp.info.Duration) * float64(frac)))
	vp.seek(target, hasWin)
}

func (vp *videoPlayer) setSpeed(rate float32, hasWin bool) {
	vp.speed = rate
	if vp.wantPlay && vp.session != nil {
		vp.session.Play(rate)
	}
}

func (vp *videoPlayer) toggleMute(hasWin bool) {
	vp.muted = !vp.muted
	if vp.session != nil {
		vp.session.SetMuted(vp.muted)
	}
}

func (vp *videoPlayer) toggleLoop() {
	vp.loop = !vp.loop
}

func (vp *videoPlayer) progress() float32 {
	if vp.info.Duration <= 0 {
		return 0
	}
	return float32(min(max(float64(vp.pos)/float64(vp.info.Duration), 0), 1))
}

// nextBuildDelay 返回距离下一次需要重建视图（跨整秒或播完边界）的等待时长。
func (vp *videoPlayer) nextBuildDelay() time.Duration {
	rem := time.Second - (vp.pos % time.Second)
	if vp.info.Duration > vp.pos {
		if left := vp.info.Duration - vp.pos; left < rem {
			rem = left
		}
	}
	if vp.speed > 0 {
		rem = time.Duration(float64(rem) / float64(vp.speed))
	}
	return max(rem, videoTick)
}

// step 在 Draw 回调里同步原生播放进度和最新解码帧；空闲暂停态不预约重画以保持零 CPU 占用。
// 同一帧（含分栏多视图）只推进一次会话状态，但每个视图各自预约局部重绘。
func (vp *videoPlayer) step(a *app, p *ui.Painter) {
	if vp == nil || (!vp.wantPlay && vp.seekPending <= 0) {
		return
	}
	if vp.session == nil {
		return
	}
	now := p.Now()
	if vp.stepFrame == a.frameSeq && vp.stepNow == now {
		if vp.wantPlay || vp.seekPending > 0 {
			p.RepaintAfter(videoTick)
		}
		return
	}
	vp.stepFrame, vp.stepNow = a.frameSeq, now

	needRebuild := false
	pos, _, ended, failed := vp.session.Position(vp.info.Duration, vp.wantPlay)
	if failed {
		if !vp.failed || vp.wantPlay {
			needRebuild = true
		}
		vp.failed = true
		vp.wantPlay = false
		vp.seekPending = 0
		if needRebuild {
			a.update(func() {})
		}
		return
	}
	if vp.wantPlay && vp.scrubCount == 0 {
		vp.pos = pos
	}
	if ended {
		if vp.loop {
			vp.pos = 0
			vp.ended = false
			vp.session.Seek(0)
			vp.session.Play(vp.speed)
		} else {
			vp.wantPlay = false
			vp.ended = true
			if vp.info.Duration > 0 {
				vp.pos = vp.info.Duration
			}
			vp.session.Pause()
			needRebuild = true
		}
	}
	if int(vp.pos/time.Second) != vp.shownSec {
		needRebuild = true
	}
	nextIdx := 1 - vp.bufIdx
	if vp.session.ReadFrame(vp.bufs[nextIdx]) {
		vp.bm.Update(vp.bufs[nextIdx])
		vp.bufIdx = nextIdx
		if !vp.wantPlay && vp.seekPending > 0 {
			vp.seekPending = 0
		}
	} else if !vp.wantPlay && vp.seekPending > 0 {
		vp.seekPending--
	}
	if needRebuild {
		a.update(func() {})
	}
	if vp.wantPlay || vp.seekPending > 0 {
		p.RepaintAfter(videoTick)
	}
}

func (vp *videoPlayer) close() {
	if vp == nil {
		return
	}
	vp.wantPlay = false
	vp.seekPending = 0
	vp.scrubCount = 0
	if vp.session != nil {
		vp.session.Close()
		vp.session = nil
	}
	if vp.tempDir != "" {
		os.RemoveAll(vp.tempDir)
		vp.tempDir = ""
	}
}

// closeVideo 停止并释放文档持有的视频会话和远端临时目录。
func closeVideo(d *fileDoc) {
	if d == nil || d.video == nil {
		return
	}
	d.video.close()
	d.video = nil
}

// pauseHiddenVideos 在每帧构建结束后暂停不再可见的视频，防止切走标签、工作区或页面后后台继续播声音。
func (a *app) pauseHiddenVideos() {
	seen := make(map[*videoPlayer]bool)
	check := func(d *fileDoc) {
		if d == nil || d.video == nil || seen[d.video] {
			return
		}
		seen[d.video] = true
		if d.video.wantPlay && d.video.lastFrame != a.frameSeq {
			d.video.pause()
		}
	}
	for _, v := range a.files {
		for _, d := range v.docs {
			check(d)
		}
	}
	if a.preview != nil {
		for _, d := range a.preview.docs {
			check(d)
		}
	}
	for _, docs := range a.skills.reader.tabs {
		for _, d := range docs {
			check(d)
		}
	}
}

func formatVideoTime(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int(d / time.Second)
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}

func formatVideoSpeed(rate float32) string {
	return fmt.Sprintf("%g×", rate)
}

// videoBar 是视频在文档顶栏右边的部分：分辨率/格式/大小、缩放比例菜单与外部打开按钮。
func (a *app) videoBar(v *filesView, d *fileDoc) {
	ui.Text(imageMetaText(d.imgInfo)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true))
	a.zoomMenuButton(d)
	if a.remoteHost() {
		// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
		pressable(iconButtonSized(iconOpen, L().FilesOpenCopy(), compactBox(), smallIcon())).Disabled(v == nil || v.transfer != nil).OnClick(func() {
			a.chooseDownload(L(), v, d.path, true)
		})
		return
	}
	// TODO(mygo 1.0): this handler changes a.err, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
	pressable(iconButtonSized(iconOpen, L().FilesOpenWithDefaultApp(), compactBox(), smallIcon())).OnClick(func() {
		if err := mygo.Shell.OpenPath(d.path); err != nil {
			a.err = errtext.Text(err)
		}
	})
}

// videoDocView 渲染视频视口与底栏控制条。
func (a *app) videoDocView(d *fileDoc) {
	c := ui.Current()
	vp := d.video
	if vp == nil || d.img == nil {
		return
	}
	vp.lastFrame = a.frameSeq
	t := c.Theme()
	v := &d.iv
	vv := &d.vv
	hasWin := a.win != nil
	if v.vw == 0 {
		// TODO(mygo 1.0): c.AnimationFrame is gone: an animated value (ui.NewAnimated, ui.Spring) or ui.OnFrame asks for frames while it moves; in a Draw, p.RepaintNext()
		c.AnimationFrame()
	}
	if vp.wantPlay {
		// 局部重绘只跑 Draw，不跑 build；在下一整秒/结尾边界兜底触发一次 build 刷新时间与按钮状态。
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(vp.nextBuildDelay())
	}

	root := ui.Column().Key("vid:"+docKey(d)).Style(style.Grow(1), style.MinHeight(0)).Focusable().FocusRing(false)
	if d.focus && (a.docFocusPane || a.skillFileActive()) {
		// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
		root.Focus()
		d.focus = false
	}
	// TODO(mygo 1.0): an element's shortcuts are .OnShortcut(mods, key, fn) in 1.0, or .OnKey(func(ev ui.KeyEvent) bool { … }) returning whether it took the key; window-wide, ui.Shortcut(mods, key, fn)
	switch {
	case root.Shortcut(0, ui.KeySpace):
		vp.togglePlay(hasWin)
	case root.Shortcut(0, ui.KeyLeft):
		vp.seek(vp.pos-videoScrubStep, hasWin)
	case root.Shortcut(0, ui.KeyRight):
		vp.seek(vp.pos+videoScrubStep, hasWin)
	case vp.info.HasAudio && root.Shortcut(0, ui.KeyM):
		vp.toggleMute(hasWin)
	}

	root.Children(func() {
		stage := ui.Box().Key("vid-stage:"+docKey(d)).Style(style.Grow(1), style.MinHeight(0), style.Overflow(style.ClipY))
		switch {
		case v.drag:
			// TODO(mygo 1.0): .Cursor is an attribute now: put s.Cursor(…) in the element's Style, given a signal or a function of the state
			stage.Cursor(style.CursorGrabbing)
		case d.pannable():
			// TODO(mygo 1.0): .Cursor is an attribute now: put s.Cursor(…) in the element's Style, given a signal or a function of the state
			stage.Cursor(style.CursorGrab)
		default:
			// TODO(mygo 1.0): .Cursor is an attribute now: put s.Cursor(…) in the element's Style, given a signal or a function of the state
			stage.Cursor(style.CursorDefault)
		}
		// TODO(mygo 1.0): HandleInput is gone: use OnPointer, OnPointerMove, OnKey, OnScroll and OnTouch
		stage.HandleInput(func(ev ui.InputEvent) bool {
			// TODO(mygo 1.0): this ui.InputKind is gone: use OnPointer (ui.PointerEvent), OnPointerMove, OnKey (ui.KeyEvent), OnScroll, OnPinch and OnTouch
			switch ev.Kind {
			case ui.InputScroll:
				if ev.Mods&ui.Cmd != 0 {
					d.setZoom(d.curZoom()*float32(math.Exp(float64(-ev.DY)*0.005)), ev.X, ev.Y)
					return true
				}
				if !d.pannable() {
					return false
				}
				if v.zoom == 0 {
					d.setZoom(d.curZoom(), v.vw/2, v.vh/2)
				}
				s := d.imageScale(v.zoom)
				v.cx += ev.DX / s
				v.cy += ev.DY / s
				d.clampImage()
				return true
			case ui.InputPointerDown:
				if ev.Button != 0 {
					return false
				}
				d.focus = true
				if ev.Clicks == 2 {
					vv.clickPending, vv.moved, v.drag = false, false, false
					fit := d.fitZoom()
					switch {
					case v.zoom == 0 && fit < 0.999:
						d.setZoom(1, ev.X, ev.Y)
					case v.zoom == 0:
						d.setZoom(2, ev.X, ev.Y)
					default:
						d.setZoom(0, 0, 0)
					}
					return true
				}
				vv.clickPending, vv.downX, vv.downY, vv.moved = true, ev.X, ev.Y, false
				if d.pannable() {
					if v.zoom == 0 {
						d.setZoom(d.curZoom(), v.vw/2, v.vh/2)
					}
					v.drag, v.lastX, v.lastY = true, ev.X, ev.Y
				}
				return true
			case ui.InputPointerMove:
				if vv.clickPending && math.Hypot(float64(ev.X-vv.downX), float64(ev.Y-vv.downY)) > videoClickSlop {
					vv.moved = true
				}
				if !v.drag {
					return vv.clickPending
				}
				s := d.imageScale(d.curZoom())
				v.cx -= (ev.X - v.lastX) / s
				v.cy -= (ev.Y - v.lastY) / s
				v.lastX, v.lastY = ev.X, ev.Y
				d.clampImage()
				return true
			case ui.InputPointerUp:
				wasClick := vv.clickPending && !vv.moved
				wasDrag := v.drag
				vv.clickPending, vv.moved, v.drag = false, false, false
				if wasClick {
					vp.togglePlay(hasWin)
					return true
				}
				return wasDrag
			}
			return false
		})
		stage.Draw(func(p *ui.Painter, r ui.Rect) {
			vp.step(a, p)
			resized := r.W != v.vw || r.H != v.vh
			v.vw, v.vh, v.dpr = r.W, r.H, p.Scale()
			if resized && v.zoom != 0 {
				d.clampImage()
			}
			bw, bh := d.img.Size()
			s := d.imageScale(d.curZoom())
			cx, cy := float32(bw)/2, float32(bh)/2
			if v.zoom != 0 {
				cx, cy = v.cx, v.cy
			}
			dst := ui.Rect{X: r.X + r.W/2 - cx*s, Y: r.Y + r.H/2 - cy*s, W: float32(bw) * s, H: float32(bh) * s}
			p.Clip(r, 0, func() {
				p.ImageRegion(d.img, ui.Rect{}, dst, ui.ImageOptions{})
			})
		})
		if (!vp.wantPlay && vp.pos == 0) || vp.ended {
			stage.Children(func() {
				playBadge()
			})
		}

		// 底部播放控制条：紧贴视口下方，不遮挡视频内容。
		// TODO(mygo 1.0): .Background(colors(t).band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .BorderColor(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Style(style.Height(sz(36)), style.NoShrink(true), style.Padding(0, 12), style.Gap(8), style.Align(style.Center), style.Background(colors(t).band), style.BorderColor(colors(t).line), style.BorderWidth(hairline, 0, 0, 0)).Children(func() {
			playIcon, playLabel := iconPlay, L().ImagesPlay()
			if vp.wantPlay {
				playIcon, playLabel = iconPause, L().ImagesPause()
			}
			// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
			pressable(iconButtonSized(playIcon, playLabel, compactBox(), smallIcon())).OnClick(func() {
				vp.togglePlay(hasWin)
			})

			vp.shownSec = int(vp.pos / time.Second)
			timeText := formatVideoTime(vp.pos) + " / " + formatVideoTime(vp.info.Duration)
			ui.Text(timeText).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true))

			seekBar := ui.Box().Key("vid-seek").Style(style.Grow(1), style.Height(sz(24)), style.Cursor(style.CursorPointer)).Role(ui.RoleSlider).Label(L().VideoSeek())
			if bw := seekBar.Bounds().W; bw > 0 {
				vv.trackW = bw
			}
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			seekHovered := seekBar.Hovered()
			seekBar.HandleInput(func(ev ui.InputEvent) bool {
				w := vv.trackW
				switch ev.Kind {
				case ui.InputPointerDown:
					if ev.Button != 0 {
						return false
					}
					if !vv.scrubbing {
						vv.scrubbing = true
						vp.scrubCount++
					}
					vp.seekRatio(ev.X, w, hasWin)
					return true
				case ui.InputPointerMove:
					if !vv.scrubbing {
						return false
					}
					vp.seekRatio(ev.X, w, hasWin)
					return true
				case ui.InputPointerUp:
					if !vv.scrubbing {
						return false
					}
					vv.scrubbing = false
					if vp.scrubCount > 0 {
						vp.scrubCount--
					}
					vp.seekRatio(ev.X, w, hasWin)
					return true
				}
				return false
			})
			trackColor, accentColor := colors(t).fill, style.Palette.Accent
			seekBar.Draw(func(p *ui.Painter, r ui.Rect) {
				vv.trackW = r.W
				if r.W <= 0 {
					return
				}
				trackY := r.Y + (r.H-videoTrackH)/2
				p.Fill(ui.Rect{X: r.X, Y: trackY, W: r.W, H: videoTrackH}, trackColor, full(videoTrackH))
				frac := vp.progress()
				if fillW := r.W * frac; fillW > 0 {
					p.Fill(ui.Rect{X: r.X, Y: trackY, W: fillW, H: videoTrackH}, accentColor, full(videoTrackH))
				}
				if seekHovered || vv.scrubbing {
					cx := min(max(r.X+r.W*frac, r.X+videoThumbD/2), r.X+r.W-videoThumbD/2)
					p.Fill(ui.Rect{X: cx - videoThumbD/2, Y: r.Y + (r.H-videoThumbD)/2, W: videoThumbD, H: videoThumbD}, accentColor, full(videoThumbD))
				}
				// 进度条单独参与局部重绘，播放或拖动刷新帧时与画面同步推进。
				if vp.wantPlay || vp.seekPending > 0 {
					p.RepaintAfter(videoTick)
				}
			})

			sp := ui.Box().Key("vid-speed").Style(style.Height(sz(22)), style.MinWidth(38), style.Padding(0, 8), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
				Role(ui.RoleButton).Label(L().VideoSpeed()).Tooltip(L().VideoSpeed())
			spBg := style.Transparent
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if sp.Hovered() {
				spBg = style.Palette.SurfaceHover
			}
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
			sp.Background(sp.AnimateColor("bg", spBg, hover))
			sp.Children(func() {
				ui.Text(formatVideoSpeed(vp.speed)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			})
			menuButton(sp, func(m *popMenu) {
				for _, rate := range videoSpeeds {
					if m.Item(formatVideoSpeed(rate)).Checked(vp.speed == rate).Chosen() {
						vp.setSpeed(rate, hasWin)
					}
				}
			})

			if toggleIconButton("vid-loop", iconLoop, L().VideoLoop(), vp.loop) {
				vp.toggleLoop()
			}
			if vp.info.HasAudio {
				muteIcon, muteLabel := iconVolume, L().VideoMute()
				if vp.muted {
					muteIcon, muteLabel = iconMute, L().VideoUnmute()
				}
				if toggleIconButton("vid-mute", muteIcon, muteLabel, vp.muted) {
					vp.toggleMute(hasWin)
				}
			}
		})
	})
}
