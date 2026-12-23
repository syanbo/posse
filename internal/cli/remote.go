package cli

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"posse/internal/client"
	"posse/internal/remote"
	"posse/internal/rpc"
)

func cmdRemoteAdd(e *env, args []string) error {
	fs := flag.NewFlagSet("remote add", flag.ContinueOnError)
	user := fs.String("user", "", "")
	port := fs.Int("port", 0, "")
	home := fs.String("home", "", "")
	executable := fs.String("executable", "", "")
	id := fs.String("id", "", "")
	transport := fs.String("transport", "", "transport mode: ssh or direct")
	fingerprint := fs.String("fingerprint", "", "remote Mac Ed25519 SHA-256 fingerprint for direct QUIC")
	directAddr := fs.String("direct-addr", "", "direct QUIC UDP address (host:port)")
	tailscaleIP := fs.String("tailscale-ip", "", "direct QUIC Tailscale IP")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	var h remote.Host
	if *id != "" {
		// 更新已有主机时先读原记录，避免清空 Direct / WoL / 头像等未通过本次旗标传入的字段
		if prev, ferr := remote.Find(e.home, *id); ferr == nil {
			h = prev
		} else {
			h.ID = *id
		}
	}
	if set["transport"] {
		h.Transport = strings.ToLower(strings.TrimSpace(*transport))
	}
	if set["fingerprint"] {
		h.PeerFingerprint = strings.ToLower(strings.TrimSpace(*fingerprint))
	}
	if set["direct-addr"] {
		h.DirectAddr = strings.TrimSpace(*directAddr)
	}
	if set["tailscale-ip"] {
		h.TailscaleIP = strings.TrimSpace(*tailscaleIP)
	}
	if set["user"] {
		h.User = *user
	}
	if set["port"] {
		h.Port = *port
	}
	if set["home"] {
		h.Home = *home
	}
	if set["executable"] {
		h.Executable = *executable
	}

	isDirect := h.EffectiveTransport() == remote.TransportDirect
	if isDirect {
		if len(pos) < 1 || len(pos) > 2 {
			return errors.New("usage: posse remote add <name> [<target>] [--transport ssh|direct] [--fingerprint HEX] [--direct-addr HOST:PORT] [--tailscale-ip IP] [--user U] [--port N] [--home DIR] [--executable PATH] [--id ID]")
		}
		h.Name = pos[0]
		if len(pos) == 2 {
			h.Target = pos[1]
		}
	} else {
		if len(pos) != 2 {
			return errors.New("usage: posse remote add <name> [<target>] [--transport ssh|direct] [--fingerprint HEX] [--direct-addr HOST:PORT] [--tailscale-ip IP] [--user U] [--port N] [--home DIR] [--executable PATH] [--id ID]")
		}
		h.Name, h.Target = pos[0], pos[1]
	}

	h, err = remote.Put(e.home, h)
	if err != nil {
		return err
	}
	return e.emit(h, func() {
		fmt.Fprintf(e.out, "%s\t%s\t%s\n", h.ID, h.Name, cmp.Or(h.Target, h.DirectAddr, h.TailscaleIP))
	})
}

func cmdRemoteList(e *env, args []string) error {
	if len(args) != 0 {
		return errors.New("usage: posse remote list")
	}
	hosts, err := remote.Load(e.home)
	if err != nil {
		return err
	}
	if hosts == nil {
		hosts = []remote.Host{}
	}
	return e.emit(hosts, func() {
		for _, h := range hosts {
			fmt.Fprintf(e.out, "%s\t%s\t%s\n", h.ID, h.Name, cmp.Or(h.Target, h.DirectAddr, h.TailscaleIP))
		}
	})
}

func cmdRemoteRemove(e *env, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: posse remote rm <host>")
	}
	h, err := remote.Find(e.home, args[0])
	if err != nil {
		return err
	}
	if err := remote.Remove(e.home, h.ID); err != nil {
		return err
	}
	return e.emit(map[string]string{"removed": h.ID}, func() { fmt.Fprintln(e.out, h.ID) })
}

