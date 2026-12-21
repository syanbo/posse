package desk

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"posse/internal/deskrelay"
)

var updateGolden = flag.Bool("update", false, "重新生成 testdata/desk/golden_vectors.json")

type goldenVectors struct {
	Version        int                  `json:"version"`
	HKDFKeys       goldenHKDF           `json:"hkdf_keys"`
	AEADPackets    goldenAEAD           `json:"aead_packets"`
	InputWire      goldenInputWire      `json:"input_wire"`
	VideoPacketize goldenVideoPacketize `json:"video_packetize"`
	ParityFEC      goldenParityFEC      `json:"parity_fec"`
	ControlPackets goldenControlPackets `json:"control_packets"`
	RelayHRY1      goldenRelayHRY1      `json:"relay_hry1"`
	ReplayWindow   []goldenReplayStep   `json:"replay_window"`
	ReceiverTrace  []goldenTrace        `json:"receiver_trace"`
}

type goldenHKDF struct {
	MacSendKey string `json:"mac_send_key"`
	MacRecvKey string `json:"mac_recv_key"`
	Nonce      string `json:"nonce"`
	ToMobile   string `json:"to_mobile"`
	ToMac      string `json:"to_mac"`
}

type goldenAEAD struct {
	ToMobileKey string              `json:"to_mobile_key"`
	ToMacKey    string              `json:"to_mac_key"`
	Valid       []goldenAEADValid   `json:"valid"`
	Invalid     []goldenAEADInvalid `json:"invalid"`
}

type goldenAEADValid struct {
	Name       string `json:"name"`
	Dir        int    `json:"dir"`
	Kind       int    `json:"kind"`
	CounterHex string `json:"counter_hex"`
	Plain      string `json:"plain"`
	Packet     string `json:"packet"`
}

type goldenAEADInvalid struct {
	Name   string `json:"name"`
	Dir    int    `json:"dir"`
	Packet string `json:"packet"`
}

type goldenInputWire struct {
	Valid   []goldenInputValid   `json:"valid"`
	Invalid []goldenInputInvalid `json:"invalid"`
}

type goldenInputValid struct {
	Name   string             `json:"name"`
	Events []goldenInputEvent `json:"events"`
	Wire   string             `json:"wire"`
}

type goldenInputEvent struct {
	Kind   int    `json:"kind"`
	Seq    uint32 `json:"seq,omitempty"`
	X      uint16 `json:"x,omitempty"`
	Y      uint16 `json:"y,omitempty"`
	Button int    `json:"button,omitempty"`
	Clicks int    `json:"clicks,omitempty"`
	DX     int16  `json:"dx,omitempty"`
	DY     int16  `json:"dy,omitempty"`
	HID    uint16 `json:"hid,omitempty"`
	Mods   int    `json:"mods,omitempty"`
	Text   string `json:"text,omitempty"`
}

type goldenInputInvalid struct {
	Name string `json:"name"`
	Wire string `json:"wire"`
}

type goldenVideoPacketize struct {
	HEVC        []goldenVideoCase    `json:"hevc"`
	HEVCInvalid []goldenVideoInvalid `json:"hevc_invalid"`
	H264        []goldenVideoH264    `json:"h264"`
}

type goldenVideoCase struct {
	Name            string   `json:"name"`
	FrameNumber     uint64   `json:"frame_number"`
	CaptureUnixNano string   `json:"capture_unix_nano"`
	Keyframe        bool     `json:"keyframe"`
	LTR             bool     `json:"ltr"`
	Recovery        bool     `json:"recovery"`
	Seq0            uint16   `json:"seq0"`
	ExpectedNALs    []string `json:"expected_nals"`
	Packets         []string `json:"packets"`
}

type goldenVideoInvalid struct {
	Name    string   `json:"name"`
	Packets []string `json:"packets"`
}

type goldenVideoH264 struct {
	Name            string   `json:"name"`
	FrameNumber     uint64   `json:"frame_number"`
	CaptureUnixNano string   `json:"capture_unix_nano"`
	Keyframe        bool     `json:"keyframe"`
	Seq0            uint16   `json:"seq0"`
	AnnexB          string   `json:"annex_b"`
	Packets         []string `json:"packets"`
}

type goldenParityFEC struct {
	BaseSeq      uint16   `json:"base_seq"`
	PrimePacket  string   `json:"prime_packet"`
	VideoPackets []string `json:"video_packets"`
	ParityPlain  string   `json:"parity_plain"`
	DropIndices  []int    `json:"drop_indices"`
}

type goldenControlPackets struct {
	Reports         []goldenReportCase `json:"reports"`
	Beats           []goldenBeatCase   `json:"beats"`
	Tail            goldenTailCase     `json:"tail"`
	Nack            goldenNackCase     `json:"nack"`
	KeyframeRefresh goldenRefreshCase  `json:"keyframe_refresh"`
}

type goldenReportCase struct {
	Name     string `json:"name"`
	Highest  uint64 `json:"highest"`
	Loss     uint32 `json:"loss"`
	Packets  uint32 `json:"packets"`
	HasQueue bool   `json:"has_queue"`
	QueueUs  uint64 `json:"queue_us"`
	GapUs    uint32 `json:"gap_us"`
	MonoUs   string `json:"mono_us"`
	AckFrame uint64 `json:"ack_frame"`
	Plain    string `json:"plain"`
}

type goldenBeatCase struct {
	Name       string `json:"name"`
	Timestamp  string `json:"timestamp"`
	InputAck   uint64 `json:"input_ack"`
	HasEcho    bool   `json:"has_echo"`
	EchoMonoUs string `json:"echo_mono_us,omitempty"`
	HoldUs     uint32 `json:"hold_us,omitempty"`
	Plain      string `json:"plain"`
}

