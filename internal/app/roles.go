package app

import (
	"cmp"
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
	tab            int // 0=基础 | 1=能力与边界 | 2=记忆
	skillSearch    string
	newWritePath   string
	newHost        string
	newScript      string
	memory         string
	memoryQuick    string
	memoryLoaded   bool
	memoryLoading  bool
	memoryDirty    bool
	aiPrompt       string
	aiBusy         bool
	aiNotice       string
	err            string
}

type roleModalMode uint8

const (
	roleModalManage roleModalMode = iota // 管理模式（全局导航打开）
	roleModalSingle                      // 单选模式（添加成员角色模板 / 飞书绑定角色）
	roleModalMulti                       // 多选模式（群聊选择接收角色）
)

type roleModalHost uint8

const (
	roleModalHostMain     roleModalHost = iota // 挂在主窗口
	roleModalHostSettings                      // 挂在独立设置窗口
)

// roleModalResizeDrag 记录主窗口角色弹框边缘/角落拖拽缩放的实时状态。
type roleModalResizeDrag struct {
	active         bool
	dirX, dirY     int // -1=左/上, 0=不改, +1=右/下
	startW, startH float32
	curW, curH     float32
	grabX, grabY   float32
	hadCustomH     bool
}

// roleModalState 承载全局统一的角色弹框：集浏览管理、单选/多选与弹框内二级新建编辑于一体。
type roleModalState struct {
	open           bool
	host           roleModalHost
	mode           roleModalMode
	title          string
	allowNone      bool
	noneLabel      string
	search         string
	permFilter     int // 0=全部 | 1=只读 | 2=需审批 | 3=自动
	sourceFilter   int // 0=全部 | 1=本机 | 2=仓库
	selected       []string
	maxSelect      int // 0 表示不限
	onConfirm      func(ids []string)
	editing        bool // true 时在弹框内切到二级新建/编辑视图，避免弹窗套弹窗
	viewTab        int  // 0=角色 | 1=小队（仅主窗口管理模式显示）
	squadEditing   bool // true 时在弹框内切到小队新建/编辑视图
	squadIsolateWT bool // 小队一键拉群时为非只读成员创建独立 Git Worktree
	focusSearch    bool
	launchWSID     string // 管理模式顶栏手动切换的一键启动目标工作区，空表示跟随当前所在工作区
	resize         roleModalResizeDrag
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
	modal         roleModalState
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
			owner.invalidateSettingsWindow()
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
	modalActive := owner.roles.modal.open && owner.roles.modal.host == roleModalHostMain && owner.roles.modal.mode == roleModalManage
	item := navigationButton(c, rolesBoardID, iconRole, a.moduleLabel(c, rolesBoardID, m.RolesTitle()), modalActive, nil)
	if item.Clicked() {
		if modalActive {
			owner.closeRolesModal()
		} else {
			owner.openRolesManageModal()
		}
	}
	return item
}

// openRolesModal 打开统一角色弹框（管理 / 单选 / 多选共用），不切换底层工作区/终端视图。
func (a *app) openRolesModal(host roleModalHost, mode roleModalMode, title string, allowNone bool, noneLabel string, selected []string, maxSelect int, onConfirm func(ids []string)) {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.roles.form.busy || owner.roles.form.aiBusy || owner.roles.form.avatarPicking || owner.roles.squadForm.busy {
		return
	}
	prevSettings := owner.roles.modal.open && owner.roles.modal.host == roleModalHostSettings
	owner.roles.aiSeq++
	owner.roles.modal = roleModalState{
		open:        true,
		host:        host,
		mode:        mode,
		title:       title,
		allowNone:   allowNone,
		noneLabel:   noneLabel,
		selected:    slices.Clone(selected),
		maxSelect:   maxSelect,
		onConfirm:   onConfirm,
		focusSearch: len(owner.roles.list) > 4,
	}
	owner.loadRoles()
	if !owner.lark.loaded && !owner.lark.loading && owner.c != nil {
		owner.loadLark()
	}
	if mode == roleModalManage && host == roleModalHostMain {
		owner.loadSquads()
		if targetWS := owner.roleLaunchTargetWorkspace(&owner.roles.modal, store.Role{}); targetWS != nil {
			owner.loadRepoRoles(targetWS.ID, true)
		}
	}
	if prevSettings || host == roleModalHostSettings {
		owner.invalidateSettingsWindow()
	}
}

func (a *app) openRolesManageModal() {
	a.openRolesModal(roleModalHostMain, roleModalManage, "", false, "", nil, 0, nil)
}

func (a *app) openRolesSingleModal(host roleModalHost, title string, allowNone bool, noneLabel, selectedID string, onSelect func(roleID string)) {
	var initSel []string
	if selectedID != "" {
		initSel = []string{selectedID}
	}
	a.openRolesModal(host, roleModalSingle, title, allowNone, noneLabel, initSel, 1, func(ids []string) {
		if onSelect == nil {
			return
		}
		if len(ids) > 0 {
			onSelect(ids[0])
		} else {
			onSelect("")
		}
	})
}

func (a *app) openRolesMultiModal(title string, selected []string, maxSelect int, onConfirm func(ids []string)) {
	a.openRolesModal(roleModalHostMain, roleModalMulti, title, false, "", selected, maxSelect, onConfirm)
}

