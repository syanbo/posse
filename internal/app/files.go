package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/errtext"
	"posse/internal/files"
	"posse/internal/media"
	"posse/internal/rpc"
	"posse/locales"
)

// 文件标签：每个工作区一个，和终端标签并列，浏览、查看、轻量编辑和检索工作区目录里的文件。
// 窗口持有编辑器与视图，目标磁盘操作通过文件服务。看得见时每秒 stat 一次展开的目录和打开的文件，
// 发现 agent 的修改；不用 fsnotify：macOS 上它基于 kqueue，监听一个目录要为其中每个文件各开一个描述符。

// filesTabID 是 activeTerm 里表示"选中了打开的文件"的值，选中哪个看 filesView.cur；终端 ID 都以 t_ 开头，不会冲突。
const filesTabID = "files"

const (
	filesPollEvery = time.Second
	// listMaxAge 是文件清单的有效期：只监听展开的目录，没展开的目录里新增的文件靠重列清单才看得到
	listMaxAge = 10 * time.Second
	imageMaxPx = 2400 // 图片按这个宽度解码，2 倍屏下 1200pt
)

// listRepos 列工作区的文件，测试里换掉
var listRepos = files.ListRepos

type docKind uint8

const (
	docLoading docKind = iota
	docText
	docImage
	docVideo
	docBinary
	docImageDiff // 图片的 diff：左右两张图（gitpanel.go 的 imageDiffView）
	docTooLarge
	docError
	docDiff    // Git 的 diff 标签页（gitview.go）
	docCompare // 分支比较（compare.go）
	docLog     // Git 日志（logview.go）
)

// fileDoc 是文件标签里打开的一个文件。
// fileDocument 按工作区和路径共享。编辑器各有一份 State，但 Buffer 和磁盘版本只有一份。
type fileDocument struct {
	path        string
	kind        docKind
	loadSeq     uint64 // 旧读取不能覆盖重载或路径迁移后的文档。
	loadCancel  context.CancelFunc
	baseVersion files.Version
	save        *fileSave
	// base 是编辑器内容所依据的磁盘版本，保存前比对它，防止覆盖 agent 刚写的内容；
	// seen 是轮询最近看到的磁盘版本，变了才重读。两者在冲突时不同。
	base, seen     files.Stamp
	readOnly       bool
	conflict       bool // 磁盘上改了，自己也有未保存的改动
	deleted        bool
	err            string
	errMsg         func(locales.Messages) string // Posse 自己写的报错（err 为空时用），显示时按界面语言取
	img            *ui.Bitmap
	anim           *animPlayer  // 动图：img 是它的位图
	video          *videoPlayer // 视频：img 是它的位图
	imgInfo        imageInfo
	svgPic         *ui.SVG // SVG 预览解析缓存，按 ed.Buffer 版本号失效
	svgVer         uint64
	svgParsed      bool
	svgErr         string
	svgUnsup       []string
	svgBytes       int64
	md             []mdBlock
	mdVer          uint64
	bufRev         *ui.Signal[uint64] // 共享缓冲区的编辑代号：任一分栏视图编辑时唤醒同文档只读预览同步
	mdImgs         *mdImages          // 最后一份视图关闭时释放预览图片。
	liveBuf        *ui.TextBuffer     // Markdown 实时编辑共享缓冲区，与 ed.Buffer 双向增量同步
	liveSyncEdVer  uint64
	liveSyncBufVer uint64
	liveDoc        *mdLiveDoc
	liveDocVer     uint64
	// 未保存判断按缓冲区版本缓存：Modified 在有改动时要整份比较文本
	modVer        uint64
	modStale      bool
	modified      bool
	reportedMod   bool        // 最近一次通知主界面刷新时的未保存态；保存或重载时清零，防止二次编辑漏发脏标与关窗提醒
	autoSaveTimer *time.Timer // 停止编辑后的自动保存防抖计时器
	autoSaveSeq   uint64      // 防抖序号，停表或新编辑时递增以屏蔽过期回调
	started       bool        // 已经开始读文件
	views         []*fileDoc  // 只有拆出额外的视图时才登记，从此跟踪仍然打开的视图。
}

type fileDoc struct {
	*fileDocument
	viewID int // 普通标签沿用路径键，额外拆出的视图有独立的键。
	// transient 是预览标签（照 Orca）：文件树里单击打开，再单击别的文件就被换掉；双击、改了内容就常驻
	transient bool
	// ephemeral 是经外部拖入项目 Tab 栏打开的工作区外临时预览文件：不写入 ui.json，重开窗口后不残留
	ephemeral    bool
	ed           editor.State
	iv           imageView
	vv           videoView
	preview      bool           // Markdown 和网页处于渲染态（非源码）：打开时默认是，跳到某一行时切回源码
	mdReadOnly   bool           // Markdown 在 preview 为真时，true 为纯只读预览，false 为实时预览编辑
	mdLive       mdLiveView     // Markdown 实时编辑每视图状态
	page         *htmlPage      // 网页预览的页面，第一次显示预览时建，关掉标签时销毁
	mdScroll     ui.ScrollState // 预览的滚动位置：切走后元素状态被回收，回来靠它接着看
	mdPreviewRef ui.Element     // 只读 Markdown 预览的滚动容器引用，便于测试验证挂载稳定性
	mdColW       float32        // 只读 Markdown 预览版心上次量到的宽度，重载或切回首帧防表格限宽闪跳
	find         docFind        // Markdown 预览和 Annotate 的查找栏（编辑器有自己的）
	// gotoLine、gotoSpan 是加载后要跳到的行（从 1 起）和要选中的字节范围（行内），0 表示不跳
	gotoLine int
	gotoSpan [2]int
	shown    int  // 编辑器建过几帧：第一帧还没有尺寸，跳行要等到第二帧
	focus    bool // 下一帧把焦点给编辑器
	edRef    ui.Element
	// diff 不为空时这是一个 diff 标签页，path 是 diffKey；comp 不为空时是分支比较，path 是 compareKey；hist 不为空时是历史会话标签
	diff *diffDoc
	comp *compareDoc
	log  *logDoc
	web  *webDoc
	hist *historyDoc
	// change 是编辑器行号旁改动标记弹出的卡片（changepop.go），nil 是没开
	change *changePop
	blame  *blameDoc
	// headBuf 是文件在 HEAD 里的内容，编辑器行号旁的改动标记以它为基准；headFor 是读它时的 HEAD
	headBuf     *editor.Buffer
	headFor     string
	headRead    gitRead
	headLoading bool
	// hint 是编辑器顶上一闪而过的提示（没找到定义），hintAt 是开始显示的时间
	hint   string
	hintAt time.Time
	// returnKey 是打开或切入这个标签前所在的标签键（终端、群聊或其他文档）；关闭当前标签时若它仍在，优先切回它。
	returnKey string
}

func newFileDoc(path string) *fileDoc {
	return &fileDoc{fileDocument: &fileDocument{path: path}, preview: hasPreview(path), mdReadOnly: isMarkdown(path)}
}

func (d *fileDoc) addView(id int) *fileDoc {
	view := &fileDoc{fileDocument: d.fileDocument, viewID: id, preview: d.preview, mdReadOnly: d.mdReadOnly}
	view.ed = editor.State{Buffer: d.ed.Buffer, ReadOnly: d.readOnly, Label: filepath.Base(d.path)}
	if d.views == nil {
		d.views = []*fileDoc{d}
	}
	d.views = append(d.views, view)
	return view
}

func (d *fileDocument) bufRevSig() *ui.Signal[uint64] {
	if d.bufRev == nil {
		d.bufRev = ui.NewSignal(uint64(0))
	}
	return d.bufRev
}

func (d *fileDocument) notifyBufEdit() {
	if d == nil || d.bufRev == nil {
		return
	}
	d.bufRev.Update(func(n uint64) uint64 { return n + 1 })
}

func (d *fileDoc) documentViews() []*fileDoc {
	if d.views == nil {
		return []*fileDoc{d}
	}
	return d.views
}

func (d *fileDoc) releaseView() {
	if d.vv.scrubbing {
		d.vv.scrubbing = false
		if d.video != nil && d.video.scrubCount > 0 {
			d.video.scrubCount--
		}
	}
	if d.views != nil {
		d.views = slices.DeleteFunc(d.views, func(view *fileDoc) bool { return view == d })
	}
	if len(d.views) == 0 {
		d.cancelAutoSave()
		closeWeb(d)
		closeHistoryDoc(d)
	} else {
		closeHTMLPage(d)
	}
	d.closeBlame()
}

func (d *fileDoc) name(m locales.Messages) string {
	if d.hist != nil {
		return d.hist.name()
	}
	if d.web != nil {
		return d.web.name(m)
	}
	if ld := d.log; ld != nil {
		if ld.filter.Path != "" {
			return filepath.Base(ld.filter.Path)
		}
		return m.FilesGitLogTab()
	}
	if d.diff != nil {
		return m.FilesDiffTab(path.Base(d.diff.rel))
	}
	if cd := d.comp; cd != nil {
		if cd.files {
			return m.FilesCompareWorkspaceTab(cd.other)
		}
		return cd.other + " ↔ " + cd.cur
	}
	return filepath.Base(d.path)
}

