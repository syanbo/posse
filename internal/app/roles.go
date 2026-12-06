package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/roleavatar"
	"posse/internal/store"
	"posse/locales"
)

// rolesBoardID 是全局导航栏里「角色」一项的 ID；工作区 ID 都以 w_ 开头，不会冲突。
const rolesBoardID = "roles"

type roleFormState struct {
	busy           bool
	seq            uint64
	id             string
	name           string
	desc           string
	agent          string
	model          string
	modelLabel     string
	effort         string
	origAgent      string
	origModel      string
	origEffort     string
	modelDirty     bool
	permIdx        int // 0=只读 | 1=需审批 | 2=自动
	color          int
	avatar         string
	avatarData     []byte
	avatarPreview  ui.ImageSource
	avatarRemove   bool
	avatarPicking  bool
	wsID           string
	readOnlyHosts  []string
	trustedScripts []string
	skills         []string
	writePaths     []string
	skillSearch    string
	newWritePath   string
	newHost        string
	newScript      string
	soul           string
	soulLoaded     bool
	soulDirty      bool
	legacyMigrated bool
	memory         string
	memoryQuick    string
	memoryLoaded   bool
	memoryLoading  bool
	memoryDirty    bool
	aiPrompt       string
	aiBusy         bool
	aiNotice       string
	savedSnap      string
	err            string
}

type rolesView struct {
	loading       bool
	loaded        bool
	reloadPending bool
	loadSeq       uint64
	busy          bool
	list          []store.Role
	err           string
	notice        string
	noticeUntil   time.Time
	form          roleFormState
	multiPicker   roleMultiPickerState
	repoRoles     []roleDiscovered
	repoWSID      string
	repoLoaded    bool
	repoSeq       uint64
	skillOptions  []roleSkillOption
	skillsDir     string
	skillsLoaded  bool
	skillsLoading bool
	skillsSeq     uint64
	aiSeq         uint64
	squads        []store.Squad
	squadsLoaded  bool
	squadsLoading bool
	squadsReload  bool
	squadsSeq     uint64
	squadForm     squadFormState
}

func (a *app) rolesOwner() *app {
	if owner := a.windowOwner(); owner != nil {
		return owner
	}
	return a
}

// availableGlobalRoles 返回本机已加载的全局角色列表快照（供群聊 @ 检索、添加成员、任务/定时与飞书绑定复用）。
func (a *app) availableGlobalRoles() []store.Role {
	owner := a.rolesOwner()
	if owner == nil {
		return nil
	}
	return owner.roles.list
}

