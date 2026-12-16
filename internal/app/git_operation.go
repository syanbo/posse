package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"posse/internal/client"
	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

// 准备动作和确认回调使用同一份目标；储藏行可能来自未选中的另一个仓库。
type gitOperationTarget struct {
	syncBase             bool
	request              appRequest
	params               rpc.GitFetchParams
	view                 *filesView
	repository, selected *gitState
	project, workspace   string
}

func (a *app) gitTarget(w *workspace, v *filesView, g *gitState) gitOperationTarget {
	return gitOperationTarget{
		request: a.request(),
		params:  rpc.GitFetchParams{WorkspaceID: w.ID, WorkspacePath: w.Path, Expected: g.identity},
		view:    v, repository: g, selected: v.git,
		project: w.ProjectID, workspace: w.Name,
	}
}

func (t gitOperationTarget) current() bool {
	if !t.request.current() {
		return false
	}
	a, v, g := t.request.app, t.view, t.repository
	w := a.workspace(t.params.WorkspaceID)
	return w != nil && w.Path == t.params.WorkspacePath && w.ProjectID == t.project && a.files[w.ID] == v && v.git == t.selected && v.repoAt(g.repo) == g && g.identity == t.params.Expected
}

func (t gitOperationTarget) writable() bool {
	return t.current() && t.request.mayWrite()
}

// 查看端的动作入口保持安静，不借 git.write 报错或准备确认回调。
func (a *app) targetWriteControls() bool {
	if !a.typedFetch() {
		return true
	}
	r := a.request()
	return r.current() && r.client != nil && r.client.Desktop != nil && (r.host == nil || r.snapshot.Controlled)
}

// 已发送操作归主机所有，关闭弹窗、重新发现仓库和连接换代都不取消它。
// acknowledged 只解除用户明确核对过的未知操作的阻塞，不把它记成成功。
type targetGitOp[P, R any] struct {
	target                               gitOperationTarget
	ref                                  rpc.DesktopOperationRef
	params                               P
	project, workspace                   string
	request                              appRequest
	at                                   time.Time
	what                                 string
	retainedBytes                        int
	completed                            func(R)
	repos                                []*gitState
	result                               *R
	err                                  string
	unknown, done, acknowledged          bool
	checking, canceling, cancelRequested bool
	checkSeq                             uint64
	seen                                 bool
	automatic                            bool
	autoKey                              string
	queryAt                              time.Time
	commits                              int
	stopped                              bool
}

type (
	targetFetch              = targetGitOp[rpc.GitFetchParams, rpc.GitFetchResult]
	targetBranchOperation    = targetGitOp[rpc.GitBranchParams, rpc.GitBranchResult]
	targetCommitOperation    = targetGitOp[rpc.GitCommitParams, rpc.GitCommitResult]
	targetHistoryOperation   = targetGitOp[rpc.GitHistoryParams, rpc.GitHistoryResult]
	targetIntegrateOperation = targetGitOp[rpc.GitIntegrateParams, rpc.GitIntegrateResult]
	targetPathsOperation     = targetGitOp[rpc.GitPathsParams, rpc.GitPathsResult]
	targetPushOperation      = targetGitOp[rpc.GitPushParams, rpc.GitPushResult]
	targetStashOperation     = targetGitOp[rpc.GitStashParams, rpc.GitStashResult]
	targetUpdateOperation    = targetGitOp[rpc.GitUpdateParams, rpc.GitUpdateResult]
)

func gitOpKind[P any]() string {
	var zero P
	switch any(zero).(type) {
	case rpc.GitFetchParams:
		return "fetch"
	case rpc.GitBranchParams:
		return "branch"
	case rpc.GitCommitParams:
		return "commit"
	case rpc.GitHistoryParams:
		return "history"
	case rpc.GitIntegrateParams:
		return "integrate"
	case rpc.GitPathsParams:
		return "paths"
	case rpc.GitPushParams:
		return "push"
	case rpc.GitStashParams:
		return "stash"
	case rpc.GitUpdateParams:
		return "update"
	default:
		return "op"
	}
}

