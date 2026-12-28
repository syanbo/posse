package mquic

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/quic-go/quic-go"
)

// DesktopALPN 是 Mac-to-Mac 免 SSH 多流 QUIC 直连协议标识，
// 与手机单流协议 posse-mobile/1 共享同一 UDP 监听端口并在 TLS 握手期经 GetConfigForClient 分流。
const DesktopALPN = "posse-desktop/1"

const desktopMaxIncomingStreams = 256

// DesktopIdentity 是本机持久化的 Ed25519 mTLS 身份，用于配对固化公钥指纹与双向验签。
type DesktopIdentity struct {
	PrivateKey  ed25519.PrivateKey
	PublicKey   ed25519.PublicKey
	Cert        tls.Certificate
	Fingerprint string // 64 位小写 hex（32 字节 Ed25519 公钥的 SHA-256）
}

// PublicKeyFingerprint 返回 Ed25519 公钥的 64 位小写十六进制 SHA-256 指纹。
func PublicKeyFingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])
}

// CertFingerprint 校验 X.509 证书公钥为 Ed25519 并返回其指纹。
func CertFingerprint(cert *x509.Certificate) (string, error) {
	if cert == nil {
		return "", errors.New("mquic: missing peer certificate")
	}
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok || len(pub) != ed25519.PublicKeySize {
		return "", errors.New("mquic: peer certificate must use Ed25519")
	}
	return PublicKeyFingerprint(pub), nil
}

// ValidFingerprint 判断字符串是否为合法的 64 位十六进制公钥指纹。
func ValidFingerprint(fp string) bool {
	if len(fp) != 64 {
		return false
	}
	_, err := hex.DecodeString(fp)
	return err == nil
}

// NewDesktopIdentity 生成临时 Ed25519 mTLS 身份（主要用于测试或内存会话）。
func NewDesktopIdentity() (*DesktopIdentity, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return desktopIdentityFromKey(priv, pub)
}

func desktopIdentityFromKey(priv ed25519.PrivateKey, pub ed25519.PublicKey) (*DesktopIdentity, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	fp := PublicKeyFingerprint(pub)
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "posse-desktop-" + fp[:16]},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(20 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"posse-desktop"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &DesktopIdentity{
		PrivateKey: priv,
		PublicKey:  pub,
		Cert: tls.Certificate{
			Certificate: [][]byte{der},
			PrivateKey:  priv,
			Leaf:        leaf,
		},
		Fingerprint: fp,
	}, nil
}

// LoadOrCreateDesktopIdentity 从 $POSSE_HOME/desktop-identity.pem 读取或原子创建持久化 Ed25519 身份（0600）。
func LoadOrCreateDesktopIdentity(home string) (*DesktopIdentity, error) {
	if home == "" {
		return NewDesktopIdentity()
	}
	path := filepath.Join(home, "desktop-identity.pem")
	if b, err := os.ReadFile(path); err == nil {
		block, _ := pem.Decode(b)
		if block != nil && block.Type == "PRIVATE KEY" {
			if parsed, perr := x509.ParsePKCS8PrivateKey(block.Bytes); perr == nil {
				if priv, ok := parsed.(ed25519.PrivateKey); ok && len(priv) == ed25519.PrivateKeySize {
					pub := priv.Public().(ed25519.PublicKey)
					return desktopIdentityFromKey(priv, pub)
				}
			}
		}
	}
	id, err := NewDesktopIdentity()
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(id.PrivateKey)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	tmp, err := os.CreateTemp(home, ".desktop-identity-*")
	if err != nil {
		return nil, err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return nil, err
	}
	if _, err := tmp.Write(pemBytes); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return nil, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return nil, err
	}
	return id, nil
}

// DesktopConfig 返回独立的 Mac-to-Mac 多流（MaxIncomingStreams=256）QUIC 字面量配置，
// 不复用 MobileConfig，确保未来调整移动端超时参数时互不影响。
func DesktopConfig() *quic.Config {
	return &quic.Config{
		HandshakeIdleTimeout: 8 * time.Second,
		MaxIdleTimeout:       30 * time.Second,
		KeepAlivePeriod:      10 * time.Second,
		MaxIncomingStreams:   desktopMaxIncomingStreams,
	}
}

// DesktopTSConfig 返回经内置 Tailscale netstack 运行的独立多流 QUIC 配置。
func DesktopTSConfig() *quic.Config {
	c := DesktopConfig()
	c.InitialPacketSize = 1200
	c.DisablePathMTUDiscovery = true
	return c
}

