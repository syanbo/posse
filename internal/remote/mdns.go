package remote

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
)

// MDNSServiceType 是 Posse 按需局域网发现的 Bonjour 服务类型（默认关闭，仅在配对/发现窗口期按需开启）。
const MDNSServiceType = "_posse-desk._udp"

// ErrMDNSUnsupported 在不支持原生 DNS-SD 绑定的平台上返回。
var ErrMDNSUnsupported = errors.New("on-demand mDNS is only supported on macOS")

// MDNSService 描述局域网按需 mDNS 发现的匿名候选节点（不暴露主机名、用户名或公钥指纹）。
type MDNSService struct {
	AnonID   string   `json:"anonId"`
	Instance string   `json:"instance"`
	Host     string   `json:"host,omitempty"`
	Addrs    []string `json:"addrs,omitempty"`
	Port     int      `json:"port"`
}

// MDNSAdvertiser 表示一次按需开启的局域网 mDNS 广播句柄，调用 Close 立即注销。
type MDNSAdvertiser interface {
	AnonID() string
	Close() error
}

// NewAnonymousMDNSID 生成 16 位小写十六进制随机匿名 ID，供按需 mDNS 服务实例名与 TXT 使用。
func NewAnonymousMDNSID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func validAnonymousMDNSID(id string) bool {
	if len(id) < 8 || len(id) > 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

// encodeMDNSTXT 构造 RFC 6763 DNS-SD TXT 字节序列，仅携带随机匿名 id 字段，不泄露主机名或用户名。
func encodeMDNSTXT(anonID string) []byte {
	entry := "id=" + anonID
	if len(entry) > 255 {
		entry = entry[:255]
	}
	out := make([]byte, 1+len(entry))
	out[0] = byte(len(entry))
	copy(out[1:], entry)
	return out
}

// parseMDNSTXT 解析 DNS-SD TXT 字节序列为键值表。
func parseMDNSTXT(raw []byte) map[string]string {
	out := map[string]string{}
	for i := 0; i < len(raw); {
		n := int(raw[i])
		i++
		if n == 0 {
			continue
		}
		if i+n > len(raw) {
			break
		}
		kv := string(raw[i : i+n])
		i += n
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}

// StartMDNSAdvertiser 按需向局域网广播 _posse-desk._udp 匿名服务；调用方须在配对窗口结束时调用 Close()。
func StartMDNSAdvertiser(port int, anonID string) (MDNSAdvertiser, error) {
	if port <= 0 || port > 65535 {
		return nil, errors.New("mdns: invalid port")
	}
	anonID = strings.ToLower(strings.TrimSpace(anonID))
	if anonID == "" {
		anonID = NewAnonymousMDNSID()
	}
	if !validAnonymousMDNSID(anonID) {
		return nil, errors.New("mdns: invalid anonymous ID")
	}
	return startMDNSAdvertiser(port, anonID)
}

// BrowseMDNS 在 ctx 有效期内扫描局域网按需开启的 _posse-desk._udp 匿名服务并解析端口与地址。
func BrowseMDNS(ctx context.Context) ([]MDNSService, error) {
	return browseMDNS(ctx)
}