func gitOpFetchParams[P any](p P) rpc.GitFetchParams {
	switch v := any(p).(type) {
	case rpc.GitFetchParams:
		return v
	case rpc.GitBranchParams:
		return v.GitFetchParams
	case rpc.GitCommitParams:
		return v.GitFetchParams
	case rpc.GitHistoryParams:
		return v.GitFetchParams
	case rpc.GitIntegrateParams:
		return v.GitFetchParams
	case rpc.GitPathsParams:
		return v.GitFetchParams
	case rpc.GitPushParams:
		return v.GitFetchParams
	case rpc.GitStashParams:
		return v.GitFetchParams
	case rpc.GitUpdateParams:
		return v.GitFetchParams
	default:
		return rpc.GitFetchParams{}
	}
}

type gitOpResultInfo struct {
	status        string
	started       bool
	err           *rpc.Error
	logs          []gitx.Run
	logsTruncated bool
}

func gitOpResultMeta[R any](r R) gitOpResultInfo {
	switch v := any(r).(type) {
	case rpc.GitFetchResult:
		return gitOpResultInfo{v.Status, v.Started, v.Error, v.Logs, v.LogsTruncated}
	case rpc.GitBranchResult:
		return gitOpResultInfo{v.Status, v.Started, v.Error, v.Logs, v.LogsTruncated}
	case rpc.GitCommitResult:
		return gitOpResultInfo{v.Status, v.Started, v.Error, v.Logs, v.LogsTruncated}
	case rpc.GitHistoryResult:
		return gitOpResultInfo{v.Status, v.Started, v.Error, v.Logs, v.LogsTruncated}
	case rpc.GitIntegrateResult:
		return gitOpResultInfo{v.Status, v.Started, v.Error, v.Logs, v.LogsTruncated}
	case rpc.GitPathsResult:
		return gitOpResultInfo{v.Status, v.Started, v.Error, v.Logs, v.LogsTruncated}
	case rpc.GitPushResult:
		return gitOpResultInfo{v.Status, v.Started, v.Error, v.Logs, v.LogsTruncated}
	case rpc.GitStashResult:
		return gitOpResultInfo{v.Status, v.Started, v.Error, v.Logs, v.LogsTruncated}
	case rpc.GitUpdateResult:
		return gitOpResultInfo{v.Status, v.Started, v.Error, v.Logs, v.LogsTruncated}
	default:
		return gitOpResultInfo{}
	}
}

func (s *targetGitOp[P, R]) pending() bool { return !s.done && !s.acknowledged }

func (s *targetGitOp[P, R]) key() string {
	return fmt.Sprintf("%s:%s:%s:%d:%d", gitOpKind[P](), s.ref.Desktop.ClientID, s.ref.Desktop.InstanceID, s.ref.Desktop.Epoch, s.ref.Sequence)
}

func (s *targetGitOp[P, R]) matchesRepository(g *gitState) bool {
	exp := gitOpFetchParams(s.params).Expected
	return exp == g.identity || exp.CommonDir != "" && exp.CommonDir == g.identity.CommonDir
}

type preparedGitOp[R any] interface {
	Ref() rpc.DesktopOperationRef
	Execute(context.Context) (R, error)
}

type gitExecHooks[P, R any] struct {
	quiet     bool
	initOp    func(*targetGitOp[P, R])
	onStale   func(*targetGitOp[P, R])
	onReply   func(*targetGitOp[P, R], bool)
	onExecErr func(*targetGitOp[P, R], error) bool
	onDoneErr func(*targetGitOp[P, R])
}

type gitWriteSpec[P, R any] struct {
	slice       func(*app) *[]*targetGitOp[P, R]
	busyKind    gitKind
	busySlot    func(*gitState) **targetGitOp[P, R]
	resultLimit int
	paramsLimit int
	includeRef  bool

	defaultWhat          string
	silentCancel         bool
	reportExecErr        bool
	queueAcrossWorktrees bool
	markDirtyConfirm     bool
	finishUsesPathsCtrl  bool

	prepare        func(*client.Client, P) (preparedGitOp[R], error)
	status         func(context.Context, *client.Client, rpc.DesktopOperationRef, P) (rpc.DesktopOperation, *R, error)
	storeParams    func(P) P
	retained       func(P) int
	validParams    func(P) bool
	inputsMatch    func(*app, gitOperationTarget, P) bool
	findForFn      func(*app, *gitState) *targetGitOp[P, R]
	releaseFn      func(*app, *targetGitOp[P, R])
	onHold         func(*gitState, *targetGitOp[P, R])
	onRelease      func(*gitState, *targetGitOp[P, R])
	onRejected     func(*app, *targetGitOp[P, R])
	onQueryDoneErr func(*app, *targetGitOp[P, R])
	onResultErr    func(locales.Messages, *targetGitOp[P, R], R) string
	findFinishRepo func(*app, *targetGitOp[P, R], *filesView) *gitState
	onPreFinish    func(*app, *targetGitOp[P, R], R, *filesView, *gitState)
	onFinish       func(*app, *targetGitOp[P, R], R, appRequest, locales.Messages, *filesView, *gitState)
	recordSlot     func(*gitOpRecord, *targetGitOp[P, R])
	statusText     func(locales.Messages, *targetGitOp[P, R]) string
	partialText    func(locales.Messages) string
	cancelLabel    func(locales.Messages) string
	capacityErr    func(locales.Messages) string
}

