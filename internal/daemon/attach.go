package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"regexp"
	"strconv"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/rpc"
)

type terminalAttachParams struct {
	Terminal string               `json:"terminal"`
	Cols     int                  `json:"cols"`
	Rows     int                  `json:"rows"`
	Desktop  *rpc.DesktopIdentity `json:"desktop,omitempty"`
}

type terminalAttachResult struct {
	Cols     int  `json:"cols"`
	Rows     int  `json:"rows"`
	Running  bool `json:"running"`
	ReadOnly bool `json:"readOnly,omitempty"`
	// Held 是控制端接入时手机或另一台桌面正占着尺寸：窗口本地格子要停在 Cols×Rows 上。
	// 之后占用翻转会踢开这路接入，重新握手时再取。
	Held   bool  `json:"held,omitempty"`
	RunGen int64 `json:"runGen,omitempty"`
	// AnswerQueries 指示本路接入是否负责应答终端查询（多桌面同看一终端时仅主权端应答，避免双份回复）。
	AnswerQueries  *bool  `json:"answerQueries,omitempty"`
	SizeOwnerKind  string `json:"sizeOwnerKind,omitempty"`
	SizeOwnerLabel string `json:"sizeOwnerLabel,omitempty"`
}

// terminalAttach 把终端接到界面：先发快照，再推送之后的输出；界面发来键入和尺寸变化。
func (d *Daemon) terminalAttach(ctx context.Context, raw json.RawMessage, conn net.Conn, r *bufio.Reader) error {
	var p terminalAttachParams
	if err := rpc.Decode(raw, &p); err != nil {
		return err
	}
	// MF-2A-1：免 SSH 多流 QUIC 直连及任何缺乏本机 Unix PeerPID 的非本机连接严禁走 p.Desktop==nil 裸控回退，
	// 防止对端无桌面租约即可隐身恢复或向宿主机 PTY 注入输入。
	if p.Desktop == nil {
		_, isDirect := directPeerFingerprint(ctx)
		peerPID, hasPID := rpc.PeerPID(ctx)
		if isDirect || !hasPID || peerPID <= 0 {
			return rpc.Errorf(rpc.CodeReadOnly, "desktop identity is required for non-local terminal.attach")
		}
	}
	s := d.liveSession(p.Terminal)
	if s == nil {
		done, err := d.beginDesktopRestore(p.Desktop)
		if err != nil {
			return err
		}
		s, err = d.restoreTerminal(p.Terminal, p.Cols, p.Rows)
		done()
		if err != nil {
			return err
		}
	}
	c := &d.desktop
	c.mu.Lock()
	c.expireLocked()
	if p.Desktop == nil && (c.owner != "" || len(c.concurrent) > 0) {
		c.mu.Unlock()
		return rpc.Errorf(rpc.CodeReadOnly, "desktop control is held by another client; update Posse to view this terminal")
	}
	if p.Desktop != nil && (p.Desktop.InstanceID != d.instanceID || p.Desktop.ClientID == "") {
		c.mu.Unlock()
		return rpc.Errorf(rpc.CodeConflict, "daemon instance changed; reconnect before attaching")
	}
	legacy, sess := d.desktopSessionLocked(p.Desktop)
	controlled := p.Desktop == nil || legacy || sess != nil
	epoch, changed := c.epoch, c.changed
	if sess != nil {
		changed = sess.changed
	}
	var deskKey, deskLabel string
	if p.Desktop != nil && controlled {
		deskKey = p.Desktop.ClientID
		deskLabel = d.desktopLabelLocked(p.Desktop)
	}
	var snap []byte
	var sub host.Subscription
	var cols, rows int
	var held bool
	var answerQueries bool
	var owner host.SizeOwner
	if controlled {
		if deskKey != "" {
			snap, sub, cols, rows, held, answerQueries, owner = s.AttachDesktop(host.DesktopClient{Key: deskKey, Label: deskLabel}, p.Cols, p.Rows)
		} else {
			snap, sub = s.Attach(p.Cols, p.Rows)
			// 先接入再读：读之后的翻转会踢开这路接入，不会停在过期的结果上
			held = s.SizeHeld()
			answerQueries = true
			owner = s.SizeOwner()
			cols, rows = s.Size()
		}
	} else {
		snap, sub, cols, rows = s.WatchSize()
		owner = s.SizeOwner()
	}
	inputCtx, cancelInput := context.WithCancel(ctx)
	defer cancelInput()
	var writer *desktopWriter
	if controlled {
		writer = &desktopWriter{close: func() { cancelInput(); sub.Close(); conn.Close() }}
		if sess != nil {
			if sess.writers == nil {
				sess.writers = map[*desktopWriter]struct{}{}
			}
			sess.writers[writer] = struct{}{}
		} else {
			if c.writers == nil {
				c.writers = map[*desktopWriter]struct{}{}
			}
			c.writers[writer] = struct{}{}
		}
	}
	c.mu.Unlock()
	s.attachClients.Add(1)
	defer func() {
		s.attachClients.Add(-1)
		c.mu.Lock()
		if sess != nil {
			delete(sess.writers, writer)
		} else {
			delete(c.writers, writer)
		}
		sub.Close()
		c.mu.Unlock()
	}()
	ans := answerQueries
	rpc.WriteResult(conn, terminalAttachResult{
		Cols: cols, Rows: rows, Running: s.Running(), ReadOnly: !controlled, Held: held, RunGen: s.runGen,
		AnswerQueries: &ans, SizeOwnerKind: owner.Kind, SizeOwnerLabel: owner.Label,
	})

	w := bufio.NewWriterSize(conn, 64<<10)
	write := func(typ byte, payload []byte) error {
		// 界面卡住时不能无限阻塞；超时后断开，输出继续进内核
		conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if err := rpc.WriteFrame(w, typ, payload); err != nil {
			return err
		}
		return w.Flush()
	}
	if err := write(rpc.FrameSnapshot, snap); err != nil {
		return nil
	}

	type attachFrame struct {
		typ     byte
		payload []byte
	}
	// 读帧与写 PTY 拆开，且不在持有桌面控制锁时写 PTY：
	// 粘贴大段内容或程序短暂忙于处理输入时不再因 250ms 超时截断括号粘贴（丢失 ESC[201~），
	// 也不阻塞其他桌面端接管；连接断开后给在途帧短暂收尾窗口，避免对不读输入的 PTY 长期占住写入门禁。
	frames := make(chan attachFrame, 8)
	inputDone := make(chan struct{})
	go func() {
		defer func() {
			close(frames)
			timer := time.NewTimer(250 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-inputDone:
			case <-inputCtx.Done():
			case <-timer.C:
				cancelInput()
			}
		}()
		for {
			typ, payload, err := rpc.ReadFrame(r)
			if err != nil {
				return
			}
			if !controlled {
				continue
			}
			select {
			case frames <- attachFrame{typ: typ, payload: payload}:
			case <-inputCtx.Done():
				return
			}
		}
	}()
	go func() {
		defer close(inputDone)
		for {
			var f attachFrame
			var ok bool
			select {
			case f, ok = <-frames:
				if !ok {
					return
				}
			case <-inputCtx.Done():
				return
			}
			switch f.typ {
			case rpc.FrameInput:
				if !d.desktopInput(p.Desktop, epoch, nil) {
					return
				}
				before := s.LastInput()
				if err := s.SendContext(inputCtx, f.payload); err != nil {
					return
				}
				// 仅真实交互输入才自动清除定时任务未读（过滤鼠标、焦点报告与终端查询应答及拼帧），
				// 并通过未读代次与异步核对避免按键热路径同步阻塞在 SQLite 连接池上。
				if !s.LastInput().Equal(before) && !isTerminalQueryReply(f.payload) {
					d.noteTerminalUserInput(s, f.payload)
					d.noteScheduleWorkerInput(s, true)
				}
			case rpc.FrameResize:
				accepted := d.desktopInput(p.Desktop, epoch, func() {
					if cols, rows, ok := rpc.ParseResize(f.payload); ok && cols >= 2 && rows >= 2 {
						if deskKey != "" {
							s.ResizeDesktop(deskKey, cols, rows)
						} else {
							s.Resize(cols, rows)
						}
					}
				})
				if !accepted {
					return
				}
			}
		}
	}()

	// chunk 是广播给所有接入者的同一切片，合并时不能往它后面追加，改用本连接自己的缓冲
	var merged []byte
	for {
		select {
		case chunk, ok := <-sub.Output():
			if !ok {
				// 内核重建后断开的直接关连接，界面马上重新接入拿新快照；程序结束时通知界面退出码
				if sub.Kicked() {
					return nil
				}
				select {
				case <-s.Exited():
					write(rpc.FrameExit, []byte(strconv.Itoa(s.ExitCode())))
				case <-changed:
				case <-time.After(2 * time.Second):
				}
				return nil
			}
			sub.Received(chunk)
			// 合并已经排队的输出，减少帧数
			frame, own := chunk, false
		drain:
			for len(frame) < 256<<10 {
				select {
				case more, ok := <-sub.Output():
					if !ok {
						break drain
					}
					sub.Received(more)
					if !own {
						merged, own = append(merged[:0], frame...), true
					}
					merged = append(merged, more...)
					frame = merged
				default:
					break drain
				}
			}
			if err := write(rpc.FrameOutput, frame); err != nil {
				return nil
			}
		case <-changed:
			return nil
		case <-inputDone:
			return nil
		case <-ctx.Done():
			return nil
		}
	}
}

