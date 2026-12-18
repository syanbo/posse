package iosdevice

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"howett.net/plist"
)

const lockdownPort uint16 = 62078

func sendLockdownPlist(c net.Conn, v any) error {
	body, err := plist.Marshal(v, plist.XMLFormat)
	if err != nil {
		return err
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(body)))
	if _, err := c.Write(hdr[:]); err != nil {
		return err
	}
	_, err = c.Write(body)
	return err
}

func recvLockdownPlist(c net.Conn, out any) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(c, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > 16<<20 {
		return nil, fmt.Errorf("lockdown packet too large: %d", n)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(c, body); err != nil {
		return nil, err
	}
	if out != nil {
		if _, err := plist.Unmarshal(body, out); err != nil {
			return body, err
		}
	}
	return body, nil
}

func makeDeviceTLSConfig(pair PairRecord) (*tls.Config, error) {
	cert, err := tls.X509KeyPair(pair.HostCertificate, pair.HostPrivateKey)
	if err != nil {
		return nil, fmt.Errorf("load pair certificate: %w", err)
	}
	return &tls.Config{
		Certificates:       []tls.Certificate{cert},
		InsecureSkipVerify: true, // 设备自签配对证书由 usbmuxd 配对关系担保
		MinVersion:         tls.VersionTLS12,
	}, nil
}

// StartLockdownService 通过 lockdownd StartSession + TLS + StartService 连接到指定设备服务（自动按 EnableServiceSSL 包装 TLS）。
func StartLockdownService(ctx context.Context, udid, serviceName string) (net.Conn, error) {
	muxDev, err := ResolveMuxDevice(ctx, udid)
	if err != nil {
		return nil, err
	}
	pair, err := ReadPairRecord(ctx, muxDev.SerialNumber)
	if err != nil {
		return nil, err
	}
	tlsCfg, err := makeDeviceTLSConfig(pair)
	if err != nil {
		return nil, err
	}

	lc, err := connectMuxDeviceID(ctx, muxDev.DeviceID, lockdownPort)
	if err != nil {
		return nil, err
	}
	defer lc.Close()
	stopLockdown := bindConnTimeout(ctx, lc, 8*time.Second)
	defer stopLockdown()

	if err := sendLockdownPlist(lc, map[string]any{
		"Label":      "posse-ios",
		"Request":    "StartSession",
		"HostID":     pair.HostID,
		"SystemBUID": pair.SystemBUID,
	}); err != nil {
		return nil, err
	}
	var sessResp struct {
		SessionID        string `plist:"SessionID"`
		EnableSessionSSL bool   `plist:"EnableSessionSSL"`
		Error            string `plist:"Error"`
	}
	if _, err := recvLockdownPlist(lc, &sessResp); err != nil {
		return nil, err
	}
	if sessResp.Error != "" {
		return nil, fmt.Errorf("lockdownd StartSession: %s", sessResp.Error)
	}

	var activeConn net.Conn = lc
	if sessResp.EnableSessionSSL {
		tc := tls.Client(lc, tlsCfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			return nil, fmt.Errorf("lockdownd TLS handshake: %w", err)
		}
		activeConn = tc
	}

	if err := sendLockdownPlist(activeConn, map[string]any{
		"Label":   "posse-ios",
		"Request": "StartService",
		"Service": serviceName,
	}); err != nil {
		return nil, err
	}
	var svcResp struct {
		Port             uint16 `plist:"Port"`
		EnableServiceSSL bool   `plist:"EnableServiceSSL"`
		Error            string `plist:"Error"`
	}
	if _, err := recvLockdownPlist(activeConn, &svcResp); err != nil {
		return nil, err
	}
	if svcResp.Error != "" {
		return nil, fmt.Errorf("lockdownd StartService(%s): %s", serviceName, svcResp.Error)
	}
	if svcResp.Port == 0 {
		return nil, errors.New("lockdownd returned empty service port")
	}

	sc, err := connectMuxDeviceID(ctx, muxDev.DeviceID, svcResp.Port)
	if err != nil {
		return nil, err
	}
	if svcResp.EnableServiceSSL {
		stc := tls.Client(sc, tlsCfg)
		stopTLS := bindConnTimeout(ctx, stc, 5*time.Second)
		if err := stc.HandshakeContext(ctx); err != nil {
			stopTLS()
			_ = sc.Close()
			return nil, fmt.Errorf("%s TLS handshake: %w", serviceName, err)
		}
		stopTLS()
		if ctx.Err() != nil {
			_ = sc.Close()
			return nil, ctx.Err()
		}
		_ = stc.SetDeadline(time.Time{})
		return stc, nil
	}
	return sc, nil
}

// queryLockdownUnauthDeviceName 在不建立配对 TLS 会话的前提下快速读取 lockdownd 暴露的设备名。
// macOS CoreMediaIO（iOSScreenCaptureAssistant）在启用 com.apple.cmio.guid.substitute 隐藏硬件 UDID 时，
// localizedName 常与此名称一致（可能与 devicectl 缓存名不同），用于多机场景精确匹配。
func queryLockdownUnauthDeviceName(ctx context.Context, deviceID int) string {
	qctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	lc, err := connectMuxDeviceID(qctx, deviceID, lockdownPort)
	if err != nil {
		return ""
	}
	defer lc.Close()
	stop := bindConnTimeout(qctx, lc, 1200*time.Millisecond)
	defer stop()
	if err := sendLockdownPlist(lc, map[string]any{
		"Label":   "posse-ios",
		"Request": "GetValue",
		"Key":     "DeviceName",
	}); err != nil {
		return ""
	}
	var resp struct {
		Value string `plist:"Value"`
	}
	if _, err := recvLockdownPlist(lc, &resp); err != nil {
		return ""
	}
	return resp.Value
}
