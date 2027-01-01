package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"posse/internal/agent"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/internal/term"
	"posse/internal/writecoord"
)

// --- projects

type projectAddParams struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	SetupScript string `json:"setupScript"`
}

type projectInfo struct {
	store.Project
	Workspaces int `json:"workspaces"`
}

func (d *Daemon) rejectReadOnlyPeer(ctx context.Context, op string) error {
	info, err := d.resolveBotCaller(ctx, "")
	if err != nil {
		return err
	}
	if info.IsReadOnly {
		return rpc.Errorf(rpc.CodePermissionDenied, "read-only session cannot execute %s", op)
	}
	return nil
}

func (d *Daemon) projectAdd(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyPeer(ctx, "project.add"); err != nil {
		return nil, err
	}
	return workspaceRPCOp(d, ctx, raw, func(ctx context.Context, p projectAddParams) (any, error) {
		if strings.TrimSpace(p.SetupScript) != "" {
			// 禁止受管终端通过 project.add 注入宿主机无沙箱 setupScript 绕过信任门禁。
			if err := d.deskRejectTerminalPeer(ctx, "project.add"); err != nil {
				return nil, err
			}
		}
		if p.Path == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "path required")
		}
		path := p.Path
		if strings.Contains("/"+path+"/", "/../") {
			// Abs 会先清掉 link/..；含父目录时先按文件系统解析，普通软链接仍保留显示路径。
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "%s is not a directory", path)
			}
			path = resolved
		}
		path, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s is not a directory", path)
		}
		release, err := d.lockWritePaths(ctx, []string{path})
		if err != nil {
			return nil, err
		}
		defer release()
		if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s is not a directory", path)
		}
		if existing, err := d.store.FindProject(path); err == nil {
			return nil, rpc.Errorf(rpc.CodeConflict, "project %s already added as %q", path, existing.Name)
		}
		name := p.Name
		if name == "" {
			name = filepath.Base(path)
		}
		if err := validName(name); err != nil {
			return nil, err
		}
		kind := "folder"
		if top := gitx.TopLevel(ctx, path); top != "" && samePath(top, path) {
			kind = "git"
		}
		proj := store.Project{ID: store.NewID("p_"), Name: name, Path: path, Kind: kind, SetupScript: p.SetupScript, CreatedAt: time.Now()}
		if err := d.store.AddProject(proj); err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return nil, rpc.Errorf(rpc.CodeConflict, "project name %q already used", name)
			}
			return nil, err
		}
		// 项目目录本身就是第一个工作区，对应 git 仓库的主 worktree
		main := store.Workspace{ID: store.NewID("w_"), ProjectID: proj.ID, Name: "main", Path: path, Kind: "main", CreatedAt: time.Now()}
		if kind == "git" {
			main.Branch, _ = gitx.CurrentBranch(ctx, path)
		}
		if err := d.store.AddWorkspace(main); err != nil {
			return nil, err
		}
		return projectInfo{Project: proj, Workspaces: 1}, nil
	})
}

func (d *Daemon) projectList(ctx context.Context, _ json.RawMessage) (any, error) {
	ps, err := d.store.ProjectsContext(ctx)
	if err != nil {
		return nil, err
	}
	counts, err := d.store.WorkspaceCountsContext(ctx)
	if err != nil {
		return nil, err
	}
	out := []projectInfo{}
	for _, p := range ps {
		out = append(out, projectInfo{Project: p, Workspaces: counts[p.ID]})
	}
	return out, nil
}

type projectSetParams struct {
	Project     string  `json:"project"`
	Name        *string `json:"name"`
	SetupScript *string `json:"setupScript"`
	SingleRepo  *bool   `json:"singleRepo"`
}

func (d *Daemon) projectSet(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyPeer(ctx, "project.set"); err != nil {
		return nil, err
	}
	return workspaceRPCOp(d, ctx, raw, func(ctx context.Context, p projectSetParams) (any, error) {
		proj, err := d.project(p.Project)
		if err != nil {
			return nil, err
		}
		proj, release, err := d.lockProjectSettings(ctx, proj.ID)
		if err != nil {
			return nil, err
		}
		defer release()
		if p.Name != nil {
			if err := validName(*p.Name); err != nil {
				return nil, err
			}
			proj.Name = *p.Name
		}
		if p.SetupScript != nil {
			if strings.TrimSpace(*p.SetupScript) != "" && *p.SetupScript != proj.SetupScript {
				// 禁止受管终端借 project.set 写入任意宿主机 setupScript 绕过 .posse/worktree-setup 信任门禁。
				if err := d.deskRejectTerminalPeer(ctx, "project.set"); err != nil {
					return nil, err
				}
			}
			proj.SetupScript = *p.SetupScript
		}
		if p.SingleRepo != nil {
			proj.SingleRepo = *p.SingleRepo
		}
		if err := d.store.UpdateProject(proj); err != nil {
			return nil, err
		}
		return proj, nil
	})
}

// repoWorktreeSetupRel 是仓库内可选的 worktree 初始化脚本路径（相对项目根目录），
// 仅在项目未配置 setupScript 且用户已按内容 SHA-256 明确信任时执行。
const (
	repoWorktreeSetupRel = ".posse/worktree-setup"
	maxRepoSetupSize     = 64 << 10
)

type repoSetupInfo struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName"`
	Path        string `json:"path"`
	Exists      bool   `json:"exists"`
	Trusted     bool   `json:"trusted"`
	Hash        string `json:"hash,omitempty"`
	TrustedHash string `json:"trustedHash,omitempty"`
	Content     string `json:"content,omitempty"`
	SetupScript string `json:"setupScript,omitempty"`
}

