package mobile

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/deskrelay"
	"posse/internal/term"
)

type relayPusher struct {
	result atomic.Uint32
	got    chan deskrelay.Push
}

func (r *relayPusher) Send(p deskrelay.Push) byte {
	result := byte(r.result.Load())
	r.got <- p
	return result
}

func openPush(t *testing.T, key, sealed []byte) pushBody {
	t.Helper()
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, sealed[:12], sealed[12:], nil)
	if err != nil {
		t.Fatal(err)
	}
	var b pushBody
	if err := json.Unmarshal(plain, &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPushNotify(t *testing.T) {
	tm, err := term.Start(term.Options{ID: "t_1", Dir: t.TempDir(), Command: []string{"/bin/sh"}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	host := &fakeHost{terms: map[string]*term.Terminal{"t_1": tm}, order: []string{"t_1"}}
	srv, err := New(t.TempDir(), host, -1)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	defer srv.Close()

	// 本机起一个中转，推送交给假的 APNs
	rc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	relay := deskrelay.NewServer(rc)
	pusher := &relayPusher{got: make(chan deskrelay.Push, 4)}
	pusher.result.Store(uint32(deskrelay.PushOK))
	relay.SetPusher(pusher)
	go relay.Serve()
	srv.SetQUIC(QUICOptions{Relay: func() deskrelay.Config { return deskrelay.Config{Relay: rc.LocalAddr().String()} }})

	info, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	p := dialPhone(t, srv, info)
	defer p.ws.CloseNow()
	// 没报安装 ID 的连接注册不了
	key := make([]byte, 32)
	rand.Read(key)
	tok := make([]byte, 32)
	rand.Read(tok)
	reg := map[string]any{"token": hex.EncodeToString(tok), "key": base64.StdEncoding.EncodeToString(key), "waiting": true, "done": false}
	if m := p.next(p.call("posse.push.register", reg)); m["ok"] == true {
		t.Fatal("registered without a phone ID")
	}
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.push.v1"},
		"phone": map[string]any{"id": "install-1", "name": "iPhone"},
	})))
	if r := result(t, p.next(p.call("posse.push.register", reg))); r["relay"] != true {
		t.Fatalf("register result %v", r)
	}

	// App 开着时不推
	srv.Notify("t_1", PushWaiting)
	select {
	case got := <-pusher.got:
		t.Fatalf("pushed while the phone is in front: %+v", got)
	case <-time.After(300 * time.Millisecond):
	}
	result(t, p.next(p.call("posse.push.presence", map[string]any{"foreground": false})))
	srv.Notify("t_1", PushWaiting)
	var got deskrelay.Push
	select {
	case got = <-pusher.got:
	case <-time.After(3 * time.Second):
		t.Fatal("no push reached the relay")
	}
	if hex.EncodeToString(got.Token) != hex.EncodeToString(tok) || got.Badge != 1 {
		t.Fatalf("push %+v", got)
	}
	body := openPush(t, key, got.Cipher)
	if body.Kind != PushWaiting || body.Agent != "claude" || body.Project != "demo" || body.Terminal != "t_1" ||
		body.Worktree != "p1::w1" || body.Computer != b64(srv.pair.pub) {
		t.Fatalf("body %+v", body)
	}
	// 关了完成这一类
	srv.Notify("t_1", PushDone)
	select {
	case got := <-pusher.got:
		t.Fatalf("pushed a disabled kind: %+v", got)
	case <-time.After(300 * time.Millisecond):
	}

	// 新开关独立于类型选择，探测本身不能送到 APNs。
	for _, tc := range []struct {
		name                         string
		alerts, badge, waiting, done bool
		kind                         string
		wantAlert, wantBadge         bool
	}{
		{"both", true, true, true, true, PushWaiting, true, true},
		{"badge only", false, true, true, true, PushWaiting, false, true},
		{"notification only", true, false, true, true, PushWaiting, true, false},
		{"disabled kind still updates badge", true, true, true, false, PushDone, false, true},
		{"no selected kinds still updates badge", true, true, false, false, PushDone, false, true},
		{"both off", false, false, true, true, PushWaiting, false, false},
		{"disabled kind without badge", true, false, true, false, PushDone, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg["alerts"], reg["badge"] = tc.alerts, tc.badge
			reg["waiting"], reg["done"] = tc.waiting, tc.done
			r := result(t, p.next(p.call("posse.push.configure", reg)))
			if r["badgeOnly"] != true {
				t.Fatalf("capability result %v", r)
			}
			select {
			case <-pusher.got:
				t.Fatal("capability probe reached APNs")
			default:
			}
			want := tc.wantAlert || tc.wantBadge
			if sent := srv.Notify("t_1", tc.kind); sent != want {
				t.Fatalf("sent=%v want=%v", sent, want)
			}
			if !want {
				return
			}
			select {
			case got := <-pusher.got:
				if got.NoAlert == tc.wantAlert || (got.Badge > 0) != tc.wantBadge {
					t.Fatalf("push %+v", got)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("no push reached relay")
			}
		})
	}
	reg["alerts"], reg["badge"], reg["waiting"] = true, true, true
	result(t, p.next(p.call("posse.push.configure", reg)))

	// APNs 说 token 失效：删掉这条注册
	pusher.result.Store(uint32(deskrelay.PushBadToken))
	srv.Notify("t_1", PushWaiting)
	<-pusher.got
	deadline := time.Now().Add(2 * time.Second)
	for len(srv.pair.pushTargets()) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("bad token was not dropped")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPushRemovedWithPhone(t *testing.T) {
	srv, err := New(t.TempDir(), &fakeHost{terms: map[string]*term.Terminal{}}, -1)
	if err != nil {
		t.Fatal(err)
	}
	srv.pair.st.Devices = []Device{{ID: "d1", Phone: "install-1"}, {ID: "d2", Phone: "install-2"}}
	srv.pair.setPush(PushTarget{Phone: "install-1", Token: "aa"})
	srv.pair.setPush(PushTarget{Phone: "install-2", Token: "bb"})
	// 同一台手机再注册换掉旧的
	srv.pair.setPush(PushTarget{Phone: "install-2", Token: "cc"})
	srv.pair.remove("d1")
	got := srv.pair.pushTargets()
	if len(got) != 1 || got[0].Phone != "install-2" || got[0].Token != "cc" {
		t.Fatalf("targets %+v", got)
	}
	// 关掉推送：token 为空就删掉
	srv.pair.setPush(PushTarget{Phone: "install-2"})
	if n := len(srv.pair.pushTargets()); n != 0 {
		t.Fatalf("%d targets after unregister", n)
	}
}

