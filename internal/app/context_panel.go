package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/instructions"
	"posse/internal/memory"
	"posse/internal/skills"
	"posse/locales"
)

// 文件栏第 3 页签（tabSkills）内的三个子分段：0 保持为技能，兼容既有 ui.json 与远端默认视图。
const (
	contextSubSkills       = 0
	contextSubInstructions = 1
	contextSubMemory       = 2
)

// trashFileItem 默认走系统废纸篓，测试中可替换以避免写入真实废纸篓。
var trashFileItem = func(path string) error { return mygo.Shell.TrashItem(path) }

type instructionsPanelView struct {
	key  string
	real string
	req  uint64
	cat  instructions.Catalog
	poll panelPoll
}

type memoryPanelView struct {
	key   string
	query string
	req   uint64
	cat   memory.Catalog
	poll  panelPoll
}

type instructionNewView struct {
	open bool
	ws   string
	kind instructions.CreateKind
	name string
}

type memoryNewView struct {
	open    bool
	ws      string
	target  int // 对应 a.memTab.cat.Targets 下标
	memType int // 对应 memory.ClaudeTypes 下标
	name    string
	desc    string
}

type memoryPreviewView struct {
	open    bool
	req     uint64
	title   string
	agent   skills.Agent
	content string
	scroll  ui.ScrollState
}

func (p *instructionsPanelView) resetPoll() {
	if p.poll.cancel != nil {
		p.poll.cancel()
		p.poll.cancel = nil
	}
	p.req++
	p.poll.busy = false
	p.poll.at = time.Time{}
}

func (p *memoryPanelView) resetPoll() {
	if p.poll.cancel != nil {
		p.poll.cancel()
		p.poll.cancel = nil
	}
	p.req++
	p.poll.busy = false
	p.poll.at = time.Time{}
}

func (a *app) pollInstructionsPanel(w *workspace) {
	if a.remoteHost() || w == nil || w.Missing {
		return
	}
	p := &a.instTab
	if p.key != w.Path {
		if p.poll.cancel != nil {
			p.poll.cancel()
		}
		*p = instructionsPanelView{key: w.Path, req: p.req + 1}
	}
	if !p.poll.dueCallback(a.uiContext(), skillsRefresh, a.markFilesDirty) {
		return
	}
	key := w.Path
	req := p.req
	home := homeDir
	skillsWork.Add(1)
	go func() {
		defer skillsWork.Done()
		realPath, err := filepath.EvalSymlinks(key)
		if err != nil {
			realPath = key
		}
		cat := instructions.Scan(instructions.Options{Home: home, Dir: key})
		a.updateScoped(a.markFilesDirty, func() {
			if p.req != req || p.key != key {
				return
			}
			p.real = realPath
			p.cat = cat
			p.poll.done()
		})
	}()
}

func (a *app) pollMemoryPanel(w *workspace) {
	if a.remoteHost() || w == nil || w.Missing {
		return
	}
	p := &a.memTab
	if p.key != w.Path {
		if p.poll.cancel != nil {
			p.poll.cancel()
		}
		*p = memoryPanelView{key: w.Path, req: p.req + 1}
	}
	if !p.poll.dueCallback(a.uiContext(), skillsRefresh, a.markFilesDirty) {
		return
	}
	key := w.Path
	req := p.req
	home := homeDir
	skillsWork.Add(1)
	go func() {
		defer skillsWork.Done()
		cat := memory.Scan(memory.Options{Home: home, Dir: key})
		a.updateScoped(a.markFilesDirty, func() {
			if p.req != req || p.key != key {
				return
			}
			p.cat = cat
			p.poll.done()
		})
	}()
}

func (a *app) projectSkillsCount() int {
	n := 0
	for _, sk := range a.skillsTab.cat.Skills {
		if sk.Scope == skills.ScopeProject {
			n++
		}
	}
	return n
}