var terminalControlOrQueryTokenRe = regexp.MustCompile(`^(?:\x1b\[(?:<\d+;\d+;\d+[Mm]|[IO]|[\?>][\d;]*c|\??\d+;\d+R|\?(?:997;[12]|0)n|0n|\??\d+;\d+\$y|\?\d+u|[468];\d+;\d+t)|\x1b\](?:4;\d+|10|11|12);[^\x07\x1b]*(?:\x07|\x1b\\)|\x1bP(?:>\||[01][\+\$]r)[^\x1b]*\x1b\\|\x1b_G[^\x1b]*\x1b\\)`)

// isTerminalQueryReply 报告整段终端输入是否仅由终端查询应答（DA/CPR/DSR/深浅色 997/DECRPM/XTGETTCAP/DECRQSS/OSC 颜色等）
// 或同帧混入的鼠标、焦点控制报告组成，不含任何真实用户键入。
func isTerminalQueryReply(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	for len(data) > 0 {
		if m := terminalControlOrQueryTokenRe.Find(data); m != nil {
			data = data[len(m):]
			continue
		}
		// X10 鼠标报告：ESC [ M 后跟 3 个 >= 0x20 的原始字节（可能含非 UTF-8 字节）
		if len(data) >= 6 && data[0] == 0x1b && data[1] == '[' && data[2] == 'M' && data[3] >= 0x20 && data[4] >= 0x20 && data[5] >= 0x20 {
			data = data[6:]
			continue
		}
		return false
	}
	return true
}

