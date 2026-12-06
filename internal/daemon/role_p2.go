package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	maxRoleMemoryBytes       = 16 << 10 // 角色长期记忆单文件上限 16 KiB
	maxRoleMemoryInjectBytes = 4000     // 注入提示词的记忆上限，避免挤占上下文
	maxSquadNameRunes        = 40
	maxSquadDescBytes        = 1000
	maxSquadRoles            = 8
)

// --- 角色长期记忆（$POSSE_HOME/role-memory/<id>.md）

type roleMemoryParams struct {
	ID      string `json:"id,omitempty"`
	Role    string `json:"role,omitempty"`
	Content string `json:"content,omitempty"`
}

type roleMemoryResult struct {
	ID        string    `json:"id"`
	Content   string    `json:"content"`
	Bytes     int       `json:"bytes"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

func validRoleMemoryID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func (d *Daemon) roleMemoryPath(roleID string) (string, bool) {
	if d.cfg.Home == "" || !validRoleMemoryID(roleID) {
		return "", false
	}
	return filepath.Join(d.cfg.Home, "role-memory", roleID+".md"), true
}

func normalizeRoleMemoryContent(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func (d *Daemon) readRoleMemory(roleID string) (string, time.Time, error) {
	path, ok := d.roleMemoryPath(roleID)
	if !ok {
		return "", time.Time{}, nil
	}
	d.roleMemoryMu.Lock()
	defer d.roleMemoryMu.Unlock()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", time.Time{}, nil
	}
	raw, ok := readBoundedRegularFile(path, maxRoleMemoryBytes)
	if !ok {
		return "", time.Time{}, nil
	}
	return normalizeRoleMemoryContent(string(raw)), info.ModTime(), nil
}

func (d *Daemon) writeRoleMemory(roleID, raw string) (string, time.Time, error) {
	content := normalizeRoleMemoryContent(raw)
	if len(content) > maxRoleMemoryBytes {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "role memory is too long")
	}
	path, ok := d.roleMemoryPath(roleID)
	if !ok {
		return "", time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "invalid role id")
	}
	d.roleMemoryMu.Lock()
	defer d.roleMemoryMu.Unlock()
	if content == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "save role memory: %v", err)
		}
		return "", time.Time{}, nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "save role memory: %v", err)
	}
	tmp, err := os.CreateTemp(dir, ".mem-*")
	if err != nil {
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "save role memory: %v", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.WriteString(content + "\n"); err != nil {
		_ = tmp.Close()
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "save role memory: %v", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "save role memory: %v", err)
	}
	if err := tmp.Close(); err != nil {
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "save role memory: %v", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return "", time.Time{}, rpc.Errorf(rpc.CodeInternal, "save role memory: %v", err)
	}
	cleanup = false
	var mod time.Time
	if info, err := os.Stat(path); err == nil {
		mod = info.ModTime()
	}
	return content, mod, nil
}

func (d *Daemon) deleteRoleMemory(roleID string) {
	path, ok := d.roleMemoryPath(roleID)
	if !ok {
		return
	}
	d.roleMemoryMu.Lock()
	_ = os.Remove(path)
	d.roleMemoryMu.Unlock()
}

// roleMemorySection 读取角色长期记忆并裁剪到安全提示长度，供独立角色终端与群聊上下文共用。
func (d *Daemon) roleMemorySection(roleID string) string {
	if roleID == "" {
		return ""
	}
	content, _, err := d.readRoleMemory(roleID)
	if err != nil || content == "" {
		return ""
	}
	if len(content) > maxRoleMemoryInjectBytes {
		content = trimUTF8Bytes(content, maxRoleMemoryInjectBytes)
	}
	return "Role Long-Term Memory (accumulated conventions & lessons for this role):\n" + content
}

func (d *Daemon) resolveRoleByParams(id, sel string) (store.Role, error) {
	id = strings.TrimSpace(id)
	sel = strings.TrimSpace(sel)
	var (
		r   store.Role
		err error
	)
	switch {
	case id != "":
		r, err = d.store.Role(id)
		sel = id
	case sel != "":
		r, err = d.store.FindRole(sel)
	default:
		return store.Role{}, rpc.Errorf(rpc.CodeBadRequest, "role is required")
	}
	if errors.Is(err, store.ErrNotFound) {
		return store.Role{}, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
	}
	if err != nil {
		return store.Role{}, rpc.Errorf(rpc.CodeInternal, "get role: %v", err)
	}
	return r, nil
}

func (d *Daemon) roleMemoryGet(_ context.Context, raw json.RawMessage) (any, error) {
	var p roleMemoryParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	r, err := d.resolveRoleByParams(p.ID, p.Role)
	if err != nil {
		return nil, err
	}
	content, updatedAt, err := d.readRoleMemory(r.ID)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "read role memory: %v", err)
	}
	return roleMemoryResult{
		ID:        r.ID,
		Content:   content,
		Bytes:     len(content),
		UpdatedAt: updatedAt,
	}, nil
}

func (d *Daemon) roleMemorySet(_ context.Context, raw json.RawMessage) (any, error) {
	var p roleMemoryParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	r, err := d.resolveRoleByParams(p.ID, p.Role)
	if err != nil {
		return nil, err
	}
	content, updatedAt, err := d.writeRoleMemory(r.ID, p.Content)
	if err != nil {
		return nil, err
	}
	return roleMemoryResult{
		ID:        r.ID,
		Content:   content,
		Bytes:     len(content),
		UpdatedAt: updatedAt,
	}, nil
}

// --- 小队模板（Squad Templates）

type squadSaveParams struct {
	ID          string   `json:"id,omitempty"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Mode        string   `json:"mode,omitempty"` // free | pipeline | parallel
	RoleIDs     []string `json:"roleIds"`
	LeadRoleID  string   `json:"leadRoleId,omitempty"`
	AutoHandoff bool     `json:"autoHandoff,omitempty"`
}

