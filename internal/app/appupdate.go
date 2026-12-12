package app

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/daemon"
	"posse/internal/errtext"
	"posse/internal/spawn"
	"posse/locales"
)

// Posse 的自动更新（详见 docs/features/ui.md）：后台只把新版本下载、解压到 app 旁边，
// 用户点「重启更新」或退出时才换包，接着交接常驻进程、重开窗口。包被换掉后，
// 窗口和常驻进程还没用过的隐私授权（文稿、桌面等）直接失效、不弹授权，所以换包和交接要连着做。

const (
	updateEvery         = 6 * time.Hour           // 距上次成功检查满这么久才查
	updateTick          = 30 * time.Minute        // 多久看一次满没满
	updateDelay         = 10 * time.Second        // 窗口启动后等这么久再查，不和启动抢网络和磁盘
	updateDotCycle      = 1600 * time.Millisecond // 对齐 Dots Engine 的 progress 周期（1.6s）
	updateDotFrame      = time.Second / 30        // 点阵进度重绘帧间隔（30fps），仅在活跃进度时驱动重绘
	updateProgressGlide = 220 * time.Millisecond  // 下载进度增长时的平滑滑动时长
)

type updatePhase int

const (
	updateIdle updatePhase = iota
	updateChecking
	updateDownloading
	updateReady
	updateFailed
)

// selfUpdate 是检查、下载的进度，检查协程写、界面线程读，都经 mu。
type selfUpdate struct {
	mu         sync.Mutex
	phase      updatePhase
	busy       bool   // 正在检查或下载：同一时间只跑一次
	manual     bool   // 本次在途检查包含用户手动触发（含下载期间从菜单触发的重叠检查）
	installed  bool   // 已经换过包（重启更新或退出时），不再换第二次
	version    string // 正在下载的版本
	done       int64
	total      int64
	err        string
	checkedAt  time.Time // 上次成功检查的时间，存在 ui.json
	staged     *mygo.Staged
	seq        uint64 // 每次检查完成递增，界面线程据此忽略迟到的旧回调
	appliedSeq uint64 // 界面线程已写回的最新 seq（仅在界面线程读写）

	// 以下进度滑动状态仅在界面线程读写，用于让下载点阵前沿平滑推进而非按整数百分比跳格。
	shownActive bool
	shownFrom   float64
	shownTo     float64
	shownAt     time.Time

	// writable 是能不能写 app 所在的目录：mygo 每问一次都在里面建、删一个临时目录，设置页每帧都要用，只探一次
	writable func() bool
	// team 是这个包签名的团队 ID，只读一次
	team func() string
}

// updateView 是界面要显示的一份快照。
type updateView struct {
	phase     updatePhase
	busy      bool
	version   string
	notes     string
	percent   int
	done      int64
	total     int64
	err       string
	checkedAt time.Time
}

func (u *selfUpdate) view() updateView {
	u.mu.Lock()
	defer u.mu.Unlock()
	v := updateView{
		phase:     u.phase,
		busy:      u.busy,
		version:   u.version,
		done:      u.done,
		total:     u.total,
		err:       u.err,
		checkedAt: u.checkedAt,
	}
	if u.total > 0 {
		v.percent = int(u.done * 100 / u.total)
	}
	if u.staged != nil {
		v.version, v.notes = u.staged.Version, u.staged.Notes
	}
	return v
}

// notesEnglish 是 CHANGELOG 每节里英文条目的小节标题：中文条目在前，英文在这个小节里。
const notesEnglish = "### English"

// localNotes 从 mygo 交来的整节更新说明里取 lang 那一份：中文去掉英文小节；
// 别的语言取英文小节，没写英文的旧版本整节照旧。
func localNotes(notes, lang string) string {
	var zh, en []string
	inEn, hasEn := false, false
	for _, line := range strings.Split(notes, "\n") {
		if strings.HasPrefix(line, "### ") {
			inEn = strings.TrimSpace(line) == notesEnglish
			if inEn {
				hasEn = true
				continue
			}
		}
		if inEn {
			en = append(en, line)
		} else {
			zh = append(zh, line)
		}
	}
	if lang == "zh" || strings.HasPrefix(lang, "zh-") {
		return strings.TrimSpace(strings.Join(zh, "\n"))
	}
	if !hasEn {
		return strings.TrimSpace(notes)
	}
	return strings.TrimSpace(strings.Join(en, "\n"))
}