func (spec *gitWriteSpec[P, R]) findFor(a *app, g *gitState) *targetGitOp[P, R] {
	if spec.findForFn != nil {
		return spec.findForFn(a, g)
	}
	if g == nil {
		return nil
	}
	list := *spec.slice(a)
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].matchesRepository(g) {
			return list[i]
		}
	}
	return nil
}

func (spec *gitWriteSpec[P, R]) hold(a *app, s *targetGitOp[P, R], g *gitState) {
	if spec.busySlot == nil {
		return
	}
	if s.pending() && g.busy == "" && !slices.Contains(s.repos, g) {
		what := s.what
		if what == "" {
			what = spec.defaultWhat
		}
		g.busy, g.busyKind = what, spec.busyKind
		*spec.busySlot(g) = s
		if spec.onHold != nil {
			spec.onHold(g, s)
		}
		g.cancel = func() { spec.cancel(a, appL(), s) }
		s.repos = append(s.repos, g)
	}
}

func (spec *gitWriteSpec[P, R]) release(a *app, s *targetGitOp[P, R]) {
	if spec.releaseFn != nil {
		spec.releaseFn(a, s)
		return
	}
	if spec.busySlot == nil {
		s.repos = nil
		return
	}
	for _, g := range s.repos {
		slot := spec.busySlot(g)
		if slot != nil && *slot == s {
			g.busy, g.busyKind, g.cancel = "", "", nil
			*slot = nil
			if spec.onRelease != nil {
				spec.onRelease(g, s)
			}
			a.gitNext(g)
		}
	}
	s.repos = nil
}

// 每个未决操作预留最大响应空间；只回收完成或明确处置的历史。
func (spec *gitWriteSpec[P, R]) reserveWithin(a *app, maxItems, maxBytes, retained int) bool {
	list := spec.slice(a)
	for {
		used := 0
		for _, s := range *list {
			b, _ := json.Marshal(s.params)
			used += s.retainedBytes + len(b) + len(s.err) + len(s.project) + len(s.workspace) + 1024
			if spec.includeRef {
				used += len(s.ref.Desktop.ClientID) + len(s.ref.Desktop.InstanceID)
			}
			// 用户确认新操作只解除阻塞，原执行和查询仍可能交回完整结果。
			if !s.done {
				used += spec.resultLimit
			} else {
				b, _ = json.Marshal(s.result)
				used += len(b)
			}
		}
		if len(*list) < maxItems && used+retained+spec.resultLimit+spec.paramsLimit+1024 <= maxBytes {
			return true
		}
		i := slices.IndexFunc(*list, func(s *targetGitOp[P, R]) bool { return !s.pending() })
		if i < 0 {
			return false
		}
		*list = slices.Delete(*list, i, i+1)
	}
}

func (spec *gitWriteSpec[P, R]) reserve(a *app, retained int) bool {
	return spec.reserveWithin(a, gitConsoleMax, targetFetchBytes, retained)
}

func (spec *gitWriteSpec[P, R]) repoWritable(a *app, g *gitState) bool {
	s := spec.findFor(a, g)
	for _, view := range a.files {
		for _, candidate := range view.repos.list {
			if candidate == g || candidate.identity.CommonDir != "" && candidate.identity.CommonDir == g.identity.CommonDir {
				if candidate.busy != "" && (s == nil || spec.busySlot == nil || *spec.busySlot(candidate) != s) {
					return false
				}
			}
		}
	}
	return s == nil || !s.pending() || s.unknown && !s.checking && !s.canceling
}

func (spec *gitWriteSpec[P, R]) writable(a *app, v *filesView, g *gitState) bool {
	if !a.fetchWritable(v) || !a.request().mayWrite() {
		return false
	}
	return spec.repoWritable(a, g)
}

