package app

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/kubai087/kubai-icons/packages/mygo/kubai"

	"posse/internal/agent"
	"posse/internal/botavatar"
	"posse/internal/errtext"
	"posse/internal/store"
	"posse/internal/winkfold"
	"posse/locales"
)

// rolesBoardID 是全局导航栏里「角色」一项的 ID；工作区 ID 都以 w_ 开头，不会冲突。
const rolesBoardID = "roles"

type roleFormState struct {
	busy              bool
	seq               uint64
	id                string
	name              string
	desc              string
	agent             string
	model             string
	modelLabel        string
	effort            string
	origAgent         string
	origModel         string
	origEffort        string
	modelDirty        bool
	permIdx           int // 0=只读 | 1=需审批 | 2=工作区自动 | 3=完全自动
	origPermIdx       int
	origSandbox       string
	color             int
	avatar            string
	avatarData        []byte
	avatarPreview     ui.ImageSource
	avatarRemove      bool
	avatarPicking     bool
	avatarPicker      winkfoldPickerState
	wsID              string
	readOnlyHosts     []string
	trustedScripts    []string
	allowedMCPServers []string
	allowedPlugins    []string
	writePaths        []string
	newWritePath      string
	newHost           string
	newScript         string
	newMCPServer      string
	newPlugin         string
	soul              string
	soulLoaded        bool
	soulDirty         bool
	legacyMigrated    bool
	memory            string
	memoryQuick       string
	memoryLoaded      bool
	memoryDirty       bool
	aiPrompt          string
	aiBusy            bool
	aiNotice          string
	savedSnap         string
	syncedDigest      string
	err               string
}

type rolesView struct {
	loading       bool
	loaded        bool
	retryAfter    time.Time
	reloadPending bool
	loadSeq       uint64
	busy          bool
	list          []store.Bot
	err           string
	notice        string
	noticeUntil   time.Time
	form          roleFormState
	multiPicker   roleMultiPickerState
	repoRoles     []roleDiscovered
	repoWSID      string
	repoLoaded    bool
	repoSeq       uint64
	aiSeq         uint64
}

func (a *app) rolesOwner() *app {
	if owner := a.windowOwner(); owner != nil {
		return owner
	}
	return a
}

// availableGlobalRoles 返回本机已加载的全局角色列表快照（供群聊 @ 检索、添加成员、任务/定时与飞书绑定复用）。
func (a *app) availableGlobalRoles() []store.Bot {
	owner := a.rolesOwner()
	if owner == nil {
		return nil
	}
	return owner.roles.list
}

// ensureRolesLoaded 在本机客户端已就绪且尚未加载全局机器人库时触发一次加载；首次失败后按退避间隔自动重试。
func (a *app) ensureRolesLoaded() {
	owner := a.rolesOwner()
	if owner == nil || !owner.loaded || owner.roles.loaded || owner.roles.loading {
		return
	}
	if !owner.roles.retryAfter.IsZero() && time.Now().Before(owner.roles.retryAfter) {
		return
	}
	owner.loadRoles()
}

// rolesRetryWait 返回机器人列表首次加载失败后距下次自动重试的剩余时长；无需等待时返回 0。
func (a *app) rolesRetryWait() time.Duration {
	owner := a.rolesOwner()
	if owner == nil || owner.roles.loaded || owner.roles.loading || owner.roles.retryAfter.IsZero() {
		return 0
	}
	if d := time.Until(owner.roles.retryAfter); d > 0 {
		return d
	}
	return 0
}