// skillsPanel 是文件栏第 3 页签：顶部三段切换「技能 / 指令 / 记忆」，复用与「文件 / 改动」一致的分段样式。
func (a *app) skillsPanel(w *workspace) {
	m := L()
	a.pollSkillsPanel(w)
	if !a.remoteHost() {
		a.pollInstructionsPanel(w)
		a.pollMemoryPanel(w)
	}
	if a.state.SkillsPanelSub < contextSubSkills || a.state.SkillsPanelSub > contextSubMemory {
		a.state.SkillsPanelSub = contextSubSkills
	}
	badges := []int{a.projectSkillsCount(), 0, 0}
	if !a.remoteHost() {
		badges[1] = len(a.instTab.cat.Entries)
		badges[2] = len(a.memTab.cat.Entries)
	}
	ui.Row().Style(style.NoShrink(true), style.Padding(8, 12, 4, 12)).Children(func() {
		ui.Column().Style(style.Grow(1)).Children(func() {
			segmentedBadges(
				&a.state.SkillsPanelSub,
				m.ContextPanelLabel(),
				badges,
				m.FilesPanelSkillsTab(),
				m.InstructionsTab(),
				m.MemoryTab(),
			).OnChange(func() {
				a.saveState()
				a.markFilesDirty()
			})
		})
	})
	switch a.state.SkillsPanelSub {
	case contextSubInstructions:
		a.instructionsSubPanel(w)
	case contextSubMemory:
		a.memorySubPanel(w)
	default:
		a.skillsSubPanel(w)
	}
}

func (a *app) instructionsSubPanel(w *workspace) {
	c := ui.Current()
	_, pal := curPalette()
	m := L()
	if a.remoteHost() {
		mutedText(m.InstructionsRemoteHint(a.hostName(m)), style.LineHeight(1.45), style.Padding(8, 12, 4, 12))
		return
	}
	p := &a.instTab
	ui.Row().Style(style.NoShrink(true), style.Padding(4, 12, 4, 12), style.Gap(8)).Children(func() {
		pressable(textButton(m.InstructionsNewEllipsis())).Key("inst-new-btn").OnClick(func() {
			a.instNew = instructionNewView{open: true, ws: w.ID, kind: instructions.KindAgentsMD}
			a.markDirty()
		})
	})

	var proj, glob []instructions.Entry
	for _, e := range p.cat.Entries {
		if e.Scope == instructions.ScopeProject {
			proj = append(proj, e)
		} else {
			glob = append(glob, e)
		}
	}

	ui.ScrollView().TrackScroll(a.scrollSlot("instructions-panel", w.ID)).Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Padding(4, 12, 16, 12), style.Gap(2)).Children(func() {
			switch {
			case p.poll.at.IsZero():
				usageNote(m.CommonScanning())
				return
			case len(p.cat.Entries) == 0:
				usageNote(m.InstructionsPanelEmpty())
				return
			}
			renderGroup := func(header string, items []instructions.Entry) {
				if len(items) == 0 {
					return
				}
				smallText(header, style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)), style.Padding(8, 8, 2, 8))
				for _, item := range items {
					e := item
					row := ui.Column().Key("inst:"+e.Real).Style(style.Padding(8, 8), style.Gap(2), style.Radius(rControl)).Role(ui.RoleButton).Label(e.Name)
					selectedBg(row, false)
					row.Children(func() {
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							bodyText(e.Name, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1))
							agentMarks(skills.Agents[:], e.Agents, nil, nil)
						})
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							pathLabel := instructionDisplayPath(p.real, w.Path, e)
							smallText(pathLabel, pal.faint, style.Font(monoFont), style.SingleLine(true), style.Grow(1), style.Shrink(1))
							sizeColor := pal.faint
							sizeEl := smallText(formatCompactBytes(e.Bytes), sizeColor, style.FontFeatures("tnum"), style.NoShrink(true))
							if e.Large {
								sizeEl.Style(style.TextColor(pal.honey)).Tooltip(m.InstructionsLargeTip())
							}
						})
					})
					row.OnClick(func() {
						a.openFile(w, e.Path, 0, [2]int{})
						a.markDirty()
					})
					contextMenu(row, func(menu *popMenu) {
						if menu.Item(m.CommonOpen()).Icon(iconFile).Chosen() {
							a.openFile(w, e.Path, 0, [2]int{})
							a.markDirty()
						}
						if e.Scope == instructions.ScopeProject && strings.HasPrefix(e.Path, w.Path+string(filepath.Separator)) {
							if menu.Item(m.CommonRevealInFilesPanel()).Icon(iconLocate).Chosen() {
								a.revealInFiles(w, e.Path)
								a.markDirty()
							}
						}
						if menu.Item(m.CommonRevealInFinder()).Icon(iconFolder).Chosen() {
							mygo.Shell.ShowItemInFolder(e.Path)
						}
						if menu.Item(m.CommonCopyPath()).Icon(iconCopy).Chosen() {
							c.WriteClipboard(e.Path)
						}
					})
				}
			}
			renderGroup(m.InstructionsScopeProject(), proj)
			renderGroup(m.InstructionsScopeGlobal(), glob)
		})
	})
}

