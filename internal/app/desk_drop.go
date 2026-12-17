package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"posse/internal/client"
	"posse/internal/desk"
	"posse/internal/errtext"
	"posse/internal/rpc"
)

type deskDropReadyResp struct {
	DropID     string               `json:"dropId"`
	ChunkSize  int                  `json:"chunkSize"`
	Congestion desk.CongestionLevel `json:"congestion,omitempty"`
}

type deskDropStreamEvent struct {
	Type       string               `json:"type"`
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

// handleDragHover 更新本机 Finder 文件拖到远程桌面画面上方时的悬停状态，只刷新浮层不挤压视频区。
func (dw *deskViewerWindow) handleDragHover(active bool, count int) {
	dw.mu.Lock()
	next := 0
	if active && count > 0 {
		next = count
	}
	if dw.dropHoverCount == next {
		dw.mu.Unlock()
		return
	}
	dw.dropHoverCount = next
	dw.mu.Unlock()
	dw.invalidateNotice()
}

func (dw *deskViewerWindow) cancelActiveDrop() {
	dw.mu.Lock()
	cancel := dw.dropCancel
	dw.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// handleFileDrop 响应从本机 Finder 拖入远程桌面窗口的文件/目录：
// 在后台扫描文件并计算 SHA-256，打开受鉴权流式 RPC desk.watch.drop 分块传输，
// 按远端拥塞状态协作退让带宽，完成后通知用户落点投递或远端安全保存结果。
func (dw *deskViewerWindow) handleFileDrop(paths []string, x, y uint16) {
	if len(paths) == 0 {
		return
	}
	dw.mu.Lock()
	dw.dropHoverCount = 0
	if dw.state != deskViewerStreaming || dw.cli == nil || dw.watchID == "" || dw.ctx == nil {
		dw.mu.Unlock()
		dw.invalidateNotice()
		return
	}
	if !dw.capDrop {
		dw.noticeText = appL().DeskViewerDropUnsupported()
		dw.clearNoticeActionsLocked()
		dw.mu.Unlock()
		dw.invalidateNotice()
		return
	}
	if dw.dropBusy {
		dw.noticeText = appL().DeskViewerDropBusy()
		dw.clearNoticeActionsLocked()
		dw.mu.Unlock()
		dw.invalidateNotice()
		return
	}
	dropCtx, dropCancel := context.WithCancel(dw.ctx)
	cli := dw.cli
	watchID := dw.watchID
	ident := dw.remoteIdent
	gen := dw.sessionGen
	dw.dropBusy = true
	dw.dropCount = len(paths)
	dw.dropPercent = 0
	dw.dropCongestion = desk.CongestionNone
	dw.dropCancel = dropCancel
	dw.noticeText = ""
	dw.clearNoticeActionsLocked()
	dw.mu.Unlock()
	dw.invalidateNotice()

	go dw.runFileDrop(dropCtx, dropCancel, gen, cli, ident, watchID, paths, x, y)
}

func (dw *deskViewerWindow) runFileDrop(
	ctx context.Context,
	cancel context.CancelFunc,
	gen uint64,
	cli *client.Client,
	ident rpc.DesktopIdentity,
	watchID string,
	paths []string,
	x, y uint16,
) {
	defer cancel()
	finishNotice := func(msg, remoteDropID string) {
		dw.mu.Lock()
		if dw.sessionGen == gen {
			dw.dropBusy = false
			dw.dropCancel = nil
			dw.dropPercent = 0
			dw.dropCongestion = desk.CongestionNone
			if msg != "" {
				dw.noticeText = msg
				dw.clearNoticeActionsLocked()
				dw.noticeRemoteDropID = remoteDropID
			}
		}
		dw.mu.Unlock()
		dw.invalidateNotice()
	}

	entries, localByRel, totalBytes, _, err := desk.ScanDropPaths(paths)
	if err != nil {
		if ctx.Err() != nil {
			finishNotice(appL().DeskViewerDropCancelled(), "")
			return
		}
		finishNotice(errtext.Text(err), "")
		return
	}
	// NH-3-1：按实际入列的顶层项计数（自动扣除被跳过的顶层符号链接），反馈数量更准确。
	topSeen := map[string]bool{}
	for _, e := range entries {
		top, _, _ := strings.Cut(e.RelPath, "/")
		if top != "" {
			topSeen[top] = true
		}
	}
	topCount := len(topSeen)
	if topCount == 0 {
		topCount = len(paths)
	}
	dw.mu.Lock()
	if dw.sessionGen == gen {
		dw.dropCount = topCount
	}
	dw.mu.Unlock()
	dw.invalidateNotice()

	var ready deskDropReadyResp
	conn, br, err := cli.Open(ctx, "desk.watch.drop", map[string]any{
		"desktop": ident,
		"watchId": watchID,
		"x":       x,
		"y":       y,
		"files":   entries,
	}, &ready)
	if err != nil {
		if ctx.Err() != nil {
			finishNotice(appL().DeskViewerDropCancelled(), "")
			return
		}
		finishNotice(errtext.Text(err), "")
		return
	}
	defer conn.Close()

	// 取消上下文时立即关闭连接，避免读写阻塞。
	stopWatch := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopWatch()

	// 异步读取远端进度与最终投递结果（与上行流并发，避免写满缓冲死锁）。
	doneEv := make(chan deskDropStreamEvent, 1)
	readErrCh := make(chan error, 1)
	go func() {
		for {
			line, rerr := rpc.ReadBoundedLine(br, 64<<10)
			if rerr != nil {
				readErrCh <- rerr
				return
			}
			var ev deskDropStreamEvent
			if json.Unmarshal(line, &ev) != nil {
				continue
			}
			switch ev.Type {
			case "progress":
				pct := 0
				if totalBytes > 0 {
					pct = int(min(100, ev.BytesDone*100/totalBytes))
				}
				dw.mu.Lock()
				if dw.sessionGen == gen {
					dw.dropPercent = pct
					dw.dropCongestion = ev.Congestion
				}
				dw.mu.Unlock()
				dw.invalidateNotice()
			case "done", "error":
				doneEv <- ev
				return
			}
		}
	}()

	chunkSize := ready.ChunkSize
	if chunkSize <= 0 || chunkSize > desk.DropChunkSize {
		chunkSize = desk.DropChunkSize
	}
	buf := make([]byte, chunkSize)
	var sentBytes int64
	lastSentUI := time.Now()
	sendErr := func() error {
		for _, entry := range entries {
			if entry.IsDir {
				continue
			}
			localPath := localByRel[entry.RelPath]
			f, oerr := os.Open(localPath)
			if oerr != nil {
				return oerr
			}
			var rem int64 = entry.Size
			for rem > 0 {
				if err := ctx.Err(); err != nil {
					_ = f.Close()
					return err
				}
				want := int(min(int64(len(buf)), rem))
				n, rerr := io.ReadFull(f, buf[:want])
				if n > 0 {
					_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
					if _, werr := conn.Write(buf[:n]); werr != nil {
						_ = f.Close()
						return werr
					}
					rem -= int64(n)
					sentBytes += int64(n)
					if totalBytes > 0 && time.Since(lastSentUI) >= 120*time.Millisecond {
						lastSentUI = time.Now()
						pct := int(min(99, sentBytes*100/totalBytes))
						dw.mu.Lock()
						if dw.sessionGen == gen && pct > dw.dropPercent {
							dw.dropPercent = pct
						}
						dw.mu.Unlock()
						dw.invalidateNotice()
					}
				}
				if rerr != nil {
					_ = f.Close()
					return rerr
				}
			}
			_ = f.Close()
		}
		return nil
	}()
	if sendErr != nil {
		if ctx.Err() != nil {
			finishNotice(appL().DeskViewerDropCancelled(), "")
			return
		}
		// 若远端已返回结构化错误事件则优先展示远端错误原因
		select {
		case ev := <-doneEv:
			if ev.Type == "error" && ev.Message != "" {
				finishNotice(ev.Message, "")
				return
			}
		default:
		}
		finishNotice(errtext.Text(sendErr), "")
		return
	}

	select {
	case ev := <-doneEv:
		if ev.Type == "error" {
			finishNotice(ev.Message, "")
			return
		}
		if ev.Delivered {
			finishNotice(appL().DeskViewerDropDelivered(topCount), "")
			return
		}
		shortDir := formatRemoteDropDir(ev.SavedDir)
		dropID := strings.TrimSpace(ev.DropID)
		if dropID == "" {
			dropID = ready.DropID
		}
		finishNotice(appL().DeskViewerDropSaved(topCount, shortDir), dropID)
	case rerr := <-readErrCh:
		if ctx.Err() != nil {
			finishNotice(appL().DeskViewerDropCancelled(), "")
			return
		}
		if errors.Is(rerr, io.EOF) {
			finishNotice(appL().DeskViewerDropCancelled(), "")
			return
		}
		finishNotice(errtext.Text(rerr), "")
	case <-ctx.Done():
		finishNotice(appL().DeskViewerDropCancelled(), "")
	}
}

func formatRemoteDropDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "~/Downloads/" + desk.DropDirName
	}
	base := filepath.Base(dir)
	parent := filepath.Base(filepath.Dir(dir))
	if parent == "Downloads" && base == desk.DropDirName {
		return "~/Downloads/" + desk.DropDirName
	}
	return dir
}
