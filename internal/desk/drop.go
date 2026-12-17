package desk

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	// MaxDropTopItems 单次跨机拖拽允许的顶层文件/目录上限。
	MaxDropTopItems = 64
	// MaxDropEntries 单次跨机拖拽展开后的最大条目数（含目录与普通文件）。
	MaxDropEntries = 512
	// MaxDropTotalBytes 单次跨机拖拽允许的总字节上限（256 MiB）。
	MaxDropTotalBytes int64 = 256 << 20
	// DropChunkSize 跨机拖拽流式传输的单块大小（64 KiB），便于拥塞退让与低内存占用。
	DropChunkSize = 64 << 10
	// DropDirName 远端接收拖拽文件的默认落盘子目录名（位于 ~/Downloads/Posse Drop）。
	DropDirName = "Posse Drop"
)

// DropFileMeta 描述单次跨机拖拽清单中的一条文件或目录元数据。
type DropFileMeta struct {
	RelPath string `json:"relPath"`
	Size    int64  `json:"size,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	IsDir   bool   `json:"isDir,omitempty"`
}

// DropRequest 是常驻进程通过 CtrlDropFiles 下发给 desk helper 的远端原生落点投递指令。
type DropRequest struct {
	DropID string   `json:"dropId"`
	X      uint16   `json:"x"`
	Y      uint16   `json:"y"`
	Paths  []string `json:"paths"`
}

// DropResult 是 desk helper 通过 KindDropResult 回报的原生投递结果。
type DropResult struct {
	DropID    string `json:"dropId"`
	Delivered bool   `json:"delivered"`
	Operation uint64 `json:"operation,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// ValidDropID 校验 dropId 仅包含安全的字母/数字/下划线/短横线且长度受控。
func ValidDropID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

// SanitizeDropRelPath 严格校验跨机拖拽的相对路径，彻底阻断路径穿越、反斜杠、控制字符与超长段名。
func SanitizeDropRelPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("empty drop path")
	}
	if strings.ContainsRune(raw, '\\') || strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") {
		return "", fmt.Errorf("invalid drop path %q", raw)
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("control character in drop path %q", raw)
		}
	}
	parts := strings.Split(raw, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." || len(seg) > 255 {
			return "", fmt.Errorf("invalid path segment %q", seg)
		}
		// 拒绝 Windows 盘符前缀或保留冒号形式，防止跨平台路径歧义
		if strings.ContainsRune(seg, ':') {
			return "", fmt.Errorf("disallowed colon in path segment %q", seg)
		}
	}
	cleaned := path.Clean(raw)
	if cleaned != raw || !filepath.IsLocal(filepath.FromSlash(cleaned)) {
		return "", fmt.Errorf("non-canonical drop path %q", raw)
	}
	return cleaned, nil
}

// DefaultDropDir 返回远端默认拖拽落盘目录 ~/Downloads/Posse Drop。
func DefaultDropDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New("cannot resolve user home directory")
	}
	return filepath.Join(home, "Downloads", DropDirName), nil
}

// AllocateDropTopName 在受限根目录 root 内为顶层文件或文件夹分配不冲突的安全名称，避免覆盖用户已有文件；
// 同时核对并登记同批次预留名集合 reserved（MF-3-1），防止单次拖拽内多个同名文件互相覆盖。
func AllocateDropTopName(root *os.Root, baseName string, reserved map[string]bool) (string, error) {
	clean, err := SanitizeDropRelPath(baseName)
	if err != nil || strings.ContainsRune(clean, '/') {
		return "", fmt.Errorf("invalid top-level drop name %q", baseName)
	}
	isTaken := func(name string) bool {
		if reserved != nil && reserved[name] {
			return true
		}
		_, lerr := root.Lstat(name)
		return !errors.Is(lerr, os.ErrNotExist)
	}
	if !isTaken(clean) {
		if reserved != nil {
			reserved[clean] = true
		}
		return clean, nil
	}
	ext := path.Ext(clean)
	stem := strings.TrimSuffix(clean, ext)
	if stem == "" {
		stem, ext = clean, ""
	}
	for i := 2; i <= 9999; i++ {
		cand := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if len(cand) > 255 {
			maxStem := max(1, 255-len(ext)-len(fmt.Sprintf(" (%d)", i)))
			cand = fmt.Sprintf("%s (%d)%s", stem[:min(len(stem), maxStem)], i, ext)
		}
		if !isTaken(cand) {
			if reserved != nil {
				reserved[cand] = true
			}
			return cand, nil
		}
	}
	return "", fmt.Errorf("too many name collisions for %q", baseName)
}