// errText 是文件标签的报错（kind 是 docError 时显示）。
func (d *fileDoc) errText(m locales.Messages) string {
	if d.err == "" && d.errMsg != nil {
		return d.errMsg(m)
	}
	return d.err
}

// virtual 报告这个标签页不对应磁盘上的文件（diff、比较、网页、历史会话）：不轮询磁盘；其中网页标签另经 filesState.Tabs 持久化。
func (d *fileDoc) virtual() bool {
	return d.diff != nil || d.comp != nil || d.log != nil || d.web != nil || d.hist != nil
}

// isPreview 报告文档还是预览标签。改过内容就转为常驻，保存或撤销回原样之后也不会被下一次单击换掉。
func (d *fileDoc) isPreview() bool {
	if d.transient && d.isModified() {
		d.transient = false
	}
	return d.transient
}

// isModified 报告有没有未保存的改动，只在缓冲区变了之后重新比较。
func (d *fileDoc) needsSave() bool { return d.save != nil || d.isModified() }

func (d *fileDoc) isModified() bool {
	if d.kind != docText || d.ed.Buffer == nil {
		return false
	}
	d.syncEditorFromLive()
	if v := d.ed.Buffer.Version(); d.modStale || v != d.modVer {
		d.modVer, d.modStale = v, false
		d.modified = d.ed.Buffer.Modified()
	}
	return d.modified
}

// fileSearch 是文件标签左栏的全文检索。
type fileSearch struct {
	request    appRequest
	query      files.Query
	gen        int // 每次检索加一，旧检索交回的结果丢掉
	cancel     context.CancelFunc
	running    bool
	hits       []files.Hit
	rows       []searchRow
	truncated  bool
	err        string
	badRegex   bool // err 是正则编译的报错，显示时加上说明
	scroll     ui.ScrollState
	focus      bool // 下一帧把焦点给检索框
	showFilter bool
}

// active 报告检索框里有字：文件页这时显示检索结果，不显示文件树。
func (s *fileSearch) active() bool { return strings.TrimSpace(s.query.Text) != "" }

// searchIn 让文件栏的检索框只搜 dir（工作区里的绝对路径，为空时搜整个工作区），焦点给检索框（⇧⌘F、「在此目录中查找…」）。
func (a *app) searchIn(w *workspace, dir string) {
	v := a.openFilesPanel(w, sideFiles)
	rel := ""
	if dir != "" {
		if r, ok := relInside(v.root, dir); ok && r != "." {
			rel = r
		}
	}
	v.search.focus = true
	if v.search.query.Dir != rel {
		v.search.query.Dir = rel
		a.startSearch(v, 0)
	}
}

// clearSearch 清空检索框，文件页回到文件树；大小写、正则和筛选的设置留着。
func (a *app) clearSearch(v *filesView) {
	if v.search.query.Text == "" {
		return
	}
	v.search.query.Text = ""
	a.startSearch(v, 0)
	a.markDirty()
}

// searchRow 是检索结果列表的一行：文件名一行，或其中的一处命中。
type searchRow struct {
	hit    int // hits 的下标
	header bool
	count  int // 文件行：这个文件里的命中数
}

// filesView 是一个工作区的文件标签。
type filesView struct {
	push       *pushState
	remote     bool
	dirsLoaded bool // 目录树是否已触发首次目录读取（仅恢复标签栏时不提前发目录 RPC）
	transfer   *fileTransfer
	pollSeq    uint64
	dirSeq     map[string]uint64
	wsID       string
	root       string
	// realRoot 是 root 解析过软链的路径。工作区是指向仓库子目录的软链时，仓库根目录只能照 git 给的真实路径写，
	// 文件路径要在两种写法之间换算（realPath、shownPath）
	realRoot   string
	tree       *files.Tree
	treeRev    uint64 // 目录树条目更新代号：供 filesPanelContentHash 响应 markFilesDirty 局部刷新
	uiRev      uint64 // 面板本地交互代号：显式用户折叠/勾选/筛选时推进，后台无变更轮询不推进
	treeScroll ui.ScrollState
	recent     []string // 最近打开的文件（绝对路径，新的在前），随处搜索查询为空时先列
	treeRef    ui.Element
	// treeSel 是文件树里点选的那一行（文件或目录），⇧⌘F 按它限定目录；当前文件换了（treeSelCur 不再是它）就不算，
	// 改为高亮当前文件
	treeSel    string
	treeSelDir bool
	treeSelCur *fileDoc
	// reveal 是"在文件栏中显示"选中的路径：当前文件没换、也没在树上点别的之前，树上选中它而不是当前文件
	reveal       string
	revealCur    *fileDoc
	revealScroll bool        // 它的行出现后滚到中间（上级目录可能还在后台读）
	list         *files.List // 文件清单：快速打开、检索、判断忽略；文件标签不可见时放掉
	listAt       time.Time
	listRequest  appRequest
	listFailAt   time.Time // 上次列文件失败的时间：每帧都会来要清单，失败后等一个周期再试
	listErr      error     // 列文件失败还没报：后台没有界面语言，由下一帧的视图（reportListErr）写进错误条
	listing      bool
	listGen      int      // 每起一遍列文件加一：只认最后起的那遍
	listWait     []func() // 等着正在列的那遍的回调
	docs         []*fileDoc
	nextDocView  int
	cur          *fileDoc
	side         int // 文件栏：sideFiles、sideChanges
	search       fileSearch
	poll         panelPoll
	prevTerm     string     // 切到文件标签前选中的终端，关掉最后一个文件时切回去
	logs         []*fileDoc // 底部 Git 日志浮层里的日志和文件历史（logview.go），不在标签栏
	logCur       *fileDoc
	logOpening   bool // openLog 排在 withRepos 后面、还没开
	// 日志浮层里选的是"操作记录"标签（gitconsole.go）；consoleLast、consoleDone 记上次看到的最后一条，变了才滚到底
	console     bool
	consoleLast any
	consoleDone bool
	git         *gitState // 当前仓库，见 repos.go
	repos       repoSet
	ch          changesPage
	def         defSearch // 跳到定义的查找（definition.go）
	jumps       []jumpLoc // 跳走之前的位置，⌃- 依次回去（definition.go）
	forward     []jumpLoc // ⌃- 回去之前的位置，⌃⇧- 再往前
	navigating  bool      // 正在 ⌃- 或 ⌃⇧-，openDoc 不记历史
	jumpFrom    *jumpLoc  // 跳到定义的出发点，openDoc 记它而不是当前光标
}

// filesFor 返回工作区的文件标签，没有就新建，并恢复上次打开的文件和展开的目录。
// savedFilesView 仅在工作区存在已加载或 ui.json 持久化的标签时按需恢复内存标签列表，不触发目录树读取。
func (a *app) savedFilesView(w *workspace) *filesView {
	if w == nil {
		return nil
	}
	if v := a.files[w.ID]; v != nil && v.root == filepath.Clean(w.Path) {
		return v
	}
	saved := a.state.Files[w.ID]
	if len(saved.Open) == 0 && len(saved.Tabs) == 0 {
		return nil
	}
	return a.initFilesView(w, false)
}

func (a *app) filesFor(w *workspace) *filesView {
	return a.initFilesView(w, true)
}

func (a *app) initFilesView(w *workspace, loadDirs bool) *filesView {
	old := a.files[w.ID]
	if old != nil && old.root == filepath.Clean(w.Path) {
		if loadDirs && !old.dirsLoaded && old.tree != nil {
			old.dirsLoaded = true
			a.loadDirs(old, old.tree.SetExpanded(old.root, true))
		}
		return old
	}
	v := &filesView{wsID: w.ID, root: filepath.Clean(w.Path), tree: files.NewTree(w.Path), remote: a.remoteHost()}
	newGitStates(v)
	if a.files == nil {
		a.files = map[string]*filesView{}
	}
	a.files[w.ID] = v
	// 目录换了（在外面挪了地方，重新指定过）：打开的文档连同没保存的改动带过来
	if old != nil {
		old.cancelGitReads()
		a.carryDocs(w, old, v)
		if loadDirs {
			v.dirsLoaded = true
			a.loadDirs(v, v.tree.SetExpanded(v.root, true))
		}
		a.saveFilesState(v)
		return v
	}
	saved := a.state.Files[w.ID]
	for _, d := range saved.Expanded {
		if d == v.root || strings.HasPrefix(d, v.root+string(filepath.Separator)) {
			v.tree.SetExpanded(d, true)
		}
	}
	v.restoreDocs(saved)
	if v.cur == nil {
		for i := len(v.docs) - 1; i >= 0; i-- {
			if !v.docs[i].virtual() {
				v.cur = v.docs[i]
				break
			}
		}
	}
	if loadDirs {
		v.dirsLoaded = true
		a.loadDirs(v, v.tree.SetExpanded(v.root, true))
	}
	return v
}

