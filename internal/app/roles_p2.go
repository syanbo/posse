package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/store"
	"posse/locales"
)

const maxSquadRolesUI = 8

type squadFormState struct {
	busy        bool
	seq         uint64
	id          string
	name        string
	desc        string
	modeIdx     int // 0=自由协作 | 1=流水线 | 2=并行对比
	roleIDs     []string
	leadRoleID  string
	autoHandoff bool
	err         string
}

func squadModeIndex(mode string) int {
	switch mode {
	case store.SquadModePipeline:
		return 1
	case store.SquadModeParallel:
		return 2
	default:
		return 0
	}
}

func squadModeFromIndex(idx int) string {
	switch idx {
	case 1:
		return store.SquadModePipeline
	case 2:
		return store.SquadModeParallel
	default:
		return store.SquadModeFree
	}
}

func (a *app) loadRoleMemory(roleID string, formSeq uint64) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || roleID == "" {
		return
	}
	owner.roles.form.memoryLoading = true
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			ID      string `json:"id"`
			Content string `json:"content"`
		}
		err := client.Call(ctx, "role.memory.get", map[string]string{"id": roleID}, &out)
		cancel()
		owner.update(func() {
			f := &owner.roles.form
			if f.seq != formSeq || f.id != roleID {
				return
			}
			f.memoryLoading = false
			if err == nil {
				f.memoryLoaded = true
				if !f.memoryDirty {
					f.memory = out.Content
				}
			}
			owner.invalidateSettingsWindow()
		})
	}()
}

func appendRoleMemoryNote(existing, draft string) string {
	note := strings.TrimSpace(draft)
	if note == "" {
		return existing
	}
	if !strings.HasPrefix(note, "- ") && !strings.HasPrefix(note, "* ") {
		note = "- " + note
	}
	cur := strings.TrimSpace(existing)
	if cur == "" {
		return note
	}
	return cur + "\n" + note
}

// roleEditorMemoryTab 渲染角色编辑器第三页签「记忆」：编辑长期 Markdown 经验并支持单行快速追加。
func (a *app) roleEditorMemoryTab(c *ui.Context, m locales.Messages, f *roleFormState) {
	t, p := c.Theme(), colors(c.Theme())
	ui.Column(c).Gap(12).Disabled(f.busy || f.aiBusy).Children(func() {
		ui.Column(c).Gap(4).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, m.RolesMemoryLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
				ui.Spacer(c)
				if f.memoryLoading {
					ui.Text(c, m.RolesMemoryLoading()).FontSize(fsSmall).TextColor(p.faint)
				} else {
					ui.Text(c, m.RolesMemoryBytes(len(strings.TrimSpace(f.memory)))).FontSize(fsSmall).TextColor(p.faint).FontFeatures("tnum")
				}
				if strings.TrimSpace(f.memory) != "" {
					clearBtn := ui.Box(c.Key("role-mem-clear")).Padding(2, 6).Radius(rSmall).Role(ui.RoleButton).Focusable()
					if clearBtn.Hovered() {
						clearBtn.Background(p.wash)
					}
					clearBtn.Children(func() {
						ui.Text(c, m.RolesMemoryClear()).FontSize(fsSmall).TextColor(t.TextMuted)
					})
					if clearBtn.Clicked() {
						f.memory = ""
						f.memoryDirty = true
					}
				}
			})
			ui.Text(c, m.RolesMemoryHint()).FontSize(fsSmall).TextColor(p.faint).LineHeight(1.45)
		})

		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			var in ui.Element
			ui.Box(c).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				in = fieldInput(c.Key("role-mem-quick"), &f.memoryQuick, m.RolesMemoryQuickPlaceholder())
			})
			add := func() {
				if strings.TrimSpace(f.memoryQuick) == "" {
					return
				}
				f.memory = appendRoleMemoryNote(f.memory, f.memoryQuick)
				f.memoryQuick = ""
				f.memoryDirty = true
			}
			if in.Submitted() {
				add()
			}
			if pressable(textButton(c.Key("role-mem-add"), m.RolesChipAdd())).Disabled(strings.TrimSpace(f.memoryQuick) == "").Clicked() {
				add()
			}
		})

		prev := f.memory
		fieldArea(c.Key("role-mem-body"), &f.memory, m.RolesMemoryPlaceholder(), sz(200))
		if f.memory != prev {
			f.memoryDirty = true
		}
	})
}

