package androidmirror

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	TransportUSB      = "usb"
	TransportWiFi     = "wifi"
	TransportEmulator = "emulator"
)

func (d Device) Ready() bool         { return d.State == "device" }
func (d Device) Unauthorized() bool  { return d.State == "unauthorized" }
func (d Device) Offline() bool       { return d.State == "offline" }
func (d Device) Wireless() bool      { return d.Transport == TransportWiFi }
func (d Device) DisplayName() string { return cmp.Or(d.Name, d.ID) }

func parseDevices(out string) []Device {
	var devices []Device
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(line, "List of devices attached") || strings.HasPrefix(line, "*") {
			continue
		}
		d := Device{ID: fields[0], Name: fields[0], State: fields[1], Transport: TransportUSB}
		hasUSB := false
		for _, field := range fields[2:] {
			if model, ok := strings.CutPrefix(field, "model:"); ok && model != "" {
				d.Name = strings.ReplaceAll(model, "_", " ")
			} else if strings.HasPrefix(field, "usb:") {
				hasUSB = true
			}
		}
		switch {
		case hasUSB:
			d.Transport = TransportUSB
		case strings.HasPrefix(d.ID, "emulator-"):
			d.Transport = TransportEmulator
		case isWirelessSerial(d.ID):
			d.Transport = TransportWiFi
		default:
			d.Transport = TransportUSB
		}
		devices = append(devices, d)
	}
	return devices
}

func isWirelessSerial(id string) bool {
	return IsWirelessSerial(id)
}

// IsWirelessSerial 判断 ADB serial 是否属于无线调试地址（HOST:PORT 或 mDNS TLS）。
func IsWirelessSerial(id string) bool {
	if strings.Contains(id, "._adb-tls-connect._tcp") {
		return true
	}
	host, port, err := net.SplitHostPort(id)
	if err != nil || host == "" || port == "" {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n > 0 && n <= 65535
}

// TrackDevices 通过 ADB 协议 host:track-devices-l 建立长连接，在设备插拔或授权状态变化时回调 onUpdate。
// 遇到不兼容的本机 ADB 服务会立即返回错误而不终止对方；端口未监听时先用内置 adb 启动本机服务。
func (c Client) TrackDevices(ctx context.Context, onUpdate func([]Device)) error {
	port := c.bridgePort
	if port == 0 {
		port = 5037
	}
	if err := c.ensureServer(ctx, port); err != nil {
		return err
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	const req = "host:track-devices-l"
	if _, err := fmt.Fprintf(conn, "%04x%s", len(req), req); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	var status [4]byte
	if _, err := io.ReadFull(conn, status[:]); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if string(status[:]) != "OKAY" {
		msg := readADBString(conn)
		if msg != "" {
			return fmt.Errorf("Android bridge: %s", msg)
		}
		return errors.New("Android bridge rejected device tracking")
	}
	// 握手成功后进入阻塞监听，不设读超时，仅靠 ctx 取消或服务端断线退出。
	_ = conn.SetDeadline(time.Time{})

	var lenBuf [4]byte
	for {
		if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		n, err := strconv.ParseUint(string(lenBuf[:]), 16, 32)
		if err != nil || n > 1<<20 {
			return errors.New("invalid Android device list frame")
		}
		var payload []byte
		if n > 0 {
			payload = make([]byte, n)
			if _, err := io.ReadFull(conn, payload); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return err
			}
		}
		if onUpdate != nil {
			onUpdate(parseDevices(string(payload)))
		}
	}
}

func readADBString(r io.Reader) string {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return ""
	}
	n, err := strconv.ParseUint(string(lenBuf[:]), 16, 32)
	if err != nil || n == 0 || n > 4096 {
		return ""
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return ""
	}
	return strings.TrimSpace(string(buf))
}

func validADBArg(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "-") || strings.ContainsAny(s, " \t\r\n") {
		return "", false
	}
	return s, true
}

// NormalizeWirelessAddress 将省略端口的无线地址补全为 adb 使用的默认 5555 端口。
func NormalizeWirelessAddress(addr string) string {
	target := strings.TrimSpace(addr)
	if target == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(target); err == nil {
		return target
	}
	host := strings.TrimPrefix(strings.TrimSuffix(target, "]"), "[")
	return net.JoinHostPort(host, "5555")
}

// Connect 连接无线调试设备（HOST:PORT，缺省端口由 adb 按 5555 处理）。
func (c Client) Connect(ctx context.Context, addr string) error {
	target, ok := validADBArg(addr)
	if !ok {
		return errors.New("enter a valid Android wireless address")
	}
	out, err := c.adb(ctx, "connect", target)
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(out)
	if strings.Contains(strings.ToLower(trimmed), "connected to ") {
		return nil
	}
	if trimmed != "" {
		return fmt.Errorf("Android wireless connect failed: %s", trimmed)
	}
	return errors.New("Android wireless connect failed")
}

// Pair 使用 Android 11+ 无线调试配对码与设备配对。
func (c Client) Pair(ctx context.Context, addr, code string) error {
	target, ok := validADBArg(addr)
	if !ok {
		return errors.New("enter a valid Android wireless address")
	}
	pin, ok := validADBArg(code)
	if !ok {
		return errors.New("enter the Android wireless pairing code")
	}
	out, err := c.adb(ctx, "pair", target, pin)
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(out)
	if strings.Contains(strings.ToLower(trimmed), "successfully paired") {
		return nil
	}
	if trimmed != "" {
		return fmt.Errorf("Android wireless pairing failed: %s", trimmed)
	}
	return errors.New("Android wireless pairing failed")
}

// Disconnect 断开指定无线调试设备连接。
func (c Client) Disconnect(ctx context.Context, addr string) error {
	target, ok := validADBArg(addr)
	if !ok {
		return errors.New("enter a valid Android wireless address")
	}
	_, err := c.adb(ctx, "disconnect", target)
	return err
}

// ShutdownEmulator 关闭指定运行中的 Android 模拟器进程以释放内存。
func (c Client) ShutdownEmulator(ctx context.Context, serial string) error {
	target, ok := validADBArg(serial)
	if !ok || !strings.HasPrefix(target, "emulator-") {
		return errors.New("enter a valid Android emulator serial")
	}
	_, err := c.DeviceCommand(ctx, target, "emu", "kill")
	return err
}