func (v *filesView) restoreDocs(saved filesState) {
	tabs := saved.Tabs
	if len(tabs) == 0 {
		for _, p := range saved.Open {
			tabs = append(tabs, fileTabState{Path: p})
		}
	}
	byPath := make(map[string]*fileDoc)
	seen := make(map[string]bool)
	for _, t := range tabs {
		if link := persistableWebURL(t.WebURL); link != "" {
			d := newDormantWebDoc(t.Path, link, t.WebTitle)
			key := docKey(d)
			if seen[key] {
				continue
			}
			seen[key] = true
			v.docs = append(v.docs, d)
			continue
		}
		if t.Path == "" || t.View < 0 {
			continue
		}
		d := newFileDoc(t.Path)
		d.viewID = t.View
		key := docKey(d)
		if seen[key] {
			continue
		}
		seen[key] = true
		if first := byPath[t.Path]; first != nil {
			d = first.addView(t.View)
		} else {
			byPath[t.Path] = d
		}
		v.docs = append(v.docs, d)
		v.nextDocView = max(v.nextDocView, t.View)
		if t.Path == saved.Current && t.View == saved.CurrentView {
			v.cur = d
		}
	}
}

// carryDocs 把旧目录下打开的文档搬到新目录下（同一个文档对象，编辑器里没保存的改动不丢），
// 分栏里的标签跟着改名。diff、比较、日志依据旧目录的仓库状态，关掉；网页标签不在目录下，照旧。
func (a *app) carryDocs(w *workspace, old, v *filesView) {
	rename := map[string]string{}
	moved := make(map[*fileDocument]bool)
	type deadReturn struct {
		key, fallback string
	}
	var dropped []deadReturn
	v.nextDocView = old.nextDocView
	for _, d := range old.docs {
		switch {
		case d.web != nil, d.hist != nil:
		case d.virtual():
			dropped = append(dropped, deadReturn{key: docKey(d), fallback: d.returnKey})
			continue
		default:
			if rel, err := filepath.Rel(old.root, d.path); !moved[d.fileDocument] && err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				moved[d.fileDocument] = true
				from := docKeyPrefix + d.path
				d.cancelLoad()
				if d.video != nil {
					closeVideo(d)
					d.kind, d.img = docLoading, nil
				}
				for _, view := range d.documentViews() {
					closeHTMLPage(view)
				}
				d.path = filepath.Join(v.root, rel)
				d.baseVersion.Path = ""
				rename[from] = docKeyPrefix + d.path
				// 旧路径消失时轮询记下的"没了"不算数：新路径按打开时的磁盘戳比，只是挪了目录的文件戳不变
				d.seen, d.deleted = d.base, false
			}
			// 行号旁的改动标记和 Annotate 按旧仓库算的，重新取
			d.blame, d.headBuf, d.headFor = nil, nil, ""
		}
		v.docs = append(v.docs, d)
		if d == old.cur {
			v.cur = d
		}
	}
	if v.cur == nil && len(v.docs) > 0 {
		v.cur = v.docs[len(v.docs)-1]
	}
	for _, dir := range old.tree.Expansions() {
		if rel, err := filepath.Rel(old.root, dir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			v.tree.SetExpanded(filepath.Join(v.root, rel), true)
		}
	}
	if len(rename) > 0 {
		for _, d := range v.docs {
			if n, ok := rename[d.returnKey]; ok {
				d.returnKey = n
			}
		}
	}
	if len(dropped) > 0 {
		dropMap := make(map[string]string, len(dropped))
		for _, dr := range dropped {
			fb := dr.fallback
			if n, ok := rename[fb]; ok {
				fb = n
			}
			dropMap[dr.key] = fb
		}
		for _, dr := range dropped {
			cur := dropMap[dr.key]
			seen := map[string]bool{dr.key: true}
			for cur != "" {
				fb, ok := dropMap[cur]
				if !ok {
					break
				}
				if seen[cur] {
					cur = ""
					break
				}
				seen[cur] = true
				cur = fb
			}
			a.rewireTabReturn(w, dr.key, cur)
		}
	}
	if st, ok := a.layoutOf(w.ID); ok && len(rename) > 0 {
		st = st.clone()
		for _, l := range st.Root.leaves(nil) {
			for i, k := range l.Tabs {
				if n, ok := rename[k]; ok {
					l.Tabs[i] = n
				}
			}
			if n, ok := rename[l.Active]; ok {
				l.Active = n
			}
		}
		a.setLayout(w.ID, st)
	}
	if n, ok := rename[a.activeTerm[w.ID]]; ok {
		a.activeTerm[w.ID] = n
	}
}

// filesActive 报告工作区选中的是不是文件标签。
func (a *app) filesActive(w *workspace) bool {
	return w != nil && a.activeTerm[w.ID] == filesTabID
}

// showFiles 切到工作区的文件标签。
func (a *app) showFiles(w *workspace) *filesView {
	v := a.filesFor(w)
	if cur := a.activeTerm[w.ID]; cur != filesTabID {
		v.prevTerm = cur
		a.activeTerm[w.ID] = filesTabID
	}
	return v
}

// leaveFiles 从文件标签切回之前的终端；没有打开的终端时留在文件标签。
func (a *app) leaveFiles(w *workspace) {
	if w == nil {
		return
	}
	v := a.files[w.ID]
	if v != nil && v.prevTerm != "" && !isDocKey(v.prevTerm) && a.hasTabKey(w, v.prevTerm) {
		a.selectKey(w, v.prevTerm, true)
		return
	}
	open := a.openTerminals(w)
	if len(open) == 0 {
		return
	}
	if f := a.splitFocusTerm(w); f != "" {
		a.selectKey(w, f, true)
		return
	}
	a.selectKey(w, open[0].ID, true)
}

// saveFilesState 把打开的文件、网页标签和展开的目录记进 ui.json。
func (a *app) saveFilesState(v *filesView) {
	if v == nil || v.wsID == previewBoardID {
		return
	}
	var st filesState
	if v.tree != nil {
		st.Expanded = v.tree.Expansions()
	}
	hasCustomTabs := false
	seen := make(map[string]bool)
	for _, d := range v.docs {
		switch {
		case d.web != nil:
			if link := persistableWebURL(d.web.url); link != "" {
				st.Tabs = append(st.Tabs, fileTabState{
					Path:     d.path,
					WebURL:   link,
					WebTitle: d.web.title,
				})
				hasCustomTabs = true
			}
		case !d.virtual() && !d.ephemeral:
			st.Tabs = append(st.Tabs, fileTabState{Path: d.path, View: d.viewID})
			hasCustomTabs = hasCustomTabs || d.viewID != 0
			if !seen[d.path] {
				st.Open = append(st.Open, d.path)
				seen[d.path] = true
			}
		}
	}
	if !hasCustomTabs {
		st.Tabs = nil
	}
	if v.cur != nil && !v.cur.virtual() && !v.cur.ephemeral {
		st.Current, st.CurrentView = v.cur.path, v.cur.viewID
	}
	if a.state.Files == nil {
		a.state.Files = map[string]filesState{}
	}
	if len(st.Open) == 0 && len(st.Tabs) == 0 && len(st.Expanded) == 0 {
		delete(a.state.Files, v.wsID)
	} else {
		a.state.Files[v.wsID] = st
	}
	a.saveState()
}

// loadDirs 在后台读目录，读完放进树。
func (a *app) loadDirs(v *filesView, dirs []string) {
	if len(dirs) == 0 {
		return
	}
	r := a.request()
	if v.dirSeq == nil {
		v.dirSeq = map[string]uint64{}
	}
	seqs := make(map[string]uint64, len(dirs))
	for _, dir := range dirs {
		v.dirSeq[dir]++
		seqs[dir] = v.dirSeq[dir]
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 20*time.Second)
		out, err := r.readDirectories(ctx, dirs)
		cancel()
		r.updateScoped(func() {}, func() {
			if current := a.files[v.wsID]; current != nil && current != v {
				return
			}
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					a.err = errtext.Text(err)
					a.markDirty()
				}
				return
			}
			globalDirty := false
			dirChanged := false
			for _, item := range out {
				if v.dirSeq[item.Path] == seqs[item.Path] {
					if a.applyDirectory(v, item) {
						globalDirty = true
					} else {
						dirChanged = true
					}
				}
			}
			if globalDirty {
				a.markDirty()
			} else if dirChanged {
				a.markFilesDirty()
			}
		})
	}()
}

// toggleDir 展开或收起树上的目录。
func (a *app) toggleDir(v *filesView, dir string) {
	a.loadDirs(v, v.tree.SetExpanded(dir, !v.tree.Expanded(dir)))
	a.saveFilesState(v)
}

// reportListErr 把后台列文件的失败写进错误条。
func (a *app) reportListErr(v *filesView) {
	if v.listErr != nil {
		a.err = L().FilesListFailed(errtext.Text(v.listErr))
		v.listErr = nil
	}
}

