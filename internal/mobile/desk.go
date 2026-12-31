package mobile

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// 手机看 Mac 桌面（Posse 扩展 posse.desk.v1，方案见 docs/plans/phone-desktop.md）。
// 画面和输入走 UDP，这里只管订阅：desk.subscribe 是一个流，第一条是 ready（端口、编码、nonce），
// 之后推 state，结束时推 end。手机退订、连接断开都会停掉采集。

// DeskRequest 是一次订阅交给常驻进程的参数。
type DeskRequest struct {
	DeviceID string // 认证后的设备 ID（来自握手 token，不信客户端自报）；Mac 端 desk.watch 为空
	Device   string // 手机的名字，桌面手机页显示"谁在看"
	// Secret 和 Nonce 派生 UDP 两个方向的密钥（desk.DeriveKeys）
	Secret     []byte
	Nonce      []byte
	LongEdge   int      // 手机屏幕长边的像素，只限制自动清晰度
	Codecs     []string // 手机能硬解的编码，按偏好排
	Display    uint32   // 手机记着的上次看的屏（CGDirectDisplayID），0 或已经不在了看主屏
	FPS        uint32   // 手机手选的帧率上限（60、30、15），0 是跟着码率自动选
	Resolution uint32   // 720、1080、1440，0 是自动
}

// DeskResumeRequest 是同设备新连接经 desk.resume 原地续接在保桌面会话的参数。
type DeskResumeRequest struct {
	DeviceID string
	Device   string
	Token    string
	Secret   []byte
	Nonce    []byte
	Codecs   []string
}

// DeskResumeProvider 是可选接口，供常驻进程支持远程桌面跨连接续接与设备撤销即时终止。
type DeskResumeProvider interface {
	DeskResume(ctx context.Context, req DeskResumeRequest, notify func(DeskEvent)) (DeskReady, error)
	DeskRevoke(deviceIDs []string)
}

// DeskVirtualDisplaySpec 是手机端请求创建、原地重配或销毁（宽高为 0）Mac 虚拟屏的参数。
type DeskVirtualDisplaySpec struct {
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	HiDPI       bool    `json:"hiDPI"`
	RefreshRate float64 `json:"refreshRate,omitempty"`
	Primary     bool    `json:"primary,omitempty"`
}

// DeskReady 是采集已经开始、UDP 已经在听。
type DeskReady struct {
	Port  int    `json:"port"`
	Codec string `json:"codec"`
	// TSHost 和 TSPort 是 Mac 内置 Tailscale 节点的地址与 UDP 端口；未启用内置 Tailscale 时为空
	TSHost string `json:"-"`
	TSPort int    `json:"-"`
	// Relay 是 UDP 中转的地址，RelayToken 是这次观看在中转上的令牌；没配中转时为空
	Relay      string `json:"-"`
	RelayToken []byte `json:"-"`
	// Punch 是打洞的 Mac 一侧（desk.punch）：手机报来它接收 socket 的公网地址，
	// 返回 Mac 出口 socket 的公网地址并开始向手机发打洞包。没配中转时为空
	Punch func(ctx context.Context, phone string) (string, error) `json:"-"`
	// Display 切到另一块屏（desk.display），切好后经 notify 推新的 displays 事件
	Display func(id uint32) error `json:"-"`
	// Window 只看一个窗口（desk.window），切好后同样推 displays 事件，带上 window
	Window func(id uint32) error `json:"-"`
	// Windows 是当前能单独看的窗口（desk.windows），返回 {"windows":[...]} 的 JSON
	Windows func(ctx context.Context) (json.RawMessage, error) `json:"-"`
	// FPS 换手选的帧率上限（desk.fps），0 是回到自动；不重开采集，立即生效
	FPS        func(fps uint32) error              `json:"-"`
	Resolution func(context.Context, uint32) error `json:"-"`
	// Shielded 表示订阅开始时电脑实体屏已处于隐私黑屏遮罩中；Shield 支持从手机远程开关该遮罩（desk.shield）。
	Shielded bool                                             `json:"-"`
	Shield   func(ctx context.Context, on bool) (bool, error) `json:"-"`
	// VirtualDisplay 支持从手机按设备比例创建、原地重配或销毁原生虚拟显示器（desk.virtualDisplay）。
	VirtualDisplay func(spec DeskVirtualDisplaySpec) error `json:"-"`
	// MoveActiveWindow 将指定窗口（id > 0）或当前前台活跃窗口（id == 0）移入虚拟屏居中适配（desk.moveActiveWindow）。
	MoveActiveWindow func(windowID uint32) error `json:"-"`
	// Pause 进入或退出显式后台暂停态（desk.pause），返回实际暂停态与宽限秒数。
	Pause func(paused bool) (pausedNow bool, graceSec int, err error) `json:"-"`
	// Unsubscribe 显式关闭整个远程桌面会话（desk.unsubscribe），与连接断开进入 Detached 宽限区分。
	Unsubscribe func() `json:"-"`
	// ResumeToken 供同设备跨连接经 desk.resume 原地续接；仅内存、仅经 E2EE ready 帧下发，每次续接轮换。
	ResumeToken    string `json:"-"`
	PauseGraceSec  int    `json:"-"`
	DetachGraceSec int    `json:"-"`
	Resumed        bool   `json:"-"`
}

