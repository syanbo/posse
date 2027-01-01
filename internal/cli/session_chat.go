package cli

import (
	"flag"
	"fmt"
	"path/filepath"
	"strings"

	"posse/internal/agent"
	"posse/internal/rpc"
)

func cmdSessionPermission(e *env, args []string) error {
	fs := flag.NewFlagSet("session permission", flag.ContinueOnError)
	mode := fs.String("mode", "", "target permission mode: ask or skip")
	detach := fs.Bool("detach", false, "detach a read-only/managed terminal and restart it as writable (requires --mode ask)")
	cols := fs.Int("cols", 0, "optional terminal columns on restart")
	rows := fs.Int("rows", 0, "optional terminal rows on restart")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "session permission"); err != nil {
		return err
	}
	want := strings.ToLower(strings.TrimSpace(*mode))
	if want == "" && *detach {
		want = agent.PermissionAsk
	}
	if want != agent.PermissionAsk && want != agent.PermissionSkip {
		return fmt.Errorf("--mode must be ask or skip")
	}
	if *detach && want != agent.PermissionAsk {
		return fmt.Errorf("--detach requires --mode ask")
	}
	var out rpc.SessionChatPermissionResult
	return e.do("session.chat.permission", map[string]any{
		"terminal":   pos[0],
		"permission": want,
		"detach":     *detach,
		"cols":       *cols,
		"rows":       *rows,
		"caller":     caller(),
	}, &out, func() {
		switch {
		case out.Detached:
			fmt.Fprintf(e.out, "detached %s to writable (%s, restarted=%v)\n", out.Terminal, out.Permission, out.Restarted)
		case out.Restarted:
			fmt.Fprintf(e.out, "updated %s permission to %s (restarted)\n", out.Terminal, out.Permission)
		default:
			fmt.Fprintf(e.out, "%s permission is already %s\n", out.Terminal, out.Permission)
		}
	})
}

func cmdSessionContext(e *env, args []string) error {
	fs := flag.NewFlagSet("session context", flag.ContinueOnError)
	disc := fs.String("discussion", "", "discussion key (fallback when bot worker is idle)")
	member := fs.String("member", "", "discussion member ID or name")
	refresh := fs.Bool("refresh", false, "force refresh context usage")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	termID := termArg(pos)
	discKey := strings.TrimSpace(*disc)
	if termID == "" && discKey == "" {
		return fmt.Errorf("usage: posse session context [<terminal>] [--discussion D --member M] [--refresh]")
	}
	params := map[string]any{
		"refresh": *refresh,
	}
	if termID != "" {
		params["terminal"] = termID
	}
	if discKey != "" {
		params["discussion"] = discKey
	}
	if m := strings.TrimSpace(*member); m != "" {
		params["member"] = m
	}
	var out rpc.SessionChatContextResult
	return e.do("session.chat.context", params, &out, func() {
		if !out.Known {
			if out.Error != "" {
				fmt.Fprintf(e.out, "context unavailable: %s\n", out.Error)
				return
			}
			fmt.Fprintln(e.out, "context usage unknown")
			return
		}
		pct := ""
		if out.Percent != nil {
			pct = fmt.Sprintf(" (%d%%)", *out.Percent)
		}
		fmt.Fprintf(e.out, "terminal: %s  agent=%s  model=%s\n", dash(out.Terminal), dash(out.Agent), dash(out.Model))
		fmt.Fprintf(e.out, "context:  %d / %d tokens%s\n", out.TotalTokens, out.MaxTokens, pct)
		if out.AutoCompactEnabled {
			fmt.Fprintf(e.out, "compact:  threshold=%d  remaining=%d\n", out.AutoCompactThreshold, out.AutoCompactRemaining)
		}
		if len(out.Categories) > 0 {
			tw := e.table()
			fmt.Fprintln(tw, "CATEGORY\tKIND\tTOKENS\tPERCENT")
			for _, cat := range out.Categories {
				p := "-"
				if cat.Percent != nil {
					p = fmt.Sprintf("%.1f%%", *cat.Percent)
				}
				name := cat.Name
				if name == "" {
					name = cat.ID
				}
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", name, cat.Kind, cat.Tokens, p)
			}
			_ = tw.Flush()
		}
	})
}

