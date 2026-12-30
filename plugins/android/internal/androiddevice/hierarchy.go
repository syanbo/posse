package androiddevice

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxHierarchyBytes     = 4 * 1024 * 1024
	maxHierarchyHeaderLen = 8 * 1024
)

// ErrUIAutomationBusy 表示其他工具已占用设备的 UiAutomation 通道，不应静默回退到慢速 uiautomator dump。
var ErrUIAutomationBusy = errors.New("another UiAutomation service is connected")

// ExecBridge 经由受控 ADB 桥接构造命令，确保始终校验本地 server 协议号并固定 -L，避免误杀外部 adb server。
type ExecBridge interface {
	DeviceExec(setup, lifetime context.Context, serial string, args ...string) (*exec.Cmd, error)
}

type HierarchyCapture struct {
	XML      []byte
	Width    int
	Height   int
	Rotation int
	Source   string // "uiautomation" 或 "adb_uiautomator"
}

type daemonProc struct {
	pid    int
	stdin  io.WriteCloser
	stdout *bufio.Reader
	wait   func() error
	kill   func() error
}

// HierarchyDaemon 在单台设备上维持常驻 app_process 守护，复用一次推送的 DEX 与按需连接的 UiAutomation。
type HierarchyDaemon struct {
	bridge ExecBridge
	serial string

	// 测试可替换远端推送、启动与清理钩子。
	startProc func(ctx context.Context) (*daemonProc, string, error)
	cleanFile func(ctx context.Context, remotePath string)

	mu         sync.Mutex
	closed     bool
	proc       *daemonProc
	remotePath string
}

func NewHierarchyDaemon(bridge ExecBridge, serial string) *HierarchyDaemon {
	return &HierarchyDaemon{bridge: bridge, serial: serial}
}

// PID 返回常驻 app_process 桥接子进程 PID（未运行时返回 0）。
func (h *HierarchyDaemon) PID() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.proc == nil {
		return 0
	}
	return h.proc.pid
}

func (h *HierarchyDaemon) Capture(ctx context.Context) (HierarchyCapture, error) {
	if err := ctx.Err(); err != nil {
		return HierarchyCapture{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return HierarchyCapture{}, errors.New("Android UI hierarchy daemon is closed")
	}

	// 守护进程偶发退出时自动重建并重试一次。
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := h.ensureLocked(ctx); err != nil {
			return HierarchyCapture{}, err
		}
		cap, broken, err := h.dumpOnceLocked(ctx)
		if err == nil {
			return cap, nil
		}
		lastErr = err
		if !broken || ctx.Err() != nil || errors.Is(err, ErrUIAutomationBusy) {
			return HierarchyCapture{}, err
		}
		h.stopProcLocked(nil)
	}
	return HierarchyCapture{}, lastErr
}

func (h *HierarchyDaemon) Close() error {
	h.mu.Lock()
	h.closed = true
	h.stopProcLocked(nil)
	remote := h.remotePath
	h.remotePath = ""
	h.mu.Unlock()

	if remote != "" {
		h.removeRemote(remote)
	}
	return nil
}

func (h *HierarchyDaemon) removeRemote(remote string) {
	cleanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if h.cleanFile != nil {
		h.cleanFile(cleanCtx, remote)
		return
	}
	if h.bridge != nil && h.serial != "" {
		if cmd, err := h.bridge.DeviceExec(cleanCtx, cleanCtx, h.serial, "shell", "rm", "-f", remote); err == nil {
			_ = cmd.Run()
		}
	}
}

func (h *HierarchyDaemon) ensureLocked(ctx context.Context) error {
	if h.proc != nil {
		return nil
	}
	if h.startProc != nil {
		proc, remote, err := h.startProc(ctx)
		if err != nil {
			return err
		}
		h.proc = proc
		if remote != "" {
			h.remotePath = remote
		}
		return nil
	}
	if h.bridge == nil || h.serial == "" {
		return errors.New("Android UI hierarchy daemon requires ADB bridge and device serial")
	}
	if h.remotePath == "" {
		var nonce [12]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return err
		}
		remote := fmt.Sprintf("/data/local/tmp/posse-ui-%x.dex", nonce)
		push, err := h.bridge.DeviceExec(ctx, ctx, h.serial, "shell", "-T", "umask 077 && set -C && cat > "+remote+" && chmod 400 "+remote)
		if err != nil {
			return err
		}
		push.Stdin = bytes.NewReader(deviceHelper)
		var stderr bytes.Buffer
		push.Stderr = &stderr
		if err := push.Run(); err != nil {
			// 推送中途取消或 chmod 失败时主动清理已建临时文件，避免残留设备端。
			h.removeRemote(remote)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			msg := strings.TrimSpace(stderr.String())
			if msg != "" {
				return fmt.Errorf("push Android UI helper: %s", msg)
			}
			return fmt.Errorf("push Android UI helper: %w", err)
		}
		h.remotePath = remote
	}
	// 子进程生命周期跟随 Close，不由单次请求的 ctx 终止。
	cmd, err := h.bridge.DeviceExec(ctx, context.Background(), h.serial, "shell", "-T", "CLASSPATH="+h.remotePath, "app_process", "/", "com.posse.device.UiHierarchy", "--daemon")
	if err != nil {
		return err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return err
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	h.proc = &daemonProc{
		pid:    pid,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdout, 64*1024),
		wait:   cmd.Wait,
		kill: func() error {
			if cmd.Process != nil {
				return cmd.Process.Kill()
			}
			return nil
		},
	}
	return nil
}