// DeskEvent 是订阅期间推给手机的事件。Type 是 state 或 end；State、Reason 是固定的词，见 docs/features/mobile.md。
// Type 为 displays 时带 Mac 上所有的屏（desk.Display 的列表）和正在看的那块；只看一个窗口时 Window 是它，
// Gone 是正在看的窗口没了、回到了整块屏。
type DeskEvent struct {
	Type     string `json:"type"`
	State    string `json:"state,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Current  uint32 `json:"current,omitempty"`
	Displays any    `json:"displays,omitempty"`
	Window   any    `json:"window,omitempty"`
	Gone     bool   `json:"gone,omitempty"`
}

// DeskError 是订阅失败的理由，原样作为错误码交给手机（busy、locked、permission_screen 等）。
func DeskError(code, msg string) error { return &rpcError{code, msg} }

// DeskErrorParts 拆解由 DeskError 构造的结构化错误码与文案，便于桌面端 RPC 透传为 *rpc.Error。
func DeskErrorParts(err error) (code, msg string, ok bool) {
	var re *rpcError
	if errors.As(err, &re) {
		return re.code, re.msg, true
	}
	return "", "", false
}

// deskSecret 是派生 UDP 密钥的材料：这条连接两个方向的会话密钥，主机发出的在前。
// 它们从不出现在线上，连接一断就作废。会话 ID 不能用：它明文写在每一帧的头里。
func (s *session) deskSecret() []byte {
	out := make([]byte, 0, 64)
	out = append(out, s.sendKey[:]...)
	return append(out, s.recvKey[:]...)
}

func (c *conn) deskSubscribe(id string, raw json.RawMessage) error {
	if !c.hasCapability("posse.desk.v1") {
		return c.failHigh(id, "unsupported", "client did not declare posse.desk.v1")
	}
	var p struct {
		Width   int      `json:"width"`
		Height  int      `json:"height"`
		Codecs  []string `json:"codecs"`
		Display uint32   `json:"display"`
		// 不按数字解：旧手机不带，带了认不出的值也只当自动，不让整个订阅失败
		FPS        json.RawMessage `json:"fps"`
		Resolution json.RawMessage `json:"resolution"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Width <= 0 || p.Height <= 0 {
		return c.failHigh(id, "bad_params", "width and height are required")
	}
	nonce := make([]byte, 16)
	rand.Read(nonce)
	req := DeskRequest{
		DeviceID:   c.deviceID,
		Device:     c.srv.pair.device(c.deviceID).Name,
		Secret:     c.sess.deskSecret(),
		Nonce:      nonce,
		LongEdge:   max(p.Width, p.Height),
		Codecs:     p.Codecs,
		Display:    p.Display,
		FPS:        deskFPS(p.FPS),
		Resolution: deskResolution(p.Resolution),
	}
	return c.runDeskAttach(id, nonce, func(ctx context.Context, notify func(DeskEvent)) (DeskReady, error) {
		return c.srv.host.Desk(ctx, req, notify)
	})
}