type goldenTailCase struct {
	LastSeq uint16 `json:"last_seq"`
	Plain   string `json:"plain"`
}

type goldenNackCase struct {
	Seqs  []uint16 `json:"seqs"`
	Plain string   `json:"plain"`
}

type goldenRefreshCase struct {
	RTTMs int    `json:"rtt_ms"`
	Plain string `json:"plain"`
}

type goldenRelayHRY1 struct {
	Token             string                `json:"token"`
	RegisterMac       string                `json:"register_mac"`
	RegisterPhone     string                `json:"register_phone"`
	Probe             string                `json:"probe"`
	Punch             string                `json:"punch"`
	ProbeReplyV4      goldenRelayProbeReply `json:"probe_reply_v4"`
	ProbeReplyV6      goldenRelayProbeReply `json:"probe_reply_v6"`
	ProbeReplyInvalid []string              `json:"probe_reply_invalid"`
}

type goldenRelayProbeReply struct {
	Packet string `json:"packet"`
	Addr   string `json:"addr"`
}

type goldenReplayStep struct {
	CounterHex string `json:"counter_hex"`
	Accept     bool   `json:"accept"`
}

type goldenTrace struct {
	Name   string            `json:"name"`
	Nack   bool              `json:"nack"`
	Steps  []goldenTraceStep `json:"steps"`
	Expect goldenTraceExpect `json:"expect"`
}

type goldenTraceStep struct {
	Op     string  `json:"op"`
	T      float64 `json:"t"`
	MonoUs string  `json:"mono_us,omitempty"`
	Plain  string  `json:"plain,omitempty"`
}

type goldenTraceExpect struct {
	DeliveredFrames []uint64 `json:"delivered_frames"`
	LossTotal       int      `json:"loss_total"`
	ParityRecovered int      `json:"parity_recovered"`
	Recoveries      int      `json:"recoveries"`
	LTRRecoveries   int      `json:"ltr_recoveries"`
	NackCount       int      `json:"nack_count"`
	RefreshCount    int      `json:"refresh_count"`
}

func makePattern(n int, seed byte) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = seed + byte(i*17+i/7)
	}
	return out
}

func makeHEVCNAL(nalType byte, bodyLen int, seed byte) []byte {
	out := make([]byte, 2+bodyLen)
	out[0] = (nalType & 0x3f) << 1
	out[1] = 0x01
	copy(out[2:], makePattern(bodyLen, seed))
	return out
}

func makeH264NAL(nalType byte, bodyLen int, seed byte) []byte {
	out := make([]byte, 1+bodyLen)
	out[0] = 0x60 | (nalType & 0x1f)
	copy(out[1:], makePattern(bodyLen, seed))
	return out
}

func joinAnnexB(nals ...[]byte) []byte {
	var out []byte
	for _, nal := range nals {
		out = append(out, 0, 0, 0, 1)
		out = append(out, nal...)
	}
	return out
}

func hexList(items [][]byte) []string {
	out := make([]string, len(items))
	for i, b := range items {
		out[i] = hex.EncodeToString(b)
	}
	return out
}

func u64Hex(v uint64) string {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	return hex.EncodeToString(b[:])
}

