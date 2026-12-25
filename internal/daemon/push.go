package daemon

import (
	"bytes"
	"context"
	"os/exec"
	"regexp"
	"strconv"
	"time"

	"posse/internal/agent"
	"posse/internal/mobile"
	"posse/internal/store"
)

// 手机推送的触发（详见 docs/features/mobile.md）：agent 进入等你处理，或从工作中停下、记成没看。
// 先等 pushDelay 再看一次：桌面窗口看着时下一帧就报看过，等待也常常一两秒就被处理掉。
const (
	pushDelay = 4 * time.Second
	// pushGap 是同一个终端两次推送的最短间隔：连着几个权限确认时只推第一次
	pushGap = 30 * time.Second
	// macActiveWithin 是多久内 Mac 有过键鼠输入算有人在用：桌面通知就够了，不推手机
	macActiveWithin = 60 * time.Second
)

func (d *Daemon) schedulePush(s *session, prev, next string) {
	if d.mobile == nil || s.agentName() == "" {
		return
	}
	if kind := pushKind(prev, next, s.isUnread()); kind != "" {
		// 仅当本回合仍归属定时任务（或对应定时 run 仍活跃/未读）时跳过终端 PushDone，改由定时收件箱统一推送；
		// 用户接手该终端继续人工对话后恢复常规手机完成推送，权限等待（PushWaiting）始终保留实时提醒。
		if kind == mobile.PushDone && d.isScheduleOwnedPush(s) {
			return
		}
		time.AfterFunc(pushDelay, func() { d.firePush(s, kind) })
	}
}

func (d *Daemon) isScheduleOwnedPush(s *session) bool {
	if s == nil {
		return false
	}
	if s.isSchedTurnOwned() {
		return true
	}
	if d.store == nil || s.ID == "" {
		return false
	}
	_, run, err := d.store.ScheduleByWorker(s.ID)
	if err != nil {
		return false
	}
	return store.ScheduleRunActive(run.Status) || run.Unread
}

// scheduleMobilePush 延迟 pushDelay 后复核定时运行仍未读且 Mac 无人操作，通过定时专用通道推送到手机。
func (d *Daemon) scheduleMobilePush(sc store.Schedule, run store.ScheduleRun) {
	if d.mobile == nil || !sc.NotifyMobile || !run.Unread {
		return
	}
	time.AfterFunc(pushDelay, func() {
		d.fireSchedulePush(sc, run)
	})
}

func (d *Daemon) fireSchedulePush(sc store.Schedule, run store.ScheduleRun) {
	if d.mobile == nil || d.store == nil || !sc.NotifyMobile {
		return
	}
	fresh, err := d.store.ScheduleRun(run.ID)
	if err != nil || !fresh.Unread {
		return
	}
	if idle, ok := hidIdle(); ok && idle < macActiveWithin {
		return
	}
	projName := ""
	if proj, perr := d.store.FindProject(sc.ProjectID); perr == nil {
		projName = proj.Name
	}
	spaceName := ""
	worktree := ""
	wsID := fresh.WorkspaceID
	if wsID == "" {
		wsID = sc.WorkspaceID
	}
	if wsID != "" {
		if w, werr := d.store.Workspace(wsID); werr == nil {
			worktree = w.ID
			spaceName = w.Name
		}
	}
	termID := ""
	if fresh.TaskID != "" {
		if t, terr := d.store.Task(fresh.TaskID); terr == nil {
			termID = t.Worker
		}
	}
	extraBadge := 0
	if counts, cerr := d.store.UnreadScheduleCounts(); cerr == nil {
		if list, lerr := d.store.Schedules(); lerr == nil {
			for _, item := range list {
				if item.NotifyMobile {
					extraBadge += counts[item.ID]
				}
			}
		}
	}
	if extraBadge == 0 {
		extraBadge = 1
	}
	d.mobile.NotifySchedule(mobile.SchedulePush{
		ScheduleID: sc.ID,
		RunID:      fresh.ID,
		Title:      sc.Name,
		Summary:    fresh.Summary,
		Agent:      sc.Agent,
		Project:    projName,
		Space:      spaceName,
		Worktree:   worktree,
		Terminal:   termID,
		ExtraBadge: extraBadge,
	})
}

// pushKind 是这次状态变化该推哪一类，不推时为空。规则同桌面通知（noticeTitle）。
func pushKind(prev, next string, unread bool) string {
	switch {
	case prev == next:
		return ""
	case next == agent.StatusWaiting:
		return mobile.PushWaiting
	case next == agent.StatusIdle && prev == agent.StatusWorking && unread:
		return mobile.PushDone
	}
	return ""
}

func (d *Daemon) firePush(s *session, kind string) {
	if !s.Running() {
		return
	}
	st := s.Agent().Status
	if kind == mobile.PushWaiting && st != agent.StatusWaiting ||
		kind == mobile.PushDone && (st != agent.StatusIdle || !s.isUnread()) {
		return
	}
	if idle, ok := hidIdle(); ok && idle < macActiveWithin {
		return
	}
	// 先占住间隔再发，免得同一终端两次触发一起发出去；没发出去（手机看着、没配中转）就还回去，不吞掉下一次
	s.mu.Lock()
	prev := s.pushAt
	if time.Since(prev) < pushGap {
		s.mu.Unlock()
		return
	}
	s.pushAt = time.Now()
	s.mu.Unlock()
	if !d.mobile.Notify(s.ID, kind) {
		s.mu.Lock()
		s.pushAt = prev
		s.mu.Unlock()
	}
}

var hidIdleRe = regexp.MustCompile(`"HIDIdleTime" = (\d+)`)

// hidIdle 是 Mac 上次有键鼠输入到现在多久（IOHIDSystem 的 HIDIdleTime，纳秒）。读不到时 ok 为 false。
func hidIdle() (time.Duration, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-c", "IOHIDSystem", "-d", "4").Output()
	if err != nil {
		return 0, false
	}
	m := hidIdleRe.FindSubmatch(out)
	if m == nil {
		return 0, false
	}
	ns, err := strconv.ParseInt(string(bytes.TrimSpace(m[1])), 10, 64)
	if err != nil {
		return 0, false
	}
	return time.Duration(ns), true
}
