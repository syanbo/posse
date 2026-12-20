package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"posse/internal/rpc"
)

func cmdTerminalSnapshots(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal snapshots", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	tid := termArg(pos)
	if tid == "" {
		return fmt.Errorf("usage: posse terminal snapshots [<terminal>]")
	}
	var res rpc.TerminalTurnSnapshotsResult
	return e.do("terminal.turnSnapshots", rpc.TerminalTurnSnapshotsParams{Terminal: tid}, &res, func() {
		fmt.Fprintf(e.out, "terminal %s\n", res.Terminal)
		if res.ActiveTurn != nil {
			fmt.Fprintf(e.out, "active turn #%d (%d file(s) changed so far)\n", res.ActiveTurn.Seq, res.ActiveTurn.FileCount)
			printTurnSnapshotFiles(e, res.ActiveTurn.Files, res.ActiveTurn.FileCount)
		}
		if len(res.Undo) == 0 && len(res.Redo) == 0 {
			if res.ActiveTurn == nil {
				fmt.Fprintln(e.out, "no turn snapshots")
			}
			return
		}
		if len(res.Undo) > 0 {
			fmt.Fprintf(e.out, "undo stack (%d, latest first):\n", len(res.Undo))
			for i := len(res.Undo) - 1; i >= 0; i-- {
				s := res.Undo[i]
				fmt.Fprintf(e.out, "  seq %d  %d file(s)  %s\n", s.Seq, s.FileCount, s.Dir)
				printTurnSnapshotFiles(e, s.Files, s.FileCount)
			}
		}
		if len(res.Redo) > 0 {
			fmt.Fprintf(e.out, "redo stack (%d, latest first):\n", len(res.Redo))
			for i := len(res.Redo) - 1; i >= 0; i-- {
				s := res.Redo[i]
				fmt.Fprintf(e.out, "  seq %d  %d file(s)  %s\n", s.Seq, s.FileCount, s.Dir)
				printTurnSnapshotFiles(e, s.Files, s.FileCount)
			}
		}
	})
}

func printTurnSnapshotFiles(e *env, files []rpc.TurnSnapshotFile, total int) {
	limit := min(len(files), 10)
	for i := 0; i < limit; i++ {
		fmt.Fprintf(e.out, "    %s %s\n", files[i].Status, files[i].Path)
	}
	if extra := total - limit; extra > 0 {
		fmt.Fprintf(e.out, "    ... and %d more\n", extra)
	}
}

func cmdTerminalUndo(e *env, args []string) error {
	return cmdTerminalTurnRestore(e, args, false)
}

func cmdTerminalRedo(e *env, args []string) error {
	return cmdTerminalTurnRestore(e, args, true)
}

func cmdTerminalTurnRestore(e *env, args []string, redo bool) error {
	cmdName := "terminal undo"
	method := "terminal.turnUndo"
	if redo {
		cmdName = "terminal redo"
		method = "terminal.turnRedo"
	}
	fs := flag.NewFlagSet(cmdName, flag.ContinueOnError)
	seq := fs.Uint64("seq", 0, "")
	force := fs.Bool("force", false, "")
	var current *bool
	if !redo {
		current = fs.Bool("current", false, "")
	}
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	tid := termArg(pos)
	if tid == "" {
		if redo {
			return fmt.Errorf("usage: posse terminal redo [<terminal>] [--seq N] [--force]")
		}
		return fmt.Errorf("usage: posse terminal undo [<terminal>] [--current] [--seq N] [--force]")
	}

	// 仅当调用方运行在目标终端自身内部（POSSE_TERMINAL_ID 匹配）时允许在当前活跃轮次内执行自撤回/重做。
	selfID := os.Getenv("POSSE_TERMINAL_ID")
	allowActiveSelf := selfID != "" && tid == selfID
	params := rpc.TerminalTurnRestoreParams{
		Terminal:        tid,
		Seq:             *seq,
		Force:           *force,
		Current:         current != nil && *current,
		AllowActiveSelf: allowActiveSelf,
	}

	var res rpc.TerminalTurnRestoreResult
	if err := e.call(method, params, &res); err != nil {
		if !e.json {
			printTurnConflictHint(e, err, cmdName)
		}
		return err
	}
	return e.emit(res, func() {
		verb := "undid"
		if redo {
			verb = "redid"
		} else if params.Current {
			verb = "reverted current turn"
		}
		count := res.Snapshot.FileCount
		if count <= 0 {
			count = len(res.Files)
		}
		fmt.Fprintf(e.out, "%s %s (%d file(s), seq %d)\n", verb, res.Terminal, count, res.Snapshot.Seq)
		printTurnSnapshotFiles(e, res.Files, count)
	})
}

func printTurnConflictHint(e *env, err error, cmdName string) {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeConflict || len(re.Data) == 0 {
		return
	}
	var data rpc.TurnSnapshotConflictData
	if json.Unmarshal(re.Data, &data) != nil || data.Kind != rpc.TurnConflictWorktreeModified {
		return
	}
	if len(data.Files) > 0 {
		fmt.Fprintln(e.errOut, "conflicting manual edits:")
		for _, f := range data.Files {
			fmt.Fprintf(e.errOut, "  %s %s\n", f.Status, f.Path)
		}
	}
	var seqFlag string
	if data.Seq != 0 {
		seqFlag = fmt.Sprintf(" --seq %d", data.Seq)
	}
	fmt.Fprintf(e.errOut, "re-run with `posse %s%s --force` to overwrite manual edits\n", strings.TrimSpace(cmdName), seqFlag)
}