func (a *app) closeRolesModal() {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.roles.form.busy || owner.roles.form.aiBusy || owner.roles.form.avatarPicking || owner.roles.squadForm.busy {
		return
	}
	wasSettings := owner.roles.modal.host == roleModalHostSettings
	owner.roles.aiSeq++
	owner.roles.modal.open = false
	owner.roles.modal.editing = false
	owner.roles.modal.squadEditing = false
	if wasSettings {
		owner.invalidateSettingsWindow()
	}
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
	if owner.roles.busy || owner.roles.form.busy || owner.roles.form.aiBusy || owner.roles.form.avatarPicking || owner.roles.squadForm.busy {
		return
	}
	owner.roles.aiSeq++
	if !owner.roles.modal.open {
		owner.roles.modal = roleModalState{
			open: true,
			host: roleModalHostMain,
			mode: roleModalManage,
		}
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
			seq:          seq,
			agent:        defaultAgent,
			permIdx:      1,
			color:        nextColor,
			memoryLoaded: true,
		}
		owner.roles.modal.editing = true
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
		skills:         slices.Clone(r.Skills),
		writePaths:     slices.Clone(r.WritePaths),
	}
	owner.roles.modal.editing = true
	if r.ID != "" {
		owner.loadRoleMemory(r.ID, seq)
	} else {
		owner.roles.form.memoryLoaded = true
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
		"skills":             slices.Clone(f.skills),
		"writePaths":         slices.Clone(f.writePaths),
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
	isNew := f.id == ""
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
				owner.invalidateSettingsWindow()
				return
			}
			owner.roles.form.err = ""
			owner.roles.form.avatarData = nil
			owner.roles.form.avatarPreview = nil
			owner.roles.form.avatarRemove = false

			// 立即合并进本机角色缓存，确保选择回调同一帧就能读到新建/更新后的角色信息与头像
			if saved.ID != "" {
				if idx := slices.IndexFunc(owner.roles.list, func(x store.Role) bool { return x.ID == saved.ID }); idx >= 0 {
					owner.roles.list[idx] = saved
				} else {
					owner.roles.list = append(owner.roles.list, saved)
				}
			}

			// 统一弹框二级新建/编辑闭环：单选新建保存即自动选中关闭；多选新建保存自动勾中并回到列表
			if owner.roles.modal.open && owner.roles.modal.editing {
				owner.roles.modal.editing = false
				if isNew && saved.ID != "" {
					switch owner.roles.modal.mode {
					case roleModalSingle:
						cb := owner.roles.modal.onConfirm
						owner.roles.modal.open = false
						if cb != nil {
							cb([]string{saved.ID})
						}
					case roleModalMulti:
						if !slices.Contains(owner.roles.modal.selected, saved.ID) && (owner.roles.modal.maxSelect <= 0 || len(owner.roles.modal.selected) < owner.roles.modal.maxSelect) {
							owner.roles.modal.selected = append(owner.roles.modal.selected, saved.ID)
						}
					}
				}
			}

			owner.loadRoles()
			owner.refresh()
			owner.invalidateSettingsWindow()
		})
	}()
}

// pickRoleAvatar 打开系统选图窗口并离线裁成正方形透明 PNG，支持常见位图与 SVG。
func (a *app) pickRoleAvatar(m locales.Messages, seq uint64) {
	owner := a.rolesOwner()
	parent := owner.win
	if owner.roles.modal.open && owner.roles.modal.host == roleModalHostSettings {
		parent = owner.settingsDialogParent()
	}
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
		if !owner.roles.modal.open || !owner.roles.modal.editing || f.seq != seq {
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
		owner.invalidateSettingsWindow()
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
			owner.roles.modal.selected = slices.DeleteFunc(owner.roles.modal.selected, func(x string) bool { return x == id })
			owner.loadRoles()
			owner.invalidateSettingsWindow()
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
				owner.invalidateSettingsWindow()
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
			owner.invalidateSettingsWindow()
		})
	}()
}