func (a *app) loadRoles() {
	owner := a.rolesOwner()
	if owner.c == nil {
		return
	}
	if owner.roles.loading {
		owner.roles.reloadPending = true
		return
	}
	owner.roles.loading = true
	owner.roles.reloadPending = false
	owner.roles.retryAfter = time.Time{}
	owner.roles.loadSeq++
	seq := owner.roles.loadSeq
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Bots  []store.Bot `json:"bots"`
			Roles []store.Bot `json:"roles"`
		}
		err := client.Call(ctx, "bot.list", nil, &out)
		cancel()
		owner.update(func() {
			if owner.roles.loadSeq != seq {
				return
			}
			owner.roles.loading = false
			if err != nil {
				owner.roles.err = errtext.Text(err)
				// 首次加载失败不锁死 loaded=true，避免启动期 daemon 切换时侧栏永久停留在空态
				if !owner.roles.loaded {
					owner.roles.retryAfter = time.Now().Add(2 * time.Second)
				}
			} else {
				owner.roles.loaded = true
				owner.roles.retryAfter = time.Time{}
				owner.roles.err = ""
				list := out.Bots
				if list == nil {
					list = out.Roles
				}
				owner.roles.list = list
				owner.indexRemoteWorkers()
				if owner.rolesWindowOpen() {
					owner.syncRolesSelectionFromList()
				}
			}
			owner.invalidateAllWindows()
			if owner.roles.reloadPending {
				owner.roles.reloadPending = false
				owner.loadRoles()
			}
		})
	}()
}

func (a *app) rolesSidebarItem() ui.Element {
	owner := a.rolesOwner()
	m := L()
	active := owner.rolesWindowOpen()
	item := navigationButton(rolesBoardID, iconRole, a.moduleLabel(rolesBoardID, m.BotsTitle()), active, nil)
	item.OnClick(func() {
		owner.toggleRolesWindow()
	})
	return item
}

func rolePermIndex(perm string) int {
	return rolePolicyPresetIndex(perm, "")
}

func rolePolicyPresetIndex(perm, sandbox string) int {
	switch perm {
	case store.BotPermReadOnly:
		return 0
	case store.BotPermSkip:
		if strings.EqualFold(strings.TrimSpace(sandbox), agent.SandboxWorkspace) {
			return 2
		}
		return 3
	default:
		return 1
	}
}

func rolePermFromIndex(idx int) string {
	perm, _ := rolePolicyFromPresetIndex(idx)
	return perm
}

func rolePolicyFromPresetIndex(idx int) (perm, sandbox string) {
	switch idx {
	case 0:
		return store.BotPermReadOnly, agent.SandboxReadOnly
	case 2:
		return store.BotPermSkip, agent.SandboxWorkspace
	case 3:
		return store.BotPermSkip, agent.SandboxHost
	default:
		return store.BotPermAsk, agent.SandboxHost
	}
}

