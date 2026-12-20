package procmem

import (
	"net"
	"os"
	"runtime"
	"slices"
	"testing"
)

func TestListeningPortsSelf(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("unsupported os")
	}
	ln4, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln4.Close()
	wantPort4 := uint16(ln4.Addr().(*net.TCPAddr).Port)

	ports := TreeListeningPorts(os.Getpid())
	idx := slices.IndexFunc(ports, func(p ListeningPort) bool { return p.Port == wantPort4 })
	if idx < 0 {
		t.Fatalf("expected port %d in %+v", wantPort4, ports)
	}
	if ports[idx].Addr != "127.0.0.1" {
		t.Fatalf("expected addr 127.0.0.1, got %+v", ports[idx])
	}
	if ports[idx].PID != os.Getpid() {
		t.Fatalf("expected pid %d, got %+v", os.Getpid(), ports[idx])
	}

	// 验证 IPv6 回环监听也能正确解析
	if ln6, err := net.Listen("tcp6", "[::1]:0"); err == nil {
		defer ln6.Close()
		wantPort6 := uint16(ln6.Addr().(*net.TCPAddr).Port)
		ports6 := TreeListeningPorts(os.Getpid())
		idx6 := slices.IndexFunc(ports6, func(p ListeningPort) bool { return p.Port == wantPort6 })
		if idx6 < 0 {
			t.Fatalf("expected ipv6 port %d in %+v", wantPort6, ports6)
		}
		if ports6[idx6].Addr != "::1" {
			t.Fatalf("expected addr ::1, got %+v", ports6[idx6])
		}
	}
}

func TestMatchProcNetTCP(t *testing.T) {
	sampleV4 := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 12345 1 0000000000000000 100 0 0 10 0
   1: 0100007F:1435 0100007F:C350 01 00000000:00000000 00:00000000 00000000  1000        0 99999 1 0000000000000000 100 0 0 10 0
`
	got := matchProcNetTCP([]byte(sampleV4), false, map[string]int{"12345": 42, "99999": 42})
	if len(got) != 1 || got[0].Port != 3000 || got[0].Addr != "127.0.0.1" || got[0].PID != 42 {
		t.Fatalf("unexpected ipv4 result: %+v", got)
	}

	sampleV6 := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000001000000:1A86 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 54321 1 0000000000000000 100 0 0 10 0
`
	got6 := matchProcNetTCP([]byte(sampleV6), true, map[string]int{"54321": 77})
	if len(got6) != 1 || got6[0].Port != 6790 || got6[0].Addr != "::1" || got6[0].PID != 77 {
		t.Fatalf("unexpected ipv6 result: %+v", got6)
	}
}

func TestDedupeListeningPortsPrefersLoopback(t *testing.T) {
	got := dedupeListeningPorts([]ListeningPort{
		{Port: 5173, PID: 10, Addr: "0.0.0.0", ProcName: "vite"},
		{Port: 3000, PID: 11, Addr: "0.0.0.0", ProcName: "node"},
		{Port: 3000, PID: 12, Addr: "127.0.0.1", ProcName: "node"},
	})
	if len(got) != 2 {
		t.Fatalf("expected 2 ports, got %+v", got)
	}
	if got[0].Port != 3000 || got[0].Addr != "127.0.0.1" || got[1].Port != 5173 {
		t.Fatalf("unexpected dedupe order/addr: %+v", got)
	}
}

func TestCleanPortProcNameAndInternalAgentPort(t *testing.T) {
	if cleanPortProcName("html>\")\n    def log_message(self): pass") {
		t.Fatal("multiline inline script should not pass cleanPortProcName")
	}
	if !cleanPortProcName("vite") || !cleanPortProcName("next-server") {
		t.Fatal("normal process names should pass cleanPortProcName")
	}
	if !IsInternalAgentPort(ListeningPort{Port: 62147, ProcName: "opencode"}) {
		t.Fatal("expected opencode ephemeral port to be filtered as internal")
	}
	if !IsInternalAgentPort(ListeningPort{Port: 60468, ProcName: "codex"}) {
		t.Fatal("expected codex ephemeral port to be filtered as internal")
	}
	if IsInternalAgentPort(ListeningPort{Port: 3000, ProcName: "opencode"}) {
		t.Fatal("non-ephemeral port 3000 should not be filtered")
	}
	if IsInternalAgentPort(ListeningPort{Port: 54321, ProcName: "python3"}) {
		t.Fatal("user python3 server should not be filtered")
	}
}
