package ioscond

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"howett.net/plist"
)

func TestResolvePreset(t *testing.T) {
	cases := []struct {
		in      string
		wantID  string
		wantPro string
		wantOff bool
		wantErr bool
	}{
		{"off", "off", "", true, false},
		{"NONE", "off", "", true, false},
		{"disable", "off", "", true, false},
		{"4g_weak", "4g_weak", "SlowNetworkDSL", false, false},
		{"dsl", "4g_weak", "SlowNetworkDSL", false, false},
		{"3g", "3g", "SlowNetwork3GAverage", false, false},
		{"edge", "edge", "SlowNetworkEdgeBad", false, false},
		{"2g", "2g", "SlowNetwork2GRural", false, false},
		{"jitter", "jitter", "SlowNetworkVeryBadNetwork", false, false},
		{"very_bad", "jitter", "SlowNetworkVeryBadNetwork", false, false},
		{"dns", "dns", "SlowNetworkHighLatencyDNS", false, false},
		{"high_latency_dns", "dns", "SlowNetworkHighLatencyDNS", false, false},
		{"offline", "offline", "SlowNetwork100PctLoss", false, false},
		{"100pct", "offline", "SlowNetwork100PctLoss", false, false},
		{"SlowNetwork3GAverage", "3g", "SlowNetwork3GAverage", false, false},
		{"SlowNetworkLTE", "SlowNetworkLTE", "SlowNetworkLTE", false, false},
		{"", "", "", false, true},
		{"bogus", "", "", false, true},
		{"SlowNetwork", "", "", false, true},
	}
	for _, tc := range cases {
		spec, isOff, err := ResolvePreset(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ResolvePreset(%q): expected error, got %+v", tc.in, spec)
			}
			continue
		}
		if err != nil {
			t.Errorf("ResolvePreset(%q): unexpected error: %v", tc.in, err)
			continue
		}
		if isOff != tc.wantOff || spec.ID != tc.wantID || spec.ProfileID != tc.wantPro {
			t.Errorf("ResolvePreset(%q) = (%+v, off=%v), want id=%q profile=%q off=%v",
				tc.in, spec, isOff, tc.wantID, tc.wantPro, tc.wantOff)
		}
	}
}

func TestParseProfileMetrics(t *testing.T) {
	lte := parseProfileMetrics("Name: Nominal LTE Scenario\nDownlink Bandwidth: 50 Mbps\nDownlink Latency: 50 ms\nDownlink Packet Loss Ratio: 0%\nUplink Bandwidth: 10 Mbps\nUplink Latency: 50 ms")
	if lte.DownKBps != 6250 || lte.UpKBps != 1250 || lte.LatencyMs != 50 || lte.DropPct != 0 || lte.Offline {
		t.Fatalf("unexpected LTE metrics: %+v", lte)
	}

	dns := parseProfileMetrics("Name: High Latency DNS Scenario\nDNS Delay: 3000 ms")
	if dns.DNSDelayMs != 3000 {
		t.Fatalf("unexpected DNS metrics: %+v", dns)
	}

	loss := parseProfileMetrics("Downlink Bandwidth: 0 Mbps\nDownlink Packet Loss Ratio: 100%")
	if !loss.Offline || loss.DropPct != 100 {
		t.Fatalf("unexpected 100%% loss metrics: %+v", loss)
	}
}

func TestTCPIP6ChecksumAndMSSOption(t *testing.T) {
	src := net.ParseIP("fd12:c884:4433::2").To16()
	dst := net.ParseIP("fd12:c884:4433::1").To16()
	tcp := make([]byte, 25) // 20B 头 + 5B 奇数长度载荷
	binary.BigEndian.PutUint16(tcp[0:2], 42001)
	binary.BigEndian.PutUint16(tcp[2:4], 54119)
	tcp[12] = 5 << 4
	tcp[13] = tcpPSH | tcpACK
	copy(tcp[20:], []byte("hello"))

	cs := tcpIPv6Checksum(src, dst, tcp)
	binary.BigEndian.PutUint16(tcp[16:18], cs)
	if verify := tcpIPv6Checksum(src, dst, tcp); verify != 0 {
		t.Fatalf("expected checksum verification == 0, got 0x%04x", verify)
	}

	if got := parseMSSOption([]byte{0x01, 0x01, 0x02, 0x04, 0x04, 0xC4, 0x00}); got != 1220 {
		t.Fatalf("parseMSSOption = %d, want 1220", got)
	}
	if got := parseMSSOption([]byte{0x02, 0x01}); got != 0 {
		t.Fatalf("parseMSSOption malformed = %d, want 0", got)
	}
}