// due 判断这次要不要查：手动的总是查，自动的距上次成功检查满 updateEvery 才查。
func (u *selfUpdate) due(manual bool, now time.Time) bool {
	return manual || u.checkedAt.IsZero() || now.Sub(u.checkedAt) >= updateEvery
}

// devMockUpdateEnabled 仅在 PosseDev.app 且显式开启模拟开关（POSSE_DEV_MOCK_UPDATE 或 $POSSE_HOME/mock-update）时生效，
// 供开发包验收设置页更新进度动画，正式包绝不触发。
func (a *app) devMockUpdateEnabled() bool {
	if !daemon.RunningDevBundle() {
		return false
	}
	if os.Getenv("POSSE_DEV_MOCK_UPDATE") != "" {
		return true
	}
	if a.home != "" {
		if _, err := os.Stat(filepath.Join(a.home, "mock-update")); err == nil {
			return true
		}
	}
	return false
}

// updateUnavailable 返回不能自动更新的原因代号；空串表示能。
// 不带更新地址的包（PosseDev、go build、mygo dev）和不是发布证书签的包（从源码打的）不显示更新，hidden 为真。
func (a *app) updateUnavailable() (reason string, hidden bool) {
	if a.devMockUpdateEnabled() {
		return "", false
	}
	if !mygo.Updater.Configured() || a.exe.bundle == "" {
		return "", true
	}
	if a.upd.team == nil {
		exe := a.exe.exe
		a.upd.team = sync.OnceValue(func() string { return signingTeam(exe) })
	}
	if a.upd.team() != releaseTeam {
		return "", true
	}
	if !inApplications(a.exe.bundle) {
		// build/ 里用本地代码打的包也在这里：别让线上版本把它覆盖掉
		return "location", false
	}
	if a.upd.writable == nil {
		a.upd.writable = sync.OnceValue(mygo.Updater.Enabled)
	}
	if !a.upd.writable() {
		return "permission", false
	}
	return "", false
}