func (spec *gitWriteSpec[P, R]) inputsCurrent(a *app, target gitOperationTarget, p P) bool {
	if !spec.writable(a, target.view, target.repository) || !target.writable() || (spec.validParams != nil && !spec.validParams(p)) {
		return false
	}
	return spec.inputsMatch == nil || spec.inputsMatch(a, target, p)
}

func (spec *gitWriteSpec[P, R]) confirmPending(a *app, m locales.Messages, g *gitState, title, action string, markDirty bool, current func() bool, next func()) bool {
	previous := spec.findFor(a, g)
	if previous == nil || !previous.pending() {
		return false
	}
	if !previous.unknown {
		return true
	}
	a.confirm(title, m.FetchNewBody(), action, func() {
		a.update(func() {
			if !current() || !previous.pending() || !previous.unknown || previous.checking || previous.canceling {
				return
			}
			previous.acknowledged = true
			// 释放先运行本机队列，新动作等已有队列结束后再复查输入。
			spec.release(a, previous)
			next()
		})
	})
	if markDirty {
		a.markDirty()
	}
	return true
}

func (spec *gitWriteSpec[P, R]) start(a *app, m locales.Messages, target gitOperationTarget, what string, p P, check func() bool, completed func(R)) {
	current := func() bool { return spec.inputsCurrent(a, target, p) && (check == nil || check()) }
	if !current() {
		return
	}
	if spec.confirmPending(a, m, target.repository, what, m.FetchNewAction(), spec.markDirtyConfirm, current, func() {
		spec.afterQueue(a, m, target, what, p, check, completed)
	}) {
		return
	}
	spec.execute(a, m, target, what, p, completed)
}

// 只在用户确认解除未知结果的阻塞后排队；旧闭包的执行路径保持原样。
func (spec *gitWriteSpec[P, R]) afterQueue(a *app, m locales.Messages, target gitOperationTarget, what string, p P, check func() bool, completed func(R)) {
	if !a.fetchWritable(target.view) || !target.writable() || (spec.inputsMatch != nil && !spec.inputsMatch(a, target, p)) || check != nil && !check() {
		return
	}
	if s := spec.findFor(a, target.repository); s != nil && s.pending() {
		if !spec.queueAcrossWorktrees || gitOpFetchParams(s.params).Expected == gitOpFetchParams(p).Expected || s.unknown {
			return
		}
		// 另一个 worktree 也共用 common-dir；等它完成后复查固定前提。
		spec.hold(a, s, target.repository)
	}
	for _, view := range a.files {
		for _, g := range view.repos.list {
			if (g == target.repository || g.identity.CommonDir != "" && g.identity.CommonDir == target.repository.identity.CommonDir) && g.busy != "" {
				g.queue = append(g.queue, gitOp{m: m, what: what, ready: func() { spec.afterQueue(a, m, target, what, p, check, completed) }})
				return
			}
		}
	}
	spec.execute(a, m, target, what, p, completed)
}

func (spec *gitWriteSpec[P, R]) execute(a *app, m locales.Messages, target gitOperationTarget, what string, p P, completed func(R)) {
	if !spec.inputsCurrent(a, target, p) {
		return
	}
	spec.run(a, m, target, what, p, completed, gitExecHooks[P, R]{})
}

