// Package deskclient 实现 macOS 桌面端远程桌面接收引擎：
// 加密 UDP 多路收发、RTP 组帧、XOR FEC 0-RTT 单包还原、NACK 补发请求、
// HEVC/H.264 硬件解码（VTDecompressionSession 回调确认 LTR）与 AVSampleBufferDisplayLayer 零拷贝上屏。
package deskclient

import (
	"encoding/binary"
	"time"

	"posse/internal/desk"
)

const (
	// 面向 4K60 / 1440p120（60 Mbps）的 2048 槽接收/重排/奇偶缓存窗口（MF-5）
	recvWindowSlots  = 2048
	nackCooldown     = 18 * time.Millisecond
	nackMaxAge       = 250 * time.Millisecond
	nackMaxPerPacket = 64
	videoPrefixLen   = 17
	rtpHeaderLen     = 12
	parityHeaderLen  = 6
	hevcFUType       = 49
	h264FUAType      = 28
	rtpPayloadH264   = 97
)

// AssembledFrame 是一帧完整重组出的待解码视频帧（NALU 不含 Annex B 起始码）。
type AssembledFrame struct {
	Number          uint64
	CaptureUnixNano int64
	Keyframe        bool
	LTR             bool
	Recovery        bool
	Codec           byte
	NALs            [][]byte
	// SkipOutput 为 true 时表示 NACK 追赶批量放出中的历史帧，解码器须传 kVTDecodeFrame_DoNotOutputFrame 静默推进参考链。
	SkipOutput bool
}

type heldPacket struct {
	seq   uint16
	valid bool
	plain []byte
}

type parityBlock struct {
	baseSeq uint16
	count   byte
	lenXor  uint16
	bodyXor []byte
	valid   bool
}

type missingSeq struct {
	firstSeen time.Time
	lastNack  time.Time
}

// Reassembler 负责单路视频流的乱序缓冲、XOR FEC 单包还原、NACK 追踪与 HEVC/H.264 RTP 解分片。
// 非并发安全，由 Session 接收协程独占调用。
type Reassembler struct {
	started   bool
	expectSeq uint16
	maxSeq    uint16

	held    [recvWindowSlots]heldPacket
	parity  [recvWindowSlots]parityBlock
	missing map[uint16]*missingSeq

	// 当前正在拼装的一帧（跨包累积 NAL）
	curActive   bool
	curFrame    uint64
	curCapNs    int64
	curFlags    byte
	curCodec    byte
	curNALs     [][]byte
	curFrag     []byte
	curFragOpen bool
	needKey     bool

	// 统计（用于每 100ms PacketReport）
	winPackets uint32
	winLoss    uint32
}

func NewReassembler() *Reassembler {
	return &Reassembler{
		missing: make(map[uint16]*missingSeq, 128),
		needKey: true,
	}
}

func seqBefore(a, b uint16) bool { return int16(a-b) < 0 }
func seqAfter(a, b uint16) bool  { return int16(a-b) > 0 }
func seqDiff(a, b uint16) int    { return int(int16(a - b)) }

// PushVideo 塞入一条解密后的 PacketVideo 明文，返回本次可立即送解的完整帧与是否需要尽快请求关键帧。
func (r *Reassembler) PushVideo(plain []byte, now time.Time) ([]AssembledFrame, bool) {
	if len(plain) < videoPrefixLen+rtpHeaderLen+1 {
		return nil, false
	}
	seq := binary.BigEndian.Uint16(plain[videoPrefixLen+2 : videoPrefixLen+4])
	r.winPackets++

	if !r.started {
		r.started = true
		r.expectSeq = seq
		r.maxSeq = seq
		r.storePacket(seq, plain)
		return r.drain(now)
	}

	// 旧包丢弃
	if seqBefore(seq, r.expectSeq) {
		return nil, false
	}
	// 跳跃超过窗口：推进 expectSeq 并重置当前帧等待恢复/关键帧
	jumped := false
	if seqDiff(seq, r.expectSeq) >= recvWindowSlots {
		r.advanceDropTo(seq)
		jumped = true
	}
	if seqAfter(seq, r.maxSeq) {
		for s := r.maxSeq + 1; seqBefore(s, seq); s++ {
			if !r.hasPacket(s) {
				if _, ok := r.missing[s]; !ok {
					r.missing[s] = &missingSeq{firstSeen: now}
				}
			}
		}
		r.maxSeq = seq
	}

	r.storePacket(seq, plain)
	delete(r.missing, seq)

	// 尝试用已缓存的奇偶校验块做 0-RTT 单包还原
	r.tryRecoverAll(now)
	frames, needKey := r.drain(now)
	return frames, needKey || jumped
}