func inApplications(bundle string) bool {
	dirs := []string{"/Applications"}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, "Applications"))
	}
	for _, d := range dirs {
		if strings.HasPrefix(bundle, d+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// startUpdates 在窗口建好后调用：能自动更新时，启动后、之后每 updateTick、从睡眠唤醒时检查，
// 退出时换上已经下好的版本。
func (a *app) startUpdates() {
	if a.devMockUpdateEnabled() {
		return
	}
	if reason, hidden := a.updateUnavailable(); hidden || reason != "" {
		return
	}
	a.upd.checkedAt = a.state.UpdateCheckedAt
	// 上次没换上的暂存和中断的换包留下的目录。在能触发检查之前清，免得删掉正在暂存的
	mygo.Updater.CleanStaged()
	mygo.Power.OnResume(func() { go a.checkUpdate(false) })
	mygo.App.OnQuit(a.installOnQuit)
	go func() {
		time.Sleep(updateDelay)
		for {
			a.checkUpdate(false)
			time.Sleep(updateTick)
		}
	}()
}

// checkUpdate 查新版本，有就下载暂存。manual 是用户点的「检查更新」，不看距上次多久。
func (a *app) checkUpdate(manual bool) {
	if a.devMockUpdateEnabled() {
		if manual {
			a.runMockUpdateCheck()
		}
		return
	}
	if reason, _ := a.updateUnavailable(); reason != "" {
		return
	}
	a.runUpdateCheck(manual, func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		up, err := mygo.Updater.Check(ctx)
		cancel()
		if err == nil && up != nil && !a.alreadyStaged(up.Version) {
			err = a.stageUpdate(up)
		}
		return "", err
	})
}

// runUpdateCheck 执行一次互斥的版本检查并在结束后把结果排回界面线程。
// 若后台检查进行中收到手动检查，则并入本次在途检查并保留手动来源，避免用户在「关于」页等到就绪后离开又弹重复提示。
func (a *app) runUpdateCheck(manual bool, run func() (stagedVersion string, err error)) {
	u := &a.upd
	u.mu.Lock()
	if u.installed {
		u.mu.Unlock()
		return
	}
	if u.busy {
		if manual {
			u.manual = true
		}
		u.mu.Unlock()
		return
	}
	// TODO(mygo 1.0): due reads ui.Current() itself in 1.0, where this call gave it a context taken elsewhere: call it while that window's view, handlers or effects run, or keep the context in a parameter of another type
	if !u.due(time.Now()) {
		u.mu.Unlock()
		return
	}
	u.busy, u.manual, u.err = true, manual, ""
	if u.phase != updateReady {
		u.phase = updateChecking
	}
	u.mu.Unlock()
	a.update(func() {})

	stagedVer, err := run()

	u.mu.Lock()
	wasManual := u.manual
	u.busy, u.manual = false, false
	if u.staged != nil {
		stagedVer = u.staged.Version
	} else if u.installed {
		stagedVer = ""
	}
	switch {
	case err != nil:
		u.err = errtext.Text(err)
		if u.staged == nil {
			u.phase = updateFailed
		}
	case stagedVer != "":
		u.phase = updateReady
		u.version = stagedVer
	default:
		u.phase = updateIdle
	}
	if err == nil {
		u.checkedAt = time.Now()
	}
	u.seq++
	seq := u.seq
	checked := u.checkedAt
	readyVersion := ""
	if err == nil && stagedVer != "" {
		readyVersion = stagedVer
	}
	u.mu.Unlock()
	if err != nil {
		log.Printf("posse: checking for updates: %v", err)
	}
	a.update(func() { a.finishUpdateCheck(seq, wasManual, checked, readyVersion) })
}

// viewingAbout 表示独立设置窗口正停在「Posse 服务（关于与更新）」页。
func (a *app) viewingAbout() bool {
	owner := a.windowOwner()
	return owner != nil && owner.settingsOpen() && owner.settingsRoute() == settingsRouteAbout
}

// finishUpdateCheck 在界面线程写回检查时间；若用户在「设置 → 关于」页手动查到新版并等到就绪，
// 直接标为已看过该版本提示，切回其他页面后不再弹重复的底部卡片。
// seq 用来拒绝乱序迟到的旧回调，防止把较新检查的时间和已关闭版本改回旧值。
func (a *app) finishUpdateCheck(seq uint64, manual bool, checked time.Time, readyVersion string) {
	if seq != 0 {
		if seq <= a.upd.appliedSeq {
			return
		}
		a.upd.appliedSeq = seq
	}
	changed := false
	if !checked.Equal(a.state.UpdateCheckedAt) {
		a.state.UpdateCheckedAt = checked
		changed = true
	}
	if manual && readyVersion != "" && a.viewingAbout() && a.state.UpdateDismissed != readyVersion {
		a.state.UpdateDismissed = readyVersion
		changed = true
	}
	if changed {
		a.saveState()
	}
}

func (a *app) alreadyStaged(version string) bool {
	a.upd.mu.Lock()
	defer a.upd.mu.Unlock()
	return a.upd.staged != nil && a.upd.staged.Version == version
}

// stageUpdate 下载 up 并暂存在 app 旁边；之前暂存的旧一点的版本换成它。
func (a *app) stageUpdate(up *mygo.Update) error {
	u := &a.upd
	u.mu.Lock()
	u.version, u.done, u.total = up.Version, 0, 0
	if u.staged == nil {
		u.phase = updateDownloading
	}
	u.mu.Unlock()
	a.update(func() {})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	shown := -1
	staged, err := up.Stage(ctx, func(done, total int64) {
		u.mu.Lock()
		u.done, u.total = done, total
		u.mu.Unlock()
		// 下载时每读一块报一次，界面只显示整数百分比
		if total > 0 && int(done*100/total) != shown {
			shown = int(done * 100 / total)
			a.update(func() {})
		}
	})
	if err != nil {
		return err
	}
	u.mu.Lock()
	if u.installed {
		// 下载期间已经换上了之前暂存的版本
		u.mu.Unlock()
		staged.Discard()
		return nil
	}
	old := u.staged
	u.staged = staged
	u.mu.Unlock()
	if old != nil {
		old.Discard()
	}
	return nil
}

// takeStaged 取出下好的版本准备换包，之后不再检查、不再换第二次；正在下载的更新的版本下完就丢掉。
// 窗口的包已经被别处换掉（重新打包、手动覆盖安装）时不换：暂存的版本可能比它旧。
func (a *app) takeStaged() *mygo.Staged {
	u := &a.upd
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.staged == nil || u.installed {
		return nil
	}
	s := u.staged
	u.staged, u.installed = nil, true
	if a.exe.replaced() {
		s.Discard()
		return nil
	}
	return s
}

// installUpdate 换上下好的版本，再把常驻进程交接到新包（的副本）上，终端不断。
// 换包失败时暂存已经没了，回到可以重新检查、下载的状态。
func (a *app) installUpdate(s *mygo.Staged, wait time.Duration) error {
	if err := s.Apply(); err != nil {
		u := &a.upd
		u.mu.Lock()
		u.installed, u.phase, u.err = false, updateFailed, errtext.Text(err)
		u.mu.Unlock()
		return err
	}
	// 可执行文件的路径没变，里面已经是新版本；和 upgradeDaemon 一样交解析过符号链接的路径
	exe := a.exe.exe
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if rt, err := spawn.Runtime(exe, a.c.Home); err == nil {
		exe = rt
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := a.c.Call(ctx, "daemon.handoff", map[string]string{"exe": exe}, nil); err != nil {
		// 新窗口的 autoUpgrade 还会再试
		log.Printf("posse: handing the daemon off to the update: %v", err)
	}
	return nil
}

// runMockUpdateCheck 仅用于 PosseDev.app 模拟检查、下载与就绪全流程，便于在设置 › 关于里直观验收点阵进度动画。
func (a *app) runMockUpdateCheck() {
	const (
		mockVersion = "0.99.0"
		mockTotal   = int64(42 * 1024 * 1024)
	)
	u := &a.upd
	u.mu.Lock()
	if u.busy {
		u.mu.Unlock()
		return
	}
	u.staged = nil
	u.done, u.total, u.version = 0, 0, ""
	u.phase = updateChecking
	u.mu.Unlock()

	a.runUpdateCheck(true, func() (string, error) {
		time.Sleep(2500 * time.Millisecond)

		u.mu.Lock()
		u.version, u.done, u.total = mockVersion, 0, mockTotal
		u.phase = updateDownloading
		u.mu.Unlock()
		a.update(func() {})

		const steps = 100
		for i := 1; i <= steps; i++ {
			time.Sleep(55 * time.Millisecond)
			u.mu.Lock()
			u.done = mockTotal * int64(i) / steps
			u.mu.Unlock()
			a.update(func() {})
		}
		return mockVersion, nil
	})
}

// restartToUpdate 是「重启更新」：先处理未保存的文件，再换包、交接常驻进程、重开窗口。
func (a *app) restartToUpdate(m locales.Messages) {
	if a.devMockUpdateEnabled() {
		if a.updating {
			return
		}
		a.updating = true
		go func() {
			time.Sleep(2200 * time.Millisecond)
			a.update(func() { a.updating = false })
		}()
		return
	}
	if docs := a.dirtyDocs(); len(docs) > 0 {
		// 答过了（保存或不保存）就往下走，不再查一遍：选了不保存的文件还是改过的
		if owner := a.windowOwner(); owner.win != nil {
			owner.win.Show()
			owner.win.Focus()
		}
		a.askUnsaved(docs, func() { a.installAndRelaunch(m) })
		return
	}
	a.installAndRelaunch(m)
}

func (a *app) installAndRelaunch(m locales.Messages) {
	decided := docVersions(a.dirtyDocs())
	s := a.takeStaged()
	if s == nil {
		// 包已经换好（上次重开前问文件时取消了）：直接重开
		a.upd.mu.Lock()
		installed := a.upd.installed
		a.upd.mu.Unlock()
		if installed {
			relaunchNow(a, m)
		}
		return
	}
	a.updating = true
	go func() {
		// 交接最多等 20 秒（handoffTimeout），多留一点
		err := a.installUpdate(s, 30*time.Second)
		a.update(func() {
			a.updating = false
			if err != nil {
				a.err = m.UpdateInstallError(errtext.Text(err))
				return
			}
			// 等交接的这段时间里可能又改了文件，重开前再问一次；刚选过不保存、之后没再改的不问
			var docs []*fileDoc
			for _, d := range a.dirtyDocs() {
				if v, ok := decided[d]; !ok || v != d.ed.Buffer.Version() {
					docs = append(docs, d)
				}
			}
			if len(docs) > 0 {
				a.askUnsaved(docs, func() { relaunchNow(a, m) })
				return
			}
			relaunchNow(a, m)
		})
	}()
}

// docVersions 记下文件当时的缓冲区版本，之后看有没有再改过。
func docVersions(docs []*fileDoc) map[*fileDoc]uint64 {
	out := map[*fileDoc]uint64{}
	for _, d := range docs {
		out[d] = d.ed.Buffer.Version()
	}
	return out
}

// installOnQuit 在退出、事件循环停下后换上已经下好的版本，下次打开就是新版本。
func (a *app) installOnQuit() {
	s := a.takeStaged()
	if s == nil {
		return
	}
	// 退出时不久等：交接被注销、关机打断的话，下次打开窗口的 autoUpgrade 会接着交接
	if err := a.installUpdate(s, 10*time.Second); err != nil {
		log.Printf("posse: installing the update on quit: %v", err)
	}
}

// updateBar 是侧栏底部的"新版本已就绪"卡片，关掉后这个版本不再出现，设置页里照样能更新；
// 停在「设置 → 关于」页时不显示，免得和页内的更新卡片重复。
func (a *app) updateBar() {
	if !a.loaded || a.staleApp || a.viewingAbout() {
		return
	}
	v := a.upd.view()
	if v.phase != updateReady || v.version == a.state.UpdateDismissed {
		return
	}
	dismiss := func() {
		a.state.UpdateDismissed = v.version
		a.saveState()
	}
	sideNotice(false, L().UpdateReadyTitle(v.version), L().UpdateUninterruptedNote(), dismiss, func() {
		// 侧栏窄，按钮文字长的语言放不下一行时折到下一行
		ui.Row().Style(style.Gap(8), style.Wrap(true), style.Align(style.Center)).Children(func() {
			b := pressable(accentButton(L().UpdateRestartButton()))
			if a.updating {
				b.Disabled(true)
			}
			b.OnClick(func() {
				a.restartToUpdate(L())
			})
			pressable(textButton(L().UpdateReleaseNotesTitle())).OnClick(func() {
				a.openAbout()
			})
		})
	})
}

func (a *app) openAbout() {
	a.openSettingsRoute(settingsRouteAbout)
}

// updateSettings 是设置「关于」里的更新卡片。
func (a *app) updateSettings() {
	reason, hidden := a.updateUnavailable()
	if hidden {
		return
	}
	a.updateCard(reason, a.upd.view())
}

func dotHash(x float64) float64 {
	v := math.Sin(x*127.1+311.7) * 43758.5453
	return v - math.Floor(v)
}

func clamp01(v float64) float64 {
	return max(0, min(v, 1))
}

// dotProgressFill 按 Dots Engine 的 progress 公式计算第 col 列的填充亮度，前沿单列带平滑抗锯齿过渡。
func dotProgressFill(col, cols int, progress float64) float64 {
	progress = clamp01(progress)
	frontier := progress*float64(cols) - 0.5
	return clamp01(0.75 - (float64(col) - frontier))
}

// dotProgressSparkle 按 Dots Engine 的 sparkle(density=0.12, speed=2) × 0.35 为点阵进度条叠加微弱呼吸星点。
func dotProgressSparkle(idx int, phase float64, still bool) float64 {
	if still {
		return 0
	}
	r := phase*2 + dotHash(float64(idx+7))
	step := math.Floor(r)
	stepMod := math.Mod(math.Mod(step, 2)+2, 2)
	if dotHash(float64(idx*3)+stepMod) >= 0.12 {
		return 0
	}
	s := math.Sin((r - step) * math.Pi)
	return s * s * 0.35
}

// dotProgressWave 为不定长检查/安装阶段生成从左向右滑过的柔和光波，减少动态效果时居中静止。
func dotProgressWave(col, cols int, phase float64, still bool) float64 {
	head := 0.5
	if !still {
		head = -0.2 + phase*1.4
	}
	normX := float64(col) / float64(max(cols-1, 1))
	dist := math.Abs(normX - head)
	const halfWidth = 0.24
	if dist >= halfWidth {
		return 0
	}
	return 0.5 * (1 + math.Cos(dist/halfWidth*math.Pi)) * 0.95
}

func (u *selfUpdate) glideProgress(now time.Time, still bool) float64 {
	if !u.shownActive || still || u.shownAt.IsZero() {
		return u.shownTo
	}
	elapsed := now.Sub(u.shownAt)
	if elapsed <= 0 {
		return u.shownFrom
	}
	if elapsed >= updateProgressGlide {
		return u.shownTo
	}
	k := float64(easeOut(float32(elapsed) / float32(updateProgressGlide)))
	return u.shownFrom + (u.shownTo-u.shownFrom)*k
}

type updateBarMode int

const (
	updateBarIdle updateBarMode = iota
	updateBarIndeterminate
	updateBarDeterminate
	updateBarFull
)

func (a *app) updateProgressPanel(v updateView) {
	c := ui.Current()
	t := c.Theme()
	p := colors(t)
	m := L()
	still := c.Preferences().ReduceMotion

	mode := updateBarIdle
	iconColor := style.Palette.TextMuted
	var title, ariaLabel, rightBadge, footText string
	footText = m.UpdateUninterruptedNote()

	switch {
	case a.updating:
		mode = updateBarIndeterminate
		iconColor = style.Palette.Accent
		title = m.UpdateInstalling()
		ariaLabel = title
	case v.phase == updateChecking:
		mode = updateBarIndeterminate
		iconColor = style.Palette.Accent
		title = m.UpdateChecking()
		ariaLabel = title
	case v.phase == updateDownloading:
		mode = updateBarDeterminate
		iconColor = style.Palette.Accent
		title = m.UpdateDownloadingTitle(v.version)
		ariaLabel = m.UpdateDownloading(v.version, v.percent)
		rightBadge = fmt.Sprintf("%d%%", v.percent)
	case v.phase == updateReady:
		mode = updateBarFull
		iconColor = style.Palette.Accent
		title = m.UpdateReadyNote(v.version)
		ariaLabel = title
		rightBadge = "100%"
		if v.err != "" {
			footText = m.UpdateRecheckError(v.err)
		}
	case v.phase == updateFailed:
		mode = updateBarIdle
		iconColor = style.Palette.Danger
		title = m.UpdateCheckError(v.err)
		ariaLabel = title
	case v.checkedAt.IsZero():
		mode = updateBarIdle
		title = m.UpdateNeverChecked()
		ariaLabel = title
	default:
		mode = updateBarIdle
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(time.Minute)
		title = m.UpdateCurrentNote(agoInline(m, v.checkedAt))
		ariaLabel = title
	}

	if mode == updateBarDeterminate {
		target := clamp01(float64(v.percent) / 100)
		if v.total > 0 {
			target = clamp01(float64(v.done) / float64(v.total))
		}
		if !a.upd.shownActive || target < a.upd.shownTo {
			a.upd.shownActive = true
			a.upd.shownFrom = target
			a.upd.shownTo = target
			a.upd.shownAt = time.Time{}
		} else if target != a.upd.shownTo {
			now := c.Now()
			a.upd.shownFrom = a.upd.glideProgress(now, still)
			a.upd.shownTo = target
			a.upd.shownAt = now
		}
	} else {
		a.upd.shownActive = false
	}

	from, to, glideAt := a.upd.shownFrom, a.upd.shownTo, a.upd.shownAt
	accent := style.Palette.Accent
	dark := t.Dark

	// TODO(mygo 1.0): .Background(p.code) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("update-progress").
		Style(style.Width(style.Percent(100)), style.Padding(12), style.Gap(8), style.Radius(rControl), style.Background(p.code)).
		Children(func() {
			ui.Row().Key("update-progress-head").Style(style.MinHeight(updateProgressHeadMinHeight()), style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Icon(iconBolt).Style(style.FontSize(fsSmall), style.TextColor(iconColor), style.NoShrink(true))
				ui.Text(title).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Text), style.LineHeight(1.4), style.Grow(1), style.Shrink(1))
				if rightBadge != "" {
					badgeColor := style.Palette.TextMuted
					if mode == updateBarFull {
						badgeColor = accent
					}
					ui.Text(rightBadge).
						Style(style.Font(monoFont), style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(badgeColor), style.NoShrink(true))
				}
			})

			ui.Box().Key("update-dot-bar").
				Style(style.Width(style.Percent(100)), style.Height(updateDotMatrixHeight()), style.NoShrink(true)).
				Role(ui.RoleProgress).
				Label(ariaLabel).
				Draw(func(painter *ui.Painter, r ui.Rect) {
					pitch := updateDotPitch()
					dot := updateDotSize()
					radius := full(dot)
					cols := max(12, int((r.W-dot)/pitch)+1)
					totalW := float32(cols-1)*pitch + dot
					totalH := float32(updateDotRows-1)*pitch + dot
					startX := r.X + (r.W-totalW)/2
					startY := r.Y + (r.H-totalH)/2

					animating := (mode == updateBarIndeterminate || mode == updateBarDeterminate) && !still
					phase := 0.0
					if animating {
						nowDur := time.Duration(painter.Now().UnixNano())
						phase = float64(nowDur%updateDotCycle) / float64(updateDotCycle)
						painter.RepaintAfter(updateDotFrame - nowDur%updateDotFrame)
					}

					prog := to
					if mode == updateBarDeterminate && !still && !glideAt.IsZero() {
						elapsed := painter.Now().Sub(glideAt)
						switch {
						case elapsed <= 0:
							prog = from
						case elapsed < updateProgressGlide:
							k := float64(easeOut(float32(elapsed) / float32(updateProgressGlide)))
							prog = from + (to-from)*k
						}
					}

					for row := range updateDotRows {
						y := startY + float32(row)*pitch
						for col := range cols {
							cell := ui.Rect{
								X: startX + float32(col)*pitch,
								Y: y,
								W: dot,
								H: dot,
							}
							var light float64
							switch mode {
							case updateBarIdle:
								light = 0
							case updateBarFull:
								light = 1
							case updateBarDeterminate:
								sparkle := dotProgressSparkle(row*cols+col, phase, still)
								light = max(dotProgressFill(col, cols, prog), sparkle)
							case updateBarIndeterminate:
								sparkle := dotProgressSparkle(row*cols+col, phase, still)
								light = max(dotProgressWave(col, cols, phase, still), sparkle)
							}
							paintUpdateProgressDot(painter, cell, radius, pitch, dark, accent, float32(light))
						}
					}
				})

			// 固定底行槽位高度，检查、下载与空闲切换时不产生上下抖动。
			ui.Row().Key("update-progress-foot").Style(style.MinHeight(updateProgressFootMinHeight()), style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(footText).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Grow(1), style.Shrink(1), style.LineHeight(1.4))
				if mode == updateBarDeterminate && v.total > 0 {
					ui.Text(sizeText(v.done)+" / "+sizeText(v.total)).
						Style(style.Font(monoFont), style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.
							TextMuted), style.NoShrink(true))
				}
			})
		})
}