func (a *app) saveRoleForm() {
	owner := a.rolesOwner()
	f := &owner.roles.form
	if f.busy || owner.c == nil {
		return
	}
	f.busy = true
	f.err = ""
	f.seq++
	seq := f.seq

	modelName := strings.TrimSpace(f.model)
	effortName := strings.TrimSpace(f.effort)
	if f.agent == "" {
		modelName, effortName = "", ""
	} else if !f.modelDirty && f.id != "" && f.agent == f.origAgent {
		modelName, effortName = f.origModel, f.origEffort
	} else if agentCanConfigureModel(f.agent) && owner.modelsSupported() {
		lm := owner.resolvedPrefModel(f.agent, agentLaunchPref{Model: f.model, Effort: f.effort})
		modelName, effortName = lm.Name, lm.Effort
	}

	if f.permIdx == 0 {
		f.writePaths = nil
		f.newWritePath = ""
	} else {
		f.writePaths = appendUniqueTrimmed(f.writePaths, f.newWritePath)
		f.newWritePath = ""
	}
	f.readOnlyHosts = appendUniqueTrimmed(f.readOnlyHosts, f.newHost)
	f.newHost = ""
	f.trustedScripts = appendUniqueTrimmed(f.trustedScripts, f.newScript)
	f.newScript = ""
	f.allowedMCPServers = appendUniqueTrimmed(f.allowedMCPServers, f.newMCPServer)
	f.newMCPServer = ""
	f.allowedPlugins = appendUniqueTrimmed(f.allowedPlugins, f.newPlugin)
	f.newPlugin = ""

	if strings.TrimSpace(f.memoryQuick) != "" {
		f.memory = appendRoleMemoryNote(f.memory, f.memoryQuick)
		f.memoryQuick = ""
		f.memoryDirty = true
	}

	perm, sandbox := rolePolicyFromPresetIndex(f.permIdx)
	if f.permIdx == f.origPermIdx && f.origSandbox != "" && agent.ValidatePermissionSandbox(perm, f.origSandbox) == nil {
		// 用户未切权限预设时保留经 CLI 配置的细粒度 sandbox（如 ask+workspace）
		sandbox = f.origSandbox
	}
	if f.agent != "" && !agent.SupportsHardReadOnly(f.agent) && perm == store.BotPermReadOnly {
		perm, sandbox = store.BotPermAsk, agent.SandboxHost
	}

	params := map[string]any{
		"id":                 f.id,
		"name":               strings.TrimSpace(f.name),
		"description":        strings.TrimSpace(f.desc),
		"agent":              f.agent,
		"model":              modelName,
		"effort":             effortName,
		"permission":         perm,
		"sandbox":            sandbox,
		"color":              store.NormalizeBotColor(f.color),
		"defaultWorkspaceId": f.wsID,
		"readOnlyHosts":      slices.Clone(f.readOnlyHosts),
		"trustedScripts":     slices.Clone(f.trustedScripts),
		"allowedMcpServers":  nonNilStrings(f.allowedMCPServers),
		"allowedPlugins":     nonNilStrings(f.allowedPlugins),
		"writePaths":         slices.Clone(f.writePaths),
	}
	if f.soulLoaded || f.soulDirty || f.legacyMigrated || f.id == "" {
		params["soul"] = f.soul
	}
	if f.memoryLoaded || f.memoryDirty || f.id == "" {
		params["memory"] = f.memory
	}
	switch {
	case f.avatarRemove:
		params["avatarRemove"] = true
	case len(f.avatarData) > 0:
		params["avatarData"] = slices.Clone(f.avatarData)
	case f.avatar != "":
		params["avatar"] = f.avatar
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		var saved store.Bot
		err := client.Call(ctx, "bot.save", params, &saved)
		cancel()
		owner.update(func() {
			if owner.roles.form.seq != seq {
				return
			}
			owner.roles.form.busy = false
			if err != nil {
				owner.roles.form.err = errtext.Text(err)
				owner.invalidateAllWindows()
				return
			}
			owner.roles.form.err = ""
			owner.roles.form.id = saved.ID
			owner.roles.form.name = saved.Name
			owner.roles.form.desc = saved.Description
			owner.roles.form.avatar = saved.Avatar
			owner.roles.form.avatarData = nil
			owner.roles.form.avatarPreview = nil
			owner.roles.form.avatarRemove = false
			owner.roles.form.avatarPicker.open = false
			owner.roles.form.soulDirty = false
			owner.roles.form.memoryDirty = false
			owner.roles.form.legacyMigrated = false
			owner.roles.form.origAgent = saved.Agent
			owner.roles.form.origModel = saved.Model
			owner.roles.form.origEffort = saved.Effort
			owner.roles.form.modelDirty = false
			owner.roles.form.allowedMCPServers = slices.Clone(saved.AllowedMCPServers)
			owner.roles.form.allowedPlugins = slices.Clone(saved.AllowedPlugins)
			owner.roles.form.syncedDigest = roleBotDigest(saved)
			owner.roles.form.savedSnap = snapshotRoleForm(&owner.roles.form)

			if saved.ID != "" {
				if idx := slices.IndexFunc(owner.roles.list, func(x store.Bot) bool { return x.ID == saved.ID }); idx >= 0 {
					owner.roles.list[idx] = saved
				} else {
					owner.roles.list = append(owner.roles.list, saved)
				}
				owner.rolesWin.selectedBotID = saved.ID
				owner.loadRoleDetail(saved.ID, owner.roles.form.seq)
			}

			owner.loadRoles()
			owner.refresh()
			owner.invalidateAllWindows()
		})
	}()
}

