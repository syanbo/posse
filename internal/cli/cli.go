// Package cli 是 posse 命令行：解析子命令，通过 RPC 调用常驻进程，按人类或 JSON 格式输出。
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/daemon"
	"posse/internal/rpc"
	"posse/internal/spawn"
)

type env struct {
	home   string
	socket string
	host   string
	json   bool
	out    io.Writer
	errOut io.Writer
}

type command struct {
	name    string
	summary string
	args    string // 命令名之后的参数说明，帮助和参数不足的报错共用
	run     func(e *env, args []string) error
}

func (c command) usage() string {
	if c.args == "" {
		return c.name
	}
	return c.name + " " + c.args
}

// commands 按帮助里的展示顺序排列。
var commands []command

func init() {
	agentList := strings.Join(agent.Known, "|")
	commands = []command{
		{"app", "Open the Posse window", "", cmdApp},
		{"app select", "Select a local workspace, terminal, discussion, right panel or settings page in the Posse window", "[--workspace W] [--terminal T] [--discussion D] [--panel files|changes|diff|close] [--settings ROUTE|close] [--timeout 10s]", cmdAppSelect},
		{"app memory", "Inspect desktop window OS footprint, Go heap stats and optional heap pprof", "[--gc] [--heap-profile FILE] [--timeout 10s]", cmdAppMemory},
		{"config list", "List global agent and UI configuration settings", "[--scope all|agent|ui]", cmdConfigList},
		{"config get", "Read a single global configuration setting", "<key>", cmdConfigGet},
		{"config set", "Update a global configuration setting (agent settings are human-only)", "<key> <value>", cmdConfigSet},
		{"config reset", "Reset a global configuration setting to its default value", "<key>", cmdConfigReset},
		{"open", "Open a folder as a project or preview a file in Posse", "<path|posse://url>... [--line N]", cmdOpen},
		{"daemon start", "Start the daemon if it is not running", "", cmdDaemonStart},
		{"daemon run", "Run the daemon in the foreground", "", cmdDaemonRun},
		{"daemon status", "Show daemon status", "", cmdDaemonStatus},
		{"daemon stop", "Stop the daemon and every terminal it hosts", "", cmdDaemonStop},
		{"daemon handoff", "Restart the daemon from this posse binary, keeping every terminal running", "", cmdDaemonHandoff},
		{"daemon prune-runtimes", "Release and collect idle runtime copies for this stopped home", "", cmdDaemonPruneRuntimes},
		{"daemon memory", "Show daemon and terminal process tree memory breakdown", "[--expand T]...", cmdDaemonMemory},
		{"daemon awake", "Set keep-awake mode for the daemon", "<off|auto|display>", cmdDaemonAwake},
		{"daemon events", "Stream real-time daemon events as NDJSON", "[--topic T,...] [--resource ID] [--since SEQ] [--limit N] [--timeout D] [--heartbeats]", cmdEvents},
		{"remote add", "Save an SSH or Direct QUIC host (Direct pairing still requires human direct peer-add on peer; --id merges)", "<name> [<target>] [--transport ssh|direct] [--fingerprint HEX] [--direct-addr HOST:PORT] [--tailscale-ip IP] [--user U] [--port N] [--home DIR] [--executable PATH] [--id ID]", cmdRemoteAdd},
		{"remote list", "List saved remote hosts", "", cmdRemoteList},
		{"remote rm", "Forget a remote host (remote data stays)", "<host>", cmdRemoteRemove},
		{"remote check", "Check remote discovery, capabilities and refresh WoL cache", "<host> [--start] [--install] [--file TAR] [--batch]", cmdRemoteCheck},
		{"remote wake", "Send a Wake-on-LAN packet to a saved host directly or via an online relay host", "<host> [--relay HOST] [--batch]", cmdRemoteWake},
		{"remote install", "Push and install the headless Posse server on a remote host over SSH", "<host> [--file TAR] [--start] [--launchd] [--systemd] [--batch]", cmdRemoteInstall},
		{"remote probe", "Discover the remote daemon without starting it unless requested", "[--start]", cmdRemoteProbe},
		{"remote askpass", "Answer a private SSH authentication request (used by SSH)", "<prompt>", cmdRemoteAskpass},
		{"direct status", "Show local Ed25519 fingerprint and direct QUIC listening status", "", cmdDirectStatus},
		{"direct listen", "Enable or disable direct QUIC listening for paired Macs", "[--off]", cmdDirectListen},
		{"direct advertise", "Start or stop on-demand anonymous LAN mDNS advertisement", "[--off] [--ttl SEC]", cmdDirectAdvertise},
		{"direct browse", "Scan nearby Macs advertising on-demand LAN mDNS", "[--timeout MS]", cmdDirectBrowse},
		{"direct peer-add", "Authorize a remote Mac Ed25519 fingerprint for direct QUIC", "<fingerprint> [--label NAME]", cmdDirectPeerAdd},
		{"direct peer-list", "List authorized direct QUIC Mac peers", "", cmdDirectPeerList},
		{"direct peer-rm", "Revoke an authorized direct QUIC Mac peer and disconnect it immediately", "<fingerprint>", cmdDirectPeerRm},
		{"server install", "Install a macOS LaunchAgent or Linux systemd user service for the Posse daemon", "(--launchd | --systemd) [--interval SEC] [--home DIR]", cmdServerInstall},
		{"server uninstall", "Remove the macOS LaunchAgent or Linux systemd user service", "(--launchd | --systemd) [--home DIR]", cmdServerUninstall},
		{"server status", "Show LaunchAgent or systemd user service status", "[--launchd | --systemd] [--home DIR]", cmdServerStatus},
		{"server commit", "Commit a staged headless server version (internal)", "--stage DIR --tag TAG --lib NAME [--home DIR] [--posse-sha SHA] [--lib-sha SHA]", cmdServerCommit},
		{"server activate", "Atomically switch the active headless server symlink (internal)", "--tag TAG [--home DIR]", cmdServerActivate},
		{"project add", "Add a folder or git repository", "<path> [--name N] [--setup SCRIPT]", cmdProjectAdd},
		{"project list", "List projects", "", cmdProjectList},
		{"project set", "Update a project", "<project> [--name N] [--setup SCRIPT] [--multi-repo on|off]", cmdProjectSet},
		{"project trust-setup", "Inspect, trust, or clear a project's .posse/worktree-setup script (human-only)", "<project> [--yes] [--clear]", cmdProjectTrustSetup},
		{"project rm", "Forget a project (files stay)", "<project> [--force] [--discard-files]", cmdProjectRm},
		{"project reorder", "Reorder registered projects by ID", "<project>...", cmdProjectReorder},
		{"workspace create", "Create a workspace", "<project> <name> [--mode auto|folder|worktree|attach] [--path DIR] [--branch B] [--base REF] [--repos A,B] [--no-setup] [--agent " + agentList + " [--model M] [--effort E] [--fast|--no-fast]] [--prompt P]", cmdWorkspaceCreate},
		{"workspace list", "List workspaces", "[--project P] [--dirty]", cmdWorkspaceList},
		{"workspace show", "Show a workspace", "<workspace>", cmdWorkspaceShow},
		{"workspace current", "Show the workspace of this terminal or directory", "", cmdWorkspaceCurrent},
		{"workspace relocate", "Update the directory path of a moved workspace", "<workspace> <path>", cmdWorkspaceRelocate},
		{"workspace rm", "Remove a workspace (and its git worktree)", "<workspace> [--force] [--delete-branch] [--discard-files]", cmdWorkspaceRm},
		{"workspace diff", "Show what a worktree changed since its base", "<workspace>", cmdWorkspaceDiff},
		{"workspace merge", "Merge a worktree's branch into the project directory", "<workspace> [--cleanup]", cmdWorkspaceMerge},
		{"trace list", "List files agents left outside their workspaces", "[--workspace W] [--project P]", cmdTraceList},
		{"trace forget", "Forget trace records by path (does not delete files on disk)", "<path>...", cmdTraceForget},
		{"terminal create", "Start a terminal", "<workspace> [--agent " + agentList + " [--model M] [--effort E] [--fast|--no-fast]] [--prompt P] [--cols N --rows N] [-- command args...]", cmdTerminalCreate},
		{"terminal list", "List terminals", "[--workspace W]", cmdTerminalList},
		{"terminal show", "Show a terminal and its screen", "<terminal>", cmdTerminalShow},
		{"terminal read", "Read output", "<terminal> [--lines N] [--screen]", cmdTerminalRead},
		{"terminal send", "Send input", "<terminal> [--text T] [--enter] [--key K]...", cmdTerminalSend},
		{"terminal wait", "Wait", "<terminal> --for exit|idle|text|status [--idle 3s] [--text S] [--status idle,waiting] [--timeout 10m]", cmdTerminalWait},
		{"terminal resize", "Resize", "<terminal> --cols N --rows N", cmdTerminalResize},
		{"terminal rename", "Rename a terminal tab (--clear resets default)", "<terminal> (<name> | --clear)", cmdTerminalRename},
		{"terminal pin", "Pin an agent terminal session", "<terminal>", cmdTerminalPin},
		{"terminal unpin", "Unpin a terminal session", "<terminal> [--if-not-parked]", cmdTerminalUnpin},
		{"terminal park", "Pin and park an agent terminal session", "<terminal> [--grace 2s] [--self]", cmdTerminalPark},
		{"terminal resume", "Wake a parked agent terminal session", "<terminal> [--cols N --rows N]", cmdTerminalResume},
		{"terminal restart", "Restart a terminal in place", "<terminal> [--grace 2s] [--cols N --rows N] [--self]", cmdTerminalRestart},
		{"terminal clear", "Clear a terminal's screen buffer and Kitty images (does not reset agent context)", "<terminal> [--redraw] [--self]", cmdTerminalClear},
		{"terminal seen", "Mark a terminal as seen/read", "<terminal>", cmdTerminalSeen},
		{"terminal cheatsheet", "List available skills and version for a running agent terminal", "<terminal> [--agent A]", cmdTerminalCheatsheet},
		{"terminal snapshots", "List implicit turn snapshots available for undo/redo", "[<terminal>]", cmdTerminalSnapshots},
		{"terminal undo", "Undo the last agent turn's workspace changes (--current reverts in-progress turn)", "[<terminal>] [--current] [--seq N] [--force]", cmdTerminalUndo},
		{"terminal redo", "Redo the last undone agent turn's workspace changes", "[<terminal>] [--seq N] [--force]", cmdTerminalRedo},
		{"terminal close", "Close a terminal", "<terminal> [--grace 2s]", cmdTerminalClose},
		{"task guide", "How to coordinate worker agents with posse task (--skill for a SKILL.md)", "", cmdTaskGuide},
		{"task start", "Dispatch a task to a new worker (or multiple models via --agents)", "[--bot B] ([--agent " + agentList + "] [--model M] [--effort E] [--fast|--no-fast] | --agents SPEC,SPEC...) [--title T] (--spec S | --spec-file F|- | SPEC) [--workspace W] [--worktree NAME [--base REF] [--repos A,B] [--no-setup]] [-- command args...]", cmdTaskStart},
		{"task list", "List the tasks you dispatched", "[--all] [--group G]", cmdTaskList},
		{"task show", "Show a task with its messages and the worker's screen", "<task>", cmdTaskShow},
		{"task status", "Alias for task show", "<task>", cmdTaskShow},
		{"task wait", "Wait for a worker to finish, ask or exit", "[--group G] [--timeout 10m]", cmdTaskWait},
		{"task inbox", "Read new messages from your workers without waiting", "[--group G]", cmdTaskInbox},
		{"task reply", "Answer a worker's question", "<message> <answer>", cmdTaskReply},
		{"task send", "Send a worker an extra instruction; after it reported, send follow-up work to the same worker", "<task> <message>", cmdTaskSend},
		{"task retry", "Start a failed, exited, lost or stopped task again in a new worker", "<task> [--model M] [--effort E] [--fast|--no-fast] [--spec S | --spec-file F|-]", cmdTaskRetry},
		{"task close", "Close a worker terminal (stops the task if still running)", "<task>", cmdTaskClose},
		{"task clear", "Forget finished tasks", "", cmdTaskClear},
		{"schedule list", "List scheduled background tasks", "", cmdScheduleList},
		{"schedule show", "Show a scheduled task and its run history", "<schedule> [--limit N]", cmdScheduleShow},
		{"schedule create", "Create a scheduled task (paused by default unless --enabled)", "--name N --cron EXPR (--bot B | --agent A|shell) (--workspace W | --project P) (--prompt P | --command CMD) [--tz TZ] [--precheck CMD] [--workspace-mode new-per-run|existing] [--session-mode new|reuse] [--permission readonly|ask|skip] [--timeout SEC] [--grace MIN] [--enabled]", cmdScheduleCreate},
		{"schedule update", "Update a scheduled task", "<schedule> [--name N] [--cron EXPR] [--tz TZ] [--bot B | --clear-bot] [--agent A|shell] [--workspace W] [--workspace-mode new-per-run|existing] [--session-mode new|reuse] [--permission readonly|ask|skip] [--prompt P | --command CMD] [--precheck CMD] [--timeout SEC] [--grace MIN] [--enabled|--disabled]", cmdScheduleUpdate},
		{"schedule reorder", "Reorder scheduled tasks in sidebar order", "<schedule>...", cmdScheduleReorder},
		{"schedule export", "Export a self-contained shareable schedule bundle (bot, SOUL.md, referenced skills and scripts)", "<schedule> [-o FILE] [--include-memory] [--no-assets]", cmdScheduleExport},
		{"schedule import", "Import a shared schedule bundle into a local project or workspace (paused by default)", "(<FILE> | -) (--workspace W | --project P) [--name N] [--bot-mode reuse|create|none] [--skill-mode bundle|reuse|none] [--no-scripts] [--enabled]", cmdScheduleImport},
		{"schedule enable", "Enable a scheduled task", "<schedule>", cmdScheduleEnable},
		{"schedule disable", "Pause a scheduled task", "<schedule>", cmdScheduleDisable},
		{"schedule run", "Trigger a scheduled task immediately (bypasses precheck)", "<schedule> [--test]", cmdScheduleRun},
		{"schedule cancel", "Cancel active run(s) of a scheduled task (or a specific --run)", "(<schedule> | --run RUN)", cmdScheduleCancel},
		{"schedule runs", "List recent runs of a scheduled task", "[<schedule>] [--limit N]", cmdScheduleRuns},
		{"schedule rm", "Delete a scheduled task and its run history", "<schedule>", cmdScheduleRm},
		{"schedule lark-targets", "List Feishu bot/chat targets available for schedule notifications", "", cmdScheduleLarkTargets},
		{"schedule mark-read", "Mark a schedule or specific run as read (or --unread with --run)", "(<schedule> | --run RUN [--unread])", cmdScheduleMarkRead},
		{"schedule memory-write", "Worker: update this scheduled task's cross-run memory.md", "(--body TEXT | --body-file FILE|- | TEXT)", cmdScheduleMemoryWrite},
		{"task ask", "Worker: ask the coordinator and wait for the answer", "<task> [--execution X] [--choice OPTION]... [--multi] <question> [--resume MSG]", cmdTaskAsk},
		{"task check", "Worker: read new messages from the coordinator", "<task> [--execution X]", cmdTaskCheck},
		{"task done", "Worker: report the outcome (again after each follow-up); discussion workers pass --execution and the full reply", "<task> --summary S [--report FILE] [--failed] [--silent] [--execution X (--body-file F|- | --body B) [--action A]...]", cmdTaskDone},
		{"discussion list", "List discussions", "", cmdDiscussionList},
		{"bot list", "List global bots", "", cmdBotList},
		{"bot show", "Show a bot's configuration", "<bot>", cmdBotShow},
		{"bot add", "Create a global bot", "--name N [--desc D] [--agent A] [--model M] [--effort E] [--permission readonly|ask|skip] [--sandbox readonly|workspace|host] [--workspace W] [--color 0..5] [--read-only-host HOST]... [--trusted-script PATH]...", cmdBotAdd},
		{"bot edit", "Update a global bot", "<bot> [--name N] [--desc D] [--agent A] [--model M] [--effort E] [--permission readonly|ask|skip] [--sandbox readonly|workspace|host] [--clear-sandbox] [--workspace W] [--color 0..5] [--read-only-host HOST]... [--trusted-script PATH]... [--clear-read-only-hosts] [--clear-trusted-scripts]", cmdBotEdit},
		{"bot rm", "Delete a global bot", "<bot>", cmdBotRm},
		{"bot reorder", "Reorder global bots by ID or name", "<bot>...", cmdBotReorder},
		{"bot init-presets", "Add recommended starter bots if missing", "", cmdBotInitPresets},
		{"bot memory", "Read or update a bot's long-term memory", "(<bot> | --self) [--set TEXT | --append TEXT | --clear]", cmdBotMemory},
		{"bot soul", "Read or update a bot's SOUL.md persona instructions", "(<bot> | --self) [--set TEXT | --clear]", cmdBotSoul},
		{"bot discover", "Discover repository bot definitions in a registered workspace", "[--workspace W | --dir D]", cmdBotDiscover},
		{"bot generate", "Generate a bot draft from a natural-language prompt (launches an agent)", "<prompt> [--locale L]", cmdBotGenerate},
		{"bot usage", "Show where a global bot is referenced", "<bot>", cmdBotUsage},
		{"bot export", "Export a sanitized, portable bot bundle (JSON or Markdown)", "<bot> [-o FILE] [--format json|md] [--include-memory] [--no-assets]", cmdBotExport},
		{"bot import", "Import a shared bot bundle (JSON or Markdown) as a new bot", "<file|-> [--name N] [--workspace W] [--on-conflict rename|fail] [--skill-mode bundle|reuse|none] [--no-scripts] [--no-memory] [--no-allowlists]", cmdBotImport},
		{"bot chat", "List bot 1:1 chats or open a bot's 1:1 direct chat", "[<bot>] [--workspace W]", cmdBotChat},
		{"bot chat create", "Create a new parallel 1:1 chat for a bot", "<bot> [--workspace W] [--title T] [--parent KEY]", cmdBotChatCreate},
		{"bot chat workspace", "Switch the workspace of a bot 1:1 chat", "<discussion> <workspace>", cmdBotChatWorkspace},
		{"bot chat config", "Update workspace, permission, sandbox, model or effort of a bot 1:1 chat", "<discussion> [--workspace W] [--permission readonly|ask|skip] [--sandbox readonly|workspace|host] [--model M] [--effort E]", cmdBotChatConfig},
		{"bot chat send", "Send a message to a bot's 1:1 chat and optionally wait for completion (rejected in task workers)", "<bot> <text> [--workspace W] [--wait] [--until reply|question|permission|settled] [--timeout 10m]", cmdBotChatSend},
		{"bot chat reset", "Archive a bot's current 1:1 chat and start a fresh one (/new)", "<bot>", cmdBotChatReset},
		{"discussion show", "Show a discussion's members and recent messages", "<discussion> [--limit N]", cmdDiscussionShow},
		{"discussion update", "Update a discussion's title, description or bot-chat workspace (last write wins)", "<discussion> [--title T] [--description D] [--workspace W]", cmdDiscussionUpdate},
		{"discussion update-member", "Change a member; its current worker keeps the old settings unless --apply-now", "<member> [--name N] [--agent A] [--model M] [--effort E] [--workspace W | --worktree NAME] [--apply-now]", cmdDiscussionUpdateMember},
		{"discussion restart", "Restart a member's worker (--fresh clears native context without archiving)", "[--fresh] [--force] <member|discussion>", cmdDiscussionRestart},
		{"discussion post", "Post a message; --to sends it to one member as a request", "<discussion> [--to MEMBER] [--quote MSG] [--attach FILE]... <text>", cmdDiscussionPost},
		{"discussion wait", "Wait for a reply, question, permission hold, or settled executions in a discussion", "<discussion> [--exec X]... [--root X] [--after-seq N] [--until reply|question|permission|settled] [--timeout 10m]", cmdDiscussionWait},
		{"discussion answer", "Answer a member's question (the question message ID that discussion show prints)", "<question> <answer>", cmdDiscussionAnswer},
		{"discussion read", "Worker: read the current request and its context (or a range of messages)", "--execution X [--cursor N] | <discussion> [--from N] [--to N]", cmdDiscussionRead},
		{"discussion pending", "Worker: show the request you should work on now", "[task]", cmdDiscussionPending},
		{"discussion summarize", "Worker: save a summary of the discussion so later requests start from it", "--execution X --body-file F | --body TEXT", cmdDiscussionSummarize},
		{"discussion summary", "Show a discussion's summary (--clear removes it)", "<discussion> [--clear]", cmdDiscussionSummary},
		{"discussion search", "Search one discussion's messages", "<discussion> <query>", cmdDiscussionSearch},
		{"discussion key", "Mark a key message (--off to unmark)", "<message> [--off]", cmdDiscussionKey},
		{"discussion cancel", "Cancel a request that has not started", "<execution>", discExecCmd("discussion.cancel", "cancel")},
		{"discussion stop", "Stop a running request (soft-stops compatible warm workers; closes the worker otherwise)", "<execution>", discExecCmd("discussion.stop", "stop")},
		{"discussion interrupt", "Interrupt a member's active request so a queued execution can run", "<execution> [--prev X]", cmdDiscussionInterrupt},
		{"discussion permission", "Approve or deny a pending discussion worker tool permission hold (human-only)", "<permId> (--allow | --allow-session | --allow-round | --deny)", cmdDiscussionPermission},
		{"discussion attachments", "List archived discussion attachments and their disk paths", "<discussion>", cmdDiscussionAttachments},
		{"discussion queue enqueue", "Queue a pre-send draft message for a discussion (human-only)", "<discussion> [--to MEMBER] [--quote MSG] [--attach FILE]... [--sync-lark] [--client-id ID] <text>", cmdDiscussionQueueEnqueue},
		{"discussion queue recall", "Recall a queued discussion draft for editing (human-only)", "<discussion> <queueId>", cmdDiscussionQueueRecall},
		{"discussion queue rm", "Remove a queued discussion draft or one attachment from it (human-only)", "<discussion> <queueId> [--attachment ID]", cmdDiscussionQueueRm},
		{"discussion queue send-now", "Interrupt active turn if needed and promote a queued discussion draft immediately (human-only)", "<discussion> <queueId>", cmdDiscussionQueueSendNow},
		{"discussion queue resume", "Resume a paused discussion pre-send queue (human-only)", "<discussion>", cmdDiscussionQueueResume},
		{"discussion reorder", "Reorder queued executions for a discussion member", "<discussion> [--member M] <execution>...", cmdDiscussionReorder},
		{"discussion trace", "Show tool/execution trace summary for a local discussion execution", "<execution>", cmdDiscussionTrace},
		{"discussion retry", "Queue a failed, interrupted, stopped or cancelled request again", "<execution>", discExecCmd("discussion.retry", "retry")},
		{"discussion confirm", "Run a request held because another member works in the same directory", "<execution>", discExecCmd("discussion.confirm", "confirm")},
		{"discussion isolate", "Give a held request's member its own new worktree and run the request there", "<execution> [--worktree NAME]", cmdDiscussionIsolate},
		{"discussion archive", "Archive a discussion (read-only; needs no active or queued requests)", "<discussion>", cmdDiscussionArchive},
		{"discussion restore", "Restore an archived discussion", "<discussion>", cmdDiscussionRestore},
		{"profile", "Show your name and avatar (shared by all your discussions and paired phones)", "", cmdProfile},
		{"profile set", "Change your name or avatar in every discussion", "[--name NAME] [--avatar FILE|wf:<pack>/<slug> | --no-avatar]", cmdProfileSet},
		{"session title", "Name the agent session running in this terminal", "'<MMDD｜类型｜摘要>'", cmdSessionTitle},
		{"session guide", "How to draft a session title (for agents)", "", cmdSessionGuide},
		{"session permission", "Switch an active agent terminal's permission mode or detach read-only to writable (human-only)", "<terminal> --mode ask|skip [--detach] [--cols N] [--rows N]", cmdSessionPermission},
		{"session context", "Show context window usage breakdown for an active agent terminal or bot chat", "[<terminal>] [--discussion D --member M] [--refresh]", cmdSessionContext},
		{"session page", "Read a structured page of messages from an active agent terminal", "<terminal> [--before N] [--since N] [--limit N] [--units N] [--max-raw N] [--align-turn]", cmdSessionPage},
		{"session pending", "Check whether submitted text is still pending in an agent terminal's input box", "<terminal> <text>", cmdSessionPending},
		{"session send", "Send a chat message or control keys to an active agent terminal (human-only)", "<terminal> [--text T] [--key K]... [--enter] [--stop-first] [--expected-session SID] [--request-id ID]", cmdSessionSend},
		{"session queue enqueue", "Queue a follow-up message for an active agent terminal (human-only)", "<terminal> [--text T] [--caption C] [--attach FILE]... [--expected-session SID] [--request-id ID]", cmdSessionQueueEnqueue},
		{"session queue remove", "Remove a queued message or attachment from an active agent terminal (human-only)", "<terminal> <itemId> [--attachment-index N] [--expected-session SID]", cmdSessionQueueRemove},
		{"session queue send-now", "Send a queued message immediately to an active agent terminal (human-only)", "<terminal> <itemId> [--expected-session SID]", cmdSessionQueueSendNow},
		{"session queue resume", "Resume a paused terminal message queue (human-only)", "<terminal> [--expected-session SID]", cmdSessionQueueResume},
		{"snippets list", "List saved prompt snippets", "[--locale L]", cmdSnippetsList},
		{"snippets save", "Create or update a prompt snippet (human-only)", "[--id ID] [--title T] (--text TEXT | --text-file FILE|- | TEXT) [--pinned] [--locale L]", cmdSnippetsSave},
		{"snippets rm", "Delete a prompt snippet (human-only)", "<id>", cmdSnippetsRm},
		{"snippets reorder", "Reorder prompt snippets and optionally set pinned IDs (human-only)", "<id>... [--pinned ID,...]", cmdSnippetsReorder},
		{"web", "Drive the web tabs of the Posse window: open, snapshot, click, fill, screenshot (posse web guide)", "<command>", cmdWeb},
		{"web guide", "How agents drive web pages with posse web", "", cmdWebGuide},
		{"web open", "Open a web tab in this workspace", "<url> [--reuse [--tab N]] [--workspace W] [--timeout 30s]", cmdWebOpen},
		{"web close", "Close a web tab in this workspace", "[--tab N] [--workspace W] [--timeout 30s]", cmdWebClose},
		{"web focus", "Focus a web tab in the Posse window", "[--tab N] [--workspace W] [--timeout 30s]", cmdWebFocus},
		{"web list", "List this workspace's web tabs", "[--workspace W] [--timeout 30s]", cmdWebList},
		{"web goto", "Load a URL in the web tab", "<url> [--tab N] [--workspace W] [--timeout 30s]", webNav("goto", true)},
		{"web reload", "Reload the web tab", "[--tab N] [--workspace W] [--timeout 30s]", webNav("reload", false)},
		{"web back", "Go back in the web tab", "[--tab N] [--workspace W] [--timeout 30s]", webNav("back", false)},
		{"web forward", "Go forward in the web tab", "[--tab N] [--workspace W] [--timeout 30s]", webNav("forward", false)},
		{"web wait", "Wait for the page", "[--for load|selector <css>|text <s>] [--timeout 30s] [--tab N] [--workspace W]", cmdWebWait},
		{"web snapshot", "List the page's visible interactive elements with refs", "[--tab N] [--workspace W] [--timeout 30s]", cmdWebSnapshot},
		{"web click", "Click an element", "<ref|css> [--tab N] [--workspace W] [--timeout 30s]", webAct("click", 1)},
		{"web fill", "Fill a text field or select", "<ref|css> <text> [--tab N] [--workspace W] [--timeout 30s]", webAct("fill", 2)},
		{"web press", "Press a key on the focused element", "<key> [--on <ref|css>] [--tab N] [--workspace W] [--timeout 30s]", webAct("press", 1)},
		{"web eval", "Run JavaScript in the page and print the JSON result", "<js>|- [--tab N] [--workspace W] [--timeout 30s]", cmdWebEval},
		{"web screenshot", "Save a PNG of the page or one element and print its path", "[--selector <ref|css>] [-o path] [--tab N] [--workspace W] [--timeout 30s]", cmdWebScreenshot},
		{"web device", "Preview the page at a phone's size and user agent (reloads it)", "iphone|se|pixel|ipad|off [--landscape] [--tab N] [--workspace W] [--timeout 30s]", cmdWebDevice},
		{"web console", "Print the page's recent console output and errors", "[--tab N] [--workspace W] [--timeout 30s]", cmdWebConsole},
		{"web errors", "Print console errors, uncaught exceptions and failed requests", "[--tab N] [--workspace W] [--timeout 30s]", cmdWebErrors},
		{"web network", "Print failed fetch/XHR/resource requests since the page loaded", "[--failed] [--limit N] [--tab N] [--workspace W] [--timeout 30s]", cmdWebNetwork},
		{"web devtools", "Toggle Web Inspector for the web tab", "[--tab N] [--workspace W] [--timeout 30s]", cmdWebDevTools},
		{"history search", "Search past agent sessions", "<query> [--agent A] [--cwd DIR | --here] [--since S] [--branch B] [--role user|assistant|tool] [--limit N]", cmdHistorySearch},
		{"history list", "List recent sessions", "[--agent A] [--cwd DIR | --here] [--since S] [--branch B] [--limit N]", cmdHistoryList},
		{"history brief", "Summarize recent sessions in the current directory", "[--cwd DIR]", cmdHistoryBrief},
		{"history show", "Print a session's messages", "<session> [--tail N] [--tools]", cmdHistoryShow},
		{"history read", "Read a bounded range of a session's messages", "<session> [--path P] (--around SEQ [--before N] [--after N] | --from SEQ --to SEQ) [--tools]", cmdHistoryRead},
		{"history resume", "Continue a past session in a new posse terminal", "<session> [--workspace W]", cmdHistoryResume},
		{"history trash", "Move a past session's files to Trash", "<session> --path P", cmdHistoryTrash},
		{"history index", "Update the session history index now", "[--rebuild]", cmdHistoryIndex},
		{"mobile pair", "Show a QR code to pair Posse Mobile with this computer", "[--new] [--address HOST[:PORT]|URL]", cmdMobilePair},
		{"mobile devices", "List paired phones", "", cmdMobileDevices},
		{"mobile rm", "Unpair a phone", "<device>", cmdMobileRm},
		{"lark profiles", "List lark-cli app profiles on this Mac", "", cmdLarkProfiles},
		{"lark doctor", "Check Node, lark-cli, profiles, user scopes and stop-slop readiness", "[--profile P] [--style-path FILE]", cmdLarkDoctor},
		{"lark setup", "Guided personal Feishu (user) profile import and OAuth login (reads App Secret securely via prompt/stdin)", "[--profile P] [--app-id ID] [--brand feishu|lark] [--snippet FILE|-] [--rotate] [--strict-user] [--no-auth] [--no-qr]", cmdLarkSetup},
		{"lark test-card", "Send a verification card via a running Bot gateway to confirm card.action.trigger callback", "<app>", cmdLarkTestCard},
		{"lark list", "List configured Feishu apps and connection status", "", cmdLarkList},
		{"lark status", "Show Feishu gateway runtime status", "", cmdLarkStatus},
		{"lark add", "Add or update a Feishu app binding", "--profile P [--id ID] [--name N] [--identity bot|user] [--poll-interval SEC] [--workspace W] [--agent A] [--permission ask|skip] [--trigger self|allowlist|group] [--bot B] [--discussion KEY] [--trusted-script PATH]... [--read-only-host HOST]...", cmdLarkAdd},
		{"lark edit", "Update fields of an existing Feishu app binding", "<app> [--name N] [--profile P] [--identity bot|user] [--poll-interval SEC] [--workspace W] [--agent A] [--permission ask|skip] [--trigger self|allowlist|group] [--bot B] [--ext-dm-bot B] [--discussion KEY] [--trusted-script PATH]... [--read-only-host HOST]...", cmdLarkEdit},
		{"lark enable", "Enable a Feishu app", "<app>", cmdLarkToggle(true)},
		{"lark disable", "Disable a Feishu app", "<app>", cmdLarkToggle(false)},
		{"lark rm", "Remove a Feishu app configuration", "<app>", cmdLarkRemove},
		{"lark chat list", "List per-chat routing bindings of a Feishu app", "<app> [--joined]", cmdLarkChatList},
		{"lark chat set", "Create or update a per-chat routing binding", "<app> <chatId> [--chat-type group|p2p] [--name N] [--bot B] [--discussion KEY] [--workspace W] [--trigger self|allowlist|group] [--max-permission readonly|ask|skip] [--min-sandbox readonly|workspace|host|default] [--group-context N] [--no-mention true|false] [--reply-trigger mention_only|mention_or_reply|all] [--outbound draft|auto] [--prefix STR] [--style-path PATH] [--stop-slop true|false] [--stop-slop-retry N] [--loop-limit N]", cmdLarkChatSet},
		{"lark chat rm", "Remove a per-chat routing binding", "<app> <chatId>", cmdLarkChatRemove},
		{"lark chat senders", "List senders/members in a Feishu chat", "<app> <chatId>", cmdLarkChatSenders},
		{"lark drafts", "List user-mode Feishu reply drafts awaiting review", "[--app ID] [--chat ID] [--all]", cmdLarkDrafts},
		{"lark draft approve", "Approve and send a user-mode Feishu draft", "<draftId> [--text STR] [--force]", cmdLarkDraftApprove},
		{"lark draft skip", "Skip a user-mode Feishu draft without sending", "<draftId>", cmdLarkDraftSkip},
		{"lark resume", "Reset user-mode loop guard for a Feishu group", "<app> <chatId>", cmdLarkResume},
		{"lark style", "Inspect chat-style.md, stop-slop CLI and stop-slop-zh skill readiness", "[--path FILE]", cmdLarkStyle},
		{"lark style init", "Create an empty chat-style.md skeleton if not present", "", cmdLarkStyleInit},
		{"lark style install-checker", "Download and install stop-slop with SHA-256 checksum verification", "", cmdLarkStyleInstallChecker},
		{"lark style sample", "Sample redacted human replies from a personal Feishu connection for stop-slop-zh learning", "<app> [--chat ID]... [--limit N] [--prompt]", cmdLarkStyleSample},
		{"lark task-agent set", "Configure native Feishu Task Agent entry for a Feishu app", "<app> [--enable true|false] [--bot B] [--workspace W] [--trust owner_only|allowlist] [--allow-user OU]... [--max-permission readonly|ask] [--min-sandbox readonly|workspace|default] [--owner-bypass true|false] [--ack-comment true|false] [--sync-steps true|false] [--allow-file-delivery true|false]", cmdLarkTaskAgentSet},
		{"lark task-agent register", "Register a Feishu app as a Task Agent in Feishu sidebar", "<app>", cmdLarkTaskAgentRegister},
		{"lark task-agent unregister", "Unregister a Feishu app from Feishu Task Agent sidebar", "<app>", cmdLarkTaskAgentUnregister},
		{"mobile relay", "Relay for phones outside the LAN: check it, use an invite code, stop using it, or (admin) invite someone", "[set <code> | clear | invite <name>]", cmdMobileRelay},
		{"mobile tailscale", "Built-in Tailscale node: check status, turn on/off, trigger browser login, reset identity, or list peers", "[on [--hostname H] [--control-url URL] [--auth-key KEY] [--disable-bind-interface] | off | login | reset | peers [--same-user]]", cmdMobileTailscale},
		{"mobile tailscale peers", "List peers seen by Posse's built-in Tailscale node", "[--same-user]", cmdMobileTailscalePeers},
		{"usage", "Show plan usage of Claude, Codex, Grok and Antigravity (updated as they run)", "", cmdUsage},
		{"usage set", "Enable or disable plan usage tracking and online provider queries", "[--enable|--disable] [--grok-cloud true|false] [--codex true|false]", cmdUsageSet},
		{"usage refresh", "Refresh plan usage from providers now", "[--agent codex] [--no-force]", cmdUsageRefresh},
		{"usage report", "Forward a Claude statusLine input to Posse (for your own statusLine script)", "< statusline.json", cmdUsageReport},
		{"hook", "Report an agent hook event (used by agent hooks)", "<agent> <event> < payload.json", cmdHook},
		{"statusline", "Claude statusLine injected by Posse: forwards plan usage, then runs your own statusLine and prints its output", "< statusline.json", cmdStatusline},
		{"statusline antigravity", "Forward an Antigravity status line to Posse and print the user status line", "[-- COMMAND] < statusline.json", cmdAntigravityStatusline},
		{"agent models", "List available models for an agent", "<agent> [--refresh]", cmdAgentModels},
		{"agent guide", "Print progressive agent operability guides by topic", "[<topic>]", cmdGuide},
		{"agent permission list", "List pending (and optionally recently resolved) tool permission holds (Claude/Antigravity only)", "[--terminal T] [--resolved]", cmdPermissionList},
		{"agent permission allow", "Approve a pending tool permission hold (human-only; rejected from agent terminals)", "<permId> [--session]", cmdPermissionDecide(true)},
		{"agent permission deny", "Deny a pending tool permission hold (human-only; rejected from agent terminals)", "<permId>", cmdPermissionDecide(false)},
		{"agent skill list", "List skills visible to installed agents", "[--dir D] [--agent A]", cmdSkillList},
		{"agent skill posse-status", "Show installation status of built-in Posse skills", "", cmdSkillPosseStatus},
		{"agent skill posse-install", "Install or update built-in Posse skills into user skill directories", "[--name N]... [--claude|--no-claude]", cmdSkillPosseInstall},
		{"agent mcp list", "List configured MCP servers across agents (read-only)", "[--dir D]", cmdAgentMCPList},
		{"agent memory list", "List agent memory entries for the workspace", "[--dir D]", cmdAgentMemoryList},
		{"agent memory read", "Read an agent memory entry by path or ID", "<path|id> [--dir D]", cmdAgentMemoryRead},
		{"agent memory create", "Create a new Claude or Grok memory file", "--agent claude|grok --slug S [--dir D] [--type feedback|project|user|reference] [--desc D]", cmdAgentMemoryCreate},
		{"agent instructions list", "List agent instruction and rule files for the workspace", "[--dir D]", cmdAgentInstructionsList},
		{"agent instructions read", "Read an agent instruction file from the scanned catalog", "<path|name> [--dir D]", cmdAgentInstructionsRead},
		{"agent instructions create", "Create an agent instruction or rule file from a template", "--kind KIND [--dir D] [--rule NAME]", cmdAgentInstructionsCreate},
		{"agent exec", "Run claude, codex, grok, agy or opencode with the hooks and permission mode Posse injects (used by the shims in $POSSE_HOME/bin)", "<command> -- [args...]", cmdAgentExec},
		{"sandbox exec", "Run a command inside Posse's built-in read-only OS sandbox (offline or allowlisted egress)", "[--net=none|egress] [--timeout=10m] [--] <command> [args...]", cmdSandboxExec},
		{"plugin init", "Scaffold a new custom plugin or script", "<id> [--template theme|script|cli] [--dir DIR]", cmdPluginInit},
		{"plugin link", "Link a local plugin directory for development", "<dir>", cmdPluginLink},
		{"plugin install", "Install an official plugin, local directory, or archive", "<id | dir | archive> [--sha256 HASH]", cmdPluginInstall},
		{"plugin update", "Check or update installed official plugins", "[id] [--check]", cmdPluginUpdate},
		{"plugin list", "List installed plugins and official catalog", "", cmdPluginList},
		{"plugin enable", "Enable an installed plugin and sync its skills", "<id>", cmdPluginSetEnabled(true)},
		{"plugin disable", "Disable an installed plugin and stop its process", "<id>", cmdPluginSetEnabled(false)},
		{"plugin remove", "Uninstall a plugin (--purge also removes data)", "<id> [--purge]", cmdPluginRemove},
		{"plugin reload", "Reload plugin manifests and restart a plugin if named", "[id]", cmdPluginReload},
		{"plugin dump", "Print resolved plugin settings and their sources", "[id]", cmdPluginDump},
		{"plugin config get", "Show resolved settings for a plugin", "<id>", cmdPluginConfigGet},
		{"plugin config set", "Update plugin settings (merges with existing settings; last write wins)", "<id> <key=value>...", cmdPluginConfigSet},
		{"plugin devices", "List devices reported by device-provider plugins", "", cmdPluginDevices},
		{"plugin device", "Invoke a device action on a device-provider plugin", "<pluginId> <method> [--payload JSON]", cmdPluginDevice},
		{"plugin doctor", "Validate installed plugins, themes, and executables", "", cmdPluginDoctor},
		{"plugin logs", "Show recent stdout/stderr logs for a plugin", "<id> [--lines 100]", cmdPluginLogs},
		{"theme list", "List built-in and plugin color themes with the active selection", "", cmdThemeList},
		{"theme set", "Update the active color theme, appearance, material, density, or Claude sync", "[id|family] [--mode system|light|dark] [--light ID] [--dark ID] [--accent HEX|none] [--material solid|glass|native] [--density compact|comfortable] [--inactive-dim true|false] [--sync-claude true|false] [--force-sync-claude]", cmdThemeSet},
		{"theme import", "Import a Ghostty, iTerm2, VS Code, or Posse theme file as a local plugin", "<file> [--name NAME] [--apply]", cmdThemeImport},
		{"theme export", "Export a built-in, custom, or active color theme as Posse JSON", "[id|family|active] [--out FILE] [--appearance light|dark]", cmdThemeExport},
		{"run", "Run a single-file script from $POSSE_HOME/scripts", "[script] [args...]", cmdRunScript},
		{"version", "Print the version", "", cmdVersion},
	}
}

