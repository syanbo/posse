package app

import (
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/skills"
	"posse/locales"
)

// posseSkillsView 是 Posse 自带技能的安装情况（internal/skills 的 posse.go）：侧栏的安装提示和技能页的状态行用它。
// 打开窗口时读一次，装、删、重扫技能后再读（测试里不开窗口，不读本机的技能目录，也就不出提示）。
type posseSkillsView struct {
	st      skills.PosseState
	read    bool
	reading bool
	again   bool   // 读的时候又要读（刚装完）：这次读完再读一遍，免得留下装之前的结果
	gen     uint64 // 同步写入状态时自增，防止早先启动的异步读盘用旧快照覆盖新状态
	err     string // 内置技能设置页就地展示的操作失败提示
}

// readPosseSkills 在后台重读安装情况。
func (a *app) readPosseSkills() {
	p := &a.posseSkills
	if p.reading {
		p.again = true
		return
	}
	p.reading = true
	p.gen++
	reqGen := p.gen
	skillsWork.Add(1)
	go func() {
		defer skillsWork.Done()
		st := skills.ReadPosse(homeDir)
		a.update(func() {
			p.reading = false
			if reqGen == p.gen {
				p.st, p.read = st, true
			}
			if p.again {
				p.again = false
				a.readPosseSkills()
			}
		})
	}()
}

// posseSkillDisabled 报告用户是否在设置页主动关闭了该 Posse 核心内置技能。
func (a *app) posseSkillDisabled(name string) bool {
	return slices.Contains(a.state.DisabledPosseSkills, name)
}

func (a *app) setPosseSkillDisabled(name string, disabled bool) {
	if disabled {
		if !slices.Contains(a.state.DisabledPosseSkills, name) {
			a.state.DisabledPosseSkills = append(a.state.DisabledPosseSkills, name)
			a.saveState()
		}
		return
	}
	if idx := slices.Index(a.state.DisabledPosseSkills, name); idx >= 0 {
		a.state.DisabledPosseSkills = slices.Delete(a.state.DisabledPosseSkills, idx, idx+1)
		a.saveState()
	}
}

// pendingPosseSkills 返回待安装或待更新的核心内置技能，跳过用户在设置页主动关闭的技能。
func (a *app) pendingPosseSkills() []string {
	return a.posseSkills.st.PendingExcluding(a.state.DisabledPosseSkills)
}

// togglePosseCoreSkill 开启（同步安装/更新）或关闭（安全移除并记住禁用）单个 Posse 核心内置技能。
func (a *app) togglePosseCoreSkill(name string, enable bool) {
	owner := a.windowOwner()
	owner.posseSkills.err = ""
	if enable {
		owner.setPosseSkillDisabled(name, false)
		if err := skills.SyncPosseSkill(homeDir, name, !owner.state.PosseSyncClaudeOff, !owner.state.PosseSyncAntigravityOff); err != nil {
			msg := errtext.Text(err)
			owner.err, owner.posseSkills.err = msg, msg
		}
	} else {
		if err := skills.RemovePosseSkill(homeDir, name); err != nil {
			msg := errtext.Text(err)
			owner.err, owner.posseSkills.err = msg, msg
			owner.markSettingsDirty()
			owner.markDirty()
			return
		}
		owner.setPosseSkillDisabled(name, true)
	}
	owner.posseSkills.gen++
	owner.posseSkills.st, owner.posseSkills.read = skills.ReadPosse(homeDir), true
	if owner.skills.visible {
		owner.scanSkills()
	}
	owner.markSettingsDirty()
	owner.markDirty()
}

// fixAllPosseCoreSkills 批量更新或恢复所有未关闭的待处理核心内置技能。
func (a *app) fixAllPosseCoreSkills() {
	owner := a.windowOwner()
	owner.posseSkills.err = ""
	st := skills.ReadPosse(homeDir)
	owner.posseSkills.gen++
	owner.posseSkills.st, owner.posseSkills.read = st, true
	for _, name := range st.PendingExcluding(owner.state.DisabledPosseSkills) {
		if err := skills.SyncPosseSkill(homeDir, name, !owner.state.PosseSyncClaudeOff, !owner.state.PosseSyncAntigravityOff); err != nil {
			msg := errtext.Text(err)
			owner.err, owner.posseSkills.err = msg, msg
			break
		}
	}
	owner.posseSkills.gen++
	owner.posseSkills.st, owner.posseSkills.read = skills.ReadPosse(homeDir), true
	if owner.skills.visible {
		owner.scanSkills()
	}
	owner.markSettingsDirty()
	owner.markDirty()
}

// setPosseSyncTarget 开启或关闭指定 Agent 目录（Claude / Antigravity）对 Posse 核心技能的相对软链同步。
func (a *app) setPosseSyncTarget(target string, enabled bool) {
	owner := a.windowOwner()
	owner.posseSkills.err = ""
	switch target {
	case skills.PosseSyncTargetClaude:
		owner.state.PosseSyncClaudeOff = !enabled
	case skills.PosseSyncTargetAntigravity:
		owner.state.PosseSyncAntigravityOff = !enabled
	default:
		return
	}
	owner.saveState()
	if err := skills.SetPosseSyncTarget(homeDir, target, enabled); err != nil {
		msg := errtext.Text(err)
		owner.err, owner.posseSkills.err = msg, msg
	}
	owner.posseSkills.gen++
	owner.posseSkills.st, owner.posseSkills.read = skills.ReadPosse(homeDir), true
	if owner.skills.visible {
		owner.scanSkills()
	}
	owner.markSettingsDirty()
	owner.markDirty()
}

