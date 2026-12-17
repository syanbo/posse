package daemon

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"posse/internal/desk"
	"posse/internal/rpc"
)

type deskWatchDropParams struct {
	Desktop *rpc.DesktopIdentity `json:"desktop"`
	WatchID string               `json:"watchId"`
	X       uint16               `json:"x"`
	Y       uint16               `json:"y"`
	Files   []desk.DropFileMeta  `json:"files"`
}

type deskWatchDropReady struct {
	DropID     string               `json:"dropId"`
	ChunkSize  int                  `json:"chunkSize"`
	Congestion desk.CongestionLevel `json:"congestion,omitempty"`
}

type deskWatchDropEvent struct {
	Type       string               `json:"type"` // "progress" | "done" | "error"
	DropID     string               `json:"dropId,omitempty"`
	BytesDone  int64                `json:"bytesDone,omitempty"`
	TotalBytes int64                `json:"totalBytes,omitempty"`
	FilesDone  int                  `json:"filesDone,omitempty"`
	TotalFiles int                  `json:"totalFiles,omitempty"`
	Congestion desk.CongestionLevel `json:"congestion,omitempty"`
	Delivered  bool                 `json:"delivered,omitempty"`
	Reason     string               `json:"reason,omitempty"`
	SavedDir   string               `json:"savedDir,omitempty"`
	SavedPaths []string             `json:"savedPaths,omitempty"`
	Message    string               `json:"message,omitempty"`
}

const (
	deskDropReadTimeout       = 30 * time.Second
	deskDropWriteTimeout      = 10 * time.Second
	deskDropProgressByteStep  = 256 << 10
	deskDropInjectWaitTimeout = 4 * time.Second
)

