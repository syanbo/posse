package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"

	"posse/internal/androidmirror"
	"posse/internal/rpc"
)

type androidAgentRequest struct {
	Workspace  string `json:"workspace"`
	Terminal   string `json:"terminal"`
	Action     string `json:"action"`
	X          *int   `json:"x"`
	Y          *int   `json:"y"`
	EndX       *int   `json:"endX"`
	EndY       *int   `json:"endY"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Generation uint64 `json:"generation"`
	DurationMs *int   `json:"durationMs"`
	Key        string `json:"key"`
	Text       string `json:"text"`
}

type androidAgentGrant struct {
	stream     *androidMirrorStream
	epoch      uint64
	generation uint64
}

var androidAgentKeys = map[string]int{
	"back": 4, "home": 3, "recent": 187, "enter": 66,
	"dpadUp": 19, "dpadDown": 20, "dpadLeft": 21, "dpadRight": 22, "wake": 224,
}

func (p *androidAgentRequest) validate() error {
	if p.Workspace == "" || p.Terminal == "" {
		return rpc.Errorf(rpc.CodeBadRequest, "Android control requires a workspace and terminal")
	}
	inside := func(x, y *int) bool {
		return x != nil && y != nil && *x >= 0 && *y >= 0 && *x < p.Width && *y < p.Height
	}
	switch p.Action {
	case "screenshot":
	case "tap", "swipe":
		if p.Generation == 0 || !inside(p.X, p.Y) || p.Action == "swipe" && !inside(p.EndX, p.EndY) {
			return rpc.Errorf(rpc.CodeBadRequest, "provide the screenshot generation, size and valid Android screen coordinates")
		}
		if p.Action == "swipe" && p.DurationMs != nil && (*p.DurationMs < 50 || *p.DurationMs > 3000) {
			return rpc.Errorf(rpc.CodeBadRequest, "Android swipe duration must be 50 to 3000 ms")
		}
	case "key":
		if _, ok := androidAgentKeys[p.Key]; !ok {
			return rpc.Errorf(rpc.CodeBadRequest, "unknown Android key %q", p.Key)
		}
	case "paste":
		if p.Text == "" || len(p.Text) > 32768 || !utf8.ValidString(p.Text) {
			return rpc.Errorf(rpc.CodeBadRequest, "provide up to 32768 bytes of nonempty UTF-8 text")
		}
	default:
		return rpc.Errorf(rpc.CodeBadRequest, "unknown Android action %q", p.Action)
	}
	return nil
}

// 窗口线程同时核对当前可见的分栏、终端及控制权，避免检查与入队之间切换到另一台手机。
func (a *app) withAndroidAgentGrant(ctx context.Context, p androidAgentRequest, prior *androidAgentGrant, use func(androidAgentGrant, *androidPicture)) error {
	var denied error
	err := a.onMain(ctx, func() {
		s := a.androidMirror
		w, terminal := a.findTerminal(p.Terminal)
		local := a.selected == p.Workspace && !a.remoteHost() && (a.win == nil || a.windowShown() && !mygo.App.IsHidden())
		boundTerminal := terminal != nil && terminal.Running && w.ID == p.Workspace
		if s == nil || s.doc == nil || !s.drawn || !s.agent || !s.control ||
			!local || !boundTerminal || s.doc.androidTerminal != p.Terminal || s.doc.androidWorkspace != p.Workspace || !s.request.canWrite() ||
			!slices.ContainsFunc(a.cols, func(c colView) bool { return c.active == docKey(s.doc) }) {
			denied = rpc.Errorf(rpc.CodeReadOnly, "open the local Android panel and grant control to this terminal")
			return
		}
		if p.Action == "screenshot" && prior == nil {
			s.takeLatestFrame()
		}
		frame := s.displayedFrame
		g := androidAgentGrant{s, s.writerEpoch.Load(), s.shown}
		if !s.ready || s.err != nil || frame == nil || frame.image == nil || g.generation == 0 ||
			frame.generation != g.generation || s.generation.Load() != g.generation ||
			prior != nil && *prior != g || p.Generation != 0 && p.Generation != g.generation {
			denied = rpc.Errorf(rpc.CodeConflict, "Android screen or control changed; take a new screenshot")
			return
		}
		if (p.Action == "tap" || p.Action == "swipe") && image.Pt(p.Width, p.Height) != frame.image.Bounds().Size() {
			denied = rpc.Errorf(rpc.CodeConflict, "Android screen size changed; take a new screenshot")
			return
		}
		if use != nil {
			use(g, frame)
		}
	})
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return denied
}

func (a *app) androidAgent(ctx context.Context, raw json.RawMessage) (result any, err error) {
	var p androidAgentRequest
	if !utf8.Valid(raw) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "Android request must use UTF-8")
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer func() {
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			err = rpc.Errorf(rpc.CodeTimeout, "Android request timed out; check the device before repeating an action")
		}
	}()
	var grant androidAgentGrant
	var frame *androidPicture
	if err := a.withAndroidAgentGrant(ctx, p, nil, func(g androidAgentGrant, f *androidPicture) { grant, frame = g, f }); err != nil {
		return nil, err
	}
	if p.Action == "screenshot" {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, frame.image, &jpeg.Options{Quality: 85}); err != nil {
			return nil, err
		}
		if err := a.withAndroidAgentGrant(ctx, p, &grant, nil); err != nil {
			return nil, err
		}
		return struct {
			Data       []byte `json:"data"`
			MimeType   string `json:"mimeType"`
			Width      int    `json:"width"`
			Height     int    `json:"height"`
			Generation uint64 `json:"generation"`
		}{buf.Bytes(), "image/jpeg", frame.image.Bounds().Dx(), frame.image.Bounds().Dy(), grant.generation}, nil
	}
	if !grant.stream.agentAction.TryLock() {
		return nil, rpc.Errorf(rpc.CodeConflict, "another Android action is in progress")
	}
	defer grant.stream.agentAction.Unlock()
	var step androidInput
	switch p.Action {
	case "key":
		step = androidInput{kind: androidKey, key: androidAgentKeys[p.Key]}
	case "paste":
		step = androidInput{kind: androidPaste, text: p.Text}
	default:
		step = androidInput{kind: androidTouch, touch: androidmirror.Down, point: image.Pt(*p.X, *p.Y), size: image.Pt(p.Width, p.Height)}
		if p.Action == "tap" {
			grant.stream.setAgentCursorTap(image.Pt(*p.X, *p.Y), image.Pt(p.Width, p.Height), grant.generation)
		} else if p.Action == "swipe" {
			dur := 300 * time.Millisecond
			if p.DurationMs != nil {
				dur = time.Duration(*p.DurationMs) * time.Millisecond
			}
			grant.stream.setAgentCursorSwipe(image.Pt(*p.X, *p.Y), image.Pt(*p.EndX, *p.EndY), image.Pt(p.Width, p.Height), grant.generation, dur)
		}
	}
	step.agentEpoch, step.generation, step.agentContext = grant.epoch, grant.generation, ctx
	if err := a.performAndroidAction(ctx, p, grant, step); err != nil {
		return nil, err
	}
	if err := a.withAndroidAgentGrant(ctx, p, &grant, nil); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

func (a *app) performAndroidAction(ctx context.Context, p androidAgentRequest, g androidAgentGrant, e androidInput) (err error) {
	send := func(input androidInput, wait bool) error {
		if wait {
			input.receipt = make(chan error, 1)
		}
		if err := a.withAndroidAgentGrant(ctx, p, &g, func(_ androidAgentGrant, _ *androidPicture) { g.stream.inputs.add(input) }); err != nil || !wait {
			return err
		}
		select {
		case err := <-input.receipt:
			if errors.Is(err, context.Canceled) && ctx.Err() == nil {
				return rpc.Errorf(rpc.CodeConflict, "Android screen or control changed; take a new screenshot")
			}
			return err
		case <-g.stream.done:
			return context.Canceled
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if e.kind != androidTouch {
		return send(e, true)
	}
	defer func() {
		if err != nil {
			// 已断开的调用仍需松手。旧代次会由写协程丢弃，收回设备时另有独立的手势复位。
			e.touch, e.agentContext = androidmirror.Cancel, nil
			cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = a.onMain(cleanup, func() { g.stream.inputs.add(e) })
		}
	}()
	if err = send(e, true); err != nil {
		return err
	}
	if p.Action == "swipe" {
		start, end := e.point, image.Pt(*p.EndX, *p.EndY)
		duration := 300 * time.Millisecond
		if p.DurationMs != nil {
			duration = time.Duration(*p.DurationMs) * time.Millisecond
		}
		began := time.Now()
		tick := time.NewTicker(16 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-g.stream.done:
				return context.Canceled
			case <-tick.C:
			}
			elapsed := time.Since(began)
			if elapsed >= duration {
				break
			}
			f := float64(elapsed) / float64(duration)
			e.touch = androidmirror.Move
			e.point = start.Add(image.Pt(int(float64(end.X-start.X)*f), int(float64(end.Y-start.Y)*f)))
			if err := send(e, false); err != nil {
				return err
			}
		}
		e.point = end
	}
	e.touch = androidmirror.Up
	return send(e, true)
}