func TestUV6StackHandshakeAndOOOData(t *testing.T) {
	clientSide, peerSide := net.Pipe()
	defer clientSide.Close()
	defer peerSide.Close()

	localIP := "fd00::2"
	remoteIP := "fd00::1"
	stack, err := newUV6Stack(clientSide, localIP, remoteIP, 1280)
	if err != nil {
		t.Fatalf("newUV6Stack: %v", err)
	}
	defer stack.Close()

	lip := net.ParseIP(localIP).To16()
	rip := net.ParseIP(remoteIP).To16()
	sendFromPeer := func(srcPort, dstPort uint16, seq, ack uint32, flags byte, opts, payload []byte) {
		hdrLen := 20 + len(opts)
		tcpLen := hdrLen + len(payload)
		pkt := make([]byte, 40+tcpLen)
		pkt[0] = 0x60
		binary.BigEndian.PutUint16(pkt[4:6], uint16(tcpLen))
		pkt[6] = 6
		pkt[7] = 64
		copy(pkt[8:24], rip)
		copy(pkt[24:40], lip)
		tcp := pkt[40:]
		binary.BigEndian.PutUint16(tcp[0:2], srcPort)
		binary.BigEndian.PutUint16(tcp[2:4], dstPort)
		binary.BigEndian.PutUint32(tcp[4:8], seq)
		binary.BigEndian.PutUint32(tcp[8:12], ack)
		tcp[12] = byte((hdrLen / 4) << 4)
		tcp[13] = flags
		binary.BigEndian.PutUint16(tcp[14:16], 65535)
		copy(tcp[20:], opts)
		copy(tcp[hdrLen:], payload)
		binary.BigEndian.PutUint16(tcp[16:18], tcpIPv6Checksum(rip, lip, tcp))
		_, _ = peerSide.Write(pkt)
	}
	readFromClient := func() (srcPort, dstPort uint16, seq, ack uint32, flags byte, payload []byte, err error) {
		hdr := make([]byte, 40)
		if _, err = io.ReadFull(peerSide, hdr); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(hdr[4:6]))
		body := make([]byte, n)
		if _, err = io.ReadFull(peerSide, body); err != nil {
			return
		}
		srcPort = binary.BigEndian.Uint16(body[0:2])
		dstPort = binary.BigEndian.Uint16(body[2:4])
		seq = binary.BigEndian.Uint32(body[4:8])
		ack = binary.BigEndian.Uint32(body[8:12])
		off := int(body[12]>>4) * 4
		flags = body[13]
		payload = body[off:]
		return
	}

	peerDone := make(chan error, 1)
	go func() {
		srcPort, dstPort, seq, _, flags, _, rerr := readFromClient()
		if rerr != nil {
			peerDone <- rerr
			return
		}
		if flags&tcpSYN == 0 || dstPort != 54119 {
			peerDone <- errors.New("expected SYN to 54119")
			return
		}
		// 回 SYN-ACK
		peerISN := uint32(1000)
		sendFromPeer(dstPort, srcPort, peerISN, seq+1, tcpSYN|tcpACK, []byte{0x02, 0x04, 0x04, 0xC4}, nil)
		// 读客户端握手 ACK
		_, _, _, _, ackFlags, _, rerr := readFromClient()
		if rerr != nil || ackFlags&tcpACK == 0 {
			peerDone <- errors.New("expected handshake ACK")
			return
		}
		// 读客户端数据 "ping"
		_, _, cSeq, _, _, data, rerr := readFromClient()
		if rerr != nil || string(data) != "ping" {
			peerDone <- errors.New("expected ping data")
			return
		}
		// 故意乱序回传 "world" 再回 "hello " + FIN，测试 OOO 重组与累计 ACK（net.Pipe 无缓冲，需交替读 ACK）
		sendFromPeer(dstPort, srcPort, peerISN+1+6, cSeq+4, tcpPSH|tcpACK, nil, []byte("world"))
		_, _, _, ack1, _, _, rerr := readFromClient()
		if rerr != nil || ack1 != peerISN+1 {
			peerDone <- errors.New("expected duplicate ACK for out-of-order segment")
			return
		}
		sendFromPeer(dstPort, srcPort, peerISN+1, cSeq+4, tcpPSH|tcpACK, nil, []byte("hello "))
		_, _, _, ack2, _, _, rerr := readFromClient()
		if rerr != nil || ack2 != peerISN+1+11 {
			peerDone <- errors.New("expected cumulative ACK after OOO gap filled")
			return
		}
		sendFromPeer(dstPort, srcPort, peerISN+1+11, cSeq+4, tcpFIN|tcpACK, nil, nil)
		_, _, _, ack3, _, _, rerr := readFromClient()
		if rerr != nil || ack3 != peerISN+1+12 {
			peerDone <- errors.New("expected FIN ACK")
			return
		}
		peerDone <- nil
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := stack.Dial(ctx, 54119)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != "hello world" {
		t.Fatalf("ReadAll = %q, want %q", string(got), "hello world")
	}
	if err := <-peerDone; err != nil {
		t.Fatalf("peer err: %v", err)
	}
}