func (d *Daemon) squadList(ctx context.Context, _ json.RawMessage) (any, error) {
	squads, err := d.store.SquadsContext(ctx)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list squads: %v", err)
	}
	return map[string]any{"squads": squads}, nil
}

func (d *Daemon) normalizeSquadParams(p squadSaveParams) (store.Squad, error) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "squad name is required")
	}
	if utf8.RuneCountInString(name) > maxSquadNameRunes {
		return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "squad name is too long")
	}
	desc := strings.TrimSpace(p.Description)
	if len(desc) > maxSquadDescBytes {
		return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "squad description is too long")
	}
	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	if mode == "" {
		mode = store.SquadModeFree
	}
	switch mode {
	case store.SquadModeFree, store.SquadModePipeline, store.SquadModeParallel:
	default:
		return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "invalid squad mode %q", p.Mode)
	}
	roleIDs := cleanStringSlice(p.RoleIDs)
	if len(roleIDs) == 0 {
		return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "squad requires at least one role")
	}
	if len(roleIDs) > maxSquadRoles {
		return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "squad has too many roles")
	}
	resolved := make([]string, 0, len(roleIDs))
	for _, sel := range roleIDs {
		r, err := d.store.FindRole(sel)
		if errors.Is(err, store.ErrNotFound) {
			return store.Squad{}, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
		}
		if err != nil {
			return store.Squad{}, rpc.Errorf(rpc.CodeInternal, "get role: %v", err)
		}
		if !slices.Contains(resolved, r.ID) {
			resolved = append(resolved, r.ID)
		}
	}
	leadRoleID := ""
	if sel := strings.TrimSpace(p.LeadRoleID); sel != "" {
		lr, err := d.store.FindRole(sel)
		if errors.Is(err, store.ErrNotFound) {
			return store.Squad{}, rpc.Errorf(rpc.CodeNotFound, "role %q not found", sel)
		}
		if err != nil {
			return store.Squad{}, rpc.Errorf(rpc.CodeInternal, "get role: %v", err)
		}
		if !slices.Contains(resolved, lr.ID) {
			return store.Squad{}, rpc.Errorf(rpc.CodeBadRequest, "lead role must be a member of the squad")
		}
		leadRoleID = lr.ID
	}
	autoHandoff := p.AutoHandoff && mode == store.SquadModePipeline
	return store.Squad{
		ID:          strings.TrimSpace(p.ID),
		Name:        name,
		Description: desc,
		Mode:        mode,
		RoleIDs:     resolved,
		LeadRoleID:  leadRoleID,
		AutoHandoff: autoHandoff,
	}, nil
}