// --- 小队模板数据与动作

func (a *app) loadSquads() {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || a.remoteHost() {
		return
	}
	if owner.roles.squadsLoading {
		owner.roles.squadsReload = true
		return
	}
	owner.roles.squadsLoading = true
	owner.roles.squadsReload = false
	owner.roles.squadsSeq++
	seq := owner.roles.squadsSeq
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Squads []store.Squad `json:"squads"`
		}
		err := client.Call(ctx, "squad.list", nil, &out)
		cancel()
		owner.update(func() {
			if owner.roles.squadsSeq != seq {
				return
			}
			owner.roles.squadsLoading = false
			owner.roles.squadsLoaded = true
			if err == nil {
				owner.roles.squads = out.Squads
			}
			if owner.roles.squadsReload {
				owner.roles.squadsReload = false
				owner.loadSquads()
			}
		})
	}()
}

func (a *app) openSquadEditor(sq *store.Squad) {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.roles.form.busy || owner.roles.squadForm.busy {
		return
	}
	owner.roles.squadForm.seq++
	seq := owner.roles.squadForm.seq
	if sq == nil {
		owner.roles.squadForm = squadFormState{
			seq:     seq,
			modeIdx: 1, // 默认推荐流水线模式
		}
	} else {
		owner.roles.squadForm = squadFormState{
			seq:         seq,
			id:          sq.ID,
			name:        sq.Name,
			desc:        sq.Description,
			modeIdx:     squadModeIndex(sq.Mode),
			roleIDs:     slices.Clone(sq.RoleIDs),
			leadRoleID:  sq.LeadRoleID,
			autoHandoff: sq.AutoHandoff,
		}
	}
	owner.roles.modal.viewTab = 1
	owner.roles.modal.squadEditing = true
}

func (a *app) saveSquadForm() {
	owner := a.rolesOwner()
	sf := &owner.roles.squadForm
	if sf.busy || owner.c == nil {
		return
	}
	sf.busy = true
	sf.err = ""
	sf.seq++
	seq := sf.seq
	mode := squadModeFromIndex(sf.modeIdx)
	params := map[string]any{
		"id":          sf.id,
		"name":        strings.TrimSpace(sf.name),
		"description": strings.TrimSpace(sf.desc),
		"mode":        mode,
		"roleIds":     slices.Clone(sf.roleIDs),
		"leadRoleId":  sf.leadRoleID,
		"autoHandoff": sf.autoHandoff && mode == store.SquadModePipeline,
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var saved store.Squad
		err := client.Call(ctx, "squad.save", params, &saved)
		cancel()
		owner.update(func() {
			if owner.roles.squadForm.seq != seq {
				return
			}
			owner.roles.squadForm.busy = false
			if err != nil {
				owner.roles.squadForm.err = errtext.Text(err)
				return
			}
			owner.roles.squadForm.err = ""
			if saved.ID != "" {
				if idx := slices.IndexFunc(owner.roles.squads, func(x store.Squad) bool { return x.ID == saved.ID }); idx >= 0 {
					owner.roles.squads[idx] = saved
				} else {
					owner.roles.squads = append(owner.roles.squads, saved)
				}
			}
			owner.roles.modal.squadEditing = false
			owner.loadSquads()
		})
	}()
}

func (a *app) deleteSquad(id string) {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.c == nil {
		return
	}
	owner.roles.busy = true
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := client.Call(ctx, "squad.delete", map[string]string{"id": id}, nil)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				owner.roles.err = errtext.Text(err)
				return
			}
			owner.roles.err = ""
			owner.roles.squads = slices.DeleteFunc(owner.roles.squads, func(x store.Squad) bool { return x.ID == id })
			owner.loadSquads()
		})
	}()
}