func TestRemoteXPCEncodeDecodeRoundTrip(t *testing.T) {
	u := uuid.New()
	var buf bytes.Buffer
	in := map[string]any{
		"MessageType": "Handshake",
		"Flag":        true,
		"Signed":      int64(-42),
		"Unsigned":    uint64(999),
		"UUID":        u,
		"Nested": map[string]any{
			"Port": "54119",
		},
	}
	if err := xpcEncodeMsg(&buf, xpcFlagAlwaysSet, 7, in); err != nil {
		t.Fatalf("xpcEncodeMsg: %v", err)
	}
	if err := xpcEncodeMsg(&buf, xpcFlagInitHandshake, 8, nil); err != nil {
		t.Fatalf("xpcEncodeMsg empty: %v", err)
	}

	flags, out, err := xpcDecodeMsg(&buf)
	if err != nil {
		t.Fatalf("xpcDecodeMsg: %v", err)
	}
	if flags != xpcFlagAlwaysSet || out["MessageType"] != "Handshake" || out["Flag"] != true || out["Signed"] != int64(-42) || out["Unsigned"] != uint64(999) {
		t.Fatalf("decoded mismatch: flags=0x%x out=%+v", flags, out)
	}
	if out["UUID"] != u {
		t.Fatalf("UUID mismatch: got %v want %v", out["UUID"], u)
	}
	nested, _ := out["Nested"].(map[string]any)
	if nested["Port"] != "54119" {
		t.Fatalf("nested mismatch: %+v", nested)
	}

	flags2, out2, err := xpcDecodeMsg(&buf)
	if err != nil || flags2 != xpcFlagInitHandshake || out2 != nil {
		t.Fatalf("empty decode mismatch: flags=0x%x out=%v err=%v", flags2, out2, err)
	}
}

