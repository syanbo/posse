package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"posse/internal/agent"
	"posse/internal/rpc"
)

// AgentConfigState 描述 $POSSE_HOME/agents.json 的全部全局配置与默认值。
type AgentConfigState struct {
	Permissions              string   `json:"permissions"`
	Disabled                 []string `json:"disabled"`
	Order                    []string `json:"order"`
	RestoreAll               bool     `json:"restoreAll"`
	HistoryRecall            bool     `json:"historyRecall"`
	InlineImages             bool     `json:"inlineImages"`
	ChatDir                  string   `json:"chatDir"`
	DefaultChatDir           string   `json:"defaultChatDir"`
	WorktreeDir              string   `json:"worktreeDir"`
	DefaultWorktreeDir       string   `json:"defaultWorktreeDir"`
	WorkerIdleMinutes        int      `json:"workerIdleMinutes"`
	DefaultWorkerIdleMinutes int      `json:"defaultWorkerIdleMinutes"`
}

type configSetParams struct {
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value,omitempty"`
	Reset  bool            `json:"reset,omitempty"`
	Caller string          `json:"caller,omitempty"`
}

func (d *Daemon) agentConfigState() AgentConfigState {
	disabled := agent.Disabled(d.cfg.Home)
	if disabled == nil {
		disabled = []string{}
	}
	order := agent.Order(d.cfg.Home)
	if len(order) == 0 {
		order = slices.Clone(agent.Known)
	}
	return AgentConfigState{
		Permissions:              agent.PermissionMode(d.cfg.Home),
		Disabled:                 disabled,
		Order:                    order,
		RestoreAll:               agent.RestoreAll(d.cfg.Home),
		HistoryRecall:            agent.HistoryRecall(d.cfg.Home),
		InlineImages:             agent.InlineImages(d.cfg.Home),
		ChatDir:                  agent.ChatDir(d.cfg.Home),
		DefaultChatDir:           agent.DefaultChatDir(),
		WorktreeDir:              agent.WorktreeDir(d.cfg.Home),
		DefaultWorktreeDir:       agent.DefaultWorktreeDir(d.cfg.Home),
		WorkerIdleMinutes:        agent.WorkerIdleMinutes(d.cfg.Home),
		DefaultWorkerIdleMinutes: int(agent.DefaultWorkerIdleTTL / (60 * 1e9)),
	}
}

func (d *Daemon) configGet(_ context.Context, _ json.RawMessage) (any, error) {
	return d.agentConfigState(), nil
}