// PushParity 塞入一条解密后的 PacketParity 明文并尝试 0-RTT 还原缺失单包。
func (r *Reassembler) PushParity(plain []byte, now time.Time) ([]AssembledFrame, bool) {
	if len(plain) < parityHeaderLen+1 {
		return nil, false
	}
	baseSeq := binary.BigEndian.Uint16(plain[0:2])
	count := plain[2]
	if count == 0 || int(count) > 64 {
		return nil, false
	}
	lenXor := binary.BigEndian.Uint16(plain[4:6])
	bodyXor := append([]byte(nil), plain[parityHeaderLen:]...)
	blk := parityBlock{
		baseSeq: baseSeq,
		count:   count,
		lenXor:  lenXor,
		bodyXor: bodyXor,
		valid:   true,
	}
	r.parity[int(baseSeq)%recvWindowSlots] = blk
	if !r.started {
		return nil, false
	}
	r.tryRecoverBlock(&r.parity[int(baseSeq)%recvWindowSlots], now)
	return r.drain(now)
}

// PushTail 处理 4ms 尾包探测（PacketTail）：尽早发现帧尾缺失序号加入 NACK。
func (r *Reassembler) PushTail(tailSeq uint16, now time.Time) {
	if !r.started {
		return
	}
	// 发送端 fireTail() 写入的就是最后一个已发视频包序号（c.seq - 1），此处不再重复减 1。
	lastSent := tailSeq
	if !seqAfter(lastSent, r.maxSeq) {
		return
	}
	if seqDiff(lastSent, r.expectSeq) >= recvWindowSlots {
		return
	}
	for s := r.maxSeq + 1; !seqAfter(s, lastSent); s++ {
		if !r.hasPacket(s) {
			if _, ok := r.missing[s]; !ok {
				r.missing[s] = &missingSeq{firstSeen: now}
			}
		}
	}
	r.maxSeq = lastSent
}

// CollectNACKs 返回当前应点名补发的缺失序号列表（带冷却节流）以及超时放弃推进后的关键帧需求。
func (r *Reassembler) CollectNACKs(now time.Time) (seqs []uint16, frames []AssembledFrame, needKey bool) {
	if !r.started || len(r.missing) == 0 {
		return nil, nil, false
	}
	// 先跳过已超过最大等待时长的头部缺口
	skipped := false
	for r.started && !seqAfter(r.expectSeq, r.maxSeq) && !r.hasPacket(r.expectSeq) {
		m, ok := r.missing[r.expectSeq]
		if !ok || now.Sub(m.firstSeen) < nackMaxAge {
			break
		}
		delete(r.missing, r.expectSeq)
		r.expectSeq++
		r.winLoss++
		skipped = true
	}
	if skipped {
		r.resetCurrentFrame(true)
		frames, needKey = r.drain(now)
		needKey = true
	}

	for s := r.expectSeq; !seqAfter(s, r.maxSeq) && len(seqs) < nackMaxPerPacket; s++ {
		if r.hasPacket(s) {
			delete(r.missing, s)
			continue
		}
		m, ok := r.missing[s]
		if !ok {
			m = &missingSeq{firstSeen: now}
			r.missing[s] = m
		}
		if m.lastNack.IsZero() || now.Sub(m.lastNack) >= nackCooldown {
			m.lastNack = now
			seqs = append(seqs, s)
		}
	}
	return seqs, frames, needKey
}

