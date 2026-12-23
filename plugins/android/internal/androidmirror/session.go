package androidmirror

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const serverSHA256 = "deacb991ed2509715160ffdc7907e47b4160eb30d1566217e9047fd5b8850cae"

type Client struct {
	ADBPath, ServerPath string
	Video               *VideoOptions
	bridgePort          int
}
type VideoOptions struct {
	MaxSize           int
	MaxFPS            int
	BitRate           int
	Encoder           string
	ClipboardAutosync bool
	ShowTouches       bool
}
type Device struct {
	ID, Name, State, Transport string
}

func (c Client) Devices(ctx context.Context) ([]Device, error) {
	out, err := c.adb(ctx, "devices", "-l")
	if err != nil {
		return nil, err
	}
	return parseDevices(out), nil
}

var bridgeStartMu sync.Mutex

type bridgeProbeStatus int

const (
	bridgeProbeAbsent bridgeProbeStatus = iota
	bridgeProbeCompatible
	bridgeProbeIncompatible
)

func (c Client) command(setup, lifetime context.Context, args ...string) (*exec.Cmd, error) {
	return c.commandWithOptions(setup, lifetime, true, args...)
}

func (c Client) commandWithOptions(setup, lifetime context.Context, autoStart bool, args ...string) (*exec.Cmd, error) {
	port := c.bridgePort
	if port == 0 {
		port = 5037
	}
	if autoStart {
		if err := c.ensureServer(setup, port); err != nil {
			return nil, err
		}
	} else {
		running, err := checkLocalBridge(setup, port)
		if err != nil {
			return nil, err
		}
		if !running {
			return nil, errors.New("local Android bridge is not running")
		}
	}
	// 普通命令始终固定 IPv4 127.0.0.1，避免绕过锁自动拉起或误连 ::1 杀掉外部不兼容 adb server。
	args = append([]string{"-L", "tcp:127.0.0.1:" + strconv.Itoa(port)}, args...)
	cmd := exec.CommandContext(lifetime, c.ADBPath, args...)
	cmd.WaitDelay = time.Second
	return cmd, nil
}

func isIPv6AbsentErr(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EADDRNOTAVAIL) ||
		errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, syscall.EAFNOSUPPORT) ||
		errors.Is(err, syscall.EHOSTUNREACH)
}

func probeBridgeEndpoint(ctx context.Context, network, addr string) (bridgeProbeStatus, string, error) {
	dialCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dialCtx, network, addr)
	if err != nil {
		if network == "tcp4" && errors.Is(err, syscall.ECONNREFUSED) {
			return bridgeProbeAbsent, "", nil
		}
		if network == "tcp6" && isIPv6AbsentErr(err) {
			return bridgeProbeAbsent, "", nil
		}
		return bridgeProbeAbsent, "", err
	}
	defer conn.Close()
	stop := context.AfterFunc(dialCtx, func() { conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	// ADB CLI 遇到不同的 server 协议号会自动杀掉它，影响其他正在调试的应用。
	// 先直接读取 host:version。随包 platform-tools 35.0.2 对应 ADB server 协议 41 (0x29)。
	if _, err := io.WriteString(conn, "000chost:version"); err != nil {
		return bridgeProbeIncompatible, "", nil
	}
	var reply [12]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil {
		return bridgeProbeIncompatible, "", nil
	}
	got := string(reply[:])
	if got != "OKAY00040029" {
		return bridgeProbeIncompatible, got, nil
	}
	return bridgeProbeCompatible, got, nil
}

var errIncompatibleBridge = errors.New("existing local Android bridge is incompatible with the bundled tools")

func checkLocalBridge(ctx context.Context, port int) (bool, error) {
	portStr := strconv.Itoa(port)
	v4, v4Ver, err := probeBridgeEndpoint(ctx, "tcp4", net.JoinHostPort("127.0.0.1", portStr))
	if err != nil {
		return false, err
	}
	if v4 == bridgeProbeIncompatible {
		return false, fmt.Errorf("%w (127.0.0.1:%d got %q, expected OKAY00040029)", errIncompatibleBridge, port, v4Ver)
	}
	v6, v6Ver, err := probeBridgeEndpoint(ctx, "tcp6", net.JoinHostPort("::1", portStr))
	if err != nil {
		return false, err
	}
	if v6 == bridgeProbeIncompatible {
		return false, fmt.Errorf("%w ([::1]:%d got %q, expected OKAY00040029)", errIncompatibleBridge, port, v6Ver)
	}
	if v4 == bridgeProbeCompatible {
		return true, nil
	}
	if v6 == bridgeProbeCompatible {
		return false, fmt.Errorf("existing local Android bridge is only listening on [::1]:%d; stop it or bind 127.0.0.1:%d instead of starting a second server", port, port)
	}
	return false, nil
}

// ensureServer 在本机无 ADB 守护进程时，通过唯一受锁保护的入口使用 -L tcp:localhost:<port> start-server 拉起。
// platform-tools 35.0.2 将 tcp:127.0.0.1:<port> 视为远端 host 并拒绝自动启动，因此只有这里使用 localhost。
func (c Client) ensureServer(ctx context.Context, port int) error {
	if running, err := checkLocalBridge(ctx, port); err != nil || running {
		return err
	}
	if c.ADBPath == "" {
		return errors.New("bundled Android bridge executable is not configured")
	}

	bridgeStartMu.Lock()
	defer bridgeStartMu.Unlock()

	if running, err := checkLocalBridge(ctx, port); err != nil || running {
		return err
	}

	startCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(startCtx, c.ADBPath, "-L", "tcp:localhost:"+strconv.Itoa(port), "start-server")
	cmd.WaitDelay = time.Second
	out, startErr := cmd.CombinedOutput()

	// 无论 start-server 成功或因外部并发绑定失败，先复探一次端口状态再决定是否报错。
	if running, probeErr := checkLocalBridge(startCtx, port); probeErr != nil {
		return probeErr
	} else if running {
		return nil
	}
	if startErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if msg := bytes.TrimSpace(out); len(msg) > 0 {
			return fmt.Errorf("Android bridge start-server: %s", msg)
		}
		return fmt.Errorf("Android bridge start-server: %w", startErr)
	}
	return fmt.Errorf("Android bridge did not start listening on 127.0.0.1:%d", port)
}

