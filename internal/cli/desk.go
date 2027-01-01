package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"posse/internal/daemon"
	"posse/internal/desk"
)

func init() {
	commands = append(commands,
		command{"desk status", "Show redacted remote desktop status and live stream diagnostics", "[--json]", cmdDeskStatus},
		command{"desk stop", "Stop an active remote desktop viewing session (human-only)", "", cmdDeskStop},
		command{"desk helper", "Capture the main display and write encoded frames to stdout", "[--seconds N] [--codec hevc|h264] [--long-edge N] [--resolution 0|720|1080|1440|2160] [--bench] [--probe] [--mov FILE] [--exclude-app BUNDLE_ID] [--exclude-window ID] [--display ID] [--selftest] [--input-test] [--quiet]", cmdDeskHelper},
		command{"desk spawn", "Run the desktop helper as its own responsible process", "[--seconds N] [--codec hevc|h264] [--long-edge N] [--resolution 0|720|1080|1440|2160] [--bench] [--probe] [--mov FILE] [--exclude-app BUNDLE_ID] [--exclude-window ID] [--input-test]", cmdDeskSpawn},
		command{"desk cast", "Send the desktop helper to a UDP receiver", "[--addr HOST:PORT] [--seconds N] [--codec hevc|h264] [--long-edge N] [--resolution 0|720|1080|1440|2160] [--exclude-app BUNDLE_ID] [--exclude-window ID]", cmdDeskCast},
	)
}

func cmdDeskStatus(e *env, args []string) error {
	fs := flag.NewFlagSet("desk status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if !e.daemonUp() {
		return e.emit(map[string]any{"running": false, "active": false}, func() {
			fmt.Fprintln(e.out, "Daemon: stopped")
		})
	}
	var info daemon.DeskStatusInfo
	return e.do("desk.status", nil, &info, func() {
		fmt.Fprintf(e.out, "Supported: %v\n", info.Supported)
		fmt.Fprintf(e.out, "Active: %v\n", info.Active)
		if info.Viewer != "" {
			fmt.Fprintf(e.out, "Viewer: %s\n", info.Viewer)
		}
		fmt.Fprintf(e.out, "Locked: %v\n", info.Locked)
		if len(info.Missing) > 0 {
			fmt.Fprintf(e.out, "Missing: %s\n", strings.Join(info.Missing, ", "))
		}
		if info.Route != "" {
			fmt.Fprintf(e.out, "Route: %s\n", info.Route)
		}
		if st := info.Stats; st != nil {
			fmt.Fprintf(e.out, "Codec: %s\n", st.Codec)
			fmt.Fprintf(e.out, "Size: %dx%d (full %dx%d, scale 1/%d)\n", st.Width, st.Height, st.FullWidth, st.FullHeight, max(st.Scale, 1))
			fmt.Fprintf(e.out, "FPS: %d (pinned %d)\n", st.FPS, st.PinnedFPS)
			fmt.Fprintf(e.out, "Bitrate: %.2f Mbps\n", float64(st.Bitrate)/1_000_000)
			fmt.Fprintf(e.out, "RTT: %d ms\n", st.RTTMs)
			fmt.Fprintf(e.out, "Loss: %.2f%%\n", st.LossRate*100)
			if st.CongestionLevel > 0 {
				fmt.Fprintf(e.out, "Congestion: %s\n", st.CongestionLevel.String())
			}
			fmt.Fprintf(e.out, "Recovery: resent=%d refused=%d ltr_refresh=%d keyframes=%d drops=%d\n", st.Resent, st.ResendRefused, st.Refreshes, st.Keyframes, st.QueueDrops)
		}
	})
}

func cmdDeskStop(e *env, args []string) error {
	fs := flag.NewFlagSet("desk stop", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse desk stop")
	}
	var out struct {
		Stopped bool `json:"stopped"`
	}
	return e.do("desk.stop", nil, &out, func() {
		fmt.Fprintln(e.out, "remote desktop session stopped")
	})
}

