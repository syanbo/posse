package desk

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

// DragSourceItem 描述远端拖拽剪贴板上捕获的单个顶层文件或目录元数据。
// 仅包含清洗后的显示名、类型与大小，不向观看端暴露远端本机绝对路径。
type DragSourceItem struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
	IsDir bool   `json:"isDir,omitempty"`
	Size  int64  `json:"size,omitempty"`
	UTI   string `json:"uti,omitempty"`
}

// DragSourceOffer 是远端通过 desk.watch.open 控制流向观看端推送的拖出报价。
type DragSourceOffer struct {
	Token       string           `json:"token"`
	ChangeCount int64            `json:"changeCount"`
	Items       []DragSourceItem `json:"items"`
}

// DragSourceSnapshot 是远端拖拽剪贴板（NSPasteboardNameDrag）的原始文件快照。
type DragSourceSnapshot struct {
	ChangeCount int64
	Paths       []string
}

// DragPasteboardBackend 抽象远端系统拖拽剪贴板读取接口，便于无头测试与跨平台编译。
type DragPasteboardBackend interface {
	ChangeCount() (int64, bool)
	ReadFilePaths() (DragSourceSnapshot, bool)
}

// PullFileMeta 描述 desk.watch.pull 协议中单个远端文件/子目录的传输清单条目。
// 单文件拉取时 RelPath 为空串；目录拉取时 RelPath 为相对于目标目录根的安全斜杠路径。
type PullFileMeta struct {
	RelPath string `json:"relPath"`
	Size    int64  `json:"size,omitempty"`
	IsDir   bool   `json:"isDir,omitempty"`
}

// DragSourceWatcher 维护远端拖拽剪贴板的 changeCount 基线，只在发生新拖拽变化时才读取文件路径。
type DragSourceWatcher struct {
	backend DragPasteboardBackend

	mu          sync.Mutex
	initialized bool
	lastCount   int64
}

// NewDragSourceWatcher 创建拖拽剪贴板监视器；backend 为 nil 时使用系统默认后端。
func NewDragSourceWatcher(backend DragPasteboardBackend) *DragSourceWatcher {
	if backend == nil {
		backend = SystemDragPasteboard()
	}
	return &DragSourceWatcher{backend: backend}
}

// SyncInitial 记录初始 changeCount 基线，避免观看前历史遗留在拖拽剪贴板里的文件被误触发。
func (w *DragSourceWatcher) SyncInitial() {
	if w == nil || w.backend == nil {
		return
	}
	cnt, ok := w.backend.ChangeCount()
	if !ok {
		return
	}
	w.mu.Lock()
	w.initialized = true
	w.lastCount = cnt
	w.mu.Unlock()
}

// Poll 检测远端拖拽剪贴板是否发生了新的拖拽操作。
// 返回 changed=true 时即使 Paths 为空也表示发生了非文件拖拽（如拖选网页文字），调用方可据此清空旧报价。
func (w *DragSourceWatcher) Poll() (DragSourceSnapshot, bool) {
	if w == nil || w.backend == nil {
		return DragSourceSnapshot{}, false
	}
	cnt, ok := w.backend.ChangeCount()
	if !ok {
		return DragSourceSnapshot{}, false
	}
	w.mu.Lock()
	if !w.initialized {
		w.initialized = true
		w.lastCount = cnt
		w.mu.Unlock()
		return DragSourceSnapshot{}, false
	}
	if cnt == w.lastCount {
		w.mu.Unlock()
		return DragSourceSnapshot{}, false
	}
	w.mu.Unlock()

	snap, rok := w.backend.ReadFilePaths()
	if !rok {
		// 即使读取失败也推进基线，避免坏状态每 100ms 反复重试
		w.mu.Lock()
		w.lastCount = cnt
		w.mu.Unlock()
		return DragSourceSnapshot{ChangeCount: cnt}, true
	}
	w.mu.Lock()
	if snap.ChangeCount > 0 {
		w.lastCount = snap.ChangeCount
	} else {
		w.lastCount = cnt
		snap.ChangeCount = cnt
	}
	w.mu.Unlock()
	return snap, true
}

// InferDragItemUTI 根据文件名扩展名与目录标志推导 macOS NSFilePromiseProvider 所需的 UTI。
func InferDragItemUTI(name string, isDir bool) string {
	ext := strings.ToLower(path.Ext(name))
	if isDir {
		switch ext {
		case ".app":
			return "com.apple.application-bundle"
		case ".rtfd":
			return "com.apple.rtfd"
		case ".xcodeproj":
			return "com.apple.xcode.project"
		case ".xcworkspace", ".framework", ".bundle":
			return "com.apple.package"
		default:
			return "public.folder"
		}
	}
	switch ext {
	case ".png":
		return "public.png"
	case ".jpg", ".jpeg":
		return "public.jpeg"
	case ".gif":
		return "com.compuserve.gif"
	case ".webp":
		return "org.webmproject.webp"
	case ".heic":
		return "public.heic"
	case ".svg":
		return "public.svg-image"
	case ".pdf":
		return "com.adobe.pdf"
	case ".txt", ".log":
		return "public.plain-text"
	case ".md", ".markdown":
		return "net.daringfireball.markdown"
	case ".json":
		return "public.json"
	case ".csv":
		return "public.comma-separated-values-text"
	case ".xml":
		return "public.xml"
	case ".html", ".htm":
		return "public.html"
	case ".zip":
		return "public.zip-archive"
	case ".gz", ".tgz":
		return "org.gnu.gnu-zip-archive"
	case ".tar":
		return "public.tar-archive"
	case ".dmg":
		return "com.apple.disk-image-udif"
	case ".mp4":
		return "public.mpeg-4"
	case ".mov":
		return "com.apple.quicktime-movie"
	case ".mp3":
		return "public.mp3"
	case ".wav":
		return "com.microsoft.waveform-audio"
	case ".m4a":
		return "public.mpeg-4-audio"
	default:
		return "public.data"
	}
}