func cmdSessionPage(e *env, args []string) error {
	fs := flag.NewFlagSet("session page", flag.ContinueOnError)
	before := fs.Int64("before", 0, "load messages before this byte offset")
	since := fs.Int64("since", 0, "load incremental messages since this byte offset")
	limit := fs.Int("limit", 0, "maximum raw message count")
	units := fs.Int("units", 0, "visible unit budget")
	maxRaw := fs.Int("max-raw", 0, "upper bound on raw records scanned")
	alignTurn := fs.Bool("align-turn", false, "align page start to a turn boundary")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "session page"); err != nil {
		return err
	}
	var out rpc.SessionChatPageResult
	return e.do("session.chat.page", rpc.SessionChatPageParams{
		Terminal:  pos[0],
		Before:    *before,
		Since:     *since,
		Limit:     *limit,
		Units:     *units,
		MaxRaw:    *maxRaw,
		AlignTurn: *alignTurn,
	}, &out, func() {
		if out.Unavailable != nil {
			fmt.Fprintf(e.out, "unavailable [%s]: %s\n", out.Unavailable.Code, out.Unavailable.Message)
			return
		}
		fmt.Fprintf(e.out, "terminal: %s  agent=%s  session=%s  messages=%d  hasMore=%v  range=%d..%d\n",
			out.Terminal, dash(out.Agent), dash(out.SessionID), len(out.Messages), out.HasMore, out.BeforeOffset, out.EndOffset)
		for _, msg := range out.Messages {
			var text string
			for _, blk := range msg.Blocks {
				if t := strings.TrimSpace(blk.Text); t != "" {
					text = t
					break
				}
			}
			if text == "" && len(msg.Blocks) > 0 {
				if msg.Blocks[0].Name != "" {
					text = fmt.Sprintf("[%s:%s]", msg.Blocks[0].Type, msg.Blocks[0].Name)
				} else {
					text = fmt.Sprintf("[%d block(s)]", len(msg.Blocks))
				}
			}
			firstLine, _, _ := strings.Cut(text, "\n")
			if len([]rune(firstLine)) > 120 {
				firstLine = string([]rune(firstLine)[:120]) + "…"
			}
			fmt.Fprintf(e.out, "  [%s] %s: %s\n", dash(msg.ID), msg.Role, firstLine)
		}
	})
}

func cmdSessionPending(e *env, args []string) error {
	fs := flag.NewFlagSet("session pending", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "session pending"); err != nil {
		return err
	}
	var out rpc.SessionChatPendingResult
	return e.do("session.chat.pending", rpc.SessionChatPendingParams{
		Terminal: pos[0],
		Text:     strings.Join(pos[1:], " "),
	}, &out, func() {
		fmt.Fprintf(e.out, "pending=%v\n", out.Pending)
	})
}

func cmdSessionSend(e *env, args []string) error {
	fs := flag.NewFlagSet("session send", flag.ContinueOnError)
	text := fs.String("text", "", "message text to send")
	var keys multiFlag
	fs.Var(&keys, "key", "control key to send (repeatable)")
	enter := fs.Bool("enter", false, "press Enter after text")
	stopFirst := fs.Bool("stop-first", false, "send Esc and wait until agent leaves working state before sending")
	expectedSID := fs.String("expected-session", "", "reject if terminal native session ID differs")
	reqID := fs.String("request-id", "", "optional idempotency request ID")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "session send"); err != nil {
		return err
	}
	body := *text
	if body == "" && len(pos) > 1 {
		body = strings.Join(pos[1:], " ")
	}
	if body == "" && len(keys) == 0 && !*enter {
		return fmt.Errorf("specify --text, positional text, --key, or --enter")
	}
	params := map[string]any{
		"terminal":          pos[0],
		"text":              body,
		"keys":              []string(keys),
		"enter":             *enter,
		"stopFirst":         *stopFirst,
		"expectedSessionId": strings.TrimSpace(*expectedSID),
		"requestId":         strings.TrimSpace(*reqID),
		"caller":            caller(),
	}
	var out rpc.SessionChatSendResult
	return e.do("session.chat.send", params, &out, func() {
		if out.Deduplicated {
			fmt.Fprintf(e.out, "already sent to %s (deduplicated)\n", out.Terminal)
			return
		}
		fmt.Fprintf(e.out, "sent to %s (sent=%v)\n", out.Terminal, out.Sent)
	})
}

