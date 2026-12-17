package remote

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quic-go/quic-go"

	"posse/internal/mquic"
	"posse/internal/rpc"
)

const defaultDirectPort = 6788

// ConnectDirect 通过免 SSH 多流 mTLS QUIC（posse-desktop/1）连接远端主机，
// 并在本地 0700 目录暴露标准 Unix Socket 桥，每条本地连接映射到独立 QUIC 双向流，
// 实现跨流零队头阻塞，且对上层 internal/client 完全透明。
func ConnectDirect(ctx context.Context, h Host, opts Options) (_ *Session, err error) {
	if err := h.Validate(); err != nil {
		return nil, err
	}
	fp := strings.ToLower(strings.TrimSpace(h.PeerFingerprint))
	if !mquic.ValidFingerprint(fp) {
		return nil, errors.New("direct host requires a valid peer fingerprint")
	}
	id := opts.DirectIdentity
	if id == nil {
		if opts.LocalHome == "" {
			return nil, errors.New("direct connection requires LocalHome or DirectIdentity")
		}
		id, err = mquic.LoadOrCreateDesktopIdentity(opts.LocalHome)
		if err != nil {
			return nil, fmt.Errorf("load local desktop identity: %w", err)
		}
	}

	opts.report(StageAuth, 0)
	tlsCfg := mquic.DesktopClientTLS(id.Cert, fp)
	qc, tr, err := dialDirectRace(ctx, h, tlsCfg, opts.DirectTSListen, opts.LocalHome)
	if err != nil {
		return nil, fmt.Errorf("direct QUIC connect failed: %w", err)
	}
	closeTransport := func() {
		qc.CloseWithError(0, "")
		if tr != nil {
			tr.Close()
			if tr.Conn != nil {
				tr.Conn.Close()
			}
		}
	}

	dir, err := os.MkdirTemp("/tmp", "posse-direct-")
	if err != nil {
		closeTransport()
		return nil, err
	}
	_ = os.Chmod(dir, 0o700)
	sockPath := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		closeTransport()
		os.RemoveAll(dir)
		return nil, err
	}
	_ = os.Chmod(sockPath, 0o600)

	bridgeCtx, cancel := context.WithCancel(context.Background())
	s := &Session{
		Host:   h,
		Socket: sockPath,
		dir:    dir,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	go serveDirectBridge(bridgeCtx, ln, qc, tr, s.done)

	defer func() {
		if err != nil {
			s.Close()
		}
	}()

	opts.report(StageHandshake, 0)
	if err = rpc.Call(ctx, s.Socket, "daemon.info", nil, &s.Info); err != nil {
		return nil, fmt.Errorf("direct daemon handshake failed: %w", err)
	}
	if err = validateDirectInfo(s.Info, opts.Required); err != nil {
		return nil, err
	}
	s.Probe = rpc.RemoteProbe{
		Protocol: s.Info.Protocol,
		Platform: s.Info.Platform,
		Arch:     s.Info.Arch,
		Home:     s.Info.Home,
		Version:  s.Info.Version,
		Build:    s.Info.Build,
		Edition:  s.Info.Edition,
		Running:  true,
	}
	return s, nil
}

func validateDirectInfo(info rpc.RemoteInfo, required []string) error {
	if info.Protocol != rpc.RemoteProtocol || !supportedRemotePlatform(info.Platform) || info.InstanceID == "" {
		return errors.New("incompatible remote daemon; update and restart remote Posse")
	}
	for _, capName := range required {
		if !slices.Contains(info.Capabilities, capName) {
			return &MissingCapabilityError{Capability: capName}
		}
	}
	return nil
}

type directDialCandidate struct {
	label string
	dial  func(ctx context.Context) (*quic.Conn, *quic.Transport, error)
}

// directTailscalePort 解析 Tailscale 直连所用的 QUIC UDP 端口（SF-2A-R1）：
// LAN 与 Tailscale 共享同一服务端 QUIC 端口，因此优先复用 DirectAddr 中显式端口，
// 仅在未填 DirectAddr（纯 TailscaleIP 直连）时读取 Host.Port，否则回退 6788，防止残留 SSH 端口误拨。
func directTailscalePort(h Host) int {
	if h.DirectAddr != "" {
		if _, pStr, err := net.SplitHostPort(h.DirectAddr); err == nil {
			if p, err := strconv.Atoi(pStr); err == nil && p > 0 {
				return p
			}
		}
	}
	if h.Port > 0 {
		return h.Port
	}
	return defaultDirectPort
}