// configSet 修改 $POSSE_HOME/agents.json 全局设置：
// 严格禁止托管终端子进程调用（PM-003 权限边界，防止 Agent 提权至 skip 或擅自打开历史回溯/改托管目录）。
func (d *Daemon) configSet(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "config.set"); err != nil {
		return nil, err
	}
	if err := d.userOnly(raw); err != nil {
		return nil, err
	}
	var p configSetParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	key := strings.ToLower(strings.TrimSpace(p.Key))
	if key == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "config key is required")
	}
	decodeString := func() (string, error) {
		var s string
		if err := json.Unmarshal(p.Value, &s); err != nil {
			return "", rpc.Errorf(rpc.CodeBadRequest, "config %q expects a string value", key)
		}
		return strings.TrimSpace(s), nil
	}
	decodeBool := func() (bool, error) {
		var b bool
		if err := json.Unmarshal(p.Value, &b); err == nil {
			return b, nil
		}
		var s string
		if err := json.Unmarshal(p.Value, &s); err == nil {
			if parsed, perr := strconv.ParseBool(strings.TrimSpace(s)); perr == nil {
				return parsed, nil
			}
		}
		return false, rpc.Errorf(rpc.CodeBadRequest, "config %q expects true or false", key)
	}
	decodeStringList := func() ([]string, error) {
		var list []string
		if err := json.Unmarshal(p.Value, &list); err == nil {
			out := make([]string, 0, len(list))
			for _, item := range list {
				if v := strings.TrimSpace(item); v != "" {
					out = append(out, v)
				}
			}
			return out, nil
		}
		var s string
		if err := json.Unmarshal(p.Value, &s); err == nil {
			s = strings.TrimSpace(s)
			if s == "" || strings.EqualFold(s, "none") {
				return nil, nil
			}
			var out []string
			for _, part := range strings.Split(s, ",") {
				if v := strings.TrimSpace(part); v != "" {
					out = append(out, v)
				}
			}
			return out, nil
		}
		return nil, rpc.Errorf(rpc.CodeBadRequest, "config %q expects a list or comma-separated string", key)
	}
	decodeInt := func() (int, error) {
		var n int
		if err := json.Unmarshal(p.Value, &n); err == nil {
			return n, nil
		}
		var s string
		if err := json.Unmarshal(p.Value, &s); err == nil {
			if parsed, perr := strconv.Atoi(strings.TrimSpace(s)); perr == nil {
				return parsed, nil
			}
		}
		return 0, rpc.Errorf(rpc.CodeBadRequest, "config %q expects an integer value", key)
	}

	var err error
	switch key {
	case "permissions":
		if p.Reset {
			err = agent.SetPermissionMode(d.cfg.Home, agent.PermissionSkip)
		} else {
			var v string
			if v, err = decodeString(); err != nil {
				return nil, err
			}
			v = strings.ToLower(v)
			if v != agent.PermissionAsk && v != agent.PermissionSkip {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "permissions must be %q or %q", agent.PermissionAsk, agent.PermissionSkip)
			}
			err = agent.SetPermissionMode(d.cfg.Home, v)
		}
	case "agents.disabled":
		if p.Reset {
			err = agent.SetDisabled(d.cfg.Home, nil)
		} else {
			var list []string
			if list, err = decodeStringList(); err != nil {
				return nil, err
			}
			err = agent.SetDisabled(d.cfg.Home, list)
		}
	case "agents.order":
		if p.Reset {
			err = agent.SetOrder(d.cfg.Home, nil)
		} else {
			var list []string
			if list, err = decodeStringList(); err != nil {
				return nil, err
			}
			for _, rawName := range list {
				n := agent.NormalizeName(rawName)
				if !slices.Contains(agent.Known, n) {
					return nil, rpc.Errorf(rpc.CodeBadRequest, "unknown agent %q (valid: %s)", rawName, strings.Join(agent.Known, ", "))
				}
			}
			err = agent.SetOrder(d.cfg.Home, list)
		}
	case "restore-all":
		if p.Reset {
			err = agent.SetRestoreAll(d.cfg.Home, false)
		} else {
			var b bool
			if b, err = decodeBool(); err != nil {
				return nil, err
			}
			err = agent.SetRestoreAll(d.cfg.Home, b)
		}
	case "history-recall":
		if p.Reset {
			err = agent.SetHistoryRecall(d.cfg.Home, false)
		} else {
			var b bool
			if b, err = decodeBool(); err != nil {
				return nil, err
			}
			err = agent.SetHistoryRecall(d.cfg.Home, b)
		}
	case "inline-images":
		if p.Reset {
			err = agent.SetInlineImages(d.cfg.Home, true)
		} else {
			var b bool
			if b, err = decodeBool(); err != nil {
				return nil, err
			}
			err = agent.SetInlineImages(d.cfg.Home, b)
		}
	case "chat-dir":
		if p.Reset {
			err = agent.SetChatDir(d.cfg.Home, "")
		} else {
			var v string
			if v, err = decodeString(); err != nil {
				return nil, err
			}
			if strings.EqualFold(v, "default") {
				v = ""
			}
			err = agent.SetChatDir(d.cfg.Home, v)
		}
	case "worktree-dir":
		if p.Reset {
			err = agent.SetWorktreeDir(d.cfg.Home, "")
		} else {
			var v string
			if v, err = decodeString(); err != nil {
				return nil, err
			}
			if strings.EqualFold(v, "default") {
				v = ""
			}
			err = agent.SetWorktreeDir(d.cfg.Home, v)
		}
	case "worker-idle-minutes":
		if p.Reset {
			err = agent.SetWorkerIdleMinutes(d.cfg.Home, nil)
		} else {
			var n int
			if n, err = decodeInt(); err != nil {
				return nil, err
			}
			if n < 0 {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "worker-idle-minutes must be >= 0")
			}
			err = agent.SetWorkerIdleMinutes(d.cfg.Home, &n)
		}
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unknown agent config key %q", key)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%s", fmt.Sprint(err))
	}
	return d.agentConfigState(), nil
}
