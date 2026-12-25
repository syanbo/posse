//go:build darwin && !ios

package darwin

import (
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/transfer"
)

// Posse：支持 macOS NSFilePromiseReceiver 异步文件承诺拖入（如系统截图浮窗、Photos、Mail 附件）。
// 这类拖放剪贴板项没有 public.file-url，只携带文件承诺类型；需要通过 NSFilePromiseReceiver
// 异步写入专用临时目录后，再切回主线程投递 DataDrop/OnFileDrop。

const (
	dropPromiseSubdir         = "posse-drop-promise"
	defaultDropPromiseAge     = 24 * time.Hour
	defaultDropPromiseFiles   = 200
	defaultDropPromiseBytes   = 512 << 20 // 512 MiB
	defaultDropPromiseDirs    = 64
	defaultDropPromiseTimeout = 60 * time.Second
)

var (
	// 可在单测中覆写的超时、日志与 AppKit 接收钩子。
	dropPromiseTimeout       = defaultDropPromiseTimeout
	dropPromiseLogf          = log.Printf
	receivePromisedFilesHook = receivePromisedFilesObjC

	dropPromiseCleanupOnce sync.Once
	defaultPromiseStore    = newPromiseStore(
		filepath.Join(os.TempDir(), dropPromiseSubdir),
		defaultDropPromiseAge,
		defaultDropPromiseFiles,
		defaultDropPromiseBytes,
		defaultDropPromiseDirs,
	)
)

// promiseTypes 返回 NSFilePromiseReceiver.readableDraggedTypes 集合（缓存一次）。
var promiseTypes = sync.OnceValue(func() map[string]bool {
	m := map[string]bool{}
	if !hasClass("NSFilePromiseReceiver") {
		return m
	}
	withPool(func() {
		for _, t := range arrayItems(send(class("NSFilePromiseReceiver"), "readableDraggedTypes")) {
			if name := sanitizeUTF8(goString(t)); name != "" {
				m[name] = true
			}
		}
	})
	return m
})

