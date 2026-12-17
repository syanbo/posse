package app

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
	"posse/internal/deskclient"
	"posse/internal/errtext"
	"posse/internal/rpc"
)

type deskPullReadyResp struct {
	PullID     string               `json:"pullId"`
	ChunkSize  int                  `json:"chunkSize"`
	IsDir      bool                 `json:"isDir"`
	TopName    string               `json:"topName"`
	TotalBytes int64                `json:"totalBytes"`
	Files      []desk.PullFileMeta  `json:"files"`
	Congestion desk.CongestionLevel `json:"congestion,omitempty"`
}

type deskPullStreamTrailer struct {
	Type       string               `json:"type"` // "file_done" | "done" | "error"
	RelPath    string               `json:"relPath,omitempty"`
	SHA256     string               `json:"sha256,omitempty"`
	BytesSent  int64                `json:"bytesSent,omitempty"`
	Congestion desk.CongestionLevel `json:"congestion,omitempty"`
	Message    string               `json:"message,omitempty"`
}

const deskPullReadTimeout = 30 * time.Second

// sendDragOutProbe 在左键拖动起步或贴近边缘时通知远端立刻探测 NSPasteboardNameDrag，消除轮询等待延迟。
func (dw *deskViewerWindow) sendDragOutProbe() {
	dw.mu.Lock()
	conn := dw.streamConn
	ok := dw.state == deskViewerStreaming && dw.capDragOut && conn != nil
	dw.mu.Unlock()
	if !ok {
		return
	}
	dw.streamWriteMu.Lock()
	_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, _ = conn.Write([]byte(`{"type":"drag_probe"}` + "\n"))
	dw.streamWriteMu.Unlock()
}

// handleDragOutStart 在观看端窗口边缘启动本机 NSDraggingSession 时，向远端发 Esc 取消远端 Finder 拖拽并补发左键抬起，
// 防止远端文件被误移到屏幕边缘窗口或远端鼠标卡死在按下态。
func (dw *deskViewerWindow) handleDragOutStart(_ desk.DragSourceOffer, lastX, lastY uint16) {
	s := dw.currentUDP()
	if s == nil {
		return
	}
	const hidEscape = 0x29
	s.SendKey(true, hidEscape, 0)
	s.SendKey(false, hidEscape, 0)
	time.Sleep(15 * time.Millisecond)
	s.SendButton(false, desk.ButtonLeft, 1, lastX, lastY)
}

func (dw *deskViewerWindow) cancelActivePull() {
	dw.mu.Lock()
	nv := dw.nativeView
	wasBusy := dw.pullBusy
	dw.pullBusy = false
	dw.pullPercent = 0
	dw.pullCongestion = desk.CongestionNone
	if wasBusy {
		dw.noticeText = appL().DeskViewerPullCancelled()
		dw.clearNoticeActionsLocked()
	}
	dw.mu.Unlock()
	if wasBusy {
		dw.invalidateNotice()
	}
	if nv != nil {
		nv.CancelDragOut()
	}
}

// handleDragOutResult 在整批 NSFilePromiseProvider 兑现完毕、取消或超时收口后更新底部浮层（MF-DO-2）。
func (dw *deskViewerWindow) handleDragOutResult(batchID uint64, succeeded, total int, firstErr error) {
	dw.mu.Lock()
	// 仅收口当前活跃批次，防止迟到的旧批次回调误清正在进行的新批次进度条。
	if dw.pullBatchID != 0 && batchID != 0 && batchID != dw.pullBatchID {
		dw.mu.Unlock()
		return
	}
	dw.pullBusy = false
	dw.pullBatchID = 0
	dw.pullPercent = 0
	dw.pullCongestion = desk.CongestionNone
	lastPath := dw.pullLastPath
	dw.pullLastPath = ""
	switch {
	case firstErr == nil && succeeded > 0:
		dw.noticeText = appL().DeskViewerPullDone(succeeded)
		dw.clearNoticeActionsLocked()
		dw.noticeLocalPath = lastPath
	case errors.Is(firstErr, context.Canceled):
		dw.noticeText = appL().DeskViewerPullCancelled()
		dw.clearNoticeActionsLocked()
	case firstErr != nil:
		dw.noticeText = errtext.Text(firstErr)
		dw.clearNoticeActionsLocked()
	}
	dw.mu.Unlock()
	dw.invalidateNotice()
}