// inspectRepoSetup 用 os.OpenRoot + O_NOFOLLOW 安全读取项目根目录内的 .posse/worktree-setup，
// 拒绝符号链接、目录逃逸与超大脚本，并计算内容 SHA-256 与项目已信任哈希比对。
func inspectRepoSetup(proj store.Project) (repoSetupInfo, error) {
	info := repoSetupInfo{
		ProjectID:   proj.ID,
		ProjectName: proj.Name,
		Path:        repoWorktreeSetupRel,
		TrustedHash: proj.SetupTrustHash,
		SetupScript: proj.SetupScript,
	}
	if strings.TrimSpace(proj.Path) == "" {
		return info, nil
	}
	root, err := os.OpenRoot(proj.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return info, nil
		}
		return info, err
	}
	defer root.Close()
	dirFi, err := root.Lstat(".posse")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return info, nil
		}
		return info, err
	}
	if dirFi.Mode()&os.ModeSymlink != 0 || !dirFi.IsDir() {
		return info, rpc.Errorf(rpc.CodePermissionDenied, "%s must reside in a real .posse directory inside the project", repoWorktreeSetupRel)
	}
	fi, err := root.Lstat(repoWorktreeSetupRel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return info, nil
		}
		return info, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return info, rpc.Errorf(rpc.CodePermissionDenied, "%s must be a regular file inside the project", repoWorktreeSetupRel)
	}
	if fi.Size() > maxRepoSetupSize {
		return info, rpc.Errorf(rpc.CodeBadRequest, "%s exceeds the %d KB size limit", repoWorktreeSetupRel, maxRepoSetupSize/1024)
	}
	f, err := root.OpenFile(repoWorktreeSetupRel, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return info, rpc.Errorf(rpc.CodePermissionDenied, "open %s: %v", repoWorktreeSetupRel, err)
	}
	defer f.Close()
	if st, serr := f.Stat(); serr != nil || !st.Mode().IsRegular() {
		return info, rpc.Errorf(rpc.CodePermissionDenied, "%s must be a regular file inside the project", repoWorktreeSetupRel)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxRepoSetupSize+1))
	if err != nil {
		return info, err
	}
	if len(raw) > maxRepoSetupSize {
		return info, rpc.Errorf(rpc.CodeBadRequest, "%s exceeds the %d KB size limit", repoWorktreeSetupRel, maxRepoSetupSize/1024)
	}
	sum := sha256.Sum256(raw)
	info.Exists = true
	info.Hash = hex.EncodeToString(sum[:])
	info.Content = string(raw)
	info.Trusted = proj.SetupTrustHash != "" && proj.SetupTrustHash == info.Hash
	return info, nil
}

type projectSetupInfoParams struct {
	Project string `json:"project"`
}

func (d *Daemon) projectSetupInfo(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[projectSetupInfoParams](raw)
	if err != nil {
		return nil, err
	}
	proj, err := d.project(p.Project)
	if err != nil {
		return nil, err
	}
	return inspectRepoSetup(proj)
}

type projectTrustSetupParams struct {
	Project string `json:"project"`
	Hash    string `json:"hash,omitempty"`
	Clear   bool   `json:"clear,omitempty"`
}

// projectTrustSetup 由人类明确信任或撤销项目仓库的 .posse/worktree-setup（按内容 SHA-256 绑定）。
// 禁止任何受管终端调用，防止 Agent 自批仓库脚本。
func (d *Daemon) projectTrustSetup(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "project.trust_setup"); err != nil {
		return nil, err
	}
	return workspaceRPCOp(d, ctx, raw, func(ctx context.Context, p projectTrustSetupParams) (any, error) {
		proj, err := d.project(p.Project)
		if err != nil {
			return nil, err
		}
		proj, release, err := d.lockProjectSettings(ctx, proj.ID)
		if err != nil {
			return nil, err
		}
		defer release()
		if p.Clear {
			if err := d.store.SetProjectSetupTrustHash(proj.ID, ""); err != nil {
				return nil, err
			}
			proj.SetupTrustHash = ""
			return inspectRepoSetup(proj)
		}
		info, err := inspectRepoSetup(proj)
		if err != nil {
			return nil, err
		}
		if !info.Exists {
			return nil, rpc.Errorf(rpc.CodeNotFound, "%s not found in project %s", repoWorktreeSetupRel, proj.Name)
		}
		want := strings.TrimSpace(p.Hash)
		if want == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "hash required to trust %s", repoWorktreeSetupRel)
		}
		if want != info.Hash {
			return nil, rpc.Errorf(rpc.CodeConflict, "%s changed on disk (expected %s, got %s); review again before trusting", repoWorktreeSetupRel, want, info.Hash)
		}
		if err := d.store.SetProjectSetupTrustHash(proj.ID, info.Hash); err != nil {
			return nil, err
		}
		proj.SetupTrustHash = info.Hash
		info.TrustedHash = info.Hash
		info.Trusted = true
		return info, nil
	})
}

type projectReorderParams struct {
	Projects []string `json:"projects"`
}

func (d *Daemon) projectReorder(ctx context.Context, raw json.RawMessage) (any, error) {
	return workspaceRPCOp(d, ctx, raw, func(ctx context.Context, p projectReorderParams) (any, error) {
		release, err := d.writes.Acquire(ctx, writecoord.Scope{Keys: []string{"projects:order"}})
		if err != nil {
			return nil, err
		}
		defer release()
		if err := d.store.ReorderProjects(p.Projects); err != nil {
			return nil, err
		}
		return d.projectList(ctx, nil)
	})
}

