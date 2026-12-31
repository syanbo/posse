package iosdevice

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"howett.net/plist"
)

const usbmuxSocket = "/var/run/usbmuxd"

// MuxDevice 表示 usbmuxd 枚举到的单台设备。
type MuxDevice struct {
	DeviceID       int
	ConnectionType string
	SerialNumber   string
	ProductID      int
}

// PairRecord 保存从 usbmuxd 读取的设备配对证书与密钥。
type PairRecord struct {
	HostID            string `plist:"HostID"`
	SystemBUID        string `plist:"SystemBUID"`
	HostCertificate   []byte `plist:"HostCertificate"`
	HostPrivateKey    []byte `plist:"HostPrivateKey"`
	DeviceCertificate []byte `plist:"DeviceCertificate"`
	RootCertificate   []byte `plist:"RootCertificate"`
}

func dialUSBMux(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	d.Timeout = 3 * time.Second
	return d.DialContext(ctx, "unix", usbmuxSocket)
}

func sendMuxPlist(c net.Conn, tag uint32, v any) error {
	body, err := plist.Marshal(v, plist.XMLFormat)
	if err != nil {
		return err
	}
	var hdr [16]byte
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(16+len(body)))
	binary.LittleEndian.PutUint32(hdr[4:8], 1)  // version 1 = plist
	binary.LittleEndian.PutUint32(hdr[8:12], 8) // msg type 8 = plist
	binary.LittleEndian.PutUint32(hdr[12:16], tag)
	if _, err := c.Write(hdr[:]); err != nil {
		return err
	}
	_, err = c.Write(body)
	return err
}

func recvMuxPlist(c net.Conn, out any) (uint32, []byte, error) {
	var hdr [16]byte
	if _, err := io.ReadFull(c, hdr[:]); err != nil {
		return 0, nil, err
	}
	length := binary.LittleEndian.Uint32(hdr[0:4])
	tag := binary.LittleEndian.Uint32(hdr[12:16])
	if length < 16 || length > 16<<20 {
		return 0, nil, fmt.Errorf("invalid usbmux packet length %d", length)
	}
	body := make([]byte, length-16)
	if _, err := io.ReadFull(c, body); err != nil {
		return 0, nil, err
	}
	if out != nil {
		if _, err := plist.Unmarshal(body, out); err != nil {
			return tag, body, err
		}
	}
	return tag, body, nil
}

func htons(p uint16) uint16 { return (p << 8) | (p >> 8) }

// bindConnTimeout 将连接截止时间限制在 min(ctxDeadline, now+fallback)，并在 ctx 取消时立刻关闭连接唤醒阻塞读写。
func bindConnTimeout(ctx context.Context, c net.Conn, fallback time.Duration) func() bool {
	dl := time.Now().Add(fallback)
	if ctxDL, ok := ctx.Deadline(); ok && ctxDL.Before(dl) {
		dl = ctxDL
	}
	_ = c.SetDeadline(dl)
	return context.AfterFunc(ctx, func() { _ = c.Close() })
}

