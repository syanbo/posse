package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/lark"
	"posse/internal/roleavatar"
	"posse/internal/store"
	"posse/locales"
)

// rolesBoardID 是全局导航栏里「角色」一项的 ID；工作区 ID 都以 w_ 开头，不会冲突。
const rolesBoardID = "roles"

type roleFormState struct {
	open           bool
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
	err            string
}

type rolesView struct {
	visible       bool
	loading       bool
	loaded        bool
	reloadPending bool
	loadSeq       uint64
	busy          bool
	list          []store.Role
	err           string
	form          roleFormState
}

func (a *app) rolesOwner() *app {
	if owner := a.windowOwner(); owner != nil {
		return owner
	}
	return a
}

// availableGlobalRoles 返回本机已加载的全局角色列表快照（供群聊 @ 检索、添加成员与飞书绑定复用）。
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

func (a *app) setRolesVisible(v bool) {
	owner := a.rolesOwner()
	opened := v && !owner.roles.visible
	owner.roles.visible = v
	if opened {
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
			}
			if owner.roles.reloadPending {
				owner.roles.reloadPending = false
				owner.loadRoles()
			}
		})
	}()
}

func (a *app) rolesSidebarItem(c *ui.Context) ui.Element {
	item := a.navTile(c, rolesBoardID, iconRole, L(c).RolesTitle(), nil)
	if a.revealSel && a.selected == rolesBoardID {
		item.ScrollIntoView()
		a.revealSel = false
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

func (a *app) openRoleEditor(r *store.Role) {
	owner := a.rolesOwner()
	if owner.roles.form.busy {
		return
	}
	owner.roles.form.seq++
	seq := owner.roles.form.seq
	choices := owner.discussionAgentChoices()
	if r == nil {
		defaultAgent := ""
		if len(choices) > 0 {
			defaultAgent = choices[0]
		}
		nextColor := store.NormalizeRoleColor(len(owner.roles.list))
		owner.roles.form = roleFormState{
			open:    true,
			seq:     seq,
			agent:   defaultAgent,
			permIdx: 1,
			color:   nextColor,
		}
		if defaultAgent != "" {
			owner.ensureAgentModels(defaultAgent, false)
		}
		return
	}

	ag := r.Agent
	dispModel, dispEffort := r.Model, r.Effort
	if ag == "antigravity" && dispModel != "" && dispEffort == "" {
		if base, ef, ok := agent.SplitAntigravityModelEffort(dispModel); ok {
			dispModel, dispEffort = base, ef
		}
	}
	if ag != "" && dispModel != "" {
		if cat, ok := owner.modelCatalogs[ag]; ok {
			if selID, ef, _ := agent.MatchModelSelection(cat, agent.Model{Name: dispModel, Effort: dispEffort}); selID != "" {
				dispModel = selID
				if ef != "" {
					dispEffort = ef
				}
			}
		}
	}
	wsID := r.DefaultWorkspaceID
	if owner.loaded && wsID != "" && owner.workspace(wsID) == nil {
		wsID = ""
	}
	owner.roles.form = roleFormState{
		open:           true,
		seq:            seq,
		id:             r.ID,
		name:           r.Name,
		desc:           r.Description,
		agent:          ag,
		model:          dispModel,
		effort:         dispEffort,
		origAgent:      ag,
		origModel:      r.Model,
		origEffort:     r.Effort,
		permIdx:        rolePermIndex(r.Permission),
		color:          store.NormalizeRoleColor(r.Color),
		avatar:         r.Avatar,
		wsID:           wsID,
		readOnlyHosts:  slices.Clone(r.ReadOnlyHosts),
		trustedScripts: slices.Clone(r.TrustedScripts),
	}
	if ag != "" {
		owner.ensureAgentModels(ag, false)
	}
}

func (a *app) duplicateRole(m locales.Messages, r store.Role) {
	dup := r
	dup.ID = ""
	dup.Name = strings.TrimSpace(r.Name) + m.RolesCopySuffix()
	dup.Color = store.NormalizeRoleColor(r.Color + 1)
	a.openRoleEditor(&dup)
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

	params := map[string]any{
		"id":                 f.id,
		"name":               strings.TrimSpace(f.name),
		"description":        strings.TrimSpace(f.desc),
		"agent":              f.agent,
		"model":              modelName,
		"effort":             effortName,
		"permission":         rolePermFromIndex(f.permIdx),
		"color":              store.NormalizeRoleColor(f.color),
		"defaultWorkspaceId": f.wsID,
		"readOnlyHosts":      slices.Clone(f.readOnlyHosts),
		"trustedScripts":     slices.Clone(f.trustedScripts),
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
				return
			}
			owner.roles.form.open = false
			owner.roles.form.err = ""
			owner.roles.form.avatarData = nil
			owner.roles.form.avatarPreview = nil
			owner.roles.form.avatarRemove = false
			owner.loadRoles()
			owner.refresh()
		})
	}()
}

