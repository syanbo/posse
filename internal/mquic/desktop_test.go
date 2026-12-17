package mquic

import (
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
)

// TestSharedServerTLSALPNAndMTLS 验证 MF-v2-2：
// 同一 QUIC 监听端口上，posse-mobile/1 无需客户端证书照常接入，posse-desktop/1 强制 Ed25519 mTLS 并支持并发多流。
func TestSharedServerTLSALPNAndMTLS(t *testing.T) {
	home := t.TempDir()
	srvID, err := LoadOrCreateDesktopIdentity(home)
	if err != nil {
		t.Fatalf("LoadOrCreateDesktopIdentity(srv): %v", err)
	}
	// 再次加载应复用持久化密钥且指纹一致
	srvID2, err := LoadOrCreateDesktopIdentity(home)
	if err != nil || srvID2.Fingerprint != srvID.Fingerprint {
		t.Fatalf("reloaded identity mismatch: %v vs %v (%v)", srvID2, srvID, err)
	}

	cliGood, err := NewDesktopIdentity()
	if err != nil {
		t.Fatal(err)
	}
	cliEvil, err := NewDesktopIdentity()
	if err != nil {
		t.Fatal(err)
	}
	mobileTLS, err := ServerTLS()
	if err != nil {
		t.Fatal(err)
	}

	sharedTLS := SharedServerTLS(mobileTLS.Certificates[0], &srvID.Cert, func(fp string) bool {
		return fp == cliGood.Fingerprint
	})

	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	tr := &quic.Transport{Conn: pc}
	ln, err := tr.Listen(sharedTLS, DesktopConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ln.Close()
		tr.Close()
		pc.Close()
	}()

	srvAddr := pc.LocalAddr().String()
	var acceptedDesktop atomic.Int32

	go func() {
		for {
			qc, err := ln.Accept(context.Background())
			if err != nil {
				return
			}
			proto := qc.ConnectionState().TLS.NegotiatedProtocol
			switch proto {
			case ALPN:
				go func(c *quic.Conn) {
					defer c.CloseWithError(0, "")
					mc, err := Accept(context.Background(), c)
					if err != nil {
						return
					}
					for {
						typ, msg, err := mc.Read()
						if err != nil {
							return
						}
						if err := mc.Write(typ, msg); err != nil {
							return
						}
					}
				}(qc)
			case DesktopALPN:
				acceptedDesktop.Add(1)
				go func(c *quic.Conn) {
					defer c.CloseWithError(0, "")
					for {
						st, err := c.AcceptStream(context.Background())
						if err != nil {
							return
						}
						go func(s *quic.Stream) {
							defer s.Close()
							_, _ = io.Copy(s, s)
						}(st)
					}
				}(qc)
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. 手机端（无客户端证书）经 posse-mobile/1 照常握手收发
	mc, err := Dial(ctx, srvAddr, nil)
	if err != nil {
		t.Fatalf("mobile Dial on shared listener failed: %v", err)
	}
	if err := mc.Write(Text, []byte("ping-mobile")); err != nil {
		t.Fatalf("mobile write: %v", err)
	}
	_, got, err := mc.Read()
	if err != nil || string(got) != "ping-mobile" {
		t.Fatalf("mobile echo = (%q, %v)", got, err)
	}
	mc.CloseNow()

	// 2. 未授权桌面公钥经 posse-desktop/1 必须被服务端 VerifyConnection 拒绝（TLS 1.3 客户端在发完 ClientCert 后即结束 Dial，服务端拒绝在首流或连接上下文体现）
	evilQC, evilTr, err := DialDesktop(ctx, srvAddr, DesktopClientTLS(cliEvil.Cert, srvID.Fingerprint), DesktopConfig())
	if err == nil {
		st, serr := evilQC.OpenStreamSync(ctx)
		if serr == nil {
			_, _ = st.Write([]byte("should-fail"))
			_ = st.Close()
			_, rerr := io.ReadAll(st)
			if rerr == nil {
				t.Fatal("unauthorized desktop client completed stream I/O")
			}
		}
		evilQC.CloseWithError(0, "")
		evilTr.Close()
	}
	if got := acceptedDesktop.Load(); got != 0 {
		t.Fatalf("server accepted %d unauthorized desktop connections, want 0", got)
	}

	// 3. 服务端指纹不匹配必须客户端拒连
	badSrvQC, badSrvTr, err := DialDesktop(ctx, srvAddr, DesktopClientTLS(cliGood.Cert, cliEvil.Fingerprint), DesktopConfig())
	if err == nil {
		badSrvQC.CloseWithError(0, "")
		badSrvTr.Close()
		t.Fatal("mismatched server fingerprint should be rejected by client")
	}

	// 4. 授权桌面端握手成功并支持 16 条并发双向流零队头阻塞回显
	qc, ctr, err := DialDesktop(ctx, srvAddr, DesktopClientTLS(cliGood.Cert, srvID.Fingerprint), DesktopConfig())
	if err != nil {
		t.Fatalf("authorized desktop DialDesktop failed: %v", err)
	}
	defer func() {
		qc.CloseWithError(0, "")
		ctr.Close()
	}()

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			st, err := qc.OpenStreamSync(ctx)
			if err != nil {
				t.Errorf("stream %d open: %v", idx, err)
				return
			}
			conn := StreamConn(qc, st)
			want := "stream-msg"
			if _, err := conn.Write([]byte(want)); err != nil {
				t.Errorf("stream %d write: %v", idx, err)
				return
			}
			_ = st.Close()
			reply, err := io.ReadAll(conn)
			if err != nil || string(reply) != want {
				t.Errorf("stream %d reply = (%q, %v), want %q", idx, reply, err, want)
			}
		}(i)
	}
	wg.Wait()
}
