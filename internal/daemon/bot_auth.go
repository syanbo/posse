package daemon

import (
	"context"
	"slices"
	"strings"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/store"
)

// roleCallerInfo 是从内核对端 PID 与终端关联关系解析出的不可伪造调用方身份。
type roleCallerInfo struct {
	TerminalID  string
	BotID       string
	Trust       string // 当前活跃执行的不可变信任级别（owner | system | external）
	Permission  string // 调用方终端生效的权限上限（非空时派生子 worker 不得越过）
	Sandbox     string // 调用方终端生效的沙箱上限（非空时派生子 worker 不得越过）
	IsReadOnly  bool
	IsWorker    bool
	IsLark      bool
	IsSchedule  bool
	FromPeerPID bool
}

func tightenCallerPolicy(info *roleCallerInfo, perm, sandbox string) {
	if p := strings.ToLower(strings.TrimSpace(perm)); p != "" {
		if info.Permission == "" || callerPermRank(p) < callerPermRank(info.Permission) {
			info.Permission = p
		}
		if p == agent.PermissionReadOnly {
			info.IsReadOnly = true
		}
	}
	if s, ok := agent.NormalizeSandbox(sandbox); ok && s != "" {
		info.Sandbox = agent.CapSandbox(info.Sandbox, s)
	}
}

func callerPermRank(p string) int {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case agent.PermissionSkip:
		return 2
	case agent.PermissionAsk:
		return 1
	default:
		return 0
	}
}

func sessionCommandWorkspaceSandbox(cmd []string) bool {
	joined := strings.Join(cmd, " ")
	return strings.Contains(joined, "workspace-write") || strings.Contains(joined, "POSSE_SANDBOX=workspace")
}