// SharedServerTLS 构造共享 UDP 端口的 ALPN 分流 TLS 配置（解决 MF-v2-2）：
// - 请求 posse-mobile/1：保持 ClientAuth=NoClientCert，100% 兼容既有无客户端证书的手机端；
// - 请求 posse-desktop/1：强制 RequireAnyClientCert + Ed25519 公钥指纹 mTLS 核验。
func SharedServerTLS(mobileCert tls.Certificate, desktopCert *tls.Certificate, allowDesktopPeer func(fingerprint string) bool) *tls.Config {
	mobileCfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{mobileCert},
		NextProtos:   []string{ALPN},
		ClientAuth:   tls.NoClientCert,
	}
	var desktopCfg *tls.Config
	if desktopCert != nil && allowDesktopPeer != nil {
		dc := *desktopCert
		desktopCfg = &tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{dc},
			NextProtos:   []string{DesktopALPN},
			ClientAuth:   tls.RequireAnyClientCert,
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("mquic: desktop client certificate required")
				}
				fp, err := CertFingerprint(cs.PeerCertificates[0])
				if err != nil {
					return err
				}
				if !allowDesktopPeer(fp) {
					return fmt.Errorf("mquic: unauthorized desktop peer %s", fp[:12])
				}
				return nil
			},
		}
	}
	nextProtos := []string{ALPN}
	if desktopCfg != nil {
		nextProtos = []string{ALPN, DesktopALPN}
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{mobileCert},
		NextProtos:   nextProtos,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			if desktopCfg != nil && slices.Contains(hello.SupportedProtos, DesktopALPN) {
				return desktopCfg, nil
			}
			return mobileCfg, nil
		},
	}
}

// DesktopClientTLS 构造桌面端发起 posse-desktop/1 mTLS 拨号所用的 TLS 配置，严格校验远端固化指纹。
func DesktopClientTLS(clientCert tls.Certificate, expectedServerFP string) *tls.Config {
	want := strings.ToLower(strings.TrimSpace(expectedServerFP))
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{clientCert},
		NextProtos:         []string{DesktopALPN},
		ServerName:         "posse-desktop",
		InsecureSkipVerify: true, // 自签名证书由下方 VerifyConnection 严格比对配对固化的 Ed25519 公钥指纹
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("mquic: missing server certificate")
			}
			fp, err := CertFingerprint(cs.PeerCertificates[0])
			if err != nil {
				return err
			}
			if !ValidFingerprint(want) || subtle.ConstantTimeCompare([]byte(fp), []byte(want)) != 1 {
				return fmt.Errorf("mquic: server fingerprint mismatch (got %s)", fp[:12])
			}
			return nil
		},
	}
}

// PeerFingerprint 从已完成 mTLS 握手的桌面 QUIC 连接提取已验证的对端 Ed25519 指纹。
func PeerFingerprint(qc *quic.Conn) (string, error) {
	if qc == nil {
		return "", errors.New("mquic: nil connection")
	}
	cs := qc.ConnectionState().TLS
	if len(cs.PeerCertificates) == 0 {
		return "", errors.New("mquic: no peer certificate")
	}
	return CertFingerprint(cs.PeerCertificates[0])
}

// DialDesktop 在新 UDP socket 上向远端桌面发起 posse-desktop/1 mTLS QUIC 拨号。
func DialDesktop(ctx context.Context, addr string, tlsCfg *tls.Config, qcfg *quic.Config) (*quic.Conn, *quic.Transport, error) {
	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, nil, err
	}
	pc, err := net.ListenUDP("udp", nil)
	if err != nil {
		return nil, nil, err
	}
	return DialDesktopOver(ctx, pc, udpAddr, tlsCfg, qcfg)
}

// DialDesktopOver 在既有 PacketConn（如 LAN UDP 或 tslink.ListenPacket）上发起桌面 mTLS QUIC 拨号。
func DialDesktopOver(ctx context.Context, pc net.PacketConn, addr net.Addr, tlsCfg *tls.Config, qcfg *quic.Config) (*quic.Conn, *quic.Transport, error) {
	if qcfg == nil {
		qcfg = DesktopConfig()
	}
	tr := &quic.Transport{Conn: pc}
	qc, err := tr.Dial(ctx, addr, tlsCfg, qcfg)
	if err != nil {
		tr.Close()
		pc.Close()
		return nil, nil, err
	}
	return qc, tr, nil
}

// StreamConn 将单条双向 *quic.Stream 适配为标准 net.Conn，便于直接交给 rpc.Server 或 Unix 桥接。
func StreamConn(qc *quic.Conn, st *quic.Stream) net.Conn {
	return &quicStreamConn{qc: qc, st: st}
}

type quicStreamConn struct {
	qc *quic.Conn
	st *quic.Stream
}

func (c *quicStreamConn) Read(p []byte) (int, error)         { return c.st.Read(p) }
func (c *quicStreamConn) Write(p []byte) (int, error)        { return c.st.Write(p) }
func (c *quicStreamConn) Close() error                       { c.st.CancelRead(0); return c.st.Close() }
func (c *quicStreamConn) LocalAddr() net.Addr                { return c.qc.LocalAddr() }
func (c *quicStreamConn) RemoteAddr() net.Addr               { return c.qc.RemoteAddr() }
func (c *quicStreamConn) SetDeadline(t time.Time) error      { return c.st.SetDeadline(t) }
func (c *quicStreamConn) SetReadDeadline(t time.Time) error  { return c.st.SetReadDeadline(t) }
func (c *quicStreamConn) SetWriteDeadline(t time.Time) error { return c.st.SetWriteDeadline(t) }