type projectRmParams struct {
	Project string `json:"project"`
	Force   bool   `json:"force"`
	// DiscardFiles 只在项目目录不在了时起作用：连同 worktree 工作区留下的目录一起删（里面没提交的改动跟着丢）
	DiscardFiles bool `json:"discardFiles"`
}

// projectRm 只移除登记，不删除项目目录；有 worktree 工作区或运行中的终端时需要 force。
func (d *Daemon) projectRm(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyPeer(ctx, "project.rm"); err != nil {
		return nil, err
	}
	return workspaceRPCOp(d, ctx, raw, func(ctx context.Context, p projectRmParams) (any, error) {
		proj, err := d.project(p.Project)
		if err != nil {
			return nil, err
		}
		state, release, err := d.lockProjectWrite(ctx, proj.ID, nil, true)
		if err != nil {
			return nil, err
		}
		defer release()
		proj, ws := state.project, state.workspaces
		// 项目目录已经没了：git 删不了它的 worktree，force 时连同 worktree 工作区一起移除，只删记录和残留目录
		gone := projectGone(proj, ws)
		for _, w := range ws {
			if w.Kind == "worktree" && !(gone && p.Force) {
				if gone {
					return nil, rpc.Errorf(rpc.CodeConflict, "project directory %s no longer exists; pass force to remove it with its worktree workspaces", proj.Path)
				}
				return nil, rpc.Errorf(rpc.CodeConflict, "project has worktree workspace %q; remove it first", w.Name)
			}
			if running := d.runningIn(w.ID); running > 0 && !p.Force {
				return nil, rpc.Errorf(rpc.CodeConflict, "workspace %q has %d running terminals; pass force to close them", w.Name, running)
			}
		}
		var left []string
		for _, w := range ws {
			d.closeWorkspaceTerminals(w.ID)
			d.store.DeleteEndedTerminals(w.ID)
			if w.Kind == "worktree" {
				if l := d.removeLeftover(w.Path, p.DiscardFiles); l != "" {
					left = append(left, l)
				}
			}
		}
		if err := d.store.DeleteProject(proj.ID); err != nil {
			return nil, err
		}
		_ = d.store.DisableSchedulesForProject(proj.ID, time.Now())
		d.emitEvent("schedule", "updated", "", 0)
		out := map[string]any{"removed": proj.ID}
		if len(left) > 0 {
			out["left"], out["repoGone"] = left, true
		}
		return out, nil
	})
}

// --- workspaces

type workspaceCreateParams struct {
	Project string `json:"project"`
	Name    string `json:"name"`
	Mode    string `json:"mode"` // auto | folder | worktree | attach
	Path    string `json:"path"` // attach：项目已有的、不是 posse 建的 worktree 目录
	Branch  string `json:"branch"`
	Base    string `json:"base"`
	// Repos 是多仓库目录上建 worktree 时选的仓库（在项目目录里的相对路径）
	Repos   []string `json:"repos"`
	NoSetup bool     `json:"noSetup"`
	Agent   string   `json:"agent"`
	agent.Model
	Prompt string `json:"prompt"`
}

type workspaceInfo struct {
	store.Workspace
	Project   string         `json:"project"`
	Label     string         `json:"label"`
	Terminals []terminalInfo `json:"terminals"`
	Setup     *setupResult   `json:"setup,omitempty"`
	Dirty     *bool          `json:"dirty,omitempty"`
}

type setupResult struct {
	OK     bool   `json:"ok"`
	Output string `json:"output"`
}

func (d *Daemon) workspaceCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyPeer(ctx, "workspace.create"); err != nil {
		return nil, err
	}
	return workspaceRPCOp(d, ctx, raw, func(ctx context.Context, p workspaceCreateParams) (any, error) {
		p.Agent = agent.NormalizeName(p.Agent)
		if p.Agent == "" && !p.Model.IsZero() {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "model, effort, and fast mode require agent")
		}
		if p.Agent != "" {
			// 建工作区/worktree 之前先无副作用校验 agent 与模型/档位/快速模式，避免失败后遗留工作区或分支
			if err := d.validateLaunchConfig(p.Agent, p.Model, p.Prompt); err != nil {
				return nil, err
			}
		}
		proj, err := d.project(p.Project)
		if err != nil {
			return nil, err
		}
		w, setup, err := d.createWorkspace(ctx, proj, p)
		if err != nil {
			return nil, err
		}
		info := workspaceInfo{Workspace: w, Project: proj.Name, Label: proj.Name + "/" + w.Name, Terminals: []terminalInfo{}, Setup: setup}
		if p.Agent != "" {
			s, err := d.startAgentValidated(w, p.Agent, p.Model, p.Prompt, 0, 0)
			if err != nil {
				return nil, err
			}
			info.Terminals = append(info.Terminals, d.terminalInfo(s))
		}
		return info, nil
	})
}

// createWorkspace 建工作区记录，worktree 模式下同时建 git worktree 并运行 setup 脚本。
func (d *Daemon) createWorkspace(ctx context.Context, proj store.Project, p workspaceCreateParams) (store.Workspace, *setupResult, error) {
	w, setup, _, err := d.createWorkspaceWithMeta(ctx, proj, p)
	return w, setup, err
}