// deskWatchDrop 接收跨机远程桌面拖拽的受鉴权流式文件投递：
// 强制绑定当前活跃的桌面租约与 watchId，通过 os.Root 严格限域落盘至 ~/Downloads/Posse Drop，
// 全程接入 desk 链路拥塞退让（paceBulkTransfer），校验 SHA-256 完成后触发远端原生 NSDraggingSession 投递。
func (d *Daemon) deskWatchDrop(ctx context.Context, raw json.RawMessage, conn net.Conn, br *bufio.Reader) error {
	if err := d.deskRejectTerminalPeer(ctx, "desk.watch.drop"); err != nil {
		return err
	}
	var p deskWatchDropParams
	if err := rpc.Decode(raw, &p); err != nil {
		return err
	}
	if p.Desktop == nil || p.Desktop.ClientID == "" || p.Desktop.InstanceID != d.instanceID {
		return rpc.Errorf(rpc.CodeReadOnly, "valid desktop identity is required for desk.watch.drop")
	}
	if strings.TrimSpace(p.WatchID) == "" {
		return rpc.Errorf(rpc.CodeBadRequest, "watchId is required")
	}
	plan, err := validateDropManifest(p.Files)
	if err != nil {
		return rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}

	// 核验活跃桌面租约并挂载 desktopWriter，确保租约吊销或断开时立即中止在途文件写入。
	c := &d.desktop
	c.mu.Lock()
	c.expireLocked()
	legacy, sess := d.desktopSessionLocked(p.Desktop)
	if !legacy && sess == nil {
		c.mu.Unlock()
		return rpc.Errorf(rpc.CodeReadOnly, "desktop session is not active")
	}
	dropCtx, cancelDrop := context.WithCancel(ctx)
	writer := &desktopWriter{close: func() { cancelDrop(); _ = conn.Close() }}
	if sess != nil {
		if sess.writers == nil {
			sess.writers = map[*desktopWriter]struct{}{}
		}
		sess.writers[writer] = struct{}{}
	} else {
		if c.writers == nil {
			c.writers = map[*desktopWriter]struct{}{}
		}
		c.writers[writer] = struct{}{}
	}
	c.mu.Unlock()
	defer func() {
		cancelDrop()
		c.mu.Lock()
		if sess != nil {
			delete(sess.writers, writer)
		} else {
			delete(c.writers, writer)
		}
		c.mu.Unlock()
	}()

	// 核验 watchId 与当前活跃桌面观看会话归属一致，且单会话同时只允许一个在途拖拽传输。
	d.desk.mu.Lock()
	active := d.desk.watch
	dropDirOverride := d.desk.dropDir
	d.desk.mu.Unlock()
	if active == nil || active.watchID != p.WatchID || active.clientID != p.Desktop.ClientID {
		return rpc.Errorf(rpc.CodeReadOnly, "desktop watch session mismatch or inactive")
	}
	if !active.dropActive.CompareAndSwap(false, true) {
		return rpc.Errorf("busy", "another file drop is already in progress")
	}
	defer func() {
		// 本机→远端拖拽注入会改写远端 NSPasteboardNameDrag，结束后立即重设基线防止回弹成远端拖出报价。
		active.resetDragBaseline()
		active.dropActive.Store(false)
	}()
	// SF-3-3：将本次拖拽的取消闭包绑定到活跃观看会话，一旦观看结束或被 Force 抢占立刻中断上传并回滚。
	if !active.registerDropCancel(func() { cancelDrop(); _ = conn.Close() }) {
		return rpc.Errorf(rpc.CodeReadOnly, "desktop watch session mismatch or inactive")
	}
	defer active.clearDropCancel()

	dropDir := strings.TrimSpace(dropDirOverride)
	if dropDir == "" {
		dropDir, err = desk.DefaultDropDir()
		if err != nil {
			return rpc.Errorf(rpc.CodeInternal, "resolve drop directory: %v", err)
		}
	}
	if err := os.MkdirAll(dropDir, 0o755); err != nil {
		return rpc.Errorf(rpc.CodeInternal, "create drop directory: %v", err)
	}
	root, err := os.OpenRoot(dropDir)
	if err != nil {
		return rpc.Errorf(rpc.CodeInternal, "open drop root: %v", err)
	}
	defer root.Close()

	var idRaw [8]byte
	_, _ = rand.Read(idRaw[:])
	dropID := "drop_" + hex.EncodeToString(idRaw[:])

	// MF-3-1：同批次使用 reservedTops 记录已预留顶层名，防止两个同名冲突项被分配到同一目标名造成静默互覆盖。
	reservedTops := make(map[string]bool, len(plan.topOrder))
	topMap := make(map[string]string, len(plan.topOrder))
	topIndex := make(map[string]int, len(plan.topOrder))
	topAbsPaths := make([]string, 0, len(plan.topOrder))
	for _, origTop := range plan.topOrder {
		allocTop, aerr := desk.AllocateDropTopName(root, origTop, reservedTops)
		if aerr != nil {
			return rpc.Errorf(rpc.CodeInternal, "allocate target name: %v", aerr)
		}
		topMap[origTop] = allocTop
		topIndex[origTop] = len(topAbsPaths)
		topAbsPaths = append(topAbsPaths, filepath.Join(dropDir, allocTop))
	}

	writeEvent := func(ev deskWatchDropEvent) error {
		_ = conn.SetWriteDeadline(time.Now().Add(deskDropWriteTimeout))
		return json.NewEncoder(conn).Encode(ev)
	}

	_ = conn.SetWriteDeadline(time.Now().Add(deskDropWriteTimeout))
	rpc.WriteResult(conn, deskWatchDropReady{
		DropID:     dropID,
		ChunkSize:  desk.DropChunkSize,
		Congestion: d.deskCongestion().Level,
	})

	reader := br
	if reader == nil {
		reader = bufio.NewReaderSize(conn, desk.DropChunkSize)
	}

	createdTops := make([]string, 0, len(plan.topOrder))
	createdSet := map[string]bool{}
	markCreatedTop := func(allocTop string) {
		if !createdSet[allocTop] {
			createdSet[allocTop] = true
			createdTops = append(createdTops, allocTop)
		}
	}
	completed := false
	cleanupPartial := func() {
		if completed {
			return
		}
		// MF-3-1：所有失败回滚均严格经由受限 os.Root 执行，且只清理本次真正创建出的顶层目录/文件。
		for _, allocTop := range createdTops {
			_ = root.RemoveAll(allocTop)
		}
	}
	defer cleanupPartial()

	remapRel := func(rel string) (origTop, allocTop, dstRel string) {
		head, tail, hasTail := strings.Cut(rel, "/")
		allocTop = topMap[head]
		if !hasTail {
			return head, allocTop, allocTop
		}
		return head, allocTop, allocTop + "/" + tail
	}

	buf := make([]byte, desk.DropChunkSize)
	var bytesDone int64
	var lastProgressBytes int64
	filesDone := 0

	for idx, entry := range p.Files {
		if err := dropCtx.Err(); err != nil {
			_ = writeEvent(deskWatchDropEvent{Type: "error", DropID: dropID, Message: "transfer cancelled"})
			return nil
		}
		origTop, allocTop, dstRel := remapRel(entry.RelPath)
		dstOS := filepath.FromSlash(dstRel)
		if entry.IsDir {
			// 顶层目录用原子 root.Mkdir 独占创建，避免传输前瞬间外部新建同名目录被误并入或误回滚。
			if dstRel == allocTop {
				if err := root.Mkdir(dstOS, 0o755); err != nil {
					if !errors.Is(err, os.ErrExist) {
						_ = writeEvent(deskWatchDropEvent{Type: "error", DropID: dropID, Message: fmt.Sprintf("create dir: %v", err)})
						return nil
					}
					freshTop, ferr := desk.AllocateDropTopName(root, origTop, reservedTops)
					if ferr != nil {
						_ = writeEvent(deskWatchDropEvent{Type: "error", DropID: dropID, Message: fmt.Sprintf("reallocate dir: %v", ferr)})
						return nil
					}
					if merr := root.Mkdir(filepath.FromSlash(freshTop), 0o755); merr != nil {
						_ = writeEvent(deskWatchDropEvent{Type: "error", DropID: dropID, Message: fmt.Sprintf("create dir: %v", merr)})
						return nil
					}
					allocTop = freshTop
					topMap[origTop] = freshTop
					if pos, ok := topIndex[origTop]; ok {
						topAbsPaths[pos] = filepath.Join(dropDir, freshTop)
					}
				}
			} else if err := root.MkdirAll(dstOS, 0o755); err != nil {
				_ = writeEvent(deskWatchDropEvent{Type: "error", DropID: dropID, Message: fmt.Sprintf("create dir: %v", err)})
				return nil
			}
			markCreatedTop(allocTop)
			continue
		}
		parentDir := path.Dir(dstRel)
		if parentDir != "." && parentDir != "" {
			if err := root.MkdirAll(filepath.FromSlash(parentDir), 0o755); err != nil {
				_ = writeEvent(deskWatchDropEvent{Type: "error", DropID: dropID, Message: fmt.Sprintf("create parent dir: %v", err)})
				return nil
			}
			markCreatedTop(allocTop)
		}

		partName := fmt.Sprintf(".posse-part-%s-%d", dropID, idx)
		if parentDir != "." && parentDir != "" {
			partName = parentDir + "/" + partName
		}
		partOS := filepath.FromSlash(partName)
		f, err := root.OpenFile(partOS, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
		if err != nil {
			_ = writeEvent(deskWatchDropEvent{Type: "error", DropID: dropID, Message: fmt.Sprintf("open temp file: %v", err)})
			return nil
		}

		hasher := sha256.New()
		remaining := entry.Size
		writeFailed := func(msg string) error {
			_ = f.Close()
			_ = root.Remove(partOS)
			_ = writeEvent(deskWatchDropEvent{Type: "error", DropID: dropID, Message: msg})
			return nil
		}
		for remaining > 0 {
			if err := dropCtx.Err(); err != nil {
				return writeFailed("transfer cancelled")
			}
			want := int(min(int64(len(buf)), remaining))
			_ = conn.SetReadDeadline(time.Now().Add(deskDropReadTimeout))
			n, rerr := io.ReadFull(reader, buf[:want])
			if n > 0 {
				if _, werr := f.Write(buf[:n]); werr != nil {
					return writeFailed(fmt.Sprintf("write file: %v", werr))
				}
				_, _ = hasher.Write(buf[:n])
				remaining -= int64(n)
				bytesDone += int64(n)
				if perr := d.paceBulkTransfer(dropCtx, n); perr != nil {
					return writeFailed("transfer cancelled")
				}
				if bytesDone-lastProgressBytes >= deskDropProgressByteStep {
					lastProgressBytes = bytesDone
					_ = writeEvent(deskWatchDropEvent{
						Type:       "progress",
						DropID:     dropID,
						BytesDone:  bytesDone,
						TotalBytes: plan.totalBytes,
						FilesDone:  filesDone,
						TotalFiles: plan.regularCount,
						Congestion: d.deskCongestion().Level,
					})
				}
			}
			if rerr != nil {
				return writeFailed(fmt.Sprintf("stream truncated: %v", rerr))
			}
		}
		if err := f.Close(); err != nil {
			_ = root.Remove(partOS)
			_ = writeEvent(deskWatchDropEvent{Type: "error", DropID: dropID, Message: fmt.Sprintf("close temp file: %v", err)})
			return nil
		}
		gotHash := hex.EncodeToString(hasher.Sum(nil))
		wantHash := strings.ToLower(strings.TrimSpace(entry.SHA256))
		if subtle.ConstantTimeCompare([]byte(gotHash), []byte(wantHash)) != 1 {
			_ = root.Remove(partOS)
			_ = writeEvent(deskWatchDropEvent{Type: "error", DropID: dropID, Message: fmt.Sprintf("checksum mismatch for %s", entry.RelPath)})
			return nil
		}
		// MF-3-1：顶层普通文件在 Rename 前复核目标是否被并发外部进程抢先创建；若冲突则重分配安全名，
		// 且仅在 Rename 成功之后再登记 markCreatedTop，杜绝覆盖或失败回滚误删外部既有文件。
		if parentDir == "." || parentDir == "" {
			if _, lerr := root.Lstat(dstOS); !errors.Is(lerr, os.ErrNotExist) {
				freshTop, ferr := desk.AllocateDropTopName(root, origTop, reservedTops)
				if ferr != nil {
					_ = root.Remove(partOS)
					_ = writeEvent(deskWatchDropEvent{Type: "error", DropID: dropID, Message: fmt.Sprintf("reallocate target name: %v", ferr)})
					return nil
				}
				allocTop = freshTop
				dstOS = filepath.FromSlash(freshTop)
				topMap[origTop] = freshTop
				if pos, ok := topIndex[origTop]; ok {
					topAbsPaths[pos] = filepath.Join(dropDir, freshTop)
				}
			}
		}
		if err := root.Rename(partOS, dstOS); err != nil {
			_ = root.Remove(partOS)
			_ = writeEvent(deskWatchDropEvent{Type: "error", DropID: dropID, Message: fmt.Sprintf("finalize file: %v", err)})
			return nil
		}
		markCreatedTop(allocTop)
		filesDone++
		lastProgressBytes = bytesDone
		_ = writeEvent(deskWatchDropEvent{
			Type:       "progress",
			DropID:     dropID,
			BytesDone:  bytesDone,
			TotalBytes: plan.totalBytes,
			FilesDone:  filesDone,
			TotalFiles: plan.regularCount,
			Congestion: d.deskCongestion().Level,
		})
	}
	completed = true
	active.putDropSaved(dropID, dropDir, topAbsPaths)

	// 文件全部落盘校验后，通过 desk helper 在目标落点尝试原生 NSDraggingSession 投递；
	// 若锁屏、缺辅助功能或目标窗口拒收，文件仍安全留在 dropDir 供用户使用。
	delivered := false
	reason := "saved_only"
	if active.ready.DropFiles != nil {
		injCtx, cancelInj := context.WithTimeout(dropCtx, deskDropInjectWaitTimeout)
		injRes, ierr := active.ready.DropFiles(injCtx, desk.DropRequest{
			DropID: dropID,
			X:      p.X,
			Y:      p.Y,
			Paths:  topAbsPaths,
		})
		cancelInj()
		if ierr != nil {
			reason = "unavailable"
		} else {
			delivered = injRes.Delivered
			reason = injRes.Reason
		}
	}

	_ = writeEvent(deskWatchDropEvent{
		Type:       "done",
		DropID:     dropID,
		BytesDone:  bytesDone,
		TotalBytes: plan.totalBytes,
		FilesDone:  filesDone,
		TotalFiles: plan.regularCount,
		Congestion: d.deskCongestion().Level,
		Delivered:  delivered,
		Reason:     reason,
		SavedDir:   dropDir,
		SavedPaths: topAbsPaths,
	})
	return nil
}

type validatedDropPlan struct {
	topOrder     []string
	totalBytes   int64
	regularCount int
}

func validateDropManifest(files []desk.DropFileMeta) (validatedDropPlan, error) {
	if len(files) == 0 {
		return validatedDropPlan{}, errors.New("at least one file is required")
	}
	if len(files) > desk.MaxDropEntries {
		return validatedDropPlan{}, fmt.Errorf("too many entries (%d > %d)", len(files), desk.MaxDropEntries)
	}
	var plan validatedDropPlan
	seenRel := make(map[string]bool, len(files))
	seenTop := map[string]bool{}
	for _, f := range files {
		clean, err := desk.SanitizeDropRelPath(f.RelPath)
		if err != nil {
			return validatedDropPlan{}, err
		}
		if clean != f.RelPath {
			return validatedDropPlan{}, fmt.Errorf("non-canonical path %q", f.RelPath)
		}
		if seenRel[clean] {
			return validatedDropPlan{}, fmt.Errorf("duplicate path %q", clean)
		}
		seenRel[clean] = true
		top, _, _ := strings.Cut(clean, "/")
		if !seenTop[top] {
			seenTop[top] = true
			plan.topOrder = append(plan.topOrder, top)
			if len(plan.topOrder) > desk.MaxDropTopItems {
				return validatedDropPlan{}, fmt.Errorf("too many top-level items (%d > %d)", len(plan.topOrder), desk.MaxDropTopItems)
			}
		}
		if f.IsDir {
			if f.Size != 0 {
				return validatedDropPlan{}, fmt.Errorf("directory %q must have size 0", clean)
			}
			continue
		}
		if f.Size < 0 || plan.totalBytes+f.Size > desk.MaxDropTotalBytes {
			return validatedDropPlan{}, fmt.Errorf("total drop size exceeds %d MiB", desk.MaxDropTotalBytes>>20)
		}
		sum := strings.ToLower(strings.TrimSpace(f.SHA256))
		if len(sum) != 64 {
			return validatedDropPlan{}, fmt.Errorf("invalid sha256 for %q", clean)
		}
		if _, err := hex.DecodeString(sum); err != nil {
			return validatedDropPlan{}, fmt.Errorf("invalid sha256 hex for %q", clean)
		}
		plan.totalBytes += f.Size
		plan.regularCount++
	}
	return plan, nil
}