func Main(args []string) int {
	e := &env{out: os.Stdout, errOut: os.Stderr}
	e.home = daemon.ResolveHome(os.Getenv("POSSE_HOME"))
	e.socket = daemon.SocketPath(e.home)

	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			// -- 后面是交给别的程序的参数（agent exec、terminal create），里面的 --json/--host 不是给 posse 的
			rest = append(rest, args[i:]...)
			break
		}
		if a == "--json" {
			e.json = true
			continue
		}
		if a == "--host" {
			if i+1 >= len(args) {
				return e.fail(errors.New("flag --host needs a value"))
			}
			i++
			e.host = strings.TrimSpace(args[i])
			continue
		}
		if v, ok := strings.CutPrefix(a, "--host="); ok {
			e.host = strings.TrimSpace(v)
			continue
		}
		rest = append(rest, a)
	}
	// 从 Posse.app 启动时没有参数（旧版 macOS 会带 -psn_ 参数），直接打开窗口
	if (len(rest) == 0 || strings.HasPrefix(rest[0], "-psn_")) && inAppBundle() {
		rest = []string{"app"}
	}
	if len(rest) == 0 || rest[0] == "help" || rest[0] == "-h" || rest[0] == "--help" {
		usage(e.out)
		return 0
	}
	cmd, cargs := lookup(rest)
	if cmd == nil {
		if target, ok := implicitOpenArgs(rest); ok {
			cmd, cargs = lookupOpenCommand(), target
		} else if !hasBuiltinPrefix(rest[0]) {
			if handled, code := e.tryPluginCLI(rest); handled {
				return code
			}
			if target, ok := existingPathOpenArgs(rest); ok {
				cmd, cargs = lookupOpenCommand(), target
			}
		}
		if cmd == nil {
			fmt.Fprintf(e.errOut, "posse: unknown command %q\n\n", strings.Join(rest, " "))
			usage(e.errOut)
			return 2
		}
	}
	// agent 常先试 --help 看用法；posse run <script> --help 与 posse sandbox exec <cmd> --help 交给子命令自身处理
	if wantsHelp(cargs) && ((cmd.name != "run" && cmd.name != "sandbox exec") || len(cargs) == 0 || strings.HasPrefix(cargs[0], "-")) {
		fmt.Fprintf(e.out, "Usage: posse %s\n\n%s\n", cmd.usage(), cmd.summary)
		return 0
	}
	if guardsDailyHome(cmd.name) {
		if err := daemon.CheckDailyHomeGuard(cmd.name, e.home); err != nil {
			return e.fail(err)
		}
	}
	if e.host != "" && !allowsRemoteHost(cmd.name) {
		return e.fail(fmt.Errorf("command %q does not support --host (local-only)", cmd.name))
	}
	if err := cmd.run(e, cargs); err != nil {
		return e.fail(err)
	}
	return 0
}