// BuildDragSourceOffer 校验远端拖拽剪贴板上的路径并构建可安全发往观看端的报价清单，
// 同时返回与 Item.Index 一一对应的服务端已批准绝对路径表（跳过符号链接与非常规节点，受 MaxDropTopItems 限制）。
func BuildDragSourceOffer(rawPaths []string) (items []DragSourceItem, approvedPaths []string) {
	if len(rawPaths) == 0 {
		return nil, nil
	}
	seenAbs := make(map[string]bool, len(rawPaths))
	takenNames := make(map[string]bool, len(rawPaths))
	for _, raw := range rawPaths {
		if len(items) >= MaxDropTopItems {
			break
		}
		abs := filepath.Clean(strings.TrimSpace(raw))
		if abs == "" || !filepath.IsAbs(abs) || seenAbs[abs] {
			continue
		}
		seenAbs[abs] = true
		info, err := os.Lstat(abs)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		isDir := info.IsDir()
		if !isDir && !info.Mode().IsRegular() {
			continue
		}
		var size int64
		if !isDir {
			if info.Size() < 0 || info.Size() > MaxDropTotalBytes {
				continue
			}
			size = info.Size()
		}
		name, uerr := uniqueSegmentName(filepath.Base(abs), takenNames)
		if uerr != nil {
			continue
		}
		items = append(items, DragSourceItem{
			Index: len(items),
			Name:  name,
			IsDir: isDir,
			Size:  size,
			UTI:   InferDragItemUTI(name, isDir),
		})
		approvedPaths = append(approvedPaths, abs)
	}
	return items, approvedPaths
}

// ScanPullItem 扫描单个已批准的远端拖出条目（单个普通文件或单个目录树），返回传输清单与相对源路径映射。
// 全程使用 Lstat 跳过符号链接与特殊文件，并将客户端相对路径与源目录内相对路径分离映射，以便服务端经 os.OpenRoot 严格限域读取。
func ScanPullItem(approvedPath string) (topName string, isDir bool, entries []PullFileMeta, srcRelByEntry map[string]string, totalBytes int64, err error) {
	abs := filepath.Clean(strings.TrimSpace(approvedPath))
	if abs == "" || !filepath.IsAbs(abs) {
		return "", false, nil, nil, 0, errors.New("invalid pull source path")
	}
	info, lerr := os.Lstat(abs)
	if lerr != nil {
		return "", false, nil, nil, 0, lerr
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", false, nil, nil, 0, errors.New("symlinks are not allowed in drag-out pull")
	}
	takenTop := map[string]bool{}
	topName, uerr := uniqueSegmentName(filepath.Base(abs), takenTop)
	if uerr != nil {
		return "", false, nil, nil, 0, uerr
	}
	srcRelByEntry = map[string]string{}

	if info.Mode().IsRegular() {
		if info.Size() < 0 || info.Size() > MaxDropTotalBytes {
			return "", false, nil, nil, 0, fmt.Errorf("pull exceeds max total size of %d MiB", MaxDropTotalBytes>>20)
		}
		entries = []PullFileMeta{{RelPath: "", Size: info.Size()}}
		srcRelByEntry[""] = filepath.Base(abs)
		return topName, false, entries, srcRelByEntry, info.Size(), nil
	}
	if !info.IsDir() {
		return "", false, nil, nil, 0, errors.New("unsupported pull source file type")
	}

	dirRelMap := map[string]string{abs: ""}
	takenByDir := map[string]map[string]bool{}
	err = filepath.WalkDir(abs, func(cur string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if cur == abs {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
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
		segName, serr := uniqueSegmentName(d.Name(), sibs)
		if serr != nil {
			return serr
		}
		candRel := segName
		if parentRel != "" {
			candRel = parentRel + "/" + segName
		}
		cleanRel, cerr := SanitizeDropRelPath(candRel)
		if cerr != nil {
			return cerr
		}
		if len(entries) >= MaxDropEntries {
			return fmt.Errorf("pull exceeds max %d entries", MaxDropEntries)
		}
		if d.IsDir() {
			dirRelMap[cur] = cleanRel
			entries = append(entries, PullFileMeta{RelPath: cleanRel, IsDir: true})
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if fi.Size() < 0 || totalBytes+fi.Size() > MaxDropTotalBytes {
			return fmt.Errorf("pull exceeds max total size of %d MiB", MaxDropTotalBytes>>20)
		}
		origRel, rerr := filepath.Rel(abs, cur)
		if rerr != nil || !filepath.IsLocal(origRel) {
			return fmt.Errorf("invalid relative source path for %q", cur)
		}
		entries = append(entries, PullFileMeta{RelPath: cleanRel, Size: fi.Size()})
		srcRelByEntry[cleanRel] = origRel
		totalBytes += fi.Size()
		return nil
	})
	if err != nil {
		return "", false, nil, nil, 0, err
	}
	return topName, true, entries, srcRelByEntry, totalBytes, nil
}