// createWorkspaceWithMeta 与 createWorkspace 相同，额外返回本次 worktree 是否新建了 Git 分支（供失败回滚决定是否删除分支）。
func (d *Daemon) createWorkspaceWithMeta(ctx context.Context, proj store.Project, p workspaceCreateParams) (store.Workspace, *setupResult, bool, error) {
	ctx, finish, opErr := d.beginWorkspaceOperation(ctx)
	if opErr != nil {
		return store.Workspace{}, nil, false, opErr
	}
	defer finish()
	if err := validName(p.Name); err != nil {
		return store.Workspace{}, nil, false, err
	}
	if p.Name == "main" {
		return store.Workspace{}, nil, false, rpc.Errorf(rpc.CodeBadRequest, "name main is reserved for the project directory")
	}
	mode := p.Mode
	if mode == "" || mode == "auto" {
		mode = "folder"
		if proj.Kind == "git" || len(p.Repos) > 0 {
			mode = "worktree"
		}
	}
	var paths []string
	if mode == "worktree" {
		paths = append(paths, filepath.Join(d.worktreeRoot(), proj.Name, p.Name))
		for _, rel := range p.Repos {
			if filepath.IsAbs(rel) || upward(filepath.Clean(rel)) {
				return store.Workspace{}, nil, false, rpc.Errorf(rpc.CodeBadRequest, "%s is not a git repository in project %s", rel, proj.Name)
			}
			paths = append(paths, filepath.Join(proj.Path, rel))
		}
	} else if mode == "attach" && p.Path != "" {
		paths = append(paths, p.Path)
	}
	state, release, lockErr := d.lockProjectWrite(ctx, proj.ID, paths, false)
	if lockErr != nil {
		return store.Workspace{}, nil, false, lockErr
	}
	defer release()
	if state.project.Path != proj.Path || state.project.Name != proj.Name {
		return store.Workspace{}, nil, false, workspaceWriteChanged()
	}
	proj = state.project
	// 在建 git worktree 前先解析并校验初始化脚本，未信任仓库脚本直接拒绝且不残留 worktree/分支。
	var effectiveSetup string
	if mode == "worktree" && !p.NoSetup {
		if strings.TrimSpace(proj.SetupScript) != "" {
			effectiveSetup = proj.SetupScript
		} else {
			rinfo, rerr := inspectRepoSetup(proj)
			if rerr != nil {
				return store.Workspace{}, nil, false, rerr
			}
			if rinfo.Exists {
				if !rinfo.Trusted {
					shortHash := rinfo.Hash
					if len(shortHash) > 12 {
						shortHash = shortHash[:12]
					}
					return store.Workspace{}, nil, false, rpc.Errorf(rpc.CodePermissionDenied,
						"untrusted repo setup script %s (sha256:%s) in project %s; run `posse project trust-setup %s` or pass --no-setup to skip",
						repoWorktreeSetupRel, shortHash, proj.Name, proj.Name)
				}
				effectiveSetup = rinfo.Content
			}
		}
	}
	w := store.Workspace{ID: store.NewID("w_"), ProjectID: proj.ID, Name: p.Name, Kind: mode, CreatedAt: time.Now()}
	var undoRepos func() // 多仓库 worktree 建好了、记录没写进去时撤掉
	var branchCreated bool
	var err error
	switch mode {
	case "folder":
		w.Path = proj.Path
	case "attach":
		// 别的工具或命令行建的 worktree：记成 folder，删工作区时只删记录，不删别人的目录和分支
		path, err := d.attachPath(ctx, proj, p.Path)
		if err != nil {
			return w, nil, false, err
		}
		w.Kind, w.Path = "folder", path
		w.Branch, _ = gitx.CurrentBranch(ctx, path)
	case "worktree":
		w.Branch = p.Branch
		if w.Branch == "" {
			w.Branch = p.Name
		}
		if len(p.Repos) > 0 {
			// 同名的工作区先挡掉，免得在各仓库建了 worktree 和分支才发现写不进记录
			if ws, err := d.store.Workspaces(proj.ID); err == nil && slices.ContainsFunc(ws, func(o store.Workspace) bool { return o.Name == p.Name }) {
				return w, nil, false, rpc.Errorf(rpc.CodeConflict, "workspace %s/%s already exists", proj.Name, p.Name)
			}
			w.Path = filepath.Join(d.worktreeRoot(), proj.Name, p.Name)
			if undoRepos, err = d.addRepoWorktrees(ctx, proj, &w, p.Repos, p.Base); err != nil {
				return w, nil, false, err
			}
			break
		}
		if proj.Kind != "git" {
			return w, nil, false, rpc.Errorf(rpc.CodeBadRequest, "project %s is not a git repository; pass the repositories to put in the worktree", proj.Name)
		}
		w.BaseRef = gitx.ResolveBaseRef(ctx, proj.Path, p.Base)
		w.Path = filepath.Join(d.worktreeRoot(), proj.Name, p.Name)
		if _, err := os.Stat(w.Path); err == nil {
			return w, nil, false, rpc.Errorf(rpc.CodeConflict, "%s already exists", w.Path)
		}
		if err := os.MkdirAll(filepath.Dir(w.Path), 0o755); err != nil {
			return w, nil, false, err
		}
		branchCreated = !gitx.BranchExists(ctx, proj.Path, w.Branch)
		if err := gitx.AddWorktree(ctx, proj.Path, w.Path, w.Branch, w.BaseRef); err != nil {
			return w, nil, false, rpc.Errorf(rpc.CodeConflict, "%v", err)
		}
	default:
		return w, nil, false, rpc.Errorf(rpc.CodeBadRequest, "unknown mode %q (auto, folder, worktree, attach)", mode)
	}
	if err := d.store.AddWorkspace(w); err != nil {
		switch {
		case undoRepos != nil:
			undoRepos()
		case mode == "worktree":
			gitx.RemoveWorktree(context.WithoutCancel(ctx), proj.Path, w.Path, true)
			if branchCreated {
				_ = gitx.DeleteBranch(context.WithoutCancel(ctx), proj.Path, w.Branch, true)
			}
		}
		if strings.Contains(err.Error(), "UNIQUE") {
			return w, nil, false, rpc.Errorf(rpc.CodeConflict, "workspace %s/%s already exists", proj.Name, p.Name)
		}
		return w, nil, false, err
	}
	// setup 可以反向调用 Posse；登记和回滚已经完成，不能拿着资源锁等待脚本。
	// 生命周期仍保留，交接与退出会等到脚本结束。
	release()
	var setup *setupResult
	if mode == "worktree" && effectiveSetup != "" && !p.NoSetup {
		setup = runSetup(ctx, proj, w, effectiveSetup)
	}
	return w, setup, branchCreated, nil
}