func (spec *gitWriteSpec[P, R]) run(a *app, m locales.Messages, target gitOperationTarget, what string, p P, completed func(R), hooks gitExecHooks[P, R]) *targetGitOp[P, R] {
	retained := 0
	if spec.retained != nil {
		retained = spec.retained(p)
	}
	if !spec.reserve(a, retained) {
		if !hooks.quiet {
			if spec.capacityErr != nil {
				a.err = spec.capacityErr(m)
			} else {
				a.err = errtext.Text(errors.New("too many desktop operations are running; retry after they finish"))
			}
		}
		return nil
	}
	r := target.request
	op, err := spec.prepare(r.client, p)
	if err != nil {
		if !hooks.quiet {
			a.err = errtext.Text(err)
		}
		return nil
	}
	stored := p
	if spec.storeParams != nil {
		stored = spec.storeParams(p)
	}
	s := &targetGitOp[P, R]{
		target:        target,
		ref:           op.Ref(),
		params:        stored,
		completed:     completed,
		project:       target.project,
		workspace:     target.workspace,
		request:       r,
		at:            time.Now(),
		what:          what,
		retainedBytes: retained,
	}
	if hooks.initOp != nil {
		hooks.initOp(s)
	}
	list := spec.slice(a)
	*list = append(*list, s)
	if spec.busySlot != nil {
		for _, v := range a.files {
			for _, g := range v.repos.list {
				if s.matchesRepository(g) {
					spec.hold(a, s, g)
				}
			}
		}
	}
	go func() {
		// 生命周期不绑定当前视图；网络请求结束也不调用操作取消。
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if !r.current() {
			a.update(func() {
				s.done = true
				// 先释放占用槽，再运行 onStale（如推送预览重载、后续排队动作），与重构前顺序一致。
				spec.release(a, s)
				if hooks.onStale != nil {
					hooks.onStale(s)
				}
			})
			return
		}
		out, err := op.Execute(ctx)
		a.update(func() {
			stale := s.done || !slices.Contains(*list, s)
			if hooks.onReply != nil {
				hooks.onReply(s, stale)
			}
			if stale {
				return
			}
			if err != nil {
				if hooks.onExecErr != nil && hooks.onExecErr(s, err) {
					return
				}
				var re *rpc.Error
				s.unknown = !errors.As(err, &re) || re.Code == rpc.CodeOutcomeUnknown
				s.done, s.err = !s.unknown, errtext.Text(err)
				if spec.reportExecErr && r.current() {
					a.err = s.err
				}
				if s.done {
					spec.reject(a, s)
					spec.release(a, s)
					if hooks.onDoneErr != nil {
						hooks.onDoneErr(s)
					}
				}
				return
			}
			spec.finish(a, s, out, r, m)
		})
	}()
	return s
}

func (spec *gitWriteSpec[P, R]) reject(a *app, s *targetGitOp[P, R]) {
	if spec.onRejected != nil {
		spec.onRejected(a, s)
	}
	s.completed = nil
	s.retainedBytes = 0
}

func (spec *gitWriteSpec[P, R]) finish(a *app, s *targetGitOp[P, R], out R, r appRequest, m locales.Messages) {
	// 回收后的旧回调不再持有结果，也不能把记录重新放回 Console。
	if s.done || !slices.Contains(*spec.slice(a), s) {
		return
	}
	s.result, s.done, s.unknown = &out, true, false
	defer spec.release(a, s)
	defer func() {
		s.completed = nil
		s.retainedBytes = 0
	}()
	meta := gitOpResultMeta(out)
	s.err = ""
	if meta.err != nil {
		s.err = errtext.Text(meta.err)
	}
	if spec.onResultErr != nil {
		s.err = spec.onResultErr(m, s, out)
	}
	if s.acknowledged {
		return
	}
	fp := gitOpFetchParams(s.params)
	v := a.files[fp.WorkspaceID]
	if v == nil {
		return
	}
	var g *gitState
	if spec.findFinishRepo != nil {
		g = spec.findFinishRepo(a, s, v)
	} else {
		for _, candidate := range v.repos.list {
			if candidate.identity == fp.Expected {
				g = candidate
				break
			}
		}
		if g == nil || spec.findFor(a, g) != s {
			g = nil
		}
	}
	if g == nil {
		return
	}
	if spec.onPreFinish != nil {
		spec.onPreFinish(a, s, out, v, g)
	}
	if spec.finishUsesPathsCtrl {
		if !a.pathsControls() || !s.request.current() {
			return
		}
	} else if !r.current() {
		return
	}
	if spec.onFinish != nil {
		spec.onFinish(a, s, out, r, m, v, g)
	}
}

func (spec *gitWriteSpec[P, R]) query(a *app, m locales.Messages, s *targetGitOp[P, R]) {
	r := a.request()
	list := spec.slice(a)
	if !r.current() || r.client == nil || r.client.Desktop == nil || s.done || s.checking || s.canceling || !slices.Contains(*list, s) {
		return
	}
	s.checkSeq++
	seq := s.checkSeq
	s.checking = true
	s.queryAt = time.Now()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		op, res, err := spec.status(ctx, r.client, s.ref, s.params)
		a.update(func() {
			if s.checkSeq != seq {
				return
			}
			s.checking = false
			if s.done || !slices.Contains(*list, s) {
				return
			}
			if err != nil {
				s.err = errtext.Text(err)
				return
			}
			if res != nil {
				spec.finish(a, s, *res, r, m)
				return
			}
			s.err = ""
			s.unknown = op.State == "unknown"
			if op.State == "done" && op.Error != nil {
				s.done, s.err = true, errtext.Text(op.Error)
				spec.reject(a, s)
				spec.release(a, s)
				if spec.onQueryDoneErr != nil {
					spec.onQueryDoneErr(a, s)
				}
			}
		})
	}()
}