// refreshList 在后台重列文件清单；force 为假时清单还新鲜就不列。done 在界面线程、清单就绪后调用。
// 正在列时不另起一遍，done 排到这一遍后面：清单本来就允许旧到 listMaxAge，这一遍是之后才开始的；
// 清单在列的过程中失效了（invalidateList）会马上重起一遍。force 且带 done 时照旧另起一遍。
func (a *app) refreshList(v *filesView, force bool, done func()) {
	stale := v.listRequest.app != nil && !v.listRequest.current()
	if stale {
		force = true
	}
	if !force && v.list != nil && time.Since(v.listAt) < listMaxAge {
		if done != nil {
			done()
		}
		return
	}
	if v.listing && !stale && !(force && (done != nil || a.remoteHost())) {
		if done != nil {
			v.listWait = append(v.listWait, done)
		}
		return
	}
	// 后台每帧来要的，失败后等一个周期再试；用户操作要的（带 done）照常重试
	if !force && done == nil && time.Since(v.listFailAt) < listMaxAge {
		return
	}
	if done != nil {
		v.listWait = append(v.listWait, done)
	}
	a.startList(v)
}

// startList 起一遍列文件。之前还没列完的那遍作废，排着的回调由这一遍交回。
func (a *app) startList(v *filesView) {
	r := a.request()
	v.listRequest = r
	single := a.projectSingleRepo(v)
	v.listGen++
	gen := v.listGen
	v.listing = true
	root := v.root
	var repos []string
	for _, g := range v.repos.list {
		repos = append(repos, g.repo)
		repos = append(repos, g.aliases...)
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 20*time.Second)
		l, err := r.listFiles(ctx, root, repos, single, false)
		cancel()
		// 严禁在后台 goroutine 读取 UI 线程的 a.quick.open；统一在主线程回调里按实际受影响域标记脏信号。
		a.updateScoped(func() {}, func() {
			if v.listGen != gen {
				return
			}
			v.listing = false
			if !r.current() || a.files[v.wsID] != nil && a.files[v.wsID] != v {
				v.listWait = nil
				if s := &v.search; s.request.app != nil && !s.request.current() {
					s.running = false
					if s.cancel != nil {
						s.cancel()
					}
				}
				a.markFilesDirty()
				return
			}
			if err != nil {
				v.listFailAt = time.Now()
				if !errors.Is(err, context.Canceled) {
					v.listErr = err
				}
			} else {
				v.list, v.listAt, v.listFailAt = l, time.Now(), time.Time{}
			}
			prevErr := a.err
			prevDefOpen := a.defPick.open
			// 失败了也交回去：等着的搜索、跳到定义拿上一份清单接着做，没有清单的收起「搜索中」，报错已经在错误条上
			wait := v.listWait
			v.listWait = nil
			for _, done := range wait {
				done()
			}
			// quick-open、defPick、错误条或列文件失败后写回的文档提示依赖主信号，其余场景仅刷文件面板域。
			if a.quick.open || a.defPick.open || a.defPick.open != prevDefOpen || a.err != prevErr || v.listErr != nil || (v.list == nil && len(wait) > 0) {
				a.markDirty()
			} else {
				a.markFilesDirty()
			}
		})
	}()
}

// invalidateList 让清单下次用到时重列（删了文件、目录）。正在列的那遍可能是删之前开始的，作废重起。
func (a *app) invalidateList(v *filesView) {
	v.listAt = time.Time{}
	if v.listing {
		a.startList(v)
	}
}

// openFile 打开文件并切过去，标签常驻；line 从 1 起，0 表示不跳行。
func (a *app) openFile(w *workspace, path string, line int, span [2]int) {
	a.openDocFrom(w, path, line, span, false, "")
}

// openFileFrom 打开文件并显式记录发起方标签键（如链接所在的终端或网页预览）。
func (a *app) openFileFrom(w *workspace, path string, line int, span [2]int, sourceKey string) {
	a.openDocFrom(w, path, line, span, false, sourceKey)
}

// previewFile 是文件树里的单击：用预览标签打开，换掉上一个还没常驻的预览标签。
func (a *app) previewFile(w *workspace, path string) {
	a.openDocFrom(w, path, 0, [2]int{}, true, "")
}

func (a *app) openDoc(w *workspace, path string, line int, span [2]int, preview bool) {
	a.openDocFrom(w, path, line, span, preview, "")
}

func (a *app) openDocFrom(w *workspace, path string, line int, span [2]int, preview bool, sourceKey string) {
	prev := a.resolveDocSource(w, sourceKey)
	v := a.showFiles(w)
	path = filepath.Clean(path)
	// 从哪来的都是跳转（⌘P、检索、链接卡片、改动列表、跳到定义）：记下出发的位置，⌃- 回去。
	// 跳到定义给了出发点（jumpFrom，⌘点击的位置）就记它：查找是异步的，这时光标可能已经不在那了
	if !v.navigating {
		loc, ok := v.here()
		if v.jumpFrom != nil {
			loc, ok = *v.jumpFrom, true
			v.jumpFrom = nil
		}
		if ok && (loc.path != path || line > 0 && loc.line != line) {
			v.pushJump(loc)
			v.forward = nil
		}
	}
	var d *fileDoc
	// 分了栏时只换掉焦点格里的预览标签：别的格里的留着，新的进焦点格
	inFocus := func(x *fileDoc) bool {
		return w.ID != a.selected || !a.splitShown() || a.colOf(docKey(x)) == a.pane
	}
	for _, x := range v.docs {
		if x.path != path {
			continue
		}
		if d == nil {
			d = x
		}
		if inFocus(x) {
			d = x
			break
		}
	}
	prevCur := v.cur
	replaceable := func(x *fileDoc) bool {
		return x.isPreview() && inFocus(x)
	}
	switch {
	case d != nil:
		// 已经开着的预览标签被正常打开（双击、跳转）就常驻
		d.transient = d.transient && preview
		a.clearParkedPreviewForKey(w, docKey(d))
		a.activateExistingTabInLayout(w, docKey(d))
		a.rememberTabReturn(w, docKey(d), prev)
	case preview && slices.ContainsFunc(v.docs, replaceable):
		i := slices.IndexFunc(v.docs, replaceable)
		oldDoc := v.docs[i]
		oldKey := docKey(oldDoc)
		inherited := oldDoc.returnKey
		a.clearParkedPreviewForKey(w, oldKey)
		oldDoc.releaseView()
		d = newFileDoc(path)
		d.transient = true
		newKey := docKey(d)
		// 分栏里原地换：被换掉的是这格唯一的标签时，先删旧的会把这格收掉、新的跑到别格
		a.renameColumnKey(w.ID, oldKey, newKey)
		a.renameDiscSubTabKey(w.ID, oldKey, newKey)
		v.docs[i] = d
		a.rewireTabReturn(w, oldKey, newKey)
		if prev == oldKey {
			a.rememberTabReturn(w, newKey, inherited)
		} else {
			a.rememberTabReturn(w, newKey, prev)
		}
	default:
		a.clearParkedPreviewForKey(w, "")
		d = newFileDoc(path)
		d.transient = preview
		if prev != docKey(d) {
			d.returnKey = prev
		}
		v.insertDoc(d)
	}
	if w.ID == a.selected {
		a.blurVisibleWebView(w, docKey(d))
	}
	if prevCur != nil && prevCur != d {
		a.autoSaveDocOnBlur(prevCur)
	}
	v.cur = d
	d.focus = true
	v.recent = slices.Insert(slices.DeleteFunc(v.recent, func(p string) bool { return p == path }), 0, path)
	v.recent = v.recent[:min(len(v.recent), 30)]
	if !a.remoteHost() && isHTML(path) {
		a.recordLocalHTMLHistoryVisit(path, htmlDocTitle(d), w)
	}
	if line > 0 {
		// 跳到某一行（检索结果、路径:行号）要看源码，Markdown 也切到编辑器
		d.gotoLine, d.gotoSpan, d.preview = line, span, false
		d.mdScroll.ScrollTo(0, 0) // 再切回预览时从头看，不回到跳行之前读到的地方
	}
	if v.root != "" && v.tree != nil && strings.HasPrefix(path, v.root+string(filepath.Separator)) {
		a.loadDirs(v, v.tree.Reveal(path))
	}
	a.attachDocToActiveDisc(w, docKey(d))
	a.saveFilesState(v)
}

func (d *fileDoc) cancelLoad() {
	d.cancelGitContent()
	d.loadSeq++
	if d.loadCancel != nil {
		d.loadCancel()
		d.loadCancel = nil
	}
	d.started = false
}