func (a *app) importSquadPresets(m locales.Messages) {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.c == nil {
		return
	}
	owner.roles.busy = true
	presets := []map[string]any{
		{
			"name":        m.RolesSquadPresetPipelineName(),
			"description": m.RolesSquadPresetPipelineDesc(),
			"mode":        store.SquadModePipeline,
		},
		{
			"name":        m.RolesSquadPresetReviewName(),
			"description": m.RolesSquadPresetReviewDesc(),
			"mode":        store.SquadModeParallel,
		},
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Added  []store.Squad `json:"added"`
			Squads []store.Squad `json:"squads"`
		}
		err := client.Call(ctx, "squad.presets", map[string]any{"squads": presets}, &out)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				owner.roles.err = errtext.Text(err)
				return
			}
			owner.roles.err = ""
			owner.roles.squadsSeq++
			owner.roles.squadsLoading = false
			owner.roles.squadsReload = false
			owner.roles.squads = out.Squads
			owner.roles.squadsLoaded = true
			if len(out.Added) > 0 {
				owner.roles.notice = m.RolesSquadPresetsAdded(len(out.Added))
			} else {
				owner.roles.notice = m.RolesSquadPresetsAllExist()
			}
			owner.roles.noticeUntil = time.Now().Add(4 * time.Second)
		})
	}()
}

func (a *app) launchSquad(sq store.Squad, wsID string, isolateWorktrees bool) {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.c == nil || wsID == "" {
		return
	}
	owner.roles.busy = true
	owner.roles.err = ""
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		var out struct {
			Discussion store.Discussion `json:"discussion"`
		}
		err := client.Call(ctx, "squad.launch", map[string]any{
			"id":               sq.ID,
			"workspace":        wsID,
			"isolateWorktrees": isolateWorktrees,
		}, &out)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				owner.roles.err = errtext.Text(err)
				return
			}
			owner.roles.modal.open = false
			owner.roles.modal.editing = false
			owner.roles.modal.squadEditing = false
			owner.refresh()
			if out.Discussion.Key != "" {
				owner.openDiscussion(out.Discussion.Key)
			}
		})
	}()
}

