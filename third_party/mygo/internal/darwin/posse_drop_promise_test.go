//go:build darwin && !ios

package darwin

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/transfer"
)

type stubPromiseWindowHandler struct {
	platform.WindowHandler
	mu     sync.Mutex
	events []platform.SurfaceEvent
}

func (h *stubPromiseWindowHandler) SurfaceEvent(ev platform.SurfaceEvent) bool {
	h.mu.Lock()
	h.events = append(h.events, ev)
	h.mu.Unlock()
	return true
}

func (h *stubPromiseWindowHandler) snapshot() []platform.SurfaceEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.events)
}

func TestPosseSurfaceDropTypesIncludeFilePromises(t *testing.T) {
	load()
	withPool(func() {
		if !hasClass("NSFilePromiseReceiver") {
			t.Skip("NSFilePromiseReceiver unavailable on this macOS version")
		}
		ptypes := promiseTypes()
		if len(ptypes) == 0 {
			t.Fatal("NSFilePromiseReceiver.readableDraggedTypes returned empty set")
		}

		// 包含 FileList 时，应同时包含 public.file-url、NSFilenamesPboardType 与全部 promise 类型且去重。
		got := surfaceDropTypes([]transfer.Format{transfer.FileList, transfer.URIList})
		if !slices.Contains(got, "public.file-url") {
			t.Fatalf("missing public.file-url in %v", got)
		}
		if !slices.Contains(got, "NSFilenamesPboardType") {
			t.Fatalf("missing NSFilenamesPboardType in %v", got)
		}
		for pt := range ptypes {
			if !slices.Contains(got, pt) {
				t.Fatalf("missing promise type %q in %v", pt, got)
			}
		}
		seen := map[string]bool{}
		for _, typ := range got {
			if seen[typ] {
				t.Fatalf("duplicate drag type %q in %v", typ, got)
			}
			seen[typ] = true
		}

		// 不包含 FileList 时，不应混入文件承诺类型。
		textOnly := surfaceDropTypes([]transfer.Format{transfer.Text})
		for pt := range ptypes {
			if slices.Contains(textOnly, pt) {
				t.Fatalf("text-only drop types unexpectedly included promise type %q", pt)
			}
		}
	})
}

func TestPossePromiseRealFileURLPriority(t *testing.T) {
	load()
	withPool(func() {
		ptypes := promiseTypes()
		if len(ptypes) == 0 {
			t.Skip("NSFilePromiseReceiver unavailable")
		}
		var samplePromise string
		for k := range ptypes {
			samplePromise = k
			break
		}

		// 纯文件 URL：不是文件承诺。
		if hasP, pOnly := promiseItemTypes([]string{"public.file-url"}, ptypes); hasP || pOnly {
			t.Fatalf("public.file-url got (%v, %v), want (false, false)", hasP, pOnly)
		}
		// 同时携带 public.file-url 与承诺类型：优先走原同步 file-url 路径（promiseOnly 必须为 false）。
		if hasP, pOnly := promiseItemTypes([]string{"public.file-url", samplePromise}, ptypes); !hasP || pOnly {
			t.Fatalf("file-url + promise got (%v, %v), want (true, false)", hasP, pOnly)
		}
		// 同时携带 NSFilenamesPboardType 与承诺类型：同样优先走真实文件同步路径。
		if hasP, pOnly := promiseItemTypes([]string{"NSFilenamesPboardType", samplePromise}, ptypes); !hasP || pOnly {
			t.Fatalf("NSFilenamesPboardType + promise got (%v, %v), want (true, false)", hasP, pOnly)
		}
		// 仅携带承诺类型（如系统截图浮窗）：识别为仅承诺项。
		if hasP, pOnly := promiseItemTypes([]string{samplePromise, "public.png"}, ptypes); !hasP || !pOnly {
			t.Fatalf("promise-only got (%v, %v), want (true, true)", hasP, pOnly)
		}

		// 在真实 NSPasteboardItem 上验证：同时带 public.file-url 和 promise 类型时 dropPromises 返回 false。
		pb := send(class("NSPasteboard"), "pasteboardWithUniqueName")
		defer send(pb, "releaseGlobally")
		item := autorelease(send(send(class("NSPasteboardItem"), "alloc"), "init"))
		send(item, "setString:forType:", uintptr(nsString("file:///tmp/real.png")), uintptr(nsString("public.file-url")))
		send(item, "setString:forType:", uintptr(nsString("public.png")), uintptr(nsString(samplePromise)))
		send(pb, "writeObjects:", uintptr(nsArray(item)))

		items := arrayItems(send(pb, "pasteboardItems"))
		h := &stubPromiseWindowHandler{}
		s := &surface{w: &window{h: h}}
		d := &platform.DataDragEvent{Formats: []transfer.Format{transfer.FileList}}
		if s.dropPromises(pb, items, make([][]transfer.Representation, len(items)), 10, 20, 0, d) {
			t.Fatal("dropPromises took over item that already had public.file-url")
		}
	})
}

func TestPossePromiseTaskSchedulingAndMultiFile(t *testing.T) {
	store := newPromiseStore(t.TempDir(), 24*time.Hour, 50, 1<<20, 16)
	dir, rel, err := store.acquireDir()
	if err != nil {
		t.Fatalf("acquireDir failed: %v", err)
	}
	f1 := filepath.Join(dir, "a.png")
	f2 := filepath.Join(dir, "b.png")
	_ = os.WriteFile(f1, []byte("one"), 0o600)
	_ = os.WriteFile(f2, []byte("two"), 0o600)

	h := &stubPromiseWindowHandler{}
	s := &surface{w: &window{h: h}}

	var (
		posted   atomic.Int32
		released atomic.Int32
		gotFiles map[int][]string
		doneCh   = make(chan struct{})
	)
	post := func(fn func()) {
		posted.Add(1)
		fn()
	}

	task := newPromiseDropTask(
		s, store, dir, rel, 1, 5*time.Second, post,
		nil,
		func() { released.Add(1) },
		func(files map[int][]string, timedOut bool) {
			if timedOut {
				t.Errorf("unexpected timeout")
			}
			gotFiles = files
			close(doneCh)
		},
	)

	// 模拟第一个文件在 markStarted 之前就已落盘（快路径竞争），且单个 receiver 承诺了 2 个文件。
	task.record(0, f1, nil)
	task.setExpect(0, 2)
	task.markStarted()
	select {
	case <-doneCh:
		t.Fatal("task finished before second promised file arrived")
	default:
	}

	task.record(0, f2, nil)
	select {
	case <-doneCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for multi-file promise task")
	}

	if posted.Load() != 1 || released.Load() != 1 {
		t.Fatalf("posted=%d released=%d, want 1 and 1", posted.Load(), released.Load())
	}
	if !slices.Equal(gotFiles[0], []string{f1, f2}) {
		t.Fatalf("gotFiles[0]=%v, want [%s %s]", gotFiles[0], f1, f2)
	}
	// 成功落盘的目录应保留供上层读取。
	if _, err := os.Stat(f1); err != nil {
		t.Fatalf("expected promised file to remain on disk: %v", err)
	}
}

