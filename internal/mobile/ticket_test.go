package mobile

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/deskrelay"
)

func startFakeRelay(t *testing.T, denyMac bool) string {
	t.Helper()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 1024)
		for {
			n, addr, err := pc.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if len(buf[:n]) >= 5+deskrelay.TokenLen && string(buf[:4]) == "HRY1" && (buf[4] == deskrelay.RoleMac || buf[4] == deskrelay.RolePhone) {
				role := buf[4]
				if denyMac && role == deskrelay.RoleMac {
					pc.WriteToUDP([]byte{'H', 'R', 'Y', '1', 0xC0 | deskrelay.RoleMac}, addr)
					continue
				}
				pc.WriteToUDP([]byte{'H', 'R', 'Y', '1', 0x80 | role}, addr)
			}
		}
	}()
	return pc.LocalAddr().String()
}

func decodeOfferPayload(t *testing.T, code string) map[string]any {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil {
		t.Fatalf("decode offer: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal offer: %v", err)
	}
	return m
}

func TestDedicatedTicketsIsolatedFromPendingAndConcurrent(t *testing.T) {
	home := t.TempDir()
	relayAddr := startFakeRelay(t, false)
	srv, err := New(home, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	defer srv.Close()
	srv.SetQUIC(QUICOptions{Relay: func() deskrelay.Config { return deskrelay.Config{Relay: relayAddr} }})

	// 先生成常规桌面二维码（占用 pending 槽）
	deskPair, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	deskOffer := decodeOfferPayload(t, deskPair.Code)
	deskDevID := deskOffer["pairedDeviceId"].(string)
	deskToken := deskOffer["deviceToken"].(string)

	// 并发 5 路独立票据配对，每路应获得独立设备 ID / Token / RelayToken，且不碰常规 pending 槽
	const n = 5
	results := make([]PairInfo, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = srv.PairWithOptions(context.Background(), PairOptions{
				Address:     "127.0.0.1",
				Dedicated:   true,
				IncludeQuic: true,
			})
		}(i)
	}
	wg.Wait()

	ids := map[string]bool{}
	tokens := map[string]bool{}
	relayTokens := map[string]bool{}
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("pair %d failed: %v", i, errs[i])
		}
		if results[i].PublicKey == "" || results[i].Quic == nil {
			t.Fatalf("pair %d missing publicKey or quic: %+v", i, results[i])
		}
		if results[i].Quic.Relay != relayAddr || len(results[i].Quic.RelayToken) != deskrelay.TokenLen {
			t.Fatalf("pair %d unexpected relay info: %+v", i, results[i].Quic)
		}
		o := decodeOfferPayload(t, results[i].Code)
		id := o["pairedDeviceId"].(string)
		tok := o["deviceToken"].(string)
		rtok := string(results[i].Quic.RelayToken)
		if id == deskDevID || tok == deskToken {
			t.Fatalf("dedicated ticket collided with desktop pending slot")
		}
		if ids[id] || tokens[tok] || relayTokens[rtok] {
			t.Fatalf("duplicate dedicated ticket credential at %d", i)
		}
		ids[id], tokens[tok], relayTokens[rtok] = true, true, true
	}

	// 桌面 pending 槽应保持原样
	deskPair2, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if decodeOfferPayload(t, deskPair2.Code)["pairedDeviceId"] != deskDevID {
		t.Fatal("desktop pending slot was disturbed by dedicated tickets")
	}
}