// deskOpts 是 desk helper、spawn、cast 共用的参数。
type deskOpts struct {
	seconds        int
	codec          string
	bench          bool
	probe          bool
	mov            string
	selfTest       bool
	inputTest      bool
	quiet          bool
	addr           string
	resolution     int
	longEdge       int
	exclude        []string
	excludeWindows []uint32
	display        uint
	home           string
	autoVirtual    bool
	virtualWidth   int
	virtualHeight  int
	virtualHiDPI   bool
	hideCursor     bool
	captureAudio   bool
}

func deskFlags(args []string) (deskOpts, error) {
	var o deskOpts
	fs := flag.NewFlagSet("desk", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.IntVar(&o.seconds, "seconds", 0, "")
	fs.StringVar(&o.codec, "codec", "hevc", "")
	fs.BoolVar(&o.bench, "bench", false, "")
	fs.BoolVar(&o.probe, "probe", false, "")
	fs.StringVar(&o.mov, "mov", "", "")
	fs.BoolVar(&o.selfTest, "selftest", false, "")
	fs.BoolVar(&o.inputTest, "input-test", false, "")
	fs.BoolVar(&o.quiet, "quiet", false, "")
	fs.StringVar(&o.addr, "addr", "127.0.0.1:47991", "")
	fs.IntVar(&o.longEdge, "long-edge", 0, "")
	fs.IntVar(&o.resolution, "resolution", 0, "")
	fs.UintVar(&o.display, "display", 0, "")
	fs.StringVar(&o.home, "home", "", "")
	fs.BoolVar(&o.autoVirtual, "auto-virtual", false, "")
	fs.IntVar(&o.virtualWidth, "virtual-width", 0, "")
	fs.IntVar(&o.virtualHeight, "virtual-height", 0, "")
	fs.BoolVar(&o.virtualHiDPI, "virtual-hidpi", true, "")
	fs.BoolVar(&o.hideCursor, "hide-cursor", false, "")
	fs.BoolVar(&o.captureAudio, "audio", false, "")
	var ex multiFlag
	fs.Var(&ex, "exclude-app", "")
	var exWin multiFlag
	fs.Var(&exWin, "exclude-window", "")
	if _, err := parse(fs, args); err != nil {
		return o, err
	}
	if o.codec != "hevc" && o.codec != "h264" {
		return o, fmt.Errorf("--codec is hevc or h264")
	}
	if o.longEdge < 0 {
		return o, fmt.Errorf("--long-edge must be positive")
	}
	for _, id := range ex {
		if id == "" {
			return o, fmt.Errorf("--exclude-app needs a bundle id")
		}
	}
	for _, raw := range exWin {
		v, err := strconv.ParseUint(raw, 10, 32)
		if err != nil || v == 0 {
			return o, fmt.Errorf("--exclude-window needs a positive window id")
		}
		o.excludeWindows = append(o.excludeWindows, uint32(v))
	}
	o.exclude = ex
	o.excludeWindows = desk.NormalizeWindowIDs(o.excludeWindows)
	return o, nil
}

// helperArgs 是交给子进程 desk helper 的参数。
func (o deskOpts) helperArgs() []string {
	var args []string
	if o.codec != "hevc" {
		args = append(args, "--codec", o.codec)
	}
	if o.bench {
		args = append(args, "--bench")
	}
	if o.probe {
		args = append(args, "--probe")
	}
	if o.mov != "" {
		args = append(args, "--mov", o.mov)
	}
	if o.inputTest {
		args = append(args, "--input-test")
	}
	if o.quiet {
		args = append(args, "--quiet")
	}
	if o.longEdge > 0 {
		args = append(args, "--long-edge", strconv.Itoa(o.longEdge))
	}
	if r := desk.PinnedResolution(int64(o.resolution)); r != 0 {
		args = append(args, "--resolution", strconv.Itoa(int(r)))
	}
	for _, id := range o.exclude {
		args = append(args, "--exclude-app", id)
	}
	for _, id := range o.excludeWindows {
		args = append(args, "--exclude-window", strconv.FormatUint(uint64(id), 10))
	}
	if o.display > 0 {
		args = append(args, "--display", strconv.FormatUint(uint64(o.display), 10))
	}
	if o.home != "" {
		args = append(args, "--home", o.home)
	}
	if o.autoVirtual {
		args = append(args, "--auto-virtual")
	}
	if o.virtualWidth > 0 && o.virtualHeight > 0 {
		args = append(args, "--virtual-width", strconv.Itoa(o.virtualWidth), "--virtual-height", strconv.Itoa(o.virtualHeight))
		if !o.virtualHiDPI {
			args = append(args, "--virtual-hidpi=false")
		}
	}
	if o.hideCursor {
		args = append(args, "--hide-cursor")
	}
	if o.captureAudio {
		args = append(args, "--audio")
	}
	return args
}

func cmdDeskHelper(_ *env, args []string) error {
	o, err := deskFlags(args)
	if err != nil {
		return err
	}
	return desk.Run(desk.Options{Seconds: o.seconds, Codec: o.codec, Bench: o.bench, Probe: o.probe, Mov: o.mov, SelfTest: o.selfTest, InputTest: o.inputTest, Quiet: o.quiet, LongEdge: o.longEdge, Resolution: desk.PinnedResolution(int64(o.resolution)), Exclude: o.exclude, ExcludeWindows: o.excludeWindows, Display: uint32(o.display), Home: o.home, AutoVirtual: o.autoVirtual, VirtualWidth: o.virtualWidth, VirtualHeight: o.virtualHeight, VirtualHiDPI: o.virtualHiDPI, HideCursor: o.hideCursor, CaptureAudio: o.captureAudio})
}

func cmdDeskSpawn(_ *env, args []string) error {
	o, err := deskFlags(args)
	if err != nil {
		return err
	}
	return runSpawn(o)
}

func cmdDeskCast(_ *env, args []string) error {
	o, err := deskFlags(args)
	if err != nil {
		return err
	}
	proc, err := desk.Spawn(o.helperArgs())
	if err != nil {
		return err
	}
	defer proc.Control.Close()
	defer proc.Frames.Close()
	done := make(chan error, 1)
	go func() {
		done <- desk.Cast(proc.Frames, proc.Control, o.addr, desk.PinnedResolution(int64(o.resolution)))
	}()
	if o.seconds > 0 {
		time.AfterFunc(time.Duration(o.seconds)*time.Second, func() { proc.Control.Close() })
	}
	err = <-done
	proc.Control.Close()
	waitErr := proc.Wait()
	if err != nil && err != io.EOF {
		return err
	}
	return waitErr
}

func runSpawn(o deskOpts) error {
	proc, err := desk.Spawn(o.helperArgs())
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "desk: spawned helper pid %d\n", proc.Pid)
	frames := make(chan error, 1)
	go func() { frames <- countFrames(proc.Frames) }()
	if o.bench || o.probe || o.inputTest {
		err = proc.Wait()
		proc.Control.Close()
		<-frames
		return err
	}
	if o.seconds > 0 {
		time.Sleep(time.Duration(o.seconds) * time.Second)
	} else {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
		<-ch
		signal.Stop(ch)
	}
	proc.Control.Close()
	waitErr := proc.Wait()
	frameErr := <-frames
	if waitErr != nil {
		return waitErr
	}
	return frameErr
}

func countFrames(r io.Reader) error {
	var n, key, beats int
	for {
		f, err := desk.ReadFrame(r)
		if err == io.EOF {
			fmt.Fprintf(os.Stderr, "desk: %d frames, %d keyframes, %d heartbeats\n", n, key, beats)
			return nil
		}
		if err != nil {
			return err
		}
		switch f.Kind {
		case desk.KindVideo:
			n++
			if f.Keyframe {
				key++
			}
		case desk.KindHeartbeat:
			beats++
		case desk.KindStatus:
			if len(f.Payload) > 0 {
				fmt.Fprintf(os.Stderr, "desk: status %d\n", f.Payload[0])
			}
		}
	}
}