// loadDoc 在后台读文件，读完按类型放进文档。
func (a *app) loadDoc(d *fileDoc) {
	if d.save != nil {
		return
	}
	path, r := d.path, a.request()
	d.cancelLoad()
	ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
	d.loadCancel, d.started = cancel, true
	seq, base, baseVersion := d.loadSeq, d.base, d.baseVersion
	var version uint64
	if d.ed.Buffer != nil {
		version = d.ed.Buffer.Version()
	}
	finish := func(fn func()) {
		a.update(func() {
			if d.loadSeq != seq || d.path != path {
				return
			}
			d.started, d.loadCancel = false, nil
			if !r.current() || !d.base.Same(base) || !d.baseVersion.Same(baseVersion) || d.ed.Buffer != nil && d.ed.Buffer.Version() != version {
				return
			}
			fn()
		})
	}
	go func() {
		defer cancel()
		if !r.current() {
			finish(func() {})
			return
		}
		if isImagePath(path) {
			st, pi, anim, err := r.readDocImage(ctx, path)
			if err == nil && pi.Size.X*pi.Size.Y > imageBigPixels {
				// 原尺寸的图和缩放缓冲这时已经没人引用了，最终的位图留着
				debug.FreeOSMemory()
			}
			finish(func() {
				if err != nil && r.targetFiles() && d.kind == docImage {
					a.err = errtext.Text(err)
					return
				}
				d.base, d.seen = st, st
				if big, ok := err.(imageTooLarge); ok {
					d.kind, d.imgInfo = docTooLarge, imageInfo{w: big.w, h: big.h, bytes: st.Size}
					return
				}
				if err != nil {
					d.kind, d.err, d.errMsg = docError, errtext.Text(err), nil
					return
				}
				d.kind, d.anim = docImage, anim
				if anim != nil {
					d.img = anim.bm
				} else {
					d.img = ui.NewBitmap(pi.Img)
				}
				// 放大到超过原大时按像素块画，看得清每个像素
				d.img.Pixelated()
				d.imgInfo = imageInfo{w: pi.Size.X, h: pi.Size.Y, format: pi.Format, bytes: st.Size, alpha: !pi.Img.Opaque()}
			})
			return
		}
		if isVideoPath(path) {
			st, vp, err := r.readDocVideo(ctx, path)
			a.update(func() {
				adopted := false
				defer func() {
					if !adopted && vp != nil {
						vp.close()
					}
				}()
				if d.loadSeq != seq || d.path != path {
					return
				}
				d.started, d.loadCancel = false, nil
				if !r.current() || !d.base.Same(base) || !d.baseVersion.Same(baseVersion) || d.ed.Buffer != nil && d.ed.Buffer.Version() != version {
					return
				}
				if err != nil && r.targetFiles() && d.kind == docVideo {
					a.err = errtext.Text(err)
					return
				}
				closeVideo(d)
				d.base, d.seen, d.deleted = st, st, false
				switch {
				case errors.Is(err, errVideoTooLarge):
					d.kind, d.img, d.imgInfo = docTooLarge, nil, imageInfo{}
					return
				case errors.Is(err, media.ErrUnsupportedVideo):
					d.kind, d.img, d.err, d.errMsg = docError, nil, "", locales.Messages.FilesVideoUnsupported
					return
				case errors.Is(err, syscall.EISDIR):
					d.kind, d.img, d.err, d.errMsg = docError, nil, "", locales.Messages.FilesIsDirectory
					return
				case err != nil:
					d.kind, d.img = docError, nil
					d.err, d.errMsg = readError(err)
					return
				}
				d.kind, d.video, d.img, d.anim = docVideo, vp, vp.bm, nil
				d.imgInfo = imageInfo{w: vp.info.Size.X, h: vp.info.Size.Y, format: vp.info.Format, bytes: st.Size}
				adopted = true
			})
			return
		}
		c, diskVersion, err := r.readFile(ctx, path)
		finish(func() {
			if err != nil && d.kind == docText {
				a.err = errtext.Text(err)
				return
			}
			a.applyContent(d, c, err)
			if err == nil {
				d.baseVersion = diskVersion
			}
		})
	}()
}

// docImageMaxPixels 是文件标签预览的图片原尺寸上限：先按原尺寸整张解出来（约每像素 4 字节），再缩到 imageMaxPixels。
// 手机 4800 万、5000 万像素的照片照常预览，再大的不解码
const docImageMaxPixels = 50_000_000

// docImageMaxSide 是文件标签预览的图片任一边的上限：大图缩小（面积平均）的累加器是三行目标宽的 float64，
// 每行 32 字节 × 目标宽，极宽的图（4000 万×1 缩到约 3200 万×1）光这三行就要约 3 GB，像素数没超也一样
const docImageMaxSide = 50_000

// imageBigPixels 以上的原图算大图：缩小时用面积平均（CatmullRom 的中间缓冲是「缩后的宽 × 原图的高」每格 32 字节，
// 5000 万像素缩一半要 1.1 GB），解完、关掉标签后马上把内存还给系统（Go 不会很快还这么大的空闲内存，
// phys_footprint 会一直停在峰值附近）。以内的照旧用 CatmullRom
const imageBigPixels = 16_000_000

// imageTooLarge 是原尺寸超过 docImageMaxPixels 或任一边超过 docImageMaxSide、不预览的图片。
type imageTooLarge struct{ w, h int }

func (e imageTooLarge) Error() string { return fmt.Sprintf("image is %dx%d pixels", e.w, e.h) }

// decodeDocImage 解码文件标签里预览的图片；动图另外给出播放器，pi.Img 是它的第一帧。
// 先流式读文件头校验尺寸，超限时直接拒解而不把整份大文件读入 Go 堆；只有系统认得的格式照旧解码。
func decodeDocImage(path string) (media.PreviewImage, *animPlayer, error) {
	if f, err := os.Open(path); err == nil {
		cfg, _, cfgErr := image.DecodeConfig(f)
		f.Close()
		if cfgErr == nil && (cfg.Width*cfg.Height > docImageMaxPixels || cfg.Width > docImageMaxSide || cfg.Height > docImageMaxSide) {
			return media.PreviewImage{}, nil, imageTooLarge{cfg.Width, cfg.Height}
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return media.PreviewImage{}, nil, err
	}
	return decodeDocImageBytes(b)
}

func decodeDocImageBytes(b []byte) (media.PreviewImage, *animPlayer, error) {
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(b)); err == nil &&
		(cfg.Width*cfg.Height > docImageMaxPixels || cfg.Width > docImageMaxSide || cfg.Height > docImageMaxSide) {
		return media.PreviewImage{}, nil, imageTooLarge{cfg.Width, cfg.Height}
	}
	if anim, a, err := newAnimPlayer(b, 0); anim != nil && err == nil {
		return media.PreviewImage{Img: anim.cur, Size: a.Size, Format: a.Format}, anim, nil
	}
	pi, err := media.DecodeLargePreviewBytes(b, imageMaxPixels, imageBigPixels)
	return pi, nil, err
}

// applyContent 把读到的内容放进文档：第一次打开，或磁盘上变了、自己没有未保存的改动时重载。
func (a *app) applyContent(d *fileDoc, c files.Content, err error) {
	d.cancelAutoSave()
	closeVideo(d)
	d.baseVersion = files.Version{}
	d.base, d.seen, d.conflict, d.deleted = c.Stamp, c.Stamp, false, false
	switch {
	case err != nil:
		d.kind = docError
		d.err, d.errMsg = readError(err)
		d.liveBuf, d.liveDoc = nil, nil
		d.svgPic, d.svgParsed, d.svgErr, d.svgUnsup = nil, false, "", nil
		return
	case c.Kind == files.Binary:
		d.kind = docBinary
		d.liveBuf, d.liveDoc = nil, nil
		d.svgPic, d.svgParsed, d.svgErr, d.svgUnsup = nil, false, "", nil
		return
	case c.Kind == files.TooLarge:
		d.kind = docTooLarge
		d.liveBuf, d.liveDoc = nil, nil
		return
	case c.Kind == files.Directory:
		d.kind, d.err, d.errMsg = docError, "", locales.Messages.FilesIsDirectory
		d.liveBuf, d.liveDoc = nil, nil
		return
	}
	d.readOnly = c.ReadOnly
	if d.kind == docText && d.ed.Buffer != nil {
		// 重载：光标留在原来的行列上
		views := d.documentViews()
		positions := make([]editor.Pos, len(views))
		for i, view := range views {
			positions[i] = view.ed.CursorPos()
		}
		d.ed.Buffer.Reset(c.Text)
		d.resetLiveFromEditor()
		snap := d.ed.Buffer.Snapshot()
		for i, view := range views {
			pos := positions[i]
			pos.Line = min(pos.Line, snap.LineCount()-1)
			line := snap.Line(pos.Line)
			pos.Col = min(pos.Col, len(line))
			for pos.Col > 0 && pos.Col < len(line) && !utf8.RuneStart(line[pos.Col]) {
				pos.Col--
			}
			off := snap.Offset(pos)
			view.ed.ReadOnly = c.ReadOnly
			view.ed.Select(off, off)
		}
		d.modStale = true
		d.reportedMod = d.isModified()
		if !a.remoteHost() && isHTML(d.path) {
			a.updateLocalHTMLHistoryTitle(d.path, extractHTMLTitle(c.Text))
		}
		return
	}
	d.kind = docText
	buf := editor.NewBuffer(c.Text)
	buf.SetLanguage(editor.LanguageFor(d.path))
	for _, view := range d.documentViews() {
		view.ed = editor.State{Buffer: buf, ReadOnly: c.ReadOnly, Label: filepath.Base(d.path)}
		view.shown = 0
	}
	d.resetLiveFromEditor()
	d.modStale = true
	d.reportedMod = d.isModified()
	if !a.remoteHost() && isHTML(d.path) {
		a.updateLocalHTMLHistoryTitle(d.path, extractHTMLTitle(c.Text))
	}
}