var (
	// Kitty 键盘协议与 modifyOtherKeys 的中断按键序列（支持同帧连按与事件类型 :1 press / :2 repeat）。
	interruptKeyTokenRe = regexp.MustCompile(`^(?:\x1b\[(?:27(?:;1(?::[12])?)?|99;5(?::[12])?)u|\x1b\[27;(?:1;27|5;99)~|\x1b|\x03)`)
	// Kitty 键盘协议松键释放序列（:3u）：不能算作用户打字续写。
	kittyKeyReleaseTokenRe = regexp.MustCompile(`^\x1b\[[0-9;:]*:3u`)
)

// classifyTerminalUserInput 剥离同帧混入的焦点/鼠标/查询控制序列与 Kitty 松键释放事件后，
// 将真实按键分为 interrupt（仅由 Esc/Ctrl+C 组成）、typing（包含其他输入）或 none（无可计入按键）。
func classifyTerminalUserInput(data []byte) (interrupt, typing bool) {
	for len(data) > 0 {
		if m := terminalControlOrQueryTokenRe.Find(data); m != nil {
			data = data[len(m):]
			continue
		}
		if len(data) >= 6 && data[0] == 0x1b && data[1] == '[' && data[2] == 'M' && data[3] >= 0x20 && data[4] >= 0x20 && data[5] >= 0x20 {
			data = data[6:]
			continue
		}
		if m := kittyKeyReleaseTokenRe.Find(data); m != nil {
			data = data[len(m):]
			continue
		}
		if m := interruptKeyTokenRe.Find(data); m != nil {
			interrupt = true
			data = data[len(m):]
			continue
		}
		return false, true
	}
	return interrupt, false
}

// noteTerminalUserInput 记录用户在终端里的真实按键，区分 Esc/Ctrl+C 中断与普通续写输入；
// 若终端原本就处于 idle 状态且收到中断键，主动预约一次宽限复核，避免因状态未变化漏检。
func (d *Daemon) noteTerminalUserInput(s *session, payload []byte) {
	if s == nil {
		return
	}
	intr, typing := classifyTerminalUserInput(payload)
	if !intr && !typing {
		return
	}
	now := time.Now()
	if intr {
		s.noteInterrupt(now)
		// 跨端（终端 A 面、手机端、CLI）主动键入中断时同步暂停非空队列，排除 stopForChatSend 内部持 inFlight 发出的中断字节。
		if st := s.Agent().Status; (st == agent.StatusWorking || st == agent.StatusWaiting) && !s.chatQueue.isInFlight() {
			s.chatQueue.pauseIfNonEmpty("stopped", "")
		}
		if d != nil && s.Agent().Status == agent.StatusIdle {
			_, gen := s.agentIdentity()
			time.AfterFunc(discIdleInterruptGrace, func() {
				d.checkDiscWorkerIdle(s, gen, time.Time{})
			})
		}
		return
	}
	s.noteUserTyping(now)
	// 用户在定时回合结束后继续向该终端输入人工消息：释放定时回合归属，恢复常规未读铃铛与手机推送。
	if d != nil && !d.hasActiveScheduleRunForWorker(s.ID) {
		s.clearSchedTurnOwnership()
	}
}