func instructionDisplayPath(realRoot, wsPath string, e instructions.Entry) string {
	if e.Scope == instructions.ScopeProject {
		if r, err := filepath.Rel(wsPath, e.Path); err == nil && !strings.HasPrefix(r, "..") {
			return r
		}
		if realRoot != "" {
			if r, err := filepath.Rel(realRoot, e.Real); err == nil && !strings.HasPrefix(r, "..") {
				return r
			}
		}
	}
	return shortPath(e.Path)
}

func (a *app) memorySubPanel(w *workspace) {
	c := ui.Current()
	_, pal := curPalette()
	m := L()
	if a.remoteHost() {
		mutedText(m.MemoryRemoteHint(a.hostName(m)), style.LineHeight(1.45), style.Padding(8, 12, 4, 12))
		return
	}
	p := &a.memTab
	ui.Row().Style(style.NoShrink(true), style.Padding(4, 12, 4, 12), style.Gap(8), style.Align(style.Center)).Children(func() {
		disabledBox(len(p.cat.Targets) == 0, func() {
			pressable(textButton(m.MemoryNewEllipsis())).Key("mem-new-btn").OnClick(func() {
				a.memNew = memoryNewView{open: true, ws: w.ID, target: 0, memType: 0}
				a.markDirty()
			})
		})
	})
	if p.cat.GrokEnabled != nil && !*p.cat.GrokEnabled {
		smallText(m.MemoryGrokDisabledNote(), style.Palette.TextMuted, style.LineHeight(1.35), style.Padding(0, 12, 4, 12))
	}
	if len(p.cat.Entries) > 0 || p.query != "" {
		ui.Column().Style(style.Padding(2, 12, 4, 12), style.NoShrink(true)).Children(func() {
			// 用 clearableField 经 ptrSignal 复用同一 Signal，跨重建保留输入法合成与 ⌘Z 撤销栈。
			in := clearableField(&p.query, m.MemorySearchPlaceholder(), a.markFilesDirty)
			in.Key("mem-filter-input").Label(m.MemorySearchPlaceholder())
			in.OnChange(a.markFilesDirty)
			in.OnShortcut(0, ui.KeyEscape, func() {
				if p.query != "" {
					p.query = ""
					ptrSignal(&p.query, nil).Set("")
					a.markFilesDirty()
				}
			})
		})
	}

	filtered := filterMemoryEntries(p.cat.Entries, p.query)
	type groupKey struct {
		agent skills.Agent
		scope memory.Scope
	}
	var groupOrder []groupKey
	groups := map[groupKey][]memory.Entry{}
	for _, e := range filtered {
		k := groupKey{agent: e.Agent, scope: e.Scope}
		if _, ok := groups[k]; !ok {
			groupOrder = append(groupOrder, k)
		}
		groups[k] = append(groups[k], e)
	}
	showHeaders := len(groupOrder) > 1

	ui.ScrollView().TrackScroll(a.scrollSlot("memory-panel", w.ID)).Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Padding(4, 12, 16, 12), style.Gap(2)).Children(func() {
			switch {
			case p.poll.at.IsZero():
				usageNote(m.CommonScanning())
				return
			case len(p.cat.Entries) == 0:
				usageNote(m.MemoryPanelEmpty())
				return
			case len(filtered) == 0:
				usageNote(m.MemoryNoMatch())
				return
			}
			for _, gk := range groupOrder {
				if showHeaders {
					scopeLabel := m.MemoryScopeProject()
					if gk.scope == memory.ScopeGlobal {
						scopeLabel = m.MemoryScopeGlobal()
					}
					ui.Row().Style(style.Padding(8, 8, 2, 8), style.Gap(6), style.Align(style.Center)).Children(func() {
						agentIcon(gk.agent.String(), smallIcon())
						smallText(m.MemoryGroupLabel(agentTitle(gk.agent.String()), scopeLabel), style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)))
					})
				}
				for _, item := range groups[gk] {
					e := item
					row := ui.Column().Key("mem:"+e.ID).Style(style.Padding(8, 8), style.Gap(2), style.Radius(rControl)).Role(ui.RoleButton).Label(e.Title)
					selectedBg(row, false)
					row.Children(func() {
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							bodyText(e.Title, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1))
							if tag := memoryBadgeLabel(m, e); tag != "" {
								el := smallText(tag, pal.faint, style.NoShrink(true))
								if e.Agent == skills.Grok && e.IsIndex && e.ReadOnly {
									el.Tooltip(m.MemoryReadOnlyGrokIndexTip())
								}
							}
						})
						if e.Description != "" {
							mutedText(oneLine(e.Description), style.MaxLines(2), style.LineHeight(1.35))
						}
					})
					openEntry := func() {
						if e.ReadOnly || e.Path == "" {
							a.openMemoryPreview(e)
							return
						}
						a.openFile(w, e.Path, 0, [2]int{})
						a.markDirty()
					}
					row.OnClick(openEntry)
					if e.Path != "" {
						contextMenu(row, func(menu *popMenu) {
							if menu.Item(m.CommonOpen()).Icon(iconFile).Chosen() {
								openEntry()
							}
							if menu.Item(m.CommonRevealInFinder()).Icon(iconFolder).Chosen() {
								mygo.Shell.ShowItemInFolder(e.Path)
							}
							if menu.Item(m.CommonCopyPath()).Icon(iconCopy).Chosen() {
								c.WriteClipboard(e.Path)
							}
							if !e.ReadOnly {
								menu.Separator()
								if menu.Item(m.CommonMoveToTrash()).Icon(iconTrash).Chosen() {
									a.askTrashMemory(m, w, e)
								}
							}
						})
					}
				}
			}
		})
	})
}