func TestDedicatedTicketLimitExpiryAndRestart(t *testing.T) {
	home := t.TempDir()
	relayAddr := startFakeRelay(t, false)
	srv, err := New(home, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	srv.ticketTTL = 120 * time.Millisecond
	srv.ticketSweepInterval = 40 * time.Millisecond
	srv.SetQUIC(QUICOptions{Relay: func() deskrelay.Config { return deskrelay.Config{Relay: relayAddr} }})

	// 连续创建超过 maxDedicatedTickets 条票据，检查超出上限时淘汰最旧并释放中转出口
	var tokens []string
	for range maxDedicatedTickets + 2 {
		info, err := srv.PairWithOptions(context.Background(), PairOptions{
			Address:     "127.0.0.1",
			Dedicated:   true,
			IncludeQuic: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, decodeOfferPayload(t, info.Code)["deviceToken"].(string))
	}
	srv.q.mu.Lock()
	relayCount := len(srv.q.relays)
	srv.q.mu.Unlock()
	if relayCount > maxDedicatedTickets {
		t.Fatalf("relay count = %d, want <= %d", relayCount, maxDedicatedTickets)
	}
	if srv.pair.valid(tokens[0]) {
		t.Fatal("oldest evicted ticket should no longer be valid")
	}

	// 等待过期清扫回收全部未认领票据与中转出口
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		srv.q.mu.Lock()
		c := len(srv.q.relays)
		srv.q.mu.Unlock()
		if c == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	srv.q.mu.Lock()
	if len(srv.q.relays) != 0 {
		t.Fatalf("expected sweeper to drop all expired ticket relays, got %d", len(srv.q.relays))
	}
	srv.q.mu.Unlock()
	if _, ok := srv.pair.auth(tokens[len(tokens)-1]); ok {
		t.Fatal("expired dedicated ticket must fail auth")
	}

	// 创建一个长 TTL 票据并关闭重启，验证 Start() 在无正式设备但有活跃票据时会监听并恢复中转
	srv.ticketTTL = 5 * time.Minute
	liveInfo, err := srv.PairWithOptions(context.Background(), PairOptions{
		Address:     "127.0.0.1",
		Dedicated:   true,
		IncludeQuic: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	liveTok := decodeOfferPayload(t, liveInfo.Code)["deviceToken"].(string)
	srv.Close()

	srv2, err := New(home, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	srv2.port = 0
	defer srv2.Close()
	srv2.SetQUIC(QUICOptions{Relay: func() deskrelay.Config { return deskrelay.Config{Relay: relayAddr} }})
	if err := srv2.Start(); err != nil {
		t.Fatal(err)
	}
	if srv2.ln == nil {
		t.Fatal("expected restarted Server.Start() to listen for active dedicated ticket")
	}
	srv2.q.mu.Lock()
	restoredRelays := len(srv2.q.relays)
	srv2.q.mu.Unlock()
	if restoredRelays != 1 {
		t.Fatalf("expected 1 restored ticket relay, got %d", restoredRelays)
	}

	// 首次认证后转正，Dedicated 与 ExpiresAt 应被清零
	dev, ok := srv2.pair.auth(liveTok)
	if !ok {
		t.Fatal("active dedicated ticket should authenticate")
	}
	if dev.Dedicated || !dev.ExpiresAt.IsZero() {
		t.Fatalf("authenticated ticket should become regular device: %+v", dev)
	}
}

func TestRelayOnlyPlaceholderAndRollback(t *testing.T) {
	t.Run("relay ready without LAN returns placeholder endpoint", func(t *testing.T) {
		home := t.TempDir()
		relayAddr := startFakeRelay(t, false)
		srv, err := New(home, &fakeHost{}, 0)
		if err != nil {
			t.Fatal(err)
		}
		srv.port = 0
		defer srv.Close()
		srv.localEndpoints = func() []string { return nil }
		srv.SetQUIC(QUICOptions{Relay: func() deskrelay.Config { return deskrelay.Config{Relay: relayAddr} }})

		info, err := srv.PairWithOptions(context.Background(), PairOptions{
			Dedicated:   true,
			IncludeQuic: true,
		})
		if err != nil {
			t.Fatalf("relay-only pair failed: %v", err)
		}
		if info.Endpoint != RelayPlaceholderEndpoint {
			t.Fatalf("endpoint = %q, want %q", info.Endpoint, RelayPlaceholderEndpoint)
		}
		if len(info.Endpoints) != 0 {
			t.Fatalf("expected empty Endpoints for relay-only placeholder, got %v", info.Endpoints)
		}
		if strings.Contains(info.Code, relayAddr) {
			t.Fatal("pairing code must not leak relay address")
		}
		if info.Quic == nil || info.Quic.Relay != relayAddr || len(info.Quic.RelayToken) != deskrelay.TokenLen {
			t.Fatalf("expected relay QUIC info, got %+v", info.Quic)
		}
	})

	t.Run("relay denied without LAN fails and rolls back ticket", func(t *testing.T) {
		home := t.TempDir()
		relayAddr := startFakeRelay(t, true)
		srv, err := New(home, &fakeHost{}, 0)
		if err != nil {
			t.Fatal(err)
		}
		srv.port = 0
		defer srv.Close()
		srv.localEndpoints = func() []string { return nil }
		srv.SetQUIC(QUICOptions{Relay: func() deskrelay.Config { return deskrelay.Config{Relay: relayAddr} }})

		if _, err := srv.PairWithOptions(context.Background(), PairOptions{
			Dedicated:   true,
			IncludeQuic: true,
		}); err == nil {
			t.Fatal("expected error when no LAN and relay denied")
		}
		if srv.pair.hasActiveDedicated(time.Now()) {
			t.Fatal("failed dedicated ticket should be rolled back")
		}
		srv.q.mu.Lock()
		nRelays := len(srv.q.relays)
		srv.q.mu.Unlock()
		if nRelays != 0 {
			t.Fatalf("expected 0 active relays after rollback, got %d", nRelays)
		}
	})
}

func TestPendingRotateDropsOldRelayAndQuicUnavailableDegrades(t *testing.T) {
	home := t.TempDir()
	relayAddr := startFakeRelay(t, false)
	srv, err := New(home, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	defer srv.Close()
	srv.SetQUIC(QUICOptions{Relay: func() deskrelay.Config { return deskrelay.Config{Relay: relayAddr} }})

	// includeQuic:true 与 dedicated:false 组合必须被拒绝（P2-2）
	if _, err := srv.PairWithOptions(context.Background(), PairOptions{
		Address:     "127.0.0.1",
		IncludeQuic: true,
	}); !errors.Is(err, ErrInvalidPairOptions) {
		t.Fatalf("expected ErrInvalidPairOptions for non-dedicated includeQuic, got %v", err)
	}

	p1, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	id1 := decodeOfferPayload(t, p1.Code)["pairedDeviceId"].(string)
	if _, err := srv.quicInfo(id1); err != nil {
		t.Fatalf("quicInfo for pending failed: %v", err)
	}

	// rotate=true 应释放旧 pending 设备的中转出口
	if _, err := srv.Pair(true, "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	srv.q.mu.Lock()
	_, stillThere := srv.q.relays[id1]
	srv.q.mu.Unlock()
	if stillThere {
		t.Fatal("pending rotate did not drop previous relay path")
	}

	// QUIC 不可用时，有可用地址仍应降级返回 WS 配对码与干净可翻译的 QuicError
	srv.q.mu.Lock()
	srv.q.closed = true
	srv.q.mu.Unlock()
	p2, err := srv.PairWithOptions(context.Background(), PairOptions{
		Address:     "127.0.0.1",
		Dedicated:   true,
		IncludeQuic: true,
	})
	if err != nil {
		t.Fatalf("expected WS pair to succeed when QUIC unavailable, got %v", err)
	}
	if p2.Quic != nil || p2.QuicError != "quic is not running" {
		t.Fatalf("expected nil Quic with plain QuicError, got %+v", p2)
	}
}

func TestSweeperStopsBeforeCloseAndReloadSyncsHandoff(t *testing.T) {
	home := t.TempDir()
	// 1. 模拟交接：先创建新代 Server（尚未拿锁），再由旧代进程写入转正与撤销，新代 Start() 后须以磁盘为准
	oldSrv, err := New(home, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	oldSrv.port = 0
	p1, err := oldSrv.PairWithOptions(context.Background(), PairOptions{Address: "127.0.0.1", Dedicated: true})
	if err != nil {
		t.Fatal(err)
	}
	tok1 := decodeOfferPayload(t, p1.Code)["deviceToken"].(string)
	id1 := decodeOfferPayload(t, p1.Code)["pairedDeviceId"].(string)

	// 新代在旧代尚未退出前已构造（缓存了旧快照）
	newSrv, err := New(home, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	newSrv.port = 0
	defer newSrv.Close()

	// 旧代在交接空档把 tok1 转正并随后移除
	if _, ok := oldSrv.pair.auth(tok1); !ok {
		t.Fatal("oldSrv auth failed")
	}
	if _, err := oldSrv.RemoveDevice(id1); err != nil {
		t.Fatal(err)
	}
	oldSrv.Close()

	// 新代拿到锁调用 Start() 必须 reload 磁盘最终态，绝不复活已被移除的设备
	if err := newSrv.Start(); err != nil {
		t.Fatal(err)
	}
	if newSrv.pair.valid(tok1) {
		t.Fatal("newSrv revived removed device across handoff")
	}

	// 2. 验证 Close() 同步等待清扫器退出且关停后绝不写盘
	srv3, err := New(home, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	srv3.port = 0
	srv3.ticketTTL = 40 * time.Millisecond
	srv3.ticketSweepInterval = 15 * time.Millisecond
	if _, err := srv3.PairWithOptions(context.Background(), PairOptions{Address: "127.0.0.1", Dedicated: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	// 持有 p.mu 迫使清扫器阻塞在锁上，异步调用 Close() 验证不会提前返回并越界写盘
	srv3.pair.mu.Lock()
	closed := make(chan struct{})
	go func() {
		srv3.Close()
		close(closed)
	}()
	time.Sleep(35 * time.Millisecond)
	srv3.pair.mu.Unlock()
	<-closed
	if err := srv3.pair.save(); !errors.Is(err, errPairingClosed) {
		t.Fatalf("expected save after Close rejected with errPairingClosed, got %v", err)
	}
}

func TestRelayCapacityAdmissionAndAuthenticatedRelay(t *testing.T) {
	home := t.TempDir()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	master := deskrelay.NewMaster()
	rs := deskrelay.NewServer(pc)
	rs.SetMaster(master)
	go rs.Serve()

	cfg := deskrelay.Config{
		Relay:  pc.LocalAddr().String(),
		Master: base64.StdEncoding.EncodeToString(master),
	}
	srv, err := New(home, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	srv.localEndpoints = func() []string { return nil }
	srv.q.maxRelaySlots = 4
	srv.q.relayCooldown = time.Minute
	defer srv.Close()
	srv.SetQUIC(QUICOptions{Relay: func() deskrelay.Config { return cfg }})

	// 连续签发 4 张纯中转票据全部成功；第 5 张应立即受容量准入限制返回可重试错误，不撞中转 2s 超时且不破坏前 4 张
	var issuedTokens []string
	for i := range 4 {
		info, err := srv.PairWithOptions(context.Background(), PairOptions{
			Dedicated:   true,
			IncludeQuic: true,
		})
		if err != nil {
			t.Fatalf("ticket %d failed: %v", i, err)
		}
		issuedTokens = append(issuedTokens, decodeOfferPayload(t, info.Code)["deviceToken"].(string))
	}
	start := time.Now()
	_, err = srv.PairWithOptions(context.Background(), PairOptions{
		Dedicated:   true,
		IncludeQuic: true,
	})
	if err == nil || !strings.Contains(err.Error(), "too many recent pairing attempts") {
		t.Fatalf("expected capacity error, got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("expected fast capacity rejection, took %v", time.Since(start))
	}
	for i, tok := range issuedTokens {
		if !srv.pair.valid(tok) {
			t.Fatalf("previously issued ticket %d was invalidated by rejected attempt", i)
		}
	}
}

func TestCanceledPairInFlightProtectionAndRelayGeneration(t *testing.T) {
	home := t.TempDir()
	// 静默 UDP 服务端（不回 ACK），用于构造慢 ACK 窗口
	silent, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()

	srv, err := New(home, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	defer srv.Close()
	srv.SetQUIC(QUICOptions{Relay: func() deskrelay.Config { return deskrelay.Config{Relay: silent.LocalAddr().String()} }})

	// 1. 已取消的 context 直接返回 context.Canceled 且不留票据
	cctx, ccancel := context.WithCancel(context.Background())
	ccancel()
	if _, err := srv.PairWithOptions(cctx, PairOptions{Address: "127.0.0.1", Dedicated: true, IncludeQuic: true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if srv.pair.hasActiveDedicated(time.Now()) {
		t.Fatal("canceled pair must not leave dedicated ticket")
	}

	// 2. 等待 ACK 期间取消父 ctx：必须终止签发并回滚票据（绝不降级返回有效码）
	wctx, wcancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(120 * time.Millisecond)
		wcancel()
	}()
	if _, err := srv.PairWithOptions(wctx, PairOptions{Address: "127.0.0.1", Dedicated: true, IncludeQuic: true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled during WaitAck, got %v", err)
	}
	if srv.pair.hasActiveDedicated(time.Now()) {
		t.Fatal("in-flight canceled pair must roll back ticket")
	}

	// 3. 在途等待 ACK 期间发生 RelayChanged() 换出口：旧等待失败只清旧实例，不误杀新实例
	goodRelay := startFakeRelay(t, false)
	var useGood atomic.Bool
	srv.SetQUIC(QUICOptions{Relay: func() deskrelay.Config {
		if useGood.Load() {
			return deskrelay.Config{Relay: goodRelay}
		}
		return deskrelay.Config{Relay: silent.LocalAddr().String()}
	}})
	doneCh := make(chan error, 1)
	var switched PairInfo
	go func() {
		var err error
		switched, err = srv.PairWithOptions(context.Background(), PairOptions{Address: "127.0.0.1", Dedicated: true, IncludeQuic: true})
		doneCh <- err
	}()
	for deadline := time.Now().Add(time.Second); ; {
		srv.q.mu.Lock()
		registered := len(srv.q.relays) > 0
		srv.q.mu.Unlock()
		if registered {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pair did not register at the old relay")
		}
		time.Sleep(time.Millisecond)
	}
	useGood.Store(true)
	srv.RelayChanged()
	if err := <-doneCh; err != nil {
		t.Fatalf("pairing after relay changed: %v", err)
	}
	if switched.Quic == nil || switched.Quic.Relay != goodRelay || len(switched.Quic.RelayToken) == 0 {
		t.Fatal("pairing did not deliver the newly acknowledged relay")
	}
	srv.q.mu.Lock()
	liveRelays := len(srv.q.relays)
	srv.q.mu.Unlock()
	if liveRelays != 1 {
		t.Fatalf("expected new relay path to survive stale WaitAck failure, got %d", liveRelays)
	}
}

func TestFailedPersistenceAndStartupPrune(t *testing.T) {
	home := t.TempDir()
	srv, err := New(home, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	defer srv.Close()

	// 先创建一个常规 pending 与一个独立票据
	deskPair, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	oldDeskTok := decodeOfferPayload(t, deskPair.Code)["deviceToken"].(string)
	tktPair, err := srv.PairWithOptions(context.Background(), PairOptions{Address: "127.0.0.1", Dedicated: true})
	if err != nil {
		t.Fatal(err)
	}
	tktOffer := decodeOfferPayload(t, tktPair.Code)
	tktID := tktOffer["pairedDeviceId"].(string)
	tktTok := tktOffer["deviceToken"].(string)

	// 目录设只读模拟写盘失败
	if err := os.Chmod(home, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(home, 0o700)

	// pending(true) 写盘失败时不得破坏内存里的旧 pending
	if _, err := srv.Pair(true, "127.0.0.1"); err == nil {
		t.Fatal("expected rotate pair to fail on read-only dir")
	}
	if !srv.pair.valid(oldDeskTok) {
		t.Fatal("failed rotate corrupted in-memory pending token")
	}
	// 首次 auth 转正写盘失败必须拒绝认证且保持内存未转正
	if _, ok := srv.pair.auth(tktTok); ok {
		t.Fatal("first auth must fail when persistence fails")
	}
	// relayToken 写盘失败必须返回 nil
	if tok := srv.pair.relayToken(tktID); tok != nil {
		t.Fatal("relayToken must not return unpersisted token")
	}
	// deleteTicket 写盘失败仍须在内存中立刻撤销禁止认证
	srv.pair.deleteTicket(tktID)
	if srv.pair.valid(tktTok) {
		t.Fatal("rolled-back ticket must be invalid in memory even if save failed")
	}

	// 恢复写权限并写入缺少 ExpiresAt 的过期独立票据，验证 Start() 即使不监听也会清扫磁盘
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	srv.Close()

	staleHome := t.TempDir()
	sInit, err := New(staleHome, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	sInit.pair.mu.Lock()
	sInit.pair.st.Devices = append(sInit.pair.st.Devices, Device{
		ID: "stale-no-exp", Token: randHex(24), PairedAt: time.Now().Add(-time.Hour), Dedicated: true,
	})
	if err := sInit.pair.save(); err != nil {
		sInit.pair.mu.Unlock()
		t.Fatal(err)
	}
	sInit.pair.mu.Unlock()
	sInit.Close()

	sBoot, err := New(staleHome, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	sBoot.port = 0
	defer sBoot.Close()
	if err := sBoot.Start(); err != nil {
		t.Fatal(err)
	}
	if sBoot.ln != nil {
		t.Fatal("server with only expired tickets should not listen")
	}
	sBoot.pair.mu.Lock()
	left := len(sBoot.pair.st.Devices)
	sBoot.pair.mu.Unlock()
	if left != 0 {
		t.Fatalf("expected Start() to prune expired ticket with missing ExpiresAt, got %d left", left)
	}
}

func TestRevokedTicketNeverRevivesOnFollowUpSave(t *testing.T) {
	paths := []string{"pending", "auth", "relayToken"}
	for _, name := range paths {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			srv, err := New(home, &fakeHost{}, 0)
			if err != nil {
				t.Fatal(err)
			}
			srv.port = 0
			defer srv.Close()

			// 准备一个正常 pending 设备供 auth / relayToken 后续落盘使用
			otherPair, err := srv.Pair(false, "127.0.0.1")
			if err != nil {
				t.Fatal(err)
			}
			otherOffer := decodeOfferPayload(t, otherPair.Code)
			otherID := otherOffer["pairedDeviceId"].(string)
			otherTok := otherOffer["deviceToken"].(string)

			// 签发独立票据并在目录只读时回滚（写盘失败，仅在内存记入 revokedTickets）
			tktPair, err := srv.PairWithOptions(context.Background(), PairOptions{Address: "127.0.0.1", Dedicated: true})
			if err != nil {
				t.Fatal(err)
			}
			tktOffer := decodeOfferPayload(t, tktPair.Code)
			tktID := tktOffer["pairedDeviceId"].(string)
			tktTok := tktOffer["deviceToken"].(string)

			if err := os.Chmod(home, 0o500); err != nil {
				t.Fatal(err)
			}
			srv.pair.deleteTicket(tktID)
			if err := os.Chmod(home, 0o700); err != nil {
				t.Fatal(err)
			}

			// 恢复写权限后执行一次成功落盘操作，验证被回滚票据在内存与磁盘均彻底消失且二次保存不复活
			switch name {
			case "pending":
				if _, err := srv.Pair(true, "127.0.0.1"); err != nil {
					t.Fatal(err)
				}
			case "auth":
				if _, ok := srv.pair.auth(otherTok); !ok {
					t.Fatal("other auth failed")
				}
			case "relayToken":
				if tok := srv.pair.relayToken(otherID); tok == nil {
					t.Fatal("other relayToken failed")
				}
			}

			if srv.pair.valid(tktTok) {
				t.Fatalf("%s follow-up revived revoked ticket in memory", name)
			}
			raw, err := os.ReadFile(srv.pair.path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), tktTok) {
				t.Fatalf("%s follow-up kept revoked ticket on disk", name)
			}

			// 再做一次 rotate 落盘，确认仍不写回磁盘
			if _, err := srv.Pair(true, "127.0.0.1"); err != nil {
				t.Fatal(err)
			}
			if srv.pair.valid(tktTok) {
				t.Fatalf("%s second save revived revoked ticket in memory", name)
			}
			raw, err = os.ReadFile(srv.pair.path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), tktTok) {
				t.Fatalf("%s second save wrote revoked ticket back to disk", name)
			}
		})
	}
}

func TestFailedDedicatedPairDoesNotEvictExistingTickets(t *testing.T) {
	home := t.TempDir()
	relayAddr := startFakeRelay(t, false)
	deniedRelayAddr := startFakeRelay(t, true)
	srv, err := New(home, &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	defer srv.Close()
	srv.localEndpoints = func() []string { return nil }
	var useDenied atomic.Bool
	srv.SetQUIC(QUICOptions{Relay: func() deskrelay.Config {
		if useDenied.Load() {
			return deskrelay.Config{Relay: deniedRelayAddr}
		}
		return deskrelay.Config{Relay: relayAddr}
	}})

	// 1. 签满 8 条纯中转未认领独立票据
	tokens := make([]string, 0, maxDedicatedTickets)
	for range maxDedicatedTickets {
		info, err := srv.PairWithOptions(context.Background(), PairOptions{
			Dedicated:   true,
			IncludeQuic: true,
		})
		if err != nil {
			t.Fatalf("seed dedicated pair failed: %v", err)
		}
		tok := decodeOfferPayload(t, info.Code)["deviceToken"].(string)
		tokens = append(tokens, tok)
	}

	// 2. 第 9 次纯中转配对被中转拒签而失败：不得淘汰先前 8 条中任何一条（包括最旧的第 1 条）
	useDenied.Store(true)
	if _, err := srv.PairWithOptions(context.Background(), PairOptions{
		Dedicated:   true,
		IncludeQuic: true,
	}); err == nil {
		t.Fatal("expected 9th pair to fail when relay denies registration")
	}

	for i, tok := range tokens {
		if _, ok := srv.pair.auth(tok); !ok {
			t.Fatalf("preexisting issued ticket #%d was evicted by failed new pair", i)
		}
	}
}