// stopProcLocked 优雅关闭并回收守护进程；若传入 readerDone，必先等读协程退出后再调用 cmd.Wait()，
// 严格遵守 Go os/exec.StdoutPipe 的并发契约。
func (h *HierarchyDaemon) stopProcLocked(readerDone <-chan struct{}) {
	if h.proc == nil {
		return
	}
	p := h.proc
	h.proc = nil
	// 关闭 stdin 即可向设备端 BufferedReader.readLine() 投递 EOF 优雅退出，避免写管道阻塞。
	_ = p.stdin.Close()
	if readerDone != nil {
		timer := time.NewTimer(150 * time.Millisecond)
		select {
		case <-readerDone:
			timer.Stop()
		case <-timer.C:
			if p.kill != nil {
				_ = p.kill()
			}
			<-readerDone
		}
	} else if p.kill != nil {
		_ = p.kill()
	}
	if p.wait != nil {
		_ = p.wait()
	}
}

func (h *HierarchyDaemon) dumpOnceLocked(ctx context.Context) (HierarchyCapture, bool, error) {
	p := h.proc
	done := make(chan struct{})
	var (
		result HierarchyCapture
		broken bool
		err    error
	)
	go func() {
		defer close(done)
		if _, werr := io.WriteString(p.stdin, "DUMP\n"); werr != nil {
			broken, err = true, werr
			return
		}
		result, broken, err = readHierarchyResponse(p.stdout)
	}()

	select {
	case <-done:
		return result, broken, err
	case <-ctx.Done():
		h.stopProcLocked(done)
		return HierarchyCapture{}, true, ctx.Err()
	}
}

func readBoundedLine(r *bufio.Reader, limit int) (string, error) {
	var buf bytes.Buffer
	for {
		frag, isPrefix, err := r.ReadLine()
		if err != nil {
			return "", err
		}
		if buf.Len()+len(frag) > limit {
			return "", errors.New("Android UI hierarchy header line too long")
		}
		buf.Write(frag)
		if !isPrefix {
			return buf.String(), nil
		}
	}
}

func readHierarchyResponse(r *bufio.Reader) (HierarchyCapture, bool, error) {
	for {
		line, err := readBoundedLine(r, maxHierarchyHeaderLen)
		if err != nil {
			return HierarchyCapture{}, true, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "ERR ") {
			rest := strings.TrimSpace(line[4:])
			code, msg, _ := strings.Cut(rest, " ")
			msg = strings.TrimSpace(msg)
			if code == "busy" {
				return HierarchyCapture{}, false, ErrUIAutomationBusy
			}
			if msg == "" {
				msg = code
			}
			return HierarchyCapture{}, false, fmt.Errorf("Android UI hierarchy (%s): %s", code, msg)
		}
		if strings.HasPrefix(line, "OK ") {
			fields := strings.Fields(line[3:])
			if len(fields) != 4 {
				return HierarchyCapture{}, true, errors.New("malformed Android UI hierarchy header")
			}
			n, err1 := strconv.Atoi(fields[0])
			w, err2 := strconv.Atoi(fields[1])
			h, err3 := strconv.Atoi(fields[2])
			rot, err4 := strconv.Atoi(fields[3])
			if err1 != nil || err2 != nil || err3 != nil || err4 != nil || n <= 0 || n > maxHierarchyBytes || w <= 0 || h <= 0 {
				return HierarchyCapture{}, true, errors.New("invalid Android UI hierarchy frame metadata")
			}
			xml := make([]byte, n)
			if _, err := io.ReadFull(r, xml); err != nil {
				return HierarchyCapture{}, true, err
			}
			if b, err := r.ReadByte(); err == nil && b != '\n' {
				_ = r.UnreadByte()
			}
			return HierarchyCapture{
				XML:      xml,
				Width:    w,
				Height:   h,
				Rotation: rot,
				Source:   "uiautomation",
			}, false, nil
		}
	}
}