// handleDragOutPull 响应 Finder/本机目标应用兑现 NSFilePromiseProvider：
// 打开受鉴权 desk.watch.pull 流式 RPC，按清单读取远端字节并校验 SHA-256，
// 通过受限 os.OpenRoot 写入临时文件/目录并原子重命名至 Finder 指定的目标路径。
func (dw *deskViewerWindow) handleDragOutPull(batchCtx context.Context, req deskclient.DragOutPullRequest) error {
	batchCount := max(1, req.BatchCount)
	ordinal := max(0, min(batchCount-1, req.ItemOrdinal))
	basePct := ordinal * 100 / batchCount

	dw.mu.Lock()
	if dw.state != deskViewerStreaming || dw.cli == nil || dw.watchID == "" || dw.ctx == nil {
		dw.mu.Unlock()
		return errors.New("remote desktop session is not active")
	}
	cli := dw.cli
	watchID := dw.watchID
	ident := dw.remoteIdent
	watchCtx := dw.ctx
	gen := dw.sessionGen
	isNewBatch := !dw.pullBusy || dw.pullBatchID != req.BatchID
	dw.pullBusy = true
	dw.pullBatchID = req.BatchID
	dw.pullCount = batchCount
	if isNewBatch {
		dw.pullPercent = basePct
		dw.pullCongestion = desk.CongestionNone
		dw.pullLastPath = ""
	} else if basePct > dw.pullPercent {
		dw.pullPercent = basePct
	}
	dw.noticeText = ""
	dw.clearNoticeActionsLocked()
	dw.mu.Unlock()
	dw.invalidateNotice()

	pullCtx, cancelPull := context.WithCancel(batchCtx)
	defer cancelPull()
	stopWatchLink := context.AfterFunc(watchCtx, cancelPull)
	defer stopWatchLink()

	var ready deskPullReadyResp
	conn, br, err := cli.Open(pullCtx, "desk.watch.pull", map[string]any{
		"desktop":   ident,
		"watchId":   watchID,
		"token":     req.Token,
		"itemIndex": req.Item.Index,
	}, &ready)
	if err != nil {
		return err
	}
	defer conn.Close()

	stopConn := context.AfterFunc(pullCtx, func() { _ = conn.Close() })
	defer stopConn()

	// SF-DO-2：多文件串行拖出时将单文件进度映射到 [ordinal/batchCount, (ordinal+1)/batchCount]，保持整批进度单调递增。
	updateProgress := func(bytesDone, totalBytes int64, cong desk.CongestionLevel) {
		itemPct := 0
		if totalBytes > 0 {
			itemPct = int(min(100, bytesDone*100/totalBytes))
		} else {
			itemPct = 100
		}
		overallPct := min(100, (ordinal*100+itemPct)/batchCount)
		dw.mu.Lock()
		if dw.sessionGen == gen && dw.pullBatchID == req.BatchID {
			if overallPct > dw.pullPercent {
				dw.pullPercent = overallPct
			}
			dw.pullCongestion = cong
		}
		dw.mu.Unlock()
		dw.invalidateNotice()
	}

	err = writePullStreamToDestination(pullCtx, conn, br, ready, req.DstPath, updateProgress)
	if err == nil {
		dw.mu.Lock()
		if dw.sessionGen == gen && dw.pullBatchID == req.BatchID {
			dw.pullLastPath = filepath.Clean(req.DstPath)
		}
		dw.mu.Unlock()
		// 单个条目落地完成时把该条目份额推到满格，确保 0 字节文件或目录也能平滑推进总进度
		updateProgress(1, 1, ready.Congestion)
	}
	return err
}