func buildGoldenVectors(t *testing.T) goldenVectors {
	t.Helper()

	// 1. HKDF 64B IKM (Go: sendKey || recvKey; Dart: recvKey || sendKey)
	macSendKey := makePattern(32, 0x11)
	macRecvKey := makePattern(32, 0x55)
	nonce := makePattern(16, 0xa0)
	secret := append(append([]byte{}, macSendKey...), macRecvKey...)
	toMobile, toMac, err := DeriveKeys(secret, nonce)
	if err != nil {
		t.Fatalf("DeriveKeys: %v", err)
	}

	// 2. AEAD packets (all real kinds + boundary cases + reject cases)
	aeadToMobile, err := NewAEAD(toMobile)
	if err != nil {
		t.Fatalf("NewAEAD toMobile: %v", err)
	}
	aeadToMac, err := NewAEAD(toMac)
	if err != nil {
		t.Fatalf("NewAEAD toMac: %v", err)
	}
	sealCase := func(name string, dir, kind byte, counter uint64, plain []byte) goldenAEADValid {
		aead := aeadToMac
		if dir == DirToMobile {
			aead = aeadToMobile
		}
		pkt, err := Seal(aead, dir, kind, counter, plain)
		if err != nil {
			t.Fatalf("Seal %s: %v", name, err)
		}
		return goldenAEADValid{
			Name:       name,
			Dir:        int(dir),
			Kind:       int(kind),
			CounterHex: u64Hex(counter),
			Plain:      hex.EncodeToString(plain),
			Packet:     hex.EncodeToString(pkt),
		}
	}

	sampleVideoPlain := Packetize(Frame{
		Keyframe:        true,
		Number:          1,
		CaptureUnixNano: 1700000000123456789,
		Payload:         joinAnnexB(makeHEVCNAL(19, 24, 0x30)),
	}, 1, CodecHEVC)[0]
	sampleReport := encodeReportBytes(42, 1, 100, true, 12345, 16667, 9876543210, 7)
	sampleInput, err := EncodeInput([]Event{{Kind: EventMove, X: 1000, Y: 2000}})
	if err != nil {
		t.Fatalf("EncodeInput sample: %v", err)
	}
	sampleBeat := encodeBeatBytes(1700000000123456789, 12, true, 9876543210, 420)
	sampleTail := []byte{0x12, 0x34}
	sampleParity := BuildParity(1, [][]byte{sampleVideoPlain})
	maxPlain := makePattern(PacketLimit-(1+8+16), 0x77)

	validAEAD := []goldenAEADValid{
		sealCase("hello_empty_25b", DirToMac, PacketHello, 1, nil),
		sealCase("report_to_mac", DirToMac, PacketReport, 2, sampleReport),
		sealCase("input_to_mac", DirToMac, PacketInput, 3, sampleInput),
		sealCase("keyframe_refresh_to_mac", DirToMac, PacketKeyframe, 4, []byte{1, 0x00, 0x55}),
		sealCase("nack_to_mac", DirToMac, PacketNack, 5, []byte{0xff, 0xff, 0x00, 0x00}),
		sealCase("video_to_mobile", DirToMobile, PacketVideo, 10, sampleVideoPlain),
		sealCase("beat_to_mobile", DirToMobile, PacketBeat, 11, sampleBeat),
		sealCase("tail_to_mobile", DirToMobile, PacketTail, 12, sampleTail),
		sealCase("parity_to_mobile", DirToMobile, PacketParity, 13, sampleParity),
		sealCase("max_limit_1200b", DirToMobile, PacketVideo, 14, maxPlain),
		sealCase("counter_high_bit_u64", DirToMobile, PacketBeat, 0x8000000000000001, sampleBeat),
	}

	baseGood, _ := hex.DecodeString(validAEAD[5].Packet)
	tamperedBit := append([]byte{}, baseGood...)
	tamperedBit[len(tamperedBit)-1] ^= 0x01
	tamperedKind := append([]byte{}, baseGood...)
	tamperedKind[0] = PacketBeat
	oversized := make([]byte, PacketLimit+1)
	copy(oversized, baseGood)
	shortPkt := make([]byte, 24)
	invalidAEAD := []goldenAEADInvalid{
		{Name: "short_24b", Dir: int(DirToMobile), Packet: hex.EncodeToString(shortPkt)},
		{Name: "oversized_1201b", Dir: int(DirToMobile), Packet: hex.EncodeToString(oversized)},
		{Name: "tampered_tag_1bit", Dir: int(DirToMobile), Packet: hex.EncodeToString(tamperedBit)},
		{Name: "tampered_kind_aad", Dir: int(DirToMobile), Packet: hex.EncodeToString(tamperedKind)},
		{Name: "wrong_direction", Dir: int(DirToMac), Packet: hex.EncodeToString(baseGood)},
	}

	// 3. Input wire (8 event kinds + invalid inputs)
	inputEventsAll := []Event{
		{Kind: EventMove, X: 12345, Y: 54321},
		{Kind: EventDown, Seq: 1, Button: ButtonLeft, Clicks: 2, X: 100, Y: 200},
		{Kind: EventUp, Seq: 2, Button: ButtonRight, Clicks: 1, X: 100, Y: 200},
		{Kind: EventScroll, Seq: 3, DX: -128, DY: -4096},
		{Kind: EventKeyDown, Seq: 4, HID: 0x04, Mods: ModLGUI},
		{Kind: EventKeyUp, Seq: 5, HID: 0x04, Mods: 0},
		{Kind: EventText, Seq: 6, Mods: 0, Text: "你好Posse🚀"},
		{Kind: EventPassword, Seq: 7, Text: "P@ssw0rd!中文"},
	}
	wireAll, err := EncodeInput(inputEventsAll)
	if err != nil {
		t.Fatalf("EncodeInput all: %v", err)
	}
	wireEmpty, err := EncodeInput(nil)
	if err != nil {
		t.Fatalf("EncodeInput empty: %v", err)
	}
	toGoldenEvents := func(evs []Event) []goldenInputEvent {
		out := make([]goldenInputEvent, len(evs))
		for i, ev := range evs {
			out[i] = goldenInputEvent{
				Kind:   int(ev.Kind),
				Seq:    ev.Seq,
				X:      ev.X,
				Y:      ev.Y,
				Button: int(ev.Button),
				Clicks: int(ev.Clicks),
				DX:     ev.DX,
				DY:     ev.DY,
				HID:    ev.HID,
				Mods:   int(ev.Mods),
				Text:   ev.Text,
			}
		}
		return out
	}
	invalidInputs := []goldenInputInvalid{
		{Name: "empty", Wire: ""},
		{Name: "short_header", Wire: "01"},
		{Name: "bad_version", Wire: "0200"},
		{Name: "truncated_move", Wire: "0101010102"},
		{Name: "trailing_byte", Wire: hex.EncodeToString(append(append([]byte{}, wireEmpty...), 0x00))},
		{Name: "unknown_kind", Wire: "01017f0000"},
		{Name: "invalid_utf8_text", Wire: "01010701000000000200fffe"},
		{Name: "invalid_utf8_password", Wire: "010108010000000200fffe"},
	}

	// 4. Video packetize (HEVC FU 49 + room/room+1 + seq wrap + ts wrap + flags + H264 FU-A)
	room := PacketLimit - (1 + 8 + 16) - parityHeaderSize - videoPrefix - 12 // 1140
	vps := makeHEVCNAL(32, 16, 0x10)
	sps := makeHEVCNAL(33, 24, 0x20)
	pps := makeHEVCNAL(34, 12, 0x30)
	idr := makeHEVCNAL(19, 120, 0x40)
	fKey := Frame{
		Keyframe:        true,
		LTR:             true,
		Number:          2863312, // ts = 2863312 * 90000 / 60 = 4294968000 -> uint32 回绕
		CaptureUnixNano: 1700000000123456789,
		Payload:         joinAnnexB(vps, sps, pps, idr),
	}
	fKeyPkts := Packetize(fKey, 0xffff, CodecHEVC)

	exactRoomNAL := makeHEVCNAL(1, room-2, 0x51) // len == room (1140) -> 单 NAL 不分片
	fExact := Frame{
		Number:          2863313,
		CaptureUnixNano: 1700000000140000000,
		Payload:         joinAnnexB(exactRoomNAL),
	}
	fExactPkts := Packetize(fExact, 100, CodecHEVC)

	roomPlusOneNAL := makeHEVCNAL(1, room-1, 0x62) // len == room + 1 (1141) -> 2 个 FU type 49
	fPlusOne := Frame{
		Number:          2863314,
		CaptureUnixNano: 1700000000156000000,
		Payload:         joinAnnexB(roomPlusOneNAL),
	}
	fPlusOnePkts := Packetize(fPlusOne, 200, CodecHEVC)

	bigRecoveryNAL := makeHEVCNAL(1, room*2+200, 0x73) // 3 个 FU type 49（首/中/尾）
	fRecovery := Frame{
		Recovery:        true,
		Number:          2863315,
		CaptureUnixNano: 1700000000173000000,
		Payload:         joinAnnexB(bigRecoveryNAL),
	}
	fRecoveryPkts := Packetize(fRecovery, 0xfffe, CodecHEVC)

	// 残缺 FU（缺 Start 位，应被拆包器判残缺返回 nil）
	fuMissingStart := append([]byte{}, fPlusOnePkts[1]...)
	fuMissingStart[0] |= 0x08

	// H.264 FU-A（room 与 room+1）
	h264Exact := joinAnnexB(makeH264NAL(5, room-1, 0x81))
	h264ExactPkts := Packetize(Frame{Keyframe: true, Number: 10, CaptureUnixNano: 1700000000000000000, Payload: h264Exact}, 50, CodecH264)
	h264PlusOne := joinAnnexB(makeH264NAL(1, room, 0x91))
	h264PlusOnePkts := Packetize(Frame{Number: 11, CaptureUnixNano: 1700000000016666666, Payload: h264PlusOne}, 60, CodecH264)

	// 5. Parity FEC（不等长 4 包 + seq 0xFFFE 回绕，逐个验证丢最短/中间/最长单包还原；带前置 prime 包将 expect 锚定在 0xFFFE）
	fecPrime := Packetize(Frame{Keyframe: true, Number: 99, CaptureUnixNano: 1700000000980000000, Payload: joinAnnexB(makeHEVCNAL(19, 32, 0x09))}, 0xfffd, CodecHEVC)[0]
	fecPkts := [][]byte{
		Packetize(Frame{Number: 100, CaptureUnixNano: 1700000001000000000, Payload: joinAnnexB(makeHEVCNAL(1, 20, 0x11))}, 0xfffe, CodecHEVC)[0],
		Packetize(Frame{Number: 101, CaptureUnixNano: 1700000001016000000, Payload: joinAnnexB(makeHEVCNAL(1, 180, 0x22))}, 0xffff, CodecHEVC)[0],
		Packetize(Frame{Number: 102, CaptureUnixNano: 1700000001033000000, Payload: joinAnnexB(makeHEVCNAL(1, 512, 0x33))}, 0x0000, CodecHEVC)[0],
		Packetize(Frame{Number: 103, CaptureUnixNano: 1700000001050000000, Payload: joinAnnexB(makeHEVCNAL(1, 95, 0x44))}, 0x0001, CodecHEVC)[0],
	}
	fecParity := BuildParity(0xfffe, fecPkts)

	// 6. Control packets
	ctrlReports := []goldenReportCase{
		{
			Name: "with_queue_and_ack", Highest: 1024, Loss: 3, Packets: 120,
			HasQueue: true, QueueUs: 18500, GapUs: 16667, MonoUs: "9876543210", AckFrame: 55,
			Plain: hex.EncodeToString(encodeReportBytes(1024, 3, 120, true, 18500, 16667, 9876543210, 55)),
		},
		{
			Name: "without_queue", Highest: 65535, Loss: 0, Packets: 0,
			HasQueue: false, QueueUs: 0, GapUs: 0, MonoUs: "123456", AckFrame: 0,
			Plain: hex.EncodeToString(encodeReportBytes(65535, 0, 0, false, 0, 0, 123456, 0)),
		},
	}
	ctrlBeats := []goldenBeatCase{
		{
			Name: "legacy_16b", Timestamp: "1700000000000000000", InputAck: 77, HasEcho: false,
			Plain: hex.EncodeToString(encodeBeatBytes(1700000000000000000, 77, false, 0, 0)),
		},
		{
			Name: "extended_28b", Timestamp: "1700000000999000111", InputAck: 88, HasEcho: true,
			EchoMonoUs: "9876543210", HoldUs: 450,
			Plain: hex.EncodeToString(encodeBeatBytes(1700000000999000111, 88, true, 9876543210, 450)),
		},
	}
	var tailRaw [2]byte
	binary.BigEndian.PutUint16(tailRaw[:], 0xffff)
	nackSeqs := []uint16{0xfffe, 0xffff, 0x0000, 0x0001}
	nackRaw := make([]byte, len(nackSeqs)*2)
	for i, s := range nackSeqs {
		binary.BigEndian.PutUint16(nackRaw[i*2:], s)
	}
	refreshRaw := []byte{1, 0x00, 0x55} // rttMs = 85

	// 7. Relay HRY1
	relayToken := makePattern(deskrelay.TokenLen, 0xc1)
	v4Addr := netip.MustParseAddrPort("203.0.113.42:51820")
	v6Addr := netip.MustParseAddrPort("[2001:db8::1]:51820")
	buildProbeReply := func(ap netip.AddrPort) []byte {
		out := append([]byte("HRY1"), 0x83)
		out = append(out, ap.Addr().AsSlice()...)
		return binary.BigEndian.AppendUint16(out, ap.Port())
	}
	v4Reply := buildProbeReply(v4Addr)
	v6Reply := buildProbeReply(v6Addr)

	// 8a. Replay window
	replayInputs := []uint64{
		0, 1, 1, 2, 64, 1024, 1025, 2, 3, 1, 6000, 5000, 4976, 4977,
		0x8000000000000001, 0x8000000000000000, 0x8000000000000001,
	}
	var rp Replay
	replaySteps := make([]goldenReplayStep, len(replayInputs))
	for i, n := range replayInputs {
		replaySteps[i] = goldenReplayStep{
			CounterHex: u64Hex(n),
			Accept:     rp.Accept(n),
		}
	}

	// 8b. Receiver traces（校验 Kotlin 与 Swift DeskReceiverCore 行为一致）
	traceKeyPkt := Packetize(Frame{
		Keyframe: true, LTR: true, Number: 1, CaptureUnixNano: 1700000010000000000,
		Payload: joinAnnexB(vps, sps, pps, makeHEVCNAL(19, 32, 0x21)),
	}, 10, CodecHEVC)
	// traceKeyPkt 有 4 个单包（seq 10, 11, 12, 13）
	traceP2 := Packetize(Frame{
		Number: 2, CaptureUnixNano: 1700000010016000000,
		Payload: joinAnnexB(makeHEVCNAL(1, 32, 0x22)),
	}, 14, CodecHEVC)[0]
	traceP3 := Packetize(Frame{
		Number: 3, CaptureUnixNano: 1700000010033000000,
		Payload: joinAnnexB(makeHEVCNAL(1, 40, 0x23)),
	}, 15, CodecHEVC)[0]
	traceP4 := Packetize(Frame{
		Number: 4, CaptureUnixNano: 1700000010050000000,
		Payload: joinAnnexB(makeHEVCNAL(1, 48, 0x24)),
	}, 16, CodecHEVC)[0]
	traceParity234 := BuildParity(14, [][]byte{traceP2, traceP3, traceP4})

	traceLTR := Packetize(Frame{
		Recovery: true, Number: 7, CaptureUnixNano: 1700000010100000000,
		Payload: joinAnnexB(makeHEVCNAL(1, 36, 0x27)),
	}, 19, CodecHEVC)[0]

	var tail15 [2]byte
	binary.BigEndian.PutUint16(tail15[:], 15)

	traces := []goldenTrace{
		{
			Name: "inorder_key_and_p",
			Nack: true,
			Steps: []goldenTraceStep{
				{Op: "video", T: 1.000, Plain: hex.EncodeToString(traceKeyPkt[0])},
				{Op: "video", T: 1.001, Plain: hex.EncodeToString(traceKeyPkt[1])},
				{Op: "video", T: 1.002, Plain: hex.EncodeToString(traceKeyPkt[2])},
				{Op: "video", T: 1.003, Plain: hex.EncodeToString(traceKeyPkt[3])},
				{Op: "video", T: 1.016, Plain: hex.EncodeToString(traceP2)},
			},
			Expect: goldenTraceExpect{
				DeliveredFrames: []uint64{1, 2},
				LossTotal:       0,
			},
		},
		{
			Name: "parity_recovers_single_drop",
			Nack: true,
			Steps: []goldenTraceStep{
				{Op: "video", T: 1.000, Plain: hex.EncodeToString(traceKeyPkt[0])},
				{Op: "video", T: 1.001, Plain: hex.EncodeToString(traceKeyPkt[1])},
				{Op: "video", T: 1.002, Plain: hex.EncodeToString(traceKeyPkt[2])},
				{Op: "video", T: 1.003, Plain: hex.EncodeToString(traceKeyPkt[3])},
				{Op: "video", T: 1.016, Plain: hex.EncodeToString(traceP2)},
				// 跳过 seq 15 (traceP3)，收到 seq 16 (traceP4) + parity(14..16)
				{Op: "video", T: 1.033, Plain: hex.EncodeToString(traceP4)},
				{Op: "parity", T: 1.034, Plain: hex.EncodeToString(traceParity234)},
			},
			Expect: goldenTraceExpect{
				DeliveredFrames: []uint64{1, 2, 3, 4},
				LossTotal:       1,
				ParityRecovered: 1,
				NackCount:       0,
			},
		},
		{
			Name: "reorder_within_grace_zero_loss",
			Nack: true,
			Steps: []goldenTraceStep{
				{Op: "video", T: 1.000, Plain: hex.EncodeToString(traceKeyPkt[0])},
				{Op: "video", T: 1.001, Plain: hex.EncodeToString(traceKeyPkt[1])},
				{Op: "video", T: 1.002, Plain: hex.EncodeToString(traceKeyPkt[2])},
				{Op: "video", T: 1.003, Plain: hex.EncodeToString(traceKeyPkt[3])},
				{Op: "video", T: 1.016, Plain: hex.EncodeToString(traceP2)},
				// 乱序：seq 16 先到（gap=1，3ms 乱序宽限），2ms 后 seq 15 自然到达 -> 零丢包、零 NACK
				{Op: "video", T: 1.033, Plain: hex.EncodeToString(traceP4)},
				{Op: "service", T: 1.034},
				{Op: "video", T: 1.035, Plain: hex.EncodeToString(traceP3)},
			},
			Expect: goldenTraceExpect{
				DeliveredFrames: []uint64{1, 2, 3, 4},
				LossTotal:       0,
				NackCount:       0,
			},
		},
		{
			Name: "reorder_past_grace_triggers_nack_and_loss",
			Nack: true,
			Steps: []goldenTraceStep{
				{Op: "video", T: 1.000, Plain: hex.EncodeToString(traceKeyPkt[0])},
				{Op: "video", T: 1.001, Plain: hex.EncodeToString(traceKeyPkt[1])},
				{Op: "video", T: 1.002, Plain: hex.EncodeToString(traceKeyPkt[2])},
				{Op: "video", T: 1.003, Plain: hex.EncodeToString(traceKeyPkt[3])},
				{Op: "video", T: 1.016, Plain: hex.EncodeToString(traceP2)},
				// seq 16 先到，超过 3ms 宽限仍未见 seq 15 -> 首轮 NACK 触发并记丢包 1 次
				{Op: "video", T: 1.033, Plain: hex.EncodeToString(traceP4)},
				{Op: "service", T: 1.037},
				{Op: "video", T: 1.045, Plain: hex.EncodeToString(traceP3)},
			},
			Expect: goldenTraceExpect{
				DeliveredFrames: []uint64{1, 2, 3, 4},
				LossTotal:       1,
				NackCount:       1,
			},
		},
		{
			Name: "tail_probe_triggers_nack",
			Nack: true,
			Steps: []goldenTraceStep{
				{Op: "video", T: 1.000, Plain: hex.EncodeToString(traceKeyPkt[0])},
				{Op: "video", T: 1.001, Plain: hex.EncodeToString(traceKeyPkt[1])},
				{Op: "video", T: 1.002, Plain: hex.EncodeToString(traceKeyPkt[2])},
				{Op: "video", T: 1.003, Plain: hex.EncodeToString(traceKeyPkt[3])},
				{Op: "video", T: 1.016, Plain: hex.EncodeToString(traceP2)},
				{Op: "tail", T: 1.021, Plain: hex.EncodeToString(tail15[:])},
				{Op: "video", T: 1.035, Plain: hex.EncodeToString(traceP3)},
			},
			Expect: goldenTraceExpect{
				DeliveredFrames: []uint64{1, 2, 3},
				LossTotal:       1,
				NackCount:       1,
			},
		},
		{
			Name: "parity_rescues_unseen_tail_packet",
			Nack: true,
			Steps: []goldenTraceStep{
				{Op: "video", T: 1.000, Plain: hex.EncodeToString(traceKeyPkt[0])},
				{Op: "video", T: 1.001, Plain: hex.EncodeToString(traceKeyPkt[1])},
				{Op: "video", T: 1.002, Plain: hex.EncodeToString(traceKeyPkt[2])},
				{Op: "video", T: 1.003, Plain: hex.EncodeToString(traceKeyPkt[3])},
				{Op: "video", T: 1.016, Plain: hex.EncodeToString(traceP2)},
				{Op: "video", T: 1.033, Plain: hex.EncodeToString(traceP3)},
				// 尾包 seq 16 丢失，在任何后续包或 Tail 到达前由 parity(14..16) 救回 -> 丢包精确记 1 次
				{Op: "parity", T: 1.035, Plain: hex.EncodeToString(traceParity234)},
			},
			Expect: goldenTraceExpect{
				DeliveredFrames: []uint64{1, 2, 3, 4},
				LossTotal:       1,
				ParityRecovered: 1,
				NackCount:       0,
			},
		},
		{
			Name: "no_nack_legacy_immediate_loss",
			Nack: false,
			Steps: []goldenTraceStep{
				{Op: "video", T: 1.000, Plain: hex.EncodeToString(traceKeyPkt[0])},
				{Op: "video", T: 1.001, Plain: hex.EncodeToString(traceKeyPkt[1])},
				{Op: "video", T: 1.002, Plain: hex.EncodeToString(traceKeyPkt[2])},
				{Op: "video", T: 1.003, Plain: hex.EncodeToString(traceKeyPkt[3])},
				{Op: "video", T: 1.016, Plain: hex.EncodeToString(traceP2)},
				{Op: "video", T: 1.033, Plain: hex.EncodeToString(traceP4)},
			},
			Expect: goldenTraceExpect{
				DeliveredFrames: []uint64{1, 2},
				LossTotal:       1,
				NackCount:       0,
			},
		},
		{
			Name: "ltr_skip_recovery_on_burst_drop",
			Nack: true,
			Steps: []goldenTraceStep{
				{Op: "video", T: 1.000, Plain: hex.EncodeToString(traceKeyPkt[0])},
				{Op: "video", T: 1.001, Plain: hex.EncodeToString(traceKeyPkt[1])},
				{Op: "video", T: 1.002, Plain: hex.EncodeToString(traceKeyPkt[2])},
				{Op: "video", T: 1.003, Plain: hex.EncodeToString(traceKeyPkt[3])},
				// 缺 seq 14..18（5 包突发丢），收到完整 LTR 恢复帧 seq 19
				{Op: "video", T: 1.020, Plain: hex.EncodeToString(traceLTR)},
				// rtt 默认 150ms -> ltrSkipWait = min(max(0.15*0.75, 0.015), 0.12) = 0.1125s
				{Op: "service", T: 1.140},
			},
			Expect: goldenTraceExpect{
				DeliveredFrames: []uint64{1, 7},
				LossTotal:       5,
				LTRRecoveries:   1,
				NackCount:       2,
				RefreshCount:    1,
			},
		},
	}

	return goldenVectors{
		Version: 1,
		HKDFKeys: goldenHKDF{
			MacSendKey: hex.EncodeToString(macSendKey),
			MacRecvKey: hex.EncodeToString(macRecvKey),
			Nonce:      hex.EncodeToString(nonce),
			ToMobile:   hex.EncodeToString(toMobile[:]),
			ToMac:      hex.EncodeToString(toMac[:]),
		},
		AEADPackets: goldenAEAD{
			ToMobileKey: hex.EncodeToString(toMobile[:]),
			ToMacKey:    hex.EncodeToString(toMac[:]),
			Valid:       validAEAD,
			Invalid:     invalidAEAD,
		},
		InputWire: goldenInputWire{
			Valid: []goldenInputValid{
				{Name: "empty", Events: []goldenInputEvent{}, Wire: hex.EncodeToString(wireEmpty)},
				{Name: "all_8_kinds", Events: toGoldenEvents(inputEventsAll), Wire: hex.EncodeToString(wireAll)},
			},
			Invalid: invalidInputs,
		},
		VideoPacketize: goldenVideoPacketize{
			HEVC: []goldenVideoCase{
				{
					Name: "keyframe_ltr_seq_and_ts_wrap", FrameNumber: fKey.Number,
					CaptureUnixNano: strconv.FormatInt(fKey.CaptureUnixNano, 10),
					Keyframe:        true, LTR: true, Seq0: 0xffff,
					ExpectedNALs: hexList([][]byte{vps, sps, pps, idr}),
					Packets:      hexList(fKeyPkts),
				},
				{
					Name: "exact_room_1140_single_nal", FrameNumber: fExact.Number,
					CaptureUnixNano: strconv.FormatInt(fExact.CaptureUnixNano, 10),
					Seq0:            100, ExpectedNALs: hexList([][]byte{exactRoomNAL}),
					Packets: hexList(fExactPkts),
				},
				{
					Name: "room_plus_1_1141_two_fu", FrameNumber: fPlusOne.Number,
					CaptureUnixNano: strconv.FormatInt(fPlusOne.CaptureUnixNano, 10),
					Seq0:            200, ExpectedNALs: hexList([][]byte{roomPlusOneNAL}),
					Packets: hexList(fPlusOnePkts),
				},
				{
					Name: "three_fu_recovery_seq_wrap", FrameNumber: fRecovery.Number,
					CaptureUnixNano: strconv.FormatInt(fRecovery.CaptureUnixNano, 10),
					Recovery:        true, Seq0: 0xfffe, ExpectedNALs: hexList([][]byte{bigRecoveryNAL}),
					Packets: hexList(fRecoveryPkts),
				},
			},
			HEVCInvalid: []goldenVideoInvalid{
				{Name: "fu_missing_start", Packets: []string{hex.EncodeToString(fuMissingStart)}},
			},
			H264: []goldenVideoH264{
				{
					Name: "h264_exact_room_single_nal", FrameNumber: 10,
					CaptureUnixNano: "1700000000000000000", Keyframe: true, Seq0: 50,
					AnnexB: hex.EncodeToString(h264Exact), Packets: hexList(h264ExactPkts),
				},
				{
					Name: "h264_room_plus_1_fua", FrameNumber: 11,
					CaptureUnixNano: "1700000000016666666", Seq0: 60,
					AnnexB: hex.EncodeToString(h264PlusOne), Packets: hexList(h264PlusOnePkts),
				},
			},
		},
		ParityFEC: goldenParityFEC{
			BaseSeq:      0xfffe,
			PrimePacket:  hex.EncodeToString(fecPrime),
			VideoPackets: hexList(fecPkts),
			ParityPlain:  hex.EncodeToString(fecParity),
			DropIndices:  []int{0, 1, 2, 3},
		},
		ControlPackets: goldenControlPackets{
			Reports:         ctrlReports,
			Beats:           ctrlBeats,
			Tail:            goldenTailCase{LastSeq: 0xffff, Plain: hex.EncodeToString(tailRaw[:])},
			Nack:            goldenNackCase{Seqs: nackSeqs, Plain: hex.EncodeToString(nackRaw)},
			KeyframeRefresh: goldenRefreshCase{RTTMs: 85, Plain: hex.EncodeToString(refreshRaw)},
		},
		RelayHRY1: goldenRelayHRY1{
			Token:         hex.EncodeToString(relayToken),
			RegisterMac:   hex.EncodeToString(deskrelay.Register(deskrelay.RoleMac, relayToken)),
			RegisterPhone: hex.EncodeToString(deskrelay.Register(deskrelay.RolePhone, relayToken)),
			Probe:         hex.EncodeToString(deskrelay.Probe()),
			Punch:         hex.EncodeToString(deskrelay.Punch()),
			ProbeReplyV4:  goldenRelayProbeReply{Packet: hex.EncodeToString(v4Reply), Addr: v4Addr.String()},
			ProbeReplyV6:  goldenRelayProbeReply{Packet: hex.EncodeToString(v6Reply), Addr: v6Addr.String()},
			ProbeReplyInvalid: []string{
				hex.EncodeToString([]byte("HRY1\x83\x01\x02")),
				hex.EncodeToString([]byte("XXXX\x83\x01\x02\x03\x04\x00\x50")),
				hex.EncodeToString([]byte("HRY1\x03\x01\x02\x03\x04\x00\x50")),
			},
		},
		ReplayWindow:  replaySteps,
		ReceiverTrace: traces,
	}
}