// 长中文的消息和标签名加密后超过中转的上限时缩短，不整条丢掉
func TestPushPlainFits(t *testing.T) {
	long := strings.Repeat("长", 240)
	b := pushBody{V: 1, Kind: PushWaiting, Message: long, Tab: strings.Repeat("签", 80),
		Project: strings.Repeat("项", 60), Space: strings.Repeat("区", 60), Computer: strings.Repeat("k", 44)}
	plain := pushPlain(b)
	if n := len(plain) + pushSealOverhead; n > deskrelay.MaxPushCipher {
		t.Fatalf("sealed %d bytes, over %d", n, deskrelay.MaxPushCipher)
	}
	var got pushBody
	if err := json.Unmarshal(plain, &got); err != nil {
		t.Fatal(err)
	}
	if got.Message == "" || !strings.HasSuffix(got.Message, "…") || got.Project != b.Project {
		t.Fatalf("shortened wrong: message %q project kept %v", got.Message, got.Project == b.Project)
	}
	key := make([]byte, 32)
	if _, err := sealPush(key, plain); err != nil {
		t.Fatal(err)
	}
	short := pushBody{V: 1, Message: "hi"}
	if p, _ := json.Marshal(short); string(pushPlain(short)) != string(p) {
		t.Fatal("short body changed")
	}
}

func TestPushPreferencesPersist(t *testing.T) {
	home := t.TempDir()
	p, err := openPairing(home)
	if err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	p.setPush(PushTarget{Phone: "phone", Token: "aa", Waiting: true, Alerts: &off, Badge: &on})
	back, err := openPairing(home)
	if err != nil {
		t.Fatal(err)
	}
	got := back.pushTargets()
	if len(got) != 1 || got[0].Alerts == nil || *got[0].Alerts || got[0].Badge == nil || !*got[0].Badge {
		t.Fatalf("stored preferences %+v", got)
	}
}