// TakeReportCounters 取出并清零本窗口的收包/丢包计数，供 100ms PacketReport 上报。
func (r *Reassembler) TakeReportCounters() (loss, packets uint32) {
	loss, packets = r.winLoss, r.winPackets
	r.winLoss, r.winPackets = 0, 0
	return loss, packets
}

func (r *Reassembler) storePacket(seq uint16, plain []byte) {
	cp := append([]byte(nil), plain...)
	r.held[int(seq)%recvWindowSlots] = heldPacket{seq: seq, valid: true, plain: cp}
}

func (r *Reassembler) hasPacket(seq uint16) bool {
	h := &r.held[int(seq)%recvWindowSlots]
	return h.valid && h.seq == seq
}

func (r *Reassembler) peekPacket(seq uint16) ([]byte, bool) {
	h := &r.held[int(seq)%recvWindowSlots]
	if !h.valid || h.seq != seq {
		return nil, false
	}
	return h.plain, true
}

func (r *Reassembler) advanceDropTo(target uint16) {
	for seqBefore(r.expectSeq, target) {
		delete(r.missing, r.expectSeq)
		h := &r.held[int(r.expectSeq)%recvWindowSlots]
		if h.valid && h.seq == r.expectSeq {
			h.valid = false
			h.plain = nil
		} else {
			r.winLoss++
		}
		r.expectSeq++
	}
	// 窗口跳跃时同步推进 r.maxSeq 并清除所有早于新窗口的缺口记录，避免后续 PushVideo 重新写入数千个过期 missing 条目。
	for s := range r.missing {
		if seqBefore(s, target) {
			delete(r.missing, s)
		}
	}
	if seqBefore(r.maxSeq, target-1) {
		r.maxSeq = target - 1
	}
	// 同步清理已落到新窗口之前的奇偶校验槽位（SF-5）
	for i := range r.parity {
		blk := &r.parity[i]
		if blk.valid && blk.count > 0 {
			endSeq := blk.baseSeq + uint16(blk.count) - 1
			if seqBefore(endSeq, r.expectSeq) {
				blk.valid = false
				blk.bodyXor = nil
			}
		}
	}
	r.resetCurrentFrame(true)
}

func (r *Reassembler) resetCurrentFrame(needKey bool) {
	r.curActive = false
	r.curNALs = nil
	r.curFrag = nil
	r.curFragOpen = false
	if needKey {
		r.needKey = true
	}
}

func (r *Reassembler) tryRecoverAll(now time.Time) {
	if len(r.missing) == 0 {
		return
	}
	// 只检查覆盖 expectSeq 附近活跃奇偶块
	for i := range r.parity {
		blk := &r.parity[i]
		if !blk.valid {
			continue
		}
		endSeq := blk.baseSeq + uint16(blk.count) - 1
		if seqBefore(endSeq, r.expectSeq) {
			blk.valid = false
			blk.bodyXor = nil
			continue
		}
		r.tryRecoverBlock(blk, now)
	}
}