func TestPossePromiseTaskTimeoutCleanupAndLog(t *testing.T) {
	store := newPromiseStore(t.TempDir(), 24*time.Hour, 50, 1<<20, 16)
	dir, rel, err := store.acquireDir()
	if err != nil {
		t.Fatalf("acquireDir failed: %v", err)
	}
	partial := filepath.Join(dir, "partial.tmp")
	if err := os.WriteFile(partial, []byte("half-written"), 0o600); err != nil {
		t.Fatalf("write partial: %v", err)
	}

	var (
		logMu    sync.Mutex
		logs     []string
		origLogf = dropPromiseLogf
	)
	dropPromiseLogf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	t.Cleanup(func() { dropPromiseLogf = origLogf })

	h := &stubPromiseWindowHandler{}
	s := &surface{w: &window{h: h}}

	var (
		canceled atomic.Int32
		finished atomic.Int32
		doneCh   = make(chan bool, 1)
	)
	task := newPromiseDropTask(
		s, store, dir, rel, 1, 40*time.Millisecond,
		func(fn func()) { fn() },
		func() { canceled.Add(1) },
		nil,
		func(files map[int][]string, timedOut bool) {
			finished.Add(1)
			if len(files) != 0 {
				t.Errorf("expected empty files on timeout, got %v", files)
			}
			doneCh <- timedOut
		},
	)
	task.markStarted()

	select {
	case timedOut := <-doneCh:
		if !timedOut {
			t.Fatal("expected timedOut=true")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout callback did not fire")
	}

	if canceled.Load() != 1 || finished.Load() != 1 {
		t.Fatalf("canceled=%d finished=%d, want 1 and 1", canceled.Load(), finished.Load())
	}
	// 超时后临时目录和半成品必须已被清理。
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected temp dir %s removed after timeout, stat err=%v", dir, err)
	}
	// 超时后记录日志。
	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joined, "timed out") {
		t.Fatalf("expected timeout log, got %q", joined)
	}

	// 超时后晚到的文件不应再次触发投递，且应被清理。
	_ = os.MkdirAll(dir, 0o700)
	late := filepath.Join(dir, "late.png")
	_ = os.WriteFile(late, []byte("late"), 0o600)
	task.record(0, late, nil)
	if finished.Load() != 1 {
		t.Fatalf("late record triggered extra finish: %d", finished.Load())
	}
	if _, err := os.Stat(late); !os.IsNotExist(err) {
		t.Fatalf("expected late file %s removed, stat err=%v", late, err)
	}
}

func TestPossePromiseWindowCloseSafety(t *testing.T) {
	t.Run("destroy_while_in_flight", func(t *testing.T) {
		store := newPromiseStore(t.TempDir(), 24*time.Hour, 50, 1<<20, 16)
		dir, rel, err := store.acquireDir()
		if err != nil {
			t.Fatalf("acquireDir: %v", err)
		}
		_ = os.WriteFile(filepath.Join(dir, "wip.png"), []byte("wip"), 0o600)

		// 故意将 window.h 置为 nil：如果回调误触 s.send 会直接 panic。
		s := &surface{w: &window{}}
		var canceled, finished atomic.Int32
		task := newPromiseDropTask(
			s, store, dir, rel, 1, 5*time.Second,
			func(fn func()) { fn() },
			func() { canceled.Add(1) },
			nil,
			func(map[int][]string, bool) { finished.Add(1) },
		)
		task.markStarted()

		// 模拟窗口关闭流程（window.cleanup -> w.closed = true -> s.destroy）。
		s.w.closed = true
		s.destroyed = true
		s.cancelPromiseDrops()

		if canceled.Load() != 1 {
			t.Fatalf("canceled=%d, want 1", canceled.Load())
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("expected dir removed on surface destroy, err=%v", err)
		}
		// 销毁后后台线程再回调 record 必须安全无操作。
		task.record(0, filepath.Join(dir, "late.png"), nil)
		if finished.Load() != 0 {
			t.Fatalf("finished=%d after destroy, want 0", finished.Load())
		}
	})

	t.Run("close_after_post_before_main_drain", func(t *testing.T) {
		store := newPromiseStore(t.TempDir(), 24*time.Hour, 50, 1<<20, 16)
		dir, rel, err := store.acquireDir()
		if err != nil {
			t.Fatalf("acquireDir: %v", err)
		}
		f := filepath.Join(dir, "done.png")
		_ = os.WriteFile(f, []byte("ok"), 0o600)

		// 队列化主线程回调，模拟落盘完成已入队但主线程尚未执行时窗口先关闭。
		var queued []func()
		s := &surface{w: &window{}} // h=nil：若误发 SurfaceEvent 会立即 panic
		var released, finished atomic.Int32
		task := newPromiseDropTask(
			s, store, dir, rel, 1, 5*time.Second,
			func(fn func()) { queued = append(queued, fn) },
			nil,
			func() { released.Add(1) },
			func(map[int][]string, bool) { finished.Add(1) },
		)
		task.markStarted()
		task.record(0, f, nil)

		if len(queued) != 1 {
			t.Fatalf("expected 1 queued main callback, got %d", len(queued))
		}

		// 在主线程排空前关闭窗口并销毁表面。
		s.w.closed = true
		s.destroyed = true
		s.cancelPromiseDrops()

		// 主线程执行已排队的回调：必须释放资源、删除临时目录并直接退出，不得崩溃或投递。
		queued[0]()
		if released.Load() != 1 {
			t.Fatalf("released=%d, want 1", released.Load())
		}
		if finished.Load() != 0 {
			t.Fatalf("finished=%d on closed window, want 0", finished.Load())
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("expected dir removed when window closed before delivery, err=%v", err)
		}
	})
}