// hasMissingRolePresets 判断 4 个内置推荐预设是否仍有尚未导入的项（按当前语言与中/英文同义名去重，
// 与常驻进程 presetAliases 保持一致），全部存在时顶栏隐藏「导入推荐角色」按钮避免无效点击。
func hasMissingRolePresets(m locales.Messages, roles []store.Role) bool {
	existing := make(map[string]bool, len(roles))
	for _, r := range roles {
		existing[strings.ToLower(strings.TrimSpace(r.Name))] = true
	}
	en, zh := locales.In("en"), locales.In("zh-Hans")
	groups := [][3]string{
		{m.RolesPresetArchitectName(), en.RolesPresetArchitectName(), zh.RolesPresetArchitectName()},
		{m.RolesPresetFrontendName(), en.RolesPresetFrontendName(), zh.RolesPresetFrontendName()},
		{m.RolesPresetBackendName(), en.RolesPresetBackendName(), zh.RolesPresetBackendName()},
		{m.RolesPresetReviewerName(), en.RolesPresetReviewerName(), zh.RolesPresetReviewerName()},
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
	ui.Column(c).Padding(24, 16).Gap(12).AlignItems(ui.Center).Children(func() {
		tile(c, iconRole, tileLarge(), colors(t).tint, t.Accent)
		ui.Column(c).Gap(6).AlignItems(ui.Center).MaxWidth(sz(380)).Children(func() {
			titleText(c, m.RolesEmptyTitle(), fsTitle)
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
}

func (a *app) workspaceLabel(m locales.Messages, w workspace) string {
	proj := a.workspaceProjectTitle(m, w)
	if w.Kind == "main" {
		return proj
	}
	return proj + " / " + w.Name
}

// roleEditorFields 渲染角色新建/编辑表单正文，复用于独立编辑弹窗与统一角色弹框的二级编辑视图。
// 返回 true 表示内部弹出的模型选择器拦截了 Esc，调用方应保持弹窗开启。
func (a *app) roleEditorFields(c *ui.Context, m locales.Messages, f *roleFormState) bool {
	owner := a.rolesOwner()
	t := c.Theme()
	if owner.loaded && f.wsID != "" && owner.workspace(f.wsID) == nil {
		f.wsID = ""
	}

	choices := owner.discussionAgentChoices()
	if f.agent != "" && !slices.Contains(choices, f.agent) {
		choices = append(choices, f.agent)
	}

	pickerEscaped := false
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
				if owner.agentModelPicker(c, agentModelPickerOpts{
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
				}) {
					pickerEscaped = true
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
	return pickerEscaped
}

// roleModalDialog 渲染统一角色弹框，按 host 分别挂载在主窗口与独立设置窗口。
func (a *app) roleModalDialog(c *ui.Context, host roleModalHost) {
	owner := a.rolesOwner()
	rm := &owner.roles.modal
	if !rm.open || rm.host != host {
		return
	}
	m := L(c)
	f := &owner.roles.form
	if !owner.roles.loaded && !owner.roles.loading {
		owner.loadRoles()
	}

	// 按所在窗口留出舒适的四周遮罩呼吸区；主窗口弹框支持自由拖拽拉伸并持久化到 ui.json
	ww, wh := c.Size()
	minW := sz(460)
	maxW := max(minW, ww-88)
	minH := sz(320)
	maxH := max(minH, wh-88)

	var modalW, fixedH, scrollMaxH float32
	if host == roleModalHostSettings {
		modalW = min(sz(540), max(sz(400), ww-160))
		scrollMaxH = min(sz(340), max(sz(220), wh-230))
	} else {
		defW := min(sz(680), max(minW, ww-120))
		modalW = defW
		if rm.resize.active && rm.resize.dirX != 0 && rm.resize.curW > 0 {
			modalW = min(max(rm.resize.curW, minW), maxW)
		} else if owner.state.RoleModalWidth > 0 {
			modalW = min(max(owner.state.RoleModalWidth, minW), maxW)
		}

		if rm.resize.active && rm.resize.dirY != 0 && rm.resize.curH > 0 {
			fixedH = min(max(rm.resize.curH, minH), maxH)
		} else if owner.state.RoleModalHeight > 0 {
			fixedH = min(max(owner.state.RoleModalHeight, minH), maxH)
		}
		scrollMaxH = min(sz(440), max(sz(240), wh-220))
	}

	wasEditing := rm.editing
	wasSquadEditing := rm.squadEditing
	wasResizing := rm.resize.active
	open := true
	pickerEscaped := false
	ui.Modal(c, &open, func() {
		root := ui.Column(c.Key("role-modal-root")).Width(modalW).Gap(12)
		if fixedH > 0 {
			root.Height(fixedH)
		}
		root.Children(func() {
			switch {
			case rm.editing:
				pickerEscaped = owner.roleModalEditView(c, m, rm, f, fixedH > 0, scrollMaxH)
			case rm.squadEditing:
				a.roleModalSquadEditView(c, m, rm, &owner.roles.squadForm, fixedH > 0, scrollMaxH)
			default:
				a.roleModalListView(c, m, rm, modalW, fixedH > 0, scrollMaxH)
			}
			if host == roleModalHostMain {
				owner.roleModalResizeGrips(c, root, rm, modalW, minW, maxW, minH, maxH)
			}
		})
	})

	confirming := a.confirming
	if host == roleModalHostSettings {
		confirming = owner.settings.confirming
	}
	if !open {
		switch {
		case owner.roles.busy || f.busy || f.aiBusy || f.avatarPicking || owner.roles.squadForm.busy || pickerEscaped || confirming || wasResizing || rm.resize.active:
			// 锁定弹框：保存中、AI 生成中、选图中、缩放拖拽中、模型选择器吃掉 Esc 或正弹出删除确认时不关闭
		case wasEditing:
			// 二级编辑态按 Esc / 点遮罩先退回角色列表，不直接丢弃整个选择流程
			rm.editing = false
		case wasSquadEditing:
			rm.squadEditing = false
		default:
			owner.closeRolesModal()
		}
	}
}

// roleModalResizeGrips 在主窗口角色弹框四边与底角挂载拖拽缩放热区：
// 因弹框居中，拖拉单侧边缘时按 2× 指针位移增减宽高，使被抓边缘紧跟光标不漂移；双击任意把手恢复默认自适应尺寸。
func (a *app) roleModalResizeGrips(c *ui.Context, root ui.Element, rm *roleModalState, modalW, minW, maxW, minH, maxH float32) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	// 在构建帧提前读取包围盒数值，HandleInput 回调里不能再持有 ui.Element 引用
	rootBounds := root.Bounds()
	bindGrip := func(grip ui.Element, dirX, dirY int) {
		grip.HandleInput(func(ev ui.InputEvent) bool {
			if ev.Button != 0 {
				return false
			}
			switch ev.Kind {
			case ui.InputPointerDown:
				if ev.Clicks >= 2 {
					rm.resize = roleModalResizeDrag{}
					if owner.state.RoleModalWidth != 0 || owner.state.RoleModalHeight != 0 {
						owner.state.RoleModalWidth = 0
						owner.state.RoleModalHeight = 0
						owner.saveState()
					}
					return true
				}
				curW, curH := rootBounds.W, rootBounds.H
				if curW <= 0 {
					curW = modalW
				}
				if curH <= 0 {
					curH = minH
				}
				rm.resize = roleModalResizeDrag{
					active:     true,
					dirX:       dirX,
					dirY:       dirY,
					startW:     curW,
					startH:     curH,
					curW:       curW,
					curH:       curH,
					grabX:      ev.X,
					grabY:      ev.Y,
					hadCustomH: owner.state.RoleModalHeight > 0,
				}
				return true
			case ui.InputPointerMove, ui.InputPointerUp:
				if !rm.resize.active {
					return false
				}
				if ev.Canceled {
					rm.resize = roleModalResizeDrag{}
					return true
				}
				if rm.resize.dirX != 0 {
					nextW := rm.resize.curW + float32(2*rm.resize.dirX)*(ev.X-rm.resize.grabX)
					rm.resize.curW = min(max(nextW, minW), maxW)
				}
				if rm.resize.dirY != 0 {
					nextH := rm.resize.curH + float32(2*rm.resize.dirY)*(ev.Y-rm.resize.grabY)
					rm.resize.curH = min(max(nextH, minH), maxH)
				}
				if ev.Kind == ui.InputPointerUp {
					changed := false
					if rm.resize.dirX != 0 && rm.resize.curW != rm.resize.startW {
						owner.state.RoleModalWidth = rm.resize.curW
						changed = true
					}
					if rm.resize.dirY != 0 && (rm.resize.curH != rm.resize.startH || rm.resize.hadCustomH) {
						owner.state.RoleModalHeight = rm.resize.curH
						changed = true
					}
					rm.resize = roleModalResizeDrag{}
					if changed {
						owner.saveState()
					}
				}
				return true
			default:
				return false
			}
		})
	}

	// 四边隐形缩放热区（外扩贴合 Modal 20px 内边距外缘；右边让出滚动条区域避免抢占滚动条拖拽）
	bindGrip(ui.Box(c.Key("rm-grip-r")).Absolute().Right(-22).Top(8).Bottom(8).Width(8).Cursor(ui.CursorResizeEW).KeepFocus(), 1, 0)
	bindGrip(ui.Box(c.Key("rm-grip-l")).Absolute().Left(-16).Top(8).Bottom(8).Width(10).Cursor(ui.CursorResizeEW).KeepFocus(), -1, 0)
	bindGrip(ui.Box(c.Key("rm-grip-b")).Absolute().Bottom(-16).Left(8).Right(8).Height(10).Cursor(ui.CursorResizeNS).KeepFocus(), 0, 1)
	bindGrip(ui.Box(c.Key("rm-grip-t")).Absolute().Top(-16).Left(8).Right(8).Height(10).Cursor(ui.CursorResizeNS).KeepFocus(), 0, -1)

	// 左下角与右下角对角缩放热区；右下角绘制轻巧双斜线提示可拖拽拉伸
	bindGrip(ui.Box(c.Key("rm-grip-bl")).Absolute().Left(-16).Bottom(-16).Size(16, 16).Cursor(ui.CursorResizeNESW).KeepFocus(), -1, 1)
	br := ui.Box(c.Key("rm-grip-br")).Absolute().Right(-16).Bottom(-16).Size(16, 16).Cursor(ui.CursorResizeNWSE).KeepFocus()
	bindGrip(br, 1, 1)
	brColor := p.faint
	if br.Hovered() || (rm.resize.active && rm.resize.dirX == 1 && rm.resize.dirY == 1) {
		brColor = t.Accent
	}
	br.Draw(func(pt *ui.Painter, r ui.Rect) {
		pt.Line(r.X+r.W-4, r.Y+r.H-10, r.X+r.W-10, r.Y+r.H-4, hairline, brColor)
		pt.Line(r.X+r.W-4, r.Y+r.H-6, r.X+r.W-6, r.Y+r.H-4, hairline, brColor)
	})
}

func countMemoryNotes(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

func (a *app) roleModalListView(c *ui.Context, m locales.Messages, rm *roleModalState, modalW float32, fixedHeight bool, scrollMaxH float32) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	hasRoles := len(owner.roles.list) > 0
	showSquadsTab := rm.mode == roleModalManage && rm.host == roleModalHostMain && !a.remoteHost()
	if !showSquadsTab {
		rm.viewTab = 0
	}
	onSquads := showSquadsTab && rm.viewTab == 1

	// 顶栏：管理模式提供「角色 | 小队」切换，其余模式显示标题；右侧依次放计数、目标工作区、提示与操作按钮
	ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
		if showSquadsTab {
			segmented(c.Key("rm-view-tab"), &rm.viewTab, m.RolesTitle(), m.RolesModalTabRoles(), m.RolesModalTabSquads())
		} else {
			title := rm.title
			if title == "" {
				title = m.RolesTitle()
			}
			titleText(c, title, fsTitle)
		}
		if onSquads {
			if len(owner.roles.squads) > 0 {
				ui.Text(c, m.RolesSquadCount(len(owner.roles.squads))).FontSize(fsSmall).TextColor(t.TextMuted).FontFeatures("tnum").Shrink(0)
			}
		} else if hasRoles {
			ui.Text(c, m.RolesCount(len(owner.roles.list))).FontSize(fsSmall).TextColor(t.TextMuted).FontFeatures("tnum").Shrink(0)
		}
		if rm.mode == roleModalManage && rm.host == roleModalHostMain && (hasRoles || onSquads) && !a.remoteHost() && owner.request().canWrite() {
			if targetWS := owner.roleLaunchTargetWorkspace(rm, store.Role{}); targetWS != nil {
				wsLabel := owner.workspaceLabel(m, *targetWS)
				pill := ui.Row(c.Key("rm-target-ws")).Height(compactBox()).Padding(0, 8).Gap(4).Radius(rSmall).AlignItems(ui.Center).
					Role(ui.RoleButton).Label(wsLabel).Tooltip(m.RolesLaunchTargetTip()).Shrink(1).MinWidth(0)
				bg := p.fill
				if pill.Hovered() {
					bg = p.fillHi
				}
				pill.Background(pill.AnimateColor("bg", bg, hover))
				pill.Children(func() {
					ui.Icon(c, owner.wsIcon(targetWS)).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
					ui.Text(c, wsLabel).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
					if len(owner.workspaces) > 1 {
						ui.Icon(c, iconDown).FontSize(fsSmall).TextColor(p.faint).Shrink(0)
					}
				})
				if len(owner.workspaces) > 1 {
					menuButton(c, pill, func(menu *popMenu) {
						for _, proj := range owner.projects {
							for _, w := range owner.byProject[proj.ID] {
								w := w
								lbl := owner.workspaceLabel(m, w)
								if menu.Item(lbl).Icon(owner.wsIcon(&w)).Checked(w.ID == targetWS.ID).Chosen() {
									rm.launchWSID = w.ID
									owner.loadRepoRoles(w.ID, true)
								}
							}
						}
					})
				}
			}
		}
		if owner.roles.notice != "" {
			if time.Now().Before(owner.roles.noticeUntil) {
				c.After(time.Until(owner.roles.noticeUntil))
				ui.Text(c, owner.roles.notice).FontSize(fsSmall).TextColor(p.sage).SingleLine().Shrink(1).MinWidth(0)
			} else {
				owner.roles.notice = ""
			}
		}
		ui.Spacer(c)
		if onSquads {
			if len(owner.roles.squads) > 0 && hasRoles && hasMissingSquadPresets(m, owner.roles.squads) {
				if pressable(textButton(c.Key("rm-sq-presets"), m.RolesSquadImportPresets())).Disabled(owner.roles.busy || owner.roles.squadForm.busy).Clicked() {
					owner.importSquadPresets(m)
				}
			}
			if len(owner.roles.squads) > 0 && hasRoles {
				if iconButtonSized(c.Key("rm-sq-new"), iconPlus, m.RolesSquadNew(), compactBox(), smallIcon()).Disabled(owner.roles.busy || owner.roles.squadForm.busy).Clicked() {
					owner.openSquadEditor(nil)
				}
			}
		} else {
			if rm.mode == roleModalManage && hasRoles && hasMissingRolePresets(m, owner.roles.list) {
				if pressable(textButton(c.Key("rm-presets"), m.RolesImportPresets())).Disabled(owner.roles.busy || owner.roles.form.busy).Clicked() {
					owner.importRolePresets(m)
				}
			}
			if hasRoles || rm.mode != roleModalManage {
				if iconButtonSized(c.Key("rm-new"), iconPlus, m.RolesNew(), compactBox(), smallIcon()).Disabled(owner.roles.form.busy).Clicked() {
					owner.openRoleEditor(nil)
				}
			}
		}
		if iconButtonSized(c.Key("rm-close"), iconClose, m.CommonClose(), compactBox(), smallIcon()).Clicked() {
			owner.closeRolesModal()
		}
	})

	// 超过 4 位角色、存在仓库发现角色或已输入筛选条件时显示搜索框与筛选栏（仅角色页签）
	showRepo := !onSquads && rm.mode == roleModalManage && rm.host == roleModalHostMain && len(owner.roles.repoRoles) > 0
	if !onSquads && (len(owner.roles.list) > 4 || showRepo || rm.search != "" || rm.permFilter != 0 || rm.sourceFilter != 0) {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
			searchBox := ui.Row(c.Key("rm-search-box")).Height(sz(30)).Padding(0, 4, 0, 8).Gap(6).Radius(rControl).Background(p.fill).AlignItems(ui.Center).Grow(1).Shrink(1).MinWidth(0)
			var in ui.Element
			searchBox.Children(func() {
				ui.Icon(c, iconSearch).FontSize(fsSmall).TextColor(p.faint).Shrink(0)
				in = ui.TextInputBase(c.Key("rm-search"), &rm.search).
					Placeholder(m.RolesModalSearchPlaceholder()).Label(m.RolesModalSearchPlaceholder()).
					FontSize(fsBody).Grow(1).Shrink(1).MinWidth(0)
				if rm.focusSearch {
					in.Focus()
					rm.focusSearch = false
				}
				if rm.search != "" && iconButtonSized(c.Key("rm-search-clear"), iconClose, m.FieldClear(), miniBox(), fsSmall).Shrink(0).Clicked() {
					rm.search = ""
					in.Focus()
				}
			})
			fieldBorder(searchBox, in.Focused(), p.fill, t.Focus)

			if showRepo {
				segmentedBadges(c.Key("rm-source-filter"), &rm.sourceFilter, m.RolesSourceAll(),
					[]int{0, 0, len(owner.roles.repoRoles)},
					m.RolesSourceAll(), m.RolesSourceLocal(), m.RolesSourceRepo())
			}
			segmented(c.Key("rm-perm-filter"), &rm.permFilter, m.RolesPermLabel(),
				m.RolesModalFilterAll(), m.RolesPermReadOnly(), m.RolesPermAsk(), m.RolesPermSkip())
		})
	}

	if owner.roles.err != "" {
		owner.rolesErrorBanner(c, m)
	}

	// 主内容区：滚动区向两边扩进弹窗内边距，内容再缩回 cardPad，让滚动条靠外缘不压住卡片
	sc := ui.Scroll(c.Key("rm-scroll")).Margin(0, -cardPad)
	if fixedHeight {
		sc.Grow(1).MinHeight(0)
	} else {
		sc.MaxHeight(scrollMaxH)
	}
	sc.Children(func() {
		ui.Column(c).Padding(2, cardPad).Gap(8).Children(func() {
			if onSquads {
				a.roleModalSquadsBody(c, m, rm, modalW)
				return
			}
			if !hasRoles && !showRepo {
				if owner.roles.loading || owner.roles.err != "" {
					return
				}
				owner.rolesEmptyState(c, m)
				return
			}

			var filteredLocal []store.Role
			if !showRepo || rm.sourceFilter != 2 {
				filteredLocal = filterModalRoles(owner.roles.list, rm.search, rm.permFilter)
			}
			var filteredRepo []roleDiscovered
			if showRepo && rm.sourceFilter != 1 {
				filteredRepo = filterDiscoveredRoles(owner.roles.repoRoles, rm.search, rm.permFilter)
			}
			if len(filteredLocal) == 0 && len(filteredRepo) == 0 {
				ui.Column(c).Padding(24, 16).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, m.RolesModalNoMatches()).FontSize(fsBody).TextColor(t.TextMuted)
				})
				return
			}

			cols := 2
			switch {
			case modalW >= sz(900):
				cols = 3
			case modalW < sz(600):
				cols = 1
			}
			ui.Grid(c.Key("rm-grid")).Columns(cols).Gap(pageGap).AlignItems(ui.Stretch).Children(func() {
				for _, r := range filteredLocal {
					owner.roleModalCard(c, m, rm, r)
				}
				for _, dr := range filteredRepo {
					owner.roleRepoCard(c, m, dr)
				}
			})
		})
	})

	// 底栏：管理模式顶栏已有计数与关闭图标，不再画重复底栏；仅单选/多选模式展示选择操作
	if rm.mode == roleModalManage {
		return
	}
	hline(c)

	ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
		switch rm.mode {
		case roleModalMulti:
			if len(rm.selected) > 0 {
				ui.Row(c).Gap(4).AlignItems(ui.Center).Shrink(0).Children(func() {
					shown := min(len(rm.selected), 5)
					for i := range shown {
						if r := owner.findGlobalRole(rm.selected[i]); r != nil {
							owner.roleAvatar(c, *r, smallIcon())
						}
					}
				})
			}
			ui.Text(c, m.RolesModalSelectedCount(len(rm.selected))).FontSize(fsSmall).TextColor(t.TextMuted).FontFeatures("tnum").SingleLine().Shrink(1).MinWidth(0)
			ui.Spacer(c)
			if pressable(textButton(c.Key("rm-cancel"), m.CommonCancel())).Clicked() {
				owner.closeRolesModal()
			}
			if pressable(accentButton(c.Key("rm-confirm"), m.RolesModalConfirm())).Clicked() {
				ids := slices.Clone(rm.selected)
				cb := rm.onConfirm
				owner.closeRolesModal()
				if cb != nil {
					cb(ids)
				}
			}
		case roleModalSingle:
			if rm.allowNone {
				noneSelected := len(rm.selected) == 0
				btn := pressable(textButton(c.Key("rm-pick-none"), rm.noneLabel)).Disabled(noneSelected)
				if btn.Clicked() {
					cb := rm.onConfirm
					owner.closeRolesModal()
					if cb != nil {
						cb(nil)
					}
					return
				}
			} else {
				ui.Text(c, m.RolesModalSingleHint()).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
			}
		}
	})
}

