package plugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// MaxFrameBytes 限制单行 NDJSON 帧大小，防止恶意或异常插件撑爆 possed 64 MiB 堆上限。
const MaxFrameBytes = 4 << 20

// EventTransaction 是插件向宿主汇报长事务起止（如录屏）的事件名，用于阻止空闲回收与 daemon 交接打断。
const EventTransaction = "plugin.transaction"

// TransactionEvent 描述插件上报的有状态事务边界。
type TransactionEvent struct {
	ID     string `json:"id"`
	Action string `json:"action"` // "begin" | "end"
	Kind   string `json:"kind,omitempty"`
}

// BeginTransaction 通知宿主开始一项不可被自动交接或空闲回收打断的事务（按 txID 幂等去重）。
func (c *Conn) BeginTransaction(txID, kind string) {
	if c == nil || txID == "" {
		return
	}
	_ = c.Notify(EventTransaction, TransactionEvent{ID: txID, Action: "begin", Kind: kind})
}

// EndTransaction 通知宿主结束指定事务。
func (c *Conn) EndTransaction(txID string) {
	if c == nil || txID == "" {
		return
	}
	_ = c.Notify(EventTransaction, TransactionEvent{ID: txID, Action: "end"})
}

// RPCError 是跨进程结构化错误。
type RPCError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return e.Code + ": " + e.Message }

// HelloMessage 是插件进程在 Socketpair 上发送的首条握手帧。
type HelloMessage struct {
	Type         string   `json:"type"` // "hello"
	Protocol     int      `json:"protocol"`
	ID           string   `json:"id"`
	Version      string   `json:"version"`
	Capabilities []string `json:"capabilities,omitempty"`
}