// deskResumeRPC 是 desk.resume：同设备新连接携带 resumeToken 原地挂回处于暂停或分离宽限中的桌面会话。
func (c *conn) deskResumeRPC(id string, raw json.RawMessage) error {
	if !c.hasCapability("posse.desk.v1") {
		return c.failHigh(id, "unsupported", "client did not declare posse.desk.v1")
	}
	dp, ok := c.srv.host.(DeskResumeProvider)
	if !ok {
		return c.failHigh(id, "session_ended", "desktop session ended")
	}
	var p struct {
		Token  string   `json:"token"`
		Codecs []string `json:"codecs"`
		Width  int      `json:"width"`
		Height int      `json:"height"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Token == "" {
		return c.failHigh(id, "session_ended", "desktop session ended")
	}
	nonce := make([]byte, 16)
	rand.Read(nonce)
	req := DeskResumeRequest{
		DeviceID: c.deviceID,
		Device:   c.srv.pair.device(c.deviceID).Name,
		Token:    p.Token,
		Secret:   c.sess.deskSecret(),
		Nonce:    nonce,
		Codecs:   p.Codecs,
	}
	return c.runDeskAttach(id, nonce, func(ctx context.Context, notify func(DeskEvent)) (DeskReady, error) {
		return dp.DeskResume(ctx, req, notify)
	})
}

func (c *conn) runDeskAttach(id string, nonce []byte, attach func(ctx context.Context, notify func(DeskEvent)) (DeskReady, error)) error {
	// 一条连接同时只看一次，新的订阅换掉旧的
	ctx, gen := c.startKeyedStream("desk")
	// 拉起采集或跨连接挂载不能占着这条连接串行处理请求的循环
	go func() {
		defer c.endStreamGen("desk", gen)
		ended := make(chan struct{})
		// 采集一开始就报屏列表或 resume 补推状态，可能比 ready 还早：ready 发出去之前的事件先攒着，手机总是先收到 ready
		var nmu sync.Mutex
		var held []DeskEvent
		readySent := false
		endedSent := false
		notify := func(e DeskEvent) {
			nmu.Lock()
			defer nmu.Unlock()
			if endedSent {
				return
			}
			if !readySent && e.Type != "end" {
				held = append(held, e)
				return
			}
			if ctx.Err() == nil || e.Type == "end" {
				c.stream(id, e)
			}
			if e.Type == "end" {
				endedSent = true
				close(ended)
			}
		}
		ready, err := attach(ctx, notify)
		if err != nil {
			c.replyOrFail(id, nil, err)
			return
		}
		frame := map[string]any{
			"type": "ready", "port": ready.Port, "codec": ready.Codec,
			"nonceB64": base64.StdEncoding.EncodeToString(nonce),
			// 手机缺包时可以点名补发（desk.PacketNack）；旧电脑不认，手机照旧直接要关键帧
			"nack": true,
			// 认 input 里的密码事件（desk.EventPassword）：手机看到才发，旧电脑照旧发文字加回车
			"password": true,
			// 认 subscribe 的 fps 和 desk.fps（手选帧率）：手机看到才显示入口
			"fps":        true,
			"fps120":     true,
			"resolution": true,
			"shielded":   ready.Shielded,
		}
		if ready.Shield != nil {
			frame["shield"] = true
		}
		if ready.VirtualDisplay != nil {
			frame["virtualDisplay"] = true
		}
		if ready.MoveActiveWindow != nil {
			frame["moveActiveWindow"] = true
		}
		if ready.Pause != nil {
			frame["pause"] = true
		}
		if ready.ResumeToken != "" {
			frame["resume"] = map[string]any{
				"token":          ready.ResumeToken,
				"graceSec":       ready.PauseGraceSec,
				"detachGraceSec": ready.DetachGraceSec,
			}
		}
		if ready.Resumed {
			frame["resumed"] = true
		}
		if ready.TSHost != "" && ready.TSPort > 0 {
			frame["tsHost"] = ready.TSHost
			frame["tsPort"] = ready.TSPort
		}
		if ready.Relay != "" {
			frame["relay"] = ready.Relay
			frame["relayTokenB64"] = base64.StdEncoding.EncodeToString(ready.RelayToken)
		}
		c.smu.Lock()
		c.desk, c.deskGen, c.deskCtx = &ready, gen, ctx
		c.smu.Unlock()
		defer func() {
			c.smu.Lock()
			if c.deskGen == gen {
				c.desk = nil
			}
			c.smu.Unlock()
		}()
		c.stream(id, frame)
		// 在锁里补发，之后到的事件排在它们后面
		nmu.Lock()
		readySent = true
		for _, e := range held {
			if ctx.Err() == nil {
				c.stream(id, e)
			}
		}
		held = nil
		nmu.Unlock()
		select {
		case <-ended:
		case <-c.ctx.Done():
		}
	}()
	return nil
}

// deskPauseRPC 是 desk.pause：通知当前连接的桌面会话进入或退出显式暂停态。
func (c *conn) deskPauseRPC(id string, raw json.RawMessage) error {
	var p *struct {
		Paused *bool `json:"paused"`
	}
	if json.Unmarshal(raw, &p) != nil || p == nil || p.Paused == nil {
		return c.failHigh(id, "bad_params", "paused is required")
	}
	c.smu.Lock()
	var pauseFn func(bool) (bool, int, error)
	if c.desk != nil && c.deskCtx.Err() == nil {
		pauseFn = c.desk.Pause
	}
	c.smu.Unlock()
	if pauseFn == nil {
		return c.failHigh(id, "unavailable", "not watching the desktop")
	}
	want := *p.Paused
	// 写控制管道与等待 caster 命令回执不占住连接的串行请求循环
	return c.async(id, func() error {
		pausedNow, graceSec, err := pauseFn(want)
		c.replyOrFail(id, map[string]any{"paused": pausedNow, "graceSec": graceSec}, err)
		return nil
	})
}

// deskPunchRPC 是 desk.punch：这条连接正在看桌面、经中转收画面时，打洞改成直连。
func (c *conn) deskPunchRPC(id string, raw json.RawMessage) error {
	var p struct {
		Addr string `json:"addr"`
	}
	json.Unmarshal(raw, &p)
	c.smu.Lock()
	var punch func(context.Context, string) (string, error)
	if c.desk != nil {
		punch = c.desk.Punch
	}
	c.smu.Unlock()
	if punch == nil {
		return c.failHigh(id, "unavailable", "not watching the desktop through a relay")
	}
	// 探测要等中转回一趟，不占住这条连接的请求队列
	return c.async(id, func() error {
		ctx, cancel := context.WithTimeout(c.ctx, 2*time.Second)
		defer cancel()
		addr, err := punch(ctx, p.Addr)
		c.replyOrFail(id, map[string]string{"addr": addr}, err)
		return nil
	})
}

// deskDisplayRPC 是 desk.display：这条连接正在看桌面时切到另一块屏。只把要求交给采集子进程就回，
// 切好了（或者那块屏已经不在、没切）由流里新的 displays 事件告诉手机。
func (c *conn) deskDisplayRPC(id string, raw json.RawMessage) error {
	var p struct {
		ID uint32 `json:"id"`
	}
	if json.Unmarshal(raw, &p) != nil || p.ID == 0 {
		return c.failHigh(id, "bad_params", "id is required")
	}
	c.smu.Lock()
	var display func(uint32) error
	if c.desk != nil {
		display = c.desk.Display
	}
	c.smu.Unlock()
	if display == nil {
		return c.failHigh(id, "unavailable", "not watching the desktop")
	}
	if err := display(p.ID); err != nil {
		return c.failHigh(id, "unavailable", err.Error())
	}
	return c.replyHigh(id, map[string]any{"requested": p.ID})
}

// deskWindowsRPC 是 desk.windows：正在看桌面时列出能单独看的窗口。要等采集子进程回，不占住请求队列。
func (c *conn) deskWindowsRPC(id string) error {
	c.smu.Lock()
	var list func(context.Context) (json.RawMessage, error)
	if c.desk != nil {
		list = c.desk.Windows
	}
	c.smu.Unlock()
	if list == nil {
		return c.failHigh(id, "unavailable", "not watching the desktop")
	}
	return c.async(id, func() error {
		b, err := list(c.ctx)
		c.replyOrFail(id, b, err)
		return nil
	})
}

// deskWindowRPC 是 desk.window：正在看桌面时只看一个窗口。和 desk.display 一样只交给子进程就回，
// 切好了由 displays 事件告诉手机。
func (c *conn) deskWindowRPC(id string, raw json.RawMessage) error {
	var p struct {
		ID uint32 `json:"id"`
	}
	if json.Unmarshal(raw, &p) != nil || p.ID == 0 {
		return c.failHigh(id, "bad_params", "id is required")
	}
	c.smu.Lock()
	var window func(uint32) error
	if c.desk != nil {
		window = c.desk.Window
	}
	c.smu.Unlock()
	if window == nil {
		return c.failHigh(id, "unavailable", "not watching the desktop")
	}
	if err := window(p.ID); err != nil {
		return c.failHigh(id, "unavailable", err.Error())
	}
	return c.replyHigh(id, map[string]any{"requested": p.ID})
}

// deskFPS 把手机报的帧率规整成能手选的档位（120、60、30、15 及小窗贴边省电 5），缺省、别的数、不是数字都当自动（0）。
func deskFPS(raw json.RawMessage) uint32 {
	var v float64
	if json.Unmarshal(raw, &v) != nil {
		return 0
	}
	switch v {
	case 120, 60, 30, 15, 5:
		return uint32(v)
	}
	return 0
}

// deskFPSRPC 是 desk.fps：正在看桌面时换手选的帧率上限，fps 缺省或认不出的值是回到自动。
// 只交给常驻进程就回，回复带上实际用的值。
func (c *conn) deskFPSRPC(id string, raw json.RawMessage) error {
	var p struct {
		FPS json.RawMessage `json:"fps"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return c.failHigh(id, "bad_params", "params must be an object")
	}
	fps := deskFPS(p.FPS)
	c.smu.Lock()
	var set func(uint32) error
	if c.desk != nil {
		set = c.desk.FPS
	}
	c.smu.Unlock()
	if set == nil {
		return c.failHigh(id, "unavailable", "not watching the desktop")
	}
	if err := set(fps); err != nil {
		return c.failHigh(id, "unavailable", err.Error())
	}
	return c.replyHigh(id, map[string]any{"fps": fps})
}