// allowsRemoteHost 列出允许经 --host 走本机 daemon host.call 代理（受 desktop.call 白名单约束）的命令。
func allowsRemoteHost(name string) bool {
	switch name {
	case "daemon status", "daemon memory", "daemon awake",
		"direct status",
		"project add", "project list", "project set", "project trust-setup", "project rm", "project reorder",
		"workspace create", "workspace list", "workspace show", "workspace relocate", "workspace rm", "workspace diff", "workspace merge",
		"trace list", "trace forget",
		"terminal create", "terminal list", "terminal show", "terminal read", "terminal wait", "terminal rename", "terminal pin", "terminal unpin", "terminal park", "terminal resume", "terminal restart", "terminal clear", "terminal seen", "terminal cheatsheet", "terminal snapshots", "terminal undo", "terminal redo", "terminal close",
		"task start", "task list", "task show", "task reply", "task send", "task close", "task clear",
		"schedule list", "schedule show", "schedule create", "schedule update", "schedule reorder", "schedule export", "schedule import", "schedule enable", "schedule disable", "schedule run", "schedule cancel", "schedule runs", "schedule rm", "schedule lark-targets", "schedule mark-read",
		"bot list", "bot show", "bot usage",
		"discussion list", "discussion show", "discussion search", "discussion trace", "discussion attachments",
		"profile",
		"snippets list",
		"history list", "history search", "history brief", "history show", "history read", "history index", "history resume", "history trash",
		"usage", "usage set", "usage refresh", "agent models",
		"mobile devices", "mobile rm",
		"plugin list", "plugin reload", "plugin devices", "plugin device",
		"desk status":
		return true
	default:
		return false
	}
}