func hasMissingSquadPresets(m locales.Messages, squads []store.Squad) bool {
	existing := make(map[string]bool, len(squads))
	for _, sq := range squads {
		existing[strings.ToLower(strings.TrimSpace(sq.Name))] = true
	}
	en, zh := locales.In("en"), locales.In("zh-Hans")
	groups := [][3]string{
		{m.RolesSquadPresetPipelineName(), en.RolesSquadPresetPipelineName(), zh.RolesSquadPresetPipelineName()},
		{m.RolesSquadPresetReviewName(), en.RolesSquadPresetReviewName(), zh.RolesSquadPresetReviewName()},
	}
	for _, g := range groups {
		found := false
		for _, alias := range g {
			if existing[strings.ToLower(strings.TrimSpace(alias))] {
				found = true
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

func squadModeBadge(c *ui.Context, m locales.Messages, mode string) {
	t, p := c.Theme(), colors(c.Theme())
	label, bg, fg := m.RolesSquadModeFree(), p.wash, t.TextMuted
	switch mode {
	case store.SquadModePipeline:
		label, bg, fg = m.RolesSquadModePipeline(), soft(t, p.sky), p.sky
	case store.SquadModeParallel:
		label, bg, fg = m.RolesSquadModeParallel(), soft(t, p.honey), p.honey
	}
	ui.Box(c).Padding(2, 6).Radius(rSmall).Background(bg).Shrink(0).Children(func() {
		ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).TextColor(fg).SingleLine()
	})
}

func (a *app) resolveSquadRoles(sq store.Squad) []store.Role {
	owner := a.rolesOwner()
	out := make([]store.Role, 0, len(sq.RoleIDs))
	for _, rid := range sq.RoleIDs {
		if r := owner.findGlobalRole(rid); r != nil {
			out = append(out, *r)
		}
	}
	return out
}

// roleModalSquadsBody 渲染「小队」页签内容：推荐空状态或 2 列小队卡片网格，支持一键拉群。
func (a *app) roleModalSquadsBody(c *ui.Context, m locales.Messages, rm *roleModalState, modalW float32) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	if !owner.roles.squadsLoaded && !owner.roles.squadsLoading {
		owner.loadSquads()
	}
	if len(owner.roles.squads) == 0 {
		if owner.roles.squadsLoading || owner.roles.err != "" {
			return
		}
		ui.Column(c).Padding(24, 16).Gap(12).AlignItems(ui.Center).Children(func() {
			tile(c, iconDiscussion, tileLarge(), p.tint, t.Accent)
			ui.Column(c).Gap(6).AlignItems(ui.Center).MaxWidth(sz(380)).Children(func() {
				titleText(c, m.RolesSquadEmptyTitle(), fsTitle)
				ui.Text(c, m.RolesSquadEmptyNote()).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5).TextAlign(ui.Center).Wrap()
			})
			ui.Row(c).Gap(8).Children(func() {
				if len(owner.roles.list) > 0 {
					if pressable(accentButton(c.Key("squad-empty-presets"), m.RolesSquadImportPresets())).Disabled(owner.roles.busy).Clicked() {
						owner.importSquadPresets(m)
					}
				}
				if pressable(textButton(c.Key("squad-empty-new"), m.RolesSquadNew())).Disabled(owner.roles.busy || len(owner.roles.list) == 0).Clicked() {
					owner.openSquadEditor(nil)
				}
			})
		})
		return
	}

	if !a.remoteHost() && owner.request().canWrite() {
		if targetWS := owner.roleLaunchTargetWorkspace(rm, store.Role{}); targetWS != nil {
			if proj := owner.projectOf(targetWS); proj != nil && (proj.Kind == "git" || len(targetWS.Repos) > 0) {
				ui.Row(c).AlignItems(ui.Center).Children(func() {
					ui.Checkbox(c.Key("rm-sq-isolate-wt"), &rm.squadIsolateWT, m.RolesSquadIsolateWorktrees())
				})
			}
		}
	}

	cols := 2
	if modalW < sz(600) {
		cols = 1
	}
	ui.Grid(c.Key("rm-squad-grid")).Columns(cols).Gap(pageGap).AlignItems(ui.Stretch).Children(func() {
		for _, sq := range owner.roles.squads {
			a.roleSquadCard(c, m, rm, sq)
		}
	})
}

func (a *app) roleSquadCard(c *ui.Context, m locales.Messages, rm *roleModalState, sq store.Squad) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	members := owner.resolveSquadRoles(sq)
	cardBg := p.fill

	ui.Column(c.Key("rm-sq-" + sq.ID)).MinWidth(0).Padding(12).Gap(8).Radius(rControl).Background(cardBg).Children(func() {
		// 顶行：叠放圆形角色头像 + 小队名 + 协作模式徽标
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if len(members) > 0 {
				ui.Row(c).AlignItems(ui.Center).Shrink(0).Children(func() {
					shown := min(len(members), 4)
					for i := range shown {
						r := members[i]
						av := owner.roleAvatarView(c, nil, r.Avatar, r.Name, r.Color, compactBox(), &cardBg)
						if i > 0 {
							av.Margin(0, 0, 0, -6)
						}
					}
				})
			}
			ui.Text(c, sq.Name).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Grow(1).Shrink(1).MinWidth(0)
			squadModeBadge(c, m, sq.Mode)
		})

		// 说明（2 行）
		desc := strings.TrimSpace(sq.Description)
		descColor := t.TextMuted
		if desc == "" {
			desc = m.RolesNoDesc()
			descColor = p.faint
		}
		ui.Text(c, desc).FontSize(fsSmall).TextColor(descColor).LineHeight(1.45).MaxLines(2).Grow(1)

		// 成员序列芯片（流水线模式带箭头连接）
		if len(members) > 0 {
			ui.Row(c).Gap(4).AlignItems(ui.Center).Wrap().Children(func() {
				for i, r := range members {
					if i > 0 && sq.Mode == store.SquadModePipeline {
						ui.Icon(c, iconArrowRight).FontSize(fsSmall).TextColor(p.faint).Shrink(0)
					}
					ui.Row(c).Padding(2, 6).Gap(4).Radius(rSmall).Background(p.wash).AlignItems(ui.Center).Shrink(1).MinWidth(0).Children(func() {
						ui.Text(c, r.Name).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
					})
				}
			})
		}

		hline(c)

		// 底行：成员数 + 一键拉群 / 编辑 / 删除
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Text(c, m.RolesCount(len(members))).FontSize(fsSmall).TextColor(p.faint).FontFeatures("tnum").SingleLine()
			ui.Spacer(c)
			disabled := owner.roles.busy || owner.roles.squadForm.busy
			if !a.remoteHost() && owner.request().canWrite() && len(members) > 0 {
				if targetWS := owner.roleLaunchTargetWorkspace(rm, store.Role{}); targetWS != nil {
					wsLabel := owner.workspaceLabel(m, *targetWS)
					btn := pressable(compactButton(c.Key("rm-sq-run-"+sq.ID), m.RolesSquadLaunch())).Disabled(disabled).Tooltip(m.RolesSquadLaunchInWorkspace(wsLabel))
					if btn.Clicked() {
						owner.launchSquad(sq, targetWS.ID, rm.squadIsolateWT)
					}
				}
			}
			if iconButtonSized(c.Key("rm-sq-edit-"+sq.ID), iconPencil, m.RolesSquadEditTitle(), compactBox(), smallIcon()).Disabled(disabled).Clicked() {
				copySq := sq
				owner.openSquadEditor(&copySq)
			}
			if iconButtonSized(c.Key("rm-sq-del-"+sq.ID), iconTrash, m.CommonDelete(), compactBox(), smallIcon()).Disabled(disabled).Clicked() {
				sqID, sqName := sq.ID, sq.Name
				a.confirm(m.RolesSquadDeleteConfirm(sqName), m.RolesSquadDeleteConfirmBody(), m.CommonDelete(), func() {
					owner.deleteSquad(sqID)
				})
			}
		})
	})
}