func (spec *gitWriteSpec[P, R]) cancel(a *app, m locales.Messages, s *targetGitOp[P, R]) {
	r := a.request()
	allowed := r.mayWrite()
	if spec.silentCancel {
		allowed = a.pathsControls()
	}
	list := spec.slice(a)
	if !allowed || r.client == nil || r.client.Desktop == nil || !s.pending() || s.checking || s.canceling || !slices.Contains(*list, s) {
		return
	}
	s.canceling = true
	runTargetCall(a,
		func(ctx context.Context) (rpc.DesktopOperation, error) {
			return r.client.CancelDesktopOperation(ctx, s.ref)
		},
		func(out rpc.DesktopOperation, err error) {
			s.canceling = false
			if s.done || !slices.Contains(*list, s) {
				return
			}
			if err != nil {
				s.err = errtext.Text(err)
				return
			}
			s.unknown, s.cancelRequested = out.State == "unknown", out.State != "unknown"
			// cancel 的确认不等于执行完成；done 也经 typed status 核对目标和日志。
			if out.State == "done" && r.current() {
				spec.query(a, m, s)
			}
		},
	)
}

func (spec *gitWriteSpec[P, R]) defaultStatusText(m locales.Messages, s *targetGitOp[P, R]) string {
	switch {
	case s.result != nil:
		if gitOpResultMeta(*s.result).status == rpc.GitFetchSucceeded {
			return m.CommonDone()
		}
		return m.CommonFailed()
	case s.done:
		return m.CommonFailed()
	case s.unknown:
		return errtext.Text(errors.New("desktop operation result is no longer available; inspect the current state before trying again"))
	case s.cancelRequested:
		return m.FetchCancelRequested()
	default:
		return s.what
	}
}

func (spec *gitWriteSpec[P, R]) operationState(a *app, s *targetGitOp[P, R]) {
	m := L()
	text := ""
	if spec.statusText != nil {
		text = spec.statusText(m, s)
	}
	if text == "" {
		text = spec.defaultStatusText(m, s)
	}
	ui.Text(text).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
	if s.result != nil {
		meta := gitOpResultMeta(*s.result)
		if meta.started && meta.status != rpc.GitFetchSucceeded {
			partial := m.FetchPartial()
			if spec.partialText != nil {
				partial = spec.partialText(m)
			}
			ui.Text(partial).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		}
	}
	if s.err != "" {
		ui.Text(s.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
	}
	if !s.done {
		cancelText := m.CommonCancel()
		if spec.cancelLabel != nil {
			cancelText = spec.cancelLabel(m)
		}
		ui.Row().Style(style.Gap(4)).Children(func() {
			ui.Button(m.FetchQuery()).Disabled(!a.targetGitReady() || s.checking || s.canceling).OnClick(func() {
				spec.query(a, m, s)
				a.markDirty()
			})
			r := a.request()
			ui.Button(cancelText).Disabled(!a.targetGitReady() || r.host != nil && !r.snapshot.Controlled || s.checking || s.canceling || !s.pending()).OnClick(func() {
				spec.cancel(a, m, s)
				a.markDirty()
			})
		})
	}
}

func (spec *gitWriteSpec[P, R]) console(a *app, project string) []gitOpRecord {
	var ops []gitOpRecord
	cleared := a.state.GitConsoleClearedAt[project]
	for _, s := range *spec.slice(a) {
		if s.project != project || !s.pending() && s.at.Before(cleared) {
			continue
		}
		var runs []gitx.Run
		if s.result != nil {
			runs = gitOpResultMeta(*s.result).logs
		}
		name := s.what
		if name == "" {
			name = spec.defaultWhat
		}
		rec := gitOpRecord{name: name, runs: runs, repeat: 1, since: s.at}
		spec.recordSlot(&rec, s)
		ops = append(ops, rec)
	}
	return ops
}

func (spec *gitWriteSpec[P, R]) consoleRow(a *app, s *targetGitOp[P, R], day string, stateFn func()) {
	m := L()
	title := s.what
	if title == "" {
		title = spec.defaultWhat
	}
	fp := gitOpFetchParams(s.params)
	ui.Column().Key(s.key()).Style(style.NoShrink(true)).Children(func() {
		if day != "" {
			ui.Text(day).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.Padding(12, 16, 4, 16))
		}
		ui.Column().Style(style.Margin(2, 6), style.Padding(6, 8), style.Gap(4)).Children(func() {
			ui.Row().Style(style.Gap(8)).Children(func() {
				ui.Text(title).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)))
				ui.Text(s.workspace).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				ui.Spacer()
				ui.Text(m.AppTimeSeconds(s.at.Local())).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
			})
			ui.Text(fp.Expected.Root).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
			if stateFn != nil {
				stateFn()
			} else {
				spec.operationState(a, s)
			}
			if s.result != nil {
				meta := gitOpResultMeta(*s.result)
				if meta.logsTruncated {
					ui.Text(m.FetchLogsTruncated()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				}
				for _, run := range meta.logs {
					gitRunRow(run)
				}
			}
		})
	})
}