// guardsDailyHome 列出非 .app 二进制不得直接对日常 ~/.posse 执行的高危命令。
func guardsDailyHome(name string) bool {
	switch name {
	case "app", "open", "daemon start", "daemon run", "daemon stop", "daemon handoff", "daemon prune-runtimes":
		return true
	}
	return false
}

// wantsHelp 报告参数里（"--" 之前）有没有 -h 或 --help。
func wantsHelp(args []string) bool {
	for _, a := range args {
		switch a {
		case "--":
			return false
		case "-h", "--help":
			return true
		}
	}
	return false
}

func lookup(args []string) (*command, []string) {
	if len(args) >= 3 {
		for i := range commands {
			if commands[i].name == args[0]+" "+args[1]+" "+args[2] {
				return &commands[i], args[3:]
			}
		}
	}
	if len(args) >= 2 {
		for i := range commands {
			if commands[i].name == args[0]+" "+args[1] {
				return &commands[i], args[2:]
			}
		}
	}
	for i := range commands {
		if commands[i].name == args[0] {
			return &commands[i], args[1:]
		}
	}
	return nil, nil
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "Usage: posse [--host <name|id>] <command> [options] [--json]")
	fmt.Fprintln(w)
	for _, c := range commands {
		if c.args == "" {
			fmt.Fprintf(w, "  %-18s %s\n", c.name, c.summary)
		} else {
			fmt.Fprintf(w, "  %-18s %s: %s\n", c.name, c.summary, c.usage())
		}
	}
	fmt.Fprintln(w, "\nEnvironment: POSSE_HOME (default ~/.posse). Inside posse terminals POSSE_TERMINAL_ID and POSSE_WORKSPACE_ID are set.")
	fmt.Fprintln(w, "Agents coordinating other agents: run `posse task guide` first. Driving web pages: `posse web guide`.")
}