// pickRoleAvatar 打开系统选图窗口并离线裁成正方形透明 PNG，支持常见位图与 SVG。
func (a *app) pickRoleAvatar(m locales.Messages, seq uint64) {
	owner := a.rolesOwner()
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:      owner.win,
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
		if !f.open || f.seq != seq {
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
				return
			}
			owner.roles.err = ""
			owner.loadRoles()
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
			Roles []store.Role `json:"roles"`
		}
		err := client.Call(ctx, "role.presets", map[string]any{"roles": presets}, &out)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				owner.roles.err = errtext.Text(err)
				return
			}
			owner.roles.err = ""
			owner.roles.loadSeq++
			owner.roles.loading = false
			owner.roles.reloadPending = false
			owner.roles.list = out.Roles
			owner.roles.loaded = true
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
// bgOver 非空时用于叠放头像等需要不透明底色的场景，避免透明头像透出下层元素。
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

// roleAvatar 绘制角色的圆形头像。
func (a *app) roleAvatar(c *ui.Context, r store.Role, size float32) ui.Element {
	return a.roleAvatarView(c, nil, r.Avatar, r.Name, r.Color, size, nil)
}

// memberRoleAvatar 为群聊成员绘制头像：绑定全局角色且角色存在时显示角色圆形头像，否则退回 Agent 色块图标。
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

