package app

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
)

type taskGroupItem struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	Agent         string    `json:"agent"`
	Model         string    `json:"model"`
	Effort        string    `json:"effort"`
	Fast          *bool     `json:"fast"`
	Group         string    `json:"group"`
	Status        string    `json:"status"`
	Summary       string    `json:"summary"`
	Report        string    `json:"report"`
	WorkspaceID   string    `json:"workspaceId"`
	Workspace     string    `json:"workspace"`
	WorkspaceKind string    `json:"workspaceKind"`
	Branch        string    `json:"branch"`
	BaseRef       string    `json:"baseRef"`
	Worker        string    `json:"worker"`
	CreatedAt     time.Time `json:"createdAt"`

	ReportText string `json:"-"`
	DiffFiles  int    `json:"-"`
	DiffAdd    int    `json:"-"`
	DiffDel    int    `json:"-"`
	DiffLoaded bool   `json:"-"`
}

type taskGroupView struct {
	open         bool
	loading      bool
	busy         bool
	box          dialogBox
	groupID      string
	items        []taskGroupItem
	err          string
	notice       string
	confirmAdopt string // 等待确认采纳的赢家 task ID
	scrolls      map[string]*ui.ScrollState
}

func (v *taskGroupView) scrollFor(id string) *ui.ScrollState {
	if v.scrolls == nil {
		v.scrolls = map[string]*ui.ScrollState{}
	}
	if v.scrolls[id] == nil {
		v.scrolls[id] = ui.NewScrollState()
	}
	return v.scrolls[id]
}

// openTaskGroup 打开同组多模型任务的并排对比对话框，异步加载完整摘要、报告正文与 worktree diff 统计。
func (a *app) openTaskGroup(groupID string) {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return
	}
	v := &a.taskGroup
	v.box.reset()
	v.open = true
	v.loading = true
	v.busy = false
	v.groupID = groupID
	v.items = nil
	v.err = ""
	v.notice = ""
	v.confirmAdopt = ""
	a.markDirty()
	a.reloadTaskGroup()
}

func (a *app) reloadTaskGroup() {
	a.reloadTaskGroupWithOptions(false)
}

func (a *app) reloadTaskGroupWithOptions(keepErr bool) {
	v := &a.taskGroup
	groupID := v.groupID
	if groupID == "" {
		return
	}
	v.loading = true
	if !keepErr {
		v.err = ""
	}
	a.markDirty()

	q := a.request()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var items []taskGroupItem
		err := q.invoke(ctx, "task.list", map[string]any{"all": true, "group": groupID}, &items)
		if err != nil {
			q.update(func() {
				if !v.open || v.groupID != groupID {
					return
				}
				v.loading = false
				v.err = errtext.Text(err)
			})
			return
		}
		for i := range items {
			if items[i].Report != "" && !a.remoteHost() {
				if raw, rerr := os.ReadFile(items[i].Report); rerr == nil {
					const maxPreview = 16 << 10
					if len(raw) > maxPreview {
						items[i].ReportText = string(raw[:maxPreview]) + "\n…"
					} else {
						items[i].ReportText = string(raw)
					}
				}
			}
			if items[i].WorkspaceKind == "worktree" && items[i].WorkspaceID != "" {
				var diffRes struct {
					Files      int `json:"files"`
					Insertions int `json:"insertions"`
					Deletions  int `json:"deletions"`
					Untracked  int `json:"untracked"`
				}
				if derr := q.invoke(ctx, "workspace.diff", map[string]any{"workspace": items[i].WorkspaceID}, &diffRes); derr == nil {
					items[i].DiffFiles = diffRes.Files + diffRes.Untracked
					items[i].DiffAdd = diffRes.Insertions
					items[i].DiffDel = diffRes.Deletions
					items[i].DiffLoaded = true
				}
			}
		}
		q.update(func() {
			if !v.open || v.groupID != groupID {
				return
			}
			v.loading = false
			v.items = items
		})
	}()
}

