package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"posse/internal/rpc"
	"posse/internal/store"
)

type discWaitParams struct {
	Discussion string   `json:"discussion"`
	Executions []string `json:"executions,omitempty"`
	AfterSeq   int64    `json:"afterSeq,omitempty"`
	Until      string   `json:"until,omitempty"` // reply | question | permission | settled
	Root       string   `json:"root,omitempty"`
	TimeoutMs  int      `json:"timeoutMs,omitempty"`
}

type discWaitCursor struct {
	MsgSeq   int64            `json:"msgSeq"`
	Rev      int64            `json:"rev"`
	ExecRevs map[string]int64 `json:"execRevs,omitempty"`
}

type discWaitResult struct {
	Discussion  string              `json:"discussion"`
	Matched     string              `json:"matched"` // reply | question | permission | settled
	Messages    []store.DiscMessage `json:"messages,omitempty"`
	Executions  []store.Execution   `json:"executions,omitempty"`
	Permissions []PermRequest       `json:"permissions,omitempty"`
	Cursor      discWaitCursor      `json:"cursor"`
}

// discWait 以电平触发方式等待讨论中出现目标状态（新回复、新提问、挂起权限或执行链收敛），
// 每次循环先读当前快照再阻塞，避免 post 与 wait 之间漏事件，并支持 daemon 交接后按 cursor 幂等重发。
func (d *Daemon) discWait(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[discWaitParams](raw)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.Discussion) == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "discussion is required")
	}
	until := strings.ToLower(strings.TrimSpace(p.Until))
	if until == "" {
		if len(p.Executions) > 0 || strings.TrimSpace(p.Root) != "" {
			until = "settled"
		} else {
			until = "reply"
		}
	}
	switch until {
	case "reply", "question", "permission", "settled":
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "until must be reply, question, permission or settled")
	}
	rootID := strings.TrimSpace(p.Root)
	execSet := map[string]bool{}
	for _, id := range p.Executions {
		if id = strings.TrimSpace(id); id != "" {
			execSet[id] = true
		}
	}

	timeout := 10 * time.Minute
	if p.TimeoutMs > 0 {
		timeout = time.Duration(p.TimeoutMs) * time.Millisecond
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	for {
		// 必须在读快照之前获取通知通道，防止检查后、select 前的状态变更被漏掉
		changed := d.taskChanged()
		exiting := d.exitDone()

		disc, err := d.discussion(p.Discussion)
		if err != nil {
			return nil, err
		}
		allExecs, err := d.store.Executions(disc.Key)
		if err != nil {
			return nil, discError(err)
		}
		msgs, err := d.store.DiscMessagesAfter(disc.Key, p.AfterSeq, 200)
		if err != nil {
			return nil, discError(err)
		}
		members, err := d.store.Members(disc.Key)
		if err != nil {
			return nil, discError(err)
		}

		// 筛选关心的执行轮次
		var tracked []store.Execution
		switch {
		case rootID != "":
			for _, x := range allExecs {
				if x.ID == rootID || x.Root == rootID {
					tracked = append(tracked, x)
				}
			}
			if len(tracked) == 0 {
				return nil, rpc.Errorf(rpc.CodeNotFound, "execution %s not found in discussion %s", rootID, disc.Key)
			}
		case len(execSet) > 0:
			for _, x := range allExecs {
				if execSet[x.ID] {
					tracked = append(tracked, x)
				}
			}
			if len(tracked) == 0 {
				return nil, rpc.Errorf(rpc.CodeNotFound, "none of the specified executions exist in discussion %s", disc.Key)
			}
		default:
			tracked = allExecs
		}

		execRevs := make(map[string]int64, len(tracked))
		trackedWorkers := map[string]bool{}
		trackedExecIDs := map[string]bool{}
		for _, x := range tracked {
			execRevs[x.ID] = x.Rev
			trackedExecIDs[x.ID] = true
			if x.Worker != "" {
				trackedWorkers[x.Worker] = true
			}
		}
		// 若未限定具体 execution，则包含讨论下所有成员的 worker
		if rootID == "" && len(execSet) == 0 {
			for _, m := range members {
				if m.Worker != "" {
					trackedWorkers[m.Worker] = true
				}
			}
		} else {
			for _, m := range members {
				if m.Worker == "" {
					continue
				}
				for _, x := range tracked {
					if x.Member == m.ID {
						trackedWorkers[m.Worker] = true
						break
					}
				}
			}
		}

		pendingPerms := d.perms.PendingFor(trackedWorkers)
		var newReplies, newQuestions []store.DiscMessage
		for _, m := range msgs {
			if m.Seq <= p.AfterSeq {
				continue
			}
			if (rootID != "" || len(execSet) > 0) && m.Execution != "" && !trackedExecIDs[m.Execution] {
				continue
			}
			switch m.Kind {
			case store.DiscReply:
				newReplies = append(newReplies, m)
			case store.DiscQuestion:
				newQuestions = append(newQuestions, m)
			}
		}

		cursor := discWaitCursor{
			MsgSeq:   disc.MsgSeq,
			Rev:      disc.Rev,
			ExecRevs: execRevs,
		}

		matched := ""
		var matchMsgs []store.DiscMessage
		switch until {
		case "permission":
			if len(pendingPerms) > 0 {
				matched = "permission"
			}
		case "question":
			if len(newQuestions) > 0 {
				matched = "question"
				matchMsgs = newQuestions
			} else if slices.ContainsFunc(tracked, func(x store.Execution) bool { return x.State == store.ExecWaiting }) {
				matched = "question"
			}
		case "reply":
			switch {
			case len(newReplies) > 0:
				matched = "reply"
				matchMsgs = newReplies
			case len(newQuestions) > 0:
				matched = "question"
				matchMsgs = newQuestions
			case len(pendingPerms) > 0:
				matched = "permission"
			}
		case "settled":
			allTerminal := len(tracked) > 0
			hasWaiting := false
			for _, x := range tracked {
				if x.State == store.ExecWaiting {
					hasWaiting = true
				}
				if store.ExecActive(x.State) || store.ExecPending(x.State) {
					allTerminal = false
				}
			}
			switch {
			case len(tracked) == 0:
				matched = "settled"
			case allTerminal:
				matched = "settled"
				matchMsgs = newReplies
			case len(pendingPerms) > 0:
				matched = "permission"
			case len(newQuestions) > 0 || hasWaiting:
				matched = "question"
				matchMsgs = newQuestions
			}
		}

		if matched != "" {
			return discWaitResult{
				Discussion:  disc.Key,
				Matched:     matched,
				Messages:    matchMsgs,
				Executions:  tracked,
				Permissions: pendingPerms,
				Cursor:      cursor,
			}, nil
		}

		select {
		case <-changed:
		case <-exiting:
			return nil, rpc.Errorf(rpc.CodeRestarting, "daemon is shutting down; retry")
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			data, _ := json.Marshal(map[string]any{"cursor": cursor})
			return nil, &rpc.Error{
				Code:    rpc.CodeTimeout,
				Message: fmt.Sprintf("discussion wait timed out after %s (msgSeq=%d)", timeout, cursor.MsgSeq),
				Data:    data,
			}
		}
	}
}
