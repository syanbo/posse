package mobile

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"posse/internal/host"
)

// 终端输出流的二进制帧沿用 Orca 协议（src/shared/terminal-stream-protocol.ts）：16 字节头 + 负载，加密后走二进制帧。
const (
	opOutput        = 1
	opSnapshotStart = 2
	opSnapshotChunk = 3
	opSnapshotEnd   = 4

	// 手机侧单帧有上限；快照按块发
	snapshotChunk = 48 << 10
	maxOutput     = 256 << 10
)

func streamFrame(op byte, sid uint32, seq uint64, payload []byte) []byte {
	b := make([]byte, 16, 16+len(payload))
	b[0], b[1], b[2] = 0x74, 1, op
	binary.LittleEndian.PutUint32(b[4:], sid)
	binary.LittleEndian.PutUint32(b[8:], uint32(seq>>32))
	binary.LittleEndian.PutUint32(b[12:], uint32(seq))
	return append(b, payload...)
}

// utf8Complete 返回 b 中完整 UTF-8 字符的前缀长度：手机按帧各自解码文本，字符不能被拆到两帧。
func utf8Complete(b []byte) int {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if !utf8.RuneStart(b[i]) {
			continue
		}
		if r, _ := utf8.DecodeRune(b[i:]); r == utf8.RuneError && !utf8.FullRune(b[i:]) {
			return i
		}
		break
	}
	return len(b)
}

type viewport struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

type termResumeReq struct {
	Epoch uint64 `json:"epoch"`
	Seq   uint64 `json:"seq"`
}

type resumableTerminal interface {
	WatchResume(epoch, seq uint64) (delta, snap []byte, resumed bool, curEpoch, curSeq uint64, sub host.Subscription)
}

func (c *conn) subscribeTerminal(id string, p json.RawMessage) error {
	var a struct {
		Terminal string         `json:"terminal"`
		Viewport *viewport      `json:"viewport"`
		Resume   *termResumeReq `json:"resume"`
	}
	if err := json.Unmarshal(p, &a); err != nil {
		return errorf("invalid_params", "%v", err)
	}
	// 先在读循环登记流上下文，确保紧随其后的 terminal.unsubscribe 能取消尚未完成 Restore 的订阅；
	// 耗时可能拉起子进程的 Restore() 移至独立协程，不阻塞读循环。
	ctx := c.startStream(id)
	go func() {
		t := c.srv.host.Terminal(a.Terminal)
		if t == nil {
			// 首页列着还没恢复的终端，点开时才拉起
			t = c.srv.host.Restore(a.Terminal)
		}
		if ctx.Err() != nil {
			return
		}
		if t == nil {
			c.stopStream(id)
			c.replyOrFail(id, nil, errorf("not_found", "terminal %s not found", a.Terminal))
			return
		}
		key := holdKey()
		// 手机看着的时候终端按手机屏幕排版，离开后恢复成界面的尺寸
		if v := a.Viewport; v != nil && v.Cols >= 20 && v.Rows >= 8 && t.Running() {
			t.HoldSize(key, min(v.Cols, 500), min(v.Rows, 200))
		}
		c.terminalStream(ctx, id, t, key, a.Resume)
	}()
	return nil
}

// holdKey 是一路流在 HoldSize 里的 key：要能区分同时看着的几路流，之后宿主独立成进程时它会跨进程传，所以用字符串。
// 不用临时对象的地址：没人持有它，GC 后新分配的会落在同一个地址上，撞上还在看的另一路。
func holdKey() string { return fmt.Sprintf("mobile:%d", holdSeq.Add(1)) }

var holdSeq atomic.Uint64

