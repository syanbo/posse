package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/locales"
)

// Git 操作记录：照 WebStorm Git 工具窗口的 Console，列出日志浮层所在项目里界面执行过的 Git 操作（提交、推送、储藏……），
// 每个操作下面是它调用的 git 命令、输出和报错。界面的记录来自 gitx.Trace，命令完成后追加到
// $POSSE_HOME/git-console.jsonl，窗口打开时读回；Posse 终端里改动仓库的 git 命令由常驻进程经 trace2 收集
// （internal/daemon/gittrace.go），轮询时按序号取新的，按时间排进同一个列表，只有命令和退出码、没有输出。
// 所有项目的命令存在一起，显示时按命令所在目录归到项目（runWorkspace），每个项目各留 gitConsoleMax 条。

// gitConsoleMax 是每个项目最多留多少条命令，超过丢掉这个项目最早的：一个项目命令多不挤掉别的项目的。
const gitConsoleMax = 500

// traceGit 读回上次留下的记录，再让 gitx 把命令报给界面线程。
func (a *app) traceGit() {
	a.loadGitRuns()
	gitx.Trace = func(r gitx.Run) { a.update(func() { a.addGitRun(r) }) }
}

func gitConsolePath(home string) string { return filepath.Join(home, "git-console.jsonl") }

// loadGitRuns 读回界面上次的记录，gitx 的编号接在后面。这时还不知道各命令属于哪个项目，
// 拿到工作区列表后才按项目限条数（trimGitRuns）。
func (a *app) loadGitRuns() {
	if a.home == "" {
		return
	}
	b, err := os.ReadFile(gitConsolePath(a.home))
	if err != nil {
		return
	}
	var runs []gitx.Run
	var maxID, maxOp int64
	n := 0
	for _, line := range bytes.Split(b, []byte("\n")) {
		var r gitx.Run
		if json.Unmarshal(line, &r) != nil || r.ID <= 0 {
			continue
		}
		n++
		maxID, maxOp = max(maxID, r.ID), max(maxOp, r.OpID)
		if r.Start.Before(a.state.GitConsoleCleared) {
			continue
		}
		runs = append(runs, r)
	}
	gitx.Seed(maxID, maxOp)
	a.gitRuns, a.consoleLines = runs, n
}

// trimGitRuns 每个项目只留最近 gitConsoleMax 条，对不上工作区的按目录算。文件攒到留着的两倍
// （至少 2 倍上限）时按留着的重写。
func (a *app) trimGitRuns() {
	count := map[string]int{}
	keep := make([]bool, len(a.gitRuns))
	n := 0
	for i := len(a.gitRuns) - 1; i >= 0; i-- {
		key := "dir:" + a.gitRuns[i].Dir
		if w := a.runWorkspace(a.gitRuns[i].Dir); w != nil {
			key = w.ProjectID
		}
		if count[key]++; count[key] <= gitConsoleMax {
			keep[i] = true
			n++
		}
	}
	if n < len(a.gitRuns) {
		out := make([]gitx.Run, 0, n)
		for i, r := range a.gitRuns {
			if keep[i] {
				out = append(out, r)
			}
		}
		a.gitRuns = out
	}
	// 文件里只有界面自己的、做完的命令；终端的由常驻进程存
	saved := 0
	for _, r := range a.gitRuns {
		if r.ID > 0 && r.Done {
			saved++
		}
	}
	if a.consoleLines < 2*max(saved, gitConsoleMax) {
		return
	}
	var buf bytes.Buffer
	for _, r := range a.gitRuns {
		if r.ID > 0 && r.Done {
			line, _ := json.Marshal(r)
			buf.Write(append(line, '\n'))
		}
	}
	a.consoleLines = saved
	a.writeConsole(consoleWrite{data: buf.Bytes(), rewrite: true})
}

// consoleWrite 是交给写 git-console.jsonl 的协程的一件事：追加一行，或者整个重写。
type consoleWrite struct {
	data    []byte
	rewrite bool
}

// saveGitRun 把完成的命令追加到文件。
func (a *app) saveGitRun(line []byte) {
	a.consoleLines++
	a.writeConsole(consoleWrite{data: append(line, '\n')})
}

