package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"testing"
	"time"

	"posse/internal/androidmirror"
	"posse/internal/rpc"
)

func androidAgentFixture() (*app, *androidMirrorStream) {
	doc := &fileDoc{fileDocument: &fileDocument{path: androidMirrorPath}, android: true, androidWorkspace: "w1", androidTerminal: "t1"}
	a := &app{mainUpdate: func(fn func()) { fn() }, selected: "w1", cols: []colView{{active: docKey(doc)}},
		workspaces: []workspace{{ID: "w1", Terminals: []terminalInfo{{ID: "t1", Running: true}}}}}
	s := &androidMirrorStream{doc: doc, control: true, ready: true, agent: true, drawn: true, request: a.request(),
		inputs: newAndroidInputs(), shown: 4, displayedFrame: &androidPicture{image.NewRGBA(image.Rect(0, 0, 8, 12)), 4}}
	s.generation.Store(4)
	s.writerEpoch.Store(3)
	a.androidMirror = s
	return a, s
}

func TestAndroidAgentScreenshotGrant(t *testing.T) {
	a, _ := androidAgentFixture()
	capture, ok := a.ctlServer().Handler("android.agent")
	if !ok {
		t.Fatal("missing Android handler")
	}
	raw := json.RawMessage(`{"workspace":"w1","terminal":"t1","action":"screenshot"}`)
	response, err := capture(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var shot struct {
		Data          []byte
		MimeType      string
		Width, Height int
		Generation    uint64
	}
	if err := json.Unmarshal(b, &shot); err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(shot.Data))
	if err != nil || shot.MimeType != "image/jpeg" || shot.Width != 8 || shot.Height != 12 || shot.Generation != 4 || img.Bounds().Size() != image.Pt(8, 12) {
		t.Fatalf("screenshot %d×%d generation %d, JPEG error %v", shot.Width, shot.Height, shot.Generation, err)
	}
	for _, change := range []func(*app, *androidMirrorStream){
		func(a *app, _ *androidMirrorStream) { a.selected = "w2" },
		func(_ *app, s *androidMirrorStream) { s.doc.androidTerminal = "t2" },
		func(_ *app, s *androidMirrorStream) { s.agent = false },
		func(a *app, _ *androidMirrorStream) { a.cols[0].active = "t1" },
		func(a *app, _ *androidMirrorStream) { a.viewGeneration.Add(1) },
		func(_ *app, s *androidMirrorStream) { s.generation.Add(1) },
	} {
		a, s := androidAgentFixture()
		change(a, s)
		if resp, err := a.androidAgent(t.Context(), raw); err == nil || resp != nil {
			t.Fatal("inactive or stale grant returned a screenshot")
		}
	}
	a, s := androidAgentFixture()
	calls := 0
	a.mainUpdate = func(fn func()) {
		calls++
		if calls == 2 {
			s.setAgent(false)
		}
		fn()
	}
	if result, err := a.androidAgent(t.Context(), raw); err == nil || result != nil {
		t.Fatal("returned an image after the user revoked control during encoding")
	}
	// 窗口被遮挡期间未重绘，agent 截图应消费最新已解码帧，避免永远拿到旧画面。
	a, s = androidAgentFixture()
	s.generation.Store(5)
	s.latest.Store(&androidPicture{image: image.NewRGBA(image.Rect(0, 0, 10, 14)), generation: 5})
	if !a.androidKeepAliveWhenOccluded(s) {
		t.Fatal("agent-controlled visible mirror should stay alive while occluded")
	}
	resp, err := a.androidAgent(t.Context(), raw)
	if err != nil {
		t.Fatalf("occluded screenshot failed: %v", err)
	}
	b, _ = json.Marshal(resp)
	if err := json.Unmarshal(b, &shot); err != nil || shot.Width != 10 || shot.Height != 14 || shot.Generation != 5 {
		t.Fatalf("occluded screenshot returned stale frame: %+v (%v)", shot, err)
	}
}

func TestAndroidAgentRejectsInvalidInput(t *testing.T) {
	a, s := androidAgentFixture()
	for _, rest := range []string{
		`"action":"tap","width":8,"height":12,"generation":4,"y":4`,
		`"action":"tap","width":8,"height":12,"generation":4,"x":8,"y":0`,
		`"action":"tap","width":9,"height":12,"generation":4,"x":0,"y":0`,
		`"action":"tap","width":8,"height":12,"generation":3,"x":0,"y":0`,
		`"action":"swipe","width":8,"height":12,"generation":4,"x":0,"y":0,"endX":4,"endY":6,"durationMs":0`,
		`"action":"key","key":"unknown"`, `"action":"paste","text":""`,
	} {
		if _, err := a.androidAgent(t.Context(), []byte(`{"workspace":"w1","terminal":"t1",`+rest+`}`)); err == nil {
			t.Fatalf("accepted %s", rest)
		}
	}
	if _, ok := s.inputs.pop(); ok {
		t.Fatal("invalid input queued")
	}
}

func nextAgentInput(t *testing.T, s *androidMirrorStream) androidInput {
	t.Helper()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		if e, ok := s.inputs.pop(); ok {
			return e
		}
		select {
		case <-s.inputs.wake:
		case <-timer.C:
			t.Fatal("timed out waiting for Android input")
		}
	}
}

func TestAndroidAgentGestureReceiptAndCancellation(t *testing.T) {
	a, s := androidAgentFixture()
	call := func(ctx context.Context, params string) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := a.androidAgent(ctx, []byte(`{"workspace":"w1","terminal":"t1","width":8,"height":12,"generation":4,"x":0,"y":0,`+params+`}`))
			done <- err
		}()
		return done
	}
	tap := call(t.Context(), `"action":"tap"`)
	down := nextAgentInput(t, s)
	if down.touch != androidmirror.Down || down.agentEpoch != 3 || down.generation != 4 {
		t.Fatal("incorrect touch-down")
	}
	down.finish(nil)
	up := nextAgentInput(t, s)
	if up.touch != androidmirror.Up {
		t.Fatal("incorrect touch-up")
	}
	select {
	case <-tap:
		t.Fatal("accepted touch-up before its transport receipt")
	default:
	}
	up.finish(nil)
	if err := <-tap; err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	swipe := call(ctx, `"action":"swipe","endX":6,"endY":10,"durationMs":1500`)
	down = nextAgentInput(t, s)
	var busy *rpc.Error
	if err := <-call(ctx, `"action":"key","key":"home"`); !errors.As(err, &busy) || busy.Code != rpc.CodeConflict {
		t.Fatalf("competing writer: %v", err)
	}
	down.finish(nil)
	if e := nextAgentInput(t, s); e.touch != androidmirror.Move {
		t.Fatal("swipe skipped movement")
	}
	stop()
	if err := <-swipe; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled swipe: %v", err)
	}
	for {
		e := nextAgentInput(t, s)
		if e.touch == androidmirror.Cancel && e.agentContext == nil && e.agentEpoch == 3 {
			break
		}
		if e.touch != androidmirror.Move {
			t.Fatalf("unexpected touch after cancellation %v", e.touch)
		}
	}
}