// readError 是读文件失败时文件标签显示的报错：认得的两种给 Posse 自己的说明，其余经 errtext。
func readError(err error) (string, func(locales.Messages) string) {
	switch {
	case os.IsNotExist(err):
		return "", locales.Messages.FilesNotFound
	case os.IsPermission(err):
		return "", locales.Messages.FilesNoPermission
	}
	return errtext.Text(err), nil
}

// pollFiles 在后台 stat 看得见的目录和打开的文件，变了的重读，结果交回界面线程。
func (a *app) pollFiles(v *filesView) {
	a.pollFileChanges(v)
}

// diskChanged 处理轮询发现的磁盘变化：没有未保存的改动就重载，有就标出冲突，文件没了标出已删除。
func (a *app) diskChanged(d *fileDoc, st files.Stamp, c files.Content, err error) {
	if (d.kind == docImage || d.kind == docVideo) && !st.Missing {
		// 媒体下载成功才确认 seen；否则一次网络失败会让后续轮询永远跳过新版本。
		d.deleted = false
		a.loadDoc(d)
		return
	}
	d.seen = st
	for _, view := range d.documentViews() {
		invalidateHTMLDocument(view)
	}
	switch {
	case st.Missing:
		d.deleted = true
	case d.isModified():
		// 磁盘回到了打开时的样子（目录挪走又挪回来），不算冲突
		d.deleted, d.conflict = false, !st.Same(d.base)
	default:
		a.applyContent(d, c, err)
	}
}

// reloadDoc 放弃未保存的改动，按磁盘上的内容重载。
func (a *app) reloadDoc(d *fileDoc) {
	a.loadDoc(d)
}

// closeDoc 关闭文档，有未保存的改动时先问。
func (a *app) closeDoc(v *filesView, d *fileDoc) {
	a.closeDocs(v, []*fileDoc{d})
}

// closeDocs 关闭几个文档，其中有未保存改动的先一起问一次。
func (a *app) closeDocs(v *filesView, docs []*fileDoc) {
	a.closeDocsKeeping(v, docs, nil)
}

// closeDocsKeeping 同 closeDocs，但指定右键保留锚点文档 keep（「关闭其他」「关闭右侧」关闭激活标签时优先切回 keep，不跳回终端）。
func (a *app) closeDocsKeeping(v *filesView, docs []*fileDoc, keepDoc *fileDoc) {
	var dirty, lastViews []*fileDoc
	keep := make(map[*fileDocument]bool)
	for _, d := range v.docs {
		if !slices.Contains(docs, d) {
			keep[d.fileDocument] = true
		}
	}
	for _, d := range docs {
		if keep[d.fileDocument] {
			continue
		}
		keep[d.fileDocument] = true
		lastViews = append(lastViews, d)
		if d.needsSave() {
			dirty = append(dirty, d)
		}
	}
	drop := func() {
		a.dropDocsKeeping(v, docs, keepDoc)
	}
	if len(dirty) > 0 {
		if a.autoSaveEnabled() {
			r := a.request()
			a.autoSaveDocs(dirty, func() {
				if !r.hostBound() || !a.hasFilesView(v) {
					return
				}
				var openTargets []*fileDoc
				for _, d := range docs {
					if slices.Contains(v.docs, d) {
						openTargets = append(openTargets, d)
					}
				}
				if len(openTargets) == 0 {
					return
				}
				var remDirty []*fileDoc
				for _, d := range lastViews {
					if slices.Contains(v.docs, d) && d.needsSave() {
						remDirty = append(remDirty, d)
					}
				}
				if len(remDirty) == 0 {
					a.dropDocsKeeping(v, openTargets, keepDoc)
					a.markDirty()
					return
				}
				// 正在执行关窗自动保存或已弹出关窗确认框时，不得用标签级确认框覆盖关窗流程。
				if owner := a.windowOwner(); owner != nil && (owner.windowClosingAutoSave || (owner.displayed().unsaved != nil && owner.displayed().unsaved.windowClose)) {
					return
				}
				a.askUnsaved(remDirty, func() { a.dropDocsKeeping(v, openTargets, keepDoc) })
				a.unsaved.checkDocs = lastViews
			})
			return
		}
		a.askUnsaved(dirty, drop)
		a.unsaved.checkDocs = lastViews
		return
	}
	drop()
}

// insertDoc 把新开的文档插在当前文档后面（和编辑器一样）并选中它。
func (v *filesView) insertDoc(d *fileDoc) {
	i := len(v.docs)
	if j := slices.Index(v.docs, v.cur); j >= 0 {
		i = j + 1
	}
	v.docs = slices.Insert(v.docs, i, d)
	v.cur = d
}

// docReturnTarget 返回打开或切入标签前，工作区当前正在看的标签键（优先当前活动标签，否则回退当前终端）。
func (a *app) docReturnTarget(w *workspace) string {
	if w == nil {
		return ""
	}
	if k := a.currentKey(w); k != "" {
		return k
	}
	if cur := a.currentTerminal(w); cur != nil {
		return cur.ID
	}
	return ""
}

// resolveDocSource 在有明确发起方标签键且该标签仍在工作区中时使用它（分栏下同步把焦点格切到发起方所在格），
// 否则回退到工作区当前活动标签。
func (a *app) resolveDocSource(w *workspace, sourceKey string) string {
	if w != nil && sourceKey != "" && a.hasTabKey(w, sourceKey) {
		if w.ID == a.selected && a.splitShown() {
			if col := a.colOf(sourceKey); col >= 0 && col != a.pane {
				a.focusColumn(w, col, false)
			}
		}
		return sourceKey
	}
	return a.docReturnTarget(w)
}

// clearParkedPreviewForKey 在目标标签所在格（或当前焦点格）正被休眠预览覆盖时退出预览。
func (a *app) clearParkedPreviewForKey(w *workspace, key string) {
	if w == nil || w.ID != a.selected {
		return
	}
	targetCol := a.pane
	if key != "" {
		if col := a.colOf(key); col >= 0 {
			targetCol = col
		}
	}
	if a.parkedPreviewCol(w) == targetCol {
		a.clearParkedPreview()
	}
}

func (a *app) tabReturnKey(w *workspace, key string) string {
	if w == nil || key == "" || !isDocKey(key) {
		return ""
	}
	if d := a.docByKey(w, key); d != nil {
		return d.returnKey
	}
	return ""
}

func (a *app) setTabReturnKey(w *workspace, key, target string) {
	if w == nil || key == "" || !isDocKey(key) {
		return
	}
	if d := a.docByKey(w, key); d != nil {
		d.returnKey = target
	}
}

// tabReturnCycle 检查把 fromKey 的返回目标设为 targetKey 是否会沿已有返回链形成环。
func (a *app) tabReturnCycle(w *workspace, fromKey, targetKey string) bool {
	if w == nil || fromKey == "" || targetKey == "" {
		return false
	}
	seen := map[string]bool{fromKey: true}
	cur := targetKey
	for cur != "" {
		if seen[cur] {
			return true
		}
		seen[cur] = true
		cur = a.tabReturnKey(w, cur)
	}
	return false
}

// rewireTabReturn 在关闭或原地替换 deadKey 时，把指向它的其它文档标签的返回目标接续到 fallback，避免断链。
func (a *app) rewireTabReturn(w *workspace, deadKey, fallback string) {
	if w == nil || deadKey == "" {
		return
	}
	if v := a.files[w.ID]; v != nil {
		for _, d := range v.docs {
			if d.returnKey != deadKey {
				continue
			}
			self := docKey(d)
			if fallback == "" || fallback == self || a.tabReturnCycle(w, self, fallback) {
				d.returnKey = ""
			} else {
				d.returnKey = fallback
			}
		}
	}
}

// rememberTabReturn 记录切入文档标签 targetKey 前所在的标签键 prev；同分栏（或单独成格/未分栏）时更新。
// 若 prev 的返回链已指向 targetKey（例如父子标签间手动来回切），先把 targetKey 从原链摘出并接续其旧来源，再指向 prev。
func (a *app) rememberTabReturn(w *workspace, targetKey, prev string) {
	if w == nil || targetKey == "" || prev == "" || prev == targetKey {
		return
	}
	if !isDocKey(targetKey) {
		return
	}
	if a.docByKey(w, targetKey) == nil {
		return
	}
	// 按目标工作区自身的分栏布局判断，避免后台工作区复用标签时误读前台工作区的 splitShown/cols。
	if st, ok := a.layoutOf(w.ID); ok {
		var leafT, leafP *paneNode
		for _, l := range st.Root.leaves(nil) {
			if slices.Contains(l.Tabs, targetKey) {
				leafT = l
			}
			if slices.Contains(l.Tabs, prev) {
				leafP = l
			}
		}
		if leafT != nil && leafP != nil && leafT != leafP {
			keys := a.tabKeys(w)
			for _, k := range leafT.Tabs {
				if k != targetKey && slices.Contains(keys, k) {
					return
				}
			}
		}
	}
	if a.tabReturnCycle(w, targetKey, prev) {
		a.rewireTabReturn(w, targetKey, a.tabReturnKey(w, targetKey))
	}
	a.setTabReturnKey(w, targetKey, prev)
}

