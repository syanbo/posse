// Package botavatar 管理全局机器人的自定义头像：居中裁成正方形、缩放到 256px 并保存为保留透明底的 PNG，
// 按内容 SHA-256 存放在 $POSSE_HOME/bot-avatars/<sha>.png，供常驻进程校验回收与桌面端直接缓存读取。
package botavatar

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // 支持导入 GIF 头像
	_ "image/jpeg" // 支持导入 JPEG 头像
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // 支持导入 WebP 头像
)

const (
	// Side 是机器人头像存盘的最大边长：桌面端最大按 64pt 画，两倍屏再留余量。
	Side = 256
	// MaxSource 是允许导入的原图大小上限。
	MaxSource = 20 << 20
	// 解码前先检查像素数，避免超大尺寸图片解码占满内存。
	maxSourcePixels = 50_000_000
)

// ErrBadAvatar 表示图片无法读取、格式不支持或超出大小/尺寸限制。
var ErrBadAvatar = errors.New("the image must be a PNG, JPEG, GIF, WebP, or SVG under 20 MB")

// Dir 返回机器人头像存放目录。
func Dir(home string) string { return filepath.Join(home, "bot-avatars") }

// LegacyDir 返回旧版角色头像存放目录（$POSSE_HOME/role-avatars），用于兼容回退与平滑迁移。
func LegacyDir(home string) string { return filepath.Join(home, "role-avatars") }

// Path 返回指定内容摘要在 POSSE_HOME 下的文件路径。
func Path(home, sha string) string { return filepath.Join(Dir(home), sha+".png") }

// ValidSHA 校验 64 位小写十六进制 SHA-256 摘要，防止路径穿越。
func ValidSHA(sha string) bool {
	if len(sha) != 64 {
		return false
	}
	for _, r := range sha {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// MigrateLegacy 将旧版 $POSSE_HOME/role-avatars 下的头像文件平滑迁移到 $POSSE_HOME/bot-avatars。
func MigrateLegacy(home string) {
	if strings.TrimSpace(home) == "" {
		return
	}
	legacy := LegacyDir(home)
	entries, err := os.ReadDir(legacy)
	if err != nil {
		return
	}
	if len(entries) == 0 {
		_ = os.Remove(legacy)
		return
	}
	dstDir := Dir(home)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		src := filepath.Join(legacy, e.Name())
		dst := filepath.Join(dstDir, e.Name())
		if _, err := os.Stat(dst); err == nil {
			_ = os.Remove(src)
			continue
		}
		if err := os.Rename(src, dst); err != nil {
			if data, rerr := os.ReadFile(src); rerr == nil {
				if os.WriteFile(dst, data, 0o644) == nil {
					_ = os.Remove(src)
				}
			}
		}
	}
	if left, err := os.ReadDir(legacy); err == nil && len(left) == 0 {
		_ = os.Remove(legacy)
	}
}

// Normalize 解码 PNG/JPEG/GIF/WebP 字节流，居中裁成正方形并缩放到 Side 以内，编码为保留透明通道的 PNG。
func Normalize(src []byte) ([]byte, error) {
	if len(src) == 0 || len(src) > MaxSource {
		return nil, ErrBadAvatar
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(src))
	if err != nil {
		return nil, ErrBadAvatar
	}
	switch format {
	case "png", "jpeg", "gif", "webp":
	default:
		return nil, ErrBadAvatar
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxSourcePixels {
		return nil, ErrBadAvatar
	}
	img, _, err := image.Decode(bytes.NewReader(src))
	if err != nil {
		return nil, ErrBadAvatar
	}
	return NormalizeImage(img)
}

// NormalizeImage 把已解码或已栅格化（如 SVG）的图片居中裁正方、缩放到 Side 以内并编码为透明 PNG。
func NormalizeImage(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, ErrBadAvatar
	}
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 || int64(b.Dx())*int64(b.Dy()) > maxSourcePixels {
		return nil, ErrBadAvatar
	}
	side := min(b.Dx(), b.Dy())
	at := image.Pt(b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2)
	crop := image.Rectangle{Min: at, Max: at.Add(image.Pt(side, side))}
	out := min(side, Side)
	dst := image.NewNRGBA(image.Rect(0, 0, out, out))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, crop, draw.Src, nil)
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Save 按内容摘要原子写入机器人头像 PNG（已存在时跳过写盘），返回 64 位 SHA-256 摘要。
func Save(home string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", ErrBadAvatar
	}
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	dst := Path(home, sha)
	if _, err := os.Stat(dst); err == nil {
		return sha, nil
	}
	if err := os.MkdirAll(Dir(home), 0o755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(Dir(home), ".bot-avatar-*.png")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	if _, err = f.Write(data); err == nil {
		err = f.Chmod(0o644)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("write bot avatar: %w", err)
	}
	return sha, nil
}

// Read 读出本机存着的机器人头像字节（优先新目录，回退旧 role-avatars 目录）；摘要非法或文件不存在时返回 fs.ErrNotExist。
func Read(home, sha string) ([]byte, error) {
	if !ValidSHA(sha) {
		return nil, fs.ErrNotExist
	}
	data, err := os.ReadFile(Path(home, sha))
	if errors.Is(err, fs.ErrNotExist) {
		return os.ReadFile(filepath.Join(LegacyDir(home), sha+".png"))
	}
	return data, err
}

// Has 判断本机是否存在该机器人头像文件（含旧 role-avatars 兼容回退）。
func Has(home, sha string) bool {
	if !ValidSHA(sha) {
		return false
	}
	if _, err := os.Stat(Path(home, sha)); err == nil {
		return true
	}
	_, err := os.Stat(filepath.Join(LegacyDir(home), sha+".png"))
	return err == nil
}

// Prune 清理 keep 集合之外的孤儿机器人头像文件（同时清理旧目录中的孤儿文件）。
func Prune(home string, keep map[string]bool) error {
	for _, dir := range []string{Dir(home), LegacyDir(home)} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return err
		}
		for _, e := range entries {
			sha, ok := strings.CutSuffix(e.Name(), ".png")
			if !ok || !ValidSHA(sha) || keep[sha] {
				continue
			}
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return nil
}