func (a *app) openMemoryPreview(e memory.Entry) {
	a.memPreview.req++
	req := a.memPreview.req
	a.memPreview = memoryPreviewView{
		open:    true,
		req:     req,
		title:   e.Title,
		agent:   e.Agent,
		content: e.Content,
	}
	a.markDirty()
	if e.Content != "" || e.Path == "" {
		return
	}
	path := e.Path
	skillsWork.Add(1)
	go func() {
		defer skillsWork.Done()
		var content string
		var readErr error
		if f, err := os.Open(path); err != nil {
			readErr = err
		} else {
			data, err := io.ReadAll(io.LimitReader(f, 256*1024))
			_ = f.Close()
			if err != nil {
				readErr = err
			} else {
				content = string(data)
			}
		}
		a.update(func() {
			if a.memPreview.req != req || !a.memPreview.open {
				return
			}
			if readErr != nil {
				a.memPreview.content = errtext.Text(readErr)
				return
			}
			a.memPreview.content = content
		})
	}()
}

func filterMemoryEntries(entries []memory.Entry, query string) []memory.Entry {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return entries
	}
	var out []memory.Entry
	for _, e := range entries {
		if strings.Contains(strings.ToLower(e.Title), q) ||
			strings.Contains(strings.ToLower(e.Description), q) ||
			strings.Contains(strings.ToLower(e.Kind), q) ||
			strings.Contains(strings.ToLower(filepath.Base(e.Path)), q) {
			out = append(out, e)
		}
	}
	return out
}