// ensureRolesLoaded 在本机客户端已就绪且尚未加载全局角色库时触发一次加载，确保群聊/飞书等入口及时拿到角色头像。
func (a *app) ensureRolesLoaded() {
	owner := a.rolesOwner()
	if owner != nil && owner.loaded && !owner.roles.loaded && !owner.roles.loading {
		owner.loadRoles()
	}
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
	owner.roles.loadSeq++
	seq := owner.roles.loadSeq
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Roles []store.Role `json:"roles"`
		}
		err := client.Call(ctx, "role.list", nil, &out)
		cancel()
		owner.update(func() {
			if owner.roles.loadSeq != seq {
				return
			}
			owner.roles.loading = false
			owner.roles.loaded = true
			if err != nil {
				owner.roles.err = errtext.Text(err)
			} else {
				owner.roles.err = ""
				owner.roles.list = out.Roles
				if owner.rolesWindowOpen() {
					owner.ensureRolesSelection()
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

func (a *app) rolesSidebarItem(c *ui.Context) ui.Element {
	owner := a.rolesOwner()
	m := L(c)
	active := owner.rolesWindowOpen()
	item := navigationButton(c, rolesBoardID, iconRole, a.moduleLabel(c, rolesBoardID, m.RolesTitle()), active, nil)
	if item.Clicked() {
		owner.toggleRolesWindow()
	}
	return item
}

func rolePermIndex(perm string) int {
	switch perm {
	case store.RolePermReadOnly:
		return 0
	case store.RolePermSkip:
		return 2
	default:
		return 1
	}
}

func rolePermFromIndex(idx int) string {
	switch idx {
	case 0:
		return store.RolePermReadOnly
	case 2:
		return store.RolePermSkip
	default:
		return store.RolePermAsk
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

	if strings.TrimSpace(f.memoryQuick) != "" {
		f.memory = appendRoleMemoryNote(f.memory, f.memoryQuick)
		f.memoryQuick = ""
		f.memoryDirty = true
	}

	perm := rolePermFromIndex(f.permIdx)
	if f.agent == "grok" && perm == store.RolePermReadOnly {
		perm = store.RolePermAsk
	}

	params := map[string]any{
		"id":                 f.id,
		"name":               strings.TrimSpace(f.name),
		"description":        strings.TrimSpace(f.desc),
		"agent":              f.agent,
		"model":              modelName,
		"effort":             effortName,
		"permission":         perm,
		"color":              store.NormalizeRoleColor(f.color),
		"defaultWorkspaceId": f.wsID,
		"readOnlyHosts":      slices.Clone(f.readOnlyHosts),
		"trustedScripts":     slices.Clone(f.trustedScripts),
		"skills":             slices.Clone(f.skills),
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
		var saved store.Role
		err := client.Call(ctx, "role.save", params, &saved)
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
			owner.roles.form.avatar = saved.Avatar
			owner.roles.form.avatarData = nil
			owner.roles.form.avatarPreview = nil
			owner.roles.form.avatarRemove = false
			owner.roles.form.soulDirty = false
			owner.roles.form.memoryDirty = false
			owner.roles.form.legacyMigrated = false
			owner.roles.form.origAgent = saved.Agent
			owner.roles.form.origModel = saved.Model
			owner.roles.form.origEffort = saved.Effort
			owner.roles.form.modelDirty = false
			owner.roles.form.savedSnap = snapshotRoleForm(&owner.roles.form)

			if saved.ID != "" {
				if idx := slices.IndexFunc(owner.roles.list, func(x store.Role) bool { return x.ID == saved.ID }); idx >= 0 {
					owner.roles.list[idx] = saved
				} else {
					owner.roles.list = append(owner.roles.list, saved)
				}
				owner.rolesWin.selectedRoleID = saved.ID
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
		Title:       m.RolesAvatarPickTitle(),
		ButtonLabel: m.RolesAvatarChoose(),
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
			f.err = m.RolesAvatarImageError()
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
	if err != nil || !st.Mode().IsRegular() || st.Size() > roleavatar.MaxSource {
		return nil, roleavatar.ErrBadAvatar
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(filepath.Ext(path), ".svg") {
		svg, err := ui.ParseSVG(raw)
		if err != nil {
			return nil, roleavatar.ErrBadAvatar
		}
		return roleavatar.NormalizeImage(rasterSVG(svg, roleavatar.Side))
	}
	return roleavatar.Normalize(raw)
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
		err := client.Call(ctx, "role.delete", map[string]string{"id": id}, nil)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				owner.roles.err = errtext.Text(err)
				owner.invalidateAllWindows()
				return
			}
			owner.roles.err = ""
			owner.roles.list = slices.DeleteFunc(owner.roles.list, func(x store.Role) bool { return x.ID == id })
			owner.roles.multiPicker.selected = slices.DeleteFunc(owner.roles.multiPicker.selected, func(x string) bool { return x == id })
			if owner.rolesWin.selectedRoleID == id {
				owner.rolesWin.selectedRoleID = ""
				owner.roles.form.savedSnap = ""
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
			"name":        m.RolesPresetArchitectName(),
			"description": m.RolesPresetArchitectDesc(),
			"permission":  store.RolePermReadOnly,
			"color":       0,
		},
		{
			"name":        m.RolesPresetFrontendName(),
			"description": m.RolesPresetFrontendDesc(),
			"permission":  store.RolePermAsk,
			"color":       1,
		},
		{
			"name":        m.RolesPresetBackendName(),
			"description": m.RolesPresetBackendDesc(),
			"permission":  store.RolePermAsk,
			"color":       2,
		},
		{
			"name":        m.RolesPresetReviewerName(),
			"description": m.RolesPresetReviewerDesc(),
			"permission":  store.RolePermReadOnly,
			"color":       3,
		},
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Added []store.Role `json:"added"`
			Roles []store.Role `json:"roles"`
		}
		err := client.Call(ctx, "role.presets", map[string]any{"roles": presets}, &out)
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
				owner.roles.notice = m.RolesPresetsAdded(len(out.Added))
			} else {
				owner.roles.notice = m.RolesPresetsAllExist()
			}
			owner.roles.noticeUntil = time.Now().Add(4 * time.Second)
			owner.ensureRolesSelection()
			owner.invalidateAllWindows()
		})
	}()
}

func roleInitial(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "?"
	}
	r, _ := utf8.DecodeRuneInString(name)
	return strings.ToUpper(string(r))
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
	if data, err := roleavatar.Read(owner.home, sha); err == nil {
		if bm, err := ui.DecodeBitmap(data); err == nil {
			e.img = bm
		}
	}
	owner.roleAvatars[sha] = e
	return e.img
}

// roleAvatarView 绘制统一风格的圆形角色头像：有自定义图片时保留透明底并铺在色标淡底圆内，否则绘制圆形色标首字。
func (a *app) roleAvatarView(c *ui.Context, preview ui.ImageSource, sha, name string, colorIdx int, size float32, bgOver *ui.Color) ui.Element {
	t := c.Theme()
	accent := dataColor(t, store.NormalizeRoleColor(colorIdx))
	bg := soft(t, accent)
	if bgOver != nil {
		bg = bg.Over(*bgOver)
	}
	img := preview
	if img == nil && sha != "" {
		img = a.roleAvatarImage(sha)
	}
	box := ui.Box(c).Size(size, size).Radius(full(size)).Background(bg).Center().Shrink(0)
	if img != nil {
		return box.Children(func() {
			ui.Image(c, img).Size(size, size).Fit(ui.Cover).Radius(full(size))
		})
	}
	ch := roleInitial(name)
	fontSize, weight := fsSmall, fwMedium
	switch {
	case size >= tileLarge():
		fontSize, weight = fsPage, fwBold
	case size >= tileMedium():
		fontSize, weight = fsTitle, fwBold
	}
	if w, _ := c.MeasureText(0, ui.Span{Text: ch, Size: fontSize, Weight: weight}); w > size*0.72 {
		fontSize *= size * 0.72 / w
	}
	return box.Children(func() {
		ui.Text(c, ch).FontSize(fontSize).FontWeight(weight).TextColor(accent).SingleLine()
	})
}

func (a *app) roleAvatar(c *ui.Context, r store.Role, size float32) ui.Element {
	return a.roleAvatarView(c, nil, r.Avatar, r.Name, r.Color, size, nil)
}

func (a *app) memberRoleAvatar(c *ui.Context, roleID, fallbackAgent string, size float32) ui.Element {
	if roleID != "" {
		if r := a.findGlobalRole(roleID); r != nil {
			return a.roleAvatar(c, *r, size)
		}
	}
	return agentTile(c, fallbackAgent, size)
}

func rolePermBadge(c *ui.Context, m locales.Messages, perm string) {
	t, p := c.Theme(), colors(c.Theme())
	label, bg, fg := m.RolesPermAsk(), soft(t, p.honey), p.honey
	switch perm {
	case store.RolePermReadOnly:
		label, bg, fg = m.RolesPermReadOnly(), soft(t, p.sky), p.sky
	case store.RolePermSkip:
		label, bg, fg = m.RolesPermSkip(), p.fill, t.TextMuted
	}
	ui.Box(c).Padding(2, 6).Radius(rSmall).Background(bg).Shrink(0).Children(func() {
		ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).TextColor(fg).SingleLine()
	})
}

