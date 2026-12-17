package remote

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const mobileKeysLockTimeout = 2 * time.Second

// ErrMobileKeyHostChanged 表示持锁复查时 hosts.json 中对应主机已删除或连接指纹变更，拒绝落盘旧映射。
var ErrMobileKeyHostChanged = errors.New("remote host configuration changed; refresh and retry")

// ValidMobilePublicKey 校验远端手机服务公钥为标准 Base64 编码的 32 字节密钥。
func ValidMobilePublicKey(s string) bool {
	if len(s) != 44 || strings.TrimSpace(s) != s {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	return err == nil && len(raw) == 32 && base64.StdEncoding.EncodeToString(raw) == s
}

// ConnHash 返回当前主机传输参数的稳定哈希；编辑目标、用户、端口、远端 home、程序路径或直连参数后哈希必然变化，
// 用于校验 host-mobile-keys.json 映射是否仍指向同一台机器。纯 SSH 主机保持既有哈希输入不变以向后兼容。
func (h Host) ConnHash() string {
	var fields []any
	if h.Transport == "" && h.PeerFingerprint == "" && h.DirectAddr == "" && h.TailscaleIP == "" {
		fields = []any{h.Target, h.User, h.Port, h.Home, h.Executable}
	} else {
		fields = []any{h.Target, h.User, h.Port, h.Home, h.Executable, h.EffectiveTransport(), strings.ToLower(strings.TrimSpace(h.PeerFingerprint)), h.DirectAddr, h.TailscaleIP}
	}
	b, _ := json.Marshal(fields)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type MobileKeyEntry struct {
	HostID    string    `json:"hostId"`
	ConnHash  string    `json:"connHash"`
	PublicKey string    `json:"publicKey"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type mobileKeysFile struct {
	Version int              `json:"version"`
	Entries []MobileKeyEntry `json:"entries"`
}

func mobileKeysPath(home string) string { return filepath.Join(home, "host-mobile-keys.json") }

// LoadMobileKeys 读取并按 hosts 的实时 ConnHash 核对已知的远端手机公钥映射，自动过滤失效或已删除条目。
func LoadMobileKeys(home string, hosts []Host) map[string]string {
	if home == "" || len(hosts) == 0 {
		return nil
	}
	b, err := os.ReadFile(mobileKeysPath(home))
	if err != nil {
		return nil
	}
	var f mobileKeysFile
	if err := json.Unmarshal(b, &f); err != nil || f.Version != 1 {
		return nil
	}
	byID := make(map[string]string, len(hosts))
	for _, h := range hosts {
		byID[h.ID] = h.ConnHash()
	}
	out := map[string]string{}
	for _, e := range f.Entries {
		if e.HostID == "" || !ValidMobilePublicKey(e.PublicKey) {
			continue
		}
		if wantHash, ok := byID[e.HostID]; ok && e.ConnHash == wantHash {
			out[e.HostID] = e.PublicKey
		}
	}
	return out
}

// SaveMobileKey 在确认 hosts.json 中该主机仍与连接快照一致后，带可超时文件锁原子更新 host-mobile-keys.json 并清扫过期条目。
func SaveMobileKey(home string, h Host, publicKey string) error {
	ctx, cancel := context.WithTimeout(context.Background(), mobileKeysLockTimeout)
	defer cancel()
	return SaveMobileKeyContext(ctx, home, h, publicKey)
}

// SaveMobileKeyContext 带 ctx 取消/超时控制更新 host-mobile-keys.json，避免外部进程长期占锁拖死远程配对并发槽。
func SaveMobileKeyContext(ctx context.Context, home string, h Host, publicKey string) error {
	publicKey = strings.TrimSpace(publicKey)
	if home == "" || h.ID == "" || publicKey == "" {
		return nil
	}
	if !ValidMobilePublicKey(publicKey) {
		return errors.New("invalid remote mobile public key")
	}
	// 先读 hosts.json（不嵌套持锁），确认该主机未被删改
	hosts, err := Load(home)
	if err != nil {
		return err
	}
	byID := make(map[string]Host, len(hosts))
	for _, item := range hosts {
		byID[item.ID] = item
	}
	cur, ok := byID[h.ID]
	if !ok || !cur.SameConnection(h) {
		return ErrMobileKeyHostChanged
	}

	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(home, "host-mobile-keys.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := flockContext(ctx, int(lock.Fd())); err != nil {
		return err
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)

	// 持锁后再次校验 hosts.json，防止并发改目标写入脏映射
	hosts, err = Load(home)
	if err != nil {
		return err
	}
	byID = make(map[string]Host, len(hosts))
	for _, item := range hosts {
		byID[item.ID] = item
	}
	cur, ok = byID[h.ID]
	if !ok || !cur.SameConnection(h) {
		return ErrMobileKeyHostChanged
	}

	var existing mobileKeysFile
	if b, err := os.ReadFile(mobileKeysPath(home)); err == nil {
		_ = json.Unmarshal(b, &existing)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	wantHash := cur.ConnHash()
	next := make([]MobileKeyEntry, 0, len(existing.Entries)+1)
	updated := false
	for _, e := range existing.Entries {
		if e.HostID == h.ID {
			if !updated {
				next = append(next, MobileKeyEntry{
					HostID:    h.ID,
					ConnHash:  wantHash,
					PublicKey: publicKey,
					UpdatedAt: time.Now().UTC(),
				})
				updated = true
			}
			continue
		}
		if other, exists := byID[e.HostID]; exists && e.ConnHash == other.ConnHash() && ValidMobilePublicKey(e.PublicKey) {
			next = append(next, e)
		}
	}
	if !updated {
		next = append(next, MobileKeyEntry{
			HostID:    h.ID,
			ConnHash:  wantHash,
			PublicKey: publicKey,
			UpdatedAt: time.Now().UTC(),
		})
	}

	data, err := json.MarshalIndent(mobileKeysFile{Version: 1, Entries: next}, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(home, ".host-mobile-keys-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, mobileKeysPath(home)); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// PublicKeyFromOfferCode 从配对码（base64url JSON）中解析远端手机服务公钥，兼容不返回顶层 publicKey 的旧版远端。
func PublicKeyFromOfferCode(code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return ""
	}
	b, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil {
		b, err = base64.URLEncoding.DecodeString(code)
		if err != nil {
			return ""
		}
	}
	var payload struct {
		PublicKeyB64 string `json:"publicKeyB64"`
	}
	if err := json.Unmarshal(b, &payload); err != nil {
		return ""
	}
	pub := strings.TrimSpace(payload.PublicKeyB64)
	if !ValidMobilePublicKey(pub) {
		return ""
	}
	return pub
}

func flockContext(ctx context.Context, fd int) error {
	for {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EINTR) {
			return err
		}
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
