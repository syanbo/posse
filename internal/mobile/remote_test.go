package mobile

import (
	"bytes"
	"context"
	"encoding/base64"
	"slices"
	"sync"
	"testing"
	"time"
)

type fakeRemoteHost struct {
	fakeHost
	mu          sync.Mutex
	hosts       []RemoteHostSummary
	lastHostID  string
	lastOwner   string
	lastReply   string
	canceledJob string
	jobs        map[string]string // jobID -> ownerKey
	acked       int
}

func (f *fakeRemoteHost) ListRemoteHosts(context.Context) ([]RemoteHostSummary, error) {
	return f.hosts, nil
}

func (f *fakeRemoteHost) StartRemotePair(ownerKey, deviceID, hostID string) (*RemotePairStream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.jobs == nil {
		f.jobs = map[string]string{}
	}
	f.lastHostID = hostID
	f.lastOwner = ownerKey
	jobID := "rp_1"
	f.jobs[jobID] = ownerKey
	ch := make(chan RemotePairEvent, 4)
	done := make(chan struct{})
	ch <- RemotePairEvent{Type: "started", JobID: jobID, HostID: hostID, HostName: "office"}
	ch <- RemotePairEvent{Type: "paired", JobID: jobID, HostID: hostID, HostName: "office", PairCode: "CODE123", Endpoint: RelayPlaceholderEndpoint}
	close(done)
	return &RemotePairStream{
		JobID:  jobID,
		Events: ch,
		Done:   done,
		AckTerminal: func() {
			f.mu.Lock()
			f.acked++
			f.mu.Unlock()
		},
		Detach: func() {},
	}, nil
}

func (f *fakeRemoteHost) AttachRemotePair(jobID, ownerKey string) (*RemotePairStream, error) {
	f.mu.Lock()
	owner, ok := f.jobs[jobID]
	f.mu.Unlock()
	if !ok || owner != ownerKey {
		return nil, ErrorfRemote("not_found", "remote pairing job not found")
	}
	ch := make(chan RemotePairEvent, 4)
	done := make(chan struct{})
	ch <- RemotePairEvent{Type: "started", JobID: jobID}
	ch <- RemotePairEvent{Type: "error", JobID: jobID, Code: "canceled", Message: "remote pairing cancelled"}
	close(done)
	return &RemotePairStream{
		JobID:       jobID,
		Events:      ch,
		Done:        done,
		AckTerminal: func() {},
		Detach:      func() {},
	}, nil
}

func (f *fakeRemoteHost) ReplyRemoteAuth(jobID, ownerKey, promptID string, accepted bool, answer string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.jobs[jobID] != ownerKey {
		return ErrorfRemote("not_found", "remote pairing job not found")
	}
	f.lastReply = jobID + ":" + promptID + ":" + answer
	return nil
}

func (f *fakeRemoteHost) CancelRemotePair(jobID, ownerKey string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.jobs[jobID] != ownerKey {
		return ErrorfRemote("not_found", "remote pairing job not found")
	}
	f.canceledJob = jobID
	return nil
}