// pickRoleAvatar 打开系统选图窗口并离线裁成正方形透明 PNG，支持常见位图与 SVG。
func (a *app) pickRoleAvatar(m locales.Messages, seq uint64) {
	owner := a.rolesOwner()
	parent := owner.rolesDialogParent()
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:      parent,
		Title:       m.BotsAvatarPickTitle(),
		ButtonLabel: m.BotsAvatarChoose(),
		Filters: []mygo.FileFilter{{
			Name:       m.SettingsProfileImages(),
			Extensions: []string{"png", "jpg", "jpeg", "gif", "webp", "svg"},
		}},
	})
	var (
		pngData []byte
		preview ui.ImageSource
	)
	if err == nil && len(paths) > 0 {
		pngData, err = normalizeRoleAvatarFile(paths[0])
		if err == nil {
			preview, err = ui.DecodeBitmap(pngData)
		}
	}
	owner.update(func() {
		f := &owner.roles.form
		f.avatarPicking = false
		if !owner.rolesWindowOpen() || f.seq != seq {
			return
		}
		switch {
		case err != nil:
			f.err = m.BotsAvatarImageError()
		case preview != nil:
			f.avatarData = pngData
			f.avatarPreview = preview
			f.avatarRemove = false
			f.err = ""
		}
		owner.invalidateAllWindows()
	})
}

func normalizeRoleAvatarFile(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > botavatar.MaxSource {
		return nil, botavatar.ErrBadAvatar
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(filepath.Ext(path), ".svg") {
		svg, err := ui.ParseSVG(raw)
		if err != nil {
			return nil, botavatar.ErrBadAvatar
		}
		return botavatar.NormalizeImage(rasterSVG(svg, botavatar.Side))
	}
	return botavatar.Normalize(raw)
}

func (a *app) deleteRole(id string) {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.c == nil {
		return
	}
	owner.roles.busy = true
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := client.Call(ctx, "bot.delete", map[string]string{"id": id}, nil)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				owner.roles.err = errtext.Text(err)
				owner.invalidateAllWindows()
				return
			}
			owner.roles.err = ""
			owner.roles.list = slices.DeleteFunc(owner.roles.list, func(x store.Bot) bool { return x.ID == id })
			owner.roles.multiPicker.selected = slices.DeleteFunc(owner.roles.multiPicker.selected, func(x string) bool { return x == id })
			if owner.rolesWin.selectedBotID == id {
				owner.rolesWin.selectedBotID = ""
				owner.roles.form = roleFormState{seq: owner.roles.form.seq + 1}
				owner.ensureRolesSelection()
			}
			owner.loadRoles()
			owner.invalidateAllWindows()
		})
	}()
}

func (a *app) importRolePresets(m locales.Messages) {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.c == nil {
		return
	}
	owner.roles.busy = true
	presets := []map[string]any{
		{
			"name":        m.BotsPresetArchitectName(),
			"description": m.BotsPresetArchitectDesc(),
			"permission":  store.BotPermReadOnly,
			"color":       0,
		},
		{
			"name":        m.BotsPresetFrontendName(),
			"description": m.BotsPresetFrontendDesc(),
			"permission":  store.BotPermAsk,
			"color":       1,
		},
		{
			"name":        m.BotsPresetBackendName(),
			"description": m.BotsPresetBackendDesc(),
			"permission":  store.BotPermAsk,
			"color":       2,
		},
		{
			"name":        m.BotsPresetReviewerName(),
			"description": m.BotsPresetReviewerDesc(),
			"permission":  store.BotPermReadOnly,
			"color":       3,
		},
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Added []store.Bot `json:"added"`
			Roles []store.Bot `json:"roles"`
		}
		err := client.Call(ctx, "bot.presets", map[string]any{"roles": presets}, &out)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				owner.roles.err = errtext.Text(err)
				owner.invalidateAllWindows()
				return
			}
			owner.roles.err = ""
			owner.roles.loadSeq++
			owner.roles.loading = false
			owner.roles.reloadPending = false
			owner.roles.list = out.Roles
			owner.roles.loaded = true
			if len(out.Added) > 0 {
				owner.roles.notice = m.BotsPresetsAdded(len(out.Added))
			} else {
				owner.roles.notice = m.BotsPresetsAllExist()
			}
			owner.roles.noticeUntil = time.Now().Add(4 * time.Second)
			owner.ensureRolesSelection()
			owner.invalidateAllWindows()
		})
	}()
}