func TestOldRelayBadgeProbe(t *testing.T) {
	rc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	// 旧中转不认识新包类型，不回执也不投递。
	srv, err := New(t.TempDir(), &fakeHost{}, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.SetQUIC(QUICOptions{Relay: func() deskrelay.Config { return deskrelay.Config{Relay: rc.LocalAddr().String()} }})
	if srv.probeBadgeOnly(PushTarget{Token: "abcd"}) {
		t.Fatal("old relay reported support")
	}
}

// 握手能力声明携带 foreground=false 时连接初始即为后台态不吞推送；
// 退后台释放终端 View 但不释放 HoldSize，且后台连接不再接收前台审批弹窗。
func TestPresenceCapabilitiesAndForegroundView(t *testing.T) {
	tm, err := term.Start(term.Options{ID: "t_1", Dir: t.TempDir(), Command: []string{"/bin/sh"}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)

	var views atomic.Int32
	host := &fakeHost{
		terms: map[string]*term.Terminal{"t_1": tm},
		order: []string{"t_1"},
		viewFn: func(id string) func() {
			if id == "t_1" {
				views.Add(1)
				var once atomic.Bool
				return func() {
					if once.CompareAndSwap(false, true) {
						views.Add(-1)
					}
				}
			}
			return func() {}
		},
	}
	srv, err := New(t.TempDir(), host, -1)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	defer srv.Close()

	rc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	relay := deskrelay.NewServer(rc)
	pusher := &relayPusher{got: make(chan deskrelay.Push, 4)}
	pusher.result.Store(uint32(deskrelay.PushOK))
	relay.SetPusher(pusher)
	go relay.Serve()
	srv.SetQUIC(QUICOptions{Relay: func() deskrelay.Config { return deskrelay.Config{Relay: rc.LocalAddr().String()} }})

	info, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	p := dialPhone(t, srv, info)
	defer p.ws.CloseNow()

	// 1) 后台重连：能力声明直接报 foreground=false，连接初始即处于后台，不吞推送
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1,
		"capabilities": []string{"posse.push.v1", "posse.permission.v1"},
		"foreground":   false,
		"phone":        map[string]any{"id": "install-bg", "name": "iPhone"},
	})))
	key := make([]byte, 32)
	rand.Read(key)
	tok := make([]byte, 32)
	rand.Read(tok)
	result(t, p.next(p.call("posse.push.register", map[string]any{
		"token": hex.EncodeToString(tok), "key": base64.StdEncoding.EncodeToString(key),
		"waiting": true, "done": true,
	})))

	srv.Notify("t_1", PushWaiting)
	select {
	case <-pusher.got:
	case <-time.After(3 * time.Second):
		t.Fatal("push swallowed despite capabilities foreground=false")
	}

	// 2) 后台订阅终端：不持有 View，但持有 HoldSize；回前台后获取 View；再退后台释放 View 但 HoldSize 仍在
	subID := p.call("terminal.subscribe", map[string]any{
		"terminal": "t_1",
		"viewport": map[string]any{"cols": 60, "rows": 20},
	})
	if m := result(t, p.next(subID)); m["type"] != "subscribed" {
		t.Fatalf("expected subscribed frame, got %v", m)
	}
	if got := views.Load(); got != 0 {
		t.Fatalf("background terminal subscribe should not acquire View, got %d", got)
	}
	if cols, rows := tm.Size(); cols != 60 || rows != 20 {
		t.Fatalf("HoldSize not applied: got %dx%d, want 60x20", cols, rows)
	}

	result(t, p.next(p.call("posse.push.presence", map[string]any{"foreground": true})))
	if got := views.Load(); got != 1 {
		t.Fatalf("foreground presence should acquire View, got %d", got)
	}

	result(t, p.next(p.call("posse.push.presence", map[string]any{"foreground": false})))
	if got := views.Load(); got != 0 {
		t.Fatalf("background presence should release View, got %d", got)
	}
	if cols, rows := tm.Size(); cols != 60 || rows != 20 {
		t.Fatalf("HoldSize must stay held in background: got %dx%d, want 60x20", cols, rows)
	}

	// 3) 后台连接不作为 permissionTargets（避免审批投递到冻结连接）
	srv.mu.Lock()
	for c := range srv.conns {
		c.smu.Lock()
		c.chatWatch = map[string]chatWatch{"chat:s1": {gen: 1, reqID: "r1", terminal: "t_1"}}
		c.smu.Unlock()
	}
	srv.mu.Unlock()
	if targets := srv.permissionTargets("t_1"); len(targets) != 0 {
		t.Fatalf("background conn should not be permission target, got %d", len(targets))
	}
	result(t, p.next(p.call("posse.push.presence", map[string]any{"foreground": true})))
	if targets := srv.permissionTargets("t_1"); len(targets) != 1 {
		t.Fatalf("foreground conn should be permission target, got %d", len(targets))
	}
}