func TestNSArchiveAndDTXFragmentRoundTrip(t *testing.T) {
	// 1. NSKeyedArchiver 编解码回归
	wantObj := []any{
		map[string]any{
			"identifier": SlowNetworkConditionID,
			"name":       "Network Link",
			"isActive":   true,
			"profiles": []any{
				map[string]any{"identifier": "SlowNetwork3GAverage", "name": "3G"},
			},
		},
	}
	raw, err := nsArchiveBin(wantObj)
	if err != nil {
		t.Fatalf("nsArchiveBin: %v", err)
	}
	vals, err := nsUnarchive(raw)
	if err != nil || len(vals) != 1 {
		t.Fatalf("nsUnarchive: vals=%v err=%v", vals, err)
	}
	conds, err := decodeCondTypes(vals[0])
	if err != nil || len(conds) != 1 || conds[0].Identifier != SlowNetworkConditionID || len(conds[0].Profiles) != 1 {
		t.Fatalf("decodeCondTypes mismatch: %+v err=%v", conds, err)
	}

	// 2. DTX 客户端测试：单帧回复 + 多分片重组回复 + 错误回复 + 断连关闭信号
	clientConn, serverConn := net.Pipe()
	dtx := newDTXClient(clientConn)

	go func() {
		defer serverConn.Close()
		// Call 1: _requestChannelWithCode:identifier:
		req1, err := dtxReadOne(serverConn)
		if err != nil {
			return
		}
		_, _ = serverConn.Write(dtxEncode(req1.Identifier, 1, req1.ChannelCode, false, dtxTypeReturnPayload, nil, nil))

		// Call 2: availableConditionInducers -> 拆成 3 个分片返回（0 头片 + 2 数据片）
		req2, err := dtxReadOne(serverConn)
		if err != nil {
			return
		}
		fullBody := make([]byte, 16+len(raw))
		binary.LittleEndian.PutUint32(fullBody[0:4], dtxTypeReturnPayload)
		binary.LittleEndian.PutUint32(fullBody[4:8], 0)
		binary.LittleEndian.PutUint32(fullBody[8:12], uint32(len(raw)))
		copy(fullBody[16:], raw)

		mid := len(fullBody) / 2
		writeFrag := func(idx, total uint16, msgLen uint32, body []byte) {
			var hdr [32]byte
			binary.BigEndian.PutUint32(hdr[0:4], dtxMagic)
			binary.LittleEndian.PutUint32(hdr[4:8], 32)
			binary.LittleEndian.PutUint16(hdr[8:10], idx)
			binary.LittleEndian.PutUint16(hdr[10:12], total)
			binary.LittleEndian.PutUint32(hdr[12:16], msgLen)
			binary.LittleEndian.PutUint32(hdr[16:20], req2.Identifier)
			binary.LittleEndian.PutUint32(hdr[20:24], 1)
			binary.LittleEndian.PutUint32(hdr[24:28], req2.ChannelCode)
			_, _ = serverConn.Write(hdr[:])
			if len(body) > 0 {
				_, _ = serverConn.Write(body)
			}
		}
		writeFrag(0, 3, uint32(len(fullBody)), nil)
		writeFrag(1, 3, uint32(mid), fullBody[:mid])
		writeFrag(2, 3, uint32(len(fullBody)-mid), fullBody[mid:])

		// Call 3: 返回 DTX error 载荷
		req3, err := dtxReadOne(serverConn)
		if err != nil {
			return
		}
		errPayload, _ := nsArchiveBin(map[string]any{
			"NSUserInfo": map[string]any{"NSLocalizedDescription": "A condition is already active."},
		})
		_, _ = serverConn.Write(dtxEncode(req3.Identifier, 1, req3.ChannelCode, false, dtxTypeError, errPayload, nil))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := dtx.requestChannel(ctx, 1, conditionInducerChan); err != nil {
		t.Fatalf("requestChannel: %v", err)
	}
	sess := &dtxCondSession{dtx: dtx, ch: 1}
	gotConds, err := sess.List(ctx)
	if err != nil {
		t.Fatalf("List fragmented: %v", err)
	}
	if len(gotConds) != 1 || gotConds[0].Profiles[0].Identifier != "SlowNetwork3GAverage" {
		t.Fatalf("unexpected fragmented result: %+v", gotConds)
	}
	err = sess.Enable(ctx, SlowNetworkConditionID, "SlowNetwork3GAverage")
	if err == nil || !strings.Contains(err.Error(), "A condition is already active.") {
		t.Fatalf("expected formatted DTX error, got %v", err)
	}
	select {
	case <-dtx.Closed():
	case <-time.After(2 * time.Second):
		t.Fatal("expected dtx.Closed() to close after peer EOF")
	}
}

type mockCondSession struct {
	mu               sync.Mutex
	active           bool
	activeProfile    string
	disableCalls     int
	enableCalls      int
	failNextEnable   error
	failListOnCancel bool
	closed           chan struct{}
	closeOnce        sync.Once
}

func newMockCondSession() *mockCondSession {
	return &mockCondSession{closed: make(chan struct{})}
}

func (m *mockCondSession) List(ctx context.Context) ([]ConditionType, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failListOnCancel && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return []ConditionType{
		{
			Identifier:    SlowNetworkConditionID,
			Name:          "Network Link",
			IsActive:      m.active,
			ActiveProfile: m.activeProfile,
			Profiles: []ConditionProfile{
				{Identifier: "SlowNetwork3GAverage", Name: "3G Network - average"},
				{Identifier: "SlowNetwork100PctLoss", Name: "100% packet loss"},
				{
					Identifier:  "SlowNetworkLTE",
					Name:        "LTE Network",
					Description: "Downlink Bandwidth: 50 Mbps\nDownlink Latency: 50 ms\nUplink Bandwidth: 10 Mbps",
				},
			},
		},
	}, nil
}

func (m *mockCondSession) Enable(_ context.Context, conditionID, profileID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failNextEnable != nil {
		err := m.failNextEnable
		m.failNextEnable = nil
		return err
	}
	if conditionID != SlowNetworkConditionID {
		return errors.New("unexpected condition ID")
	}
	if m.active {
		return errors.New("A condition is already active.")
	}
	m.active = true
	m.activeProfile = profileID
	m.enableCalls++
	return nil
}

func (m *mockCondSession) Disable(_ context.Context, conditionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if conditionID != SlowNetworkConditionID {
		return errors.New("unexpected condition ID")
	}
	m.active = false
	m.activeProfile = ""
	m.disableCalls++
	return nil
}

func (m *mockCondSession) Closed() <-chan struct{} { return m.closed }
func (m *mockCondSession) Close() error {
	m.closeOnce.Do(func() { close(m.closed) })
	return nil
}

func TestManagerLifecycleAndAutoDisableBeforeSwitch(t *testing.T) {
	var (
		mu       sync.Mutex
		changes  []Status
		dials    atomic.Int32
		lastMock *mockCondSession
	)
	mgr := NewManager(func(_ string, st Status) {
		mu.Lock()
		changes = append(changes, st)
		mu.Unlock()
	})
	mgr.dial = func(_ context.Context, _ string) (condSession, error) {
		dials.Add(1)
		ms := newMockCondSession()
		mu.Lock()
		lastMock = ms
		mu.Unlock()
		return ms, nil
	}

	ctx := context.Background()
	udid := "00008120-000A084C01A1A01E"

	// 1. 从 UI 开启 3G
	st, err := mgr.Enable(ctx, udid, "3g", true)
	if err != nil {
		t.Fatalf("Enable 3g: %v", err)
	}
	if !st.Active || st.Preset != "3g" || st.ProfileID != "SlowNetwork3GAverage" || !st.FromUI || dials.Load() != 1 {
		t.Fatalf("unexpected 3g status: %+v dials=%d", st, dials.Load())
	}

	// 2. 直接切换到 offline：必须先自动 disable 再 enable，且复用同一条持久连接
	st, err = mgr.Enable(ctx, udid, "offline", true)
	if err != nil {
		t.Fatalf("Enable offline: %v", err)
	}
	if !st.Active || st.Preset != "offline" || !st.Offline || dials.Load() != 1 {
		t.Fatalf("unexpected offline status: %+v dials=%d", st, dials.Load())
	}
	if lastMock.disableCalls != 1 || lastMock.enableCalls != 2 {
		t.Fatalf("expected auto disable before switch: disable=%d enable=%d", lastMock.disableCalls, lastMock.enableCalls)
	}

	// 3. CLI 切到原生 SlowNetworkLTE（fromUI=false），校验 Description 指标解析
	st, err = mgr.Enable(ctx, udid, "SlowNetworkLTE", false)
	if err != nil {
		t.Fatalf("Enable SlowNetworkLTE: %v", err)
	}
	if st.FromUI || st.DownKBps != 6250 || st.UpKBps != 1250 || st.LatencyMs != 50 {
		t.Fatalf("unexpected LTE status: %+v", st)
	}

	// 4. 仅关闭 UI 发起的弱网（onlyIfFromUI=true）不得影响 CLI 开启的会话
	st, err = mgr.Disable(ctx, udid, true)
	if err != nil || !st.Active {
		t.Fatalf("onlyIfFromUI should keep CLI throttle active: st=%+v err=%v", st, err)
	}

	// 5. 模拟设备拔线：watcher 应自动清理并通知 Active=false
	_ = lastMock.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.Status(udid).Active {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if mgr.Status(udid).Active {
		t.Fatal("expected disconnect watcher to clear active status")
	}

	// 6. 重新从 UI 开启，再测试 onlyIfFromUI=true 正常关闭
	if _, err := mgr.Enable(ctx, udid, "3g", true); err != nil {
		t.Fatalf("re-Enable 3g: %v", err)
	}
	if dials.Load() != 2 {
		t.Fatalf("expected fresh dial after drop, got %d", dials.Load())
	}
	st, err = mgr.Disable(ctx, udid, true)
	if err != nil || st.Active || mgr.Status(udid).Active {
		t.Fatalf("onlyIfFromUI should stop UI throttle: st=%+v err=%v", st, err)
	}

	// 7. 切换预设时 Disable 成功但 Enable 失败，必须清理旧状态并通知 Active=false，避免 UI 停留在过期档位
	if _, err := mgr.Enable(ctx, udid, "3g", true); err != nil {
		t.Fatalf("Enable 3g before fail-switch: %v", err)
	}
	lastMock.mu.Lock()
	lastMock.failNextEnable = errors.New("simulated enable failure")
	lastMock.mu.Unlock()
	if _, err := mgr.Enable(ctx, udid, "offline", true); err == nil {
		t.Fatal("expected Enable offline to fail")
	}
	if mgr.Status(udid).Active {
		t.Fatal("stale Active=true left after Disable succeeded and Enable failed")
	}

	// 8. 只读 List 被 ctx 取消时，绝不得误杀活跃弱网会话
	if _, err := mgr.Enable(ctx, udid, "3g", true); err != nil {
		t.Fatalf("Enable 3g before canceled List: %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	lastMock.mu.Lock()
	lastMock.failListOnCancel = true
	lastMock.mu.Unlock()
	if _, err := mgr.List(cctx, udid); err == nil {
		t.Fatal("expected canceled List to return error")
	}
	if !mgr.Status(udid).Active {
		t.Fatal("canceled List must not evict live throttle session")
	}

	// 9. StopAll 清理
	mgr.StopAll(ctx)
	if mgr.Status(udid).Active {
		t.Fatal("StopAll should clear all active sessions")
	}
}

func TestEdgeSecurityAndProtocolRegressions(t *testing.T) {
	// 1. uv6Conn 收到 seq - rcvNxt == MinInt32 时不得因 -int32 溢出 panic
	c := &uv6Conn{
		state:  1,
		rcvNxt: 0x80000000,
		sndNxt: 100,
		sndUna: 100,
		ooo:    make(map[uint32][]byte),
	}
	c.readCond = sync.NewCond(&c.mu)
	c.writeCond = sync.NewCond(&c.mu)
	// 不传 stack，仅测试 diff == MinInt32 且无须 ACK 时安全路径：给假 stack 避免 sendTCP nil 解引用
	p1, p2 := net.Pipe()
	defer p1.Close()
	defer p2.Close()
	go func() { _, _ = io.Copy(io.Discard, p2) }()
	c.stack = &uv6Stack{rawConn: p1}
	c.handleSegment(0, 100, tcpACK, 65535, nil, []byte("abc"))
	// 收到超前 ACK（ack > sndNxt）不得推进 sndUna 造成 inFlight 无符号下溢
	c.handleSegment(c.rcvNxt, 999, tcpACK, 65535, nil, nil)
	if c.sndUna != 100 {
		t.Fatalf("out-of-range ACK advanced sndUna to %d", c.sndUna)
	}

	// 2. nsResolveUID 面对高位为 1 的恶意 $class UID 不得越界 panic
	rawBad, err := plist.Marshal(map[string]any{
		"$version":  100000,
		"$archiver": "NSKeyedArchiver",
		"$top":      map[string]any{"root": plist.UID(1)},
		"$objects": []any{
			"$null",
			map[string]any{"$class": plist.UID(math.MaxUint64), "k": "v"},
		},
	}, plist.BinaryFormat)
	if err != nil {
		t.Fatalf("marshal bad plist: %v", err)
	}
	if vals, err := nsUnarchive(rawBad); err != nil || len(vals) != 1 {
		t.Fatalf("nsUnarchive bad clsUID failed: vals=%v err=%v", vals, err)
	}

	// 3. MessageLength == 0 的合法 DTX 空帧不得报错断连
	var emptyMsg dtxMsg
	if err := dtxParseBody(&emptyMsg, nil); err != nil || emptyMsg.MessageType != dtxTypeAck {
		t.Fatalf("empty DTX body should parse as ACK: msg=%+v err=%v", emptyMsg, err)
	}
}
