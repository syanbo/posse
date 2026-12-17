package remote

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/quic-go/quic-go"

	"posse/internal/mquic"
)

func TestHostDirectValidationEqualAndConnHash(t *testing.T) {
	id, err := mquic.NewDesktopIdentity()
	if err != nil {
		t.Fatal(err)
	}
	// 纯 SSH 主机 ConnHash 与既有行为一致，且不受 WoL 缓存字段影响 SameConnection
	sshHost := Host{
		ID:     "h_ssh",
		Name:   "Mini",
		Target: "ddt@172.31.10.6",
		Port:   22,
	}
	if err := sshHost.Validate(); err != nil {
		t.Fatalf("sshHost.Validate: %v", err)
	}
	sshWithWoL := sshHost
	sshWithWoL.WoLMAC = "aa:bb:cc:dd:ee:ff"
	sshWithWoL.WoLSubnet = "172.31.10.0/24"
	if err := sshWithWoL.Validate(); err != nil {
		t.Fatalf("sshWithWoL.Validate: %v", err)
	}
	if !sshHost.SameConnection(sshWithWoL) {
		t.Fatal("WoL metadata change should not invalidate SameConnection")
	}
	if sshHost.Equal(sshWithWoL) {
		t.Fatal("Host.Equal must distinguish WoL metadata fields")
	}
	if sshHost.ConnHash() != sshWithWoL.ConnHash() {
		t.Fatal("SSH ConnHash must remain stable when only WoL metadata is cached")
	}

	// 直连主机无需 Target，必须具备合法指纹与至少一个直连地址
	directHost := Host{
		ID:              "h_direct",
		Name:            "Studio",
		Transport:       TransportDirect,
		PeerFingerprint: id.Fingerprint,
		DirectAddr:      "192.168.1.20:6788",
		TailscaleIP:     "100.64.0.10",
	}
	if err := directHost.Validate(); err != nil {
		t.Fatalf("directHost.Validate: %v", err)
	}
	if !directHost.Equal(directHost) {
		t.Fatal("directHost should equal itself")
	}
	changedFP := directHost
	changedFP.PeerFingerprint = strings.Repeat("a", 64)
	if directHost.SameConnection(changedFP) {
		t.Fatal("different fingerprint must not match SameConnection")
	}
	if directHost.ConnHash() == changedFP.ConnHash() {
		t.Fatal("different fingerprint must change ConnHash")
	}

	// 校验各类非法配置
	badCases := []struct {
		name string
		h    Host
	}{
		{"bad transport", Host{Name: "x", Target: "a", Transport: "udp"}},
		{"direct missing fp", Host{Name: "x", Transport: TransportDirect, DirectAddr: "127.0.0.1:6788"}},
		{"direct bad fp", Host{Name: "x", Transport: TransportDirect, PeerFingerprint: "not-hex", DirectAddr: "127.0.0.1:6788"}},
		{"direct missing addr", Host{Name: "x", Transport: TransportDirect, PeerFingerprint: id.Fingerprint}},
		{"bad direct addr", Host{Name: "x", Transport: TransportDirect, PeerFingerprint: id.Fingerprint, DirectAddr: "127.0.0.1"}},
		{"bad ts ip", Host{Name: "x", Transport: TransportDirect, PeerFingerprint: id.Fingerprint, TailscaleIP: "not-an-ip"}},
		{"bad wol mac", Host{Name: "x", Target: "a", WoLMAC: "zz:zz"}},
		{"bad wol subnet", Host{Name: "x", Target: "a", WoLSubnet: "192.168.1.1"}},
	}
	for _, tc := range badCases {
		if err := tc.h.Validate(); err == nil {
			t.Fatalf("case %q: expected validation error", tc.name)
		}
	}

	// SF-2A-R1：LAN 与 Tailscale 共用服务端 QUIC 端口，存在 DirectAddr 时优先复用其端口，避免残留 SSH 端口误拨。
	if got := directTailscalePort(Host{DirectAddr: "192.168.1.5:6788", Port: 2222}); got != 6788 {
		t.Fatalf("directTailscalePort(DirectAddr+stale SSH port) = %d, want 6788", got)
	}
	if got := directTailscalePort(Host{TailscaleIP: "100.64.0.9", Port: 6790}); got != 6790 {
		t.Fatalf("directTailscalePort(pure TS + custom port) = %d, want 6790", got)
	}
	if got := directTailscalePort(Host{TailscaleIP: "100.64.0.9"}); got != defaultDirectPort {
		t.Fatalf("directTailscalePort(default) = %d, want %d", got, defaultDirectPort)
	}
}

