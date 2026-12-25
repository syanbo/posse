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
				Offer:    transfer.Offer{Formats: []transfer.Format{transfer.FileList}, Operations: transfer.Copy},
				Formats:  []transfer.Format{transfer.FileList},
				HasFiles: true,
			}
			if !s.dropPromises(pb, items, make([][]transfer.Representation, len(items)), 123, 456, platform.ModShift, d) {
				t.Fatal("dropPromises returned false for real NSFilePromiseProvider pasteboard")
			}

			go func() {
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					evs := h.snapshot()
					if len(evs) > 0 {
						postDone.Do(func() { doneCh <- evs[0] })
						return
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
			if len(evs) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if len(evs) != 1 || evs[0].Kind != platform.DataDragLeave {
			t.Fatalf("events = %+v, want single DataDragLeave", evs)
		}
		if createdDir == "" {
			t.Fatal("expected createdDir recorded")
		}
		if _, err := os.Stat(createdDir); !os.IsNotExist(err) {
			t.Fatalf("expected failed promise dir %s cleaned up, stat err=%v", createdDir, err)
		}
	})
}