// surfaceDropTypes 根据接受的格式构建去重后的 macOS 拖放注册类型列表。
// 仅在包含 FileList 时附加 NSFilenamesPboardType 与 NSFilePromiseReceiver.readableDraggedTypes，
// 不影响普通 Finder 文件拖入、进程内标签拖动与网页内拖放。
func surfaceDropTypes(formats []transfer.Format) []string {
	var out []string
	add := func(name string) {
		if name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	for _, f := range formats {
		add(macType(f))
	}
	if slices.Contains(formats, transfer.PNG) {
		add(utTIFF)
	}
	if slices.Contains(formats, transfer.URIList) {
		add("public.url")
	}
	if slices.Contains(formats, transfer.FileList) {
		add("NSFilenamesPboardType")
		var ptypes []string
		for name := range promiseTypes() {
			ptypes = append(ptypes, name)
		}
		slices.Sort(ptypes)
		for _, name := range ptypes {
			add(name)
		}
	}
	return out
}

// registerSurfaceDropTypes 将去重后的类型注册到 NSView。
func registerSurfaceDropTypes(view id, formats []transfer.Format) {
	names := surfaceDropTypes(formats)
	types := make([]id, 0, len(names))
	for _, name := range names {
		types = append(types, nsString(name))
	}
	send(view, "registerForDraggedTypes:", uintptr(nsArray(types...)))
}

// isRealFileType 判断是否为可直接同步读取路径的真实文件剪贴板类型。
func isRealFileType(name string) bool {
	return name == "public.file-url" || name == "NSFilenamesPboardType" || name == "dev.mygo.file-list"
}

// promiseItemTypes 检查单个剪贴板项的类型列表：
// hasPromise 表示携带文件承诺类型；promiseOnly 表示携带文件承诺且没有真实文件 URL。
func promiseItemTypes(types []string, known map[string]bool) (hasPromise, promiseOnly bool) {
	hasReal := false
	for _, name := range types {
		if isRealFileType(name) {
			hasReal = true
		}
		if known[name] {
			hasPromise = true
		}
	}
	return hasPromise, hasPromise && !hasReal
}

// promiseItem 检查单个 NSPasteboardItem 是否携带文件承诺，以及是否仅为承诺（无真实文件 URL）。
func promiseItem(item id) (hasPromise, promiseOnly bool) {
	if item == 0 {
		return false, false
	}
	raw := arrayItems(send(item, "types"))
	names := make([]string, 0, len(raw))
	for _, t := range raw {
		if name := sanitizeUTF8(goString(t)); name != "" {
			names = append(names, name)
		}
	}
	return promiseItemTypes(names, promiseTypes())
}

// startDropPromiseCleanupOnce 在首个表面创建时后台触发一次启动过期清理。
func startDropPromiseCleanupOnce() {
	dropPromiseCleanupOnce.Do(func() {
		go defaultPromiseStore.prune(time.Now(), "")
	})
}

// promiseStore 管理专用临时目录（posse-drop-promise）的分配、过期清理与容量/文件数上限。
type promiseStore struct {
	baseDir  string
	maxAge   time.Duration
	maxFiles int
	maxBytes int64
	maxDirs  int
	now      func() time.Time

	mu     sync.Mutex
	active map[string]struct{}
}

func newPromiseStore(baseDir string, maxAge time.Duration, maxFiles int, maxBytes int64, maxDirs int) *promiseStore {
	return &promiseStore{
		baseDir:  baseDir,
		maxAge:   maxAge,
		maxFiles: maxFiles,
		maxBytes: maxBytes,
		maxDirs:  maxDirs,
		now:      time.Now,
		active:   map[string]struct{}{},
	}
}

type promiseDirStat struct {
	path    string
	modTime time.Time
	files   int
	bytes   int64
}

func (ps *promiseStore) currentNow() time.Time {
	if ps.now != nil {
		return ps.now()
	}
	return time.Now()
}

// acquireDir 先清理过期和超限目录，再分配一个新的受保护落盘子目录。
func (ps *promiseStore) acquireDir() (string, func(), error) {
	if err := os.MkdirAll(ps.baseDir, 0o700); err != nil {
		return "", nil, err
	}
	// 为即将新建的目录预留 1 个目录名额。
	ps.pruneWithReserve(ps.currentNow(), "", 1)

	ps.mu.Lock()
	dir, err := os.MkdirTemp(ps.baseDir, "drop-*")
	if err != nil {
		ps.mu.Unlock()
		return "", nil, err
	}
	key := cleanPathKey(dir)
	ps.active[key] = struct{}{}
	ps.mu.Unlock()

	var once sync.Once
	releaseActive := func() {
		once.Do(func() {
			ps.mu.Lock()
			delete(ps.active, key)
			ps.mu.Unlock()
		})
	}
	return dir, releaseActive, nil
}

// removeDir 取消目录的 active 保护并删除目录及半成品文件。
func (ps *promiseStore) removeDir(dir string) {
	if dir == "" {
		return
	}
	key := cleanPathKey(dir)
	ps.mu.Lock()
	delete(ps.active, key)
	ps.mu.Unlock()
	_ = os.RemoveAll(dir)
}

// prune 清理超过 maxAge 的旧目录，并在超容量或超文件数上限时按最旧优先淘汰非活跃目录。
// keepDir（非空）在本次清理中受到保护，用于避免刚投递完成的目录被误删。
func (ps *promiseStore) prune(now time.Time, keepDir string) {
	ps.pruneWithReserve(now, keepDir, 0)
}

func (ps *promiseStore) pruneWithReserve(now time.Time, keepDir string, reserveDirs int) {
	entries, err := os.ReadDir(ps.baseDir)
	if err != nil {
		return
	}

	keepKey := ""
	if keepDir != "" {
		keepKey = cleanPathKey(keepDir)
	}

	ps.mu.Lock()
	activeSnap := make(map[string]struct{}, len(ps.active))
	for k := range ps.active {
		activeSnap[k] = struct{}{}
	}
	ps.mu.Unlock()

	var (
		evictable  []promiseDirStat
		totalFiles int
		totalBytes int64
		totalDirs  int
	)

	for _, ent := range entries {
		full := filepath.Join(ps.baseDir, ent.Name())
		key := cleanPathKey(full)
		stat := measurePromiseEntry(full, ent)
		_, isActive := activeSnap[key]
		isKept := keepKey != "" && key == keepKey

		if !isActive && !isKept && ps.maxAge > 0 && now.Sub(stat.modTime) > ps.maxAge {
			_ = os.RemoveAll(full)
			continue
		}

		totalFiles += stat.files
		totalBytes += stat.bytes
		totalDirs++
		if !isActive && !isKept {
			evictable = append(evictable, stat)
		}
	}

	// 按修改时间从旧到新排序，淘汰最旧的非活跃目录直到满足容量、文件数与目录数上限。
	slices.SortFunc(evictable, func(a, b promiseDirStat) int {
		if a.modTime.Before(b.modTime) {
			return -1
		}
		if a.modTime.After(b.modTime) {
			return 1
		}
		return strings.Compare(a.path, b.path)
	})

	maxDirsAllowed := ps.maxDirs
	if maxDirsAllowed > 0 && reserveDirs > 0 {
		maxDirsAllowed = max(0, maxDirsAllowed-reserveDirs)
	}

	for _, st := range evictable {
		overBytes := ps.maxBytes > 0 && totalBytes > ps.maxBytes
		overFiles := ps.maxFiles > 0 && totalFiles > ps.maxFiles
		overDirs := ps.maxDirs > 0 && totalDirs > maxDirsAllowed
		if !overBytes && !overFiles && !overDirs {
			break
		}
		if err := os.RemoveAll(st.path); err == nil {
			totalBytes -= st.bytes
			totalFiles -= st.files
			totalDirs--
		}
	}
}

// measurePromiseEntry 统计单个批次目录（或散落文件）的文件数、字节数与最新修改时间。
func measurePromiseEntry(full string, ent os.DirEntry) promiseDirStat {
	st := promiseDirStat{path: full}
	info, err := ent.Info()
	if err != nil {
		return st
	}
	st.modTime = info.ModTime()
	if !ent.IsDir() {
		if info.Mode().IsRegular() {
			st.files = 1
			st.bytes = info.Size()
		}
		return st
	}
	_ = filepath.WalkDir(full, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if fi.ModTime().After(st.modTime) {
			st.modTime = fi.ModTime()
		}
		if fi.Mode().IsRegular() {
			st.files++
			st.bytes += fi.Size()
		}
		return nil
	})
	return st
}