func (e *env) fail(err error) int {
	var ec *exitCodeError
	if errors.As(err, &ec) {
		if !ec.silent && ec.err != nil {
			if e.json {
				b, _ := json.Marshal(map[string]any{"ok": false, "error": &rpc.Error{Code: "error", Message: ec.err.Error()}})
				fmt.Fprintln(e.out, string(b))
			} else {
				fmt.Fprintln(e.errOut, "posse:", ec.err)
			}
		}
		return ec.code
	}
	var re *rpc.Error
	isRPC := errors.As(err, &re)
	exitCode := 1
	if isRPC && re.Code == rpc.CodeTimeout {
		exitCode = 3
	}
	if e.json {
		if !isRPC {
			re = &rpc.Error{Code: "error", Message: err.Error()}
		}
		errObj := map[string]any{
			"code":    re.Code,
			"message": re.Message,
		}
		payload := map[string]any{"ok": false, "error": errObj}
		if len(re.Data) > 0 {
			errObj["data"] = json.RawMessage(re.Data)
			var extra map[string]any
			if json.Unmarshal(re.Data, &extra) == nil {
				for _, k := range []string{"phase", "effect", "retryable", "reason", "candidates", "steps", "completedSteps", "failedStep"} {
					if v, ok := extra[k]; ok {
						errObj[k] = v
					}
				}
				if eff, _ := extra["effect"].(string); eff == "unknown" && re.Code == rpc.CodeOutcomeUnknown {
					payload["outcome_unknown"] = true
					payload["retry_safe"] = false
				}
			}
		}
		b, _ := json.Marshal(payload)
		fmt.Fprintln(e.out, string(b))
		return exitCode
	}
	if isRPC && re.Code != "" {
		fmt.Fprintf(e.errOut, "posse: [%s] %s\n", re.Code, re.Message)
	} else {
		fmt.Fprintln(e.errOut, "posse:", err)
	}
	return exitCode
}