func TestStatusAdvertisesRemoteCapability(t *testing.T) {
	// 无 RemoteHostProvider 时不宣告 posse.remote.v1 / remote
	srvNoRemote, err := New(t.TempDir(), &fakeHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	stNo := srvNoRemote.status()
	if caps, _ := stNo["capabilities"].([]string); slices.Contains(caps, "posse.remote.v1") {
		t.Fatalf("unexpected posse.remote.v1 without provider: %v", caps)
	}
	if hc, _ := stNo["hostCapabilities"].([]string); slices.Contains(hc, "remote") {
		t.Fatalf("unexpected remote hostCapability without provider: %v", hc)
	}

	// 提供 RemoteHostProvider 时在 capabilities 与 hostCapabilities 同时宣告
	srvRemote, err := New(t.TempDir(), &fakeRemoteHost{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	stYes := srvRemote.status()
	if caps, _ := stYes["capabilities"].([]string); !slices.Contains(caps, "posse.remote.v1") {
		t.Fatalf("expected posse.remote.v1 in capabilities, got %#v", stYes["capabilities"])
	}
	if hc, _ := stYes["hostCapabilities"].([]string); !slices.Contains(hc, "remote") {
		t.Fatalf("expected remote in hostCapabilities, got %#v", stYes["hostCapabilities"])
	}
}

func TestRemoteRPCGateDispatchAndAuthenticatedOwnerIsolation(t *testing.T) {
	pub1 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32))
	h := &fakeRemoteHost{
		hosts: []RemoteHostSummary{{ID: "h_1", Name: "office", Target: "dev@office.local", RemotePublicKey: pub1}},
	}
	srv, err := New(t.TempDir(), h, 0)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	defer srv.Close()

	pairA, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	pA := dialPhone(t, srv, pairA)

	// 配对第二台真实 E2EE 设备 B
	pairB, err := srv.Pair(true, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	pB := dialPhone(t, srv, pairB)

	// 未声明 posse.remote.v1 前必须拒绝
	m := pA.next(pA.call("posse.remote.list", map[string]any{}))
	if m["ok"] != false {
		t.Fatalf("expected rejection without capability, got %v", m)
	}

	// 两台不同设备故意上报相同的客户端自报 phone.id，验证服务端绝不以此冒充归属
	for _, p := range []*phone{pA, pB} {
		res := p.next(p.call("runtime.clientCapabilities.update", map[string]any{
			"client": "posse-flutter", "version": 1,
			"capabilities": []string{"posse.remote.v1"}, "locale": "zh-Hans",
			"phone": map[string]any{"id": "shared-spoofed-install-id", "name": "iPhone"},
		}))
		if res["ok"] != true {
			t.Fatalf("capabilities update failed: %v", res)
		}
	}

	// 严格参数校验：拒绝未知字段
	bad := pA.next(pA.call("posse.remote.list", map[string]any{"extra": 1}))
	if bad["ok"] != false {
		t.Fatalf("expected bad_params on unknown field, got %v", bad)
	}

	listRes := pA.next(pA.call("posse.remote.list", map[string]any{}))
	if listRes["ok"] != true {
		t.Fatalf("posse.remote.list failed: %v", listRes)
	}

	// 设备 A 发起配对流：严格按 [started, paired] 到达并触发 AckTerminal
	pairID := pA.call("posse.remote.pair", map[string]any{"hostId": "h_1"})
	ev1 := pA.next(pairID)
	ev2 := pA.next(pairID)
	f1, _ := ev1["result"].(map[string]any)
	f2, _ := ev2["result"].(map[string]any)
	if f1["type"] != "started" || f2["type"] != "paired" || f2["pairCode"] != "CODE123" || h.lastHostID != "h_1" {
		t.Fatalf("unexpected stream frames: f1=%v f2=%v host=%q", f1, f2, h.lastHostID)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		acked := h.acked
		h.mu.Unlock()
		if acked == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.mu.Lock()
	if h.acked != 1 {
		h.mu.Unlock()
		t.Fatalf("expected AckTerminal called once after paired sent, got %d", h.acked)
	}
	h.mu.Unlock()

	// 设备 B 即使伪造相同 phone.id，也绝不能 attach / authReply / cancel 设备 A 的作业
	if r := pB.next(pB.call("posse.remote.attach", map[string]any{"jobId": "rp_1"})); r["ok"] != false {
		t.Fatalf("device B with same phone.id must not attach device A job: %v", r)
	}
	if r := pB.next(pB.call("posse.remote.authReply", map[string]any{"jobId": "rp_1", "promptId": "pr_1", "accepted": true, "answer": "pw"})); r["ok"] != false {
		t.Fatalf("device B with same phone.id must not authReply device A job: %v", r)
	}
	if r := pB.next(pB.call("posse.remote.cancel", map[string]any{"jobId": "rp_1"})); r["ok"] != false {
		t.Fatalf("device B with same phone.id must not cancel device A job: %v", r)
	}

	// 设备 A 自己可正常 authReply / cancel / attach（且错误帧按 zh-Hans 翻译）
	rep := pA.next(pA.call("posse.remote.authReply", map[string]any{"jobId": "rp_1", "promptId": "pr_1", "accepted": true, "answer": "pw"}))
	if rep["ok"] != true || h.lastReply != "rp_1:pr_1:pw" {
		t.Fatalf("authReply failed: %v %q", rep, h.lastReply)
	}
	can := pA.next(pA.call("posse.remote.cancel", map[string]any{"jobId": "rp_1"}))
	if can["ok"] != true || h.canceledJob != "rp_1" {
		t.Fatalf("cancel failed: %v %q", can, h.canceledJob)
	}
	attID := pA.call("posse.remote.attach", map[string]any{"jobId": "rp_1"})
	a1 := pA.next(attID)
	a2 := pA.next(attID)
	af1, _ := a1["result"].(map[string]any)
	af2, _ := a2["result"].(map[string]any)
	if af1["type"] != "started" || af2["type"] != "error" || af2["message"] != "已取消远程主机接入" {
		t.Fatalf("unexpected attach frames: %v %v", af1, af2)
	}
}