// cleanupOwnedWorktree 回收刚创建但 setup 或启动失败的临时 worktree 及其数据库记录；
// 仅当 deleteBranch 为 true（即分支由本次新建）时删除 Git 分支，避免误删用户已有分支。
func (d *Daemon) cleanupOwnedWorktree(ctx context.Context, w store.Workspace, deleteBranch bool) {
	if w.ID == "" || w.Kind != "worktree" {
		return
	}
	cleanupCtx := context.WithoutCancel(ctx)
	raw, err := json.Marshal(workspaceRmParams{
		Workspace:      w.ID,
		Force:          true,
		DeleteBranch:   deleteBranch,
		CloseTerminals: true,
		DiscardFiles:   true,
	})
	if err != nil {
		return
	}
	_, _ = d.workspaceRm(cleanupCtx, raw)
}

// attachPath 检查 dir 是项目仓库的另一个 worktree，且还没有工作区，返回解析过符号链接的路径。
func (d *Daemon) attachPath(ctx context.Context, proj store.Project, dir string) (string, error) {
	if proj.Kind != "git" {
		return "", rpc.Errorf(rpc.CodeBadRequest, "project %s is not a git repository", proj.Name)
	}
	if dir == "" {
		return "", rpc.Errorf(rpc.CodeBadRequest, "path required")
	}
	path, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	if top := gitx.TopLevel(ctx, path); top == "" || !samePath(top, path) {
		return "", rpc.Errorf(rpc.CodeBadRequest, "%s is not a git worktree root", dir)
	}
	if c := gitx.CommonDir(ctx, path); c == "" || c != gitx.CommonDir(ctx, proj.Path) {
		return "", rpc.Errorf(rpc.CodeBadRequest, "%s is not a worktree of project %s", dir, proj.Name)
	}
	ws, err := d.store.Workspaces(proj.ID)
	if err != nil {
		return "", err
	}
	for _, w := range ws {
		if samePath(w.Path, path) {
			return "", rpc.Errorf(rpc.CodeConflict, "%s is already workspace %s", dir, w.Name)
		}
	}
	return path, nil
}