func (a *app) roleModalCard(c *ui.Context, m locales.Messages, rm *roleModalState, r store.Role) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	selectable := rm.mode != roleModalManage
	selected := selectable && slices.Contains(rm.selected, r.ID)

	// 遵循 design.md：选中用强调色淡底 tint + 勾选圆点，悬停用中性 fillHi，不画厚重描边
	bg := p.fill
	if selected {
		bg = p.tint
	}
	box := ui.Column(c.Key("rm-card-" + r.ID)).MinWidth(0).Padding(12).Gap(8).Radius(rControl).Background(bg)
	if selectable {
		box.Role(ui.RoleButton).Label(r.Name).Focusable()
		if !selected && box.Hovered() {
			box.Background(p.fillHi)
		}
	}

	actionClicked := false
	box.Children(func() {
		// 顶行：圆形头像 + 名称 + 权限徽标 + 选择圈
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			owner.roleAvatar(c, r, tileMedium())
			ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, r.Name).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Shrink(1).MinWidth(0)
					ui.Spacer(c)
					rolePermBadge(c, m, r.Permission)
					if selectable {
						roleSelectDot(c, selected)
					}
				})
				if r.DefaultWorkspaceID != "" {
					if ws := owner.workspace(r.DefaultWorkspaceID); ws != nil {
						ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
							ui.Icon(c, iconFolder).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
							ui.Text(c, owner.workspaceLabel(m, *ws)).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
						})
					}
				}
			})
		})

		// 职责摘要（2 行）
		desc := strings.TrimSpace(r.Description)
		descColor := t.TextMuted
		if desc == "" {
			desc = m.RolesNoDesc()
			descColor = p.faint
		}
		ui.Text(c, desc).FontSize(fsSmall).TextColor(descColor).LineHeight(1.45).MaxLines(2).Grow(1)

		// 活状态与能力摘要行：仅在存在关联状态或挂载技能/路径约束时轻量化透出，静息角色保持安静
		usage := owner.roleLiveUsage(r.ID)
		hasScopedPaths := r.Permission != store.RolePermReadOnly && len(r.WritePaths) > 0
		if usage.any() || len(r.Skills) > 0 || hasScopedPaths {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
				if len(usage.larkBots) > 0 {
					label := usage.larkBots[0]
					if len(usage.larkBots) > 1 {
						label = m.RolesLiveLarkCount(len(usage.larkBots))
					}
					tip := strings.Join(usage.larkBots, ", ")
					ui.Row(c).Padding(2, 6).Gap(4).Radius(rSmall).Background(p.wash).AlignItems(ui.Center).Shrink(1).MinWidth(0).Tooltip(tip).Children(func() {
						larkIcon(c, fsSmall, tip)
						ui.Text(c, label).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
					})
				}
				if usage.termCount > 0 {
					ui.Row(c).Padding(2, 6).Gap(4).Radius(rSmall).Background(soft(t, p.sage)).AlignItems(ui.Center).Shrink(0).Children(func() {
						ui.Icon(c, iconTerminal).FontSize(fsSmall).TextColor(p.sage).Shrink(0)
						ui.Text(c, m.RolesLiveTermCount(usage.termCount)).FontSize(fsSmall).FontWeight(fwMedium).TextColor(p.sage).FontFeatures("tnum").SingleLine()
					})
				}
				if usage.discCount > 0 {
					ui.Row(c).Padding(2, 6).Gap(4).Radius(rSmall).Background(p.wash).AlignItems(ui.Center).Shrink(0).Children(func() {
						ui.Icon(c, iconDiscussion).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
						ui.Text(c, m.RolesLiveDiscCount(usage.discCount)).FontSize(fsSmall).TextColor(t.TextMuted).FontFeatures("tnum").SingleLine()
					})
				}
				if len(r.Skills) > 0 {
					ui.Row(c).Padding(2, 6).Gap(4).Radius(rSmall).Background(p.wash).AlignItems(ui.Center).Shrink(0).Tooltip(strings.Join(r.Skills, ", ")).Children(func() {
						ui.Icon(c, iconSkill).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
						ui.Text(c, m.RolesSkillsBadge(len(r.Skills))).FontSize(fsSmall).TextColor(t.TextMuted).FontFeatures("tnum").SingleLine()
					})
				}
				if hasScopedPaths {
					ui.Row(c).Padding(2, 6).Gap(4).Radius(rSmall).Background(p.wash).AlignItems(ui.Center).Shrink(0).Tooltip(strings.Join(r.WritePaths, ", ")).Children(func() {
						ui.Icon(c, iconFolder).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
						ui.Text(c, m.RolesPathsScopedBadge()).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
					})
				}
			})
		}

		hline(c)

		// 底行：Agent + 模型 + 一键启动终端（管理模式） / 编辑 / 复制 / 删除
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			if r.Agent != "" {
				agentIcon(c, r.Agent, smallIcon())
				ui.Text(c, agentTitle(r.Agent)).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted).SingleLine().Shrink(0)
				if modelPart := lark.FormatModelLabel("", r.Model, r.Effort); modelPart != "" {
					ui.Text(c, modelPart).FontSize(fsSmall).TextColor(p.faint).SingleLine().Grow(1).Shrink(1).MinWidth(0)
				} else {
					ui.Spacer(c)
				}
			} else {
				ui.Text(c, m.CommonDefault()).FontSize(fsSmall).TextColor(p.faint).SingleLine().Grow(1).Shrink(1).MinWidth(0)
			}
			disabled := owner.roles.busy || owner.roles.form.busy
			if rm.mode == roleModalManage && rm.host == roleModalHostMain && !a.remoteHost() && owner.request().canWrite() {
				if targetWS := owner.roleLaunchTargetWorkspace(rm, r); targetWS != nil {
					wsLabel := owner.workspaceLabel(m, *targetWS)
					if iconButtonSized(c.Key("rm-run-"+r.ID), iconPlay, m.RolesStartInWorkspace(wsLabel), compactBox(), smallIcon()).Disabled(disabled).Clicked() {
						actionClicked = true
						owner.closeRolesModal()
						owner.startRoleTerminal(targetWS.ID, r.ID)
					}
				}
			}
			if iconButtonSized(c.Key("rm-edit-"+r.ID), iconPencil, m.RolesEditTitle(), compactBox(), smallIcon()).Disabled(disabled).Clicked() {
				actionClicked = true
				copyRole := r
				owner.openRoleEditor(&copyRole)
			}
			if iconButtonSized(c.Key("rm-dup-"+r.ID), iconCopy, m.RolesDuplicate(), compactBox(), smallIcon()).Disabled(disabled).Clicked() {
				actionClicked = true
				owner.duplicateRole(m, r)
			}
			if iconButtonSized(c.Key("rm-del-"+r.ID), iconTrash, m.CommonDelete(), compactBox(), smallIcon()).Disabled(disabled).Clicked() {
				actionClicked = true
				roleID, roleName := r.ID, r.Name
				doDelete := func() { owner.deleteRole(roleID) }
				if rm.host == roleModalHostSettings {
					owner.settingsConfirm(m.RolesDeleteConfirm(roleName), m.RolesDeleteConfirmBody(), m.CommonDelete(), doDelete)
				} else {
					a.confirm(m.RolesDeleteConfirm(roleName), m.RolesDeleteConfirmBody(), m.CommonDelete(), doDelete)
				}
			}
		})
	})

	if selectable && !actionClicked && box.Clicked() {
		switch rm.mode {
		case roleModalSingle:
			cb := rm.onConfirm
			owner.closeRolesModal()
			if cb != nil {
				cb([]string{r.ID})
			}
		case roleModalMulti:
			if idx := slices.Index(rm.selected, r.ID); idx >= 0 {
				rm.selected = slices.Delete(rm.selected, idx, idx+1)
			} else if rm.maxSelect <= 0 || len(rm.selected) < rm.maxSelect {
				rm.selected = append(rm.selected, r.ID)
			}
		}
	}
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