func memoryBadgeLabel(m locales.Messages, e memory.Entry) string {
	if e.ReadOnly {
		return m.MemoryReadOnly()
	}
	switch e.Kind {
	case "index":
		return m.MemoryKindIndex()
	case memory.TypeFeedback:
		return m.MemoryKindFeedback()
	case memory.TypeProject:
		return m.MemoryKindProject()
	case memory.TypeUser:
		return m.MemoryKindUser()
	case memory.TypeReference:
		return m.MemoryKindReference()
	case "inbox":
		return m.MemoryKindInbox()
	case "rollout":
		return m.MemoryKindRollout()
	default:
		return ""
	}
}

func (a *app) askTrashMemory(m locales.Messages, w *workspace, e memory.Entry) {
	body := m.MemoryTrashBody(shortPath(e.Path))
	cleanIndex := e.Agent == skills.Claude && !e.IsIndex
	if cleanIndex {
		body = m.MemoryTrashClaudeBody(shortPath(e.Path))
	}
	wsID := ""
	if w != nil {
		wsID = w.ID
	}
	a.confirm(m.MemoryTrashConfirm(e.Title), body, m.CommonMoveToTrash(), func() {
		skillsWork.Add(1)
		go func() {
			defer skillsWork.Done()
			err := trashFileItem(e.Path)
			var idxErr error
			if err == nil && cleanIndex {
				idxErr = memory.RemoveClaudeIndexLink(filepath.Dir(e.Path), filepath.Base(e.Path))
			}
			a.updateScoped(a.markFilesDirty, func() {
				if err != nil {
					a.err = m.TrashMoveError(errtext.Text(err))
					a.markDirty()
				} else {
					if wsID != "" {
						if v := a.files[wsID]; v != nil {
							a.forgetTrashed(v, e.Path, false)
						}
					}
					if idxErr != nil {
						a.err = m.TrashMoveError(errtext.Text(idxErr))
						a.markDirty()
					}
				}
				a.memTab.resetPoll()
			})
		}()
	})
}