// deskResolution 把手机报的清晰度规整成能手选的档位（720、1080、1440），缺省、别的数、不是数字都当自动（0）。
func deskResolution(raw json.RawMessage) uint32 {
	var v float64
	if json.Unmarshal(raw, &v) != nil {
		return 0
	}
	switch v {
	case 720, 1080, 1440:
		return uint32(v)
	}
	return 0
}

var deskResolutionTimeout = 3 * time.Second

// deskResolutionRPC 不占住连接的请求循环；一条连接只留一个有期限的等待。
func (c *conn) deskResolutionRPC(id string, raw json.RawMessage) error {
	var p *struct {
		Resolution json.RawMessage `json:"resolution"`
	}
	if json.Unmarshal(raw, &p) != nil || p == nil {
		return c.failHigh(id, "bad_params", "params must be an object")
	}
	resolution := deskResolution(p.Resolution)
	c.smu.Lock()
	if c.desk == nil || c.desk.Resolution == nil || c.deskCtx.Err() != nil {
		c.smu.Unlock()
		return c.failHigh(id, "unavailable", "not watching the desktop")
	}
	if c.deskResolutionBusy {
		c.smu.Unlock()
		return c.failHigh(id, "busy", "desktop resolution change is already in progress")
	}
	set, gen := c.desk.Resolution, c.deskGen
	ctx, cancel := context.WithTimeout(c.deskCtx, deskResolutionTimeout)
	c.deskResolutionBusy = true
	c.smu.Unlock()
	go func() {
		defer cancel()
		err := set(ctx, resolution)
		c.smu.Lock()
		stale := c.deskGen != gen || c.streamGen["desk"] != gen
		c.deskResolutionBusy = false
		c.smu.Unlock()
		switch {
		case stale || ctx.Err() == context.Canceled:
			c.fail(id, "unavailable", "not watching the desktop")
		case ctx.Err() == context.DeadlineExceeded:
			c.fail(id, "timeout", "desktop resolution change timed out")
		default:
			c.replyOrFail(id, map[string]any{"resolution": resolution}, err)
		}
	}()
	return nil
}