// writeConsole 交给写文件的协程，追加和重写按顺序做。写不过来就丢，记录不能卡住界面。
func (a *app) writeConsole(w consoleWrite) {
	if a.home == "" {
		return
	}
	a.consoleOnce.Do(func() {
		a.consoleQ = make(chan consoleWrite, 256)
		go func(path string, q <-chan consoleWrite) {
			for w := range q {
				if w.rewrite {
					os.WriteFile(path, w.data, 0o600)
					continue
				}
				f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
				if err != nil {
					continue
				}
				f.Write(w.data)
				f.Close()
			}
		}(gitConsolePath(a.home), a.consoleQ)
	})
	select {
	case a.consoleQ <- w:
	default:
	}
}

// termGitRun 是常驻进程记下的一条终端 git 命令（git.trace）。
type termGitRun struct {
	Seq                  int64
	Terminal, Agent, Dir string
	Args                 []string
	Start                time.Time
	TookMs               int64
	Code                 int
	// 手机做的操作：Source 是 mobile，Device 是手机名，Err 是 git 的报错
	Source, Device, Err string
}

// addTermRuns 把终端里的命令按时间排进记录。编号取负的序号，和界面的不撞；
// initial 是窗口打开后第一次取的历史，里面失败的不再标红点。
func (a *app) addTermRuns(recs []termGitRun, initial bool) {
	var nudgeDirs []string
	for _, x := range recs {
		if x.Start.Before(a.state.GitConsoleCleared) {
			continue
		}
		r := gitx.Run{ID: -x.Seq, Op: termRunOp + x.Agent, Dir: x.Dir, Args: x.Args, Start: x.Start,
			Took: time.Duration(x.TookMs) * time.Millisecond, Done: true}
		if x.Source == "mobile" {
			r.Op = phoneRunOp + x.Device
		}
		switch {
		case x.Err != "":
			r.Err = x.Err
		case x.Code == -1:
			r.Err = "did not exit normally"
		case x.Code != 0:
			r.Err = fmt.Sprintf("exit code %d", x.Code)
		}
		if slices.ContainsFunc(a.gitRuns, func(o gitx.Run) bool { return o.ID == r.ID }) {
			continue
		}
		if !initial && r.Dir != "" {
			nudgeDirs = append(nudgeDirs, r.Dir)
		}
		if r.Err != "" && !initial {
			a.flagConsoleErr(r.Dir)
		}
		i := len(a.gitRuns)
		for i > 0 && a.gitRuns[i-1].Start.After(r.Start) {
			i--
		}
		a.gitRuns = slices.Insert(a.gitRuns, i, r)
	}
	a.trimGitRuns()
	a.nudgeReposForDirs(nudgeDirs)
}

