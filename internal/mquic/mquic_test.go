package mquic

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
)

func TestTSConfigParams(t *testing.T) {
	cfg := TSConfig()
	if cfg.InitialPacketSize != 1200 {
		t.Fatalf("InitialPacketSize = %d, want 1200", cfg.InitialPacketSize)
	}
	if !cfg.DisablePathMTUDiscovery {
		t.Fatal("DisablePathMTUDiscovery should be true")
	}
	if cfg.KeepAlivePeriod != Config().KeepAlivePeriod {
		t.Fatalf("KeepAlivePeriod = %v, want %v", cfg.KeepAlivePeriod, Config().KeepAlivePeriod)
	}
}

func TestMobileAndDesktopConfigsAreIndependent(t *testing.T) {
	mob := MobileConfig()
	desk := DesktopConfig()
	if mob.MaxIdleTimeout != 30*time.Second || desk.MaxIdleTimeout != 30*time.Second {
		t.Fatalf("timeouts = (mobile=%v, desktop=%v), want both 30s", mob.MaxIdleTimeout, desk.MaxIdleTimeout)
	}
	if mob.KeepAlivePeriod != 10*time.Second || desk.KeepAlivePeriod != 10*time.Second {
		t.Fatalf("keepalives = (mobile=%v, desktop=%v), want both 10s", mob.KeepAlivePeriod, desk.KeepAlivePeriod)
	}
	if mob.MaxIncomingStreams != 0 || desk.MaxIncomingStreams != desktopMaxIncomingStreams {
		t.Fatalf("MaxIncomingStreams = (mobile=%d, desktop=%d)", mob.MaxIncomingStreams, desk.MaxIncomingStreams)
	}
	mob.MaxIdleTimeout = 90 * time.Second
	if freshDesk := DesktopConfig(); freshDesk.MaxIdleTimeout != 30*time.Second {
		t.Fatalf("mutating MobileConfig affected DesktopConfig: %v", freshDesk.MaxIdleTimeout)
	}
	k1 := DeriveStatelessResetKey([]byte("seed-a"))
	k2 := DeriveStatelessResetKey([]byte("seed-a"))
	k3 := DeriveStatelessResetKey([]byte("seed-b"))
	if *k1 != *k2 || *k1 == *k3 {
		t.Fatal("DeriveStatelessResetKey determinism/separation failed")
	}
}

func TestDialOverCustomPacketConn(t *testing.T) {
	tlsCfg, err := ServerTLS()
	if err != nil {
		t.Fatalf("ServerTLS: %v", err)
	}
	srvPC, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("ListenUDP server: %v", err)
	}
	defer srvPC.Close()
	tr := &quic.Transport{Conn: srvPC}
	defer tr.Close()
	ln, err := tr.Listen(tlsCfg, TSConfig())
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	srvErr := make(chan error, 1)
	go func() {
		qc, err := ln.Accept(ctx)
		if err != nil {
			srvErr <- err
			return
		}
		defer qc.CloseWithError(0, "")
		c, err := Accept(ctx, qc)
		if err != nil {
			srvErr <- err
			return
		}
		typ, msg, err := c.Read()
		if err != nil {
			srvErr <- err
			return
		}
		if err := c.Write(typ, append([]byte("echo:"), msg...)); err != nil {
			srvErr <- err
			return
		}
		srvErr <- nil
		<-qc.Context().Done()
	}()

	cliPC, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("ListenUDP client: %v", err)
	}
	c, err := DialOver(ctx, cliPC, srvPC.LocalAddr(), TSConfig())
	if err != nil {
		t.Fatalf("DialOver: %v", err)
	}
	defer c.CloseNow()

	if err := c.Write(Text, []byte("hello")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	typ, got, err := c.Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if typ != Text || string(got) != "echo:hello" {
		t.Fatalf("got (%d, %q), want (%d, %q)", typ, got, Text, "echo:hello")
	}
	if smoothed, latest, minRTT, ok := c.RTTStats(); !ok || smoothed <= 0 || latest <= 0 || minRTT <= 0 {
		t.Fatalf("RTTStats() = (%v, %v, %v, %v), want positive ok=true", smoothed, latest, minRTT, ok)
	}
	var nilConn *Conn
	if _, _, _, ok := nilConn.RTTStats(); ok {
		t.Fatal("nil Conn RTTStats() should return ok=false")
	}
	select {
	case err := <-srvErr:
		if err != nil {
			t.Fatalf("server err: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server goroutine")
	}
}