func (a *app) roleModalEditView(c *ui.Context, m locales.Messages, rm *roleModalState, f *roleFormState, fixedHeight bool, scrollMaxH float32) bool {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	isNew := f.id == ""

	// 顶栏：返回图标 + 标题 + 编辑分区切换（基础 / 能力与边界） + 自动选中标签 + 关闭
	ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
		if iconButtonSized(c.Key("rm-back"), iconBack, m.RolesModalBack(), compactBox(), smallIcon()).Disabled(f.busy || f.aiBusy || f.avatarPicking).Clicked() {
			rm.editing = false
		}
		title := m.RolesNewTitle()
		if !isNew {
			title = m.RolesEditTitle()
		}
		titleText(c, title, fsTitle)
		capBadge := len(f.skills) + len(f.readOnlyHosts) + len(f.trustedScripts)
		if f.permIdx != 0 {
			capBadge += len(f.writePaths)
		}
		memBadge := countMemoryNotes(f.memory)
		segmentedBadges(c.Key("rm-edit-tab"), &f.tab, title, []int{0, capBadge, memBadge}, m.RolesEditTabBase(), m.RolesEditTabCaps(), m.RolesEditTabMemory())
		if isNew && rm.mode != roleModalManage {
			ui.Box(c).Padding(2, 6).Radius(rSmall).Background(p.tint).Shrink(0).Children(func() {
				ui.Text(c, m.RolesModalAutoSelectTag()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.Accent).SingleLine()
			})
		}
		ui.Spacer(c)
		if iconButtonSized(c.Key("rm-edit-close"), iconClose, m.CommonClose(), compactBox(), smallIcon()).Disabled(f.busy || f.aiBusy || f.avatarPicking).Clicked() {
			owner.closeRolesModal()
		}
	})

	hline(c)

	// 表单滚动正文：滚动区向两边扩进弹窗内边距，内容缩回 cardPad，使滚动条靠右缘不压住输入框
	pickerEscaped := false
	sc := ui.Scroll(c.Key("rm-edit-scroll")).Margin(0, -cardPad)
	if fixedHeight {
		sc.Grow(1).MinHeight(0)
	} else {
		sc.MaxHeight(scrollMaxH)
	}
	sc.Children(func() {
		ui.Column(c).Padding(4, cardPad, 12, cardPad).Gap(12).Children(func() {
			if f.err != "" {
				ui.Box(c).Padding(8, 12).Radius(rControl).Background(soft(t, t.Danger)).Children(func() {
					ui.Text(c, f.err).FontSize(fsSmall).TextColor(t.Danger)
				})
			}
			switch f.tab {
			case 1:
				owner.roleEditorCapabilitiesTab(c, m, f)
			case 2:
				owner.roleEditorMemoryTab(c, m, f)
			default:
				if isNew {
					owner.roleAIGenerateBar(c, m, f)
				}
				pickerEscaped = owner.roleEditorFields(c, m, f)
			}
		})
	})

	hline(c)

	// 底部操作按钮
	ui.Row(c).Gap(8).Justify(ui.End).AlignItems(ui.Center).Shrink(0).Children(func() {
		if pressable(textButton(c.Key("role-cancel"), m.CommonCancel())).Disabled(f.busy || f.aiBusy || f.avatarPicking).Clicked() {
			rm.editing = false
		}
		saveLabel := m.CommonSave()
		if isNew && rm.mode != roleModalManage {
			saveLabel = m.RolesModalCreateAndSelect()
		}
		canSave := strings.TrimSpace(f.name) != "" && !f.busy && !f.aiBusy && isAgentAvailableForRole(f.agent)
		if pressable(accentButton(c.Key("role-save"), saveLabel)).Disabled(!canSave).Clicked() {
			owner.saveRoleForm()
		}
	})
	return pickerEscaped
}