func TestPossePromiseStoreExpiryAndCaps(t *testing.T) {
	base := t.TempDir()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	makeBatch := func(name string, age time.Duration, fileSizes ...int) string {
		d := filepath.Join(base, name)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
		ts := now.Add(-age)
		for i, sz := range fileSizes {
			p := filepath.Join(d, fmt.Sprintf("f%d.bin", i))
			if err := os.WriteFile(p, make([]byte, sz), 0o600); err != nil {
				t.Fatalf("write %s: %v", p, err)
			}
			_ = os.Chtimes(p, ts, ts)
		}
		_ = os.Chtimes(d, ts, ts)
		return d
	}

	// 1. 超过 24 小时旧目录自动清理；活跃目录与未过期目录保留。
	expired := makeBatch("drop-expired", 25*time.Hour, 64)
	activeOld := makeBatch("drop-active-old", 30*time.Hour, 64)
	fresh1 := makeBatch("drop-fresh-1", 3*time.Hour, 400)
	fresh2 := makeBatch("drop-fresh-2", 2*time.Hour, 400)
	fresh3 := makeBatch("drop-fresh-3", 1*time.Hour, 400)

	store := newPromiseStore(base, 24*time.Hour, 10, 900, 10)
	store.now = func() time.Time { return now }
	store.active[cleanPathKey(activeOld)] = struct{}{}

	store.prune(now, "")

	if _, err := os.Stat(expired); !os.IsNotExist(err) {
		t.Fatalf("expected expired dir removed, err=%v", err)
	}
	if _, err := os.Stat(activeOld); err != nil {
		t.Fatalf("active dir must not be pruned: %v", err)
	}
	// 容量上限 900 字节：activeOld(64) + fresh2(400) + fresh3(400) = 864 <= 900，最旧的 fresh1 应被淘汰。
	if _, err := os.Stat(fresh1); !os.IsNotExist(err) {
		t.Fatalf("expected oldest over-bytes dir fresh1 evicted, err=%v", err)
	}
	if _, err := os.Stat(fresh2); err != nil {
		t.Fatalf("expected fresh2 retained: %v", err)
	}
	if _, err := os.Stat(fresh3); err != nil {
		t.Fatalf("expected fresh3 retained: %v", err)
	}

	// 2. 文件数上限淘汰最旧目录，同时 keepDir 受保护。
	delete(store.active, cleanPathKey(activeOld))
	_ = os.RemoveAll(activeOld)
	_ = os.RemoveAll(fresh2)
	_ = os.RemoveAll(fresh3)

	c1 := makeBatch("drop-count-1", 4*time.Hour, 10, 10) // 2 files (oldest)
	c2 := makeBatch("drop-count-2", 2*time.Hour, 10, 10) // 2 files
	c3 := makeBatch("drop-count-3", 1*time.Hour, 10, 10) // 2 files (kept)
	store.maxBytes = 1 << 20
	store.maxFiles = 4
	store.prune(now, c3)

	if _, err := os.Stat(c1); !os.IsNotExist(err) {
		t.Fatalf("expected c1 evicted by maxFiles, err=%v", err)
	}
	if _, err := os.Stat(c2); err != nil {
		t.Fatalf("expected c2 retained: %v", err)
	}
	if _, err := os.Stat(c3); err != nil {
		t.Fatalf("expected keepDir c3 retained: %v", err)
	}
}

func TestPossePromiseInvalidUTF8AndBuildItems(t *testing.T) {
	load()
	withPool(func() {
		// 非法 UTF-8 路径经 localPathToFileURL 后必须产出合法 UTF-8，且跨 FFI nsString 不返回 nil（复盘 007）。
		rawInvalid := "/tmp/drop/" + string([]byte{0xD3, 0xC3, 0xBB, 0xA7}) + ".png"
		u := localPathToFileURL(rawInvalid)
		if !utf8.ValidString(u) || !strings.HasPrefix(u, "file:///") {
			t.Fatalf("unexpected url %q", u)
		}
		if ns := nsString(u); ns == 0 {
			t.Fatal("nsString returned nil for sanitized file URL")
		}

		// 混合拖入：item 0 是真实文件 URL，item 1 是中文空格文件名的承诺文件。
		realItem := []transfer.Representation{transfer.Bytes(transfer.FileList, []byte("file:///tmp/real.txt"))}
		promisedPath := "/tmp/posse-drop-promise/drop-1/截屏 2026-12-25 #1.png"
		out := buildPromiseDropItems(
			2,
			[][]transfer.Representation{realItem, nil},
			[]int{1},
			map[int]bool{1: true},
			map[int][]string{0: {promisedPath}},
			true,
		)
		paths, err := transfer.New(out...).Files()
		if err != nil {
			t.Fatalf("Files() failed: %v", err)
		}
		want := []string{"/tmp/real.txt", promisedPath}
		if !slices.Equal(paths, want) {
			t.Fatalf("mixed drop files = %v, want %v", paths, want)
		}
	})
}

var (
	testPromiseDelegateOnce sync.Once
	testPromiseMu           sync.Mutex
	testPromiseConfigs      = map[id]testPromiseConfig{}
)

type testPromiseConfig struct {
	fileName string
	payload  []byte
	queue    id
}

func ensureTestPromiseDelegateClass() {
	testPromiseDelegateOnce.Do(func() {
		classDef("PosseTestPromiseDelegate", "NSObject", []string{"NSFilePromiseProviderDelegate"}, []objc.MethodDef{
			method("filePromiseProvider:fileNameForType:", func(self id, _ objc.SEL, _ id, _ id) id {
				testPromiseMu.Lock()
				cfg := testPromiseConfigs[self]
				testPromiseMu.Unlock()
				return nsString(cfg.fileName)
			}),
			method("filePromiseProvider:writePromiseToURL:completionHandler:", func(self id, _ objc.SEL, _ id, destURL id, handler uintptr) {
				testPromiseMu.Lock()
				cfg := testPromiseConfigs[self]
				testPromiseMu.Unlock()
				withPool(func() {
					p := promiseURLToPath(destURL)
					if p != "" {
						_ = os.WriteFile(p, cfg.payload, 0o600)
					}
				})
				callBlock(handler, 0)
			}),
			method("operationQueueForFilePromiseProvider:", func(self id, _ objc.SEL, _ id) id {
				testPromiseMu.Lock()
				cfg := testPromiseConfigs[self]
				testPromiseMu.Unlock()
				return cfg.queue
			}),
		})
	})
}