func writePullStreamToDestination(
	ctx context.Context,
	conn net.Conn,
	br *bufio.Reader,
	ready deskPullReadyResp,
	dstPath string,
	onProgress func(bytesDone, totalBytes int64, cong desk.CongestionLevel),
) error {
	if len(ready.Files) > desk.MaxDropEntries {
		return fmt.Errorf("remote pull exceeds max %d entries", desk.MaxDropEntries)
	}
	if ready.TotalBytes < 0 || ready.TotalBytes > desk.MaxDropTotalBytes {
		return fmt.Errorf("remote pull exceeds max size of %d MiB", desk.MaxDropTotalBytes>>20)
	}

	dstClean := filepath.Clean(strings.TrimSpace(dstPath))
	if dstClean == "" || !filepath.IsAbs(dstClean) {
		return errors.New("invalid local destination path")
	}
	parentDir := filepath.Dir(dstClean)
	dstBase := filepath.Base(dstClean)
	if dstBase == "" || dstBase == "." || dstBase == ".." || dstBase == string(filepath.Separator) {
		return errors.New("invalid local destination filename")
	}
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return err
	}
	parentRoot, err := os.OpenRoot(parentDir)
	if err != nil {
		return err
	}
	defer parentRoot.Close()

	if br == nil {
		br = bufio.NewReaderSize(conn, desk.DropChunkSize)
	}
	chunkSize := ready.ChunkSize
	if chunkSize <= 0 || chunkSize > desk.DropChunkSize {
		chunkSize = desk.DropChunkSize
	}
	buf := make([]byte, chunkSize)

	var randRaw [6]byte
	_, _ = rand.Read(randRaw[:])
	tag := hex.EncodeToString(randRaw[:])

	var bytesDone int64
	lastUI := time.Now()
	curCong := ready.Congestion

	streamOneFile := func(dst *os.File, expectedRel string, expectedSize int64) error {
		hasher := sha256.New()
		rem := expectedSize
		for rem > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			want := int(min(int64(len(buf)), rem))
			_ = conn.SetReadDeadline(time.Now().Add(deskPullReadTimeout))
			n, rerr := io.ReadFull(br, buf[:want])
			if n > 0 {
				if _, werr := dst.Write(buf[:n]); werr != nil {
					return werr
				}
				_, _ = hasher.Write(buf[:n])
				rem -= int64(n)
				bytesDone += int64(n)
				if onProgress != nil && time.Since(lastUI) >= 120*time.Millisecond {
					lastUI = time.Now()
					onProgress(bytesDone, ready.TotalBytes, curCong)
				}
			}
			if rerr != nil {
				return rerr
			}
		}
		_ = conn.SetReadDeadline(time.Now().Add(deskPullReadTimeout))
		line, rerr := rpc.ReadBoundedLine(br, 64<<10)
		if rerr != nil {
			return rerr
		}
		var tr deskPullStreamTrailer
		if uerr := json.Unmarshal(line, &tr); uerr != nil {
			return fmt.Errorf("decode pull trailer: %w", uerr)
		}
		if tr.Type == "error" {
			return errors.New(tr.Message)
		}
		if tr.Type != "file_done" || tr.RelPath != expectedRel {
			return fmt.Errorf("unexpected pull trailer %q for %q", tr.Type, expectedRel)
		}
		gotSum := hex.EncodeToString(hasher.Sum(nil))
		wantSum := strings.ToLower(strings.TrimSpace(tr.SHA256))
		if len(wantSum) != 64 || subtle.ConstantTimeCompare([]byte(gotSum), []byte(wantSum)) != 1 {
			return fmt.Errorf("checksum mismatch for %q", expectedRel)
		}
		curCong = tr.Congestion
		if onProgress != nil {
			lastUI = time.Now()
			onProgress(bytesDone, ready.TotalBytes, curCong)
		}
		return nil
	}

	readDoneTrailer := func() error {
		_ = conn.SetReadDeadline(time.Now().Add(deskPullReadTimeout))
		line, rerr := rpc.ReadBoundedLine(br, 64<<10)
		if rerr != nil {
			return rerr
		}
		var tr deskPullStreamTrailer
		if uerr := json.Unmarshal(line, &tr); uerr != nil {
			return fmt.Errorf("decode pull done trailer: %w", uerr)
		}
		if tr.Type == "error" {
			return errors.New(tr.Message)
		}
		if tr.Type != "done" {
			return fmt.Errorf("expected pull done trailer, got %q", tr.Type)
		}
		return nil
	}

	if !ready.IsDir {
		if len(ready.Files) != 1 || ready.Files[0].IsDir || ready.Files[0].RelPath != "" {
			return errors.New("invalid single-file pull manifest")
		}
		entry := ready.Files[0]
		if entry.Size < 0 || entry.Size > desk.MaxDropTotalBytes {
			return errors.New("invalid single-file pull size")
		}
		tmpName := ".posse-pull-" + tag
		f, oerr := parentRoot.OpenFile(tmpName, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
		if oerr != nil {
			return oerr
		}
		succeeded := false
		defer func() {
			if !succeeded {
				_ = f.Close()
				_ = parentRoot.Remove(tmpName)
			}
		}()
		if err := streamOneFile(f, "", entry.Size); err != nil {
			return err
		}
		if err := readDoneTrailer(); err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		if err := parentRoot.Rename(tmpName, dstBase); err != nil {
			return err
		}
		succeeded = true
		return nil
	}

	// 目录拉取：先在同目录建隔离暂存文件夹，全部校验完毕后原子重命名落地，中断时不留半成品目录。
	stagingName := ".posse-pull-dir-" + tag
	if err := parentRoot.Mkdir(stagingName, 0o755); err != nil {
		return err
	}
	succeeded := false
	defer func() {
		if !succeeded {
			_ = parentRoot.RemoveAll(stagingName)
		}
	}()
	stageRoot, err := parentRoot.OpenRoot(stagingName)
	if err != nil {
		return err
	}
	defer stageRoot.Close()

	seenRel := make(map[string]bool, len(ready.Files))
	var declaredTotal int64
	for _, entry := range ready.Files {
		cleanRel, serr := desk.SanitizeDropRelPath(entry.RelPath)
		if serr != nil || cleanRel != entry.RelPath {
			return fmt.Errorf("invalid pull entry path %q", entry.RelPath)
		}
		if seenRel[cleanRel] {
			return fmt.Errorf("duplicate pull entry path %q", cleanRel)
		}
		seenRel[cleanRel] = true
		relOS := filepath.FromSlash(cleanRel)
		if entry.IsDir {
			if err := stageRoot.MkdirAll(relOS, 0o755); err != nil {
				return err
			}
			continue
		}
		if entry.Size < 0 || declaredTotal+entry.Size > desk.MaxDropTotalBytes {
			return fmt.Errorf("remote pull exceeds max size of %d MiB", desk.MaxDropTotalBytes>>20)
		}
		declaredTotal += entry.Size
		if parent := path.Dir(cleanRel); parent != "." && parent != "" {
			if err := stageRoot.MkdirAll(filepath.FromSlash(parent), 0o755); err != nil {
				return err
			}
		}
		f, oerr := stageRoot.OpenFile(relOS, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
		if oerr != nil {
			return oerr
		}
		serr = streamOneFile(f, cleanRel, entry.Size)
		cerr := f.Close()
		if serr != nil {
			return serr
		}
		if cerr != nil {
			return cerr
		}
	}
	if err := readDoneTrailer(); err != nil {
		return err
	}
	if err := stageRoot.Close(); err != nil {
		return err
	}
	if err := parentRoot.Rename(stagingName, dstBase); err != nil {
		// 若接收方预先创建了空占位目录，尝试移除空目录后再原子重命名（绝不删除非空目录）
		if fi, lerr := parentRoot.Lstat(dstBase); lerr == nil && fi.IsDir() {
			if rerr := parentRoot.Remove(dstBase); rerr == nil {
				if err2 := parentRoot.Rename(stagingName, dstBase); err2 == nil {
					succeeded = true
					return nil
				}
			}
		}
		return err
	}
	succeeded = true
	return nil
}