var deskShieldTimeout = 3 * time.Second

// deskShieldRPC 是 desk.shield：正在看桌面时从手机开关电脑实体屏隐私黑屏保护。
func (c *conn) deskShieldRPC(id string, raw json.RawMessage) error {
	var p *struct {
		On *bool `json:"on"`
	}
	if json.Unmarshal(raw, &p) != nil || p == nil || p.On == nil {
		return c.failHigh(id, "bad_params", "on is required")
	}
	want := *p.On
	c.smu.Lock()
	if c.desk == nil || c.deskCtx.Err() != nil {
		c.smu.Unlock()
		return c.failHigh(id, "unavailable", "not watching the desktop")
	}
	if c.desk.Shield == nil {
		c.smu.Unlock()
		return c.failHigh(id, "unavailable", "desktop privacy shield is unavailable")
	}
	if c.deskShieldBusy {
		c.smu.Unlock()
		return c.failHigh(id, "busy", "desktop privacy shield change is already in progress")
	}
	set, gen := c.desk.Shield, c.deskGen
	ctx, cancel := context.WithTimeout(c.deskCtx, deskShieldTimeout)
	c.deskShieldBusy = true
	c.smu.Unlock()
	go func() {
		defer cancel()
		shielded, err := set(ctx, want)
		c.smu.Lock()
		stale := c.deskGen != gen || c.streamGen["desk"] != gen
		c.deskShieldBusy = false
		c.smu.Unlock()
		switch {
		case stale || ctx.Err() == context.Canceled:
			c.fail(id, "unavailable", "not watching the desktop")
		case ctx.Err() == context.DeadlineExceeded:
			c.fail(id, "timeout", "desktop privacy shield change timed out")
		default:
			c.replyOrFail(id, map[string]any{"shielded": shielded}, err)
		}
	}()
	return nil
}