// installPosseSkills 装上没装的、更新旧了的 Posse 技能。之前是直接复制装的、或者没有工作区建不了跑命令的终端时直接复制；
// 别的经 npx skills 在对话框里跑，失败了对话框里可以改成直接复制。
func (a *app) installPosseSkills(m locales.Messages) {
	// 按磁盘上现在的样子算：提示出来之后用户可能自己放了同名技能，npx 会直接覆盖它
	st := skills.ReadPosse(homeDir)
	a.posseSkills.st, a.posseSkills.read = st, true
	names := st.PendingExcluding(a.state.DisabledPosseSkills)
	if len(names) == 0 {
		return
	}
	claude := st.LinkClaude() && !a.state.PosseSyncClaudeOff
	w := a.skillsWorkspace()
	if st.Installed() && !st.NPX || w == nil {
		a.copyPosseSkills(names, claude)
		return
	}
	src, err := skills.WritePosseSource()
	if err != nil {
		a.err = errtext.Text(err)
		return
	}
	title := m.SkillsPosseRunTitle()
	if st.Installed() {
		title = m.SkillsPosseUpdateRunTitle()
	}
	line := skills.PosseInstallLineForTargets(src, homeDir, names, claude, !a.state.PosseSyncAntigravityOff)
	a.askSkillCommand(m, title, m.SkillsPosseRunBody(strings.Join(names, m.SkillsListSeparator())), line, w, false)
	a.skillRun.anyWS = true
	a.skillRun.posse, a.skillRun.posseNames, a.skillRun.posseClaude = true, names, claude
	a.startSkillRun(m)
}

// copyPosseSkills 不经 npx 直接放好技能文件，完了重读、重扫。
func (a *app) copyPosseSkills(names []string, claude bool) {
	for _, name := range names {
		if err := skills.SyncPosseSkill(homeDir, name, claude, !a.state.PosseSyncAntigravityOff); err != nil {
			a.err = errtext.Text(err)
			break
		}
	}
	a.posseSkillsChanged()
}

// posseSkillsChanged 在装、删技能后重读安装情况，技能页开着时一起重扫。
func (a *app) posseSkillsChanged() {
	a.readPosseSkills()
	if a.skills.visible {
		a.scanSkills()
	}
}

// posseSkillsBar 是侧栏底部的安装提示：Posse 技能没装或旧了，且这一版的技能还没提示过时出现，关掉后同一版不再出现，
// 技能页里照样能装。
func (a *app) posseSkillsBar() {
	p := &a.posseSkills
	if !a.loaded || !p.read {
		return
	}
	version := skills.PosseVersion()
	if len(a.pendingPosseSkills()) == 0 || a.state.PosseSkillsPrompted == version {
		return
	}
	m := L()
	title, body, verb := m.SidebarPosseSkillsTitle(), m.SidebarPosseSkillsBody(), m.SkillsPosseInstall()
	if p.st.Installed() {
		title, body, verb = m.SidebarPosseSkillsUpdateTitle(), "", m.SkillsUpdate()
	}
	dismiss := func() {
		a.state.PosseSkillsPrompted = version
		a.saveState()
		a.markDirty()
	}
	sideNotice(false, title, body, dismiss, func() {
		ui.Row().Style(s.Gap(8), s.Wrap(true), s.Align(s.Center)).Children(func() {
			b := pressable(accentButton(verb))
			if a.skillRun.open {
				b.Disabled(true)
			}
			b.OnClick(func() {
				a.installPosseSkills(m)
				a.markDirty()
			})
			pressable(textButton(m.SidebarPosseSkillsView())).OnClick(func() {
				a.openBoard(skillsBoardID)
				owner := a.moduleOwner(skillsBoardID)
				owner.skills.page = 0
				if owner.state.SidebarHidden {
					owner.toggleSidebar()
				}
				a.markDirty()
			})
		})
	})
}

// posseSkillsLine 是技能页列表顶上 Posse 技能的状态：没装、有更新时给按钮，有同名占着的写出来。
func (a *app) posseSkillsLine() {
	_, p := curPalette()
	m := L()
	st := a.posseSkills.st
	if !a.posseSkills.read {
		return
	}
	pending := len(a.pendingPosseSkills()) > 0
	if !pending && len(st.Taken) == 0 {
		return
	}
	ui.Column().Style(s.Margin(0, navEnd, 4, trafficLightX-navPad), s.Padding(8, navPad), s.Gap(6), s.Radius(rControl), s.Background(p.tint)).Children(func() {
		if pending {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				styledIcon(iconSkill, iconSize, s.Palette.Accent)
				text, verb := m.SkillsPosseMissing(), m.SkillsPosseInstall()
				if st.Installed() {
					text, verb = m.SkillsPosseOutdated(), m.SkillsUpdate()
				}
				bodyText(text, s.Grow(1), s.Shrink(1))
				pressable(accentButton(verb)).OnClick(func() {
					a.installPosseSkills(m)
				})
			})
		}
		if len(st.Taken) > 0 {
			mutedText(m.SkillsPosseTaken(strings.Join(st.Taken, m.SkillsListSeparator())), s.LineHeight(1.45))
		}
	})
}