func printSessionChatQueue(e *env, res rpc.SessionChatQueueResult) {
	status := "active"
	if res.Queue.Paused {
		status = "paused"
		if res.Queue.PauseReason != "" {
			status += " (" + res.Queue.PauseReason + ")"
		}
	}
	fmt.Fprintf(e.out, "terminal %s queue: %s, %d item(s)\n", res.Terminal, status, len(res.Queue.Items))
	for _, item := range res.Queue.Items {
		preview := strings.TrimSpace(item.Text)
		if preview == "" {
			preview = strings.TrimSpace(item.Caption)
		}
		firstLine, _, _ := strings.Cut(preview, "\n")
		fmt.Fprintf(e.out, "  %s  %s\n", item.ID, firstLine)
	}
}

func cmdSessionQueueEnqueue(e *env, args []string) error {
	fs := flag.NewFlagSet("session queue enqueue", flag.ContinueOnError)
	text := fs.String("text", "", "queued message text")
	caption := fs.String("caption", "", "optional display caption")
	var attach multiFlag
	fs.Var(&attach, "attach", "attachment file path (repeatable)")
	expectedSID := fs.String("expected-session", "", "reject if terminal native session ID differs")
	reqID := fs.String("request-id", "", "optional idempotency request ID")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "session queue enqueue"); err != nil {
		return err
	}
	body := *text
	if body == "" && len(pos) > 1 {
		body = strings.Join(pos[1:], " ")
	}
	if strings.TrimSpace(body) == "" && len(attach) == 0 {
		return fmt.Errorf("specify message text or --attach")
	}
	atts := make([]rpc.SessionChatQueueAttachment, 0, len(attach))
	for _, a := range attach {
		abs, aerr := filepath.Abs(a)
		if aerr != nil {
			return aerr
		}
		atts = append(atts, rpc.SessionChatQueueAttachment{
			Path: abs,
			Name: filepath.Base(abs),
		})
	}
	var out rpc.SessionChatQueueResult
	return e.do("session.chat.queue.enqueue", map[string]any{
		"terminal":          pos[0],
		"text":              body,
		"caption":           strings.TrimSpace(*caption),
		"attachments":       atts,
		"expectedSessionId": strings.TrimSpace(*expectedSID),
		"requestId":         strings.TrimSpace(*reqID),
		"caller":            caller(),
	}, &out, func() {
		printSessionChatQueue(e, out)
	})
}

func cmdSessionQueueRemove(e *env, args []string) error {
	fs := flag.NewFlagSet("session queue remove", flag.ContinueOnError)
	attIdx := fs.Int("attachment-index", -1, "remove only one attachment by 0-based index")
	expectedSID := fs.String("expected-session", "", "reject if terminal native session ID differs")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "session queue remove"); err != nil {
		return err
	}
	params := map[string]any{
		"terminal":          pos[0],
		"itemId":            pos[1],
		"expectedSessionId": strings.TrimSpace(*expectedSID),
		"caller":            caller(),
	}
	if *attIdx >= 0 {
		params["attachmentIndex"] = *attIdx
	}
	var out rpc.SessionChatQueueResult
	return e.do("session.chat.queue.remove", params, &out, func() {
		printSessionChatQueue(e, out)
	})
}

func cmdSessionQueueSendNow(e *env, args []string) error {
	fs := flag.NewFlagSet("session queue send-now", flag.ContinueOnError)
	expectedSID := fs.String("expected-session", "", "reject if terminal native session ID differs")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "session queue send-now"); err != nil {
		return err
	}
	var out rpc.SessionChatQueueResult
	return e.do("session.chat.queue.sendNow", map[string]any{
		"terminal":          pos[0],
		"itemId":            pos[1],
		"expectedSessionId": strings.TrimSpace(*expectedSID),
		"caller":            caller(),
	}, &out, func() {
		printSessionChatQueue(e, out)
	})
}

func cmdSessionQueueResume(e *env, args []string) error {
	fs := flag.NewFlagSet("session queue resume", flag.ContinueOnError)
	expectedSID := fs.String("expected-session", "", "reject if terminal native session ID differs")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "session queue resume"); err != nil {
		return err
	}
	var out rpc.SessionChatQueueResult
	return e.do("session.chat.queue.resume", map[string]any{
		"terminal":          pos[0],
		"expectedSessionId": strings.TrimSpace(*expectedSID),
		"caller":            caller(),
	}, &out, func() {
		printSessionChatQueue(e, out)
	})
}
