package app

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/locales"
)

// applyTasks 在主线程更新任务列表，重建 worker 与派发方的索引（供侧栏子会话树、标签名和定时运行关联使用）。
func (a *app) applyTasks(ts []taskInfo) {
	a.tasks = ts
	a.indexTasks()
}

func (a *app) task(id string) *taskInfo {
	for i := range a.tasks {
		if a.tasks[i].ID == id {
			return &a.tasks[i]
		}
	}
	return nil
}

// taskByWorker 找这个终端上的任务：有进行中的就用它，否则用最后一个。
func (a *app) taskByWorker(terminalID string) *taskInfo {
	var found *taskInfo
	for i := range a.tasks {
		if a.tasks[i].Worker != terminalID {
			continue
		}
		found = &a.tasks[i]
		if a.tasks[i].Status == "running" {
			return found
		}
	}
	return found
}

// indexTasks 记下每个 worker 终端的任务标题与派发方终端关系（同一终端有多个时取最后一个）。
func (a *app) indexTasks() {
	a.workerTitle = make(map[string]string, len(a.tasks))
	a.coordOf = map[string]string{}
	a.runningFor = map[string]int{}
	for _, t := range a.tasks {
		if t.Worker != "" {
			if t.Title != "" {
				a.workerTitle[t.Worker] = t.Title
			}
			if t.Coordinator != "" {
				a.coordOf[t.Worker] = t.Coordinator
			} else {
				delete(a.coordOf, t.Worker)
			}
		}
		if t.Coordinator != "" && t.Status == "running" {
			a.runningFor[t.Coordinator]++
		}
	}
	a.indexRemoteWorkers()
}

// coordinatorTerminal 是派发这个任务的 agent 的终端和它所在的工作区；无派发方或派发方终端不在了返回 nil。
func (a *app) coordinatorTerminal(task *taskInfo) (*workspace, *terminalInfo) {
	if task.Coordinator == "" {
		return nil, nil
	}
	return a.findTerminal(task.Coordinator)
}

// elapsed 是 t 到现在过了多久，写成"20 分钟"；不到一分钟是"刚刚"。
func elapsed(m locales.Messages, t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return m.AppJustNow()
	case d < time.Hour:
		return m.AppMinutes(int(d.Minutes()))
	case d < 48*time.Hour:
		return m.AppHours(int(d.Hours()))
	}
	return m.AppDays(int(d.Hours() / 24))
}

func randomSuffix() string { return fmt.Sprintf("%04x", time.Now().UnixNano()&0xffff) }

func (a *app) workspaceByLabel(label string) *workspace {
	for i := range a.workspaces {
		if a.workspaces[i].Label == label {
			return &a.workspaces[i]
		}
	}
	return nil
}

func (a *app) projectOf(w *workspace) *project {
	for i := range a.projects {
		if a.projects[i].ID == w.ProjectID {
			return &a.projects[i]
		}
	}
	return nil
}

// block 是详情里的一张卡片：标题加内容。
func (a *app) block(c *ui.Context, label string, fn func()) {
	card(c).Padding(cardPad).Gap(8).Children(func() {
		cardTitle(c, label)
		fn()
	})
}

// monoFont 用于路径和命令；系统的 monospace 在部分环境下会落到 Courier
const monoFont = "SF Mono, Menlo, monospace"