func cmdRemoteCheck(e *env, args []string) error {
	fs := flag.NewFlagSet("remote check", flag.ContinueOnError)
	start := fs.Bool("start", false, "")
	install := fs.Bool("install", false, "")
	file := fs.String("file", "", "")
	batch := fs.Bool("batch", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: posse remote check <host> [--start] [--install] [--file TAR] [--batch]")
	}
	h, err := remote.Find(e.home, pos[0])
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	opts := remote.Options{
		Start:         *start || *install,
		AutoInstall:   *install,
		LocalHome:     e.home,
		ServerArchive: *file,
		Required:      []string{"rpc.v1"},
	}
	if !*batch {
		opts.Prompt = remoteTerminalPrompt
	}
	s, err := remote.Connect(ctx, h, opts)
	if err != nil {
		return err
	}
	defer s.Close()
	// 连通时顺带刷新 WoL 网卡缓存（尽力而为，不支持或失败不影响 check 结果）
	if rc, release, cerr := openConcurrentRemoteClient(ctx, s); cerr == nil {
		wctx, wcancel := context.WithTimeout(ctx, 5*time.Second)
		updatedHost, wolErr := remote.RefreshHostWoLInfo(wctx, e.home, h.ID, rc)
		wcancel()
		release()
		if wolErr == nil {
			h = updatedHost
		}
	}
	return e.emit(s.Info, func() {
		edition := s.Info.Edition
		if edition == "" {
			edition = "full"
		}
		fmt.Fprintf(e.out, "Connected to %s\nhome: %s\ndaemon: %s (%s, %s)\ninstance: %s\ncapabilities: %v\n", h.Name, s.Info.Home, s.Info.Version, s.Info.Build, edition, s.Info.InstanceID, s.Info.Capabilities)
		if h.WoLMAC != "" {
			fmt.Fprintf(e.out, "wol: %s (%s)\n", h.WoLMAC, h.WoLSubnet)
		}
	})
}

// openConcurrentRemoteClient 以并发模式获取远端桌面身份（不踢掉现有控制者），供一次性 CLI 远端调用使用。
func openConcurrentRemoteClient(ctx context.Context, s *remote.Session) (*client.Client, func(), error) {
	if !slices.Contains(s.Info.Features, "desktop.concurrent.v1") {
		return nil, nil, rpc.Errorf(rpc.CodeConflict, "remote host does not support concurrent desktop sessions (desktop.concurrent.v1)")
	}
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	cid := "cli_" + hex.EncodeToString(buf[:])
	base := &client.Client{Socket: s.Socket, Remote: true}
	var st rpc.DesktopState
	if err := base.Call(ctx, "desktop.take", rpc.DesktopRequest{
		InstanceID: s.Info.InstanceID,
		ClientID:   cid,
		Label:      "posse-cli",
		Concurrent: true,
	}, &st); err != nil {
		return nil, nil, err
	}
	id := st.Identity(cid)
	release := func() {
		rctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = base.Call(rctx, "desktop.release", id, nil)
	}
	return base.WithDesktop(id), release, nil
}