// runGitReadWith 以换代守卫运行远端 Git 读取，并由 mark 控制刷新范围（传空回调可按需差分刷脏）。
func runGitReadWith[T any](a *app, read *gitRead, r appRequest, mark func(), fetch func(context.Context) (T, error), apply func(T, error)) {
	ctx, seq := read.start(r)
	cancel := read.cancel
	go func() {
		defer cancel()
		out, err := fetch(ctx)
		if mark == nil {
			a.update(func() {
				if read.seq != seq {
					return
				}
				apply(out, err)
			})
			return
		}
		a.updateScoped(mark, func() {
			if read.seq != seq {
				return
			}
			apply(out, err)
		})
	}()
}

// runGitRead 以换代守卫运行远端 Git 读取；旧回复不会覆盖新状态。
func runGitRead[T any](a *app, read *gitRead, r appRequest, fetch func(context.Context) (T, error), apply func(T, error)) {
	runGitReadWith(a, read, r, nil, fetch, apply)
}

// runTargetCall 以 30 秒超时在后台发起一次远端查询并回到 UI 线程应用。
func runTargetCall[T any](a *app, fetch func(context.Context) (T, error), apply func(T, error)) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := fetch(ctx)
		a.update(func() { apply(out, err) })
	}()
}

// runRepoRead 运行带仓库身份校验的远端读取，统一处理换代、过期、报错和身份变更。
func runRepoRead[T any](a *app, read *gitRead, r appRequest, g *gitState, identity gitx.RepositoryIdentity, fetch func(context.Context) (T, error), onDone func(), stillCurrent func() bool, onErr func(error), resultID func(T) gitx.RepositoryIdentity, onOK func(T)) {
	runRepoReadWith(a, read, r, nil, g, identity, fetch, onDone, stillCurrent, onErr, resultID, onOK)
}

// runRepoReadWith 与 runRepoRead 相同，允许调用方自定义刷脏策略（如周期状态轮询仅在变更时刷脏）。
func runRepoReadWith[T any](a *app, read *gitRead, r appRequest, mark func(), g *gitState, identity gitx.RepositoryIdentity, fetch func(context.Context) (T, error), onDone func(), stillCurrent func() bool, onErr func(error), resultID func(T) gitx.RepositoryIdentity, onOK func(T)) {
	runGitReadWith(a, read, r, mark, fetch, func(out T, err error) {
		if onDone != nil {
			onDone()
		}
		if !stillCurrent() || g.identity != identity {
			return
		}
		if err != nil {
			if onErr != nil {
				onErr(err)
			}
			return
		}
		if resultID != nil && !a.targetGitIdentity(g, resultID(out)) {
			if mark != nil {
				a.markDirty()
			}
			return
		}
		onOK(out)
	})
}