// terminalStream 先发快照（或 posse.termresume.v1 增量续接）再推实时输出。
// 尺寸变了（另一台手机或界面）就重发一份快照，手机据此重排。
func (c *conn) terminalStream(ctx context.Context, id string, t host.Terminal, key string, resumeReq *termResumeReq) {
	defer t.ReleaseSize(key)
	viewKey := "term:" + id
	c.watchView(viewKey, t.Info().ID)
	defer c.unwatchView(viewKey)
	sid := c.srv.streamID()
	var seq uint64
	kind := "scrollback"
	// colors 是程序按它配色的那套（窗口终端在用的），手机照它画终端；变了推一条 colors。
	// 只给声明了 posse.termcolors.v1 的手机：旧版客户端不认这条消息
	colors, withColors := t.Colors(), c.hasCapability(termColorsCap)
	inlineImages := t.ImageLimit() > 0
	withResume := c.hasCapability(termResumeCap)
	rt, hasRT := t.(resumableTerminal)
	tryResume := resumeReq != nil && withResume && hasRT
	for {
		var snap []byte
		var delta []byte
		var sub host.Subscription
		var epoch uint64
		resumed := false
		if hasRT {
			var reqEpoch, reqSeq uint64
			if tryResume {
				reqEpoch, reqSeq = resumeReq.Epoch, resumeReq.Seq
			}
			var curSeq uint64
			delta, snap, resumed, epoch, curSeq, sub = rt.WatchResume(reqEpoch, reqSeq)
			if resumed {
				seq = reqSeq
			} else {
				seq = curSeq
			}
		} else {
			snap, sub = t.Watch()
		}
		tryResume = false
		cols, rows := t.Size()
		inlineImages = t.ImageLimit() > 0
		if kind == "scrollback" {
			msg := map[string]any{"type": "subscribed", "streamId": sid, "cols": cols, "rows": rows, "displayMode": "auto", "inlineImages": inlineImages}
			if withColors {
				msg["colors"] = colors
			}
			if epoch != 0 {
				msg["epoch"] = epoch
				msg["seq"] = seq
			}
			if resumed {
				msg["resumed"] = true
			}
			if c.stream(id, msg) != nil {
				sub.Close()
				return
			}
		}
		var initCarry []byte
		if resumed {
			// 增量续接：跳过快照重置，仅按 UTF-8 完整边界发出断链期间的增量输出。
			rem := delta
			for len(rem) > 0 {
				chunk := rem[:min(len(rem), maxOutput)]
				n := utf8Complete(chunk)
				if n == 0 {
					initCarry = append([]byte(nil), rem...)
					break
				}
				seq += uint64(n)
				if c.sendBinary(streamFrame(opOutput, sid, seq, chunk[:n])) != nil {
					sub.Close()
					return
				}
				rem = rem[n:]
			}
		} else {
			if kind == "resized" && !c.waitForeground(ctx) {
				sub.Close()
				return
			}
			metaMap := map[string]any{"kind": kind, "cols": cols, "rows": rows, "displayMode": "auto", "seq": seq}
			if epoch != 0 {
				metaMap["epoch"] = epoch
			}
			meta, _ := json.Marshal(metaMap)
			ok := c.sendBinary(streamFrame(opSnapshotStart, sid, seq, meta)) == nil
			for len(snap) > 0 && ok {
				n := utf8Complete(snap[:min(len(snap), snapshotChunk)])
				if n == 0 {
					n = min(len(snap), snapshotChunk)
				}
				ok = c.sendBinary(streamFrame(opSnapshotChunk, sid, seq, snap[:n])) == nil
				snap = snap[n:]
			}
			if !ok || c.sendBinary(streamFrame(opSnapshotEnd, sid, seq, nil)) != nil {
				sub.Close()
				return
			}
		}
		kind = "resized"
		var watch *host.Colors
		if withColors {
			watch = &colors
		}
		switch c.pump(ctx, id, sid, &seq, initCarry, t, sub, cols, rows, watch, &inlineImages) {
		case pumpStop:
			sub.Close()
			return
		case pumpExited:
			if !c.waitForeground(ctx) {
				sub.Close()
				return
			}
			c.stream(id, map[string]any{"type": "end"})
			c.endStream(id)
			return
		}
		sub.Close()
	}
}