func (a *app) instructionNewDialog() {
	v := &a.instNew
	openSig := a.dialogOpenSig(&v.open)
	ui.Dialog(openSig, func(_ ui.Element) {
		m := L()
		w := a.workspace(v.ws)
		templates := instructions.Templates()
		currentTpl := func() instructions.Template {
			for _, t := range templates {
				if t.Kind == v.kind {
					return t
				}
			}
			return templates[0]
		}
		submit := func() {
			if w == nil {
				return
			}
			tpl := currentTpl()
			if tpl.NeedsName && !instructions.ValidRuleName(v.name) {
				return
			}
			file, err := instructions.Create(w.Path, tpl.Kind, v.name)
			if err != nil {
				reason := errtext.Text(err)
				var ex instructions.ExistsError
				if errors.As(err, &ex) {
					reason = m.InstructionsNewExists(shortPath(string(ex)))
				}
				a.err = m.InstructionsNewError(reason)
				a.markDirty()
				return
			}
			v.open = false
			a.instTab.resetPoll()
			a.openFile(w, file, 0, [2]int{})
			a.markFilesDirty()
			a.markDirty()
		}

		var autoFocusedKind instructions.CreateKind
		ui.Column().Style(style.Width(440), style.Gap(12)).Children(func() {
			titleText(m.InstructionsNewTitle(), fsTitle)
			if w != nil {
				bodyText(m.InstructionsNewNote(a.workspaceTitle(m, w)), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			}
			a.reactive(func() {
				tpl := currentTpl()
				ui.Column().Style(style.Gap(2)).Children(func() {
					for _, item := range templates {
						it := item
						active := it.Kind == tpl.Kind
						row := ui.Row().Key("inst-tpl:"+string(it.Kind)).Style(
							style.Padding(6, 12),
							style.Gap(8),
							style.Align(style.Center),
							style.Radius(rControl),
						).Role(ui.RoleRadio).Checked(active).Label(it.RelPath)
						selectedBg(row, active)
						row.Children(func() {
							bodyText(it.RelPath, style.Font(monoFont), style.SingleLine(true), style.Grow(1), style.Shrink(1))
							ui.Row().Style(style.Gap(4), style.NoShrink(true)).Children(func() {
								for _, ag := range it.Agents {
									agentIcon(ag.String(), smallIcon())
								}
							})
						})
						row.OnClick(func() {
							v.kind = it.Kind
							a.markDirty()
						})
					}
				})
				if tpl.NeedsName {
					in := fieldInput(&v.name, m.InstructionsNewNamePlaceholder())
					in.Key("inst-new-name")
					// 仅在刚切到该规则模板时自动聚焦一次，避免后续 markDirty 重建抢走焦点。
					if autoFocusedKind != tpl.Kind {
						autoFocusedKind = tpl.Kind
						in.AutoFocus()
					}
					in.OnChange(a.markDirty)
					in.OnSubmit(submit)
					if strings.TrimSpace(v.name) != "" && !instructions.ValidRuleName(v.name) {
						smallText(m.InstructionsNewNameRule(), style.Palette.Danger)
					}
				} else {
					autoFocusedKind = ""
				}
				valid := w != nil && (!tpl.NeedsName || instructions.ValidRuleName(v.name))
				dialogFooter(m.CommonCancel(), func() {
					v.open = false
					a.markDirty()
				}, func() {
					disabledBox(!valid, func() {
						pressable(accentButton(m.CommonNew())).Key("inst-new-submit").OnClick(submit)
					})
				})
			})
		})
	})
}

func (a *app) memoryNewDialog() {
	v := &a.memNew
	openSig := a.dialogOpenSig(&v.open)
	ui.Dialog(openSig, func(_ ui.Element) {
		m := L()
		w := a.workspace(v.ws)
		targets := a.memTab.cat.Targets
		if v.target < 0 || v.target >= len(targets) {
			v.target = 0
		}
		if v.memType < 0 || v.memType >= len(memory.ClaudeTypes) {
			v.memType = 0
		}
		submit := func() {
			if w == nil || len(targets) == 0 || !memory.ValidSlug(v.name) {
				return
			}
			tgt := targets[v.target]
			var (
				file string
				err  error
			)
			switch tgt.Agent {
			case skills.Claude:
				file, err = memory.CreateClaude(tgt.Dir, v.name, memory.ClaudeTypes[v.memType], v.desc)
			case skills.Grok:
				file, err = memory.CreateGrok(tgt.Dir, v.name, v.desc)
			default:
				return
			}
			if err != nil {
				reason := errtext.Text(err)
				var ex memory.ExistsError
				if errors.As(err, &ex) {
					reason = m.MemoryNewExists(shortPath(string(ex)))
				}
				a.err = m.MemoryNewError(reason)
				a.markDirty()
				return
			}
			v.open = false
			a.memTab.resetPoll()
			a.openFile(w, file, 0, [2]int{})
			a.markFilesDirty()
			a.markDirty()
		}

		ui.Column().Style(style.Width(440), style.Gap(12)).Children(func() {
			titleText(m.MemoryNewTitle(), fsTitle)
			a.reactive(func() {
				if len(targets) == 0 {
					return
				}
				smallText(m.MemoryNewTargetLabel(), style.Palette.TextMuted)
				ui.Column().Style(style.Gap(2)).Children(func() {
					for i, item := range targets {
						idx := i
						tgt := item
						active := idx == v.target
						scopeLabel := m.MemoryScopeProject()
						if tgt.Scope == memory.ScopeGlobal {
							scopeLabel = m.MemoryScopeGlobal()
						}
						label := m.MemoryGroupLabel(agentTitle(tgt.Agent.String()), scopeLabel)
						row := ui.Row().Key("mem-tgt:"+tgt.Dir).Style(
							style.Padding(6, 12),
							style.Gap(8),
							style.Align(style.Center),
							style.Radius(rControl),
						).Role(ui.RoleRadio).Checked(active).Label(label)
						selectedBg(row, active)
						row.Children(func() {
							agentIcon(tgt.Agent.String(), smallIcon())
							bodyText(label, style.SingleLine(true), style.NoShrink(true))
							smallText(shortPath(tgt.Dir), style.Palette.TextMuted, style.Font(monoFont), style.SingleLine(true), style.Grow(1), style.Shrink(1))
						})
						row.OnClick(func() {
							v.target = idx
							a.markDirty()
						})
					}
				})
				if targets[v.target].Agent == skills.Claude {
					smallText(m.MemoryNewTypeLabel(), style.Palette.TextMuted)
					segmented(
						&v.memType,
						m.MemoryNewTypeLabel(),
						m.MemoryKindFeedback(),
						m.MemoryKindProject(),
						m.MemoryKindUser(),
						m.MemoryKindReference(),
					).OnChange(a.markDirty)
				}
			})
			// 常驻输入框放在 a.reactive 外，避免输入触发重建时 AutoFocus 抢走摘要框焦点。
			nameIn := fieldInput(&v.name, m.MemoryNewNamePlaceholder())
			nameIn.Key("mem-new-name").AutoFocus()
			nameIn.OnChange(a.markDirty)
			nameIn.OnSubmit(submit)
			a.reactive(func() {
				if strings.TrimSpace(v.name) != "" && !memory.ValidSlug(v.name) {
					smallText(m.MemoryNewNameRule(), style.Palette.Danger)
				}
			})
			descIn := fieldInput(&v.desc, m.MemoryNewDescPlaceholder())
			descIn.Key("mem-new-desc")
			descIn.OnChange(a.markDirty)
			descIn.OnSubmit(submit)

			a.reactive(func() {
				valid := w != nil && len(targets) > 0 && memory.ValidSlug(v.name)
				dialogFooter(m.CommonCancel(), func() {
					v.open = false
					a.markDirty()
				}, func() {
					disabledBox(!valid, func() {
						pressable(accentButton(m.CommonNew())).Key("mem-new-submit").OnClick(submit)
					})
				})
			})
		})
	})
}

func (a *app) memoryPreviewDialog() {
	v := &a.memPreview
	openSig := a.dialogOpenSig(&v.open)
	ui.Dialog(openSig, func(_ ui.Element) {
		c := ui.Current()
		m := L()
		ui.Column().Style(style.Width(520), style.Gap(12)).Children(func() {
			titleText(v.title, fsTitle)
			smallText(m.MemoryPreviewSubtitle(agentTitle(v.agent.String())), style.Palette.TextMuted)
			a.reactive(func() {
				body := v.content
				if body == "" {
					body = m.CommonScanning()
				}
				ui.ScrollView().TrackScroll(&v.scroll).Style(style.MaxHeight(380), style.Margin(0, -dialogPad)).Children(func() {
					ui.Box().Style(style.Padding(0, dialogPad)).Children(func() {
						bodyText(body, style.LineHeight(1.5)).Selectable()
					})
				})
			})
			dialogFooter(m.CommonClose(), func() {
				v.open = false
				a.markDirty()
			}, func() {
				pressable(textButton(m.CommonCopy())).OnClick(func() {
					c.WriteClipboard(v.content)
				})
			})
		})
	})
}

func formatCompactBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}
