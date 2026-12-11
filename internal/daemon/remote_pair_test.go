package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"posse/internal/mobile"
	"posse/internal/remote"
	"posse/internal/rpc"
)

func testPubKey(fill byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))
}

func makeTestOfferCode(pubKey string) string {
	raw, _ := json.Marshal(map[string]any{
		"v":            2,
		"publicKeyB64": pubKey,
		"token":        "tok_test_123",
	})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func startFakeRemoteRPC(t *testing.T, register func(*rpc.Server)) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "posse-rp-")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "r.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		os.RemoveAll(dir)
		t.Fatal(err)
	}
	srv := rpc.NewServer()
	register(srv)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		ln.Close()
		<-done
		os.RemoveAll(dir)
	})
	return sock
}

func collectStreamEvents(t *testing.T, st *mobile.RemotePairStream, ack bool) []mobile.RemotePairEvent {
	t.Helper()
	var out []mobile.RemotePairEvent
	timeout := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-st.Events:
			if !ok {
				return out
			}
			out = append(out, ev)
			if ev.Type == "paired" || ev.Type == "error" {
				if ack && st.AckTerminal != nil {
					st.AckTerminal()
				}
				return out
			}
		case <-timeout:
			t.Fatalf("timed out collecting stream events, got %+v", out)
		}
	}
}

