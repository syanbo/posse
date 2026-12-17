package daemon

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"posse/internal/desk"
	"posse/internal/rpc"
)

type deskWatchPullParams struct {
	Desktop   *rpc.DesktopIdentity `json:"desktop"`
	WatchID   string               `json:"watchId"`
	Token     string               `json:"token"`
	ItemIndex int                  `json:"itemIndex"`
}

type deskWatchPullReady struct {
	PullID     string               `json:"pullId"`
	ChunkSize  int                  `json:"chunkSize"`
	IsDir      bool                 `json:"isDir"`
	TopName    string               `json:"topName"`
	TotalBytes int64                `json:"totalBytes"`
	Files      []desk.PullFileMeta  `json:"files"`
	Congestion desk.CongestionLevel `json:"congestion,omitempty"`
}

type deskWatchPullTrailer struct {
	Type       string               `json:"type"` // "file_done" | "done" | "error"
	RelPath    string               `json:"relPath,omitempty"`
	SHA256     string               `json:"sha256,omitempty"`
	BytesSent  int64                `json:"bytesSent,omitempty"`
	Congestion desk.CongestionLevel `json:"congestion,omitempty"`
	Message    string               `json:"message,omitempty"`
}

const (
	deskPullWriteTimeout = 30 * time.Second
)

