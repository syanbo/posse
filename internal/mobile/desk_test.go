package mobile

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"posse/internal/term"
)

func TestDeskSubscribe(t *testing.T) {
	reqs := make(chan DeskRequest, 2)
	h := &fakeHost{terms: map[string]*term.Terminal{}}
	busy := false
	punched := make(chan string, 1)
	switched := make(chan uint32, 1)
	windowed := make(chan uint32, 1)
	pinned := make(chan uint32, 4)
	resolutions := make(chan uint32, 8)
	h.desk = func(ctx context.Context, req DeskRequest, notify func(DeskEvent)) (DeskReady, error) {
		if busy {
			return DeskReady{}, DeskError("busy", "someone else")
		}
		reqs <- req
		go func() {
			// 屏列表可能比 ready 先到，手机要照收
			notify(DeskEvent{Type: "displays", Current: 1, Displays: []map[string]any{{"id": 1, "main": true}, {"id": 2}}})
			<-ctx.Done()
			notify(DeskEvent{Type: "end", Reason: "unsubscribed"})
		}()
		return DeskReady{Port: 4321, Codec: "hevc", Relay: "203.0.113.1:443", RelayToken: make([]byte, 16),
			Punch: func(ctx context.Context, phone string) (string, error) {
				punched <- phone
				return "198.51.100.2:5000", nil
			},
			Display: func(id uint32) error {
				switched <- id
				return nil
			},
			Window: func(id uint32) error {
				windowed <- id
				return nil
			},
			Resolution: func(_ context.Context, resolution uint32) error {
				if resolution == 1440 {
					return DeskError("unavailable", "could not change desktop resolution")
				}
				resolutions <- resolution
				return nil
			},
			FPS: func(fps uint32) error {
				pinned <- fps
				return nil
			},
			Windows: func(ctx context.Context) (json.RawMessage, error) {
				return json.RawMessage(`{"windows":[{"id":77,"app":"Safari","title":"Posse"}]}`), nil
			}}, nil
	}
	srv, p := newHostPhone(t, h)
	sub := map[string]any{"width": 2556, "height": 1179, "codecs": []string{"hevc", "h264"}}
	if m := p.next(p.call("desk.subscribe", sub)); m["ok"] != false {
		t.Fatalf("subscribed without posse.desk.v1: %v", m)
	}
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.desk.v1"},
	})))

	// 没在看桌面时不能打洞
	if m := p.next(p.call("desk.punch", map[string]any{"addr": "192.0.2.7:1234"})); m["ok"] != false {
		t.Fatalf("punched without watching: %v", m)
	}

	if m := p.next(p.call("desk.display", map[string]any{"id": 2})); m["ok"] != false {
		t.Fatalf("switched without watching: %v", m)
	}
	if m := p.next(p.call("desk.windows", map[string]any{})); m["ok"] != false {
		t.Fatalf("listed windows without watching: %v", m)
	}
	if m := p.next(p.call("desk.fps", map[string]any{"fps": 30})); m["ok"] != false {
		t.Fatalf("chose a frame rate without watching: %v", m)
	}

	sub["display"] = 2
	sub["fps"] = 30
	sub["resolution"] = 1440
	id := p.call("desk.subscribe", sub)
	ready := result(t, p.next(id))
	if ready["type"] != "ready" || ready["port"] != float64(4321) || ready["codec"] != "hevc" {
		t.Fatalf("ready %v", ready)
	}
	if ready["password"] != true {
		t.Fatalf("ready without password capability: %v", ready)
	}
	if ready["fps"] != true {
		t.Fatalf("ready without fps capability: %v", ready)
	}
	req := <-reqs
	nonce, _ := base64.StdEncoding.DecodeString(ready["nonceB64"].(string))
	if string(nonce) != string(req.Nonce) || len(nonce) != 16 {
		t.Fatalf("nonce %x vs %x", nonce, req.Nonce)
	}
	// 主机发出的会话密钥在前：手机的收密钥就是主机的发密钥
	c := onlyConn(t, srv)
	if len(req.Secret) != 64 || string(req.Secret[:32]) != string(c.sess.sendKey[:]) || string(req.Secret[32:]) != string(c.sess.recvKey[:]) {
		t.Fatal("secret is not sendKey||recvKey")
	}
	if req.Resolution != 1440 || ready["resolution"] != true {
		t.Fatalf("resolution request/ready: %+v %v", req, ready)
	}
	if req.LongEdge != 2556 || req.Display != 2 || req.FPS != 30 {
		t.Fatalf("long edge %d, display %d, fps %d", req.LongEdge, req.Display, req.FPS)
	}
	// 订阅流里有屏列表
	for {
		m, ok := p.nextWithin(id, 5*time.Second)
		if !ok {
			t.Fatal("no displays event")
		}
		if r := result(t, m); r["type"] == "displays" {
			if r["current"] != float64(1) || len(r["displays"].([]any)) != 2 {
				t.Fatalf("displays %v", r)
			}
			break
		}
	}
	result(t, p.next(p.call("desk.display", map[string]any{"id": 2})))
	if got := <-switched; got != 2 {
		t.Fatalf("switched to %d", got)
	}
	ws := result(t, p.next(p.call("desk.windows", map[string]any{})))
	if list, _ := ws["windows"].([]any); len(list) != 1 || list[0].(map[string]any)["app"] != "Safari" {
		t.Fatalf("windows %v", ws)
	}
	if m := p.next(p.call("desk.window", map[string]any{})); m["ok"] != false {
		t.Fatalf("window without id: %v", m)
	}
	result(t, p.next(p.call("desk.window", map[string]any{"id": 77})))
	if got := <-windowed; got != 77 {
		t.Fatalf("window %d", got)
	}
	// desk.fps：只认 60、30、15，缺省和别的值都是回到自动
	for _, c := range []struct {
		params any
		want   uint32
	}{
		{map[string]any{"fps": 15}, 15},
		{map[string]any{"fps": 60}, 60},
		{map[string]any{"fps": 45}, 0},
		{map[string]any{"fps": "30"}, 0},
		{map[string]any{}, 0},
	} {
		r := result(t, p.next(p.call("desk.fps", c.params)))
		if r["fps"] != float64(c.want) {
			t.Fatalf("desk.fps %v replied %v", c.params, r)
		}
		if got := <-pinned; got != c.want {
			t.Fatalf("desk.fps %v set %d", c.params, got)
		}
	}
	if m := p.next(p.call("desk.fps", []int{30})); m["ok"] != false {
		t.Fatalf("desk.fps with an array: %v", m)
	}
	// desk.resolution：只认 720、1080、1440，缺省和别的值都是回到自动
	for _, c := range []struct {
		params any
		want   uint32
	}{
		{map[string]any{"resolution": 720}, 720},
		{map[string]any{"resolution": 1080}, 1080},
		{map[string]any{"resolution": 45}, 0},
		{map[string]any{"resolution": "30"}, 0},
		{map[string]any{}, 0},
	} {
		r := result(t, p.next(p.call("desk.resolution", c.params)))
		if r["resolution"] != float64(c.want) {
			t.Fatalf("desk.resolution %v replied %v", c.params, r)
		}
		if got := <-resolutions; got != c.want {
			t.Fatalf("desk.resolution %v set %d", c.params, got)
		}
	}
	if m := p.next(p.call("desk.resolution", []int{30})); m["ok"] != false {
		t.Fatalf("desk.resolution with an array: %v", m)
	}
	for _, params := range []any{true, "720"} {
		if m := p.next(p.call("desk.resolution", params)); m["ok"] != false {
			t.Fatalf("accepted malformed resolution params %v: %v", params, m)
		}
	}
	if m := p.next(p.call("desk.resolution", map[string]any{"resolution": 1440})); m["ok"] != false {
		t.Fatalf("hidden resolution failure: %v", m)
	} else if e, _ := m["error"].(map[string]any); e["message"] != "清晰度切换失败，请重试" {
		t.Fatalf("unfriendly failure: %v", e)
	}
	if ready["relay"] != "203.0.113.1:443" {
		t.Fatalf("relay %v", ready["relay"])
	}
	if r := result(t, p.next(p.call("desk.punch", map[string]any{"addr": "192.0.2.7:1234"}))); r["addr"] != "198.51.100.2:5000" {
		t.Fatalf("punch %v", r)
	}
	if got := <-punched; got != "192.0.2.7:1234" {
		t.Fatalf("phone address %q", got)
	}

	result(t, p.next(p.call("desk.unsubscribe", map[string]any{})))
	end, ok := p.nextWithin(id, 5*time.Second)
	if !ok {
		t.Fatal("no end after unsubscribe")
	}
	if r := result(t, end); r["type"] != "end" || r["reason"] != "unsubscribed" {
		t.Fatalf("end %v", r)
	}

	busy = true
	m := p.next(p.call("desk.subscribe", sub))
	if e, _ := m["error"].(map[string]any); m["ok"] != false || e["code"] != "busy" {
		t.Fatalf("busy %v", m)
	}
}

