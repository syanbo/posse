package cli

import (
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"posse/internal/daemon"
	"posse/internal/remote"
)

func cmdDirectStatus(e *env, args []string) error {
	fs := flag.NewFlagSet("direct status", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("usage: posse direct status")
	}
	var info daemon.DirectIdentityInfo
	return e.do("direct.identity", nil, &info, func() {
		fmt.Fprintf(e.out, "fingerprint:\t%s\n", info.Fingerprint)
		fmt.Fprintf(e.out, "listening:\t%v (enabled=%v, advertising=%v)\n", info.Listening, info.ListenEnabled, info.Advertising)
		if info.Port > 0 {
			fmt.Fprintf(e.out, "port:\t%d\n", info.Port)
		}
		if info.TSHost != "" {
			fmt.Fprintf(e.out, "tailscale:\t%s:%d\n", info.TSHost, info.Port)
		}
		if len(info.Hosts) > 0 {
			fmt.Fprintf(e.out, "hosts:\t%s\n", strings.Join(info.Hosts, ", "))
		}
		fmt.Fprintf(e.out, "peers:\t%d\n", info.Peers)
	})
}

func cmdDirectListen(e *env, args []string) error {
	fs := flag.NewFlagSet("direct listen", flag.ContinueOnError)
	off := fs.Bool("off", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("usage: posse direct listen [--off]")
	}
	var info daemon.DirectIdentityInfo
	return e.do("direct.listen.set", map[string]any{"enabled": !*off}, &info, func() {
		fmt.Fprintf(e.out, "listening:\t%v\tport=%d\tfingerprint=%s\n", info.Listening, info.Port, info.Fingerprint)
	})
}

func cmdDirectAdvertise(e *env, args []string) error {
	fs := flag.NewFlagSet("direct advertise", flag.ContinueOnError)
	off := fs.Bool("off", false, "")
	ttl := fs.Int("ttl", 120, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("usage: posse direct advertise [--off] [--ttl SEC]")
	}
	var res map[string]any
	return e.do("direct.mdns.advertise", map[string]any{"enabled": !*off, "ttlSec": *ttl}, &res, func() {
		if *off {
			fmt.Fprintln(e.out, "mDNS advertisement stopped")
			return
		}
		fmt.Fprintf(e.out, "advertising:\tanonId=%v\tport=%v\tttl=%vs\n", res["anonId"], res["port"], res["ttlSec"])
	})
}

func cmdDirectBrowse(e *env, args []string) error {
	fs := flag.NewFlagSet("direct browse", flag.ContinueOnError)
	timeoutMs := fs.Int("timeout", 1500, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("usage: posse direct browse [--timeout MS]")
	}
	var res struct {
		Services []remote.MDNSService `json:"services"`
	}
	return e.do("direct.mdns.browse", map[string]any{"timeoutMs": *timeoutMs}, &res, func() {
		for _, svc := range res.Services {
			addr := svc.Host
			if len(svc.Addrs) > 0 {
				addr = svc.Addrs[0]
			}
			fmt.Fprintf(e.out, "%s\t%s:%d\t%s\n", svc.AnonID, addr, svc.Port, svc.Instance)
		}
	})
}

func cmdDirectPeerAdd(e *env, args []string) error {
	fs := flag.NewFlagSet("direct peer-add", flag.ContinueOnError)
	label := fs.String("label", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: posse direct peer-add <fingerprint> [--label NAME]")
	}
	var peer daemon.DesktopPeer
	return e.do("direct.peer.add", map[string]any{
		"fingerprint": pos[0],
		"label":       *label,
	}, &peer, func() {
		fmt.Fprintf(e.out, "%s\t%s\n", peer.Fingerprint, peer.Label)
	})
}

func cmdDirectPeerList(e *env, args []string) error {
	fs := flag.NewFlagSet("direct peer-list", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("usage: posse direct peer-list")
	}
	var res struct {
		Peers []daemon.DesktopPeer `json:"peers"`
	}
	return e.do("direct.peer.list", nil, &res, func() {
		for _, p := range res.Peers {
			fmt.Fprintf(e.out, "%s\t%s\t%s\n", p.Fingerprint, p.Label, p.AddedAt.Format(time.RFC3339))
		}
	})
}

func cmdDirectPeerRm(e *env, args []string) error {
	fs := flag.NewFlagSet("direct peer-rm", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: posse direct peer-rm <fingerprint>")
	}
	var res map[string]any
	return e.do("direct.peer.rm", map[string]any{"fingerprint": pos[0]}, &res, func() {
		fmt.Fprintf(e.out, "removed\t%s\n", pos[0])
	})
}