func (c Client) adbNoStart(ctx context.Context, args ...string) (string, error) {
	cmd, err := c.commandWithOptions(ctx, ctx, false, args...)
	if err != nil {
		return "", err
	}
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(bytes.TrimSpace(exit.Stderr)) > 0 {
			return "", fmt.Errorf("Android bridge: %s", bytes.TrimSpace(exit.Stderr))
		}
		return "", fmt.Errorf("Android bridge: %w", err)
	}
	return string(out), nil
}

func (c Client) adb(ctx context.Context, args ...string) (string, error) {
	cmd, err := c.command(ctx, ctx, args...)
	if err != nil {
		return "", err
	}
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(bytes.TrimSpace(exit.Stderr)) > 0 {
			return "", fmt.Errorf("Android bridge: %s", bytes.TrimSpace(exit.Stderr))
		}
		return "", fmt.Errorf("Android bridge: %w", err)
	}
	return string(out), nil
}

func (c Client) DeviceCommand(ctx context.Context, serial string, args ...string) (string, error) {
	if serial == "" {
		return "", errors.New("select an Android device")
	}
	return c.adb(ctx, append([]string{"-s", serial}, args...)...)
}

// DeviceExec 校验本机桥接协议并构造带 -L 与 -s 的受控 adb 命令，避免绕过版本检查误杀外部 adb server。
func (c Client) DeviceExec(setup, lifetime context.Context, serial string, args ...string) (*exec.Cmd, error) {
	if serial == "" {
		return nil, errors.New("select an Android device")
	}
	return c.command(setup, lifetime, append([]string{"-s", serial}, args...)...)
}

// DeviceRaw 经受控桥接执行返回二进制输出的设备命令（如 exec-out screencap -p）。
func (c Client) DeviceRaw(ctx context.Context, serial string, args ...string) ([]byte, error) {
	cmd, err := c.DeviceExec(ctx, ctx, serial, args...)
	if err != nil {
		return nil, err
	}
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(bytes.TrimSpace(exit.Stderr)) > 0 {
			return nil, fmt.Errorf("Android bridge: %s", bytes.TrimSpace(exit.Stderr))
		}
		return nil, fmt.Errorf("Android bridge: %w", err)
	}
	return out, nil
}

type Session struct {
	client              Client
	serial, jar, socket string
	// forwardPending 只在启动期间及最终清理时写入。
	forwardPending bool
	ctx            context.Context
	cancel         context.CancelFunc
	stopOnce       sync.Once
	serverDone     chan struct{}
	serverProcess  *os.Process
	log            serverLog
	video, control net.Conn
	stream         videoReader
	writeMu        sync.Mutex
	clipboard      clipboardState
	lastTouches    map[uint64][32]byte
	videoSize      atomic.Uint32
}

func (c Client) Open(ctx context.Context, serial string, control bool) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if serial == "" {
		return nil, errors.New("select an Android device")
	}
	if err := checkServer(c.ServerPath); err != nil {
		return nil, err
	}
	return c.openVerified(ctx, serial, control)
}

