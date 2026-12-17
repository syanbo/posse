package remote

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestMDNSTXTEncodeDecodeAndPrivacy(t *testing.T) {
	anonID := NewAnonymousMDNSID()
	if !validAnonymousMDNSID(anonID) {
		t.Fatalf("generated invalid anonID: %q", anonID)
	}
	raw := encodeMDNSTXT(anonID)
	parsed := parseMDNSTXT(raw)
	if len(parsed) != 1 || parsed["id"] != anonID {
		t.Fatalf("parsed TXT = %+v, want only id=%s", parsed, anonID)
	}
	if _, err := StartMDNSAdvertiser(0, anonID); err == nil {
		t.Fatal("expected invalid port 0 to fail")
	}
	if _, err := StartMDNSAdvertiser(6788, "not-hex-id!"); err == nil {
		t.Fatal("expected non-hex anonID to fail")
	}
}

func TestMDNSRegisterBrowseResolveDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS DNS-SD live test")
	}
	anonID := NewAnonymousMDNSID()
	const testPort = 54321
	adv, err := StartMDNSAdvertiser(testPort, anonID)
	if err != nil {
		t.Fatalf("StartMDNSAdvertiser: %v", err)
	}
	defer adv.Close()

	// 在真实 macOS mDNSResponder 上验证匿名服务广播、浏览、解析端口与 TXT id（RFC 6762 新注册探测需 >=750ms）
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	services, err := BrowseMDNS(ctx)
	if err != nil {
		t.Fatalf("BrowseMDNS: %v", err)
	}
	var found *MDNSService
	for i := range services {
		if services[i].AnonID == anonID {
			found = &services[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("expected to discover registered anonymous mDNS service %s, got %+v", anonID, services)
	}
	if found.Port != testPort {
		t.Fatalf("resolved port = %d, want %d", found.Port, testPort)
	}
	if !strings.HasPrefix(found.Instance, "posse-") || !strings.Contains(found.Instance, anonID) {
		t.Fatalf("instance name must be anonymous posse-<id>, got %q", found.Instance)
	}
	if err := adv.Close(); err != nil {
		t.Fatalf("adv.Close: %v", err)
	}
}