// roleModalSquadEditView 渲染小队新建/编辑二级视图。
func (a *app) roleModalSquadEditView(c *ui.Context, m locales.Messages, rm *roleModalState, sf *squadFormState, fixedHeight bool, scrollMaxH float32) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	isNew := sf.id == ""

	// 顶栏
	ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
		if iconButtonSized(c.Key("rm-sq-back"), iconBack, m.RolesModalBack(), compactBox(), smallIcon()).Disabled(sf.busy).Clicked() {
			rm.squadEditing = false
		}
		title := m.RolesSquadNew()
		if !isNew {
			title = m.RolesSquadEditTitle()
		}
		titleText(c, title, fsTitle)
		ui.Spacer(c)
		if iconButtonSized(c.Key("rm-sq-close"), iconClose, m.CommonClose(), compactBox(), smallIcon()).Disabled(sf.busy).Clicked() {
			owner.closeRolesModal()
		}
	})

	hline(c)

	sc := ui.Scroll(c.Key("rm-sq-scroll")).Margin(0, -cardPad)
	if fixedHeight {
		sc.Grow(1).MinHeight(0)
	} else {
		sc.MaxHeight(scrollMaxH)
	}
	sc.Children(func() {
		ui.Column(c).Padding(4, cardPad, 12, cardPad).Gap(12).Disabled(sf.busy).Children(func() {
			if sf.err != "" {
				ui.Box(c).Padding(8, 12).Radius(rControl).Background(soft(t, t.Danger)).Children(func() {
					ui.Text(c, sf.err).FontSize(fsSmall).TextColor(t.Danger)
				})
			}

			// 小队名称
			ui.Column(c).Gap(4).Children(func() {
				ui.Text(c, m.RolesSquadNameLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
				fieldInput(c.Key("sq-name"), &sf.name, m.RolesSquadNamePlaceholder()).AutoFocus()
			})

			// 协作模式
			ui.Column(c).Gap(6).Children(func() {
				ui.Text(c, m.RolesSquadModeLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
				segmented(c.Key("sq-mode"), &sf.modeIdx, m.RolesSquadModeLabel(),
					m.RolesSquadModeFree(), m.RolesSquadModePipeline(), m.RolesSquadModeParallel())
				hint := m.RolesSquadModeFreeHint()
				switch sf.modeIdx {
				case 1:
					hint = m.RolesSquadModePipelineHint()
				case 2:
					hint = m.RolesSquadModeParallelHint()
				}
				ui.Text(c, hint).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.45)
				if sf.modeIdx == 1 {
					ui.Column(c).Gap(2).Padding(4, 0, 0, 0).Children(func() {
						ui.Checkbox(c.Key("sq-auto-handoff"), &sf.autoHandoff, m.RolesSquadAutoHandoff())
						ui.Text(c, m.RolesSquadAutoHandoffHint()).FontSize(fsSmall).TextColor(p.faint).LineHeight(1.4)
					})
				}
			})

			// 协作说明
			ui.Column(c).Gap(4).Children(func() {
				ui.Text(c, m.RolesSquadDescLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
				fieldArea(c.Key("sq-desc"), &sf.desc, m.RolesSquadDescPlaceholder(), sz(72))
			})

			// 小队成员（2 列可点击角色卡，选中带序号圆点方便流水线排序）
			ui.Column(c).Gap(6).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, m.RolesSquadRolesLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					ui.Spacer(c)
					ui.Text(c, m.RolesSquadRolesSelected(len(sf.roleIDs))).FontSize(fsSmall).TextColor(p.faint).FontFeatures("tnum")
				})
				if len(owner.roles.list) == 0 {
					ui.Box(c).Padding(8, 12).Radius(rControl).Background(p.fill).Children(func() {
						ui.Text(c, m.RolesSquadRolesEmpty()).FontSize(fsSmall).TextColor(p.faint)
					})
				} else {
					ui.Grid(c.Key("sq-roles-grid")).Columns(2).Gap(8).AlignItems(ui.Stretch).Children(func() {
						for _, r := range owner.roles.list {
							orderIdx := slices.Index(sf.roleIDs, r.ID)
							picked := orderIdx >= 0
							atLimit := !picked && len(sf.roleIDs) >= maxSquadRolesUI
							bg := p.fill
							if picked {
								bg = p.tint
							}
							cell := ui.Row(c.Key("sq-role-"+r.ID)).MinWidth(0).Padding(8, 12).Gap(8).Radius(rControl).
								AlignItems(ui.Center).Background(bg).Role(ui.RoleCheckBox).Label(r.Name).Checked(picked).Disabled(atLimit).Focusable()
							if !picked && !atLimit && cell.Hovered() {
								cell.Background(p.fillHi)
							}
							cell.Children(func() {
								if picked {
									ui.Box(c).Size(iconSize, iconSize).Radius(full(iconSize)).Background(t.Accent).Center().Shrink(0).Children(func() {
										ui.Text(c, fmt.Sprintf("%d", orderIdx+1)).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.AccentText).FontFeatures("tnum").SingleLine()
									})
								} else {
									roleSelectDot(c, false)
								}
								owner.roleAvatar(c, r, compactBox())
								ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
									ui.Text(c, r.Name).FontSize(fsSmall).FontWeight(fwMedium).SingleLine().Shrink(1).MinWidth(0)
									if r.Agent != "" {
										ui.Text(c, agentTitle(r.Agent)).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
									}
								})
							})
							if cell.Clicked() {
								if picked {
									sf.roleIDs = slices.Delete(sf.roleIDs, orderIdx, orderIdx+1)
								} else if len(sf.roleIDs) < maxSquadRolesUI {
									sf.roleIDs = append(sf.roleIDs, r.ID)
								}
							}
						}
					})
				}
			})
		})
	})

	hline(c)

	ui.Row(c).Gap(8).Justify(ui.End).AlignItems(ui.Center).Shrink(0).Children(func() {
		if pressable(textButton(c.Key("sq-cancel"), m.CommonCancel())).Disabled(sf.busy).Clicked() {
			rm.squadEditing = false
		}
		canSave := strings.TrimSpace(sf.name) != "" && len(sf.roleIDs) > 0 && !sf.busy
		if pressable(accentButton(c.Key("sq-save"), m.CommonSave())).Disabled(!canSave).Clicked() {
			owner.saveSquadForm()
		}
	})
}