// roleAvatarImage 从 $POSSE_HOME/role-avatars/<sha>.png 读取并缓存角色自定义头像位图。
func (a *app) roleAvatarImage(sha string) ui.ImageSource {
	if sha == "" {
		return nil
	}
	owner := a.rolesOwner()
	if owner == nil {
		return nil
	}
	if owner.roleAvatars == nil {
		owner.roleAvatars = map[string]avatarEntry{}
	}
	e, ok := owner.roleAvatars[sha]
	if ok && (e.img != nil || time.Since(e.checked) < 3*time.Second) || owner.home == "" {
		return e.img
	}
	e = avatarEntry{checked: time.Now()}
	if data, err := botavatar.Read(owner.home, sha); err == nil {
		if bm, err := ui.DecodeBitmap(data); err == nil {
			e.img = bm
		}
	}
	owner.roleAvatars[sha] = e
	return e.img
}

// roleAvatarView 绘制统一风格的圆形角色头像：优先使用预览图、自定义上传图或选中的内置 Winkfold 头像，
// 未自定义时按机器人 ID 确定性分配内置 Winkfold 头像。
func (a *app) roleAvatarView(preview ui.ImageSource, avatarRef, seed, name string, colorIdx int, size float32, bgOver *s.Color) ui.Element {
	c := ui.Current()
	t := c.Theme()
	accent := dataColor(t, store.NormalizeBotColor(colorIdx))
	bg := soft(t, accent)
	if bgOver != nil {
		bg = bg.Over(*bgOver)
	}
	img := preview
	if img == nil && avatarRef != "" && !winkfold.ValidRef(avatarRef) {
		img = a.roleAvatarImage(avatarRef)
	}
	box := ui.Box().Style(s.Width(size), s.Height(size), s.Radius(full(size)), s.Background(bg), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true))
	if img != nil {
		return box.Children(func() {
			ui.Image(func() ui.ImageSource { return img }).Fit(ui.Cover).Style(s.Width(size), s.Height(size), s.Radius(full(size)))
		})
	}
	it := winkfold.Resolve(avatarRef, winkfold.DefaultPackBot, cmp.Or(seed, name))
	return box.Children(func() {
		winkfoldAvatarImage(it, size, full(size))
	})
}

func (a *app) roleAvatar(r store.Bot, size float32) ui.Element {
	return a.roleAvatarView(nil, r.Avatar, r.ID, r.Name, r.Color, size, nil)
}

func (a *app) memberRoleAvatar(roleID, fallbackAgent string, size float32) ui.Element {
	if roleID != "" {
		if r := a.findGlobalRole(roleID); r != nil {
			return a.roleAvatar(*r, size)
		}
	}
	return agentTile(fallbackAgent, size)
}

func rolePermBadge(m locales.Messages, perm string) {
	rolePolicyBadge(m, perm, "")
}