// runSetup 在新 worktree 里用登录 shell 执行项目的 setup 脚本。
func runSetup(ctx context.Context, proj store.Project, w store.Workspace, script string) *setupResult {
	if lifecycle, _ := ctx.Value(workspaceOperationContext{}).(*Daemon); !isDesktopRequest(ctx) && lifecycle == nil {
		ctx = context.WithoutCancel(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, agent.UserShell(), "-l", "-c", script)
	// 停止 daemon 时收走 setup 的子进程，不能让它继续改写即将关闭的工作区。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	var runErr error
	defer func() {
		if (ctx.Err() != nil || errors.Is(runErr, exec.ErrWaitDelay)) && cmd.Process != nil {
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}()
	cmd.Dir = w.Path
	extraEnv := []string{
		"POSSE_WORKSPACE_ID=" + w.ID,
		"POSSE_WORKSPACE_PATH=" + w.Path,
	}
	if proj.Path != "" {
		extraEnv = append(extraEnv, "POSSE_PROJECT_PATH="+proj.Path)
	}
	if w.BaseRef != "" {
		extraEnv = append(extraEnv, "POSSE_BASE_REF="+w.BaseRef)
	}
	cmd.Env = term.Environ(extraEnv)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	runErr = cmd.Run()
	s := out.String()
	if len(s) > 4096 {
		s = "…" + s[len(s)-4096:]
	}
	if runErr != nil {
		s += "\n" + runErr.Error()
	}
	return &setupResult{OK: runErr == nil, Output: s}
}

type workspaceListParams struct {
	Project string `json:"project"`
	Dirty   bool   `json:"dirty"`
}

func (d *Daemon) workspaceList(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[workspaceListParams](raw)
	if err != nil {
		return nil, err
	}
	projectID := ""
	if p.Project != "" {
		proj, err := d.project(p.Project)
		if err != nil {
			return nil, err
		}
		projectID = proj.ID
	}
	ws, err := d.store.WorkspacesContext(ctx, projectID)
	if err != nil {
		return nil, err
	}
	idx, err := d.loadWorkspaceIndexContext(ctx, false)
	if err != nil {
		return nil, err
	}
	sessions := d.sessionsByWorkspace()
	lost, err := d.lostByWorkspaceContext(ctx)
	if err != nil {
		return nil, err
	}
	discTerms := d.discussionTerminalsContext(ctx)
	busyWorkers := &busyWorkerSnapshot{}
	out := []workspaceInfo{}
	for _, w := range ws {
		out = append(out, d.buildWorkspaceInfo(ctx, w, p.Dirty, idx.label(w), sessions[w.ID], lost[w.ID], discTerms, busyWorkers))
	}
	return out, nil
}

func (d *Daemon) workspaceInfo(ctx context.Context, w store.Workspace, dirty bool) workspaceInfo {
	return d.buildWorkspaceInfo(ctx, w, dirty, d.workspaceLabel(w), d.sessionsIn(w.ID), d.lostIn(w.ID), d.discussionTerminals(), nil)
}

func (d *Daemon) buildWorkspaceInfo(ctx context.Context, w store.Workspace, dirty bool, label string, sessions []*session, lost []store.Terminal, discTerms map[string]store.DiscussionTerminalMeta, busyWorkers *busyWorkerSnapshot) workspaceInfo {
	info := workspaceInfo{Workspace: w, Label: label, Terminals: d.terminalInfosWithMeta(ctx, sessions, lost, discTerms, busyWorkers)}
	info.Project, _, _ = strings.Cut(info.Label, "/")
	// 桌面目录快照不执行 Git；Git 状态由独立服务负责，不能在查询中刷新索引。
	if isDesktopReadOnlyRequest(ctx) {
		dirty = false
	}
	if dirty && len(w.Repos) > 0 {
		v := reposDirty(ctx, w)
		info.Dirty = &v
	} else if dirty && w.Kind != "folder" {
		if out, err := gitx.Dirty(ctx, w.Path); err == nil {
			v := out != ""
			info.Dirty = &v
		}
	}
	return info
}

type workspaceSel struct {
	Workspace string `json:"workspace"`
}

func (d *Daemon) workspaceShow(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[workspaceSel](raw)
	if err != nil {
		return nil, err
	}
	w, err := d.workspace(p.Workspace)
	if err != nil {
		return nil, err
	}
	return d.workspaceInfo(ctx, w, true), nil
}

type workspaceCurrentParams struct {
	TerminalID string `json:"terminalId"`
	Cwd        string `json:"cwd"`
}

// workspaceCurrent 优先按调用方所在终端判断，否则取路径最长匹配的工作区。
func (d *Daemon) workspaceCurrent(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[workspaceCurrentParams](raw)
	if err != nil {
		return nil, err
	}
	w, err := d.currentWorkspace(p.TerminalID, p.Cwd)
	if err != nil {
		return nil, err
	}
	return d.workspaceInfo(ctx, w, false), nil
}

func (d *Daemon) currentWorkspace(terminalID, cwd string) (store.Workspace, error) {
	if terminalID != "" {
		if s := d.liveSession(terminalID); s != nil {
			if w, err := d.store.Workspace(s.WorkspaceID); err == nil {
				return w, nil
			}
		}
	}
	ws, err := d.store.Workspaces("")
	if err != nil {
		return store.Workspace{}, err
	}
	var best *store.Workspace
	for i, w := range ws {
		if !within(cwd, w.Path) {
			continue
		}
		// 同一路径上 main 优先于额外的文件夹工作区
		if best == nil || len(w.Path) > len(best.Path) || (len(w.Path) == len(best.Path) && w.Kind == "main") {
			best = &ws[i]
		}
	}
	if best == nil {
		return store.Workspace{}, rpc.Errorf(rpc.CodeNotFound, "no workspace contains %s; pass a workspace", cwd)
	}
	return *best, nil
}

type workspaceRmParams struct {
	Workspace      string `json:"workspace"`
	Force          bool   `json:"force"`
	CloseTerminals bool   `json:"closeTerminals,omitempty"`
	DeleteBranch   bool   `json:"deleteBranch"`
	// DiscardFiles 只在仓库不在了时起作用：连同留下的工作区目录一起删
	DiscardFiles bool `json:"discardFiles"`
}

func (d *Daemon) workspaceRm(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyPeer(ctx, "workspace.rm"); err != nil {
		return nil, err
	}
	return workspaceRPCOp(d, ctx, raw, func(ctx context.Context, p workspaceRmParams) (any, error) {
		w, err := d.workspace(p.Workspace)
		if err != nil {
			return nil, err
		}
		state, release, err := d.lockProjectWrite(ctx, w.ProjectID, nil, true)
		if err != nil {
			return nil, err
		}
		defer release()
		w, err = state.workspace(w.ID)
		if err != nil {
			return nil, err
		}
		if w.Kind == "main" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "main workspace is the project directory; remove the project instead")
		}
		if running := d.runningIn(w.ID); running > 0 && !p.Force && !p.CloseTerminals {
			return nil, rpc.Errorf(rpc.CodeConflict, "workspace has %d running terminals; pass force to close them", running)
		}
		left, repoGone := "", false
		if w.Kind == "worktree" && len(w.Repos) > 0 {
			if left, repoGone, err = d.removeRepoWorktrees(ctx, w, p.Force, p.DeleteBranch, p.DiscardFiles); err != nil {
				return nil, err
			}
		} else if w.Kind == "worktree" {
			proj, err := d.store.FindProject(w.ProjectID)
			if err != nil {
				return nil, err
			}
			gone := isRepoGone(proj.Path)
			if gone && !p.Force {
				return nil, rpc.Errorf(rpc.CodeConflict, "project directory %s no longer exists; pass force to remove the workspace anyway", proj.Path)
			}
			if out, err := gitx.Dirty(ctx, w.Path); err == nil && out != "" && !p.Force {
				return nil, rpc.Errorf(rpc.CodeConflict, "worktree has uncommitted changes; pass force to discard:\n%s", out)
			}
			if p.DeleteBranch && w.Branch != "" && !gone {
				if err := gitx.CanDeleteBranch(ctx, proj.Path, w.Branch, w.Path, p.Force); err != nil {
					return nil, rpc.Errorf(rpc.CodeConflict, "%v", err)
				}
			}
			d.closeWorkspaceTerminals(w.ID)
			if gone {
				// 仓库没了，git worktree remove 和删分支都做不了：只删记录；留下的目录要 DiscardFiles 才删
				left, repoGone = d.removeLeftover(w.Path, p.DiscardFiles), true
			} else if _, statErr := os.Stat(w.Path); statErr == nil {
				if err := gitx.RemoveWorktree(ctx, proj.Path, w.Path, p.Force); err != nil {
					return nil, rpc.Errorf(rpc.CodeConflict, "%v", err)
				}
			} else {
				// 目录已被外部删除时先修剪 prunable worktree 记录，避免后续 git branch -d/-D 因残留引用失败。
				gitx.PruneWorktrees(ctx, proj.Path)
			}
			if p.DeleteBranch && w.Branch != "" && !gone && gitx.BranchExists(ctx, proj.Path, w.Branch) {
				if err := gitx.DeleteBranch(ctx, proj.Path, w.Branch, p.Force); err != nil {
					// worktree 已从磁盘移除，同步清理数据库记录防止残留僵尸工作区。
					d.store.DeleteEndedTerminals(w.ID)
					if delErr := d.store.DeleteWorkspace(w.ID); delErr != nil {
						return nil, rpc.Errorf(rpc.CodeConflict, "worktree removed, delete workspace failed (%v), and %v", delErr, err)
					}
					return nil, rpc.Errorf(rpc.CodeConflict, "worktree removed but %v", err)
				}
			}
		} else {
			d.closeWorkspaceTerminals(w.ID)
		}
		d.store.DeleteEndedTerminals(w.ID)
		if err := d.store.DeleteWorkspace(w.ID); err != nil {
			return nil, err
		}
		out := map[string]any{"removed": w.ID}
		if left != "" {
			// 留下的目录：多仓库的除了各仓库的 worktree 还有别的文件（不带 force 时不删），
			// 或者仓库不在了、没带 DiscardFiles（repoGone）
			out["left"] = left
			if repoGone {
				out["repoGone"] = true
			}
		}
		return out, nil
	})
}