func dialDirectRace(ctx context.Context, h Host, tlsCfg *tls.Config, tsListen func(int) (net.PacketConn, error), localHome string) (*quic.Conn, *quic.Transport, error) {
	var cands []directDialCandidate
	if addr := strings.TrimSpace(h.DirectAddr); addr != "" {
		cands = append(cands, directDialCandidate{
			label: "lan:" + addr,
			dial: func(dctx context.Context) (*quic.Conn, *quic.Transport, error) {
				return mquic.DialDesktop(dctx, addr, tlsCfg.Clone(), mquic.DesktopConfig())
			},
		})
	}
	if tsIP := strings.TrimSpace(h.TailscaleIP); tsIP != "" {
		port := directTailscalePort(h)
		target := net.JoinHostPort(tsIP, strconv.Itoa(port))
		if tsListen != nil {
			cands = append(cands, directDialCandidate{
				label: "tsnet:" + target,
				dial: func(dctx context.Context) (*quic.Conn, *quic.Transport, error) {
					udpAddr, err := net.ResolveUDPAddr("udp", target)
					if err != nil {
						return nil, nil, err
					}
					pc, err := tsListen(0)
					if err != nil {
						return nil, nil, err
					}
					return mquic.DialDesktopOver(dctx, pc, udpAddr, tlsCfg.Clone(), mquic.DesktopTSConfig())
				},
			})
		} else {
			cands = append(cands, directDialCandidate{
				label: "ts:" + target,
				dial: func(dctx context.Context) (*quic.Conn, *quic.Transport, error) {
					// SF-2A-R2：若本机 possed 内置 tslink 正在运行，优先经 direct.ts.udp 桥接（无需系统 Tailscale.app），
					// 否则无缝回退至系统 OS UDP（适配已安装系统 Tailscale.app 的场景）。
					if localHome != "" {
						if pc, perr := OpenLocalTSPacketConn(dctx, localHome, target); perr == nil {
							if udpAddr, aerr := net.ResolveUDPAddr("udp4", target); aerr == nil {
								return mquic.DialDesktopOver(dctx, pc, udpAddr, tlsCfg.Clone(), mquic.DesktopTSConfig())
							}
							_ = pc.Close()
						}
					}
					return mquic.DialDesktop(dctx, target, tlsCfg.Clone(), mquic.DesktopTSConfig())
				},
			})
		}
	}
	if len(cands) == 0 {
		return nil, nil, errors.New("no direct endpoints configured")
	}
	if len(cands) == 1 {
		return cands[0].dial(ctx)
	}

	type dialRes struct {
		qc  *quic.Conn
		tr  *quic.Transport
		err error
	}
	// NH-2A-1：多路径竞速时给首选物理 LAN 地址 100ms Happy Eyeballs 优先起拨窗口；
	// 首选早败或满 100ms 后再并发起拨其余候选（Tailscale），确保同网段稳定优先走物理 LAN。
	const directLANHeadStart = 100 * time.Millisecond
	raceCtx, cancel := context.WithCancel(ctx)
	ch := make(chan dialRes, len(cands))
	primaryFail := make(chan struct{})
	startCand := func(c directDialCandidate, isPrimary bool) {
		go func() {
			qc, tr, err := c.dial(raceCtx)
			if isPrimary && err != nil {
				close(primaryFail)
			}
			ch <- dialRes{qc: qc, tr: tr, err: err}
		}()
	}
	startCand(cands[0], true)
	for _, c := range cands[1:] {
		cand := c
		go func() {
			timer := time.NewTimer(directLANHeadStart)
			defer timer.Stop()
			select {
			case <-raceCtx.Done():
				ch <- dialRes{err: raceCtx.Err()}
				return
			case <-primaryFail:
			case <-timer.C:
			}
			if raceCtx.Err() != nil {
				ch <- dialRes{err: raceCtx.Err()}
				return
			}
			qc, tr, err := cand.dial(raceCtx)
			ch <- dialRes{qc: qc, tr: tr, err: err}
		}()
	}

	var firstErr error
	for i := range len(cands) {
		res := <-ch
		if res.err == nil {
			cancel()
			rem := len(cands) - 1 - i
			if rem > 0 {
				go func(left int) {
					for range left {
						loser := <-ch
						if loser.err == nil {
							loser.qc.CloseWithError(0, "superseded")
							if loser.tr != nil {
								loser.tr.Close()
								if loser.tr.Conn != nil {
									loser.tr.Conn.Close()
								}
							}
						}
					}
				}(rem)
			}
			return res.qc, res.tr, nil
		}
		if firstErr == nil {
			firstErr = res.err
		}
	}
	cancel()
	if firstErr != nil {
		return nil, nil, firstErr
	}
	return nil, nil, ctx.Err()
}

func serveDirectBridge(ctx context.Context, ln net.Listener, qc *quic.Conn, tr *quic.Transport, done chan struct{}) {
	defer close(done)
	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
		case <-qc.Context().Done():
		case <-stopWatch:
			return
		}
		_ = ln.Close()
		qc.CloseWithError(0, "")
	}()

	var wg sync.WaitGroup
	for {
		uconn, err := ln.Accept()
		if err != nil {
			break
		}
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			bridgeDirectConn(ctx, c, qc)
		}(uconn)
	}
	close(stopWatch)
	_ = ln.Close()
	qc.CloseWithError(0, "")
	if tr != nil {
		_ = tr.Close()
		if tr.Conn != nil {
			_ = tr.Conn.Close()
		}
	}
	wg.Wait()
}

func bridgeDirectConn(ctx context.Context, uconn net.Conn, qc *quic.Conn) {
	defer uconn.Close()
	st, err := qc.OpenStreamSync(ctx)
	if err != nil {
		return
	}
	defer func() {
		st.CancelRead(0)
		_ = st.Close()
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(st, uconn)
		_ = st.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(uconn, st)
		if uc, ok := uconn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
		// 给本地客户端充分窗口读完内核缓冲响应并正常关连接，同时防止遗漏关闭的本地调用方永久占用协程。
		_ = uconn.SetReadDeadline(time.Now().Add(5 * time.Second))
	}()
	wg.Wait()
}