func (r *Reassembler) tryRecoverBlock(blk *parityBlock, _ time.Time) {
	if !blk.valid || blk.count == 0 {
		return
	}
	missCount := 0
	var missSeq uint16
	for i := range int(blk.count) {
		s := blk.baseSeq + uint16(i)
		if !r.hasPacket(s) {
			missCount++
			missSeq = s
			if missCount > 1 {
				return
			}
		}
	}
	if missCount == 0 {
		blk.valid = false
		blk.bodyXor = nil
		return
	}
	if seqBefore(missSeq, r.expectSeq) {
		blk.valid = false
		blk.bodyXor = nil
		return
	}
	recLen := blk.lenXor
	recBody := append([]byte(nil), blk.bodyXor...)
	for i := range int(blk.count) {
		s := blk.baseSeq + uint16(i)
		if s == missSeq {
			continue
		}
		p := r.held[int(s)%recvWindowSlots].plain
		recLen ^= uint16(len(p))
		for j, b := range p {
			if j < len(recBody) {
				recBody[j] ^= b
			}
		}
	}
	if int(recLen) < videoPrefixLen+rtpHeaderLen+1 || int(recLen) > len(recBody) {
		return
	}
	recovered := recBody[:recLen]
	// 校验还原出的 RTP 序号确为 missSeq
	if binary.BigEndian.Uint16(recovered[videoPrefixLen+2:videoPrefixLen+4]) != missSeq {
		return
	}
	r.storePacket(missSeq, recovered)
	delete(r.missing, missSeq)
	blk.valid = false
	blk.bodyXor = nil
}

func (r *Reassembler) drain(_ time.Time) ([]AssembledFrame, bool) {
	var out []AssembledFrame
	needKey := false

	// 如果当前缺包堵住但缓冲里已有完整的关键帧或 LTR 恢复帧起点（bit 3 = 0x08），跳过残缺旧帧直切恢复帧！
	if !r.hasPacket(r.expectSeq) && seqAfter(r.maxSeq, r.expectSeq) {
		if jumpSeq, ok := r.findCompleteRecoveryStart(); ok {
			r.advanceDropTo(jumpSeq)
		}
	}

	for r.hasPacket(r.expectSeq) {
		plain, _ := r.peekPacket(r.expectSeq)
		delete(r.missing, r.expectSeq)
		r.expectSeq++

		f, ok, droppedNeedKey := r.feedOrderedPacket(plain)
		if droppedNeedKey {
			needKey = true
		}
		if ok {
			out = append(out, f)
		}
	}

	// 一次排空多帧时，前 N-1 帧置 SkipOutput=true 静默推进参考链、降低渲染积压（MF-2）
	if len(out) > 1 {
		for i := 0; i < len(out)-1; i++ {
			out[i].SkipOutput = true
		}
	}
	return out, needKey
}

// findCompleteRecoveryStart 扫描窗口内是否存在从帧首包（flags&0x08）开始且关键帧/恢复帧（flags&0x05）所有包都齐的帧。
func (r *Reassembler) findCompleteRecoveryStart() (uint16, bool) {
	for s := r.expectSeq + 1; !seqAfter(s, r.maxSeq); s++ {
		if !r.hasPacket(s) {
			continue
		}
		p := r.held[int(s)%recvWindowSlots].plain
		flags := p[0]
		if flags&0x08 == 0 || flags&(0x01|0x04) == 0 {
			continue
		}
		frameNo := binary.BigEndian.Uint64(p[1:9])
		// 验证到 marker 为止连续不缺包
		cur := s
		for {
			if !r.hasPacket(cur) {
				break
			}
			cp := r.held[int(cur)%recvWindowSlots].plain
			if binary.BigEndian.Uint64(cp[1:9]) != frameNo {
				break
			}
			marker := cp[videoPrefixLen+1]&0x80 != 0
			if marker {
				return s, true
			}
			if cur == r.maxSeq {
				break
			}
			cur++
		}
	}
	return 0, false
}