// nudgeReposForDirs 在终端或手机跑完 git 命令后，让对应仓库下一帧立刻重读状态，不等后台轮询周期。
func (a *app) nudgeReposForDirs(dirs []string) {
	if len(dirs) == 0 || len(a.files) == 0 {
		return
	}
	under := func(dir, root string) bool {
		return root != "" && (dir == root || strings.HasPrefix(dir, root+string(filepath.Separator)))
	}
	for _, v := range a.files {
		if v == nil || !v.repos.scanned {
			continue
		}
		for _, g := range v.repos.list {
			matched := false
			for _, dir := range dirs {
				if under(dir, g.real) || under(dir, g.repo) || slices.ContainsFunc(g.aliases, func(alias string) bool { return under(dir, alias) }) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			if g.poll.busy {
				g.pollAgain = true
			} else {
				g.poll.at = time.Time{}
			}
		}
	}
}

// flagConsoleErr 记下 dir 里有没看过的失败命令。
func (a *app) flagConsoleErr(dir string) {
	if a.consoleErr == nil {
		a.consoleErr = map[string]bool{}
	}
	a.consoleErr[dir] = true
}

// addGitRun 记下一条命令：同一个 ID 的结束记录换掉开始时那条。失败的命令在记录看不见时给标签标个红点。
func (a *app) addGitRun(r gitx.Run) {
	if r.Err != "" {
		a.flagConsoleErr(r.Dir)
	}
	if r.Done {
		line, _ := json.Marshal(r)
		a.saveGitRun(line)
	}
	// 找整个列表：长推送期间插进来的命令再多，结束记录也换得掉开始那条（trimGitRuns 每次也是全表走一遍）
	for i := len(a.gitRuns) - 1; i >= 0; i-- {
		if a.gitRuns[i].ID == r.ID {
			a.gitRuns[i] = r
			return
		}
	}
	a.gitRuns = append(a.gitRuns, r)
	a.trimGitRuns()
}

// gitOpRecord 是记录里的一个操作和它的命令；不属于任何操作的命令（后台读取失败等）各自算一个。
// 连着的几次相同操作折成一条时，runs 是最后一次的，repeat 是次数，since 是第一次开始的时间。
type gitOpRecord struct {
	name           string
	runs           []gitx.Run
	repeat         int
	since          time.Time
	push           *targetPushOperation
	update         *targetUpdateOperation
	branch         *targetBranchOperation
	paths          *targetPathsOperation
	commit         *targetCommitOperation
	stash          *targetStashOperation
	workspaceMerge *targetWorkspaceMerge
	history        *targetHistoryOperation
	integrate      *targetIntegrateOperation
	target         *targetFetch
}

func (o gitOpRecord) key() any {
	if o.workspaceMerge != nil {
		return o.workspaceMerge.key()
	}
	if o.history != nil {
		return o.history.key()
	}
	if o.integrate != nil {
		return o.integrate.key()
	}
	if o.stash != nil {
		return o.stash.key()
	}
	if o.commit != nil {
		return o.commit.key()
	}
	if o.paths != nil {
		return o.paths.key()
	}
	if o.branch != nil {
		return o.branch.key()
	}
	if o.update != nil {
		return o.update.key()
	}
	if o.push != nil {
		return o.push.key()
	}
	if o.target != nil {
		return o.target.key()
	}
	return o.runs[0].ID
}

func (o gitOpRecord) failed() bool {
	for _, r := range o.runs {
		if r.Err != "" {
			return true
		}
	}
	return false
}

func (o gitOpRecord) canceled() bool {
	return slices.ContainsFunc(o.runs, func(r gitx.Run) bool { return len(r.Args) == 0 && r.Canceled })
}

func (o gitOpRecord) running() bool {
	for _, r := range o.runs {
		if !r.Done {
			return true
		}
	}
	return false
}

func groupGitRuns(runs []gitx.Run) []gitOpRecord {
	var ops []gitOpRecord
	at := map[int64]int{}
	for _, r := range runs {
		if r.OpID != 0 {
			if i, ok := at[r.OpID]; ok {
				ops[i].runs = append(ops[i].runs, r)
				continue
			}
			at[r.OpID] = len(ops)
		}
		name := r.Op
		ops = append(ops, gitOpRecord{name: name, runs: []gitx.Run{r}})
	}
	return ops
}

// foldGitOps 把连着的几次相同操作折成一条（自动 Fetch 隔几分钟就有一次）：同名、同目录、命令一样，
// 而且都成功、没有输出。有输出或失败的照常各占一条，看得到拉到了什么、错在哪。
func foldGitOps(ops []gitOpRecord) []gitOpRecord {
	quiet := func(o gitOpRecord) string {
		if o.running() || o.failed() {
			return ""
		}
		key := o.name + "\x00" + o.runs[0].Dir
		for _, r := range o.runs {
			if strings.TrimSpace(r.Out) != "" || len(r.Args) == 0 {
				return ""
			}
			key += "\x00" + quoteArgs(r.Args)
		}
		return key
	}
	var out []gitOpRecord
	prev := ""
	for _, o := range ops {
		key := quiet(o)
		if key != "" && key == prev {
			last := &out[len(out)-1]
			last.runs, last.repeat = o.runs, last.repeat+1
			continue
		}
		o.repeat, o.since = 1, o.runs[0].Start
		out = append(out, o)
		prev = key
	}
	return out
}

// consoleDay 是操作记录里按天分隔的标题。
func consoleDay(m locales.Messages, t time.Time) string {
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch {
	case !t.Before(today):
		return m.AppToday()
	case !t.Before(today.AddDate(0, 0, -1)):
		return m.AppYesterday()
	case t.Year() == now.Year():
		return m.AppDate(t)
	}
	return m.AppDateYear(t)
}

// runWorkspace 是命令所在的工作区：目录在它下面的里面最深的那个（项目目录里可能套着别的项目）；对不上时是 nil。
// 终端里的命令目录来自 trace2，是解析过符号链接的，所以也和工作区的真实路径、工作区里找到的仓库的真实路径
// （软链过去的仓库在工作区外面）比。按目录记下结果，每帧不用重找；仓库变了清掉重找。
func (a *app) runWorkspace(dir string) *workspace {
	if id, ok := a.runWS[dir]; ok {
		return a.workspace(id)
	}
	under := func(root string) bool {
		return root != "" && (dir == root || strings.HasPrefix(dir, root+string(filepath.Separator)))
	}
	var best *workspace
	depth := 0
	for i := range a.workspaces {
		w := &a.workspaces[i]
		for _, root := range []string{w.Path, a.realPath(w.Path)} {
			if under(root) && len(root) > depth {
				best, depth = w, len(root)
			}
		}
	}
	for i := range a.workspaces {
		w := &a.workspaces[i]
		v := a.files[w.ID]
		if v == nil {
			continue
		}
		for _, g := range v.repos.list {
			if under(g.real) && len(g.real) > depth {
				best, depth = w, len(g.real)
			}
		}
	}
	if a.runWS == nil {
		a.runWS = map[string]string{}
	}
	a.runWS[dir] = ""
	if best != nil {
		a.runWS[dir] = best.ID
	}
	return best
}

// realPath 是 path 解析过符号链接的样子，解析不了就是它自己。
func (a *app) realPath(path string) string {
	if p, ok := a.realPaths[path]; ok {
		return p
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	if a.realPaths == nil {
		a.realPaths = map[string]string{}
	}
	a.realPaths[path] = real
	return real
}

// projectRuns 是项目里的命令：目录归到这个项目、晚于这个项目上次清空的。
func (a *app) projectRuns(projectID string) []gitx.Run {
	cleared := a.state.GitConsoleClearedAt[projectID]
	var out []gitx.Run
	for _, r := range a.gitRuns {
		if w := a.runWorkspace(r.Dir); w != nil && w.ProjectID == projectID && !r.Start.Before(cleared) {
			out = append(out, r)
		}
	}
	return out
}

// projectConsoleErr 报告项目里有没有没看过的失败命令；clear 时顺带标成看过。
func (a *app) projectConsoleErr(projectID string, clear bool) bool {
	found := false
	for _, s := range a.targetFetches {
		if s.project == projectID && !s.seen && (s.unknown || s.done && (s.result == nil || s.result.Status != "succeeded")) {
			found = true
			if clear {
				s.seen = true
			}
		}
	}
	for dir := range a.consoleErr {
		if w := a.runWorkspace(dir); w != nil && w.ProjectID == projectID {
			found = true
			if clear {
				delete(a.consoleErr, dir)
			}
		}
	}
	return found
}

// runWhere 是项目里的哪个工作区：主工作区不写。
func (a *app) runWhere(dir string) string {
	if w := a.runWorkspace(dir); w != nil && w.Kind != "main" {
		return w.Name
	}
	return ""
}

// consoleTab 是日志浮层顶上的"操作记录"标签；有没看过的失败命令时带个红点。
func (a *app) consoleTab(w *workspace, v *filesView) {
	label := L().GitConsoleTitle()
	row := ui.Row().Key("console-tab").Style(style.Height(sz(26)), style.Padding(0, 12), style.Gap(6), style.Radius(rRow), style.Align(style.Center), style.NoShrink(true)).
		Label(label).Role(ui.RoleButton)
	selectedBg(row, v.console)
	row.Children(func() {
		ui.Icon(iconOpLog).Style(style.FontSize(fsBody), style.TextColor(style.Palette.Accent), style.NoShrink(true))
		tabText(ui.Text(label).Style(style.FontSize(fsSmall), style.NoShrink(true)), v.console)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if !v.console && a.projectConsoleErr(w.ProjectID, false) {
			ui.Box().Style(style.Width(6), style.Height(6), style.Radius(full(6)), style.Background(style.Palette.Danger), style.NoShrink(true)).Label(L().GitConsoleFailedCommands()).Tooltip(L().GitConsoleFailedCommands())
		}
	})
	// TODO(mygo 1.0): this handler changes v.console, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	row.OnClick(func() {
		v.console = true
	})
}