type workspaceRelocateParams struct {
	Workspace string `json:"workspace"`
	Path      string `json:"path"`
}

// workspaceRelocate 给目录在外面挪了地方的工作区重新指定目录。main 工作区就是项目目录，
// 连项目和同一目录上的工作区一起改。git 项目要求新目录是仓库根目录，worktree 还要是这个仓库的。
func (d *Daemon) workspaceRelocate(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyPeer(ctx, "workspace.relocate"); err != nil {
		return nil, err
	}
	return workspaceRPCOp(d, ctx, raw, func(ctx context.Context, p workspaceRelocateParams) (any, error) {
		w, err := d.workspace(p.Workspace)
		if err != nil {
			return nil, err
		}
		proj, err := d.store.FindProject(w.ProjectID)
		if err != nil {
			return nil, err
		}
		if p.Path == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "path required")
		}
		path, err := filepath.EvalSymlinks(p.Path)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
		}
		if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s is not a directory", p.Path)
		}
		state, release, err := d.lockProjectWrite(ctx, proj.ID, []string{path}, true)
		if err != nil {
			return nil, err
		}
		defer release()
		if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s is not a directory", p.Path)
		}
		proj = state.project
		w, err = state.workspace(w.ID)
		if err != nil {
			return nil, err
		}
		// 旧目录已经不在，比较不了符号链接，按字面比
		onProject := w.Kind == "main" || filepath.Clean(w.Path) == filepath.Clean(proj.Path)
		if proj.Kind == "git" && len(w.Repos) == 0 {
			if top := gitx.TopLevel(ctx, path); top == "" || !samePath(top, path) {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "%s is not a git repository root", p.Path)
			}
			if _, err := os.Stat(proj.Path); err == nil && !onProject {
				if c := gitx.CommonDir(ctx, path); c == "" || c != gitx.CommonDir(ctx, proj.Path) {
					return nil, rpc.Errorf(rpc.CodeBadRequest, "%s is not a worktree of project %s", p.Path, proj.Name)
				}
			}
		}
		ws, err := d.store.Workspaces("")
		if err != nil {
			return nil, err
		}
		moving := func(o store.Workspace) bool {
			return o.ID == w.ID || onProject && o.ProjectID == proj.ID && filepath.Clean(o.Path) == filepath.Clean(proj.Path)
		}
		for _, o := range ws {
			if !moving(o) && samePath(o.Path, path) {
				return nil, rpc.Errorf(rpc.CodeConflict, "%s is already workspace %s", p.Path, o.Name)
			}
		}
		branch := gitx.Head(path)
		if len(w.Repos) > 0 {
			// 多仓库工作区的根不是仓库，Head 会往上找到不相干的仓库；分支是各仓库共用的那个，不变
			branch = ""
		}
		if onProject {
			if err := d.store.SetProjectPath(proj.ID, path); err != nil {
				return nil, err
			}
		}
		for _, o := range ws {
			if moving(o) {
				if err := d.store.SetWorkspacePath(o.ID, path, cmp.Or(branch, o.Branch)); err != nil {
					return nil, err
				}
			}
		}
		if len(w.Repos) > 0 {
			for _, r := range w.Repos {
				gitx.RepairWorktree(ctx, r.Source, repoDir(path, r.Path))
			}
		} else if proj.Kind == "git" {
			// 修不好不挡：worktree 自己的 .git 还指着仓库，照样能用
			if onProject {
				gitx.RepairWorktree(ctx, path)
			} else {
				gitx.RepairWorktree(ctx, proj.Path, path)
			}
		}
		if w, err = d.store.Workspace(w.ID); err != nil {
			return nil, err
		}
		return d.workspaceInfo(ctx, w, false), nil
	})
}