// resolveRoleCaller 优先通过 Unix Socket 内核 peerPID 匹配所属运行中终端，再与调用方传入的 caller 交叉校验，
// 防止子进程通过伪造 POSSE_ROLE_ID 或 env -u POSSE_TERMINAL_ID 绕过只读边界。
func (d *Daemon) resolveRoleCaller(ctx context.Context, callerParam string) (roleCallerInfo, error) {
	var peerSess *session
	if peerPID, ok := rpc.PeerPID(ctx); ok && peerPID > 0 {
		for _, s := range d.sessionsIn("") {
			if s == nil || !s.Running() {
				continue
			}
			if root := s.Pid(); root > 0 && isDescendantOrSamePID(root, peerPID) {
				peerSess = s
				break
			}
		}
	}

	callerID := strings.TrimSpace(callerParam)
	if peerSess != nil {
		if callerID != "" && callerID != peerSess.ID {
			return roleCallerInfo{}, rpc.Errorf(rpc.CodeBadRequest, "caller terminal mismatch")
		}
		callerID = peerSess.ID
	}
	if callerID == "" {
		return roleCallerInfo{}, nil
	}

	info := roleCallerInfo{
		TerminalID:  callerID,
		FromPeerPID: peerSess != nil,
	}
	sess := peerSess
	if sess == nil {
		sess = d.liveSession(callerID)
	}
	if sess != nil {
		info.BotID = strings.TrimSpace(sess.BotID)
		if sess.taskWorker {
			info.IsWorker = true
		}
		if sessionCommandReadOnly(sess.Command) {
			info.IsReadOnly = true
		}
		if sessionCommandWorkspaceSandbox(sess.Command) {
			tightenCallerPolicy(&info, "", agent.SandboxWorkspace)
		}
	}

	if d.store != nil {
		if xs, err := d.store.ActiveExecutions(); err == nil {
			for _, x := range xs {
				if x.Worker == callerID {
					info.Trust = x.Trust
					break
				}
			}
		}
		if info.Trust == "" && callerID != "" {
			// 托管子任务终端不在 disc_executions 中，沿 task_origins / coordinator 链继承发起轮次的信任级别，防派生子终端逃逸外部 RPC 白名单。
			info.Trust = d.inheritWorkerTrust(callerID)
		}
		if d.store.IsLarkTerminal(callerID) {
			info.IsLark = true
			info.IsWorker = true
		}
		if sc, run, err := d.store.ScheduleByWorker(callerID); err == nil {
			isActiveReuse := sc.SessionMode == store.ScheduleSessionReuse && sc.SessionWorker == callerID
			if run.Status == store.ScheduleRunRunning || isActiveReuse {
				info.IsSchedule = true
				info.IsWorker = true
				if sc.BotID != "" {
					info.BotID = sc.BotID
				}
				if strings.EqualFold(sc.Permission, store.SchedulePermReadOnly) {
					info.IsReadOnly = true
				}
				tightenCallerPolicy(&info, sc.Permission, "")
			}
		}
		if m, err := d.store.MemberByWorker(callerID); err == nil {
			info.IsWorker = true
			if m.BotID != "" {
				info.BotID = m.BotID
			}
			if m.Permission == store.BotPermReadOnly {
				info.IsReadOnly = true
			}
			tightenCallerPolicy(&info, m.Permission, "")
		}
		if tasks, err := d.store.Tasks(store.TaskFilter{Worker: callerID}); err == nil && len(tasks) > 0 {
			info.IsWorker = true
			for i := len(tasks) - 1; i >= 0; i-- {
				t := tasks[i]
				if t.BotID != "" && info.BotID == "" {
					info.BotID = t.BotID
				}
				if t.Permission == store.BotPermReadOnly {
					info.IsReadOnly = true
				}
				tightenCallerPolicy(&info, t.Permission, t.Sandbox)
				if t.Status == store.TaskRunning {
					if t.BotID != "" {
						info.BotID = t.BotID
					}
					break
				}
			}
		}
		if info.BotID == "" {
			if term, err := d.store.TerminalResume(callerID); err == nil && term.BotID != "" {
				info.BotID = term.BotID
			}
		}
		if info.BotID != "" {
			if r, err := d.store.Bot(info.BotID); err == nil {
				if r.Permission == store.BotPermReadOnly {
					info.IsReadOnly = true
				}
				tightenCallerPolicy(&info, r.Permission, r.Sandbox)
			}
		}
	}
	if info.IsReadOnly {
		info.Permission = agent.PermissionReadOnly
		info.Sandbox = agent.SandboxReadOnly
	}
	return info, nil
}

// inheritWorkerTrust 沿 tasks / task_origins / coordinator 链向上追溯终端继承的信任级别（最多 4 层防环）。
func (d *Daemon) inheritWorkerTrust(workerID string) string {
	if d.store == nil || workerID == "" {
		return ""
	}
	visited := map[string]bool{}
	cur := workerID
	for depth := 0; depth < 4 && cur != "" && !visited[cur]; depth++ {
		visited[cur] = true
		if xs, err := d.store.ActiveExecutions(); err == nil {
			for _, x := range xs {
				if x.Worker == cur && x.Trust != "" {
					return x.Trust
				}
			}
		}
		tasks, err := d.store.Tasks(store.TaskFilter{Worker: cur})
		if err != nil || len(tasks) == 0 {
			return ""
		}
		// 优先检查正在运行的任务，否则取最近一条
		var picked store.Task
		found := false
		for i := len(tasks) - 1; i >= 0; i-- {
			if tasks[i].Status == store.TaskRunning {
				picked = tasks[i]
				found = true
				break
			}
		}
		if !found {
			picked = tasks[len(tasks)-1]
		}
		if origin, oerr := d.store.TaskOrigin(picked.ID); oerr == nil {
			if origin.Trust != "" {
				return origin.Trust
			}
			if origin.OriginExec != "" {
				if ox, xerr := d.store.Execution(origin.OriginExec); xerr == nil && ox.Trust != "" {
					return ox.Trust
				}
			}
			// 托管子任务找不到原执行时保守按外部信任处理，防止误放行
			return store.TrustExternal
		}
		cur = strings.TrimSpace(picked.Coordinator)
	}
	return ""
}