func rolePolicyBadge(m locales.Messages, perm, sandbox string) {
	c := ui.Current()
	t, p := c.Theme(), colors(c.Theme())
	label, bg, fg := m.BotsPermAsk(), soft(t, p.honey), p.honey
	switch perm {
	case store.BotPermReadOnly:
		label, bg, fg = m.BotsPermReadOnly(), soft(t, p.sky), p.sky
	case store.BotPermSkip:
		if strings.EqualFold(strings.TrimSpace(sandbox), agent.SandboxWorkspace) {
			label, bg, fg = m.BotsPermWorkspace(), soft(t, p.sage), p.sage
		} else {
			label, bg, fg = m.BotsPermSkip(), p.fill, s.Palette.TextMuted
		}
	}
	ui.Box().Style(s.Padding(2, 6), s.Radius(rSmall), s.Background(bg), s.NoShrink(true)).Children(func() {
		ui.Text(label).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(fg), s.SingleLine(true))
	})
}

func (a *app) rolesErrorBanner(m locales.Messages) {
	c := ui.Current()
	t := currentTheme(c)
	ui.Row().Style(s.Padding(8, 12), s.Gap(8), s.Radius(rControl), s.Background(soft(t, s.Palette.Danger)), s.Align(s.Center)).Children(func() {
		ui.Text(a.roles.err).Style(s.FontSize(fsBody), s.TextColor(s.Palette.Danger), s.Grow(1), s.Shrink(1))
		pressable(textButton(m.CommonRetry())).Disabled(a.roles.loading).OnClick(func() {
			a.roles.err = ""
			a.loadRoles()
			a.markRolesDirty()
		})
		iconButtonSized(iconClose, m.CommonClose(), miniBox(), fsSmall).OnClick(func() {
			a.roles.err = ""
			a.markRolesDirty()
		})
	})
}

func (a *app) rolesSandboxAlertBanner(m locales.Messages) {
	_, detail, failing := a.sandboxAlertDetail()
	if !failing {
		return
	}
	c := ui.Current()
	t := currentTheme(c)
	ui.Row().Key("rw-sandbox-alert").Style(s.Padding(8, 12), s.Gap(8), s.Radius(rControl), s.Background(soft(t, s.Palette.Danger)), s.Align(s.Start)).Children(func() {
		styledIcon(iconInfo, smallIcon(), s.Palette.Danger)
		ui.Column().Style(s.Gap(2), s.Grow(1), s.Shrink(1), s.MinWidth(0)).Children(func() {
			ui.Text(m.SandboxAlertTitle()).Style(s.FontSize(fsBody), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.Danger))
			ui.Text(m.SandboxAlertBody(detail)).Style(s.FontSize(fsSmall), s.LineHeight(1.45), s.TextColor(s.Palette.Danger))
		})
	})
}

func (a *app) rolesEmptyState(m locales.Messages) {
	owner := a.rolesOwner()
	ui.Column().Style(s.Padding(24, 16), s.Gap(12), s.Align(s.Center)).Children(func() {
		kubaiEmptyIcon(kubai.BotSparkle(), tileLarge(), s.Palette.Accent)
		titleText(m.BotsEmptyTitle(), fsTitle)
		ui.Row().Style(s.Gap(8)).Children(func() {
			pressable(accentButton(m.BotsImportPresets())).Disabled(owner.roles.busy || owner.roles.form.busy).OnClick(func() {
				owner.importRolePresets(m)
				owner.markDirty()
			})
			pressable(textButton(m.BotsImportEllipsis())).Disabled(owner.roles.form.busy).OnClick(func() {
				owner.openBotImportDialog()
			})
			pressable(textButton(m.BotsNew())).Disabled(owner.roles.form.busy).OnClick(func() {
				owner.startNewRoleDraftInWindow()
				owner.markRolesDirty()
			})
		})
	})
}

func (a *app) workspaceLabel(m locales.Messages, w workspace) string {
	proj := a.workspaceProjectTitle(m, w)
	if w.Kind == "main" {
		return proj
	}
	return proj + " / " + w.Name
}

func roleMenuTail(m locales.Messages, r store.Bot) {
	ui.Row().Style(s.Gap(6), s.Align(s.Center), s.NoShrink(true)).Children(func() {
		if r.Agent != "" {
			ui.Text(agentTitle(r.Agent)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
		}
		rolePolicyBadge(m, r.Permission, r.Sandbox)
	})
}