func (c Client) openVerified(ctx context.Context, serial string, control bool) (_ *Session, err error) {
	v := VideoOptions{MaxSize: 0, MaxFPS: 0, BitRate: 8000000}
	if c.Video != nil {
		v = *c.Video
	}
	if v.MaxSize < 0 || v.MaxSize > 8192 || v.MaxFPS < 0 || v.MaxFPS > 240 || v.BitRate < 1 || v.BitRate > 200000000 {
		return nil, errors.New("invalid Android video quality settings")
	}
	mediaArgs := []string{
		"video_codec=h264",
		"audio=false",
		"video_bit_rate=" + strconv.Itoa(v.BitRate),
	}
	if v.MaxSize > 0 {
		mediaArgs = append(mediaArgs, "max_size="+strconv.Itoa(v.MaxSize))
	}
	if v.MaxFPS > 0 {
		mediaArgs = append(mediaArgs, "max_fps="+strconv.Itoa(v.MaxFPS))
	}
	if enc := strings.TrimSpace(v.Encoder); enc != "" {
		mediaArgs = append(mediaArgs, "video_encoder="+enc)
	}
	if v.ShowTouches {
		mediaArgs = append(mediaArgs, "show_touches=true")
	}
	return c.openStream(ctx, serial, control, "h264", v.ClipboardAutosync, mediaArgs)
}

func (c Client) OpenAudio(ctx context.Context, serial string) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if serial == "" {
		return nil, errors.New("select an Android device")
	}
	if err := checkServer(c.ServerPath); err != nil {
		return nil, err
	}
	// 单独的无控制会话只在播放或录制时开启；设备不支持回放采集也不会中断已有镜像。
	return c.openStream(ctx, serial, false, "\x00raw", false, []string{"video=false", "audio=true", "audio_codec=raw", "audio_source=playback", "audio_dup=true"})
}

func (c Client) openStream(ctx context.Context, serial string, control bool, wantCodec string, clipboardAutosync bool, mediaArgs []string) (_ *Session, err error) {
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	scid := fmt.Sprintf("%08x", binary.BigEndian.Uint32(nonce[:])&0x7fffffff)
	life, cancel := context.WithCancel(ctx)
	s := &Session{
		client: c, serial: serial, jar: fmt.Sprintf("/data/local/tmp/posse-%x.jar", nonce),
		socket: "localabstract:scrcpy_" + scid, ctx: life, cancel: cancel,
	}
	defer func() {
		if err != nil {
			s.Close()
		}
	}()
	setup, stop := context.WithTimeout(life, 20*time.Second)
	defer stop()
	if _, err = s.adb(setup, "push", c.ServerPath, s.jar); err != nil {
		return nil, err
	}

	s.forwardPending = true
	port, err := s.adb(setup, "forward", "tcp:0", s.socket)
	if err != nil {
		return nil, err
	}
	port = strings.TrimSpace(port)
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return nil, errors.New("invalid Android bridge forwarding port")
	}

	// 所有传给设备 shell 的参数都由本进程生成，序列号只传给本机 adb。
	// 控制模式沿用 scrcpy 默认的 power_on=true，避免息屏设备一直不出首帧；只看模式保持 power_on=false 不打扰手机。
	args := []string{"-s", serial, "shell", "CLASSPATH=" + s.jar,
		"app_process", "/", "com.genymobile.scrcpy.Server", "4.1", "scid=" + scid, "tunnel_forward=true",
		"control=" + strconv.FormatBool(control), "power_on=" + strconv.FormatBool(control), "clipboard_autosync=" + strconv.FormatBool(clipboardAutosync || wantCodec == ""), "send_device_meta=false", "log_level=warn"}
	cmd, err := c.command(setup, context.WithoutCancel(life), append(args, mediaArgs...)...)
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = &s.log, &s.log
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	s.serverProcess = cmd.Process
	s.serverDone = make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(s.serverDone)
	}()

	addr := net.JoinHostPort("127.0.0.1", port)
	first, err := s.connectVideo(setup, addr)
	if err != nil {
		return nil, s.startError(err)
	}
	stopRead := context.AfterFunc(setup, func() { first.Close() })
	defer stopRead()
	if wantCodec == "" {
		s.control = first
	} else {
		s.video = first
	}
	if control && s.video != nil {
		s.control, err = (&net.Dialer{}).DialContext(setup, "tcp", addr)
		if err != nil {
			return nil, s.startError(err)
		}
	}
	// TCP 连接建立后已不需要监听本机端口，立即撤掉本次转发。
	_, err = s.adb(setup, "forward", "--remove", "tcp:"+port)
	if err != nil {
		return nil, err
	}
	s.forwardPending = false
	if s.video != nil {
		var codec [4]byte
		if _, err = io.ReadFull(s.video, codec[:]); err != nil {
			return nil, s.startError(err)
		}
		if string(codec[:]) != wantCodec {
			if wantCodec != "h264" {
				return nil, errors.New("Android playback audio capture is unavailable")
			}
			return nil, s.startError(errors.New("Android H.264 encoder unavailable"))
		}
		s.stream.reader = bufio.NewReader(s.video)
	}

	go func() {
		select {
		case <-life.Done():
		case <-s.serverDone:
		}
		s.Close()
	}()
	return s, nil
}