// call 发起 RPC，必要时先拉起常驻进程；指定 --host 时经本机 daemon 的 host.call 代理到远端；Ctrl-C 会中断等待中的请求。
func (e *env) call(method string, params, out any) error {
	if err := e.ensureDaemon(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if e.host != "" {
		return rpc.Call(ctx, e.socket, "host.call", map[string]any{
			"host":   e.host,
			"method": method,
			"params": params,
			"caller": os.Getenv("POSSE_TERMINAL_ID"),
		}, out)
	}
	return rpc.Call(ctx, e.socket, method, params, out)
}

func (e *env) daemonUp() bool { return e.client().Up() }

func (e *env) ensureDaemon() error { return e.client().EnsureDaemon() }

func (e *env) client() *client.Client { return &client.Client{Home: e.home, Socket: e.socket} }

// emit 在 --json 时原样输出结果，否则调用 human 打印。
func (e *env) emit(v any, human func()) error {
	if e.json {
		b, err := json.Marshal(map[string]any{"ok": true, "result": v})
		if err != nil {
			return err
		}
		fmt.Fprintln(e.out, string(b))
		return nil
	}
	human()
	return nil
}

// parse 允许旗标和位置参数交错出现；"--" 之后的全部视为位置参数。
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			pos = append(pos, a)
			continue
		}
		name := strings.TrimLeft(a, "-")
		name, _, hasValue := strings.Cut(name, "=")
		f := fs.Lookup(name)
		if f == nil {
			return nil, fmt.Errorf("unknown flag %s", a)
		}
		flags = append(flags, a)
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); (ok && bf.IsBoolFlag()) || hasValue {
			continue
		}
		if i+1 >= len(args) {
			return nil, fmt.Errorf("flag %s needs a value", a)
		}
		i++
		flags = append(flags, args[i])
	}
	if err := fs.Parse(flags); err != nil {
		return nil, err
	}
	return pos, nil
}

// need 校验位置参数个数，不足时按命令表里的用法报错。
func need(pos []string, n int, name string) error {
	if len(pos) >= n {
		return nil
	}
	usage := name
	for _, c := range commands {
		if c.name == name {
			usage = c.usage()
			break
		}
	}
	return fmt.Errorf("usage: posse %s", usage)
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// inAppBundle 报告是不是从 Posse.app 启动。常驻进程的副本只在系统拉起时算（父进程是 launchd，
// 系统按包 ID 激活可能选中副本）：终端里敲 posse 走的是副本，不该开窗口。
func inAppBundle() bool {
	exe, err := os.Executable()
	if err != nil || !strings.Contains(exe, ".app/Contents/MacOS/") {
		return false
	}
	root := spawn.RuntimeRoot()
	return root == "" || !strings.HasPrefix(exe, root+string(filepath.Separator)) || os.Getppid() == 1
}
