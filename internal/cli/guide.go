package cli

import (
	"flag"
	"fmt"
	"slices"
	"strings"
)

var posseGuides = map[string]string{
	"overview": `# Posse CLI Overview

Posse hosts managed terminals, workspaces, multi-agent tasks, discussions, bots, schedules, Feishu bridges, remote Macs, and embedded web tabs.
All commands accept --json and -h/--help.

Discover domain guides on demand:
  posse agent guide tasks          Coordinate worker agents with posse task
  posse agent guide discussions    Discussions, waiting, and bot 1:1 chats
  posse agent guide bots           Global bots, memory, soul, discovery, and generation
  posse agent guide terminals      Terminal lifecycle, snapshots, and cheatsheets
  posse agent guide history        Search past sessions and read bounded turns around a hit
  posse agent guide permissions    Inspect pending permission holds (human-only approval)
  posse agent guide schedules      Recurring scheduled background tasks
  posse agent guide lark           Feishu/Lark gateway status, chats, and drafts
  posse agent guide remote         SSH/Direct hosts, Wake-on-LAN, and --host routing
  posse agent guide web            Drive embedded browser tabs and select window views
  posse agent guide events         Stream real-time daemon events as NDJSON
  posse agent guide assets         Inspect local skills, MCP configs, memory, and instructions
`,
	"tasks": `# Posse Tasks Guide

Run ` + "`posse task guide`" + ` for the full worker coordination protocol.

Quick reference:
  posse task start --agent <agent> [--model M] [--effort E] --title T [--worktree W] --spec-file -
  posse task list [--all]
  posse task show <task>
  posse task inbox
  posse task reply <message> <answer>
  posse task send <task> <message>
  posse task retry <task>
  posse task close <task>
`,
	"discussions": `# Posse Discussions Guide

Discussions:
  posse discussion list | create | show <d> | update <d> [--title T] [--description D]
  posse discussion post <d> [--to MEMBER] <text>
  posse discussion wait <d> [--exec X]... [--root X] [--after-seq N] [--until reply|question|permission|settled] [--timeout 10m]
  posse discussion interrupt <execution> [--prev X]
  posse discussion reorder <d> [--member M] <execution>...
  posse discussion trace <execution>

Bot 1:1 chats:
  posse bot chat [<bot>] [--workspace W]
  posse bot chat create <bot> [--workspace W] [--title T]
  posse bot chat workspace <discussion> <workspace>
  posse bot chat config <discussion> [--workspace W] [--permission P] [--model M] [--effort E]
  posse bot chat send <bot> <text> [--workspace W] [--wait] [--timeout 10m]
  posse bot chat reset <bot>
`,
	"bots": `# Posse Bots Guide

  posse bot list | show <bot> | usage <bot>
  posse bot add --name N [--agent A] [--model M] [--effort E] [--permission readonly|ask|skip]
  posse bot edit <bot> [...]
  posse bot discover [--workspace W | --dir D]
  posse bot generate <prompt> [--locale L]
  posse bot memory (<bot> | --self) [--set TEXT | --append TEXT | --clear]
  posse bot soul (<bot> | --self) [--set TEXT | --clear]
  posse bot learn-guide
  posse agent models <agent> [--refresh]

Attach L2 provenance anchors to MEMORY.md bullets (for example: ` + "`- [YYYY-MM-DD] rule (ref: path/file.go | commit SHA | TestName | session ID#seq)`" + `) and keep MEMORY.md within its 4000-byte prompt injection budget.
`,
	"terminals": `# Posse Terminals Guide

  posse terminal list [--workspace W]
  posse terminal create <workspace> [--agent A] [--model M] [--effort E] [--prompt P]
  posse terminal show <t> | read <t> [--lines N] [--screen] | send <t> [--text T] [--enter]
  posse terminal wait <t> --for exit|idle|text|status [--timeout 10m]
  posse terminal rename <t> (<name> | --clear)
  posse terminal pin <t> | unpin <t> [--if-not-parked]
  posse terminal park <t> [--self] | resume <t> | restart <t> [--self] | clear <t> [--self]
  posse terminal seen <t> | cheatsheet <t> [--agent A]
  posse terminal snapshots [<t>] | undo [<t>] | redo [<t>]
  posse trace list | trace forget <path>...
`,
	"history": `# Posse Session History Recall Guide

Requires enabling "Session History Recall" in Settings > Agent (disabled by default).

Recall past commands, decisions, and debugging context across agents without loading full transcripts:
  posse history brief [--cwd DIR]
  posse history list [--agent A] [--cwd DIR | --here] [--since 7d|YYYY-MM-DD] [--branch B] [--limit N]
  posse history search <query> [--agent A] [--cwd DIR | --here] [--since 7d|YYYY-MM-DD] [--branch B] [--role user|assistant|tool] [--limit N] --json
  posse history read <session> [--path P] --around <seq> [--before 3] [--after 3] [--tools] --json
  posse history read <session> [--path P] --from <seq> --to <seq> [--tools] --json

Recall workflow (personal terminals only; rejected in worker/bot/channel sessions):
1. Start from the current workspace with ` + "`posse history search <query> --here --json`" + ` (add ` + "`--since 7d`" + ` or ` + "`--branch <name>`" + ` after refactors/migrations to drop superseded discussions) to locate candidate sessions, dates, branches, and hit ` + "`seq`" + ` / ` + "`messages`" + `.
2. Read context around the hit with ` + "`posse history read <session> --around <seq> --json`" + ` (returns user/assistant turns, capped at 4 KiB/turn and 16 KiB/call).
3. Pass ` + "`--tools`" + ` only when ` + "`anchorHidden`" + ` is true or you need exact shell commands and error outputs; for title-only hits (` + "`role == \"title\"`" + `), read the opening turns with ` + "`posse history read <session> --from 0 --to 5 --json`" + `.
4. Verify historical conclusions against the current branch, files, and tests before acting; cite the source agent, session ID, timestamp, and message ` + "`seq`" + `.
`,
	"permissions": `# Posse Permissions Guide

Only Claude PermissionRequest and Antigravity PreToolUse hooks enter the permission hold queue (default 3m timeout before falling back to TUI).
Approving or denying permissions is human-only; calls from managed agent terminals are rejected by the daemon.

  posse agent permission list [--terminal T] [--resolved]
  posse agent permission allow <permId> [--session]
  posse agent permission deny <permId>

Read-only OS sandbox (HOME denied by default, only private scratch writable; --net=egress restricts outbound to bot readOnlyHosts and exposes read-only Sentry/GitLab reverse proxy via POSSE_SENTRY_PROXY_URL / POSSE_GITLAB_PROXY_URL when configured):
  posse sandbox exec [--net=none|egress] [--timeout=10m] [--] <command> [args...]
`,
	"schedules": `# Posse Schedules Guide

  posse schedule list | show <schedule> [--limit N]
  posse schedule create --name N --cron EXPR (--role R | --agent A|shell) (--workspace W | --project P) (--prompt P | --command CMD)
  posse schedule update <schedule> [...]
  posse schedule reorder <schedule>...
  posse schedule export <schedule> [-o FILE] [--include-memory] [--no-assets]
  posse schedule import (<FILE> | -) (--workspace W | --project P) [--name N] [--role-mode reuse|create|none] [--skill-mode bundle|reuse|none] [--no-scripts] [--enabled]
  posse schedule enable <schedule> | disable <schedule> | run <schedule> [--test]
  posse schedule cancel (<schedule> | --run RUN)
  posse schedule runs [<schedule>] [--limit N]
  posse schedule lark-targets
  posse schedule mark-read (<schedule> | --run RUN [--unread])
  posse schedule rm <schedule>
`,
	"lark": `# Posse Feishu / Lark Guide

  posse lark doctor [--profile P] [--style-path FILE]
  posse lark setup [--profile P] [--app-id ID] [--snippet FILE|-] [--rotate] [--strict-user] [--no-auth] [--no-qr]
  posse lark test-card <app>
  posse lark profiles | list | status
  posse lark add --profile P [...] | edit <app> [...]
  posse lark enable <app> | disable <app> | rm <app>
  posse lark chat list <app> [--joined] | set <app> <chatId> [...] | rm <app> <chatId> | senders <app> <chatId>
  posse lark drafts [--bot ID] [--chat ID] [--all]
  posse lark draft approve <draftId> | skip <draftId>
  posse lark resume <app> <chatId>
  posse lark style [--path FILE]
  posse lark style init | install-checker | sample <app> [--chat ID]... [--limit N] [--prompt]
`,
	"remote": `# Posse Remote Hosts & Cross-Host Routing Guide

Manage saved hosts:
  posse remote list | rm <host>
  posse remote add <name> <target> [--user U] [--port N] [--id ID]
  posse remote add <name> --transport direct --fingerprint HEX [--direct-addr HOST:PORT] [--tailscale-ip IP]
  posse remote check <host> [--start] [--install] [--batch]
  posse remote wake <host> [--relay HOST] [--batch]

Cross-host execution (proxied by local daemon through desktop.call allowlist):
  posse --host <name|id> daemon status
  posse --host <name|id> project list | workspace list | terminal list
  posse --host <name|id> task list | schedule list | history list

Note: Direct QUIC pairing requires running ` + "`posse direct peer-add`" + ` manually on the peer Mac.
Read-only and worker terminals are blocked from executing remote writes via --host.
`,
	"web": `# Posse Web Tabs & Window Navigation Guide

Run ` + "`posse web guide`" + ` for the full embedded browser automation guide.

Window and tab controls:
  posse web open <url> [--reuse [--tab N]] [--workspace W]
  posse web list | focus [--tab N] | close [--tab N]
  posse web snapshot | click | fill | press | eval | screenshot | console | errors | network
  posse app select [--workspace W] [--terminal T] [--discussion D] [--panel files|changes|diff|close]
`,
	"events": `# Posse Real-Time Events Guide

Stream daemon events as NDJSON (supports resume via --since and bounded capture via --limit/--timeout):
  posse daemon events --json
  posse daemon events --topic discussion,task,permission --since 42 --json
  posse daemon events --topic terminal --resource t_123456 --limit 5 --timeout 30s --json

If a consumer falls behind or --since predates the ring buffer, the stream emits a {"topic":"system","kind":"resync"} frame; re-fetch snapshots before continuing.
`,
	"assets": `# Posse Local Agent Assets Guide

  posse agent skill list [--dir D] [--agent A]
  posse agent skill posse-status
  posse agent skill posse-install [--name N]... [--claude|--no-claude]
  posse agent mcp list [--dir D]
  posse agent memory list [--dir D] | read <path|id> | create --agent claude|grok --slug S [--dir D]
  posse agent instructions list [--dir D] | read <path|name> | create --kind KIND [--dir D] [--rule NAME]
`,
}

func cmdGuide(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("agent guide", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse agent guide [<topic>]")
	}
	topic := "overview"
	if len(pos) == 1 {
		topic = strings.ToLower(strings.TrimSpace(pos[0]))
	}
	text, ok := posseGuides[topic]
	if !ok {
		topics := make([]string, 0, len(posseGuides))
		for k := range posseGuides {
			topics = append(topics, k)
		}
		slices.Sort(topics)
		return fmt.Errorf("unknown guide topic %q (available: %s)", topic, strings.Join(topics, ", "))
	}
	if e.json {
		return e.emit(map[string]string{"topic": topic, "guide": text}, func() {})
	}
	fmt.Fprint(e.out, text)
	return nil
}