// subscribe 的 fps 不按数字解：缺省、认不出的值、不是数字都当自动，不让订阅失败
func TestDeskFPSParam(t *testing.T) {
	for raw, want := range map[string]uint32{"": 0, "null": 0, "60": 60, "30": 30, "15": 15, "30.0": 30, "10": 0, "29.5": 0, `"30"`: 0, "true": 0, "-15": 0} {
		if got := deskFPS(json.RawMessage(raw)); got != want {
			t.Errorf("deskFPS(%s) = %d, want %d", raw, got, want)
		}
	}
}

func TestDeskResolutionParam(t *testing.T) {
	for raw, want := range map[string]uint32{"": 0, "null": 0, "0": 0, "720": 720, "1080": 1080, "1440": 1440, "1080.0": 1080, "1080.5": 0, "2160": 0, `"720"`: 0, "true": 0, "-720": 0} {
		if got := deskResolution(json.RawMessage(raw)); got != want {
			t.Errorf("deskResolution(%s)=%d, want %d", raw, got, want)
		}
	}
}

func TestDeskShieldRPC(t *testing.T) {
	h := &fakeHost{terms: map[string]*term.Terminal{}}
	shielded := true
	inFlight := make(chan struct{})
	release := make(chan struct{})
	var blockOnce bool
	h.desk = func(ctx context.Context, req DeskRequest, notify func(DeskEvent)) (DeskReady, error) {
		return DeskReady{
			Port:     4321,
			Codec:    "hevc",
			Shielded: shielded,
			Shield: func(ctx context.Context, on bool) (bool, error) {
				if blockOnce {
					blockOnce = false
					close(inFlight)
					select {
					case <-release:
					case <-ctx.Done():
						return shielded, ctx.Err()
					}
				}
				shielded = on
				return shielded, nil
			},
		}, nil
	}
	_, p := newHostPhone(t, h)
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.desk.v1"},
	})))

	// 未订阅看桌面时不能切屏幕保护
	if m := p.next(p.call("desk.shield", map[string]any{"on": true})); m["ok"] != false {
		t.Fatalf("desk.shield without watching: %v", m)
	}

	subID := p.call("desk.subscribe", map[string]any{"width": 1280, "height": 720, "codecs": []string{"hevc"}})
	ready := result(t, p.next(subID))
	if ready["shield"] != true || ready["shielded"] != true {
		t.Fatalf("ready shield fields = (%v, %v), want (true, true)", ready["shield"], ready["shielded"])
	}

	// 参数非法应拒绝
	for _, bad := range []any{map[string]any{}, map[string]any{"on": "true"}, []int{1}} {
		if m := p.next(p.call("desk.shield", bad)); m["ok"] != false {
			t.Fatalf("accepted malformed desk.shield params %v: %v", bad, m)
		}
	}

	// 正常关/开切换
	if r := result(t, p.next(p.call("desk.shield", map[string]any{"on": false}))); r["shielded"] != false {
		t.Fatalf("desk.shield off = %v", r)
	}
	if r := result(t, p.next(p.call("desk.shield", map[string]any{"on": true}))); r["shielded"] != true {
		t.Fatalf("desk.shield on = %v", r)
	}

	// 并发切换应返回 busy，不阻塞首个请求
	blockOnce = true
	firstID := p.call("desk.shield", map[string]any{"on": false})
	<-inFlight
	second := p.next(p.call("desk.shield", map[string]any{"on": true}))
	if second["ok"] != false {
		t.Fatalf("concurrent desk.shield should fail with busy: %v", second)
	}
	if e, _ := second["error"].(map[string]any); e["code"] != "busy" {
		t.Fatalf("concurrent desk.shield error = %v, want busy", e)
	}
	close(release)
	if r := result(t, p.next(firstID)); r["shielded"] != false {
		t.Fatalf("first desk.shield after release = %v", r)
	}
}