func (d *Daemon) squadSave(_ context.Context, raw json.RawMessage) (any, error) {
	var p squadSaveParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	sq, err := d.normalizeSquadParams(p)
	if err != nil {
		return nil, err
	}
	saved, err := d.store.SaveSquad(sq)
	if errors.Is(err, store.ErrSquadNameTaken) {
		return nil, rpc.Errorf(rpc.CodeConflict, "squad %q already exists", sq.Name)
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "squad %q not found", sq.ID)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "save squad: %v", err)
	}
	return saved, nil
}

func (d *Daemon) squadDelete(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Squad string `json:"squad"`
		ID    string `json:"id"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	sel := strings.TrimSpace(p.Squad)
	var (
		found store.Squad
		err   error
	)
	switch {
	case id != "":
		found, err = d.store.Squad(id)
		sel = id
	case sel != "":
		found, err = d.store.FindSquad(sel)
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "squad is required")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "squad %q not found", sel)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "find squad: %v", err)
	}
	if err := d.store.DeleteSquad(found.ID); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "delete squad: %v", err)
	}
	return map[string]any{"deleted": found.ID}, nil
}

type squadPresetSeed struct {
	nameEN, descEN string
	mode           string
}

var starterSquadPresets = []squadPresetSeed{
	{
		nameEN: "Delivery Pipeline",
		descEN: "Break down requirements, implement changes, and audit before landing.",
		mode:   store.SquadModePipeline,
	},
	{
		nameEN: "Cross-Review Squad",
		descEN: "Two roles independently review designs or diffs and cross-check blind spots.",
		mode:   store.SquadModeParallel,
	},
}

func squadPresetAliases(name string) []string {
	low := strings.ToLower(strings.TrimSpace(name))
	for _, s := range starterSquadPresets {
		zh := errtext.MessageIn(errtext.ZH, s.nameEN)
		if low == strings.ToLower(s.nameEN) || (zh != "" && low == strings.ToLower(zh)) {
			if zh != "" && !strings.EqualFold(zh, s.nameEN) {
				return []string{s.nameEN, zh}
			}
			return []string{s.nameEN}
		}
	}
	return nil
}

func matchPresetRole(roles []store.Role, presetEN string) string {
	aliases := presetAliases(presetEN)
	for _, r := range roles {
		low := strings.ToLower(strings.TrimSpace(r.Name))
		for _, a := range aliases {
			if low == strings.ToLower(a) {
				return r.ID
			}
		}
	}
	return ""
}

func (d *Daemon) squadPresets(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Squads []squadSaveParams `json:"squads,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	roles, err := d.store.Roles()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list roles: %v", err)
	}
	if len(roles) == 0 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "create roles before importing squad presets")
	}

	templates := p.Squads
	if len(templates) == 0 {
		lang := errtext.SystemLang()
		templates = make([]squadSaveParams, 0, len(starterSquadPresets))
		for _, s := range starterSquadPresets {
			templates = append(templates, squadSaveParams{
				Name:        errtext.MessageIn(lang, s.nameEN),
				Description: errtext.MessageIn(lang, s.descEN),
				Mode:        s.mode,
			})
		}
	}

	// 自动匹配当前角色库里最贴合的成员组合（即使角色改过名也能优雅回退到可用角色）
	pickPipelineRoles := func() []string {
		var ids []string
		for _, en := range []string{"Architect", "Backend", "Frontend", "Reviewer"} {
			if id := matchPresetRole(roles, en); id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
				if len(ids) >= 3 {
					break
				}
			}
		}
		for _, r := range roles {
			if len(ids) >= 3 {
				break
			}
			if !slices.Contains(ids, r.ID) {
				ids = append(ids, r.ID)
			}
		}
		return ids
	}
	pickReviewRoles := func() []string {
		var ids []string
		for _, en := range []string{"Architect", "Reviewer"} {
			if id := matchPresetRole(roles, en); id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if len(ids) < 2 {
			for _, r := range roles {
				if r.Permission == store.RolePermReadOnly && !slices.Contains(ids, r.ID) {
					ids = append(ids, r.ID)
					if len(ids) >= 2 {
						break
					}
				}
			}
		}
		for _, r := range roles {
			if len(ids) >= 2 {
				break
			}
			if !slices.Contains(ids, r.ID) {
				ids = append(ids, r.ID)
			}
		}
		return ids
	}

	for i := range templates {
		if len(templates[i].RoleIDs) == 0 {
			if templates[i].Mode == store.SquadModeParallel {
				templates[i].RoleIDs = pickReviewRoles()
			} else {
				templates[i].RoleIDs = pickPipelineRoles()
			}
		}
	}

	normalized := make([]store.Squad, 0, len(templates))
	for _, tpl := range templates {
		sq, err := d.normalizeSquadParams(tpl)
		if err != nil {
			return nil, err
		}
		sq.ID = ""
		normalized = append(normalized, sq)
	}

	existing, err := d.store.Squads()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list squads: %v", err)
	}
	existingNames := make(map[string]bool, len(existing))
	for _, sq := range existing {
		existingNames[strings.ToLower(strings.TrimSpace(sq.Name))] = true
	}

	added := make([]store.Squad, 0, len(normalized))
	for _, sq := range normalized {
		dup := existingNames[strings.ToLower(strings.TrimSpace(sq.Name))]
		if !dup {
			for _, alias := range squadPresetAliases(sq.Name) {
				if existingNames[strings.ToLower(alias)] {
					dup = true
					break
				}
			}
		}
		if dup {
			continue
		}
		saved, err := d.store.SaveSquad(sq)
		if errors.Is(err, store.ErrSquadNameTaken) {
			continue
		}
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "save preset squad: %v", err)
		}
		existingNames[strings.ToLower(strings.TrimSpace(saved.Name))] = true
		added = append(added, saved)
	}
	squads, err := d.store.Squads()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list squads: %v", err)
	}
	return map[string]any{"added": added, "squads": squads}, nil
}

