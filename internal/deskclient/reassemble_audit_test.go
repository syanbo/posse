package deskclient

import (
	"testing"
	"time"

	"posse/internal/desk"
)

func TestReassemblerPushTailNACKsMissingLastPacket(t *testing.T) {
	// 构造 2 包视频帧，丢弃尾包（带 marker），按发送端 fireTail() 实际发送 lastSeq = c.seq - 1 调用 PushTail。
	nal := make([]byte, 2000)
	nal[0] = 0x65
	annex := append([]byte{0, 0, 0, 1}, nal...)
	frame := desk.Frame{Kind: desk.KindVideo, Keyframe: true, Number: 1, Payload: annex}
	pkts := desk.Packetize(frame, 10, desk.CodecH264)
	if len(pkts) < 2 {
		t.Fatalf("expected >= 2 packets, got %d", len(pkts))
	}

	r := NewReassembler()
	t0 := time.Now()
	for i := 0; i < len(pkts)-1; i++ {
		r.PushVideo(pkts[i], t0)
	}
	lastSeq := uint16(10 + len(pkts) - 1)
	r.PushTail(lastSeq, t0.Add(4*time.Millisecond))

	seqs, _, needKey := r.CollectNACKs(t0.Add(16 * time.Millisecond))
	if needKey {
		t.Fatalf("unexpected needKey on fresh tail loss")
	}
	if len(seqs) != 1 || seqs[0] != lastSeq {
		t.Fatalf("CollectNACKs = %v, want [%d]", seqs, lastSeq)
	}
}

func TestReassemblerWindowJumpDoesNotPoisonMissingMapAcrossWrap(t *testing.T) {
	makePkt := func(seq uint16, frameNo uint64) []byte {
		annex := []byte{0, 0, 0, 1, 0x65, 0x88, 0x84, 0x21}
		pkts := desk.Packetize(desk.Frame{Kind: desk.KindVideo, Keyframe: true, Number: frameNo, Payload: annex}, seq, desk.CodecH264)
		return pkts[0]
	}

	r := NewReassembler()
	t0 := time.Now()
	r.PushVideo(makePkt(1, 1), t0)
	// 跳跃超过 2048 窗口槽位
	r.PushVideo(makePkt(2055, 2), t0.Add(10*time.Millisecond))

	if len(r.missing) != 0 {
		t.Fatalf("window jump leaked %d stale missing entries", len(r.missing))
	}

	// 模拟 16-bit 序号平滑推进一整圈回到 seq=1，随后制造 1 包轻微乱序（缺 seq=2，到 seq=3）
	t1 := t0.Add(10 * time.Second)
	for seq := uint32(2056); seq <= 65537; seq++ {
		r.PushVideo(makePkt(uint16(seq), uint64(seq)), t1)
	}
	// 现在 r.maxSeq == 1，跳过 seq=2 直接喂 P 帧 seq=3（非关键帧，须走 NACK 等待补发而非跳帧请求关键帧）
	pFramePkt := desk.Packetize(desk.Frame{Kind: desk.KindVideo, Keyframe: false, Number: 70000, Payload: []byte{0, 0, 0, 1, 0x41, 0x9a, 0x24}}, 3, desk.CodecH264)[0]
	r.PushVideo(pFramePkt, t1.Add(1*time.Millisecond))
	seqs, _, needKey := r.CollectNACKs(t1.Add(12 * time.Millisecond))
	if needKey {
		t.Fatal("stale missing entry triggered false keyframe storm after 16-bit seq wrap")
	}
	if len(seqs) != 1 || seqs[0] != 2 {
		t.Fatalf("CollectNACKs after wrap = %v, want [2]", seqs)
	}
}