// resolveClosingReturn 解析正在关闭的文档/群聊标签 startKey 的最终返回键，跳过同批也在关闭集合里的中间标签。
func (a *app) resolveClosingReturn(w *workspace, startKey string, closingKeys map[string]bool) string {
	if w == nil || startKey == "" {
		return ""
	}
	cur := a.tabReturnKey(w, startKey)
	seen := map[string]bool{startKey: true}
	for cur != "" && closingKeys[cur] {
		if seen[cur] {
			return ""
		}
		seen[cur] = true
		cur = a.tabReturnKey(w, cur)
	}
	return cur
}

func (a *app) dropDoc(v *filesView, d *fileDoc) {
	a.dropDocs(v, []*fileDoc{d})
}

func (a *app) dropDocs(v *filesView, docs []*fileDoc) {
	a.dropDocsKeeping(v, docs, nil)
}

func (a *app) dropDocsKeeping(v *filesView, docs []*fileDoc, keep *fileDoc) {
	if v == nil || len(docs) == 0 {
		return
	}
	var targets []*fileDoc
	closing := make(map[*fileDoc]bool, len(docs))
	closingKeys := make(map[string]bool, len(docs))
	for _, d := range docs {
		if d == nil || closing[d] || !slices.Contains(v.docs, d) {
			continue
		}
		closing[d] = true
		closingKeys[docKey(d)] = true
		targets = append(targets, d)
	}
	if len(targets) == 0 {
		return
	}
	w := a.workspace(v.wsID)
	origCur := v.cur
	origIdx := slices.Index(v.docs, origCur)
	origActive := w != nil && a.filesActive(w) && origCur != nil
	closingCur := origActive && closing[origCur]
	// 指定了保留锚点（关闭其他/关闭右侧）且锚点仍在工作区时，优先切到锚点不沿返回链跳离文件区；
	// 否则在关闭操作开始时原本激活的文档标签，解析其返回链（跳过同批关闭的中间标签）。
	origReturn := ""
	if closingCur {
		if keep != nil && !closing[keep] && slices.Contains(v.docs, keep) {
			origReturn = docKey(keep)
		} else {
			origReturn = a.resolveClosingReturn(w, docKey(origCur), closingKeys)
		}
	}
	for _, d := range targets {
		// followDoc 只用来看当前标签换了没有：最后一个文件关掉后它不再更新，会一直拽着关掉的文档（大图的位图上百 MB）
		if v.repos.followDoc == d {
			v.repos.followDoc = nil
		}
		if len(d.documentViews()) == 1 && d.imgInfo.w*d.imgInfo.h > imageBigPixels && d.img != nil {
			// 等这一帧画完、不再引用它的位图，再把内存还给系统
			time.AfterFunc(time.Second, debug.FreeOSMemory)
		}
	}
	removeDocs := func() {
		for _, d := range targets {
			deadKey := docKey(d)
			fallback := d.returnKey
			if idx := slices.Index(v.docs, d); idx >= 0 {
				v.docs = slices.Delete(v.docs, idx, idx+1)
			}
			if w != nil {
				a.rewireTabReturn(w, deadKey, fallback)
			}
			d.releaseView()
		}
	}
	// 分了栏：整批从分栏里拿掉并只切一次目标（优先同格里的来源或挨着的标签），不因逐个删除临时激活后台网页。
	if w != nil {
		if _, ok := a.layoutOf(w.ID); ok {
			origKey := ""
			if closingCur {
				origKey = docKey(origCur)
			}
			found := a.dropColumnKeysWithReturn(w, closingKeys, origKey, origReturn)
			removeDocs()
			if v.cur != nil && closing[v.cur] {
				v.cur = nil
				if !found && closingCur && origReturn != "" && a.hasTabKey(w, origReturn) {
					a.selectKey(w, origReturn, true)
				}
				// 切回终端后若仍有其他打开的文件（含其他分栏可见文件），回填 v.cur 以保持 ui.json 的 Current 与文件树高亮有效。
				if v.cur == nil && len(v.docs) > 0 {
					if st, ok := a.layoutOf(w.ID); ok {
						for _, l := range st.Root.leaves(nil) {
							if d := a.docByKey(w, l.Active); d != nil {
								v.cur = d
								break
							}
						}
					}
					if v.cur == nil {
						v.cur = v.docs[min(max(origIdx, 0), len(v.docs)-1)]
					}
				}
			}
			a.saveFilesState(v)
			return
		}
	}
	removeDocs()
	if closingCur && origReturn != "" && a.hasTabKey(w, origReturn) {
		if isDocKey(origReturn) {
			a.selectKey(w, origReturn, true)
		} else {
			v.cur = nil
			if len(v.docs) > 0 {
				v.cur = v.docs[min(max(origIdx, 0), len(v.docs)-1)]
			}
			a.saveFilesState(v)
			a.selectKey(w, origReturn, true)
		}
		return
	}
	if origCur != nil && closing[origCur] {
		v.cur = nil
		if len(v.docs) > 0 {
			v.cur = v.docs[min(max(origIdx, 0), len(v.docs)-1)]
			if closingCur {
				v.cur.focus = true
			}
		}
	}
	a.saveFilesState(v)
	// 临时预览的最后一个文件关了，自动退出临时预览板回到原工作区
	if len(v.docs) == 0 && v.wsID == previewBoardID && a.selected == previewBoardID {
		a.closeBoard()
		return
	}
	// 最后一个文件关了，文件标签也就不显示了，切回之前的终端
	if len(v.docs) == 0 && a.filesActive(w) {
		a.leaveFiles(w)
	}
}

// dirtyDocs 是所有工作区及临时预览里有未保存改动的文档。
func (a *app) dirtyDocs() []*fileDoc {
	var out []*fileDoc
	seen := make(map[*fileDocument]bool)
	collect := func(v *filesView) {
		if v == nil {
			return
		}
		for _, d := range v.docs {
			if d.needsSave() && !seen[d.fileDocument] {
				out = append(out, d)
				seen[d.fileDocument] = true
			}
		}
	}
	for _, v := range a.files {
		collect(v)
	}
	collect(a.preview)
	return out
}

// askUnsaved 问要不要保存 docs 里的改动：保存（全部成功才继续）、不保存、取消。then 在继续时调用。
func (a *app) askUnsaved(docs []*fileDoc, then func()) {
	a.unsavedSeq++
	u := &unsavedAsk{docs: slices.Clone(docs), then: then, requests: make(map[*fileDoc]appRequest), seq: a.unsavedSeq}
	for _, d := range docs {
		if owner := a.documentOwner(d); owner != nil {
			u.requests[d] = owner.request()
		}
	}
	a.unsaved = u
	a.markDirty()
}

type unsavedAsk struct {
	docs        []*fileDoc
	then        func()
	requests    map[*fileDoc]appRequest
	windowClose bool
	seq         uint64
	checkDocs   []*fileDoc
}

func (a *app) saveUnsaved(m locales.Messages, u *unsavedAsk, done func(bool)) {
	ok := true
	var next func(int)
	next = func(i int) {
		if a.unsavedSeq != u.seq {
			saveDone(done, false)
			return
		}
		if i == len(u.docs) {
			// 后面的文件保存时，前面的文件仍可继续编辑。
			for _, d := range u.docs {
				r, found := u.requests[d]
				ok = ok && found && r.bound() && !d.needsSave()
			}
			for _, d := range u.checkDocs {
				ok = ok && !d.needsSave()
			}
			if u.windowClose && len(a.allDirtyDocs()) != 0 {
				ok = false
			}
			saveDone(done, ok)
			return
		}
		d := u.docs[i]
		r, found := u.requests[d]
		if !found {
			a.err = errtext.Text(rpc.Errorf(rpc.CodeReadOnly, "desktop control is no longer held"))
			ok = false
			next(i + 1)
			return
		}
		r.saveDoc(m, d, func(saved bool) {
			if !saved {
				a.err = r.app.err
				saveDone(done, false)
				return
			}
			next(i + 1)
		})
	}
	next(0)
}