func (a *app) rolesBoard(c *ui.Context) {
	owner := a.rolesOwner()
	t, m := c.Theme(), L(c)
	if !owner.roles.loaded && !owner.roles.loading {
		owner.loadRoles()
	}
	hasRoles := len(owner.roles.list) > 0
	a.band(c, func() {
		titleText(c, a.moduleLabel(c, rolesBoardID, m.RolesTitle()), fsTitle)
		if hasRoles {
			ui.Text(c, m.RolesCount(len(owner.roles.list))).FontSize(fsSmall).TextColor(t.TextMuted).FontFeatures("tnum").Shrink(0)
		}
		ui.Spacer(c)
		// 空状态卡片自带「导入推荐角色 / 新建角色」主操作，仅在已有角色时在顶栏显示，确保一屏仅一个主按钮
		if hasRoles {
			if pressable(textButton(c.Key("roles-presets"), m.RolesImportPresets())).Disabled(owner.roles.busy || owner.roles.form.busy).Clicked() {
				owner.importRolePresets(m)
			}
			if pressable(accentButton(c.Key("roles-new"), m.RolesNew())).Disabled(owner.roles.form.busy).Clicked() {
				owner.openRoleEditor(nil)
			}
		}
		a.closeBoardButton(c)
	})
	ui.Scroll(c.Key("roles-scroll")).Grow(1).MinHeight(0).Children(func() {
		ui.Column(c).Padding(24).Gap(16).AlignItems(ui.Center).Children(func() {
			ui.Column(c).WidthPercent(100).MaxWidth(sz(1040)).Gap(16).Children(func() {
				if owner.roles.err != "" {
					owner.rolesErrorBanner(c, m)
				}
				if !hasRoles {
					// 首次加载中不闪烁空状态；加载报错时仅展示错误横幅与重试按钮
					if owner.roles.loading || owner.roles.err != "" {
						return
					}
					owner.rolesEmptyState(c, m)
					return
				}
				cols := 2
				ww, _ := c.Size()
				dockW := float32(0)
				if owner.pluginDev.docked != nil {
					dockW = owner.deviceDockWidth()
				}
				avail := ww - navigationWidth() - dockW - 48
				if avail >= sz(920) {
					cols = 3
				} else if avail < sz(600) {
					cols = 1
				}
				ui.Grid(c.Key("roles-grid")).Columns(cols).Gap(pageGap).AlignItems(ui.Stretch).Children(func() {
					for _, r := range owner.roles.list {
						owner.roleCard(c, m, r)
					}
				})
			})
		})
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
	t := c.Theme()
	ui.Column(c).Padding(32, 0).AlignItems(ui.Center).Children(func() {
		card(c).Width(sz(460)).Padding(24).Gap(16).AlignItems(ui.Center).Children(func() {
			tile(c, iconRole, tileLarge(), colors(t).tint, t.Accent)
			ui.Column(c).Gap(6).AlignItems(ui.Center).Children(func() {
				titleText(c, m.RolesEmptyTitle(), fsPage)
				ui.Text(c, m.RolesEmptyNote()).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5).TextAlign(ui.Center).Wrap()
			})
			ui.Row(c).Gap(8).Children(func() {
				if pressable(accentButton(c.Key("roles-empty-presets"), m.RolesImportPresets())).Disabled(a.roles.busy || a.roles.form.busy).Clicked() {
					a.importRolePresets(m)
				}
				if pressable(textButton(c.Key("roles-empty-new"), m.RolesNew())).Disabled(a.roles.form.busy).Clicked() {
					a.openRoleEditor(nil)
				}
			})
		})
	})
}

func (a *app) roleCard(c *ui.Context, m locales.Messages, r store.Role) {
	t := c.Theme()
	box := card(c.Key("role-card-" + r.ID)).MinWidth(0).Padding(16).Gap(12)
	box.Children(func() {
		// 顶行：圆形角色头像 + 角色名 + 权限徽标
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			a.roleAvatar(c, r, tileMedium())
			ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, r.Name).FontSize(fsTitle).FontWeight(fwMedium).SingleLine().Shrink(1).MinWidth(0)
					ui.Spacer(c)
					rolePermBadge(c, m, r.Permission)
				})
				if r.DefaultWorkspaceID != "" {
					if ws := a.workspace(r.DefaultWorkspaceID); ws != nil {
						ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
							ui.Icon(c, iconFolder).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
							ui.Text(c, a.workspaceLabel(m, *ws)).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
						})
					}
				}
			})
		})
		// 职责描述
		desc := strings.TrimSpace(r.Description)
		descColor := t.TextMuted
		if desc == "" {
			desc = m.RolesNoDesc()
			descColor = colors(t).faint
		}
		ui.Text(c, desc).FontSize(fsBody).TextColor(descColor).LineHeight(1.5).MaxLines(3).Grow(1)

		hline(c)

		// 底行：Agent + 模型/档位 + 操作按钮
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			if r.Agent != "" {
				agentIcon(c, r.Agent, smallIcon())
				ui.Text(c, agentTitle(r.Agent)).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted).SingleLine().Shrink(0)
				if modelPart := lark.FormatModelLabel("", r.Model, r.Effort); modelPart != "" {
					ui.Text(c, modelPart).FontSize(fsSmall).TextColor(colors(t).faint).SingleLine().Grow(1).Shrink(1).MinWidth(0)
				} else {
					ui.Spacer(c)
				}
			} else {
				ui.Text(c, m.CommonDefault()).FontSize(fsSmall).TextColor(colors(t).faint).SingleLine().Grow(1).Shrink(1).MinWidth(0)
			}
			disabled := a.roles.busy || a.roles.form.busy
			if iconButtonSized(c.Key("role-edit-"+r.ID), iconPencil, m.RolesEditTitle(), compactBox(), smallIcon()).Disabled(disabled).Clicked() {
				copyRole := r
				a.openRoleEditor(&copyRole)
			}
			if iconButtonSized(c.Key("role-dup-"+r.ID), iconCopy, m.RolesDuplicate(), compactBox(), smallIcon()).Disabled(disabled).Clicked() {
				a.duplicateRole(m, r)
			}
			if iconButtonSized(c.Key("role-del-"+r.ID), iconTrash, m.CommonDelete(), compactBox(), smallIcon()).Disabled(disabled).Clicked() {
				roleID, roleName := r.ID, r.Name
				a.confirm(m.RolesDeleteConfirm(roleName), m.RolesDeleteConfirmBody(), m.CommonDelete(), func() {
					a.deleteRole(roleID)
				})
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

func (a *app) roleEditorDialog(c *ui.Context) {
	owner := a.rolesOwner()
	t, m := c.Theme(), L(c)
	f := &owner.roles.form
	if !f.open {
		return
	}
	if owner.loaded && f.wsID != "" && owner.workspace(f.wsID) == nil {
		f.wsID = ""
	}
	ui.Modal(c, &f.open, func() {
		ui.Column(c).Width(sz(480)).Gap(12).Children(func() {
			title := m.RolesNewTitle()
			if f.id != "" {
				title = m.RolesEditTitle()
			}
			titleText(c, title, fsTitle)

			if f.err != "" {
				ui.Box(c).Padding(8, 12).Radius(rControl).Background(soft(t, t.Danger)).Children(func() {
					ui.Text(c, f.err).FontSize(fsSmall).TextColor(t.Danger)
				})
			}

			choices := owner.discussionAgentChoices()
			if f.agent != "" && !slices.Contains(choices, f.agent) {
				choices = append(choices, f.agent)
			}

			ui.Column(c).Gap(12).Disabled(f.busy).Children(func() {
				// 头像：左侧圆形实时预览，右侧选择/移除图片与格式提示
				ui.Column(c).Gap(6).Children(func() {
					ui.Text(c, m.RolesAvatarLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
						previewSHA := f.avatar
						if f.avatarRemove {
							previewSHA = ""
						}
						owner.roleAvatarView(c, f.avatarPreview, previewSHA, f.name, f.color, tileLarge(), nil)
						ui.Column(c).Gap(6).Grow(1).Shrink(1).MinWidth(0).Children(func() {
							ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
								if pressable(textButton(c.Key("role-avatar-pick"), m.RolesAvatarChoose())).Disabled(f.avatarPicking).Clicked() {
									f.avatarPicking = true
									go owner.pickRoleAvatar(m, f.seq)
								}
								hasCustom := f.avatarPreview != nil || (f.avatar != "" && !f.avatarRemove)
								if hasCustom && pressable(textButton(c.Key("role-avatar-remove"), m.RolesAvatarRemove())).Clicked() {
									f.avatarData = nil
									f.avatarPreview = nil
									f.avatarRemove = true
								}
							})
							ui.Text(c, m.RolesAvatarHint()).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.45)
						})
					})
				})

				// 名称
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, m.RolesNameLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					fieldInput(c.Key("role-name"), &f.name, m.RolesNamePlaceholder()).AutoFocus()
				})

				// 色标（0..5 对应 6 档数据色）
				ui.Column(c).Gap(6).Children(func() {
					ui.Text(c, m.RolesColorLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						for i := 0; i < store.RoleColorCount; i++ {
							col := dataColor(t, i)
							selected := store.NormalizeRoleColor(f.color) == i
							dot := ui.Box(c.Key(fmt.Sprintf("role-color-%d", i))).Size(sz(24), sz(24)).Radius(full(sz(24))).Background(col).Center().Role(ui.RoleButton).Focusable()
							if selected {
								dot.Children(func() {
									ui.Icon(c, iconCheck).FontSize(fsSmall).TextColor(white)
								})
							}
							if dot.Clicked() {
								f.color = i
							}
						}
					})
				})

				// Agent 与模型（允许不固定 Agent；无可用 Agent 或旧常驻进程无模型目录时兜底）
				ui.Column(c).Gap(4).Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, m.RolesAgentLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
						ui.Spacer(c)
						if f.agent != "" {
							clearBtn := ui.Box(c.Key("role-agent-clear")).Padding(2, 6).Radius(rSmall).Role(ui.RoleButton).Focusable()
							if clearBtn.Hovered() {
								clearBtn.Background(colors(t).wash)
							}
							clearBtn.Children(func() {
								ui.Text(c, m.RolesAgentClear()).FontSize(fsSmall).TextColor(t.TextMuted)
							})
							if clearBtn.Clicked() {
								f.agent, f.model, f.modelLabel, f.effort = "", "", "", ""
								f.modelDirty = true
							}
						}
					})
					if len(choices) == 0 {
						ui.Text(c, m.TasksNoAgents()).FontSize(fsBody).TextColor(t.TextMuted)
					} else {
						pickerEscaped := owner.agentModelPicker(c, agentModelPickerOpts{
							key:       "role-agent-model",
							label:     m.RolesAgentLabel(),
							choices:   choices,
							curAgent:  f.agent,
							curPref:   agentLaunchPref{Model: f.model, ModelLabel: f.modelLabel, Effort: f.effort},
							fullWidth: true,
							hideFast:  true,
							disabled:  f.busy,
							onSelect: func(ag string, pref agentLaunchPref, _, _, _, _ bool) {
								f.agent = ag
								f.model, f.modelLabel, f.effort = pref.Model, pref.ModelLabel, pref.Effort
								f.modelDirty = true
							},
						})
						if pickerEscaped {
							f.open = true
						}
					}
					if f.agent != "" && agentCanConfigureModel(f.agent) && !owner.modelsSupported() {
						prevModel, prevEffort := f.model, f.effort
						ui.Row(c).Gap(8).Children(func() {
							ui.Box(c).Grow(1).Basis(0).Children(func() { fieldInput(c.Key("role-model-raw"), &f.model, m.DiscModelPlaceholder()) })
							ui.Box(c).Grow(1).Basis(0).Children(func() { fieldInput(c.Key("role-effort-raw"), &f.effort, m.DiscEffortPlaceholder()) })
						})
						if f.model != prevModel || f.effort != prevEffort {
							f.modelDirty = true
						}
					}
				})

				// 权限模式
				ui.Column(c).Gap(6).Children(func() {
					ui.Text(c, m.RolesPermLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					segmented(c.Key("role-perm"), &f.permIdx, m.RolesPermLabel(),
						m.RolesPermReadOnly(), m.RolesPermAsk(), m.RolesPermSkip())
					hint := m.RolesPermAskHint()
					switch f.permIdx {
					case 0:
						hint = m.RolesPermReadOnlyHint()
					case 2:
						hint = m.RolesPermSkipHint()
					}
					ui.Text(c, hint).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.5)
				})

				// 职责说明
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, m.RolesDescLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					fieldArea(c.Key("role-desc"), &f.desc, m.RolesDescPlaceholder(), sz(80))
				})

				// 可选默认工作区
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, m.RolesWorkspaceLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					wsChoices := []workspaceChoice{{id: "", value: "", title: m.RolesWorkspaceNone()}}
					for _, p := range owner.projects {
						for _, w := range owner.byProject[p.ID] {
							wsChoices = append(wsChoices, workspaceChoice{id: w.ID, value: w.ID, title: owner.workspaceLabel(m, w)})
						}
					}
					chooseWorkspaceTitle(c.Key("role-ws"), &f.wsID, wsChoices)
				})
			})

			// 底部按钮
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if pressable(textButton(c.Key("role-cancel"), m.CommonCancel())).Disabled(f.busy).Clicked() {
					f.open = false
				}
				canSave := strings.TrimSpace(f.name) != "" && !f.busy && (f.agent == "" || agent.CanJoinDiscussion(f.agent))
				if pressable(accentButton(c.Key("role-save"), m.CommonSave())).Disabled(!canSave).Clicked() {
					owner.saveRoleForm()
				}
			})
		})
	})
	// 保存或选图进行中锁定弹窗，防止 Esc 或点击外部遮罩关闭后状态串扰
	if f.busy || f.avatarPicking {
		f.open = true
	}
}