type squadLaunchParams struct {
	ID               string `json:"id,omitempty"`
	Squad            string `json:"squad,omitempty"`
	Workspace        string `json:"workspace"`
	Title            string `json:"title,omitempty"`
	IsolateWorktrees bool   `json:"isolateWorktrees,omitempty"`
}

type squadLaunchResult struct {
	Discussion store.Discussion `json:"discussion"`
	Members    []store.Member   `json:"members"`
}

func (d *Daemon) squadLaunch(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.userOnly(raw); err != nil {
		return nil, err
	}
	var p squadLaunchParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	sel := strings.TrimSpace(p.Squad)
	var (
		sq  store.Squad
		err error
	)
	switch {
	case id != "":
		sq, err = d.store.Squad(id)
		sel = id
	case sel != "":
		sq, err = d.store.FindSquad(sel)
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "squad is required")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "squad %q not found", sel)
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "find squad: %v", err)
	}

	wsSel := strings.TrimSpace(p.Workspace)
	if wsSel == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "workspace is required")
	}
	ws, err := d.workspace(wsSel)
	if err != nil {
		return nil, err
	}

	var roles []store.Role
	for _, rid := range sq.RoleIDs {
		r, rerr := d.store.Role(rid)
		if rerr != nil {
			continue
		}
		roles = append(roles, r)
	}
	if len(roles) == 0 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "squad has no available roles")
	}

	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = sq.Name
	}
	desc := buildSquadDiscussionDesc(sq, roles)

	createRaw, _ := json.Marshal(discCreateParams{
		Workspace:   ws.ID,
		Title:       title,
		Description: desc,
	})
	discAny, err := d.discCreate(ctx, createRaw)
	if err != nil {
		return nil, err
	}
	disc := discAny.(store.Discussion)

	canIsolate := false
	if p.IsolateWorktrees {
		if proj, perr := d.store.FindProject(ws.ProjectID); perr == nil && (proj.Kind == "git" || len(ws.Repos) > 0) {
			canIsolate = true
		}
	}
	suffix := store.NewID("")
	if len(suffix) > 6 {
		suffix = suffix[:6]
	}

	members := make([]store.Member, 0, len(roles))
	pipelineOrder := make([]string, 0, len(roles))
	leadMemberID := ""
	for i, r := range roles {
		mp := discMemberParams{
			Discussion: disc.Key,
			RoleID:     r.ID,
		}
		// 仅对非只读角色在 Git 项目中创建独立 worktree；只读角色受硬隔离保护可直接共享主工作区
		if canIsolate && r.Permission != store.RolePermReadOnly {
			mp.Worktree = squadMemberWorktreeName(r.Name, i, suffix)
			if ws.Kind == "worktree" && ws.Branch != "" {
				mp.Base = ws.Branch
			}
		} else {
			mp.Workspace = ws.ID
		}
		mRaw, _ := json.Marshal(mp)
		mAny, merr := d.discMemberAdd(ctx, mRaw)
		if merr != nil && mp.Worktree != "" {
			// worktree 创建失败时回退到原工作区，避免整队建群失败
			log.Printf("squad %s launch: isolate worktree for role %s failed (%v); falling back to workspace %s", sq.ID, r.ID, merr, ws.ID)
			mp.Worktree, mp.Base, mp.Workspace = "", "", ws.ID
			mRaw, _ = json.Marshal(mp)
			mAny, merr = d.discMemberAdd(ctx, mRaw)
		}
		if merr != nil {
			log.Printf("squad %s launch: add role %s failed: %v", sq.ID, r.ID, merr)
			continue
		}
		if mb, ok := mAny.(store.Member); ok {
			members = append(members, mb)
			pipelineOrder = append(pipelineOrder, mb.ID)
			if sq.LeadRoleID != "" && r.ID == sq.LeadRoleID {
				leadMemberID = mb.ID
			}
		}
	}
	if len(members) == 0 {
		return nil, rpc.Errorf(rpc.CodeInternal, "launch squad: failed to add any role members")
	}
	if err := d.store.SetDiscussionSquadMeta(disc.Key, sq.Mode, pipelineOrder, leadMemberID, sq.AutoHandoff); err != nil {
		log.Printf("squad %s launch: save squad meta: %v", sq.ID, err)
	} else if updated, derr := d.store.Discussion(disc.Key); derr == nil {
		disc = updated
	}
	return squadLaunchResult{Discussion: disc, Members: members}, nil
}