func TestRemotePairFullFlowOrderingAndAuthURLRedaction(t *testing.T) {
	home := t.TempDir()
	hA, err := remote.Put(home, remote.Host{Name: "alpha", Target: "u@alpha.local"})
	if err != nil {
		t.Fatal(err)
	}
	hB, err := remote.Put(home, remote.Host{Name: "beta", Target: "u@beta.local"})
	if err != nil {
		t.Fatal(err)
	}
	// ui.json 指定 hostOrder 把 beta 排在 alpha 前面
	if err := os.WriteFile(filepath.Join(home, "ui.json"), []byte(`{"hostOrder":["`+hB.ID+`","`+hA.ID+`"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	pubBeta := testPubKey(0x42)
	codeBeta := makeTestOfferCode(pubBeta)
	var gotPairParams map[string]any
	var pairCalls atomic.Int32
	sock := startFakeRemoteRPC(t, func(srv *rpc.Server) {
		srv.Handle("mobile.pair", func(ctx context.Context, raw json.RawMessage) (any, error) {
			pairCalls.Add(1)
			_ = json.Unmarshal(raw, &gotPairParams)
			return mobile.PairInfo{
				URL:       "posse://pair?code=" + codeBeta,
				Code:      codeBeta,
				Endpoint:  mobile.RelayPlaceholderEndpoint,
				PublicKey: pubBeta,
				Quic:      &mobile.QUICInfo{Port: 6788, Relay: "relay.example:6789", RelayToken: []byte("0123456789abcdef")},
			}, nil
		})
		srv.Handle("relay.status", func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"configured": true, "state": "ready"}, nil
		})
		srv.Handle("tailscale.status", func(context.Context, json.RawMessage) (any, error) {
			// 故意包含敏感 AuthURL，验证绝对不会透传给手机
			return map[string]any{
				"enabled": true,
				"state":   "running",
				"ip":      "100.64.0.9",
				"authUrl": "https://login.tailscale.com/a/secret-never-leak",
			}, nil
		})
	})

	d := &Daemon{cfg: Config{Home: home}}
	var gotOpts remote.Options
	var sessClosed atomic.Bool
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		gotOpts = opts
		opts.Progress(remote.StageAuth, 0)
		opts.Progress(remote.StageProbe, 0)
		opts.Progress(remote.StageHandshake, 0)
		return remote.NewTestSession(h, sock, rpc.RemoteInfo{
			Protocol:   rpc.RemoteProtocol,
			InstanceID: "inst-beta",
			Platform:   "linux",
			Arch:       "amd64",
			Edition:    "headless",
			Managed:    true,
			Version:    Version,
			Features:   rpc.RemoteFeatures("linux", "headless"),
		}, func() { sessClosed.Store(true) }), nil
	}

	hosts, err := d.listRemoteHosts()
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 2 || hosts[0].ID != hB.ID || hosts[1].ID != hA.ID {
		t.Fatalf("unexpected host ordering: %+v", hosts)
	}

	st, err := d.startRemotePair("d:dev-1", "dev-1", hB.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Detach()
	events := collectStreamEvents(t, st, true)
	<-st.Done

	if !gotOpts.DisableAutoUpgrade || gotOpts.AutoInstall || !gotOpts.Start {
		t.Fatalf("unexpected remote.Options: Start=%v AutoInstall=%v DisableAutoUpgrade=%v", gotOpts.Start, gotOpts.AutoInstall, gotOpts.DisableAutoUpgrade)
	}
	if !sessClosed.Load() {
		t.Fatal("SSH session was not closed after pairing completed")
	}
	if gotPairParams["dedicated"] != true || gotPairParams["includeQuic"] != true {
		t.Fatalf("expected dedicated+includeQuic mobile.pair call, got %+v", gotPairParams)
	}
	if len(events) < 2 || events[0].Type != "started" {
		t.Fatalf("expected started strictly first, got %+v", events)
	}
	last := events[len(events)-1]
	if last.Type != "paired" || last.RemotePublicKey != pubBeta || last.PairCode != codeBeta || last.LegacyPair {
		t.Fatalf("unexpected paired event: %+v", last)
	}
	if last.TailscaleState != "running" || last.TailscaleIP != "100.64.0.9" || !last.RelayConfigured || last.RelayState != "ready" {
		t.Fatalf("unexpected reachability summary: %+v", last)
	}
	rawEv, _ := json.Marshal(last)
	if strings.Contains(string(rawEv), "secret-never-leak") {
		t.Fatalf("AuthURL leaked into paired event: %s", string(rawEv))
	}

	// 公钥映射应落盘并在下次 listRemoteHosts 返回
	hosts2, err := d.listRemoteHosts()
	if err != nil {
		t.Fatal(err)
	}
	if hosts2[0].RemotePublicKey != pubBeta {
		t.Fatalf("expected cached remotePublicKey after pair, got %+v", hosts2[0])
	}
}

func TestRemotePairLegacyAndRestartingRetry(t *testing.T) {
	home := t.TempDir()
	h, err := remote.Put(home, remote.Host{Name: "old-mac", Target: "u@old.local"})
	if err != nil {
		t.Fatal(err)
	}
	pubLegacy := testPubKey(0x55)
	legacyCode := makeTestOfferCode(pubLegacy)

	var attempts atomic.Int32
	var gotParams map[string]any
	sock := startFakeRemoteRPC(t, func(srv *rpc.Server) {
		srv.Handle("mobile.pair", func(ctx context.Context, raw json.RawMessage) (any, error) {
			_ = json.Unmarshal(raw, &gotParams)
			if attempts.Add(1) <= 2 {
				return nil, rpc.Errorf(rpc.CodeRestarting, "daemon is still starting mobile service; retry shortly")
			}
			return mobile.PairInfo{Code: legacyCode, Endpoint: "ws://192.168.1.2:6788"}, nil
		})
	})

	d := &Daemon{cfg: Config{Home: home}}
	d.remotePairs.restartRetry = 20 * time.Millisecond
	d.remotePairs.restartWindow = time.Second
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		return remote.NewTestSession(h, sock, rpc.RemoteInfo{
			Protocol:   rpc.RemoteProtocol,
			InstanceID: "inst-old",
			Platform:   "darwin",
			Arch:       "arm64",
			Edition:    "full",
			Features:   []string{"mobile.v1"}, // 缺少 mobile.pair.quic.v1
		}, nil), nil
	}

	st, err := d.startRemotePair("d:dev-1", "dev-1", h.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Detach()
	events := collectStreamEvents(t, st, true)
	<-st.Done

	if attempts.Load() != 3 {
		t.Fatalf("expected 3 attempts after 2 restarting errors, got %d", attempts.Load())
	}
	if _, hasDed := gotParams["dedicated"]; hasDed || gotParams["rotate"] != false {
		t.Fatalf("legacy remote should receive rotate:false only, got %+v", gotParams)
	}
	last := events[len(events)-1]
	if last.Type != "paired" || !last.LegacyPair || last.RemotePublicKey != pubLegacy {
		t.Fatalf("unexpected legacy paired event: %+v", last)
	}
}

func TestRemotePairPromptsNotifyRejectUnsentTerminalAndOwnerIsolation(t *testing.T) {
	home := t.TempDir()
	h, err := remote.Put(home, remote.Host{Name: "secure-box", Target: "u@sec.local"})
	if err != nil {
		t.Fatal(err)
	}
	pubSec := testPubKey(0x66)
	secCode := makeTestOfferCode(pubSec)
	sock := startFakeRemoteRPC(t, func(srv *rpc.Server) {
		srv.Handle("mobile.pair", func(ctx context.Context, raw json.RawMessage) (any, error) {
			return mobile.PairInfo{Code: secCode, Endpoint: "ws://10.0.0.2:6788", PublicKey: pubSec}, nil
		})
	})

	d := &Daemon{cfg: Config{Home: home}}
	d.remotePairs.detachGrace = 2 * time.Second

	notifyRelease := make(chan struct{})
	var promptAnswers []string
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		// 1. 首次主机指纹确认
		ans1, err := opts.Prompt(ctx, remote.Prompt{Text: "Trust fingerprint SHA256:abc?", Confirm: true})
		if err != nil {
			return nil, err
		}
		promptAnswers = append(promptAnswers, ans1)

		// 2. 安全密钥触摸通知：authReply 必须被拒绝且不清空提示，仅由 SSH ctx 取消触发 promptDismiss
		nctx, ncancel := context.WithCancel(ctx)
		go func() {
			<-notifyRelease
			ncancel()
		}()
		_, _ = opts.Prompt(nctx, remote.Prompt{Text: "Confirm user presence for key", Notify: true})

		// 3. 密码/口令输入（期间模拟手机断线重连 attach）
		ans2, err := opts.Prompt(ctx, remote.Prompt{Text: "Password:"})
		if err != nil {
			return nil, err
		}
		promptAnswers = append(promptAnswers, ans2)
		return remote.NewTestSession(h, sock, rpc.RemoteInfo{
			Protocol: rpc.RemoteProtocol, InstanceID: "inst-sec", Platform: "linux", Arch: "amd64",
			Features: rpc.RemoteFeatures("linux", "headless"),
		}, nil), nil
	}

	st1, err := d.startRemotePair("d:dev-A", "dev-A", h.ID)
	if err != nil {
		t.Fatal(err)
	}

	waitFor := func(ch <-chan mobile.RemotePairEvent, typ string) mobile.RemotePairEvent {
		t.Helper()
		timeout := time.After(2 * time.Second)
		for {
			select {
			case ev, ok := <-ch:
				if !ok {
					t.Fatalf("channel closed waiting for %q", typ)
				}
				if ev.Type == typ {
					return ev
				}
			case <-timeout:
				t.Fatalf("timed out waiting for %q", typ)
			}
		}
	}

	if ev := waitFor(st1.Events, "started"); ev.JobID != st1.JobID {
		t.Fatalf("unexpected started event: %+v", ev)
	}
	// 同主机并发发起应被互斥拒绝
	if _, err := d.startRemotePair("d:dev-B", "dev-B", h.ID); err == nil {
		t.Fatal("expected concurrent pair on same host rejected")
	}

	// 1. 收到 confirm 提示：非归属设备不可代答、不可 attach、不可 cancel
	p1 := waitFor(st1.Events, "prompt")
	if p1.Kind != "confirm" {
		t.Fatalf("expected confirm prompt, got %+v", p1)
	}
	if err := d.replyRemoteAuth(st1.JobID, "d:dev-B", p1.PromptID, true, ""); err == nil {
		t.Fatal("other owner must not reply to auth prompt")
	}
	if _, err := d.attachRemotePair(st1.JobID, "d:dev-B"); err == nil {
		t.Fatal("other owner must not attach")
	}
	if err := d.cancelRemotePair(st1.JobID, "d:dev-B"); err == nil {
		t.Fatal("other owner must not cancel")
	}
	if err := d.replyRemoteAuth(st1.JobID, "d:dev-A", p1.PromptID, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := d.replyRemoteAuth(st1.JobID, "d:dev-A", p1.PromptID, true, ""); err == nil {
		t.Fatal("duplicate auth reply must fail")
	}

	// 2. notify 提示拒绝 authReply，不丢失活跃提示，释放 notifyRelease 后收到 promptDismiss
	pNotify := waitFor(st1.Events, "prompt")
	if pNotify.Kind != "notify" {
		t.Fatalf("expected notify prompt, got %+v", pNotify)
	}
	if err := d.replyRemoteAuth(st1.JobID, "d:dev-A", pNotify.PromptID, true, ""); err == nil {
		t.Fatal("notify prompt must reject authReply")
	}
	// 续订仍能看到活跃的 notify 提示，证明刚才被拒的 authReply 没有清空它
	stNotify, err := d.attachRemotePair(st1.JobID, "d:dev-A")
	if err != nil {
		t.Fatalf("attach during notify failed: %v", err)
	}
	if first := <-stNotify.Events; first.Type != "started" {
		t.Fatalf("attach first frame = %q, want started", first.Type)
	}
	replayedNotify := waitFor(stNotify.Events, "prompt")
	if replayedNotify.PromptID != pNotify.PromptID || replayedNotify.Kind != "notify" {
		t.Fatalf("unexpected replayed notify: %+v", replayedNotify)
	}
	close(notifyRelease)
	dismissed := waitFor(stNotify.Events, "promptDismiss")
	if dismissed.PromptID != pNotify.PromptID {
		t.Fatalf("unexpected promptDismiss: %+v", dismissed)
	}

	// 3. 收到 secret 提示后，模拟作业产出终态但旧流未 AckTerminal（如写流失败断线），新连接仍可 attach 接回唯一终态
	pSecret := waitFor(stNotify.Events, "prompt")
	if pSecret.Kind != "secret" {
		t.Fatalf("expected secret prompt, got %+v", pSecret)
	}
	if err := d.replyRemoteAuth(st1.JobID, "d:dev-A", pSecret.PromptID, true, "my-pass"); err != nil {
		t.Fatal(err)
	}
	<-st1.Done
	// 旧流假装写失败：直接 Detach 而不调用 AckTerminal
	stNotify.Detach()

	// 新连接 attach 必须严格先收到 started，再收到保留的 paired 终态
	st3, err := d.attachRemotePair(st1.JobID, "d:dev-A")
	if err != nil {
		t.Fatalf("attach for unacked terminal failed: %v", err)
	}
	defer st3.Detach()
	ev3 := collectStreamEvents(t, st3, true)
	if len(ev3) != 2 || ev3[0].Type != "started" || ev3[1].Type != "paired" || ev3[1].PairCode != secCode {
		t.Fatalf("unexpected replayed terminal sequence: %+v", ev3)
	}
	// AckTerminal 后作业立刻清除，不可二次读取凭据
	if _, err := d.attachRemotePair(st1.JobID, "d:dev-A"); err == nil {
		t.Fatal("expected job removed after AckTerminal")
	}
	if len(promptAnswers) != 2 || promptAnswers[0] != "yes" || promptAnswers[1] != "my-pass" {
		t.Fatalf("unexpected prompt answers: %v", promptAnswers)
	}
}

func TestRemotePairCancelAfterIssueAndCanceledTerminalCleanup(t *testing.T) {
	home := t.TempDir()
	h, err := remote.Put(home, remote.Host{Name: "cancel-box", Target: "u@cancel.local"})
	if err != nil {
		t.Fatal(err)
	}
	pub := testPubKey(0x77)
	code := makeTestOfferCode(pub)

	relayEntered := make(chan struct{})
	relayRelease := make(chan struct{})
	sock := startFakeRemoteRPC(t, func(srv *rpc.Server) {
		srv.Handle("mobile.pair", func(ctx context.Context, raw json.RawMessage) (any, error) {
			return mobile.PairInfo{Code: code, Endpoint: "ws://10.0.0.5:6788", PublicKey: pub}, nil
		})
		srv.Handle("relay.status", func(ctx context.Context, raw json.RawMessage) (any, error) {
			close(relayEntered)
			select {
			case <-relayRelease:
			case <-ctx.Done():
			}
			return map[string]any{"configured": false}, nil
		})
	})

	d := &Daemon{cfg: Config{Home: home}}
	d.remotePairs.detachGrace = time.Second
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		return remote.NewTestSession(h, sock, rpc.RemoteInfo{
			Protocol: rpc.RemoteProtocol, InstanceID: "inst-c", Platform: "linux", Arch: "amd64",
			Features: rpc.RemoteFeatures("linux", "headless"),
		}, nil), nil
	}

	// 1. mobile.pair 已签发、在等待 relay.status 期间取消：不得保存公钥，不得发出 paired，且 map 必须清空
	st, err := d.startRemotePair("d:dev-1", "dev-1", h.ID)
	if err != nil {
		t.Fatal(err)
	}
	<-relayEntered
	if err := d.cancelRemotePair(st.JobID, "d:dev-1"); err != nil {
		t.Fatal(err)
	}
	close(relayRelease)
	events := collectStreamEvents(t, st, true)
	<-st.Done
	for _, ev := range events {
		if ev.Type == "paired" || ev.PairCode != "" {
			t.Fatalf("canceled job must never publish paired credentials: %+v", ev)
		}
	}
	if keys := remote.LoadMobileKeys(home, []remote.Host{h}); keys[h.ID] != "" {
		t.Fatalf("canceled job must not persist mobile key: %q", keys[h.ID])
	}
	d.remotePairs.mu.Lock()
	leftJobs := len(d.remotePairs.jobs)
	d.remotePairs.mu.Unlock()
	if leftJobs != 0 {
		t.Fatalf("expected 0 jobs remaining after cancel, got %d", leftJobs)
	}

	// 2. 取消一个已产出暂存终态的作业：必须立即从 map 中摘除，不留下孤儿记录
	sock2 := startFakeRemoteRPC(t, func(srv *rpc.Server) {
		srv.Handle("mobile.pair", func(ctx context.Context, raw json.RawMessage) (any, error) {
			return mobile.PairInfo{Code: code, Endpoint: "ws://10.0.0.5:6788", PublicKey: pub}, nil
		})
	})
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		return remote.NewTestSession(h, sock2, rpc.RemoteInfo{
			Protocol: rpc.RemoteProtocol, InstanceID: "inst-c2", Platform: "linux", Arch: "amd64",
			Features: rpc.RemoteFeatures("linux", "headless"),
		}, nil), nil
	}
	st2, err := d.startRemotePair("d:dev-1", "dev-1", h.ID)
	if err != nil {
		t.Fatal(err)
	}
	<-st2.Done
	st2.Detach() // 不调用 AckTerminal，让终态保持暂存
	if err := d.cancelRemotePair(st2.JobID, "d:dev-1"); err != nil {
		t.Fatal(err)
	}
	d.remotePairs.mu.Lock()
	leftJobs2 := len(d.remotePairs.jobs)
	d.remotePairs.mu.Unlock()
	if leftJobs2 != 0 {
		t.Fatalf("expected canceled finished job removed from map immediately, got %d", leftJobs2)
	}
}

func TestRemotePairProbeDeadlineHostRetargetAndValidation(t *testing.T) {
	home := t.TempDir()
	h, err := remote.Put(home, remote.Host{Name: "target", Target: "u@target.local"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 进入 StageProbe 后非交互看门狗生效，不需外部取消即可超时退出
	d := &Daemon{cfg: Config{Home: home}}
	d.remotePairs.authTimeout = time.Second
	d.remotePairs.stageTimeout = 60 * time.Millisecond
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		opts.Progress(remote.StageProbe, 0)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	st, err := d.startRemotePair("d:1", "d1", h.ID)
	if err != nil {
		t.Fatal(err)
	}
	evs := collectStreamEvents(t, st, true)
	<-st.Done
	if last := evs[len(evs)-1]; last.Type != "error" || last.Code != "timeout" {
		t.Fatalf("expected timeout after hanging in StageProbe, got %+v", last)
	}

	// 2. 作业进行期间改址：拒绝交付旧机凭据、不写公钥、返回 conflict
	d.remotePairs.stageTimeout = 2 * time.Second
	pub := testPubKey(0x88)
	code := makeTestOfferCode(pub)
	inPair := make(chan struct{})
	continuePair := make(chan struct{})
	sock := startFakeRemoteRPC(t, func(srv *rpc.Server) {
		srv.Handle("mobile.pair", func(ctx context.Context, raw json.RawMessage) (any, error) {
			close(inPair)
			<-continuePair
			return mobile.PairInfo{Code: code, Endpoint: "ws://10.0.0.9:6788", PublicKey: pub}, nil
		})
	})
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		return remote.NewTestSession(h, sock, rpc.RemoteInfo{
			Protocol: rpc.RemoteProtocol, InstanceID: "inst-r", Platform: "linux", Arch: "amd64",
			Features: rpc.RemoteFeatures("linux", "headless"),
		}, nil), nil
	}
	st2, err := d.startRemotePair("d:1", "d1", h.ID)
	if err != nil {
		t.Fatal(err)
	}
	<-inPair
	hEdited := h
	hEdited.Target = "u@completely-different-host.local"
	if _, err := remote.Put(home, hEdited); err != nil {
		t.Fatal(err)
	}
	close(continuePair)
	evs2 := collectStreamEvents(t, st2, true)
	<-st2.Done
	if last := evs2[len(evs2)-1]; last.Type != "error" || last.Code != "conflict" {
		t.Fatalf("expected conflict on host retarget, got %+v", last)
	}
	if keys := remote.LoadMobileKeys(home, []remote.Host{hEdited}); keys[h.ID] != "" {
		t.Fatalf("retargeted host must not persist old key: %q", keys[h.ID])
	}

	// 3. 公钥与配对码不一致或中转占位无路由：拒绝并脱敏，不落盘
	badPub := testPubKey(0x99)
	sockBad := startFakeRemoteRPC(t, func(srv *rpc.Server) {
		srv.Handle("mobile.pair", func(ctx context.Context, raw json.RawMessage) (any, error) {
			return mobile.PairInfo{Code: code, Endpoint: "ws://10.0.0.9:6788", PublicKey: badPub}, nil
		})
	})
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		return remote.NewTestSession(h, sockBad, rpc.RemoteInfo{
			Protocol: rpc.RemoteProtocol, InstanceID: "inst-b", Platform: "linux", Arch: "amd64",
			Features: rpc.RemoteFeatures("linux", "headless"),
		}, nil), nil
	}
	st3, err := d.startRemotePair("d:1", "d1", hEdited.ID)
	if err != nil {
		t.Fatal(err)
	}
	evs3 := collectStreamEvents(t, st3, true)
	<-st3.Done
	if last := evs3[len(evs3)-1]; last.Type != "error" || last.Message != "remote host returned an invalid pairing response" {
		t.Fatalf("expected invalid response error on mismatched pubkey, got %+v", last)
	}
	if keys := remote.LoadMobileKeys(home, []remote.Host{hEdited}); keys[hEdited.ID] != "" {
		t.Fatalf("mismatched pubkey must not persist: %q", keys[hEdited.ID])
	}

	// 4. 原始 SSH stderr 绝不原样透传给手机
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		return nil, errors.New("SSH connection failed: debug1: secret-internal-hostname.corp")
	}
	st4, err := d.startRemotePair("d:1", "d1", hEdited.ID)
	if err != nil {
		t.Fatal(err)
	}
	evs4 := collectStreamEvents(t, st4, true)
	<-st4.Done
	if last := evs4[len(evs4)-1]; last.Type != "error" || strings.Contains(last.Message, "secret-internal-hostname") {
		t.Fatalf("raw SSH stderr leaked to phone: %+v", last)
	}

	// 5. Find 通过后在 SaveMobileKeyContext 占锁等待期间改址：仍须中止并返回 conflict，绝不发出旧端点 paired
	lockFile, err := os.OpenFile(filepath.Join(home, "host-mobile-keys.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lockFile.Close()
	if err := unix.Flock(int(lockFile.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	locked := true
	defer func() {
		if locked {
			_ = unix.Flock(int(lockFile.Fd()), unix.LOCK_UN)
		}
	}()

	sockLock := startFakeRemoteRPC(t, func(srv *rpc.Server) {
		srv.Handle("mobile.pair", func(ctx context.Context, raw json.RawMessage) (any, error) {
			return mobile.PairInfo{Code: code, Endpoint: "ws://10.0.0.9:6788", PublicKey: pub}, nil
		})
	})
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		return remote.NewTestSession(h, sockLock, rpc.RemoteInfo{
			Protocol: rpc.RemoteProtocol, InstanceID: "inst-lock", Platform: "linux", Arch: "amd64",
			Features: rpc.RemoteFeatures("linux", "headless"),
		}, nil), nil
	}
	st5, err := d.startRemotePair("d:1", "d1", hEdited.ID)
	if err != nil {
		t.Fatal(err)
	}
	// 等待进入 pairing 并推进到 SaveMobileKeyContext 的文件锁等待阶段
	for {
		ev := <-st5.Events
		if ev.Type == "stage" && ev.Stage == "pairing" {
			break
		}
	}
	time.Sleep(150 * time.Millisecond)
	hEdited2 := hEdited
	hEdited2.Target = "u@third-machine-during-lock.local"
	if _, err := remote.Put(home, hEdited2); err != nil {
		t.Fatal(err)
	}
	_ = unix.Flock(int(lockFile.Fd()), unix.LOCK_UN)
	locked = false

	evs5 := collectStreamEvents(t, st5, true)
	<-st5.Done
	if last := evs5[len(evs5)-1]; last.Type != "error" || last.Code != "conflict" {
		t.Fatalf("expected conflict on retarget during key lock, got %+v", last)
	}
	if keys := remote.LoadMobileKeys(home, []remote.Host{hEdited2}); keys[hEdited2.ID] != "" {
		t.Fatalf("retarget during key lock persisted stale key: %q", keys[hEdited2.ID])
	}
}

func TestRemotePairAuthTimeoutNotInstalledDetachGenAndShutdownClose(t *testing.T) {
	home := t.TempDir()
	h1, _ := remote.Put(home, remote.Host{Name: "locked", Target: "u@locked.local"})
	h2, _ := remote.Put(home, remote.Host{Name: "fresh", Target: "u@fresh.local"})

	// 1. 无交互认证看门狗超时
	d := &Daemon{cfg: Config{Home: home}}
	d.remotePairs.authTimeout = 60 * time.Millisecond
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	st1, err := d.startRemotePair("d:1", "d1", h1.ID)
	if err != nil {
		t.Fatal(err)
	}
	evs1 := collectStreamEvents(t, st1, true)
	<-st1.Done
	if last := evs1[len(evs1)-1]; last.Type != "error" || last.Code != "auth_timeout" {
		t.Fatalf("expected auth_timeout error, got %+v", last)
	}

	// 2. 远端未安装 Posse 返回 not_installed
	d.remotePairs.authTimeout = time.Second
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		return nil, &remote.RemoteNotInstalledError{OS: "linux", Arch: "amd64", Home: "/home/u/.posse"}
	}
	st2, err := d.startRemotePair("d:1", "d1", h2.ID)
	if err != nil {
		t.Fatal(err)
	}
	evs2 := collectStreamEvents(t, st2, true)
	<-st2.Done
	if last := evs2[len(evs2)-1]; last.Type != "error" || last.Code != "not_installed" {
		t.Fatalf("expected not_installed error, got %+v", last)
	}

	// 3. 旧 detach 定时器带代次检查：重新 attach 后旧定时器回调不能误杀作业
	d.remotePairs.detachGrace = 40 * time.Millisecond
	allowFinish := make(chan struct{})
	pub := testPubKey(0xaa)
	code := makeTestOfferCode(pub)
	sock := startFakeRemoteRPC(t, func(srv *rpc.Server) {
		srv.Handle("mobile.pair", func(ctx context.Context, raw json.RawMessage) (any, error) {
			return mobile.PairInfo{Code: code, Endpoint: "ws://10.0.0.10:6788", PublicKey: pub}, nil
		})
	})
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		opts.Progress(remote.StageProbe, 0)
		select {
		case <-allowFinish:
			return remote.NewTestSession(h, sock, rpc.RemoteInfo{
				Protocol: rpc.RemoteProtocol, InstanceID: "inst-gen", Platform: "linux", Arch: "amd64",
				Features: rpc.RemoteFeatures("linux", "headless"),
			}, nil), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	stGen1, err := d.startRemotePair("d:1", "d1", h2.ID)
	if err != nil {
		t.Fatal(err)
	}
	stGen1.Detach()
	stGen2, err := d.attachRemotePair(stGen1.JobID, "d:1")
	if err != nil {
		t.Fatal(err)
	}
	// 等待超过原 detachGrace，验证新订阅未被误杀
	time.Sleep(80 * time.Millisecond)
	close(allowFinish)
	evsGen := collectStreamEvents(t, stGen2, true)
	<-stGen2.Done
	if last := evsGen[len(evsGen)-1]; last.Type != "paired" {
		t.Fatalf("stale detach timer should not cancel re-attached job, got %+v", evsGen)
	}

	// 4. daemon.Close() 发送 restarting、取消在途 SSH、同步等待清理，并拒绝后续操作
	cleaned := make(chan struct{})
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		<-ctx.Done()
		close(cleaned)
		return nil, ctx.Err()
	}
	stClose, err := d.startRemotePair("d:1", "d1", h1.ID)
	if err != nil {
		t.Fatal(err)
	}
	var gotRestarting mobile.RemotePairEvent
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ev := range stClose.Events {
			if ev.Type == "error" {
				gotRestarting = ev
			}
		}
	}()
	d.remotePairs.Close()
	wg.Wait()
	select {
	case <-cleaned:
	default:
		t.Fatal("Close() returned before in-flight SSH goroutine finished cleanup")
	}
	if gotRestarting.Code != "restarting" {
		t.Fatalf("expected restarting error on shutdown, got %+v", gotRestarting)
	}
	if _, err := d.startRemotePair("d:1", "d1", h2.ID); err == nil {
		t.Fatal("expected startRemotePair rejected after Close")
	}
	if _, err := d.attachRemotePair(stClose.JobID, "d:1"); err == nil {
		t.Fatal("expected attachRemotePair rejected after Close")
	}
	if err := d.cancelRemotePair(stClose.JobID, "d:1"); err == nil {
		t.Fatal("expected cancelRemotePair rejected after Close")
	}
	if err := d.replyRemoteAuth(stClose.JobID, "d:1", "pr_1", true, ""); err == nil {
		t.Fatal("expected replyRemoteAuth rejected after Close")
	}
}

func TestRemotePairAuditLogRedactsRawExternalErrors(t *testing.T) {
	home := t.TempDir()
	h, err := remote.Put(home, remote.Host{Name: "audit-box", Target: "u@audit.local"})
	if err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(oldOut) })

	// 1. SSH 错误携带合成敏感标记：日志与手机事件均不得出现该标记
	d := &Daemon{cfg: Config{Home: home}}
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		return nil, errors.New("SSH connection failed: SECRET_SSH_MARKER_999")
	}
	st1, err := d.startRemotePair("d:1", "d1", h.ID)
	if err != nil {
		t.Fatal(err)
	}
	evs1 := collectStreamEvents(t, st1, true)
	<-st1.Done
	if last := evs1[len(evs1)-1]; last.Type != "error" || strings.Contains(last.Message, "SECRET_SSH_MARKER_999") {
		t.Fatalf("SSH error leaked to phone: %+v", last)
	}
	if strings.Contains(logBuf.String(), "SECRET_SSH_MARKER_999") {
		t.Fatalf("SSH raw error leaked into daemon audit log: %s", logBuf.String())
	}

	// 2. 远端 mobile.pair RPC 错误携带合成敏感标记：日志与手机事件均不得出现该标记
	logBuf.Reset()
	sock := startFakeRemoteRPC(t, func(srv *rpc.Server) {
		srv.Handle("mobile.pair", func(ctx context.Context, raw json.RawMessage) (any, error) {
			return nil, rpc.Errorf("failed", "remote failure SECRET_RPC_MARKER_888")
		})
	})
	d.remotePairs.connect = func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error) {
		return remote.NewTestSession(h, sock, rpc.RemoteInfo{
			Protocol: rpc.RemoteProtocol, InstanceID: "inst-audit", Platform: "linux", Arch: "amd64",
			Features: rpc.RemoteFeatures("linux", "headless"),
		}, nil), nil
	}
	st2, err := d.startRemotePair("d:1", "d1", h.ID)
	if err != nil {
		t.Fatal(err)
	}
	evs2 := collectStreamEvents(t, st2, true)
	<-st2.Done
	if last := evs2[len(evs2)-1]; last.Type != "error" || strings.Contains(last.Message, "SECRET_RPC_MARKER_888") {
		t.Fatalf("RPC error leaked to phone: %+v", last)
	}
	if strings.Contains(logBuf.String(), "SECRET_RPC_MARKER_888") {
		t.Fatalf("RPC raw error leaked into daemon audit log: %s", logBuf.String())
	}
}