// wireFrame 是宿主与插件间双向复用的单行 NDJSON 协议帧。
type wireFrame struct {
	ID     uint64          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Event  string          `json:"event,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

// MethodHandler 处理来自对端的 RPC 请求。
type MethodHandler func(ctx context.Context, params json.RawMessage) (any, error)

// EventHandler 处理来自对端的单向事件通知。
type EventHandler func(event string, params json.RawMessage)

// Conn 是构建在全双工连接（Socketpair / net.Conn）上的双向多路复用 NDJSON 连接。
type Conn struct {
	raw     net.Conn
	r       *bufio.Reader
	writeMu sync.Mutex

	nextID  atomic.Uint64
	mu      sync.Mutex
	pending map[uint64]chan wireFrame
	cancels map[uint64]context.CancelFunc
	methods map[string]MethodHandler
	onEvent EventHandler

	closed    chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// NewConn 包装已有全双工连接；调用方须先完成握手或直接调用 StartLoop() 启动读循环。
func NewConn(c net.Conn) *Conn {
	return &Conn{
		raw:     c,
		r:       bufio.NewReaderSize(c, 32*1024),
		pending: map[uint64]chan wireFrame{},
		cancels: map[uint64]context.CancelFunc{},
		methods: map[string]MethodHandler{},
		closed:  make(chan struct{}),
	}
}

// UnixConn 返回底层 *net.UnixConn（若支持），供 SCM_RIGHTS 传递 FD 使用。
func (c *Conn) UnixConn() *net.UnixConn {
	uc, _ := c.raw.(*net.UnixConn)
	return uc
}

// Handle 注册请求处理器。
func (c *Conn) Handle(method string, h MethodHandler) {
	c.mu.Lock()
	c.methods[method] = h
	c.mu.Unlock()
}

// OnEvent 注册事件监听器。
func (c *Conn) OnEvent(h EventHandler) {
	c.mu.Lock()
	c.onEvent = h
	c.mu.Unlock()
}

// SendHello 发送插件握手帧。
func (c *Conn) SendHello(h HelloMessage) error {
	h.Type = "hello"
	if h.Protocol == 0 {
		h.Protocol = ProtocolVersion
	}
	return c.writeLine(h)
}

// ReadHello 在给定超时内读取插件首条握手帧。
func (c *Conn) ReadHello(timeout time.Duration) (HelloMessage, error) {
	if timeout > 0 {
		_ = c.raw.SetReadDeadline(time.Now().Add(timeout))
		defer c.raw.SetReadDeadline(time.Time{})
	}
	line, err := readLineLimited(c.r, MaxFrameBytes)
	if err != nil {
		return HelloMessage{}, fmt.Errorf("read plugin hello: %w", err)
	}
	var h HelloMessage
	if err := json.Unmarshal(line, &h); err != nil {
		return HelloMessage{}, fmt.Errorf("parse plugin hello: %w", err)
	}
	if h.Type != "hello" || h.Protocol != ProtocolVersion {
		return HelloMessage{}, fmt.Errorf("invalid plugin hello (type=%q protocol=%d)", h.Type, h.Protocol)
	}
	return h, nil
}

// StartLoop 启动后台读循环；对端关闭时自动唤醒所有在途请求并取消正在执行的处理器。
func (c *Conn) StartLoop() {
	go c.readLoop()
}

// Done 在连接断开后关闭。
func (c *Conn) Done() <-chan struct{} { return c.closed }

// Close 关闭底层连接。
func (c *Conn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		err = c.raw.Close()
		c.failAll(io.EOF)
	})
	return err
}

// Call 发起 RPC 请求并等待响应；ctx 取消时发送 rpc.cancel 通知对端中止长任务。
func (c *Conn) Call(ctx context.Context, method string, params, out any) error {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	id := c.nextID.Add(1)
	ch := make(chan wireFrame, 1)

	c.mu.Lock()
	select {
	case <-c.closed:
		c.mu.Unlock()
		return errors.New("plugin connection closed")
	default:
		c.pending[id] = ch
	}
	c.mu.Unlock()

	if err := c.writeLine(wireFrame{ID: id, Method: method, Params: rawParams}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return err
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return errors.New("plugin connection closed")
		}
		if resp.Error != nil {
			return resp.Error
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		_ = c.Notify("rpc.cancel", struct {
			ID uint64 `json:"id"`
		}{ID: id})
		return ctx.Err()
	case <-c.closed:
		return errors.New("plugin connection closed")
	}
}

// Notify 发送单向事件通知，不等待响应。
func (c *Conn) Notify(event string, params any) error {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	return c.writeLine(wireFrame{Event: event, Params: rawParams})
}

func (c *Conn) writeLine(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(data) > MaxFrameBytes {
		return fmt.Errorf("frame size %d exceeds limit %d", len(data), MaxFrameBytes)
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.raw.Write(data)
	return err
}

func (c *Conn) readLoop() {
	for {
		line, err := readLineLimited(c.r, MaxFrameBytes)
		if err != nil {
			c.failAll(err)
			return
		}
		if len(line) == 0 {
			continue
		}
		var f wireFrame
		if err := json.Unmarshal(line, &f); err != nil {
			c.failAll(fmt.Errorf("malformed plugin rpc frame: %w", err))
			return
		}
		switch {
		case f.Method != "":
			go c.dispatchRequest(f)
		case f.Event != "":
			if f.Event == "rpc.cancel" {
				var p struct {
					ID uint64 `json:"id"`
				}
				if json.Unmarshal(f.Params, &p) == nil {
					c.mu.Lock()
					cancel := c.cancels[p.ID]
					c.mu.Unlock()
					if cancel != nil {
						cancel()
					}
				}
				continue
			}
			c.mu.Lock()
			h := c.onEvent
			c.mu.Unlock()
			if h != nil {
				h(f.Event, f.Params)
			}
		case f.ID != 0:
			c.mu.Lock()
			ch := c.pending[f.ID]
			delete(c.pending, f.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- f
			}
		}
	}
}

func (c *Conn) dispatchRequest(f wireFrame) {
	c.mu.Lock()
	h := c.methods[f.Method]
	c.mu.Unlock()
	if h == nil {
		_ = c.writeLine(wireFrame{
			ID:    f.ID,
			Error: &RPCError{Code: "unknown_method", Message: fmt.Sprintf("unknown method %q", f.Method)},
		})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	c.cancels[f.ID] = cancel
	c.mu.Unlock()
	defer func() {
		cancel()
		c.mu.Lock()
		delete(c.cancels, f.ID)
		c.mu.Unlock()
	}()

	res, err := h(ctx, f.Params)
	if err != nil {
		var re *RPCError
		if !errors.As(err, &re) {
			re = &RPCError{Code: "internal", Message: err.Error()}
		}
		_ = c.writeLine(wireFrame{ID: f.ID, Error: re})
		return
	}
	var raw json.RawMessage
	if res != nil {
		b, merr := json.Marshal(res)
		if merr != nil {
			_ = c.writeLine(wireFrame{ID: f.ID, Error: &RPCError{Code: "internal", Message: merr.Error()}})
			return
		}
		raw = b
	}
	_ = c.writeLine(wireFrame{ID: f.ID, Result: raw})
}

func (c *Conn) failAll(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.closed:
		return
	default:
		c.closeErr = err
		for id, ch := range c.pending {
			close(ch)
			delete(c.pending, id)
		}
		for id, cancel := range c.cancels {
			cancel()
			delete(c.cancels, id)
		}
		close(c.closed)
	}
}

// readLineLimited 读取单行 JSON（去掉换行符），严格限制最大字节数，避免 bufio.Scanner 的 64 KiB 上限或 OOM。
func readLineLimited(r *bufio.Reader, limit int) ([]byte, error) {
	var buf bytes.Buffer
	for {
		frag, isPrefix, err := r.ReadLine()
		if err != nil {
			if errors.Is(err, io.EOF) && buf.Len() > 0 {
				return buf.Bytes(), nil
			}
			return nil, err
		}
		if buf.Len()+len(frag) > limit {
			return nil, fmt.Errorf("line exceeds max frame size %d", limit)
		}
		buf.Write(frag)
		if !isPrefix {
			return buf.Bytes(), nil
		}
	}
}

// StartParentWatchdog 供插件子进程在连接建立后调用：当父进程关闭 socketpair（包括 SIGKILL），
// 200ms 后强制退出，杜绝 macOS 无 PR_SET_PDEATHSIG 导致的孤儿进程残留。
func StartParentWatchdog(c *Conn) {
	go func() {
		<-c.Done()
		time.Sleep(200 * time.Millisecond)
		os.Exit(1)
	}()
}

// FrameSignal 是单槽合并帧唤醒载荷，绝不在队列里积压历史帧事件。
type FrameSignal struct {
	SessionID   string `json:"sessionId"`
	SHMGen      uint64 `json:"shmGen"`
	Seq         uint64 `json:"seq"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Orientation int    `json:"orientation"`
}

// FrameCoalescer 按 sessionId 仅保留最新一条未消费的帧通知，避免慢消费者拖垮 possed 内存。
type FrameCoalescer struct {
	mu     sync.Mutex
	latest map[string]FrameSignal
	notify chan struct{}
}

func NewFrameCoalescer() *FrameCoalescer {
	return &FrameCoalescer{
		latest: map[string]FrameSignal{},
		notify: make(chan struct{}, 1),
	}
}

func (fc *FrameCoalescer) Push(sig FrameSignal) {
	fc.mu.Lock()
	fc.latest[sig.SessionID] = sig
	fc.mu.Unlock()
	select {
	case fc.notify <- struct{}{}:
	default:
	}
}

func (fc *FrameCoalescer) Notify() <-chan struct{} { return fc.notify }

func (fc *FrameCoalescer) Drain() []FrameSignal {
	fc.mu.Lock()
	if len(fc.latest) == 0 {
		fc.mu.Unlock()
		return nil
	}
	out := make([]FrameSignal, 0, len(fc.latest))
	for k, v := range fc.latest {
		out = append(out, v)
		delete(fc.latest, k)
	}
	fc.mu.Unlock()
	return out
}