// adoptGroupWinner 先合入赢家 worktree 分支；仅在 workspace.merge 成功后才关闭并删除同组其余任务及分支。
func (a *app) adoptGroupWinner(winner taskGroupItem) {
	v := &a.taskGroup
	if v.busy || winner.WorkspaceID == "" || winner.WorkspaceKind != "worktree" {
		return
	}
	groupID := v.groupID
	siblings := make([]taskGroupItem, 0, len(v.items))
	activeWS := map[string]bool{winner.WorkspaceID: true}
	for _, it := range v.items {
		if it.ID != winner.ID {
			siblings = append(siblings, it)
			// 保护仍被同组其他运行中任务（例如 retry 复用同一 worktree）占用的工作区。
			if it.Status == "running" && it.WorkspaceID != "" {
				activeWS[it.WorkspaceID] = true
			}
		}
	}
	v.busy = true
	v.err = ""
	v.notice = ""
	v.confirmAdopt = ""
	a.markDirty()

	q := a.request()
	m := L()
	go func() {
		if err := q.call("workspace.merge", map[string]any{"workspace": winner.WorkspaceID}, nil, 60*time.Second); err != nil {
			q.update(func() {
				v.busy = false
				v.err = errtext.Text(err)
			})
			return
		}
		cleaned := 0
		var cleanErr error
		removedWS := map[string]bool{}
		for _, sib := range siblings {
			if sib.ID != "" {
				_ = q.call("task.close", map[string]any{"task": sib.ID}, nil, 15*time.Second)
			}
			if sib.WorkspaceKind == "worktree" && sib.WorkspaceID != "" && !activeWS[sib.WorkspaceID] && !removedWS[sib.WorkspaceID] {
				removedWS[sib.WorkspaceID] = true
				if rerr := q.call("workspace.rm", map[string]any{"workspace": sib.WorkspaceID, "force": true, "deleteBranch": true}, nil, 30*time.Second); rerr != nil && cleanErr == nil {
					cleanErr = rerr
				}
			}
			cleaned++
		}
		q.refresh()
		q.update(func() {
			v.busy = false
			if !v.open || v.groupID != groupID {
				return
			}
			if cleanErr != nil {
				v.err = errtext.Text(cleanErr)
			}
			v.notice = m.TaskGroupAdoptedNotice(winner.Branch, cleaned)
			a.reloadTaskGroupWithOptions(cleanErr != nil)
		})
	}()
}

func taskGroupAgentTitle(it taskGroupItem) string {
	s := it.Agent
	if s == "" {
		s = "worker"
	}
	if it.Model != "" {
		s += ":" + it.Model
	}
	if it.Effort != "" {
		s += "/" + it.Effort
	}
	if it.Fast != nil {
		if *it.Fast {
			s += "+fast"
		} else {
			s += "-fast"
		}
	}
	return s
}

