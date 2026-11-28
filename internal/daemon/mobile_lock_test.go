package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"testing"

	"posse/internal/mobile"
	"posse/internal/rpc"
)

func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

func TestMobileLockGateAndFeatures(t *testing.T) {
	// 确认三个平台形态均宣告 mobile.pair.quic.v1
	for _, tc := range [][2]string{{"darwin", "full"}, {"darwin", "headless"}, {"linux", "headless"}} {
		if !slices.Contains(rpc.RemoteFeatures(tc[0], tc[1]), "mobile.pair.quic.v1") {
			t.Fatalf("RemoteFeatures(%q, %q) missing mobile.pair.quic.v1", tc[0], tc[1])
		}
	}

	home := t.TempDir()
	d := &Daemon{cfg: Config{Home: home}}
	m, err := mobile.New(home, mobileHost{d}, freeTCPPort(t))
	if err != nil {
		t.Fatal(err)
	}
	d.mobile = m
	defer m.Close()

	// 未拿到 possed.lock（mobileReady=false）时，写入口均必须拒绝并返回 CodeRestarting
	checkRestarting := func(name string, fn func() (any, error)) {
		t.Helper()
		_, err := fn()
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeRestarting {
			t.Fatalf("%s before lock = %v, want rpc.CodeRestarting", name, err)
		}
	}
	checkRestarting("mobile.pair", func() (any, error) {
		return d.mobilePair(context.Background(), json.RawMessage(`{"address":"127.0.0.1","dedicated":true,"includeQuic":true}`))
	})
	checkRestarting("mobile.rm", func() (any, error) {
		return d.mobileRm(context.Background(), json.RawMessage(`{"device":"x"}`))
	})
	checkRestarting("relay.set", func() (any, error) {
		return d.relaySet(context.Background(), json.RawMessage(`{"code":"bad"}`))
	})
	checkRestarting("relay.clear", func() (any, error) {
		return d.relayClear(context.Background(), nil)
	})

	// 拿到锁启动后应放行并支持 dedicated + includeQuic
	d.startMobile()
	// includeQuic:true 与 dedicated:false 必须报 CodeBadRequest
	if _, err := d.mobilePair(context.Background(), json.RawMessage(`{"address":"127.0.0.1","includeQuic":true}`)); err == nil {
		t.Fatal("expected bad_request for includeQuic without dedicated")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeBadRequest {
			t.Fatalf("includeQuic without dedicated err = %v, want CodeBadRequest", err)
		}
	}
	// 已取消 context 应保留 context.Canceled 以便 RPC 关停映射到 restarting
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.mobilePair(cctx, json.RawMessage(`{"address":"127.0.0.1","dedicated":true,"includeQuic":true}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled mobile.pair err = %v, want context.Canceled", err)
	}
	raw, err := d.mobilePair(context.Background(), json.RawMessage(`{"address":"127.0.0.1","dedicated":true,"includeQuic":true}`))
	if err != nil {
		t.Fatalf("mobile.pair after lock failed: %v", err)
	}
	info, ok := raw.(mobile.PairInfo)
	if !ok || info.Code == "" || info.PublicKey == "" || info.Quic == nil {
		t.Fatalf("unexpected mobile.pair result: %+v", raw)
	}
}