func encodeReportBytes(highest uint64, loss, packets uint32, hasQueue bool, queueUs uint64, gapUs uint32, monoUs, ackFrame uint64) []byte {
	var b [52]byte
	binary.BigEndian.PutUint64(b[0:8], highest)
	binary.BigEndian.PutUint32(b[8:12], loss)
	binary.BigEndian.PutUint32(b[12:16], packets)
	if hasQueue {
		binary.BigEndian.PutUint64(b[16:24], queueUs)
		binary.BigEndian.PutUint64(b[24:32], 1)
	}
	binary.BigEndian.PutUint32(b[32:36], gapUs)
	binary.BigEndian.PutUint64(b[36:44], monoUs)
	binary.BigEndian.PutUint64(b[44:52], ackFrame)
	return b[:]
}

func encodeBeatBytes(ts, ack uint64, hasEcho bool, echoMonoUs uint64, holdUs uint32) []byte {
	if !hasEcho {
		var b [16]byte
		binary.BigEndian.PutUint64(b[0:8], ts)
		binary.BigEndian.PutUint64(b[8:16], ack)
		return b[:]
	}
	var b [28]byte
	binary.BigEndian.PutUint64(b[0:8], ts)
	binary.BigEndian.PutUint64(b[8:16], ack)
	binary.BigEndian.PutUint64(b[16:24], echoMonoUs)
	binary.BigEndian.PutUint32(b[24:28], holdUs)
	return b[:]
}