// gitConsole 是工作区所在项目的操作记录：最新的在最下面，有新命令时滚到底。
func (a *app) gitConsole(w *workspace, v *filesView) {
	c := ui.Current()
	t, m := c.Theme(), L()
	a.projectConsoleErr(w.ProjectID, true)
	runs := a.projectRuns(w.ProjectID)
	ops := foldGitOps(groupGitRuns(runs))
	targetOps := append(a.fetchConsole(w.ProjectID), a.pushConsole(w.ProjectID)...)
	updateOps := a.updateConsole(w.ProjectID)
	targetOps = append(targetOps, updateOps...)
	branchOps := append(a.branchConsole(w.ProjectID), a.pathsConsole(w.ProjectID)...)
	targetOps = append(targetOps, branchOps...)
	targetOps = append(targetOps, a.commitConsole(w.ProjectID)...)
	stashOps := append(a.stashConsole(w.ProjectID), a.integrateConsole(w.ProjectID)...)
	targetOps = append(targetOps, stashOps...)
	historyOps := append(a.historyConsole(w.ProjectID), a.workspaceMergeConsole(w.ProjectID)...)
	targetOps = append(targetOps, historyOps...)
	ops = append(ops, targetOps...)
	slices.SortStableFunc(ops, func(a, b gitOpRecord) int { return a.since.Compare(b.since) })
	ui.Row().Style(style.Height(sz(30)), style.NoShrink(true), style.Padding(0, 8, 0, 16), style.Gap(4), style.Align(style.Center)).Children(func() {
		ui.Text(m.GitConsoleWorkspaces(a.workspaceProjectTitle(m, *w))).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
		ui.Icon(iconInfo).Style(style.FontSize(smallIcon()), style.TextColor(style.Palette.TextMuted), style.NoShrink(true)).
			Tooltip(L().GitConsoleInfo())
		ui.Spacer()
		// 只清这个项目的：记下时间，文件里的记录留给别的项目
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if len(ops) > 0 && pressable(iconButtonSized(iconTrash, L().GitConsoleClear(), compactBox(), smallIcon())).Clicked() {
			runs, ops = nil, nil
			if a.state.GitConsoleClearedAt == nil {
				a.state.GitConsoleClearedAt = map[string]time.Time{}
			}
			a.state.GitConsoleClearedAt[w.ProjectID] = time.Now()
			a.saveState()
		}
	})
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if len(updateOps) == 0 && len(branchOps) == 0 && len(stashOps) == 0 && len(historyOps) == 0 && (a.typedFetch() || len(targetOps) > 0) {
		ui.Text(L().FetchConsoleScope()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 16))
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if len(ops) == 0 {
		ui.Text(L().GitConsoleEmpty()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 16))
		return
	}
	v.consoleList.Key = func(i int) any { return ops[i].key() }
	// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
	ui.List(&v.consoleList, len(ops), func(i int) {
		day := consoleDay(L(), ops[i].since)
		if i > 0 && consoleDay(L(), ops[i-1].since) == day {
			day = ""
		}
		a.gitOpRow(ops[i], day)
	}).Style(style.Grow(1), style.Padding(0, 0, 8, 0))
	last := ops[len(ops)-1]
	key, done := last.key(), last.target != nil && last.target.done
	if last.workspaceMerge != nil {
		done = last.workspaceMerge.done
	} else if last.history != nil {
		done = last.history.done
	} else if last.integrate != nil {
		done = last.integrate.done
	} else if last.stash != nil {
		done = last.stash.done
	} else if last.commit != nil {
		done = last.commit.done
	} else if last.paths != nil {
		done = last.paths.done
	} else if last.branch != nil {
		done = last.branch.done
	} else if last.update != nil {
		done = last.update.done
	} else if last.push != nil {
		done = last.push.done
	} else if last.target == nil {
		run := last.runs[len(last.runs)-1]
		key, done = run.ID, run.Done
	}
	if key != v.consoleLast || done != v.consoleDone {
		v.consoleLast, v.consoleDone = key, done
		v.consoleList.ScrollIntoView(len(ops) - 1)
	}
}

