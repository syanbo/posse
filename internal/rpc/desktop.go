package rpc

import "encoding/json"

// DesktopIdentity 只在当前 daemon 的当前控制代次有效，不随交接保存。
type DesktopIdentity struct {
	ClientID   string `json:"clientId"`
	InstanceID string `json:"instanceId"`
	Epoch      uint64 `json:"epoch"`
}

type DesktopRequest struct {
	InstanceID string `json:"instanceId"`
	ClientID   string `json:"clientId"`
	Label      string `json:"label,omitempty"`
	Epoch      uint64 `json:"epoch"`
	// Automatic 只在新建本机窗口时使用；已有控制者时不抢占。
	Automatic bool `json:"automatic,omitempty"`
	// Concurrent 表示以多桌面并发会话接入，不抢占也不踢掉其他桌面端。
	Concurrent bool `json:"concurrent,omitempty"`
}

type DesktopState struct {
	InstanceID string `json:"instanceId"`
	Epoch      uint64 `json:"epoch"`
	Owner      string `json:"owner,omitempty"`
	Label      string `json:"label,omitempty"`
	ExpiresAt  int64  `json:"expiresAt,omitempty"`
	// Concurrent 表示 daemon 支持多桌面并发会话（desktop.concurrent.v1）。
	Concurrent bool `json:"concurrent,omitempty"`
}

func (s DesktopState) Identity(clientID string) DesktopIdentity {
	return DesktopIdentity{ClientID: clientID, InstanceID: s.InstanceID, Epoch: s.Epoch}
}

const (
	CodeReadOnly         = "read_only"
	CodeBusy             = "busy"
	CodeOutcomeUnknown   = "outcome_unknown"
	CodeHostUnreachable  = "host_unreachable"
	CodeHostAuthRequired = "host_auth_required"
	CodeMethodNotRemote  = "method_not_remote"
)

// DesktopMethod 只开放已核对的桌面入口；worker/hook 和终端输入仍走各自协议。
func DesktopMethod(method string) (write, allowed bool) {
	switch method {
	case "daemon.info", "daemon.status", "daemon.memory", "server.autostart.status", "mobile.devices", "relay.status", "tailscale.status", "project.list", "project.setup_info", "workspace.list", "workspace.show", "workspace.current", "workspace.diff", "usage.get", "agent.models",
		"terminal.list", "terminal.show", "terminal.read", "terminal.wait", "terminal.cheatsheet", "terminal.turnSnapshots", "task.list", "task.show", "schedule.list", "schedule.show", "schedule.runs", "schedule.exportPreview", "schedule.export", "schedule.larkTargets", "git.trace", "git.discover", "git.status", "git.branches", "git.file", "git.blobRange", "git.log", "git.commitFiles", "git.blame", "git.compare", "git.worktreeCompare", "git.pushPreview", "git.divergence", "git.remotesContaining",
		"trace.list", "snippets.list", "profile.get",
		"bot.list", "bot.get", "bot.detail", "bot.usage", "bot.memory.get", "bot.soul.get", "bot.chat.list",
		"discussion.list", "discussion.show", "discussion.search", "discussion.execution.trace", "discussion.attachments",
		"history.list", "history.search", "history.brief", "history.show", "history.read", "session.chat.page", "session.chat.pending", "session.chat.context", "session.chat.image", "session.tools", "media.list", "media.path", "files.entry", "files.version", "files.stat", "files.readDirs", "files.readRange", "files.resourceRange", "files.resourceVersion", "files.list", "files.search", "files.symbols", "files.definition",
		"plugin.list", "plugin.dump", "plugin.doctor", "plugin.scripts", "plugin.devices", "plugin.holds",
		"desk.status", "desk.watch.windows", "direct.identity", "wol.info":
		return false, true
	case "git.history", "git.integrate", "git.stash", "git.commit", "git.paths", "git.branch", "git.update", "git.push", "git.fetch", "chat.ensure", "project.add", "project.set", "project.trust_setup", "project.reorder", "project.rm", "workspace.create", "workspace.rm", "workspace.relocate", "workspace.merge", "trace.forget",
		"terminal.create", "terminal.clear", "terminal.copyKey", "terminal.rename", "terminal.pin", "terminal.park", "terminal.resume", "terminal.restart", "terminal.seen", "terminal.reclaimSize", "terminal.turnUndo", "terminal.turnRedo", "terminal.close",
		"session.chat.send", "session.chat.permission", "session.chat.queue.enqueue", "session.chat.queue.remove", "session.chat.queue.sendNow", "session.chat.queue.resume", "permission.decide",
		"task.start", "task.start_group", "task.reply", "task.send", "task.close", "task.clear", "schedule.create", "schedule.update", "schedule.reorder", "schedule.import", "schedule.delete", "schedule.run", "schedule.cancel", "schedule.markRead", "history.index", "history.resume", "history.trash", "files.save", "files.mkdir", "files.trash", "files.pasteImage", "files.pasteFile",
		"awake.set", "usage.set", "usage.refresh", "server.autostart.set", "mobile.pair", "mobile.rm",
		"plugin.reload", "plugin.enable", "plugin.disable", "plugin.stop", "plugin.setSettings", "plugin.reclaim", "plugin.setHold", "plugin.surfaceInput", "plugin.surfaceAction", "plugin.surfaceViewers", "plugin.deviceAction",
		"desk.openSettings", "desk.watch.punch", "desk.watch.display", "desk.watch.window", "desk.watch.fps", "desk.watch.resolution", "desk.watch.virtualDisplay", "desk.watch.matchMode", "desk.watch.restoreMode", "desk.watch.revealDrop",
		"wol.relay":
		return true, true
	default:
		return false, false
	}
}

// DesktopCall 的序号在同一控制代次内不可复用；参数仅在执行期间保留。
type DesktopCall struct {
	Desktop  DesktopIdentity `json:"desktop"`
	Sequence uint64          `json:"sequence"`
	Method   string          `json:"method"`
	Params   json.RawMessage `json:"params,omitempty"`
}

type DesktopOperationRef struct {
	Desktop  DesktopIdentity `json:"desktop"`
	Sequence uint64          `json:"sequence"`
}

// State 为 running、done 或 unknown；unknown 不能解释为从未执行。
type DesktopOperation struct {
	DesktopOperationRef
	Method     string          `json:"method,omitempty"`
	State      string          `json:"state"`
	StartedAt  int64           `json:"startedAt,omitempty"`
	FinishedAt int64           `json:"finishedAt,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      *Error          `json:"error,omitempty"`
}