func TestGoldenVectors(t *testing.T) {
	path := filepath.Join("..", "..", "testdata", "desk", "golden_vectors.json")
	want := buildGoldenVectors(t)
	encoded, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatalf("marshal golden vectors: %v", err)
	}
	encoded = append(encoded, '\n')

	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir golden dir: %v", err)
		}
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatalf("write golden file: %v", err)
		}
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden file %s (run with -update to generate): %v", path, err)
	}
	if !bytes.Equal(raw, encoded) {
		t.Fatalf("golden_vectors.json 与当前 Go 协议实现不一致（如有意调整协议请带 -update 更新并同步四端测试）")
	}

	var got goldenVectors
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal golden file: %v", err)
	}

	// 校验 AEAD 解包与拒收
	var keyToMobile, keyToMac [32]byte
	bMobile, _ := hex.DecodeString(got.AEADPackets.ToMobileKey)
	bMac, _ := hex.DecodeString(got.AEADPackets.ToMacKey)
	copy(keyToMobile[:], bMobile)
	copy(keyToMac[:], bMac)
	aeadMobile, _ := NewAEAD(keyToMobile)
	aeadMac, _ := NewAEAD(keyToMac)
	for _, tc := range got.AEADPackets.Valid {
		aead := aeadMac
		if byte(tc.Dir) == DirToMobile {
			aead = aeadMobile
		}
		pkt, _ := hex.DecodeString(tc.Packet)
		wantPlain, _ := hex.DecodeString(tc.Plain)
		cBytes, _ := hex.DecodeString(tc.CounterHex)
		wantCounter := binary.BigEndian.Uint64(cBytes)
		kind, counter, plain, err := Open(aead, byte(tc.Dir), pkt)
		if err != nil {
			t.Fatalf("Open %s failed: %v", tc.Name, err)
		}
		if kind != byte(tc.Kind) || counter != wantCounter || !bytes.Equal(plain, wantPlain) {
			t.Fatalf("Open %s mismatch: kind=%d counter=%d plain=%x", tc.Name, kind, counter, plain)
		}
	}
	for _, tc := range got.AEADPackets.Invalid {
		aead := aeadMac
		if byte(tc.Dir) == DirToMobile {
			aead = aeadMobile
		}
		pkt, _ := hex.DecodeString(tc.Packet)
		if _, _, _, err := Open(aead, byte(tc.Dir), pkt); err == nil {
			t.Fatalf("Open %s expected error, got nil", tc.Name)
		}
	}

	// 校验 Input 解码与拒收
	for _, tc := range got.InputWire.Valid {
		wire, _ := hex.DecodeString(tc.Wire)
		evs, err := DecodeInput(wire)
		if err != nil {
			t.Fatalf("DecodeInput %s: %v", tc.Name, err)
		}
		re, err := EncodeInput(evs)
		if err != nil || !bytes.Equal(re, wire) {
			t.Fatalf("EncodeInput roundtrip %s failed: err=%v", tc.Name, err)
		}
	}
	for _, tc := range got.InputWire.Invalid {
		wire, _ := hex.DecodeString(tc.Wire)
		if _, err := DecodeInput(wire); err == nil {
			t.Fatalf("DecodeInput %s expected error", tc.Name)
		}
	}

	// 校验 HRY1 ProbeReply 解析
	v4Pkt, _ := hex.DecodeString(got.RelayHRY1.ProbeReplyV4.Packet)
	if ap, ok := deskrelay.ParseProbeReply(v4Pkt); !ok || ap.String() != got.RelayHRY1.ProbeReplyV4.Addr {
		t.Fatalf("ParseProbeReply v4: ok=%v ap=%v", ok, ap)
	}
	v6Pkt, _ := hex.DecodeString(got.RelayHRY1.ProbeReplyV6.Packet)
	if ap, ok := deskrelay.ParseProbeReply(v6Pkt); !ok || ap.String() != got.RelayHRY1.ProbeReplyV6.Addr {
		t.Fatalf("ParseProbeReply v6: ok=%v ap=%v", ok, ap)
	}
	for i, badHex := range got.RelayHRY1.ProbeReplyInvalid {
		bad, _ := hex.DecodeString(badHex)
		if _, ok := deskrelay.ParseProbeReply(bad); ok {
			t.Fatalf("ParseProbeReply invalid[%d] unexpectedly accepted", i)
		}
	}

	// 校验 Replay 1024 窗
	var rp Replay
	for i, step := range got.ReplayWindow {
		cBytes, _ := hex.DecodeString(step.CounterHex)
		n := binary.BigEndian.Uint64(cBytes)
		if ok := rp.Accept(n); ok != step.Accept {
			t.Fatalf("Replay[%d] n=%x: got %v, want %v", i, n, ok, step.Accept)
		}
	}
}