// loadTargetCommitView 统一加载日志/比较/追溯/推送预览中的提交文件列表。
func (a *app) loadTargetCommitView(g *gitState, root string, holder **commitView, ci gitx.CommitInfo, onSwitch func(), stillCurrent func(appRequest) bool, nonNilFiles bool) {
	if g == nil {
		return
	}
	cv := *holder
	if cv != nil {
		cv.read.stop()
	}
	if cv == nil || cv.info.Hash != ci.Hash || len(cv.commits) > 1 {
		if onSwitch != nil {
			onSwitch()
		}
		cv = &commitView{root: root, info: ci}
		*holder = cv
	}
	r, identity := a.request(), g.identity
	cv.loading = true
	runRepoRead(a, &cv.read, r, g, identity,
		func(ctx context.Context) (rpc.GitCommitFilesResult, error) {
			return r.client.GitCommitFiles(ctx, rpc.GitCommitFilesParams{Path: g.repo, Expected: identity, Hash: ci.Hash})
		},
		func() { cv.loading = false },
		func() bool { return stillCurrent(r) && *holder == cv },
		func(err error) { cv.err = errtext.Text(err); a.err = cv.err },
		func(out rpc.GitCommitFilesResult) gitx.RepositoryIdentity { return out.Identity },
		func(out rpc.GitCommitFilesResult) {
			cv.info, cv.files, cv.diffBase, cv.err = out.Commit, out.Files, &out.DiffBase, ""
			if nonNilFiles && cv.files == nil {
				cv.files = []gitx.FileChange{}
			}
		},
	)
}

// loadTargetCommitsView 统一加载日志/比较/推送预览中的多提交聚合文件列表（commits 按从早到晚排列）。
func (a *app) loadTargetCommitsView(g *gitState, root string, holder **commitView, commits []gitx.CommitInfo, focus gitx.CommitInfo, onSwitch func(), stillCurrent func(appRequest) bool) {
	if g == nil || len(commits) == 0 {
		return
	}
	if len(commits) == 1 {
		a.loadTargetCommitView(g, root, holder, commits[0], onSwitch, stillCurrent, true)
		return
	}
	if *holder != nil {
		(*holder).read.stop()
	}
	if onSwitch != nil {
		onSwitch()
	}
	ordered := slices.Clone(commits)
	if focus.Hash == "" {
		focus = ordered[len(ordered)-1]
	}
	cv := &commitView{root: root, info: focus, commits: ordered, loading: true}
	*holder = cv
	r, identity := a.request(), g.identity
	type multiOut struct {
		identity gitx.RepositoryIdentity
		commits  []gitx.CommitInfo
		files    [][]gitx.FileChange
		bases    []string
	}
	runRepoRead(a, &cv.read, r, g, identity,
		func(ctx context.Context) (multiOut, error) {
			res := multiOut{
				commits: make([]gitx.CommitInfo, len(ordered)),
				files:   make([][]gitx.FileChange, len(ordered)),
				bases:   make([]string, len(ordered)),
			}
			for i, c := range ordered {
				out, err := r.client.GitCommitFiles(ctx, rpc.GitCommitFilesParams{Path: g.repo, Expected: identity, Hash: c.Hash})
				if err != nil {
					return multiOut{}, err
				}
				if res.identity == (gitx.RepositoryIdentity{}) {
					res.identity = out.Identity
				} else if out.Identity != res.identity {
					return multiOut{}, rpc.Errorf(rpc.CodeConflict, "repository identity changed")
				}
				res.commits[i] = out.Commit
				res.files[i] = out.Files
				res.bases[i] = out.DiffBase
			}
			return res, nil
		},
		func() { cv.loading = false },
		func() bool { return stillCurrent(r) && *holder == cv },
		func(err error) { cv.err = errtext.Text(err); a.err = cv.err },
		func(out multiOut) gitx.RepositoryIdentity { return out.identity },
		func(out multiOut) {
			contiguous := commitsContiguous(out.commits)
			files, specs := mergeMultiCommitFiles(root, out.commits, out.files, out.bases, contiguous)
			cv.commits = out.commits
			cv.files = files
			cv.multiSpecs = specs
			cv.err = ""
		},
	)
}

func readGitPathVersions(ctx context.Context, r appRequest, root string, includeOrig bool, groups ...[]rpc.GitPath) error {
	for _, group := range groups {
		for i := range group {
			item := &group[i]
			version, err := r.saveVersion(ctx, filepath.Join(root, filepath.FromSlash(item.Entry.Path)))
			if err != nil {
				return err
			}
			item.Version = &version
			if includeOrig && item.Entry.Orig != "" {
				origVersion, err := r.saveVersion(ctx, filepath.Join(root, filepath.FromSlash(item.Entry.Orig)))
				if err != nil {
					return err
				}
				item.OrigVersion = &origVersion
			}
		}
	}
	return nil
}