// deskWatchPull 为远端→本机窗口边缘拖出提供受鉴权、能力令牌限域的流式拉取入口：
// 客户端无法指定任意远端路径，仅可凭本观看会话签发的 drag token + itemIndex 拉取远端真实拖起的文件/目录；
// 服务端经 os.OpenRoot 限域读取、跳过符号链接、按链路拥塞动态退让带宽，并为每个文件尾部附带 SHA-256 校验行。
func (d *Daemon) deskWatchPull(ctx context.Context, raw json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
	if err := d.deskRejectTerminalPeer(ctx, "desk.watch.pull"); err != nil {
		return err
	}
	var p deskWatchPullParams
	if err := rpc.Decode(raw, &p); err != nil {
		return err
	}
	if p.Desktop == nil || p.Desktop.ClientID == "" || p.Desktop.InstanceID != d.instanceID {
		return rpc.Errorf(rpc.CodeReadOnly, "valid desktop identity is required for desk.watch.pull")
	}
	if strings.TrimSpace(p.WatchID) == "" {
		return rpc.Errorf(rpc.CodeBadRequest, "watchId is required")
	}
	if !desk.ValidDropID(p.Token) || p.ItemIndex < 0 {
		return rpc.Errorf(rpc.CodeBadRequest, "valid drag token and itemIndex are required")
	}

	// 校验活跃桌面租约并挂入 desktopWriter，租约失效时立即中止拉取流。
	c := &d.desktop
	c.mu.Lock()
	c.expireLocked()
	legacy, sess := d.desktopSessionLocked(p.Desktop)
	if !legacy && sess == nil {
		c.mu.Unlock()
		return rpc.Errorf(rpc.CodeReadOnly, "desktop session is not active")
	}
	pullCtx, cancelPull := context.WithCancel(ctx)
	writer := &desktopWriter{close: func() { cancelPull(); _ = conn.Close() }}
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
		cancelPull()
		c.mu.Lock()
		if sess != nil {
			delete(sess.writers, writer)
		} else {
			delete(c.writers, writer)
		}
		c.mu.Unlock()
	}()

	d.desk.mu.Lock()
	active := d.desk.watch
	d.desk.mu.Unlock()
	if active == nil || active.watchID != p.WatchID || active.clientID != p.Desktop.ClientID {
		return rpc.Errorf(rpc.CodeReadOnly, "desktop watch session mismatch or inactive")
	}

	var idRaw [8]byte
	_, _ = rand.Read(idRaw[:])
	pullID := "pull_" + hex.EncodeToString(idRaw[:])

	okReg, busy := active.registerPullCancel(pullID, func() { cancelPull(); _ = conn.Close() })
	if busy {
		return rpc.Errorf(rpc.CodeBusy, "too many concurrent drag-out transfers")
	}
	if !okReg {
		return rpc.Errorf(rpc.CodeReadOnly, "desktop watch session mismatch or inactive")
	}
	defer active.clearPullCancel(pullID)

	approvedPath, ok := active.lookupDragOfferPath(p.Token, p.ItemIndex, time.Now())
	if !ok {
		return rpc.Errorf(rpc.CodeNotFound, "drag source offer expired or not found")
	}

	topName, isDir, entries, srcRelByEntry, totalBytes, err := desk.ScanPullItem(approvedPath)
	if err != nil {
		return rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}

	// SF-DO-1：目录根也经 parentRoot.OpenRoot 打开以强制施加 O_NOFOLLOW，封堵扫描与打开之间的目录软链替换窗口。
	var root *os.Root
	if isDir {
		parentRoot, perr := os.OpenRoot(filepath.Dir(approvedPath))
		if perr != nil {
			return rpc.Errorf(rpc.CodeInternal, "open pull parent root: %v", perr)
		}
		subRoot, serr := parentRoot.OpenRoot(filepath.Base(approvedPath))
		_ = parentRoot.Close()
		if serr != nil {
			return rpc.Errorf(rpc.CodeBadRequest, "open pull directory root: %v", serr)
		}
		root = subRoot
	} else {
		var rerr error
		root, rerr = os.OpenRoot(filepath.Dir(approvedPath))
		if rerr != nil {
			return rpc.Errorf(rpc.CodeInternal, "open pull root: %v", rerr)
		}
	}
	defer root.Close()

	// 在握手前对单文件再次通过受限 root.Lstat 核验类型，封堵扫描与打开之间的软链替换窗口。
	if !isDir {
		fi, lerr := root.Lstat(srcRelByEntry[""])
		if lerr != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return rpc.Errorf(rpc.CodeBadRequest, "pull source is no longer a regular file")
		}
	}

	writeTrailer := func(tr deskWatchPullTrailer) error {
		_ = conn.SetWriteDeadline(time.Now().Add(deskPullWriteTimeout))
		return json.NewEncoder(conn).Encode(tr)
	}

	_ = conn.SetWriteDeadline(time.Now().Add(deskPullWriteTimeout))
	rpc.WriteResult(conn, deskWatchPullReady{
		PullID:     pullID,
		ChunkSize:  desk.DropChunkSize,
		IsDir:      isDir,
		TopName:    topName,
		TotalBytes: totalBytes,
		Files:      entries,
		Congestion: d.deskCongestion().Level,
	})

	buf := make([]byte, desk.DropChunkSize)
	var bytesSent int64

	for _, entry := range entries {
		if entry.IsDir {
			continue
		}
		if err := pullCtx.Err(); err != nil {
			return nil
		}
		srcRel := srcRelByEntry[entry.RelPath]
		fi, lerr := root.Lstat(srcRel)
		if lerr != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			// 源文件在传输期间消失或被替换为非常规文件：直接关闭连接触发客户端回滚
			return nil
		}
		f, oerr := root.Open(srcRel)
		if oerr != nil {
			return nil
		}
		// SF-DO-1：对已打开的描述符做 f.Stat() 复核，防止 Lstat 与 Open 之间被替换为命名管道（FIFO）造成读阻塞。
		if st, serr := f.Stat(); serr != nil || !st.Mode().IsRegular() {
			_ = f.Close()
			return nil
		}
		hasher := sha256.New()
		remaining := entry.Size
		streamOK := true
		for remaining > 0 {
			if err := pullCtx.Err(); err != nil {
				streamOK = false
				break
			}
			want := int(min(int64(len(buf)), remaining))
			n, rerr := io.ReadFull(f, buf[:want])
			if n > 0 {
				_ = conn.SetWriteDeadline(time.Now().Add(deskPullWriteTimeout))
				if _, werr := conn.Write(buf[:n]); werr != nil {
					streamOK = false
					break
				}
				_, _ = hasher.Write(buf[:n])
				remaining -= int64(n)
				bytesSent += int64(n)
				if perr := d.paceBulkTransfer(pullCtx, n); perr != nil {
					streamOK = false
					break
				}
			}
			if rerr != nil {
				streamOK = false
				break
			}
		}
		_ = f.Close()
		if !streamOK {
			return nil
		}
		if err := writeTrailer(deskWatchPullTrailer{
			Type:       "file_done",
			RelPath:    entry.RelPath,
			SHA256:     hex.EncodeToString(hasher.Sum(nil)),
			BytesSent:  bytesSent,
			Congestion: d.deskCongestion().Level,
		}); err != nil {
			return nil
		}
	}

	_ = writeTrailer(deskWatchPullTrailer{
		Type:       "done",
		BytesSent:  bytesSent,
		Congestion: d.deskCongestion().Level,
	})
	return nil
}