func TestTSProxyPacketConnFramingAndQUIC(t *testing.T) {
	srvID, err := mquic.NewDesktopIdentity()
	if err != nil {
		t.Fatal(err)
	}
	cliID, err := mquic.NewDesktopIdentity()
	if err != nil {
		t.Fatal(err)
	}
	srvPC, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer srvPC.Close()
	srvAddr := srvPC.LocalAddr().(*net.UDPAddr)

	srvTr := &quic.Transport{Conn: srvPC}
	defer srvTr.Close()
	srvTLS := mquic.SharedServerTLS(srvID.Cert, &srvID.Cert, func(fp string) bool {
		return fp == cliID.Fingerprint
	})
	ln, err := srvTr.Listen(srvTLS, mquic.DesktopTSConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	srvDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		qc, err := ln.Accept(ctx)
		if err != nil {
			srvDone <- err
			return
		}
		defer qc.CloseWithError(0, "done")
		st, err := qc.AcceptStream(ctx)
		if err != nil {
			srvDone <- err
			return
		}
		var buf [4]byte
		if _, err := io.ReadFull(st, buf[:]); err != nil {
			srvDone <- err
			return
		}
		_, err = st.Write([]byte("pong"))
		if err != nil {
			srvDone <- err
			return
		}
		_ = st.Close()
		<-qc.Context().Done()
		srvDone <- nil
	}()

	// 用本地 UDP socket + net.Pipe 模拟 direct.ts.udp 长度前缀桥接，验证真实 QUIC mTLS 握手与收发
	relayPC, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer relayPC.Close()
	cSide, sSide := net.Pipe()
	defer cSide.Close()
	defer sSide.Close()

	go func() {
		defer relayPC.Close()
		defer sSide.Close()
		var hdr [2]byte
		buf := make([]byte, 65535)
		for {
			if _, err := io.ReadFull(sSide, hdr[:]); err != nil {
				return
			}
			n := int(binary.BigEndian.Uint16(hdr[:]))
			if _, err := io.ReadFull(sSide, buf[:n]); err != nil {
				return
			}
			if _, err := relayPC.WriteToUDP(buf[:n], srvAddr); err != nil {
				return
			}
		}
	}()
	go func() {
		defer relayPC.Close()
		defer sSide.Close()
		buf := make([]byte, 2+65535)
		for {
			n, _, err := relayPC.ReadFromUDP(buf[2:])
			if err != nil {
				return
			}
			binary.BigEndian.PutUint16(buf[:2], uint16(n))
			if _, err := sSide.Write(buf[:2+n]); err != nil {
				return
			}
		}
	}()

	proxyPC := &tsProxyPacketConn{
		conn:   cSide,
		r:      bufio.NewReader(cSide),
		local:  relayPC.LocalAddr().(*net.UDPAddr),
		remote: srvAddr,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	qc, tr, err := mquic.DialDesktopOver(ctx, proxyPC, srvAddr, mquic.DesktopClientTLS(cliID.Cert, srvID.Fingerprint), mquic.DesktopTSConfig())
	if err != nil {
		t.Fatalf("DialDesktopOver(tsProxyPacketConn): %v", err)
	}
	defer tr.Close()
	defer qc.CloseWithError(0, "bye")

	st, err := qc.OpenStreamSync(ctx)
	if err != nil {
		t.Fatalf("OpenStreamSync: %v", err)
	}
	if _, err := st.Write([]byte("ping")); err != nil {
		t.Fatalf("write: %v", err)
	}
	var got [4]byte
	if _, err := io.ReadFull(st, got[:]); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got[:]) != "pong" {
		t.Fatalf("got %q, want pong", string(got[:]))
	}
	_ = qc.CloseWithError(0, "ok")
	if err := <-srvDone; err != nil {
		t.Fatalf("server: %v", err)
	}
}