func TestPosseDropPromisesEndToEndAppKit(t *testing.T) {
	load()
	if !hasClass("NSFilePromiseProvider") || !hasClass("NSFilePromiseReceiver") {
		t.Skip("NSFilePromiseProvider/NSFilePromiseReceiver unavailable")
	}

	origStore := defaultPromiseStore
	testStore := newPromiseStore(t.TempDir(), 24*time.Hour, 50, 10<<20, 16)
	defaultPromiseStore = testStore
	t.Cleanup(func() { defaultPromiseStore = origStore })

	ensureTestPromiseDelegateClass()

	t.Run("success_writes_file_and_delivers_data_drop", func(t *testing.T) {
		origHook := receivePromisedFilesHook
		t.Cleanup(func() { receivePromisedFilesHook = origHook })

		// AppKit 限制 receivePromisedFilesAtDestination: 只能在真实拖拽会话回调栈中调用；
		// 此处保留真实的 NSFilePromiseProvider/NSPasteboard/NSFilePromiseReceiver/NSURL/objc.Block 链路，
		// 仅在 hook 中于后台 goroutine 落盘并调用真实的 reader block。
		receivePromisedFilesHook = func(r, dest, opts, queue id, reader objc.Block) int {
			if r == 0 || dest == 0 || opts == 0 || queue == 0 {
				t.Errorf("unexpected nil ObjC arg: r=%v dest=%v opts=%v queue=%v", r, dest, opts, queue)
			}
			destDir := promiseURLToPath(dest)
			blk := blockCopy(uintptr(reader))
			go func() {
				defer blockRelease(blk)
				time.Sleep(15 * time.Millisecond)
				written := filepath.Join(destDir, "截屏 2026-12-25.png")
				if err := os.WriteFile(written, []byte("png-bytes-from-promise"), 0o600); err != nil {
					t.Errorf("write promised file: %v", err)
					return
				}
				withPool(func() {
					u := fileURL(written)
					callBlock(blk, uintptr(u), 0)
				})
			}()
			return 1
		}

		doneCh := make(chan platform.SurfaceEvent, 1)
		h := &stubPromiseWindowHandler{}
		var postDone sync.Once

		var (
			pb       id
			delegate id
			provider id
			srcQueue id
		)
		withPool(func() {
			srcQueue = send(send(class("NSOperationQueue"), "alloc"), "init")
			delegate = send(send(class("PosseTestPromiseDelegate"), "alloc"), "init")
			testPromiseMu.Lock()
			testPromiseConfigs[delegate] = testPromiseConfig{
				fileName: "截屏 2026-12-25.png",
				payload:  []byte("png-bytes-from-promise"),
				queue:    srcQueue,
			}
			testPromiseMu.Unlock()

			provider = send(send(class("NSFilePromiseProvider"), "alloc"), "initWithFileType:delegate:",
				uintptr(nsString("public.png")), uintptr(delegate))
			pb = send(class("NSPasteboard"), "pasteboardWithUniqueName")
			send(pb, "writeObjects:", uintptr(nsArray(provider)))

			items := arrayItems(send(pb, "pasteboardItems"))
			if len(items) == 0 {
				t.Fatal("pasteboard has no items after writing NSFilePromiseProvider")
			}
			hasP, pOnly := promiseItem(items[0])
			if !hasP || !pOnly {
				t.Fatalf("promiseItem(NSFilePromiseProvider) = (%v, %v), want (true, true)", hasP, pOnly)
			}

			s := &surface{w: &window{h: h}}
			d := &platform.DataDragEvent{
				Offer:     transfer.Offer{Formats: []transfer.Format{transfer.FileList}, Operations: transfer.Copy},
				Operation: transfer.Copy,
				Formats:   []transfer.Format{transfer.FileList},
				HasFiles:  true,
			}
			if !s.dropPromises(pb, items, make([][]transfer.Representation, len(items)), 123, 456, platform.ModShift, d) {
				t.Fatal("dropPromises returned false for real NSFilePromiseProvider pasteboard")
			}

			// P1-2：挂起异步任务返回前必须先发 DataDragLeave 停掉 16ms 边缘自动滚动与悬停蒙层。
			initial := h.snapshot()
			if len(initial) == 0 || initial[0].Kind != platform.DataDragLeave {
				t.Fatalf("expected immediate DataDragLeave before async completion, got %+v", initial)
			}
			if initial[0].Drag == d {
				t.Fatal("DataDragLeave must pass a shallow copy of DataDragEvent to avoid mutating d")
			}
			if d.Operation != transfer.Copy {
				t.Fatalf("d.Operation mutated to %v, want Copy", d.Operation)
			}

			go func() {
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					evs := h.snapshot()
					for _, e := range evs {
						if e.Kind == platform.DataDrop {
							postDone.Do(func() { doneCh <- e })
							return
						}
					}
					time.Sleep(10 * time.Millisecond)
				}
			}()
		})

		defer func() {
			withPool(func() {
				testPromiseMu.Lock()
				delete(testPromiseConfigs, delegate)
				testPromiseMu.Unlock()
				if pb != 0 {
					send(pb, "releaseGlobally")
				}
				release(provider)
				release(delegate)
				release(srcQueue)
			})
		}()

		var ev platform.SurfaceEvent
		select {
		case ev = <-doneCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for AppKit NSFilePromiseReceiver DataDrop")
		}

		if ev.Kind != platform.DataDrop {
			t.Fatalf("ev.Kind = %v, want DataDrop", ev.Kind)
		}
		if ev.X != 123 || ev.Y != 456 || ev.Mods != platform.ModShift {
			t.Fatalf("unexpected drop coords/mods: (%v, %v, %v)", ev.X, ev.Y, ev.Mods)
		}
		paths, err := ev.Drag.Data.Files()
		if err != nil {
			t.Fatalf("Data.Files() failed: %v", err)
		}
		if len(paths) != 1 {
			t.Fatalf("got %d dropped files (%v), want 1", len(paths), paths)
		}
		if filepath.Base(paths[0]) != "截屏 2026-12-25.png" {
			t.Fatalf("dropped filename = %q, want %q", filepath.Base(paths[0]), "截屏 2026-12-25.png")
		}
		if !isPathWithinDir(testStore.baseDir, paths[0]) {
			t.Fatalf("dropped file %q not inside promise temp dir %q", paths[0], testStore.baseDir)
		}
		data, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatalf("read dropped file: %v", err)
		}
		if string(data) != "png-bytes-from-promise" {
			t.Fatalf("dropped content = %q, want %q", string(data), "png-bytes-from-promise")
		}
	})

	t.Run("source_error_cleans_dir_and_emits_drag_leave", func(t *testing.T) {
		origHook := receivePromisedFilesHook
		origLogf := dropPromiseLogf
		t.Cleanup(func() {
			receivePromisedFilesHook = origHook
			dropPromiseLogf = origLogf
		})
		dropPromiseLogf = func(string, ...any) {}

		var createdDir string
		receivePromisedFilesHook = func(r, dest, opts, queue id, reader objc.Block) int {
			createdDir = promiseURLToPath(dest)
			blk := blockCopy(uintptr(reader))
			go func() {
				defer blockRelease(blk)
				withPool(func() {
					nsErr := send(class("NSError"), "errorWithDomain:code:userInfo:",
						uintptr(nsString("PosseTestDomain")), 42, 0)
					callBlock(blk, 0, uintptr(nsErr))
				})
			}()
			return 1
		}

		h := &stubPromiseWindowHandler{}
		var (
			pb       id
			delegate id
			provider id
			srcQueue id
		)
		withPool(func() {
			srcQueue = send(send(class("NSOperationQueue"), "alloc"), "init")
			delegate = send(send(class("PosseTestPromiseDelegate"), "alloc"), "init")
			testPromiseMu.Lock()
			testPromiseConfigs[delegate] = testPromiseConfig{
				fileName: "fail.png",
				queue:    srcQueue,
			}
			testPromiseMu.Unlock()
			provider = send(send(class("NSFilePromiseProvider"), "alloc"), "initWithFileType:delegate:",
				uintptr(nsString("public.png")), uintptr(delegate))
			pb = send(class("NSPasteboard"), "pasteboardWithUniqueName")
			send(pb, "writeObjects:", uintptr(nsArray(provider)))

			items := arrayItems(send(pb, "pasteboardItems"))
			s := &surface{w: &window{h: h}}
			d := &platform.DataDragEvent{
				Offer:    transfer.Offer{Formats: []transfer.Format{transfer.FileList}, Operations: transfer.Copy},
				Formats:  []transfer.Format{transfer.FileList},
				HasFiles: true,
			}
			if !s.dropPromises(pb, items, make([][]transfer.Representation, len(items)), 10, 20, 0, d) {
				t.Fatal("dropPromises returned false")
			}
		})
		defer func() {
			withPool(func() {
				testPromiseMu.Lock()
				delete(testPromiseConfigs, delegate)
				testPromiseMu.Unlock()
				if pb != 0 {
					send(pb, "releaseGlobally")
				}
				release(provider)
				release(delegate)
				release(srcQueue)
			})
		}()

		deadline := time.Now().Add(3 * time.Second)
		var evs []platform.SurfaceEvent
		for time.Now().Before(deadline) {
			evs = h.snapshot()
			if len(evs) >= 2 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if len(evs) != 2 || evs[0].Kind != platform.DataDragLeave || evs[1].Kind != platform.DataDragLeave {
			t.Fatalf("events = %+v, want [DataDragLeave, DataDragLeave]", evs)
		}
		if createdDir == "" {
			t.Fatal("expected createdDir recorded")
		}
		if _, err := os.Stat(createdDir); !os.IsNotExist(err) {
			t.Fatalf("expected failed promise dir %s cleaned up, stat err=%v", createdDir, err)
		}
	})

	t.Run("public_url_with_promise_dedups_urilist_without_panic", func(t *testing.T) {
		origHook := receivePromisedFilesHook
		t.Cleanup(func() { receivePromisedFilesHook = origHook })

		receivePromisedFilesHook = func(r, dest, opts, queue id, reader objc.Block) int {
			destDir := promiseURLToPath(dest)
			blk := blockCopy(uintptr(reader))
			go func() {
				defer blockRelease(blk)
				written := filepath.Join(destDir, "photo.png")
				_ = os.WriteFile(written, []byte("from-promise"), 0o600)
				withPool(func() {
					callBlock(blk, uintptr(fileURL(written)), 0)
				})
			}()
			return 1
		}

		h := &stubPromiseWindowHandler{}
		var (
			pb       id
			delegate id
			provider id
			srcQueue id
		)
		withPool(func() {
			srcQueue = send(send(class("NSOperationQueue"), "alloc"), "init")
			delegate = send(send(class("PosseTestPromiseDelegate"), "alloc"), "init")
			testPromiseMu.Lock()
			testPromiseConfigs[delegate] = testPromiseConfig{
				fileName: "photo.png",
				payload:  []byte("from-promise"),
				queue:    srcQueue,
			}
			testPromiseMu.Unlock()
			provider = send(send(class("NSFilePromiseProvider"), "alloc"), "initWithFileType:delegate:",
				uintptr(nsString("public.png")), uintptr(delegate))
			pb = send(class("NSPasteboard"), "pasteboardWithUniqueName")
			send(pb, "writeObjects:", uintptr(nsArray(provider)))

			items := arrayItems(send(pb, "pasteboardItems"))
			// 模拟同步阶段从同一剪贴板项的 public.url 读出了 URIList 以及附带文本，
			// 且目标同时接受 FileList 与 URIList。
			reps := [][]transfer.Representation{{
				transfer.Bytes(transfer.URIList, []byte("https://example.com/photo.png")),
				transfer.Bytes(transfer.Text, []byte("photo caption")),
			}}
			s := &surface{w: &window{h: h}}
			d := &platform.DataDragEvent{
				Offer:    transfer.Offer{Formats: []transfer.Format{transfer.FileList, transfer.URIList}, Operations: transfer.Copy},
				Formats:  []transfer.Format{transfer.FileList, transfer.URIList, transfer.Text},
				HasFiles: true,
			}
			if !s.dropPromises(pb, items, reps, 50, 60, 0, d) {
				t.Fatal("dropPromises returned false")
			}
		})
		defer func() {
			withPool(func() {
				testPromiseMu.Lock()
				delete(testPromiseConfigs, delegate)
				testPromiseMu.Unlock()
				if pb != 0 {
					send(pb, "releaseGlobally")
				}
				release(provider)
				release(delegate)
				release(srcQueue)
			})
		}()

		var dropEv *platform.SurfaceEvent
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			for _, e := range h.snapshot() {
				if e.Kind == platform.DataDrop {
					ev := e
					dropEv = &ev
					break
				}
			}
			if dropEv != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if dropEv == nil {
			t.Fatal("timed out waiting for DataDrop")
		}
		files, err := dropEv.Drag.Data.Files()
		if err != nil || len(files) != 1 || filepath.Base(files[0]) != "photo.png" {
			t.Fatalf("Files() = (%v, %v), want [*/photo.png]", files, err)
		}
		urls, err := dropEv.Drag.Data.URLs()
		if err != nil || len(urls) != 1 || !strings.HasPrefix(urls[0], "file:///") {
			t.Fatalf("URLs() = (%v, %v), want local file:// URL replacing public.url", urls, err)
		}
		txt, err := dropEv.Drag.Data.Read(transfer.Text)
		if err != nil || string(txt) != "photo caption" {
			t.Fatalf("Read(Text) = (%q, %v), want %q", string(txt), err, "photo caption")
		}
	})

	t.Run("timeout_with_non_file_reps_never_emits_data_drop", func(t *testing.T) {
		origHook := receivePromisedFilesHook
		origTimeout := dropPromiseTimeout
		origLogf := dropPromiseLogf
		t.Cleanup(func() {
			receivePromisedFilesHook = origHook
			dropPromiseTimeout = origTimeout
			dropPromiseLogf = origLogf
		})
		dropPromiseTimeout = 40 * time.Millisecond
		dropPromiseLogf = func(string, ...any) {}

		var createdDir string
		receivePromisedFilesHook = func(r, dest, opts, queue id, reader objc.Block) int {
			createdDir = promiseURLToPath(dest)
			// 永不回调 reader，触发超时。
			return 1
		}

		h := &stubPromiseWindowHandler{}
		var (
			pb       id
			delegate id
			provider id
			srcQueue id
		)
		withPool(func() {
			srcQueue = send(send(class("NSOperationQueue"), "alloc"), "init")
			delegate = send(send(class("PosseTestPromiseDelegate"), "alloc"), "init")
			testPromiseMu.Lock()
			testPromiseConfigs[delegate] = testPromiseConfig{
				fileName: "hang.png",
				queue:    srcQueue,
			}
			testPromiseMu.Unlock()
			provider = send(send(class("NSFilePromiseProvider"), "alloc"), "initWithFileType:delegate:",
				uintptr(nsString("public.png")), uintptr(delegate))
			pb = send(class("NSPasteboard"), "pasteboardWithUniqueName")
			send(pb, "writeObjects:", uintptr(nsArray(provider)))

			items := arrayItems(send(pb, "pasteboardItems"))
			// 同步读取的非文件表示非空：若超时回调未检查 timedOut，会误发 DataDrop。
			reps := [][]transfer.Representation{{
				transfer.Bytes(transfer.Text, []byte("fallback text")),
				transfer.Bytes(transfer.PNG, []byte("fake-png")),
			}}
			s := &surface{w: &window{h: h}}
			d := &platform.DataDragEvent{
				Offer:    transfer.Offer{Formats: []transfer.Format{transfer.FileList, transfer.Text}, Operations: transfer.Copy},
				Formats:  []transfer.Format{transfer.FileList, transfer.Text, transfer.PNG},
				HasFiles: true,
			}
			if !s.dropPromises(pb, items, reps, 10, 20, 0, d) {
				t.Fatal("dropPromises returned false")
			}
		})
		defer func() {
			withPool(func() {
				testPromiseMu.Lock()
				delete(testPromiseConfigs, delegate)
				testPromiseMu.Unlock()
				if pb != 0 {
					send(pb, "releaseGlobally")
				}
				release(provider)
				release(delegate)
				release(srcQueue)
			})
		}()

		deadline := time.Now().Add(3 * time.Second)
		var evs []platform.SurfaceEvent
		for time.Now().Before(deadline) {
			evs = h.snapshot()
			if len(evs) >= 2 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if len(evs) != 2 {
			t.Fatalf("events = %+v, want 2 DataDragLeave events", evs)
		}
		for i, ev := range evs {
			if ev.Kind != platform.DataDragLeave {
				t.Fatalf("evs[%d].Kind = %v, want DataDragLeave (must never emit DataDrop on timeout)", i, ev.Kind)
			}
		}
		if createdDir == "" {
			t.Fatal("expected createdDir recorded")
		}
		if _, err := os.Stat(createdDir); !os.IsNotExist(err) {
			t.Fatalf("expected timed-out dir %s removed, stat err=%v", createdDir, err)
		}
	})

	t.Run("mixed_real_file_and_promise_skips_real_receiver", func(t *testing.T) {
		origHook := receivePromisedFilesHook
		t.Cleanup(func() { receivePromisedFilesHook = origHook })

		var hookCalls atomic.Int32
		receivePromisedFilesHook = func(r, dest, opts, queue id, reader objc.Block) int {
			hookCalls.Add(1)
			destDir := promiseURLToPath(dest)
			blk := blockCopy(uintptr(reader))
			go func() {
				defer blockRelease(blk)
				written := filepath.Join(destDir, "promised.png")
				_ = os.WriteFile(written, []byte("promised-bytes"), 0o600)
				withPool(func() {
					callBlock(blk, uintptr(fileURL(written)), 0)
				})
			}()
			return 1
		}

		h := &stubPromiseWindowHandler{}
		var (
			pb       id
			delegate id
			provider id
			srcQueue id
		)
		withPool(func() {
			ptypes := promiseTypes()
			var samplePromise string
			for k := range ptypes {
				samplePromise = k
				break
			}

			srcQueue = send(send(class("NSOperationQueue"), "alloc"), "init")
			delegate = send(send(class("PosseTestPromiseDelegate"), "alloc"), "init")
			testPromiseMu.Lock()
			testPromiseConfigs[delegate] = testPromiseConfig{
				fileName: "promised.png",
				payload:  []byte("promised-bytes"),
				queue:    srcQueue,
			}
			testPromiseMu.Unlock()

			// item 0 同时带 public.file-url 与承诺类型（write[0]=false）；item 1 为纯承诺（write[1]=true）。
			realItem := autorelease(send(send(class("NSPasteboardItem"), "alloc"), "init"))
			send(realItem, "setString:forType:", uintptr(nsString("file:///tmp/real.png")), uintptr(nsString("public.file-url")))
			send(realItem, "setString:forType:", uintptr(nsString("public.png")), uintptr(nsString(samplePromise)))

			provider = send(send(class("NSFilePromiseProvider"), "alloc"), "initWithFileType:delegate:",
				uintptr(nsString("public.png")), uintptr(delegate))

			pb = send(class("NSPasteboard"), "pasteboardWithUniqueName")
			send(pb, "writeObjects:", uintptr(nsArray(realItem, provider)))

			items := arrayItems(send(pb, "pasteboardItems"))
			if len(items) != 2 {
				t.Fatalf("pasteboard items = %d, want 2", len(items))
			}
			reps := [][]transfer.Representation{
				{transfer.Bytes(transfer.FileList, []byte("file:///tmp/real.png"))},
				nil,
			}
			s := &surface{w: &window{h: h}}
			d := &platform.DataDragEvent{
				Offer:    transfer.Offer{Formats: []transfer.Format{transfer.FileList}, Operations: transfer.Copy},
				Formats:  []transfer.Format{transfer.FileList},
				HasFiles: true,
			}
			if !s.dropPromises(pb, items, reps, 30, 40, 0, d) {
				t.Fatal("dropPromises returned false for mixed drag")
			}
		})
		defer func() {
			withPool(func() {
				testPromiseMu.Lock()
				delete(testPromiseConfigs, delegate)
				testPromiseMu.Unlock()
				if pb != 0 {
					send(pb, "releaseGlobally")
				}
				release(provider)
				release(delegate)
				release(srcQueue)
			})
		}()

		var dropEv *platform.SurfaceEvent
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			for _, e := range h.snapshot() {
				if e.Kind == platform.DataDrop {
					ev := e
					dropEv = &ev
					break
				}
			}
			if dropEv != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if dropEv == nil {
			t.Fatal("timed out waiting for mixed DataDrop")
		}
		if got := hookCalls.Load(); got != 1 {
			t.Fatalf("receivePromisedFilesHook called %d times, want 1 (must skip real-file slot)", got)
		}
		files, err := dropEv.Drag.Data.Files()
		if err != nil {
			t.Fatalf("Files() failed: %v", err)
		}
		if len(files) != 2 || files[0] != "/tmp/real.png" || filepath.Base(files[1]) != "promised.png" {
			t.Fatalf("mixed files = %v, want [/tmp/real.png */promised.png]", files)
		}
	})
}

func TestPossePromiseBuildItemsDedupURIList(t *testing.T) {
	// P0-1：剪贴板项同时携带 public.url（已同步读取为 transfer.URIList）与文件承诺，
	// 合并承诺生成的 FileList/URIList 时必须按 Format 去重，用本地 file:// 替换原有 URIList 且绝不 panic。
	promisedPath := "/tmp/posse-drop-promise/drop-1/image 1.png"
	reps := [][]transfer.Representation{{
		transfer.Bytes(transfer.URIList, []byte("https://example.com/remote.png")),
		transfer.Bytes(transfer.Text, []byte("remote caption")),
	}}
	out := buildPromiseDropItems(1, reps, []int{0}, map[int]bool{0: true}, map[int][]string{0: {promisedPath}}, true)
	if len(out) != 1 {
		t.Fatalf("len(out) = %d, want 1", len(out))
	}
	data := transfer.New(out...)
	files, err := data.Files()
	if err != nil || !slices.Equal(files, []string{promisedPath}) {
		t.Fatalf("Files() = (%v, %v), want [%s]", files, err, promisedPath)
	}
	urls, err := data.URLs()
	wantURL := localPathToFileURL(promisedPath)
	if err != nil || !slices.Equal(urls, []string{wantURL}) {
		t.Fatalf("URLs() = (%v, %v), want [%s]", urls, err, wantURL)
	}
	txt, err := data.Read(transfer.Text)
	if err != nil || string(txt) != "remote caption" {
		t.Fatalf("Read(Text) = (%q, %v), want %q", string(txt), err, "remote caption")
	}

	// 原表示同时含 FileList 与 URIList 时同样替换去重，不 panic。
	repsBoth := [][]transfer.Representation{{
		transfer.Bytes(transfer.FileList, []byte("file:///tmp/stale.png")),
		transfer.Bytes(transfer.URIList, []byte("https://example.com/stale.png")),
	}}
	outBoth := buildPromiseDropItems(1, repsBoth, []int{0}, map[int]bool{0: true}, map[int][]string{0: {promisedPath}}, true)
	filesBoth, err := transfer.New(outBoth...).Files()
	if err != nil || !slices.Equal(filesBoth, []string{promisedPath}) {
		t.Fatalf("replaced Files() = (%v, %v), want [%s]", filesBoth, err, promisedPath)
	}
}

func TestPossePromiseMultiFileBeforeSetExpect(t *testing.T) {
	// P1-1：单个 receiver 承诺多个文件，在 setExpect 调用前连续到达 2+ 个文件不得被初始占位 expect=1 截断丢弃。
	t.Run("all_files_arrive_before_setExpect", func(t *testing.T) {
		store := newPromiseStore(t.TempDir(), 24*time.Hour, 50, 1<<20, 16)
		dir, rel, err := store.acquireDir()
		if err != nil {
			t.Fatalf("acquireDir: %v", err)
		}
		f1 := filepath.Join(dir, "1.png")
		f2 := filepath.Join(dir, "2.png")
		f3 := filepath.Join(dir, "3.png")
		for _, f := range []string{f1, f2, f3} {
			_ = os.WriteFile(f, []byte("ok"), 0o600)
		}

		var (
			gotFiles map[int][]string
			doneCh   = make(chan struct{})
		)
		task := newPromiseDropTask(
			&surface{w: &window{h: &stubPromiseWindowHandler{}}},
			store, dir, rel, 1, 5*time.Second,
			func(fn func()) { fn() },
			nil, nil,
			func(files map[int][]string, timedOut bool) {
				if timedOut {
					t.Errorf("unexpected timeout")
				}
				gotFiles = files
				close(doneCh)
			},
		)

		// 3 个文件全部在 setExpect(0, 3) 之前到达。
		task.record(0, f1, nil)
		task.record(0, f2, nil)
		task.record(0, f3, nil)
		select {
		case <-doneCh:
			t.Fatal("task finished before markStarted")
		default:
		}

		task.setExpect(0, 3)
		select {
		case <-doneCh:
			t.Fatal("task finished before markStarted")
		default:
		}

		task.markStarted()
		select {
		case <-doneCh:
		case <-time.After(time.Second):
			t.Fatal("timed out after markStarted")
		}
		if !slices.Equal(gotFiles[0], []string{f1, f2, f3}) {
			t.Fatalf("gotFiles[0] = %v, want [%s %s %s]", gotFiles[0], f1, f2, f3)
		}
	})

	t.Run("two_arrive_before_setExpect_third_arrives_after_markStarted", func(t *testing.T) {
		store := newPromiseStore(t.TempDir(), 24*time.Hour, 50, 1<<20, 16)
		dir, rel, err := store.acquireDir()
		if err != nil {
			t.Fatalf("acquireDir: %v", err)
		}
		f1 := filepath.Join(dir, "1.png")
		f2 := filepath.Join(dir, "2.png")
		f3 := filepath.Join(dir, "3.png")
		for _, f := range []string{f1, f2, f3} {
			_ = os.WriteFile(f, []byte("ok"), 0o600)
		}

		var (
			gotFiles map[int][]string
			doneCh   = make(chan struct{})
		)
		task := newPromiseDropTask(
			&surface{w: &window{h: &stubPromiseWindowHandler{}}},
			store, dir, rel, 1, 5*time.Second,
			func(fn func()) { fn() },
			nil, nil,
			func(files map[int][]string, timedOut bool) {
				if timedOut {
					t.Errorf("unexpected timeout")
				}
				gotFiles = files
				close(doneCh)
			},
		)

		task.record(0, f1, nil)
		task.record(0, f2, nil)
		task.setExpect(0, 3)
		task.markStarted()
		select {
		case <-doneCh:
			t.Fatal("task finished with only 2/3 files")
		default:
		}

		task.record(0, f3, nil)
		select {
		case <-doneCh:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for 3rd file")
		}
		if !slices.Equal(gotFiles[0], []string{f1, f2, f3}) {
			t.Fatalf("gotFiles[0] = %v, want [%s %s %s]", gotFiles[0], f1, f2, f3)
		}
	})
}

func TestPossePairPromiseReceiversAndMixedBuild(t *testing.T) {
	// P1-2：混合拖入时精准配对。
	// item 0: public.file-url + promise (write[0]=false)
	// item 1: promise-only (write[1]=true)
	promised := []int{0, 1}
	write := map[int]bool{0: false, 1: true}

	// 场景 A：AppKit 返回 2 个 receiver（每项一个）-> 跳过 receiver 0，仅激活 receiver 1 并映射到 item 1。
	activeA, targetsA := pairPromiseReceivers(promised, write, 2)
	if !slices.Equal(activeA, []int{1}) || !slices.Equal(targetsA, []int{1}) {
		t.Fatalf("len(receivers)==len(promised): got active=%v targets=%v, want [1] [1]", activeA, targetsA)
	}

	// 场景 B：AppKit 仅对纯承诺项返回 1 个 receiver -> 将 receiver 0 精准配对到 item 1，避免错位丢文件。
	activeB, targetsB := pairPromiseReceivers(promised, write, 1)
	if !slices.Equal(activeB, []int{0}) || !slices.Equal(targetsB, []int{1}) {
		t.Fatalf("len(receivers)<len(promised): got active=%v targets=%v, want [0] [1]", activeB, targetsB)
	}

	reps := [][]transfer.Representation{
		{transfer.Bytes(transfer.FileList, []byte("file:///tmp/real.png"))},
		nil,
	}
	promisedPath := "/tmp/posse-drop-promise/drop-2/only.png"
	out := buildPromiseDropItems(2, reps, targetsB, write, map[int][]string{0: {promisedPath}}, true)
	files, err := transfer.New(out...).Files()
	if err != nil || !slices.Equal(files, []string{"/tmp/real.png", promisedPath}) {
		t.Fatalf("mixed paired Files() = (%v, %v), want [/tmp/real.png %s]", files, err, promisedPath)
	}

	// 场景 C：AppKit 返回的 receiver 多于 promised -> 跳过 write=false，多余 receiver 标记为 -1 走兜底补齐。
	activeC, targetsC := pairPromiseReceivers(promised, write, 3)
	if !slices.Equal(activeC, []int{1, 2}) || !slices.Equal(targetsC, []int{1, -1}) {
		t.Fatalf("len(receivers)>len(promised): got active=%v targets=%v, want [1 2] [1 -1]", activeC, targetsC)
	}
	extraPath := "/tmp/posse-drop-promise/drop-2/extra.png"
	outC := buildPromiseDropItems(2, reps, targetsC, write, map[int][]string{0: {promisedPath}, 1: {extraPath}}, false)
	filesC, err := transfer.New(outC...).Files()
	if err != nil || !slices.Equal(filesC, []string{"/tmp/real.png", promisedPath, extraPath}) {
		t.Fatalf("extra receiver Files() = (%v, %v), want [/tmp/real.png %s %s]", filesC, err, promisedPath, extraPath)
	}
}

func TestPossePromiseLateDirectoryBundleCleanupAndPathGuard(t *testing.T) {
	origLogf := dropPromiseLogf
	dropPromiseLogf = func(string, ...any) {}
	t.Cleanup(func() { dropPromiseLogf = origLogf })

	t.Run("late_rtfd_bundle_removed_on_timeout", func(t *testing.T) {
		store := newPromiseStore(t.TempDir(), 24*time.Hour, 50, 1<<20, 16)
		dir, rel, err := store.acquireDir()
		if err != nil {
			t.Fatalf("acquireDir: %v", err)
		}
		doneCh := make(chan struct{})
		task := newPromiseDropTask(
			&surface{w: &window{h: &stubPromiseWindowHandler{}}},
			store, dir, rel, 1, 30*time.Millisecond,
			func(fn func()) { fn() },
			nil, nil,
			func(map[int][]string, bool) { close(doneCh) },
		)
		task.markStarted()
		<-doneCh

		// 模拟超时后来源应用晚到写入一个非空 .rtfd 目录包。
		bundle := filepath.Join(dir, "Note.rtfd")
		if err := os.MkdirAll(bundle, 0o700); err != nil {
			t.Fatalf("mkdir bundle: %v", err)
		}
		if err := os.WriteFile(filepath.Join(bundle, "TXT.rtf"), []byte("rtf"), 0o600); err != nil {
			t.Fatalf("write rtf: %v", err)
		}
		if err := os.WriteFile(filepath.Join(bundle, "img.png"), []byte("png"), 0o600); err != nil {
			t.Fatalf("write img: %v", err)
		}

		task.record(0, bundle, nil)
		if _, err := os.Stat(bundle); !os.IsNotExist(err) {
			t.Fatalf("expected late .rtfd bundle removed by os.RemoveAll, stat err=%v", err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("expected empty parent dir removed, stat err=%v", err)
		}
	})

	t.Run("normal_record_rejects_outside_and_escape_symlink", func(t *testing.T) {
		store := newPromiseStore(t.TempDir(), 24*time.Hour, 50, 1<<20, 16)
		dir, rel, err := store.acquireDir()
		if err != nil {
			t.Fatalf("acquireDir: %v", err)
		}
		outsideDir := t.TempDir()
		outsideFile := filepath.Join(outsideDir, "secret.txt")
		if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
			t.Fatalf("write outside: %v", err)
		}
		escapeLink := filepath.Join(dir, "escape.txt")
		if err := os.Symlink(outsideFile, escapeLink); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		insideFile := filepath.Join(dir, "ok.png")
		if err := os.WriteFile(insideFile, []byte("ok"), 0o600); err != nil {
			t.Fatalf("write inside: %v", err)
		}

		var (
			gotFiles map[int][]string
			doneCh   = make(chan struct{})
		)
		task := newPromiseDropTask(
			&surface{w: &window{h: &stubPromiseWindowHandler{}}},
			store, dir, rel, 3, 5*time.Second,
			func(fn func()) { fn() },
			nil, nil,
			func(files map[int][]string, timedOut bool) {
				if timedOut {
					t.Errorf("unexpected timeout")
				}
				gotFiles = files
				close(doneCh)
			},
		)
		task.setExpect(0, 1)
		task.setExpect(1, 1)
		task.setExpect(2, 1)
		task.markStarted()

		task.record(0, outsideFile, nil)
		task.record(1, escapeLink, nil)
		task.record(2, insideFile, nil)

		select {
		case <-doneCh:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for task completion")
		}
		if len(gotFiles[0]) != 0 || len(gotFiles[1]) != 0 {
			t.Fatalf("outside/escape paths must not be recorded: got %v", gotFiles)
		}
		if !slices.Equal(gotFiles[2], []string{insideFile}) {
			t.Fatalf("gotFiles[2] = %v, want [%s]", gotFiles[2], insideFile)
		}
		if _, err := os.Stat(outsideFile); err != nil {
			t.Fatalf("outside file must remain untouched: %v", err)
		}
	})
}

func TestPossePromiseStoreAcquireDirConcurrentPrune(t *testing.T) {
	// P2-2：acquireDir 将 MkdirTemp 与 active 登记放入同一 ps.mu 临界区，
	// 并发 prune 绝不能误删刚分配的活跃目录。
	base := t.TempDir()
	store := newPromiseStore(base, time.Nanosecond, 1, 1, 1)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				store.prune(time.Now().Add(time.Hour), "")
			}
		}
	}()

	for range 40 {
		dir, rel, err := store.acquireDir()
		if err != nil {
			t.Fatalf("acquireDir: %v", err)
		}
		if _, err := os.Stat(dir); err != nil {
			rel()
			close(stop)
			wg.Wait()
			t.Fatalf("active dir %s vanished during concurrent prune: %v", dir, err)
		}
		rel()
	}
	close(stop)
	wg.Wait()
}