// cmdRemoteWake 使用本机定向子网广播或在线中继主机向目标主机发送 Wake-on-LAN 魔术包。
func cmdRemoteWake(e *env, args []string) error {
	fs := flag.NewFlagSet("remote wake", flag.ContinueOnError)
	relaySel := fs.String("relay", "", "optional online relay host ID or name for cross-subnet wake")
	batch := fs.Bool("batch", false, "do not prompt for SSH passphrases when connecting to relay")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: posse remote wake <host> [--relay HOST] [--batch]")
	}
	h, err := remote.Find(e.home, pos[0])
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	var relay remote.WoLCaller
	relayRef := cmp.Or(strings.TrimSpace(*relaySel), strings.TrimSpace(h.WoLRelayHost))
	if relayRef != "" {
		rh, rerr := remote.Find(e.home, relayRef)
		if rerr != nil {
			return fmt.Errorf("relay host %q: %w", relayRef, rerr)
		}
		opts := remote.Options{LocalHome: e.home, Required: []string{"rpc.v1"}}
		if !*batch {
			opts.Prompt = remoteTerminalPrompt
		}
		rs, cerr := remote.Connect(ctx, rh, opts)
		if cerr != nil {
			return fmt.Errorf("connect relay host %q: %w", rh.Name, cerr)
		}
		defer rs.Close()
		rc, release, rerr := openConcurrentRemoteClient(ctx, rs)
		if rerr != nil {
			return fmt.Errorf("acquire desktop lease on relay %q: %w", rh.Name, rerr)
		}
		defer release()
		relay = rc
	}

	res, err := remote.WakeHost(ctx, h, relay)
	if err != nil {
		return err
	}
	return e.emit(res, func() {
		fmt.Fprintf(e.out, "sent Wake-on-LAN packet to %s via %s", h.Name, res.Via)
		if res.Broadcast != "" {
			fmt.Fprintf(e.out, " (%s on %s)", res.Broadcast, res.Interface)
		}
		fmt.Fprintln(e.out)
	})
}

func cmdRemoteInstall(e *env, args []string) error {
	fs := flag.NewFlagSet("remote install", flag.ContinueOnError)
	file := fs.String("file", "", "")
	start := fs.Bool("start", true, "")
	launchd := fs.Bool("launchd", false, "")
	systemd := fs.Bool("systemd", false, "")
	batch := fs.Bool("batch", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || (*launchd && *systemd) {
		return errors.New("usage: posse remote install <host> [--file TAR] [--start] [--launchd | --systemd] [--batch]")
	}
	h, err := remote.Find(e.home, pos[0])
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	opts := remote.Options{
		Start:          *start,
		InstallLaunchd: *launchd,
		InstallSystemd: *systemd,
		LocalHome:      e.home,
		ServerArchive:  *file,
	}
	if !*batch {
		opts.Prompt = remoteTerminalPrompt
	}
	res, err := remote.Install(ctx, h, opts)
	if err != nil {
		return err
	}
	return e.emit(res, func() {
		state := "installed"
		switch {
		case res.HandedOff:
			state = "installed and handed off (terminals preserved)"
		case res.Started:
			state = "installed and started"
		}
		fmt.Fprintf(e.out, "%s on %s (%s/%s)\nversion: %s (%s)\nexecutable: %s\n", state, h.Name, res.OS, res.Arch, res.Version, res.Tag, res.Executable)
		if res.Launchd != nil {
			lstate := "loaded"
			if !res.Launchd.Loaded {
				lstate = "installed (will load on GUI login)"
			}
			fmt.Fprintf(e.out, "launchd: %s (%s)\n", lstate, res.Launchd.Plist)
			if res.Launchd.Note != "" {
				fmt.Fprintf(e.out, "note: %s\n", res.Launchd.Note)
			}
		}
		if res.Systemd != nil {
			sstate := "enabled and active"
			if !res.Systemd.Enabled {
				sstate = "installed (not yet enabled)"
			} else if !res.Systemd.Active {
				sstate = "enabled (inactive)"
			}
			fmt.Fprintf(e.out, "systemd: %s (%s)\n", sstate, res.Systemd.ServicePath)
			if res.Systemd.Note != "" {
				fmt.Fprintf(e.out, "note: %s\n", res.Systemd.Note)
			}
		}
	})
}

func cmdRemoteAskpass(e *env, args []string) error {
	if len(args) != 1 {
		return errors.New("SSH authentication prompt required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	answer, err := remote.AnswerPrompt(ctx, args[0])
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(e.out, answer)
	return err
}