func cleanPathKey(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(p)
}

// isPathWithinDir 判断 path 是否位于 dir 目录内部（处理 macOS /var -> /private/var 符号链接）。
func isPathWithinDir(dir, path string) bool {
	if dir == "" || path == "" {
		return false
	}
	base := cleanPathKey(dir)
	target := cleanPathKey(path)
	if target == filepath.Clean(path) {
		// 文件刚被删除或尚未解析时，尝试解析其父目录以对齐 /private/var。
		parent := cleanPathKey(filepath.Dir(path))
		target = filepath.Join(parent, filepath.Base(path))
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// promiseDropTask 跟踪一次异步文件承诺拖入的完整生命周期（收集、超时、窗口关闭取消与主线程投递）。
type promiseDropTask struct {
	s       *surface
	store   *promiseStore
	dir     string
	relDir  func()
	post    func(func())
	timeout time.Duration

	mu          sync.Mutex
	expect      []int
	expectFixed []bool
	seen        []int
	files       map[int][]string
	starting    bool
	finished    bool
	canceled    bool
	timedOut    bool
	timer       *time.Timer
	onCancel    func()
	onRelease   func()
	onFinish    func(files map[int][]string, timedOut bool)
}

func newPromiseDropTask(
	s *surface,
	store *promiseStore,
	dir string,
	relDir func(),
	count int,
	timeout time.Duration,
	post func(func()),
	onCancel func(),
	onRelease func(),
	onFinish func(files map[int][]string, timedOut bool),
) *promiseDropTask {
	expect := make([]int, count)
	for i := range expect {
		expect[i] = 1
	}
	t := &promiseDropTask{
		s:           s,
		store:       store,
		dir:         dir,
		relDir:      relDir,
		post:        post,
		timeout:     timeout,
		expect:      expect,
		expectFixed: make([]bool, count),
		seen:        make([]int, count),
		files:       map[int][]string{},
		starting:    true,
		onCancel:    onCancel,
		onRelease:   onRelease,
		onFinish:    onFinish,
	}
	if s != nil {
		s.registerPromiseDrop(t)
	}
	if timeout > 0 {
		t.timer = time.AfterFunc(timeout, t.onTimeout)
	}
	return t
}

// setExpect 在 receivePromisedFilesAtDestination: 返回后按 fileNames 修正单个 receiver 的期望文件数。
func (t *promiseDropTask) setExpect(i, n int) {
	if n < 1 {
		n = 1
	}
	var deliver func()
	t.mu.Lock()
	if !t.finished && i >= 0 && i < len(t.expect) {
		t.expect[i] = n
		t.expectFixed[i] = true
		if !t.starting && t.allDoneLocked() {
			deliver = t.finishLocked(false)
		}
	}
	t.mu.Unlock()
	t.dispatchDeliver(deliver)
}

// markStarted 标记所有 receiver 均已发出请求；若期间已全部完成则立即触发收尾。
func (t *promiseDropTask) markStarted() {
	var deliver func()
	t.mu.Lock()
	t.starting = false
	if !t.finished && t.allDoneLocked() {
		deliver = t.finishLocked(false)
	}
	t.mu.Unlock()
	t.dispatchDeliver(deliver)
}

// record 由后台队列在单个承诺文件落盘完成或失败时调用。
func (t *promiseDropTask) record(i int, path string, err error) {
	var deliver func()
	t.mu.Lock()
	if t.finished {
		shouldClean := t.canceled || t.timedOut || !t.hasFileLocked(path)
		t.mu.Unlock()
		// 窗口已关闭或已超时后才晚到的文件（含 .rtfd/.pages 目录包），若在本次临时目录内则立即清理。
		if shouldClean && path != "" && isPathWithinDir(t.dir, path) {
			_ = os.RemoveAll(path)
			_ = os.Remove(t.dir)
		}
		return
	}
	if i < 0 || i >= len(t.seen) {
		t.mu.Unlock()
		return
	}
	// 在 setExpect 确定该槽位真实文件数前（或任务尚在启动阶段），
	// 不得用初始占位值 expect[i]=1 截断丢弃早到的第 2+ 个文件。
	if !t.starting && t.expectFixed[i] && t.seen[i] >= t.expect[i] {
		t.mu.Unlock()
		return
	}
	t.seen[i]++
	if err != nil {
		dropPromiseLogf("mygo: file promise receiver %d failed: %v", i, err)
	} else if path != "" {
		if !isPathWithinDir(t.dir, path) {
			dropPromiseLogf("mygo: file promise receiver %d returned path outside temp dir: %s", i, path)
		} else {
			t.files[i] = append(t.files[i], path)
		}
	}
	if !t.starting && t.allDoneLocked() {
		deliver = t.finishLocked(false)
	}
	t.mu.Unlock()
	t.dispatchDeliver(deliver)
}

func (t *promiseDropTask) hasFileLocked(path string) bool {
	if path == "" {
		return false
	}
	target := cleanPathKey(path)
	for _, list := range t.files {
		for _, p := range list {
			if cleanPathKey(p) == target {
				return true
			}
		}
	}
	return false
}

// onTimeout 在来源应用超时未完成写入时取消等待、清理半成品并记录日志。
func (t *promiseDropTask) onTimeout() {
	t.mu.Lock()
	if t.finished {
		t.mu.Unlock()
		return
	}
	received := t.totalFilesLocked()
	expected := t.totalExpectedLocked()
	t.timedOut = true
	deliver := t.finishLocked(true)
	t.mu.Unlock()
	dropPromiseLogf("mygo: file promise drop timed out after %v (dir=%s, received=%d/%d)", t.timeout, t.dir, received, expected)
	t.dispatchDeliver(deliver)
}

// cancel 在窗口/表面销毁时由主线程调用，立即中止在途等待并清理半成品目录。
func (t *promiseDropTask) cancel() {
	t.mu.Lock()
	if t.finished {
		t.mu.Unlock()
		return
	}
	t.finished = true
	t.canceled = true
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	onCancel := t.onCancel
	t.onCancel = nil
	t.onRelease = nil
	t.mu.Unlock()

	if onCancel != nil {
		onCancel()
	}
	if t.store != nil {
		t.store.removeDir(t.dir)
	}
}

func (t *promiseDropTask) allDoneLocked() bool {
	for i := range t.expect {
		if t.seen[i] < t.expect[i] {
			return false
		}
	}
	return true
}

func (t *promiseDropTask) totalFilesLocked() int {
	n := 0
	for _, list := range t.files {
		n += len(list)
	}
	return n
}

func (t *promiseDropTask) totalExpectedLocked() int {
	n := 0
	for _, e := range t.expect {
		n += e
	}
	return n
}

func (t *promiseDropTask) finishLocked(timedOut bool) func() {
	t.finished = true
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	var got map[int][]string
	if !timedOut && len(t.files) > 0 {
		got = make(map[int][]string, len(t.files))
		for k, v := range t.files {
			got[k] = slices.Clone(v)
		}
	}
	onCancel := t.onCancel
	onRelease := t.onRelease
	onFinish := t.onFinish
	t.onCancel = nil
	t.onRelease = nil

	return func() {
		if t.s != nil {
			t.s.unregisterPromiseDrop(t)
		}
		if timedOut {
			if onCancel != nil {
				onCancel()
			} else if onRelease != nil {
				onRelease()
			}
		} else if onRelease != nil {
			onRelease()
		}
		// 复盘 001 守卫：窗口或表面在异步落盘期间已关闭时，仅清理临时目录并安全退出，绝不触碰已释放 surface/engine。
		if t.s != nil && (t.s.destroyed || t.s.w == nil || t.s.w.closed) {
			if t.store != nil {
				t.store.removeDir(t.dir)
			}
			return
		}
		if timedOut || countFileMap(got) == 0 {
			if t.store != nil {
				t.store.removeDir(t.dir)
			}
		} else {
			if t.relDir != nil {
				t.relDir()
			}
			if t.store != nil {
				t.store.prune(t.store.currentNow(), t.dir)
			}
		}
		if onFinish != nil {
			onFinish(got, timedOut)
		}
	}
}

func (t *promiseDropTask) dispatchDeliver(deliver func()) {
	if deliver == nil {
		return
	}
	if t.post != nil {
		t.post(deliver)
	} else {
		deliver()
	}
}

func countFileMap(m map[int][]string) int {
	n := 0
	for _, list := range m {
		n += len(list)
	}
	return n
}

func (s *surface) registerPromiseDrop(t *promiseDropTask) {
	if s.promiseDrops == nil {
		s.promiseDrops = map[*promiseDropTask]struct{}{}
	}
	s.promiseDrops[t] = struct{}{}
}

func (s *surface) unregisterPromiseDrop(t *promiseDropTask) {
	delete(s.promiseDrops, t)
}

// cancelPromiseDrops 在 surface.destroy() 中取消所有在途文件承诺任务并清理半成品。
func (s *surface) cancelPromiseDrops() {
	if len(s.promiseDrops) == 0 {
		return
	}
	tasks := make([]*promiseDropTask, 0, len(s.promiseDrops))
	for t := range s.promiseDrops {
		tasks = append(tasks, t)
	}
	clear(s.promiseDrops)
	for _, t := range tasks {
		t.cancel()
	}
}

// promiseURLToPath 从 NSFilePromiseReceiver 回调的 NSURL 解析合法 UTF-8 绝对本地路径（复盘 007）。
func promiseURLToPath(u id) string {
	if u == 0 {
		return ""
	}
	target := u
	if resolved := send(u, "filePathURL"); resolved != 0 {
		target = resolved
	}
	p := sanitizeUTF8(goString(send(target, "path")))
	if p == "" || strings.ContainsRune(p, 0) || !filepath.IsAbs(p) {
		return ""
	}
	return filepath.Clean(p)
}

// localPathToFileURL 将合法 UTF-8 绝对路径编码为 file:// URL，确保中文、空格与特殊字符可无损往返。
func localPathToFileURL(p string) string {
	p = sanitizeUTF8(filepath.Clean(p))
	if p == "" || strings.ContainsRune(p, 0) || !filepath.IsAbs(p) {
		return ""
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

// mergePromiseReps 将承诺文件生成的表示合入原有表示，同名格式用承诺生成的本地表示替换，
// 避免同时含 public.url 与 NSFilePromiseProvider 时触发 transfer.NewItem 重复格式 panic。
func mergePromiseReps(base, incoming []transfer.Representation) []transfer.Representation {
	out := make([]transfer.Representation, 0, len(base)+len(incoming))
	indexByFormat := make(map[transfer.Format]int, len(base)+len(incoming))
	put := func(rep transfer.Representation) {
		f := transfer.NewItem(rep).Formats()[0]
		if idx, ok := indexByFormat[f]; ok {
			out[idx] = rep
			return
		}
		indexByFormat[f] = len(out)
		out = append(out, rep)
	}
	for _, rep := range base {
		put(rep)
	}
	for _, rep := range incoming {
		put(rep)
	}
	return out
}

// pairPromiseReceivers 将 AppKit 返回的 NSFilePromiseReceiver 下标与仅承诺（write[at]==true）的剪贴板项配对：
//   - 当 receiver 数量不少于全部含承诺项数量时，按原序一一对应并跳过已有真实 file-url（write[at]==false）的项，
//     避免冗余落盘；多余的 receiver 标记目标项为 -1 交由兜底逻辑补齐。
//   - 当 receiver 数量少于全部含承诺项数量（AppKit 仅对纯承诺项返回 receiver）时，
//     将 receiver 与 write[at]==true 的项按顺序配对，避免错位丢文件。
func pairPromiseReceivers(promised []int, write map[int]bool, receiverCount int) (activeReceivers []int, targetItems []int) {
	if receiverCount <= 0 {
		return nil, nil
	}
	if receiverCount < len(promised) {
		var promiseOnly []int
		for _, at := range promised {
			if write[at] {
				promiseOnly = append(promiseOnly, at)
			}
		}
		for i := range receiverCount {
			activeReceivers = append(activeReceivers, i)
			if i < len(promiseOnly) {
				targetItems = append(targetItems, promiseOnly[i])
			} else {
				targetItems = append(targetItems, -1)
			}
		}
		return activeReceivers, targetItems
	}
	for i := range receiverCount {
		if i < len(promised) {
			at := promised[i]
			if !write[at] {
				continue
			}
			activeReceivers = append(activeReceivers, i)
			targetItems = append(targetItems, at)
			continue
		}
		activeReceivers = append(activeReceivers, i)
		targetItems = append(targetItems, -1)
	}
	return activeReceivers, targetItems
}

// buildPromiseDropItems 将同步读取的非文件表示与异步落盘的承诺文件合并为 transfer.Item 列表。
func buildPromiseDropItems(
	itemCount int,
	reps [][]transfer.Representation,
	promised []int,
	write map[int]bool,
	files map[int][]string,
	includeURI bool,
) []transfer.Item {
	makeFileReps := func(path string) []transfer.Representation {
		u := localPathToFileURL(path)
		if u == "" {
			return nil
		}
		fr := []transfer.Representation{transfer.Bytes(transfer.FileList, []byte(u))}
		if includeURI {
			fr = append(fr, transfer.Bytes(transfer.URIList, []byte(u)))
		}
		return fr
	}

	var out []transfer.Item
	used := map[int]bool{}

	for i := range itemCount {
		var r []transfer.Representation
		if i < len(reps) {
			r = slices.Clone(reps[i])
		}
		var more []transfer.Item
		attachedFirst := false
		for k, at := range promised {
			if at != i {
				continue
			}
			used[k] = true
			if !write[i] {
				continue
			}
			for _, p := range files[k] {
				fr := makeFileReps(p)
				if len(fr) == 0 {
					continue
				}
				if !attachedFirst {
					r = mergePromiseReps(r, fr)
					attachedFirst = true
				} else {
					more = append(more, transfer.NewItem(fr...))
				}
			}
		}
		if len(r) > 0 {
			out = append(out, transfer.NewItem(r...))
		}
		out = append(out, more...)
	}

	// 兜底：若 AppKit 返回的 receiver 数量多于按 item 映射的数量，按顺序补齐避免漏文件。
	var extraKeys []int
	for k := range files {
		if !used[k] {
			extraKeys = append(extraKeys, k)
		}
	}
	slices.Sort(extraKeys)
	for _, k := range extraKeys {
		for _, p := range files[k] {
			if fr := makeFileReps(p); len(fr) > 0 {
				out = append(out, transfer.NewItem(fr...))
			}
		}
	}
	return out
}

// dropPromises 通过 NSFilePromiseReceiver 异步接收当前拖放中的文件承诺，落盘完成后切回主线程投递。
// 若剪贴板中不含仅承诺项或启动失败，返回 false 交由原同步路径处理。
func (s *surface) dropPromises(
	pb id,
	items []id,
	reps [][]transfer.Representation,
	x, y float64,
	mods platform.Modifiers,
	d *platform.DataDragEvent,
) bool {
	if s == nil || s.destroyed || s.w == nil || s.w.closed || !hasClass("NSFilePromiseReceiver") {
		return false
	}

	var promised []int
	write := map[int]bool{}
	anyPromiseOnly := false
	for i, item := range items {
		hasP, pOnly := promiseItem(item)
		if hasP {
			promised = append(promised, i)
			write[i] = pOnly
			if pOnly {
				anyPromiseOnly = true
			}
		}
	}
	if !anyPromiseOnly {
		return false
	}

	var receivers []id
	withPool(func() {
		arr := send(pb, "readObjectsForClasses:options:", uintptr(nsArray(class("NSFilePromiseReceiver"))), 0)
		for _, r := range arrayItems(arr) {
			if r != 0 {
				receivers = append(receivers, retain(r))
			}
		}
	})
	if len(receivers) == 0 {
		return false
	}

	activeIdxs, targetItems := pairPromiseReceivers(promised, write, len(receivers))
	if len(activeIdxs) == 0 {
		for _, r := range receivers {
			release(r)
		}
		return false
	}
	keep := make(map[int]bool, len(activeIdxs))
	for _, idx := range activeIdxs {
		keep[idx] = true
	}
	activeReceivers := make([]id, 0, len(activeIdxs))
	for i, r := range receivers {
		if keep[i] {
			activeReceivers = append(activeReceivers, r)
		} else {
			release(r)
		}
	}

	dir, relDir, err := defaultPromiseStore.acquireDir()
	if err != nil {
		for _, r := range activeReceivers {
			release(r)
		}
		dropPromiseLogf("mygo: failed to create file promise temp dir: %v", err)
		return false
	}

	var dest id
	withPool(func() {
		dest = retain(send(class("NSURL"), "fileURLWithPath:isDirectory:", uintptr(nsString(dir)), 1))
	})
	if dest == 0 {
		for _, r := range activeReceivers {
			release(r)
		}
		defaultPromiseStore.removeDir(dir)
		return false
	}

	queue := send(send(class("NSOperationQueue"), "alloc"), "init")
	releaseObjC := func() {
		for _, r := range activeReceivers {
			release(r)
		}
		release(dest)
		release(queue)
	}
	cancelObjC := func() {
		if queue != 0 {
			send(queue, "cancelAllOperations")
		}
		releaseObjC()
	}

	uris := slices.Contains(d.Formats, transfer.URIList)
	// 在主线程预先捕获 backend，避免后台回调并发读取 s.w。
	b := s.w.b
	post := func(fn func()) {
		if b != nil {
			b.runOnMain(fn)
			return
		}
		fn()
	}

	// 立即发出 DataDragLeave 停掉 DataDragOver 激活的 16ms 边缘自动滚动与悬停蒙层。
	leave := *d
	s.send(platform.SurfaceEvent{Kind: platform.DataDragLeave, Drag: &leave})
	if s.destroyed || s.w == nil || s.w.closed {
		releaseObjC()
		defaultPromiseStore.removeDir(dir)
		return true
	}

	task := newPromiseDropTask(
		s,
		defaultPromiseStore,
		dir,
		relDir,
		len(activeReceivers),
		dropPromiseTimeout,
		post,
		cancelObjC,
		releaseObjC,
		func(files map[int][]string, timedOut bool) {
			if timedOut {
				leave := *d
				s.send(platform.SurfaceEvent{Kind: platform.DataDragLeave, Drag: &leave})
				return
			}
			out := buildPromiseDropItems(len(items), reps, targetItems, write, files, uris)
			if len(out) == 0 {
				// 无任何文件成功落盘（来源失败）时清理悬停高亮。
				leave := *d
				s.send(platform.SurfaceEvent{Kind: platform.DataDragLeave, Drag: &leave})
				return
			}
			d.Data = transfer.New(out...)
			s.send(platform.SurfaceEvent{Kind: platform.DataDrop, X: x, Y: y, Mods: mods, Drag: d})
		},
	)

	withPool(func() {
		opts := send(class("NSDictionary"), "dictionary")
		for i, r := range activeReceivers {
			idx := i
			reader := newBlock(func(_ objc.Block, u, nserr id) {
				var (
					path    string
					readErr error
				)
				withPool(func() {
					if nserr != 0 {
						readErr = nsError(nserr)
					} else if u != 0 {
						path = promiseURLToPath(u)
					}
				})
				task.record(idx, path, readErr)
			})
			expected := receivePromisedFilesHook(r, dest, opts, queue, reader)
			reader.Release()
			task.setExpect(idx, expected)
		}
	})
	task.markStarted()
	return true
}

// receivePromisedFilesObjC 调用 AppKit 原生接收方法并返回本次 receiver 承诺的文件数。
func receivePromisedFilesObjC(r, dest, opts, queue id, reader objc.Block) int {
	send(r, "receivePromisedFilesAtDestination:options:operationQueue:reader:",
		uintptr(dest), uintptr(opts), uintptr(queue), uintptr(reader))
	// Apple NSFilePromiseReceiver.h 说明 fileNames 仅在调用 receivePromisedFilesAtDestination: 后填充。
	return max(1, len(arrayItems(send(r, "fileNames"))))
}