// CaptureHierarchy 优先通过守护进程（或单次 DEX）即时读树，不可用时回退 ADB uiautomator dump。
func (d Device) CaptureHierarchy(ctx context.Context, daemon *HierarchyDaemon) (HierarchyCapture, error) {
	if err := ctx.Err(); err != nil {
		return HierarchyCapture{}, err
	}
	var primaryErr error
	if daemon != nil {
		cap, err := daemon.Capture(ctx)
		if err == nil {
			return cap, nil
		}
		if ctx.Err() != nil || errors.Is(err, ErrUIAutomationBusy) {
			return HierarchyCapture{}, err
		}
		primaryErr = err
	} else {
		raw, err := d.runHelper(ctx, "UiHierarchy", nil)
		if err == nil {
			cap, _, perr := readHierarchyResponse(bufio.NewReader(bytes.NewReader(raw)))
			if perr == nil {
				return cap, nil
			}
			if errors.Is(perr, ErrUIAutomationBusy) {
				return HierarchyCapture{}, perr
			}
			primaryErr = perr
		} else if ctx.Err() != nil {
			return HierarchyCapture{}, ctx.Err()
		} else {
			primaryErr = err
		}
	}

	cap, err := d.CaptureHierarchyFallback(ctx)
	if err == nil {
		return cap, nil
	}
	if ctx.Err() != nil {
		return HierarchyCapture{}, ctx.Err()
	}
	if primaryErr != nil {
		return HierarchyCapture{}, fmt.Errorf("%v (fallback failed: %v)", primaryErr, err)
	}
	return HierarchyCapture{}, err
}

var (
	wmSizeRe      = regexp.MustCompile(`(?:Override|Physical)\s+size:\s*(\d+)x(\d+)`)
	landCfgRe     = regexp.MustCompile(`(?:^|[-,\s])land(?:$|[-,\s])`)
	portCfgRe     = regexp.MustCompile(`(?:^|[-,\s])port(?:$|[-,\s])`)
	xmlRotationRe = regexp.MustCompile(`rotation="(\d+)"`)
)

// CaptureHierarchyFallback 通过系统 uiautomator dump 获取压缩 UI 树，供 Android < 11 或 DEX 失败时回退。
func (d Device) CaptureHierarchyFallback(ctx context.Context) (HierarchyCapture, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return HierarchyCapture{}, err
		}
		out, err := d.run(ctx, "exec-out", "uiautomator", "dump", "--compressed", "/dev/tty")
		if err == nil {
			if strings.Contains(strings.ToLower(out), "null root node returned") {
				lastErr = errors.New("Android UI hierarchy returned null root node")
			} else if start := strings.Index(out, "<?xml"); start >= 0 {
				xmlBytes := []byte(out[start:])
				if len(xmlBytes) > maxHierarchyBytes {
					return HierarchyCapture{}, errors.New("Android UI hierarchy exceeds 4 MiB")
				}
				rot := parseXMLRotation(xmlBytes)
				w, h, serr := d.displaySizeWithRotation(ctx, rot)
				if serr != nil {
					return HierarchyCapture{}, serr
				}
				return HierarchyCapture{
					XML:      xmlBytes,
					Width:    w,
					Height:   h,
					Rotation: rot,
					Source:   "adb_uiautomator",
				}, nil
			} else {
				lastErr = errors.New("Android UI hierarchy output missing XML")
			}
		} else {
			lastErr = err
		}
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return HierarchyCapture{}, ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	if lastErr == nil {
		lastErr = errors.New("Android UI hierarchy is unavailable")
	}
	return HierarchyCapture{}, lastErr
}

// DisplaySize 返回设备当前方向下的真实物理像素尺寸。
func (d Device) DisplaySize(ctx context.Context) (int, int, error) {
	return d.displaySizeWithRotation(ctx, -1)
}

func (d Device) displaySizeWithRotation(ctx context.Context, xmlRot int) (int, int, error) {
	out, err := d.run(ctx, "shell", "am get-config 2>/dev/null; wm size 2>/dev/null")
	if err != nil {
		return 0, 0, err
	}
	return parseDisplaySize(out, xmlRot)
}

func parseXMLRotation(xmlBytes []byte) int {
	head := xmlBytes
	if len(head) > 256 {
		head = head[:256]
	}
	m := xmlRotationRe.FindSubmatch(head)
	if len(m) != 2 {
		return -1
	}
	rot, err := strconv.Atoi(string(m[1]))
	if err != nil {
		return -1
	}
	return rot
}

func parseDisplaySize(out string, xmlRot int) (int, int, error) {
	matches := wmSizeRe.FindAllStringSubmatch(out, -1)
	if len(matches) == 0 {
		return 0, 0, errors.New("failed to read Android display size")
	}
	// Override size 优先于 Physical size（wm size 通常先打 Physical 再打 Override）。
	last := matches[len(matches)-1]
	w, err1 := strconv.Atoi(last[1])
	h, err2 := strconv.Atoi(last[2])
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		return 0, 0, errors.New("invalid Android display size")
	}
	shortSide, longSide := min(w, h), max(w, h)
	switch {
	case landCfgRe.MatchString(out) && !portCfgRe.MatchString(out):
		return longSide, shortSide, nil
	case portCfgRe.MatchString(out) && !landCfgRe.MatchString(out):
		return shortSide, longSide, nil
	case xmlRot == 1 || xmlRot == 3:
		// 相对自然方向旋转 90° / 270° 时互换宽高，保留平板原生横屏自然方向。
		return h, w, nil
	default:
		return w, h, nil
	}
}