// gitOpRow 是一个操作：左边是结果图标，然后是操作名、工作区，右边是时间；下面和操作名对齐列出它的 git 命令。
// day 非空时先画一行日期，隔开不同的天。
func (a *app) gitOpRow(op gitOpRecord, day string) {
	c := ui.Current()
	if op.workspaceMerge != nil {
		a.workspaceMergeConsoleRow(op.workspaceMerge, day)
		return
	}
	if op.history != nil {
		a.historyConsoleRow(op.history, day)
		return
	}
	if op.integrate != nil {
		a.integrateConsoleRow(op.integrate, day)
		return
	}
	if op.stash != nil {
		a.stashConsoleRow(op.stash, day)
		return
	}
	if op.commit != nil {
		a.commitConsoleRow(op.commit, day)
		return
	}
	if op.paths != nil {
		a.pathsConsoleRow(op.paths, day)
		return
	}
	if op.branch != nil {
		a.branchConsoleRow(op.branch, day)
		return
	}
	if op.update != nil {
		a.updateConsoleRow(op.update, day)
		return
	}
	if op.push != nil {
		a.pushConsoleRow(op.push, day)
		return
	}
	if op.target != nil {
		a.fetchConsoleRow(op.target, day)
		return
	}
	t := c.Theme()
	p := colors(t)
	first, last := op.runs[0], op.runs[len(op.runs)-1]
	ui.Column().Key(op.key()).Style(style.NoShrink(true)).Children(func() {
		if day != "" {
			ui.Text(day).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.Padding(12, 16, 4, 16))
		}
		row := ui.Column().Style(style.Margin(2, 6, 0, 6), style.Padding(6, 8, 8, 8), style.Gap(4), style.Radius(rRow))
		failed := op.failed()
		selectedBg(row, false)
		row.Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				icon, tone, label := iconCheck, p.sage, L().GitConsoleSuccess()
				switch {
				case op.running():
					icon, tone, label = iconRefresh, style.Palette.TextMuted, L().CommonInProgress()
				case op.canceled():
					icon, tone, label = iconMinus, style.Palette.TextMuted, L().GitConsoleCanceled()
				case failed:
					icon, tone, label = iconClose, style.Palette.Danger, L().CommonFailed()
				}
				// TODO(mygo 1.0): .Width(consoleIconW()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Width(consoleIconW()), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					// TODO(mygo 1.0): .TextColor(tone) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Icon(icon).Style(style.FontSize(smallIcon()), style.TextColor(tone)).Label(label).Tooltip(label)
				})
				ui.Text(consoleOpName(L(), op.name)).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
				if op.repeat > 1 {
					// TODO(mygo 1.0): .Background(p.wash) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Textf("×%d", op.repeat).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.Padding(0, 6), style.Radius(rSmall), style.Background(p.wash), style.NoShrink(true)).
						Tooltip(L().GitConsoleRepeat(L().AppTimeSeconds(op.since.Local()), L().AppTimeSeconds(first.Start.Local()), op.repeat))
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if where := a.runWhere(first.Dir); where != "" {
					ui.Text(where).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
				}
				ui.Spacer()
				switch {
				case op.running():
					ui.Text(L().GitConsoleRunning()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
				case op.canceled():
					ui.Text(L().GitConsoleCanceled()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
				case failed:
					ui.Text(L().CommonFailed()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger), style.NoShrink(true))
				}
				// 耗时写在各条命令后面，和这里的时间上下对齐；整个操作的耗时悬停看
				ui.Text(L().AppTimeSeconds(first.Start.Local())).Style(style.FontSize(fsSmall), style.Font(monoFont), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true)).
					Tooltip(L().GitConsoleDuration(took(last.Start.Add(last.Took).Sub(first.Start))))
			})
			// TODO(mygo 1.0): .Padding(consoleIconW() + 8) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Style(style.Gap(4), style.Padding(0, 0, 0, consoleIconW()+8)).Children(func() {
				for _, r := range op.runs {
					if len(r.Args) > 0 {
						gitRunRow(r)
						continue
					}
					// 操作的结果：和某条命令的报错一样时不再写一遍
					if !slices.ContainsFunc(op.runs, func(o gitx.Run) bool { return len(o.Args) > 0 && o.Err != "" && strings.Contains(r.Err, o.Err) }) {
						ui.Text(errtext.Message(r.Err)).Style(style.FontSize(fsSmall), style.LineHeight(1.4), style.TextColor(style.Palette.Danger)).Selectable()
					}
				}
			})
		})
	})
}