func TestDeskVirtualDisplayAndMoveActiveWindowRPC(t *testing.T) {
	h := &fakeHost{terms: map[string]*term.Terminal{}}
	gotSpec := make(chan DeskVirtualDisplaySpec, 4)
	moved := make(chan uint32, 4)
	pinned := make(chan uint32, 4)
	h.desk = func(ctx context.Context, req DeskRequest, notify func(DeskEvent)) (DeskReady, error) {
		return DeskReady{
			Port:  55000,
			Codec: "hevc",
			FPS:   func(v uint32) error { pinned <- v; return nil },
			VirtualDisplay: func(spec DeskVirtualDisplaySpec) error {
				gotSpec <- spec
				return nil
			},
			MoveActiveWindow: func(windowID uint32) error {
				moved <- windowID
				return nil
			},
		}, nil
	}
	_, p := newHostPhone(t, h)
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.desk.v1"},
	})))

	if m := p.next(p.call("desk.virtualDisplay", map[string]any{"width": 480, "height": 1040})); m["ok"] != false {
		t.Fatalf("desk.virtualDisplay without watching: %v", m)
	}
	if m := p.next(p.call("desk.moveActiveWindow", map[string]any{})); m["ok"] != false {
		t.Fatalf("desk.moveActiveWindow without watching: %v", m)
	}

	subID := p.call("desk.subscribe", map[string]any{"width": 1170, "height": 2532, "codecs": []string{"hevc"}})
	ready := result(t, p.next(subID))
	if ready["virtualDisplay"] != true || ready["moveActiveWindow"] != true || ready["fps120"] != true {
		t.Fatalf("ready caps = (%v, %v, %v), want all true", ready["virtualDisplay"], ready["moveActiveWindow"], ready["fps120"])
	}

	// 单边为 0 或负数拒绝
	for _, bad := range []any{
		map[string]any{"width": 480, "height": 0},
		map[string]any{"width": -10, "height": 500},
		[]int{1, 2},
	} {
		if m := p.next(p.call("desk.virtualDisplay", bad)); m["ok"] != false {
			t.Fatalf("accepted malformed desk.virtualDisplay %v: %v", bad, m)
		}
	}

	// 创建 120Hz 手机比例虚拟屏
	r := result(t, p.next(p.call("desk.virtualDisplay", map[string]any{
		"width": 480, "height": 1040, "hiDPI": true, "refreshRate": 120, "primary": true,
	})))
	if r["width"] != float64(480) || r["height"] != float64(1040) || r["primary"] != true {
		t.Fatalf("desk.virtualDisplay reply = %v", r)
	}
	spec := <-gotSpec
	if spec.Width != 480 || spec.Height != 1040 || !spec.HiDPI || spec.RefreshRate != 120 || !spec.Primary {
		t.Fatalf("received spec = %+v", spec)
	}

	// 销毁虚拟屏（0x0）
	result(t, p.next(p.call("desk.virtualDisplay", map[string]any{"width": 0, "height": 0})))
	if s := <-gotSpec; s.Width != 0 || s.Height != 0 {
		t.Fatalf("destroy spec = %+v", s)
	}

	// 移入活跃窗口（未指定 id -> 0）以及指定窗口 ID
	if r := result(t, p.next(p.call("desk.moveActiveWindow", map[string]any{}))); r["moved"] != true {
		t.Fatalf("desk.moveActiveWindow reply = %v", r)
	}
	if got := <-moved; got != 0 {
		t.Fatalf("desk.moveActiveWindow({}) windowID = %d, want 0", got)
	}
	if r := result(t, p.next(p.call("desk.moveActiveWindow", map[string]any{"id": 4242}))); r["moved"] != true || r["id"] != float64(4242) {
		t.Fatalf("desk.moveActiveWindow(4242) reply = %v", r)
	}
	if got := <-moved; got != 4242 {
		t.Fatalf("desk.moveActiveWindow(4242) windowID = %d, want 4242", got)
	}

	// desk.fps 支持 120 与小窗省电 5
	for _, want := range []uint32{120, 5} {
		fr := result(t, p.next(p.call("desk.fps", map[string]any{"fps": want})))
		if fr["fps"] != float64(want) || <-pinned != want {
			t.Fatalf("desk.fps(%d) failed: %v", want, fr)
		}
	}
}