func (r *Reassembler) feedOrderedPacket(plain []byte) (AssembledFrame, bool, bool) {
	flags := plain[0]
	frameNo := binary.BigEndian.Uint64(plain[1:9])
	capNs := int64(binary.BigEndian.Uint64(plain[9:17]))
	ptByte := plain[videoPrefixLen+1]
	marker := ptByte&0x80 != 0
	pt := ptByte & 0x7f
	codec := byte(desk.CodecHEVC)
	if pt == rtpPayloadH264 {
		codec = desk.CodecH264
	}
	payload := plain[videoPrefixLen+rtpHeaderLen:]

	if !r.curActive || r.curFrame != frameNo {
		// 只有帧首包（bit3）或新帧正常衔接时才开帧；若还在等关键帧/恢复帧则忽略普通 P 帧并告知调用方请求关键帧
		if r.needKey && flags&(0x01|0x04) == 0 {
			return AssembledFrame{}, false, true
		}
		r.curActive = true
		r.curFrame = frameNo
		r.curCapNs = capNs
		r.curFlags = flags
		r.curCodec = codec
		r.curNALs = nil
		r.curFrag = nil
		r.curFragOpen = false
	}

	if codec == desk.CodecH264 {
		r.depacketizeH264(payload)
	} else {
		r.depacketizeHEVC(payload)
	}

	if !marker {
		return AssembledFrame{}, false, false
	}
	if r.curFragOpen || len(r.curNALs) == 0 {
		r.resetCurrentFrame(false)
		return AssembledFrame{}, false, false
	}
	f := AssembledFrame{
		Number:          r.curFrame,
		CaptureUnixNano: r.curCapNs,
		Keyframe:        r.curFlags&0x01 != 0,
		LTR:             r.curFlags&0x02 != 0,
		Recovery:        r.curFlags&0x04 != 0,
		Codec:           r.curCodec,
		NALs:            r.curNALs,
	}
	if f.Keyframe || f.Recovery {
		r.needKey = false
	}
	r.resetCurrentFrame(false)
	return f, true, false
}

func (r *Reassembler) depacketizeHEVC(payload []byte) {
	if len(payload) < 2 {
		return
	}
	nalType := (payload[0] >> 1) & 0x3f
	if nalType != hevcFUType {
		r.curFrag = nil
		r.curFragOpen = false
		r.curNALs = append(r.curNALs, append([]byte(nil), payload...))
		return
	}
	if len(payload) < 3 {
		return
	}
	fuHdr := payload[2]
	start := fuHdr&0x80 != 0
	end := fuHdr&0x40 != 0
	origType := fuHdr & 0x3f
	if start {
		h0 := (payload[0] & 0x81) | (origType << 1)
		h1 := payload[1]
		r.curFrag = make([]byte, 0, len(payload)+16)
		r.curFrag = append(r.curFrag, h0, h1)
		r.curFrag = append(r.curFrag, payload[3:]...)
		r.curFragOpen = true
	} else if r.curFragOpen {
		r.curFrag = append(r.curFrag, payload[3:]...)
	}
	if end && r.curFragOpen {
		r.curNALs = append(r.curNALs, r.curFrag)
		r.curFrag = nil
		r.curFragOpen = false
	}
}

func (r *Reassembler) depacketizeH264(payload []byte) {
	if len(payload) < 1 {
		return
	}
	nalType := payload[0] & 0x1f
	if nalType != h264FUAType {
		r.curFrag = nil
		r.curFragOpen = false
		r.curNALs = append(r.curNALs, append([]byte(nil), payload...))
		return
	}
	if len(payload) < 2 {
		return
	}
	fuHdr := payload[1]
	start := fuHdr&0x80 != 0
	end := fuHdr&0x40 != 0
	origType := fuHdr & 0x1f
	if start {
		hdr := (payload[0] & 0xe0) | origType
		r.curFrag = make([]byte, 0, len(payload)+16)
		r.curFrag = append(r.curFrag, hdr)
		r.curFrag = append(r.curFrag, payload[2:]...)
		r.curFragOpen = true
	} else if r.curFragOpen {
		r.curFrag = append(r.curFrag, payload[2:]...)
	}
	if end && r.curFragOpen {
		r.curNALs = append(r.curNALs, r.curFrag)
		r.curFrag = nil
		r.curFragOpen = false
	}
}