// unsavedDialog 画 askUnsaved 的对话框。
func (a *app) unsavedDialog() {
	if a.unsaved == nil {
		return
	}
	openSig := ui.NewSignal(true)
	ui.Watch(openSig.Get, func(open, _ bool) {
		if !open && a.unsaved != nil {
			// 点外面或按 Esc
			a.unsaved = nil
			a.windowOwner().quitting.Store(false)
			a.markDirty()
		}
	})
	ui.Dialog(openSig, func(_ ui.Element) {
		u := a.unsaved
		if u == nil {
			return
		}
		ui.Column().Style(style.Width(360), style.Gap(8)).Children(func() {
			m := L()
			title := m.FilesUnsavedTitle(u.docs[0].name(m))
			if len(u.docs) > 1 {
				title = m.FilesUnsavedTitleMany(len(u.docs))
			}
			titleText(title, fsTitle)
			body := m.FilesUnsavedBody()
			if len(u.docs) > 1 {
				var names []string
				for _, d := range u.docs {
					names = append(names, d.name(m))
				}
				body = m.FilesUnsavedBodyMany(strings.Join(names, m.FilesListSeparator()))
			}
			ui.Text(body).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			ui.Row().Style(style.Gap(8), style.Padding(8, 0, 0, 0)).Children(func() {
				pressable(textButton(m.FilesDontSave())).OnClick(func() {
					a.unsaved = nil
					openSig.Set(false)
					u.then()
					a.markDirty()
				})
				ui.Spacer()
				pressable(textButton(m.CommonCancel())).OnClick(func() {
					a.unsaved = nil
					openSig.Set(false)
					a.windowOwner().quitting.Store(false)
					a.markDirty()
				})
				pressable(accentButton(m.CommonSave())).OnClick(func() {
					a.unsaved = nil
					openSig.Set(false)
					a.saveUnsaved(m, u, func(saved bool) {
						if a.unsavedSeq != u.seq {
							return
						}
						if saved {
							u.then()
						} else {
							a.windowOwner().quitting.Store(false)
						}
					})
					a.markDirty()
				})
			})
		})
	})
}

// update 把 fn 交给界面线程执行。测试里没有窗口，先排着，下一帧开头执行（runPending）。
func (a *app) update(fn func()) {
	a.updateWith(a.markDirty, true, fn)
}

// updateScoped 在主线程执行 fn 后仅推进指定细粒度信号，不唤醒独立设置/角色窗重绘。
func (a *app) updateScoped(mark func(), fn func()) {
	a.updateWith(mark, false, fn)
}

func (a *app) updateWith(mark func(), notifyAux bool, fn func()) {
	if a.win != nil {
		owner := a.windowOwner()
		a.win.Update(func() {
			fn()
			if mark != nil {
				mark()
			}
			if notifyAux && owner != nil {
				if owner.settings.win != nil {
					owner.settings.win.Invalidate()
				}
				if owner.rolesWin.win != nil {
					owner.rolesWin.win.Invalidate()
				}
			}
		})
		return
	}
	a.pendingMu.Lock()
	a.pending = append(a.pending, func() {
		fn()
		if mark != nil {
			mark()
		}
	})
	a.pendingMu.Unlock()
	if c := a.sigs.postCtx.Load(); c != nil {
		c.Post(a.runPending)
	}
}

func (a *app) runPending() {
	// 正在执行外层 reactive 构建且已有窗口 Post 上下文时，不要在构建中途截胡 pending：
	// 回调里的 markDirty 会落在正在运行的 Effect 内而被忽略，导致同帧前序兄弟视图停在旧态；
	// 留给 a.update 已排入的 c.Post(a.runPending) 在帧前安全消费。
	if a.sigs.inBuild > 0 && a.sigs.postCtx.Load() != nil {
		return
	}
	a.pendingMu.Lock()
	fns := a.pending
	a.pending = nil
	a.pendingMu.Unlock()
	if len(fns) == 0 {
		return
	}
	for _, fn := range fns {
		fn()
	}
}

// watchClose 拦住有未保存改动时的关窗口和退出（退出会先关窗口，同一个钩子就够了）。
func (a *app) watchClose() {
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { a.quitting.Store(true) })
	a.win.OnClose(func(e *mygo.CloseEvent) {
		if a.closeOK.Load() || a.dirtyCount.Load() == 0 {
			return
		}
		e.PreventDefault()
		a.win.Update(a.handleWindowCloseDirty)
	})
}

// handleWindowCloseDirty 处理关窗口或退出时仍有未保存文档的场景：
// 开启自动保存时先静默落盘，全部成功后直接关闭；若有冲突、删除或保存失败则回退到确认对话框。
func (a *app) handleWindowCloseDirty() {
	docs := a.allDirtyDocs()
	if len(docs) == 0 {
		a.finishClose()
		return
	}
	ask := func(rem []*fileDoc) {
		shown := a.displayed()
		shown.askUnsaved(rem, a.finishClose)
		shown.unsaved.windowClose = true
		shown.markDirty()
	}
	if a.autoSaveEnabled() {
		a.closeAutoSaveSeq++
		seq := a.closeAutoSaveSeq
		a.windowClosingAutoSave = true
		a.autoSaveDocs(docs, func() {
			if a.closeAutoSaveSeq != seq {
				return
			}
			a.windowClosingAutoSave = false
			if a.closeOK.Load() {
				return
			}
			rem := a.allDirtyDocs()
			if len(rem) == 0 {
				a.finishClose()
				return
			}
			ask(rem)
		})
		return
	}
	ask(docs)
}

// finishClose 在用户处理完未保存的改动后，接着关窗口或退出。
func (a *app) finishClose() {
	a.closeOK.Store(true)
	if a.quitting.Load() {
		mygo.App.Quit()
		return
	}
	if a.win != nil {
		a.win.Close()
	}
}

// relInside 是 path 相对 root 的路径；不在 root 下（别的工作区、工作区外的文件）时 ok 为 false。
func relInside(root, path string) (rel string, ok bool) {
	if root == "" {
		return "", false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

func inDir(path, dir string) bool {
	dir = filepath.Clean(dir)
	return strings.HasPrefix(filepath.Clean(path), dir+string(filepath.Separator))
}

// startSearch 按 v.search.query 检索，delay 后开始（输入时防抖）。
func (a *app) startSearch(v *filesView, delay time.Duration) {
	s := &v.search
	r := a.request()
	s.request = r
	s.gen++
	gen := s.gen
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	if strings.TrimSpace(s.query.Text) == "" {
		s.hits, s.rows, s.truncated, s.err, s.running = nil, nil, false, "", false
		return
	}
	if a.remoteHost() {
		a.startTargetSearch(v, delay)
		return
	}
	if _, err := s.query.Compile(); err != nil {
		s.hits, s.rows, s.running, s.err, s.badRegex = nil, nil, false, err.Error(), true
		return
	}
	s.running, s.err, s.badRegex = true, "", false
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	q := s.query
	time.AfterFunc(delay, func() {
		a.updateScoped(a.markFilesDirty, func() {
			if s.gen != gen {
				return
			}
			if !r.current() {
				s.running = false
				cancel()
				return
			}
			a.refreshList(v, false, func() {
				if s.gen != gen {
					return
				}
				if !r.current() {
					s.running = false
					cancel()
					return
				}
				// 有未保存改动的文件搜编辑器里的内容
				overlay := editorOverlay(v)
				s.hits, s.rows, s.truncated = nil, nil, false
				l := v.list
				go func() {
					var err error
					// 限定的目录不在清单里（被 git 忽略、遍历时跳过的依赖目录）时现列一遍那个目录
					l, err = files.ScopedList(ctx, l, q.Dir)
					trunc := false
					if err == nil {
						trunc, err = files.Search(ctx, l, q, overlay, func(hs []files.Hit) {
							a.updateScoped(a.markFilesDirty, func() {
								if s.gen == gen && r.current() {
									s.hits = append(s.hits, hs...)
									s.rows = searchRows(s.hits)
								}
							})
						})
					}
					a.updateScoped(a.markFilesDirty, func() {
						if s.gen != gen {
							return
						}
						s.running = false
						if !r.current() {
							return
						}
						s.truncated = trunc
						if err != nil && ctx.Err() == nil {
							s.err = errtext.Text(err)
						}
					})
				}()
			})
		})
	})
}

// searchRows 把命中按文件分组成列表的行：每个文件先一行文件名。
func searchRows(hits []files.Hit) []searchRow {
	rows := make([]searchRow, 0, len(hits)+len(hits)/4)
	head := -1
	for i, h := range hits {
		if i == 0 || hits[i-1].Path != h.Path {
			rows = append(rows, searchRow{hit: i, header: true})
			head = len(rows) - 1
		}
		rows[head].count++
		rows = append(rows, searchRow{hit: i})
	}
	return rows
}

// pruneFiles 去掉已经不在的工作区的文件标签、群聊标签与返回链；有未保存改动的留着，免得改动丢掉。
func (a *app) pruneFiles() {
	for id, v := range a.files {
		if a.workspace(id) != nil {
			continue
		}
		if !slices.ContainsFunc(v.docs, (*fileDoc).needsSave) {
			for _, d := range v.docs {
				d.releaseView()
			}
			v.cancelGitReads()
			delete(a.files, id)
		}
	}
	if len(a.workspaces) > 0 && len(a.state.Files) > 0 {
		pruned := false
		for id := range a.state.Files {
			if a.workspace(id) == nil && a.files[id] == nil {
				delete(a.state.Files, id)
				pruned = true
			}
		}
		if pruned {
			a.saveState()
		}
	}
}