type fakeDeskResumeHost struct {
	*fakeHost
	resumeFn func(ctx context.Context, req DeskResumeRequest, notify func(DeskEvent)) (DeskReady, error)
	revokeFn func(deviceIDs []string)
}

func (h *fakeDeskResumeHost) DeskResume(ctx context.Context, req DeskResumeRequest, notify func(DeskEvent)) (DeskReady, error) {
	if h.resumeFn == nil {
		return DeskReady{}, DeskError("session_ended", "desktop session ended")
	}
	return h.resumeFn(ctx, req, notify)
}

func (h *fakeDeskResumeHost) DeskRevoke(deviceIDs []string) {
	if h.revokeFn != nil {
		h.revokeFn(deviceIDs)
	}
}

func TestDeskPauseResumeAndRevokeRPC(t *testing.T) {
	base := &fakeHost{terms: map[string]*term.Terminal{}}
	pauseCh := make(chan bool, 4)
	unsubCh := make(chan struct{}, 2)
	resumeReqs := make(chan DeskResumeRequest, 2)
	revokedCh := make(chan []string, 2)

	base.desk = func(ctx context.Context, req DeskRequest, notify func(DeskEvent)) (DeskReady, error) {
		if req.DeviceID == "" {
			t.Errorf("expected authenticated DeviceID on DeskRequest")
		}
		return DeskReady{
			Port:           45001,
			Codec:          "hevc",
			ResumeToken:    "tok-1",
			PauseGraceSec:  60,
			DetachGraceSec: 20,
			Pause: func(paused bool) (bool, int, error) {
				pauseCh <- paused
				return paused, 60, nil
			},
			Unsubscribe: func() {
				unsubCh <- struct{}{}
				notify(DeskEvent{Type: "end", Reason: "unsubscribed"})
			},
		}, nil
	}
	h := &fakeDeskResumeHost{
		fakeHost: base,
		resumeFn: func(ctx context.Context, req DeskResumeRequest, notify func(DeskEvent)) (DeskReady, error) {
			resumeReqs <- req
			if req.Token != "tok-1" {
				return DeskReady{}, DeskError("session_ended", "desktop session ended")
			}
			// 续接 ready 之前先推状态快照，客户端必须按 ready -> state 顺序收到
			notify(DeskEvent{Type: "state", State: "locked"})
			return DeskReady{
				Port:           45001,
				Codec:          "hevc",
				ResumeToken:    "tok-2",
				PauseGraceSec:  60,
				DetachGraceSec: 20,
				Resumed:        true,
				Pause: func(paused bool) (bool, int, error) {
					pauseCh <- paused
					return paused, 60, nil
				},
			}, nil
		},
		revokeFn: func(deviceIDs []string) {
			revokedCh <- append([]string(nil), deviceIDs...)
		},
	}

	srv, p := newHostPhone(t, h)
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.desk.v1"},
	})))

	// 未订阅时 desk.pause 返回 unavailable；缺参数返回 bad_params
	if m := p.next(p.call("desk.pause", map[string]any{})); m["ok"] != false {
		t.Fatalf("desk.pause missing paused: %v", m)
	}
	if m := p.next(p.call("desk.pause", map[string]any{"paused": true})); m["ok"] != false {
		t.Fatalf("desk.pause without watching: %v", m)
	}

	// 1) desk.subscribe 下发 pause 与 resume 元数据
	subID := p.call("desk.subscribe", map[string]any{"width": 1170, "height": 2532, "codecs": []string{"hevc"}})
	ready := result(t, p.next(subID))
	if ready["pause"] != true {
		t.Fatalf("ready missing pause=true: %v", ready)
	}
	resMeta, _ := ready["resume"].(map[string]any)
	if resMeta["token"] != "tok-1" || resMeta["graceSec"] != float64(60) || resMeta["detachGraceSec"] != float64(20) {
		t.Fatalf("ready resume meta = %v", resMeta)
	}

	// 2) desk.pause(true/false)
	pr := result(t, p.next(p.call("desk.pause", map[string]any{"paused": true})))
	if pr["paused"] != true || pr["graceSec"] != float64(60) || !<-pauseCh {
		t.Fatalf("desk.pause(true) = %v", pr)
	}
	pr = result(t, p.next(p.call("desk.pause", map[string]any{"paused": false})))
	if pr["paused"] != false || <-pauseCh {
		t.Fatalf("desk.pause(false) = %v", pr)
	}

	// 3) desk.resume 空 token 或错 token 返回 session_ended
	for _, params := range []any{map[string]any{}, map[string]any{"token": "wrong"}} {
		m := p.next(p.call("desk.resume", params))
		if m["ok"] != false {
			t.Fatalf("desk.resume(%v) should fail: %v", params, m)
		}
		if e, _ := m["error"].(map[string]any); e["code"] != "session_ended" {
			t.Fatalf("desk.resume(%v) error = %v, want session_ended", params, e)
		}
	}
	<-resumeReqs

	// 4) desk.resume 携带有效 token 返回 resumed=true、新 token 并补发缓冲状态
	resID := p.call("desk.resume", map[string]any{"token": "tok-1", "codecs": []string{"hevc"}})
	resReady := result(t, p.next(resID))
	if resReady["type"] != "ready" || resReady["resumed"] != true {
		t.Fatalf("desk.resume ready = %v", resReady)
	}
	if rm, _ := resReady["resume"].(map[string]any); rm["token"] != "tok-2" {
		t.Fatalf("desk.resume rotated token = %v", rm)
	}
	req := <-resumeReqs
	if req.DeviceID == "" || len(req.Secret) != 64 || len(req.Nonce) != 16 {
		t.Fatalf("invalid DeskResumeRequest: %+v", req)
	}
	stEv, ok := p.nextWithin(resID, 2*time.Second)
	if !ok {
		t.Fatal("missing replayed state event after desk.resume ready")
	}
	if r := result(t, stEv); r["type"] != "state" || r["state"] != "locked" {
		t.Fatalf("replayed state = %v", r)
	}

	// 5) 重新订阅后 desk.unsubscribe 必须先触发 ready.Unsubscribe()
	subID2 := p.call("desk.subscribe", map[string]any{"width": 1170, "height": 2532, "codecs": []string{"hevc"}})
	result(t, p.next(subID2))
	result(t, p.next(p.call("desk.unsubscribe", map[string]any{})))
	select {
	case <-unsubCh:
	case <-time.After(2 * time.Second):
		t.Fatal("desk.unsubscribe did not call ready.Unsubscribe")
	}

	// 6) 移除设备必须同步调用 DeskRevoke
	devs := srv.Devices()
	if len(devs) == 0 {
		t.Fatal("expected at least one paired device")
	}
	if ok, err := srv.RemoveDevice(devs[0].ID); err != nil || !ok {
		t.Fatalf("RemoveDevice = (%v, %v)", ok, err)
	}
	select {
	case ids := <-revokedCh:
		if len(ids) != 1 || ids[0] != devs[0].ID {
			t.Fatalf("DeskRevoke ids = %v, want [%s]", ids, devs[0].ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RemoveDevice did not invoke DeskRevoke")
	}
}
