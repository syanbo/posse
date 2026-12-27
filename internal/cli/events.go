package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"posse/internal/rpc"
)

type streamEvent struct {
	Seq        uint64 `json:"seq"`
	Topic      string `json:"topic"`
	Kind       string `json:"kind"`
	ResourceID string `json:"resourceId,omitempty"`
	Rev        int64  `json:"rev,omitempty"`
	At         int64  `json:"at"`
}

func cmdEvents(e *env, args []string) error {
	fs := flag.NewFlagSet("daemon events", flag.ContinueOnError)
	topicsRaw := fs.String("topic", "", "comma-separated topics (terminal,discussion,task,permission,schedule,lark,plugin,snippets,system)")
	resource := fs.String("resource", "", "optional resource ID filter")
	since := fs.Uint64("since", 0, "replay events after this sequence number")
	limit := fs.Int("limit", 0, "stop after receiving N events (0 = stream until interrupted)")
	timeout := fs.Duration("timeout", 0, "optional stream duration limit (e.g. 30s)")
	heartbeats := fs.Bool("heartbeats", false, "include system heartbeat frames in output")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse daemon events [--topic T,...] [--resource ID] [--since SEQ] [--limit N] [--timeout D] [--heartbeats]")
	}
	if err := e.ensureDaemon(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}

	params := map[string]any{
		"topics":     splitList(*topicsRaw),
		"resourceId": strings.TrimSpace(*resource),
		"since":      *since,
		"caller":     os.Getenv("POSSE_TERMINAL_ID"),
	}
	var ack struct {
		Subscribed bool   `json:"subscribed"`
		Seq        uint64 `json:"seq"`
		Resync     bool   `json:"resync"`
	}
	conn, br, err := rpc.Open(ctx, e.socket, "events.subscribe", params, &ack)
	if err != nil {
		return err
	}
	defer conn.Close()

	// 上下文取消时关闭连接以打断阻塞读取
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	count := 0
	for {
		line, rerr := br.ReadBytes('\n')
		if len(line) > 0 {
			var ev streamEvent
			if jerr := json.Unmarshal(line, &ev); jerr == nil {
				if ev.Kind == "heartbeat" && !*heartbeats {
					if rerr != nil {
						break
					}
					continue
				}
				if e.json {
					fmt.Fprintln(e.out, strings.TrimSpace(string(line)))
				} else {
					ts := time.UnixMilli(ev.At).Local().Format("15:04:05")
					if ev.ResourceID != "" {
						fmt.Fprintf(e.out, "%s #%d [%s/%s] %s\n", ts, ev.Seq, ev.Topic, ev.Kind, ev.ResourceID)
					} else {
						fmt.Fprintf(e.out, "%s #%d [%s/%s]\n", ts, ev.Seq, ev.Topic, ev.Kind)
					}
				}
				count++
				if *limit > 0 && count >= *limit {
					return nil
				}
			}
		}
		if rerr != nil {
			if ctx.Err() != nil || rerr == io.EOF {
				return nil
			}
			return rerr
		}
	}
	return nil
}