// termRunOp 是终端里的 git 命令的操作名前缀，后面接 agent 的代号（用户自己敲的为空），显示时才换成文字。
const termRunOp = "\x00terminal:"

// phoneRunOp 是手机做的 git 操作的操作名前缀，后面接手机名。
const phoneRunOp = "\x00phone:"

func consoleOpName(m locales.Messages, name string) string {
	if name == "" {
		return m.GitConsoleBackground()
	}
	if agent, ok := strings.CutPrefix(name, termRunOp); ok {
		if agent == "" {
			return m.GitConsoleTerminal()
		}
		return m.GitConsoleAgentTerminal(agentTitle(agent))
	}
	if device, ok := strings.CutPrefix(name, phoneRunOp); ok {
		return m.GitConsolePhone(device)
	}
	return name
}

// consoleIconW 是操作记录里结果图标占的宽度，命令和操作名对齐要用它。
func consoleIconW() float32 { return miniBox() }

// gitRunRow 是一条 git 命令和它的输出，失败时是红的；输出前面一道竖线，和命令分开。右键复制命令或输出。
func gitRunRow(r gitx.Run) {
	c := ui.Current()
	t := c.Theme()
	p := colors(t)
	cmd := "git " + quoteArgs(r.Args)
	// 可选的是整列：文字自己可选时右键弹的是它的编辑菜单，盖掉下面的"复制命令"
	col := ui.Column().Key(r.ID).Style(style.Gap(4), style.NoShrink(true)).Selectable()
	col.Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			line := ui.Text(cmd).Style(style.FontSize(fsSmall), style.Font(monoFont), style.Shrink(1))
			if r.Err != "" {
				// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
				line.TextColor(style.Palette.Danger)
			}
			ui.Spacer()
			if r.Done && r.Took >= 100*time.Millisecond {
				ui.Text(took(r.Took)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			}
		})
		out := r.Out
		if head, n, tail, ok := gitx.Clipped(out); ok {
			out = head + "\n" + L().GitConsoleOmitted(n) + "\n" + tail
		}
		if r.Err != "" && !strings.Contains(out, r.Err) {
			out = strings.TrimLeft(out+"\n"+errtext.Message(r.Err), "\n")
		}
		if out = strings.TrimRight(out, "\n"); out != "" {
			tone, bar := style.Palette.TextMuted, p.line
			if r.Err != "" {
				tone, bar = style.Palette.Danger, style.Palette.Danger
			}
			ui.Row().Style(style.Gap(8), style.Align(style.Stretch)).Children(func() {
				// TODO(mygo 1.0): .Background(bar) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Width(2), style.NoShrink(true), style.Radius(full(2)), style.Background(bar))
				ui.Text(out).Style(style.FontSize(fsSmall), style.Font(monoFont), style.LineHeight(1.4), style.TextColor(tone), style.Grow(1), style.Shrink(1))
			})
		}
	})
	contextMenu(col, func(m *popMenu) {
		if m.Item(L().GitConsoleCopyCommand()).Icon(iconCopy).Chosen() {
			c.WriteClipboard(cmd)
		}
		if out := strings.TrimSpace(r.Out + "\n" + r.Err); out != "" && m.Item(L().GitConsoleCopyOutput()).Chosen() {
			c.WriteClipboard(out)
		}
	})
}

func took(d time.Duration) string { return fmt.Sprintf("%.1fs", d.Seconds()) }

// quoteArgs 把参数拼成能在 shell 里照抄的命令行。
func quoteArgs(args []string) string {
	q := make([]string, len(args))
	for i, s := range args {
		q[i] = shellQuote(s)
	}
	return strings.Join(q, " ")
}

// pollGitTraceRequest 在轮询里调用：常驻进程的序号变了就取新的终端 git 命令。序号变小说明记录文件没了，从头取。
func (a *app) pollGitTraceRequest(ctx context.Context, seq int64, q appRequest) {
	if !q.current() {
		return
	}
	if seq == a.traceSeq {
		a.traceLoaded = true
		return
	}
	after := a.traceSeq
	if seq < after {
		after = 0
	}
	var res struct {
		Records []termGitRun
		Seq     int64
	}
	if q.invoke(ctx, "git.trace", map[string]any{"after": after}, &res) != nil || !q.current() {
		return
	}
	// 取到了才算读过：第一次失败后取回的旧记录不当成新命令
	initial := !a.traceLoaded
	a.traceLoaded = true
	a.traceSeq = res.Seq
	q.update(func() { a.addTermRuns(res.Records, initial) })
}
