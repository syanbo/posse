package mquic

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/deskrelay"
)

func isRegisterPacket(b []byte, role byte) bool {
	return len(b) >= 5+deskrelay.TokenLen && string(b[:4]) == "HRY1" && b[4] == role
}

func ackPacket(role byte) []byte {
	return []byte{'H', 'R', 'Y', '1', 0x80 | role}
}

func TestRelayConnWaitAckRetriesOnPacketLoss(t *testing.T) {
	srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	var seen atomic.Int32
	go func() {
		buf := make([]byte, 256)
		for {
			n, addr, err := srv.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if isRegisterPacket(buf[:n], deskrelay.RoleMac) {
				// 丢掉第 1 个登记包，第 2 个才回 ACK，验证 250ms 补发机制
				if seen.Add(1) >= 2 {
					srv.WriteToUDP(ackPacket(deskrelay.RoleMac), addr)
				}
			}
		}
	}()

	cli, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	tok := make([]byte, deskrelay.TokenLen)
	rc := NewRelayConn(cli, srv.LocalAddr().(*net.UDPAddr), deskrelay.RoleMac, tok, nil, 10*time.Second)
	defer rc.Close()

	// 模拟 quic-go 的读循环驱动 control()
	go func() {
		buf := make([]byte, 256)
		for {
			if _, _, err := rc.ReadFrom(buf); err != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := rc.WaitAck(ctx); err != nil {
		t.Fatalf("WaitAck failed despite retry: %v", err)
	}
	if seen.Load() < 2 {
		t.Fatalf("expected >=2 registration attempts, got %d", seen.Load())
	}
}

func TestRelayConnWaitAckDenied(t *testing.T) {
	srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	go func() {
		buf := make([]byte, 256)
		for {
			n, addr, err := srv.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n > 0 {
				// 模拟服务器返回 RoleMac 拒绝包（0xC0 | RoleMac）
				srv.WriteToUDP([]byte{'H', 'R', 'Y', '1', 0xC0 | deskrelay.RoleMac}, addr)
			}
		}
	}()

	cli, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	tok := make([]byte, deskrelay.TokenLen)
	rc := NewRelayConn(cli, srv.LocalAddr().(*net.UDPAddr), deskrelay.RoleMac, tok, nil, 10*time.Second)
	defer rc.Close()

	go func() {
		buf := make([]byte, 256)
		for {
			if _, _, err := rc.ReadFrom(buf); err != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = rc.WaitAck(ctx)
	if !errors.Is(err, ErrRelayDenied) {
		t.Fatalf("WaitAck err = %v, want ErrRelayDenied", err)
	}
}

func TestPhoneWaitAckRetriesAndDenied(t *testing.T) {
	t.Run("retries on first packet drop", func(t *testing.T) {
		srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()

		var seen atomic.Int32
		go func() {
			buf := make([]byte, 256)
			for {
				n, addr, err := srv.ReadFromUDP(buf)
				if err != nil {
					return
				}
				if isRegisterPacket(buf[:n], deskrelay.RolePhone) {
					if seen.Add(1) >= 2 {
						srv.WriteToUDP(ackPacket(deskrelay.RolePhone), addr)
					}
				}
			}
		}()

		cli, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		tok := make([]byte, deskrelay.TokenLen)
		rc := NewRelayConn(cli, srv.LocalAddr().(*net.UDPAddr), deskrelay.RolePhone, tok, nil, relayEvery)
		defer rc.Close()

		if err := waitAck(context.Background(), rc); err != nil {
			t.Fatalf("waitAck failed: %v", err)
		}
		if seen.Load() < 2 {
			t.Fatalf("expected >=2 phone register attempts, got %d", seen.Load())
		}
	})

	t.Run("fails immediately on denied", func(t *testing.T) {
		srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()

		go func() {
			buf := make([]byte, 256)
			for {
				_, addr, err := srv.ReadFromUDP(buf)
				if err != nil {
					return
				}
				srv.WriteToUDP([]byte{'H', 'R', 'Y', '1', 0xC0 | deskrelay.RolePhone}, addr)
			}
		}()

		cli, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		tok := make([]byte, deskrelay.TokenLen)
		rc := NewRelayConn(cli, srv.LocalAddr().(*net.UDPAddr), deskrelay.RolePhone, tok, nil, relayEvery)
		defer rc.Close()

		start := time.Now()
		err = waitAck(context.Background(), rc)
		if !errors.Is(err, ErrRelayDenied) {
			t.Fatalf("waitAck err = %v, want ErrRelayDenied", err)
		}
		if time.Since(start) > time.Second {
			t.Fatalf("expected immediate denial, took %v", time.Since(start))
		}
	})

	t.Run("cancels promptly on context cancel", func(t *testing.T) {
		srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()

		cli, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		tok := make([]byte, deskrelay.TokenLen)
		rc := NewRelayConn(cli, srv.LocalAddr().(*net.UDPAddr), deskrelay.RolePhone, tok, nil, relayEvery)
		defer rc.Close()

		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(60 * time.Millisecond)
			cancel()
		}()
		start := time.Now()
		err = waitAck(ctx, rc)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waitAck err = %v, want context.Canceled", err)
		}
		if time.Since(start) > 250*time.Millisecond {
			t.Fatalf("expected prompt cancel, took %v", time.Since(start))
		}
	})
}

func TestRelayConnWaitAckClosedCanceledAndRecovery(t *testing.T) {
	srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	var allow atomic.Bool
	go func() {
		buf := make([]byte, 256)
		for {
			n, addr, err := srv.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if isRegisterPacket(buf[:n], deskrelay.RoleMac) {
				if allow.Load() {
					srv.WriteToUDP(ackPacket(deskrelay.RoleMac), addr)
				} else {
					srv.WriteToUDP([]byte{'H', 'R', 'Y', '1', 0xC0 | deskrelay.RoleMac}, addr)
				}
			}
		}
	}()

	cli, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	tok := make([]byte, deskrelay.TokenLen)
	rc := NewRelayConn(cli, srv.LocalAddr().(*net.UDPAddr), deskrelay.RoleMac, tok, nil, 50*time.Millisecond)
	defer rc.Close()

	go func() {
		buf := make([]byte, 256)
		for {
			if _, _, err := rc.ReadFrom(buf); err != nil {
				return
			}
		}
	}()

	// 首轮被拒绝
	if err := rc.WaitAck(context.Background()); !errors.Is(err, ErrRelayDenied) {
		t.Fatalf("expected ErrRelayDenied, got %v", err)
	}
	// 放行后下一轮 keepalive 收到 ACK，WaitAck 应恢复返回 nil
	allow.Store(true)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if err := rc.WaitAck(context.Background()); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := rc.WaitAck(context.Background()); err != nil {
		t.Fatalf("expected recovery after ACK, got %v", err)
	}

	// 已取消 ctx 与已关闭连接须优先返回对应错误，而非缓存 ACK
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rc.WaitAck(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	rc.Close()
	if err := rc.WaitAck(context.Background()); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("expected net.ErrClosed after Close, got %v", err)
	}
}