// NextAudio 只用于 OpenAudio，时间戳以手机的单调时钟计微秒。
func (s *Session) NextAudio() (Packet, error) {
	var h [12]byte
	if _, err := io.ReadFull(s.stream.reader, h[:]); err != nil {
		return Packet{}, err
	}
	n := binary.BigEndian.Uint32(h[8:])
	if h[0]&0xe0 != 0 || n == 0 || n > 16384 || n%4 != 0 {
		return Packet{}, errors.New("invalid Android audio packet")
	}
	p := Packet{PTS: int64(binary.BigEndian.Uint64(h[:])), Data: make([]byte, n)}
	_, err := io.ReadFull(s.stream.reader, p.Data)
	return p, err
}

func checkServer(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return err
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != serverSHA256 {
		return errors.New("invalid bundled Android mirror server")
	}
	return nil
}

func (s *Session) adbNoStart(ctx context.Context, args ...string) (string, error) {
	return s.client.adbNoStart(ctx, append([]string{"-s", s.serial}, args...)...)
}

func (s *Session) adb(ctx context.Context, args ...string) (string, error) {
	return s.client.adb(ctx, append([]string{"-s", s.serial}, args...)...)
}

func (s *Session) connectVideo(ctx context.Context, addr string) (net.Conn, error) {
	for {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		if err == nil {
			cancelRead := context.AfterFunc(ctx, func() { conn.Close() })
			var dummy [1]byte
			_, err = io.ReadFull(conn, dummy[:])
			ready := cancelRead()
			if err == nil && ready && dummy[0] == 0 {
				return conn, nil
			}
			conn.Close()
		}
		// adb 在手机服务尚未监听时也会接受本机连接，只有收到探测字节才可接控制通道。
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.serverDone:
			return nil, errors.New("Android mirror server exited")
		case <-time.After(80 * time.Millisecond):
		}
	}
}

func (s *Session) startError(err error) error {
	if log := s.log.String(); log != "" {
		return fmt.Errorf("Android mirror: %w (%s)", err, log)
	}
	return fmt.Errorf("Android mirror: %w", err)
}

// Next 由一个读循环调用，Close 或取消 Open 时的上下文会打断读取。
func (s *Session) Next() (Packet, error) {
	p, err := s.stream.next()
	if err == nil && len(p.Data) == 0 {
		s.videoSize.Store(uint32(p.Width)<<16 | uint32(p.Height))
	}
	return p, err
}

func (s *Session) Close() {
	s.stopOnce.Do(func() {
		s.cancel()
		if s.control != nil {
			sentCancel := s.closeControl()
			if sentCancel && s.serverDone != nil {
				// 控制线程收到最后的 cancel 后读到 EOF，会自行退出。
				// 先杀 shell 或先关闭繁忙的视频流会截断这一条，手机仍可能判成长按。
				select {
				case <-s.serverDone:
				case <-time.After(200 * time.Millisecond):
				}
			}
		}
		if s.video != nil {
			s.video.Close()
		}
		if s.serverProcess != nil {
			_ = s.serverProcess.Kill()
		}
		if s.serverDone != nil {
			<-s.serverDone
		}
		ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if s.forwardPending {
			// tcp:0 分配成功但回复丢失时，只能按专属 socket 找回并撤销那条转发。
			// 关闭清理路径不触发自动拉起已退出的 adb server。
			lines, _ := s.adbNoStart(ctx, "forward", "--list")
			for _, line := range strings.Split(lines, "\n") {
				p := strings.Fields(line)
				if len(p) == 3 && p[0] == s.serial && p[2] == s.socket {
					_, _ = s.adbNoStart(ctx, "forward", "--remove", p[1])
				}
			}
		}
		// 服务正常启动后会自行 unlink；未完成握手或 push 失败时也要回收此会话的文件。
		_, _ = s.adbNoStart(ctx, "shell", "rm", "-f", s.jar)
	})
}

type serverLog struct {
	mu   sync.Mutex
	data []byte
}

func (l *serverLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	const limit = 4096
	n := len(p)
	if n >= limit {
		l.data = append(l.data[:0], p[n-limit:]...)
	} else {
		if len(l.data)+n > limit {
			l.data = append(l.data[:0], l.data[len(l.data)+n-limit:]...)
		}
		l.data = append(l.data, p...)
	}
	return n, nil
}

func (l *serverLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(bytes.TrimSpace(l.data))
}