func squadMemberWorktreeName(roleName string, idx int, suffix string) string {
	slug := scheduleSlug(roleName)
	if slug == "job" {
		slug = fmt.Sprintf("m%d", idx+1)
	}
	return fmt.Sprintf("sq-%s-%d-%s", slug, idx+1, suffix)
}

func buildSquadDiscussionDesc(sq store.Squad, roles []store.Role) string {
	var parts []string
	if d := strings.TrimSpace(sq.Description); d != "" {
		parts = append(parts, d)
	}
	names := make([]string, 0, len(roles))
	leadName := ""
	for _, r := range roles {
		names = append(names, r.Name)
		if sq.LeadRoleID != "" && r.ID == sq.LeadRoleID {
			leadName = r.Name
		}
	}
	switch sq.Mode {
	case store.SquadModePipeline:
		parts = append(parts, fmt.Sprintf("Squad mode: Pipeline (%s). Hand off work sequentially in this order.", strings.Join(names, " -> ")))
	case store.SquadModeParallel:
		parts = append(parts, fmt.Sprintf("Squad mode: Parallel cross-check (%s). Analyze independently and compare findings.", strings.Join(names, ", ")))
	}
	if leadName != "" {
		parts = append(parts, fmt.Sprintf("Lead role: %s (coordinate members via posse discussion mention, heavy subtasks via posse task start --role, and milestones via posse discussion summarize).", leadName))
	}
	return strings.Join(parts, "\n")
}