func (a *app) updateCard(reason string, v updateView) {
	c := ui.Current()
	settingsGroupCard().Style(style.Padding(16, cardPad), style.Gap(12)).Children(func() {
		// 操作按钮固定放在卡片顶行右侧，确保点击检查更新及各阶段切换时按钮零位移、不抖动。
		ui.Row().Key("update-card-head").Style(style.MinHeight(buttonBox()), style.Gap(8), style.Align(style.Center)).Children(func() {
			cardTitle(L().UpdateTitle()).Style(style.Grow(1), style.Shrink(1))
			if reason == "" {
				if v.phase == updateReady {
					b := pressable(accentButton(L().UpdateRestartButton()))
					if a.updating {
						b.Disabled(true)
					}
					b.OnClick(func() {
						a.restartToUpdate(L())
					})
				}
				b := pressable(textButton(L().UpdateCheckButton()))
				if v.busy || a.updating {
					b.Disabled(true)
				}
				b.OnClick(func() {
					go a.checkUpdate(true)
				})
			}
		})

		if reason != "" {
			a.upd.shownActive = false
			status := L().UpdatePermissionRequired()
			if reason == "location" {
				status = L().UpdateMoveToApplications()
			}
			ui.Text(status).Style(style.FontSize(fsBody), style.TextColor(style.Palette.Text), style.LineHeight(1.5))
			return
		}

		a.updateProgressPanel(v)

		if v.phase != updateReady {
			return
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if notes := localNotes(v.notes, c.Locale()); notes != "" {
			ui.Column().Style(style.Gap(4), style.Padding(4, 0, 0, 0)).Children(func() {
				ui.Text(L().UpdateReleaseNotesTitle()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
				ui.Text(notes).Style(style.FontSize(fsBody), style.TextColor(style.Palette.Text), style.LineHeight(1.5))
			})
		}
	})
}