// deskVirtualDisplayRPC 是 desk.virtualDisplay：按手机比例创建、原地重配或销毁（宽高为 0）Mac 原生虚拟屏。
func (c *conn) deskVirtualDisplayRPC(id string, raw json.RawMessage) error {
	var p *DeskVirtualDisplaySpec
	if json.Unmarshal(raw, &p) != nil || p == nil {
		return c.failHigh(id, "bad_params", "params must be an object")
	}
	if p.Width < 0 || p.Height < 0 || (p.Width == 0) != (p.Height == 0) {
		return c.failHigh(id, "bad_params", "width and height must both be zero or positive")
	}
	c.smu.Lock()
	var fn func(DeskVirtualDisplaySpec) error
	if c.desk != nil && c.deskCtx.Err() == nil {
		fn = c.desk.VirtualDisplay
	}
	c.smu.Unlock()
	if fn == nil {
		return c.failHigh(id, "unavailable", "virtual display is unavailable")
	}
	spec := *p
	return c.async(id, func() error {
		if err := fn(spec); err != nil {
			c.replyOrFail(id, nil, err)
			return nil
		}
		return c.reply(id, map[string]any{
			"width":       spec.Width,
			"height":      spec.Height,
			"hiDPI":       spec.HiDPI,
			"refreshRate": spec.RefreshRate,
			"primary":     spec.Primary,
		})
	})
}

// deskMoveActiveWindowRPC 是 desk.moveActiveWindow：将指定窗口（可选 id）或当前前台活跃窗口移入虚拟屏居中适配。
func (c *conn) deskMoveActiveWindowRPC(id string, raw json.RawMessage) error {
	var p struct {
		ID uint32 `json:"id"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		if json.Unmarshal(raw, &p) != nil {
			return c.failHigh(id, "bad_params", "params must be an object")
		}
	}
	c.smu.Lock()
	var fn func(uint32) error
	if c.desk != nil && c.deskCtx.Err() == nil {
		fn = c.desk.MoveActiveWindow
	}
	c.smu.Unlock()
	if fn == nil {
		return c.failHigh(id, "unavailable", "move active window is unavailable")
	}
	winID := p.ID
	return c.async(id, func() error {
		if err := fn(winID); err != nil {
			c.replyOrFail(id, nil, err)
			return nil
		}
		return c.reply(id, map[string]any{"moved": true, "id": winID})
	})
}

func (c *conn) deskUnsubscribe(id string) error {
	c.smu.Lock()
	var unsub func()
	if c.desk != nil {
		unsub = c.desk.Unsubscribe
	}
	c.smu.Unlock()
	if unsub != nil {
		unsub()
	}
	c.stopStream("desk")
	return c.async(id, func() error {
		return c.reply(id, map[string]any{"unsubscribed": true})
	})
}