// resolveAuthoritativeCaller 解析权威调用终端 ID（优先内核 peerPID），并在外部调用方缺少终端身份时拒绝。
func (d *Daemon) resolveAuthoritativeCaller(ctx context.Context, callerParam string) (string, roleCallerInfo, error) {
	info, err := d.resolveRoleCaller(ctx, callerParam)
	if err != nil {
		return "", roleCallerInfo{}, err
	}
	caller := info.TerminalID
	if caller == "" {
		caller = strings.TrimSpace(callerParam)
	}
	if info.Trust == store.TrustExternal && caller == "" {
		return "", info, rpc.Errorf(rpc.CodePermissionDenied, "external caller requires verified terminal identity")
	}
	return caller, info, nil
}

func sessionCommandReadOnly(cmd []string) bool {
	if len(cmd) == 0 {
		return false
	}
	for i := 0; i < len(cmd); i++ {
		a := cmd[i]
		if (a == "-s" || a == "--sandbox") && i+1 < len(cmd) && cmd[i+1] == "read-only" {
			return true
		}
		if a == "--sandbox=read-only" || a == "-s=read-only" {
			return true
		}
	}
	return slices.Contains(cmd, "POSSE_READONLY=1")
}

// rejectReadOnlyRoleMutation 阻止只读会话（含绕过 PreToolUse 直连 possed.sock 的 Codex 只读沙箱）修改或删除全局角色/小队/SOUL。
func (d *Daemon) rejectReadOnlyRoleMutation(ctx context.Context, callerParam string) error {
	info, err := d.resolveRoleCaller(ctx, callerParam)
	if err != nil {
		return err
	}
	if info.IsReadOnly {
		return rpc.Errorf(rpc.CodeConflict, "read-only session cannot modify roles or squads")
	}
	return nil
}

// resolveRoleForSelfOrParams 在 --self 模式下严格按调用终端反查权威 BotID（绝不信任客户端环境变量），否则按常规 id/role 查找。
func (d *Daemon) resolveRoleForSelfOrParams(ctx context.Context, id, sel string, selfFlag bool, callerParam string) (store.Bot, roleCallerInfo, error) {
	info, err := d.resolveRoleCaller(ctx, callerParam)
	if err != nil {
		return store.Bot{}, roleCallerInfo{}, err
	}
	if selfFlag {
		if strings.TrimSpace(id) != "" || strings.TrimSpace(sel) != "" {
			return store.Bot{}, info, rpc.Errorf(rpc.CodeBadRequest, "cannot combine --self with explicit role")
		}
		if info.BotID == "" {
			return store.Bot{}, info, rpc.Errorf(rpc.CodeBadRequest, "current terminal is not bound to a role")
		}
		r, rerr := d.resolveRoleByParams(info.BotID, "")
		return r, info, rerr
	}
	r, rerr := d.resolveRoleByParams(id, sel)
	return r, info, rerr
}

// externalCallerAllowedRPCMethods 是外部触发轮次（trust=external）在 daemon 侧允许调用的最小 RPC 白名单（默认拒绝其余全部 RPC）。
// 通过 Unix Socket 内核 peerPID 反查终端与活跃执行信任级别，即使子进程清空所有 POSSE_* 环境变量也无法绕过。
var externalCallerAllowedRPCMethods = map[string]bool{
	"hook.event":             true,
	"hook.permission.hold":   true,
	"statusline.antigravity": true,
	"usage.report":           true,
	"discussion.read":        true,
	"discussion.ack":         true,
	"discussion.pending":     true,
	"discussion.summarize":   true,
	"discussion.mention":     true,
	"task.done":              true,
	"task.ask":               true,
	"task.check":             true,
	"task.show":              true,
	"task.list":              true,
	"task.inbox":             true,
	"task.start":             true,
	"bot.get":                true,
	"role.get":               true,
	"bot.soul.get":           true,
	"role.soul.get":          true,
	"bot.memory.get":         true,
	"role.memory.get":        true,
	"workspace.current":      true,
	"daemon.status":          true,
	"version":                true,
	// plugin.cliExec 进入 handler 后由 authorizePluginCLIExec 按机器人 allowedPlugins 精确鉴权，其余 plugin.* 管理接口仍一律拒绝。
	"plugin.cliExec": true,
}