const (
	pumpStop = iota
	pumpExited
	pumpResync
)

// termColorsCap 是手机能照电脑的配色画终端（订阅时的 colors、配色变了推的 colors 消息）
const termColorsCap = "posse.termcolors.v1"

// termResumeCap 是手机支持按 (epoch, seq) 增量续接终端流，避免重连整屏复位
const termResumeCap = "posse.termresume.v1"

// pump 转发输出直到流被取消、程序结束，或需要重发快照（尺寸变化、接入者跟不上被断开）。
// 连接处于后台（background=true）时暂停向冻结 socket 写出，仅排空 sub.Output 并置脏标记；
// 回前台后若有漏出内容则一次性 resync，无新输出则零成本继续。终端 HoldSize 在后台保持不变。
func (c *conn) pump(ctx context.Context, id string, sid uint32, seq *uint64, carry []byte, t host.Terminal, sub host.Subscription, cols, rows int, colors *host.Colors, inlineImages *bool) int {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		if c.background.Load() {
			bgDirty := len(carry) > 0
			carry = nil
			exited := false
			for c.background.Load() {
				// 每轮重新获取 foregroundSignal：若期间发生瞬时前后台切换关闭旧通道后又回到后台，
				// 必须拿到新的未关闭 c.fgCh 阻塞休眠，避免在已关闭通道上 100% CPU 空转或提前跳出后台停写。
				fg := c.foregroundSignal()
				if exited {
					select {
					case <-ctx.Done():
						return pumpStop
					case <-fg:
					}
					continue
				}
				select {
				case <-ctx.Done():
					return pumpStop
				case <-fg:
				case chunk, ok := <-sub.Output():
					if !ok {
						if !t.Running() {
							exited = true
							continue
						}
						bgDirty = true
						exited = true
						continue
					}
					sub.Received(chunk)
					bgDirty = true
				}
			}
			if ctx.Err() != nil {
				return pumpStop
			}
			if !t.Running() {
				return pumpExited
			}
			if bgDirty {
				return pumpResync
			}
			if c2, r2 := t.Size(); c2 != cols || r2 != rows {
				return pumpResync
			}
		}
		select {
		case <-ctx.Done():
			return pumpStop
		case <-tick.C:
			if c.background.Load() {
				continue
			}
			if c2, r2 := t.Size(); c2 != cols || r2 != rows {
				return pumpResync
			}
			if now := t.Colors(); colors != nil && now != *colors {
				*colors = now
				if c.stream(id, map[string]any{"type": "colors", "colors": now}) != nil {
					return pumpStop
				}
			}
			if nowImg := t.ImageLimit() > 0; inlineImages != nil && nowImg != *inlineImages {
				*inlineImages = nowImg
				if c.stream(id, map[string]any{"type": "inlineImages", "inlineImages": nowImg}) != nil {
					return pumpStop
				}
			}
			continue
		case chunk, ok := <-sub.Output():
			if !ok {
				if c.background.Load() {
					// 刚切入后台 0..500ms 窗口内订阅关闭：交由顶部后台循环统一挂起等待回前台，绝不向冻结 socket 写帧。
					continue
				}
				if !t.Running() {
					return pumpExited
				}
				return pumpResync
			}
			sub.Received(chunk)
			if c.background.Load() {
				// 刚切后台期间到达的输出先记脏，转入外层后台停写等待回前台统一 resync。
				carry = append(carry, chunk...)
				continue
			}
			buf := append(carry, chunk...)
		drain:
			for len(buf) < maxOutput {
				select {
				case more, ok := <-sub.Output():
					if !ok {
						break drain
					}
					sub.Received(more)
					buf = append(buf, more...)
				default:
					break drain
				}
			}
			n := utf8Complete(buf)
			carry = append([]byte(nil), buf[n:]...)
			if n == 0 {
				continue
			}
			*seq += uint64(n)
			if c.sendBinary(streamFrame(opOutput, sid, *seq, buf[:n])) != nil {
				return pumpStop
			}
		}
	}
}