// ListMuxUSBDevices 枚举当前 usbmuxd 中在线的 USB 设备（每次实时查询，不缓存易变的 DeviceID）。
func ListMuxUSBDevices(ctx context.Context) ([]MuxDevice, error) {
	c, err := dialUSBMux(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	stop := bindConnTimeout(ctx, c, 4*time.Second)
	defer stop()
	if err := sendMuxPlist(c, 1, map[string]any{
		"MessageType":         "ListDevices",
		"ClientVersionString": "posse-ios",
		"ProgName":            "posse-ios",
	}); err != nil {
		return nil, err
	}
	var resp struct {
		DeviceList []struct {
			DeviceID   int `plist:"DeviceID"`
			Properties struct {
				ConnectionType string `plist:"ConnectionType"`
				DeviceID       int    `plist:"DeviceID"`
				SerialNumber   string `plist:"SerialNumber"`
				ProductID      int    `plist:"ProductID"`
			} `plist:"Properties"`
		} `plist:"DeviceList"`
	}
	if _, _, err := recvMuxPlist(c, &resp); err != nil {
		return nil, err
	}
	var out []MuxDevice
	for _, d := range resp.DeviceList {
		if d.Properties.ConnectionType != "USB" {
			continue
		}
		devID := d.DeviceID
		if devID == 0 {
			devID = d.Properties.DeviceID
		}
		out = append(out, MuxDevice{
			DeviceID:       devID,
			ConnectionType: d.Properties.ConnectionType,
			SerialNumber:   d.Properties.SerialNumber,
			ProductID:      d.Properties.ProductID,
		})
	}
	return out, nil
}

// ResolveMuxDevice 按归一化 UDID 动态解析当前 usbmuxd 的 USB DeviceID 和原始 SerialNumber。
func ResolveMuxDevice(ctx context.Context, udid string) (MuxDevice, error) {
	devs, err := ListMuxUSBDevices(ctx)
	if err != nil {
		return MuxDevice{}, err
	}
	for _, d := range devs {
		if SameUDID(d.SerialNumber, udid) {
			return d, nil
		}
	}
	return MuxDevice{}, fmt.Errorf("USB device %s not found in usbmuxd", udid)
}

// ReadPairRecord 通过 usbmuxd 读取目标设备的配对证书（bplist00/XML 均由 howett.net/plist 自动解析）。
func ReadPairRecord(ctx context.Context, serial string) (PairRecord, error) {
	c, err := dialUSBMux(ctx)
	if err != nil {
		return PairRecord{}, err
	}
	defer c.Close()
	stop := bindConnTimeout(ctx, c, 4*time.Second)
	defer stop()
	if err := sendMuxPlist(c, 2, map[string]any{
		"MessageType":         "ReadPairRecord",
		"ClientVersionString": "posse-ios",
		"ProgName":            "posse-ios",
		"PairRecordID":        serial,
	}); err != nil {
		return PairRecord{}, err
	}
	var resp struct {
		PairRecordData []byte `plist:"PairRecordData"`
		Number         int    `plist:"Number"`
	}
	if _, _, err := recvMuxPlist(c, &resp); err != nil {
		return PairRecord{}, err
	}
	if len(resp.PairRecordData) == 0 {
		return PairRecord{}, errors.New("device is not paired with this Mac; unlock and tap Trust")
	}
	var rec PairRecord
	if _, err := plist.Unmarshal(resp.PairRecordData, &rec); err != nil {
		return PairRecord{}, fmt.Errorf("parse pair record: %w", err)
	}
	return rec, nil
}

// ConnectUSBPort 经 usbmuxd 建立到设备本地端口的 USB TCP 隧道（端口自动做 htons 字节序转换）。
func ConnectUSBPort(ctx context.Context, udid string, port uint16) (net.Conn, error) {
	dev, err := ResolveMuxDevice(ctx, udid)
	if err != nil {
		return nil, err
	}
	return connectMuxDeviceID(ctx, dev.DeviceID, port)
}

// ConnectMuxDeviceID 使用已解析的 usbmuxd DeviceID 直接建立端口隧道，供调用方按实例缓存 DeviceID 时跳过重复 ListDevices。
func ConnectMuxDeviceID(ctx context.Context, deviceID int, port uint16) (net.Conn, error) {
	return connectMuxDeviceID(ctx, deviceID, port)
}

func connectMuxDeviceID(ctx context.Context, deviceID int, port uint16) (net.Conn, error) {
	c, err := dialUSBMux(ctx)
	if err != nil {
		return nil, err
	}
	stop := bindConnTimeout(ctx, c, 5*time.Second)
	req := map[string]any{
		"MessageType":         "Connect",
		"ClientVersionString": "posse-ios",
		"ProgName":            "posse-ios",
		"DeviceID":            deviceID,
		"PortNumber":          int(htons(port)),
	}
	if err := sendMuxPlist(c, 3, req); err != nil {
		stop()
		_ = c.Close()
		return nil, err
	}
	var resp struct {
		MessageType string `plist:"MessageType"`
		Number      int    `plist:"Number"`
	}
	if _, _, err := recvMuxPlist(c, &resp); err != nil {
		stop()
		_ = c.Close()
		return nil, err
	}
	if resp.Number != 0 {
		stop()
		_ = c.Close()
		return nil, fmt.Errorf("usbmux connect port %d failed (code %d)", port, resp.Number)
	}
	// 隧道建立完成后解除本次握手期 ctx 绑定与 deadline，避免外层短 RPC ctx 取消误关长连接。
	stop()
	if ctx.Err() != nil {
		_ = c.Close()
		return nil, ctx.Err()
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}