// authorizeExternalCallerRPC 在 RPC 分发前按内核 peerPID 校验外部轮次的最小方法白名单：
// 只要对端进程属于正在执行 trust=external 轮次的托管终端，非白名单方法（如 history.*、project.*、lark.*、跨讨论列表、流式接管等）一律硬拒绝。
func (d *Daemon) authorizeExternalCallerRPC(ctx context.Context, method string, stream bool) error {
	info, err := d.resolveRoleCaller(ctx, "")
	if err != nil {
		return err
	}
	if !info.FromPeerPID || info.Trust != store.TrustExternal {
		return nil
	}
	if stream || !externalCallerAllowedRPCMethods[method] {
		return rpc.Errorf(rpc.CodePermissionDenied, "RPC method %q is not allowed for external caller sessions", method)
	}
	return nil
}

// authorizePluginCLIExec 在 plugin.cliExec 入口按内核 peerPID 校验外部触发与只读机器人的插件白名单：
// 1. 宿主手动终端或非只读内部会话沿用原行为直接放行；
// 2. trust=external 或只读终端必须绑定具体机器人，且目标 pluginID 显式命中该机器人的 AllowedPlugins 白名单，否则硬拒绝。
func (d *Daemon) authorizePluginCLIExec(ctx context.Context, pluginID string) error {
	info, err := d.resolveRoleCaller(ctx, "")
	if err != nil {
		return err
	}
	if info.Trust != store.TrustExternal && !info.IsReadOnly {
		return nil
	}
	pluginID = strings.TrimSpace(pluginID)
	if pluginID == "" || info.BotID == "" || d.store == nil {
		return rpc.Errorf(rpc.CodePermissionDenied, "plugin %q is not allowed for restricted or external caller sessions", pluginID)
	}
	bot, err := d.store.Bot(info.BotID)
	if err != nil {
		return rpc.Errorf(rpc.CodePermissionDenied, "plugin %q is not allowed for bot %q", pluginID, info.BotID)
	}
	if !agent.IsAllowedPluginID(pluginID, bot.AllowedPlugins) {
		return rpc.Errorf(rpc.CodePermissionDenied, "plugin %q is not in bot %q allowedPlugins", pluginID, bot.ID)
	}
	return nil
}

// authorizeRoleMemoryWrite 校验角色记忆写权限：
// 1. 外部触发轮次（trust=external，无论 readonly/ask/skip）一律硬拒绝修改全局共享角色记忆，防跨用户投毒；
// 2. 只读会话仅允许非飞书/非定时的交互会话对自身角色执行受限长度的 --append。
func (d *Daemon) authorizeRoleMemoryWrite(info roleCallerInfo, selfFlag bool, target store.Bot, mode, content string) error {
	if info.Trust == store.TrustExternal {
		return rpc.Errorf(rpc.CodePermissionDenied, "external caller session cannot write shared role memory")
	}
	if !info.IsReadOnly {
		return nil
	}
	if info.IsLark || info.IsSchedule {
		return rpc.Errorf(rpc.CodeConflict, "read-only background or channel session cannot write role memory")
	}
	if !selfFlag || info.BotID == "" || target.ID != info.BotID || mode != "append" {
		return rpc.Errorf(rpc.CodeConflict, "read-only session can only append to its own role memory")
	}
	norm := normalizeRoleText(content)
	if norm == "" {
		return rpc.Errorf(rpc.CodeBadRequest, "append text is required")
	}
	if len(norm) > maxRoleReadOnlyAppendBytes {
		return rpc.Errorf(rpc.CodeBadRequest, "append text is too long")
	}
	return nil
}