func uniqueSegmentName(rawBase string, taken map[string]bool) (string, error) {
	// 将 macOS Finder 文件名中的冒号（APFS 用 : 存储显示名里的 /）规整为下划线，并避开同级重名。
	base := strings.TrimSpace(strings.ReplaceAll(rawBase, ":", "_"))
	if base == "" || base == "." || base == ".." {
		base = "file"
	}
	if len(base) > 255 {
		ext := path.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		maxStem := max(1, 255-len(ext))
		base = stem[:min(len(stem), maxStem)] + ext
	}
	if _, err := SanitizeDropRelPath(base); err != nil {
		return "", err
	}
	if !taken[base] {
		taken[base] = true
		return base, nil
	}
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem, ext = base, ""
	}
	for i := 2; i <= 9999; i++ {
		cand := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if len(cand) > 255 {
			maxStem := max(1, 255-len(ext)-len(fmt.Sprintf(" (%d)", i)))
			cand = fmt.Sprintf("%s (%d)%s", stem[:min(len(stem), maxStem)], i, ext)
		}
		if !taken[cand] {
			taken[cand] = true
			return cand, nil
		}
	}
	return "", fmt.Errorf("too many name collisions for %q", rawBase)
}

// ScanDropPaths 扫描本地拖入的文件或目录，生成安全相对路径清单并计算每个普通文件的 SHA-256。
// 符号链接及特殊设备节点一律跳过，防止软链逃逸读取敏感路径。
func ScanDropPaths(localPaths []string) (entries []DropFileMeta, localByRel map[string]string, totalBytes int64, skippedSymlinks int, err error) {
	if len(localPaths) == 0 {
		return nil, nil, 0, 0, errors.New("no files to drop")
	}
	if len(localPaths) > MaxDropTopItems {
		return nil, nil, 0, 0, fmt.Errorf("too many dropped items (%d > %d)", len(localPaths), MaxDropTopItems)
	}
	localByRel = map[string]string{}
	takenTop := map[string]bool{}

	addRegular := func(rel, abs string, size int64) error {
		if len(entries) >= MaxDropEntries {
			return fmt.Errorf("drop exceeds max %d entries", MaxDropEntries)
		}
		if size < 0 || totalBytes+size > MaxDropTotalBytes {
			return fmt.Errorf("drop exceeds max total size of %d MiB", MaxDropTotalBytes>>20)
		}
		sum, err := hashFileSHA256(abs)
		if err != nil {
			return err
		}
		entries = append(entries, DropFileMeta{
			RelPath: rel,
			Size:    size,
			SHA256:  sum,
		})
		localByRel[rel] = abs
		totalBytes += size
		return nil
	}

	for _, rawPath := range localPaths {
		abs := filepath.Clean(strings.TrimSpace(rawPath))
		if abs == "" {
			continue
		}
		info, lerr := os.Lstat(abs)
		if lerr != nil {
			return nil, nil, 0, skippedSymlinks, lerr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			skippedSymlinks++
			continue
		}
		topName, uerr := uniqueSegmentName(filepath.Base(abs), takenTop)
		if uerr != nil {
			return nil, nil, 0, skippedSymlinks, uerr
		}
		if info.Mode().IsRegular() {
			if err := addRegular(topName, abs, info.Size()); err != nil {
				return nil, nil, 0, skippedSymlinks, err
			}
			continue
		}
		if !info.IsDir() {
			skippedSymlinks++
			continue
		}
		// 递归扫描目录，始终以 Lstat 跳过符号链接，并对各层子目录/文件名做一致的冒号规整与同级重名避让（SF-3-3）。
		if len(entries) >= MaxDropEntries {
			return nil, nil, 0, skippedSymlinks, fmt.Errorf("drop exceeds max %d entries", MaxDropEntries)
		}
		entries = append(entries, DropFileMeta{RelPath: topName, IsDir: true})
		dirRelMap := map[string]string{abs: topName}
		takenByDir := map[string]map[string]bool{}
		err = filepath.WalkDir(abs, func(cur string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if cur == abs {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				skippedSymlinks++
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			parentRel, ok := dirRelMap[filepath.Dir(cur)]
			if !ok {
				return fmt.Errorf("missing parent mapping for %q", cur)
			}
			sibs := takenByDir[parentRel]
			if sibs == nil {
				sibs = map[string]bool{}
				takenByDir[parentRel] = sibs
			}
			segName, uerr := uniqueSegmentName(d.Name(), sibs)
			if uerr != nil {
				return uerr
			}
			rel, serr := SanitizeDropRelPath(parentRel + "/" + segName)
			if serr != nil {
				return serr
			}
			if d.IsDir() {
				if len(entries) >= MaxDropEntries {
					return fmt.Errorf("drop exceeds max %d entries", MaxDropEntries)
				}
				dirRelMap[cur] = rel
				entries = append(entries, DropFileMeta{RelPath: rel, IsDir: true})
				return nil
			}
			if !d.Type().IsRegular() {
				skippedSymlinks++
				return nil
			}
			fi, ierr := d.Info()
			if ierr != nil {
				return ierr
			}
			return addRegular(rel, cur, fi.Size())
		})
		if err != nil {
			return nil, nil, 0, skippedSymlinks, err
		}
	}
	if len(entries) == 0 {
		return nil, nil, 0, skippedSymlinks, errors.New("no regular files or directories to drop")
	}
	return entries, localByRel, totalBytes, skippedSymlinks, nil
}

func hashFileSHA256(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