func (a *app) rolesErrorBanner(c *ui.Context, m locales.Messages) {
	t := c.Theme()
	ui.Row(c).Padding(8, 12).Gap(8).Radius(rControl).Background(soft(t, t.Danger)).AlignItems(ui.Center).Children(func() {
		ui.Text(c, a.roles.err).FontSize(fsBody).TextColor(t.Danger).Grow(1).Shrink(1)
		if pressable(textButton(c.Key("roles-err-retry"), m.CommonRetry())).Disabled(a.roles.loading).Clicked() {
			a.roles.err = ""
			a.loadRoles()
		}
		if iconButtonSized(c.Key("roles-err-close"), iconClose, m.CommonClose(), miniBox(), fsSmall).Clicked() {
			a.roles.err = ""
		}
	})
}

func (a *app) rolesEmptyState(c *ui.Context, m locales.Messages) {
	owner := a.rolesOwner()
	t := c.Theme()
	ui.Column(c).Padding(24, 16).Gap(12).AlignItems(ui.Center).Children(func() {
		tile(c, iconRole, tileLarge(), colors(t).tint, t.Accent)
		ui.Column(c).Gap(6).AlignItems(ui.Center).MaxWidth(sz(380)).Children(func() {
			titleText(c, m.RolesEmptyTitle(), fsTitle)
			ui.Text(c, m.RolesEmptyNote()).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5).TextAlign(ui.Center).Wrap()
		})
		ui.Row(c).Gap(8).Children(func() {
			if pressable(accentButton(c.Key("roles-empty-presets"), m.RolesImportPresets())).Disabled(owner.roles.busy || owner.roles.form.busy).Clicked() {
				owner.importRolePresets(m)
			}
			if pressable(textButton(c.Key("roles-empty-new"), m.RolesNew())).Disabled(owner.roles.form.busy).Clicked() {
				owner.startNewRoleDraftInWindow()
			}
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

func roleSelectDot(c *ui.Context, selected bool) {
	t, p := c.Theme(), colors(c.Theme())
	szDot := iconSize
	if selected {
		ui.Box(c).Size(szDot, szDot).Radius(full(szDot)).Background(t.Accent).Center().Shrink(0).Children(func() {
			ui.Icon(c, iconCheck).FontSize(fsSmall).TextColor(t.AccentText)
		})
		return
	}
	ui.Box(c).Size(szDot, szDot).Radius(full(szDot)).Background(ui.Transparent).BorderWidth(hairline).BorderColor(p.line).Shrink(0)
}

func roleMenuTail(c *ui.Context, m locales.Messages, r store.Role) {
	t := c.Theme()
	ui.Row(c).Gap(6).AlignItems(ui.Center).Shrink(0).Children(func() {
		if r.Agent != "" {
			ui.Text(c, agentTitle(r.Agent)).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
		}
		rolePermBadge(c, m, r.Permission)
	})
}