func filterModalRoles(roles []store.Role, search string, permFilter int) []store.Role {
	q := strings.ToLower(strings.TrimSpace(search))
	out := make([]store.Role, 0, len(roles))
	for _, r := range roles {
		switch permFilter {
		case 1:
			if r.Permission != store.RolePermReadOnly {
				continue
			}
		case 2:
			if r.Permission != store.RolePermAsk {
				continue
			}
		case 3:
			if r.Permission != store.RolePermSkip {
				continue
			}
		}
		if q != "" {
			if !roleFilterMatchesText(r, q) {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

type roleUsage struct {
	larkBots  []string
	termCount int
	discCount int
}

func (u roleUsage) any() bool {
	return len(u.larkBots) > 0 || u.termCount > 0 || u.discCount > 0
}

// roleLiveUsage 汇总角色在当前界面内存态里的实时关联：飞书绑定机器人、运行中独立终端与活跃群聊。
func (a *app) roleLiveUsage(roleID string) roleUsage {
	var u roleUsage
	if roleID == "" {
		return u
	}
	seenBots := map[string]bool{}
	for _, b := range a.lark.bots {
		matched := b.RoleID == roleID
		if !matched {
			for _, ch := range b.Chats {
				if ch.RoleID == roleID {
					matched = true
					break
				}
			}
		}
		if matched {
			name := cmp.Or(strings.TrimSpace(b.Name), strings.TrimSpace(b.Profile), b.ID)
			if name != "" && !seenBots[name] {
				seenBots[name] = true
				u.larkBots = append(u.larkBots, name)
			}
		}
	}
	for i := range a.workspaces {
		for _, term := range a.workspaces[i].Terminals {
			if term.RoleID == roleID && term.Running && !term.Parked && !term.Lost {
				u.termCount++
			}
		}
	}
	for _, s := range a.disc.list {
		if s.Status == "archived" {
			continue
		}
		if slices.ContainsFunc(s.MemberList, func(mb discMemberBrief) bool { return mb.RoleID == roleID }) {
			u.discCount++
		}
	}
	return u
}

// roleLaunchTargetWorkspace 解析角色卡片一键启动的目标工作区：
// 优先用户在弹框顶栏显式切换的工作区，其次当前正在查看的工作区，再其次角色默认工作区，最后兜底首个工作区。
func (a *app) roleLaunchTargetWorkspace(rm *roleModalState, r store.Role) *workspace {
	if rm != nil && rm.launchWSID != "" {
		if w := a.workspace(rm.launchWSID); w != nil {
			return w
		}
	}
	if w := a.workspace(a.selected); w != nil {
		return w
	}
	if r.DefaultWorkspaceID != "" {
		if w := a.workspace(r.DefaultWorkspaceID); w != nil {
			return w
		}
	}
	for i := range a.workspaces {
		if !a.isChat(a.workspaces[i].ID) {
			return &a.workspaces[i]
		}
	}
	if len(a.workspaces) > 0 {
		return &a.workspaces[0]
	}
	return nil
}

// roleMenuTail 在「以角色启动」子菜单项尾部轻量化展示引擎与权限摘要。
func roleMenuTail(c *ui.Context, m locales.Messages, r store.Role) {
	t := c.Theme()
	ui.Row(c).Gap(6).AlignItems(ui.Center).Shrink(0).Children(func() {
		if r.Agent != "" {
			ui.Text(c, agentTitle(r.Agent)).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
		}
		rolePermBadge(c, m, r.Permission)
	})
}