func (d *Daemon) runningIn(workspaceID string) int {
	n := 0
	for _, s := range d.sessionsIn(workspaceID) {
		if s.Running() {
			n++
		}
	}
	return n
}

func (d *Daemon) closeWorkspaceTerminals(workspaceID string) {
	d.closeSessions(d.sessionsIn(workspaceID), 2*time.Second)
}

// --- helpers

func validName(name string) error {
	if name == "" {
		return rpc.Errorf(rpc.CodeBadRequest, "name required")
	}
	if name == "." || name == ".." || strings.HasPrefix(name, "-") || strings.ContainsAny(name, `/\:*?"<>|~^`) {
		return rpc.Errorf(rpc.CodeBadRequest, "invalid name %q", name)
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return rpc.Errorf(rpc.CodeBadRequest, "name %q must not contain spaces", name)
		}
	}
	return nil
}

func samePath(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

func within(path, dir string) bool {
	if path == "" {
		return false
	}
	// macOS 的 /tmp、/var 是软链接，两边都解析后再比较
	if p, err := filepath.EvalSymlinks(path); err == nil {
		path = p
	}
	if d, err := filepath.EvalSymlinks(dir); err == nil {
		dir = d
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
}

var errExited = errors.New("terminal has exited")

func (d *Daemon) mustRunning(s *session) error {
	if !s.Running() {
		return rpc.Errorf(rpc.CodeConflict, "%v (exit code %d)", errExited, s.ExitCode())
	}
	return nil
}

// isRepoGone 报告仓库目录或它的 .git 已经不存在（被删或挪走，也可能是所在的磁盘没挂载）。
func isRepoGone(dir string) bool {
	for _, p := range []string{dir, filepath.Join(dir, ".git")} {
		if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

// projectGone 报告项目的仓库已经不在了：单仓库看项目目录，多仓库工作区看它用到的每个仓库。
func projectGone(proj store.Project, ws []store.Workspace) bool {
	if _, err := os.Stat(proj.Path); errors.Is(err, fs.ErrNotExist) {
		return true
	}
	for _, w := range ws {
		if w.Kind != "worktree" {
			continue
		}
		if len(w.Repos) == 0 {
			return isRepoGone(proj.Path)
		}
		for _, r := range w.Repos {
			if !isRepoGone(r.Source) {
				return false
			}
		}
		return true
	}
	return false
}

// worktreeRoot 返回新建 Posse 托管 git worktree 的根目录：
// 日常数据目录（~/.posse）与开发数据目录（~/.posse-dev）存放数据库和凭据，为避免用户代码工作区
// 与敏感点目录共用前缀，新建 worktree 默认分别落到 ~/posse-worktrees 与 ~/posse-worktrees-dev；
// 其他显式指定的 POSSE_HOME（如隔离测试或服务端自定义目录）仍落在 $POSSE_HOME/worktrees。
func (d *Daemon) worktreeRoot() string {
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		cfgClean := filepath.Clean(d.cfg.Home)
		if cfgClean == filepath.Clean(filepath.Join(home, ".posse")) {
			return filepath.Join(home, "posse-worktrees")
		}
		if cfgClean == filepath.Clean(filepath.Join(home, devHomeName)) {
			return filepath.Join(home, "posse-worktrees-dev")
		}
	}
	return filepath.Join(d.cfg.Home, "worktrees")
}

// managedWorktreeRoots 返回允许自动清理残余目录的全部托管 worktree 根目录（新根 + 历史 $POSSE_HOME/worktrees）。
func (d *Daemon) managedWorktreeRoots() []string {
	cur := d.worktreeRoot()
	legacy := filepath.Join(d.cfg.Home, "worktrees")
	if filepath.Clean(cur) == filepath.Clean(legacy) {
		return []string{cur}
	}
	return []string{cur, legacy}
}

// removeLeftover 处理仓库已经不在的 worktree 工作区留下的目录，返回删完还在的目录（没有就是空）。
// 仓库不在可能只是磁盘没挂载，目录里没提交的改动又没法用 git 查，discard 为真才删；不存在或是空目录直接当清理掉了。
// 只删受管 worktree 根目录（~/posse-worktrees 与历史 $POSSE_HOME/worktrees）里面的，记录里的路径指到别处（attach 进来的、被改过的）就不碰。
func (d *Daemon) removeLeftover(path string, discard bool) string {
	entries, err := os.ReadDir(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	// 两边都解析符号链接再比：中间哪一级是指到外面的链接，字面上在里面、删的却是外面的目录。
	// 最后一级不解析，它是链接时删掉的只是链接本身
	parent, parentErr := filepath.EvalSymlinks(filepath.Dir(filepath.Clean(path)))
	if parentErr != nil {
		return path
	}
	target := filepath.Join(parent, filepath.Base(path))
	insideManaged := false
	for _, rawRoot := range d.managedWorktreeRoots() {
		root, rootErr := filepath.EvalSymlinks(rawRoot)
		if rootErr != nil {
			continue
		}
		rel, relErr := filepath.Rel(root, target)
		if relErr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			insideManaged = true
			break
		}
	}
	if !insideManaged {
		return path
	}
	if err == nil && len(entries) == 0 {
		os.Remove(path)
	} else if discard {
		os.RemoveAll(path)
	}
	if _, err := os.Lstat(path); err == nil {
		return path
	}
	return ""
}