func (a *app) taskGroupDialog() {
	c := ui.Current()
	v := &a.taskGroup
	if !v.open {
		return
	}
	_, p := curPalette()
	m := L()
	box := &v.box
	box.min[0] = ui.Rect{W: 760, H: 460}
	openSig := ptrSignal(&v.open, a.markDirty)
	ui.Dialog(openSig, func(panel ui.Element) {
		panel.Style(style.MaxWidth(func() float32 { return max(c.Size().Get().Width-2*dialogMargin, 820) }))
		box.apply(panel)
		defer box.grips()

		col := ui.Column().Style(style.Gap(12))
		if !box.sized() {
			col.Style(style.Width(960), style.Height(560))
		} else {
			col.Style(style.Grow(1), style.Shrink(1))
		}
		col.Children(func() {
			box.titleBar(m.TaskGroupTitle()+" · "+v.groupID, func() {
				pressable(iconButtonSized(iconRefresh, m.CommonRefresh(), compactBox(), smallIcon())).OnClick(func() {
					if !v.busy {
						a.reloadTaskGroup()
					}
				})
			})

			if v.notice != "" {
				smallText(v.notice, p.sage)
			}
			if v.err != "" {
				smallText(v.err, style.Palette.Danger, style.LineHeight(1.4))
			}

			if v.busy {
				mutedText(m.TaskGroupAdopting())
			} else if v.loading && len(v.items) == 0 {
				mutedText(m.TaskGroupLoading())
			} else if len(v.items) == 0 {
				mutedText(m.TaskGroupEmpty())
			} else {
				ui.Row().Style(style.Grow(1), style.MinHeight(0), style.Gap(12), style.Align(style.Stretch)).Children(func() {
					for _, it := range v.items {
						item := it
						card().Style(style.Grow(1), style.MinWidth(0), style.Padding(12), style.Gap(8)).Children(func() {
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								bodyText(taskGroupAgentTitle(item), style.FontWeight(fwBold), style.SingleLine(true))
								ui.Spacer()
								statusTxt, statusCol := taskGroupStatusBadge(m, p, item.Status)
								smallText(statusTxt, statusCol, style.FontWeight(fwBold), style.NoShrink(true))
							})
							meta := item.ID
							if item.Branch != "" && item.WorkspaceKind == "worktree" {
								meta += " · " + item.Branch
							} else if item.Workspace != "" {
								meta += " · " + item.Workspace
							}
							mutedText(meta, style.Font(monoFont), style.SingleLine(true))

							if item.DiffLoaded {
								if item.DiffFiles > 0 {
									smallText(m.TaskGroupDiffStats(item.DiffFiles, item.DiffAdd, item.DiffDel), p.sky, style.Font(monoFont))
								} else {
									mutedText(m.TaskGroupDiffClean())
								}
							}

							bodyContent := strings.TrimSpace(item.Summary)
							if item.ReportText != "" {
								if bodyContent != "" {
									bodyContent += "\n\n---\n\n" + item.ReportText
								} else {
									bodyContent = item.ReportText
								}
							}
							if bodyContent == "" {
								bodyContent = m.TaskGroupNoSummary()
							}
							ui.ScrollView().Key("tg-body-"+item.ID).TrackScroll(v.scrollFor(item.ID)).Style(
								style.Grow(1),
								style.MinHeight(0),
								style.Background(p.code),
								style.Radius(rSmall),
								style.Padding(8, 12),
							).Children(func() {
								ui.Text(bodyContent).Style(style.FontSize(fsSmall), style.LineHeight(1.5))
							})

							if v.confirmAdopt == item.ID {
								others := max(len(v.items)-1, 0)
								smallText(m.TaskGroupAdoptConfirm(item.Branch, others), p.honey, style.LineHeight(1.4))
								ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
									pressable(textButton(m.CommonCancel())).OnClick(func() {
										v.confirmAdopt = ""
										a.markDirty()
									})
									pressable(accentButton(m.TaskGroupAdoptConfirmBtn())).OnClick(func() {
										a.adoptGroupWinner(item)
									})
								})
							} else {
								ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
									if item.Worker != "" && item.WorkspaceID != "" {
										pressable(textButton(m.TaskGroupOpenTerminal())).OnClick(func() {
											v.open = false
											a.selected, a.revealSel = item.WorkspaceID, true
											a.openTerminal(item.WorkspaceID, item.Worker)
											a.markDirty()
										})
									}
									if item.WorkspaceKind == "worktree" && item.WorkspaceID != "" {
										pressable(textButton(m.TaskGroupOpenDiff())).OnClick(func() {
											v.open = false
											a.selected, a.revealSel = item.WorkspaceID, true
											if ws := a.workspace(item.WorkspaceID); ws != nil {
												fv := a.showFiles(ws)
												fv.side = sideChanges
											}
											a.markDirty()
										})
										ui.Spacer()
										if a.request().canWrite() && len(v.items) > 1 {
											adopt := pressable(accentButton(m.TaskGroupAdopt()))
											if item.Status != "done" {
												adopt.Style(ui.LiveOpacity(0.5))
											} else {
												adopt.OnClick(func() {
													v.confirmAdopt = item.ID
													a.markDirty()
												})
											}
										}
									}
								})
							}
						})
					}
				})
			}

			dialogFooter(m.CommonClose(), func() {
				v.open = false
				v.confirmAdopt = ""
				a.markDirty()
			}, nil)
		})
	})
}

func taskGroupStatusBadge(m interface {
	TaskGroupStatusRunning() string
	TaskGroupStatusDone() string
	TaskGroupStatusFailed() string
	TaskGroupStatusStopped() string
	TaskGroupStatusExited() string
}, p palette, status string) (string, style.Color) {
	switch status {
	case "running":
		return m.TaskGroupStatusRunning(), p.sky
	case "done":
		return m.TaskGroupStatusDone(), p.sage
	case "failed":
		return m.TaskGroupStatusFailed(), style.Palette.Danger
	case "stopped":
		return m.TaskGroupStatusStopped(), style.Palette.TextMuted
	default:
		return m.TaskGroupStatusExited(), p.honey
	}
}
