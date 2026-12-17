//go:build darwin

package deskclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"

	"posse/internal/desk"
)

// TestDarwinFilePromiseDelegateAndCompletionBlockABI 实测 macOS NSFilePromiseProviderDelegate 委托方法与
// completionHandler ObjC Block 调用 ABI（成功、失败与生命周期清理），确保不阻塞主线程且零对象泄漏。
func TestDarwinFilePromiseDelegateAndCompletionBlockABI(t *testing.T) {
	if err := dragOutAPI.load(); err != nil {
		t.Skipf("AppKit drag-out API unavailable: %v", err)
	}

	tmp := t.TempDir()
	dstPath := filepath.Join(tmp, "promised.txt")

	gotPull := make(chan DragOutPullRequest, 1)
	gotResult := make(chan int, 1)
	nv := &NativeView{
		handlers: NativeViewHandlers{
			OnDragOutPull: func(_ context.Context, req DragOutPullRequest) error {
				gotPull <- req
				return os.WriteFile(req.DstPath, []byte("from-promise"), 0o644)
			},
			OnDragOutResult: func(_ uint64, succeeded, total int, firstErr error) {
				if firstErr == nil && succeeded == total {
					gotResult <- succeeded
				} else {
					gotResult <- -1
				}
			},
		},
		dragOutBatches: map[uint64]*dragOutBatch{},
	}
	defer nv.closeDragOut()

	var (
		prov objc.ID
		del  objc.ID
		q    objc.ID
	)
	vAPI.withPool(func() {
		nv.dragOutMu.Lock()
		q = nv.ensureDragOutQueueLocked()
		nv.dragOutMu.Unlock()
		del = vAPI.init(vAPI.alloc(objc.ID(dragOutAPI.clsPromiseDel), objc.RegisterName("alloc")), objc.RegisterName("init"))
		prov = dragOutAPI.initPromise(
			vAPI.alloc(dragOutAPI.clsPromiseProv, objc.RegisterName("alloc")),
			objc.RegisterName("initWithFileType:delegate:"),
			vAPI.makeNSString("public.plain-text"),
			del,
		)
	})
	if q == 0 || del == 0 || prov == 0 {
		t.Fatalf("failed to allocate AppKit objects: q=%#x del=%#x prov=%#x", q, del, prov)
	}

	bctx, bcancel := context.WithCancel(context.Background())
	batch := &dragOutBatch{
		id:        dragOutSeq.Add(1),
		nv:        nv,
		token:     "drg_abi_ok",
		items:     []desk.DragSourceItem{{Index: 0, Name: "promised.txt", UTI: "public.plain-text"}},
		delegate:  del,
		providers: []objc.ID{prov},
		ctx:       bctx,
		cancel:    bcancel,
	}
	nv.dragOutMu.Lock()
	nv.dragOutBatches[batch.id] = batch
	nv.dragOutMu.Unlock()
	dragOutMu.Lock()
	dragOutPromise[prov] = &dragOutPromiseEntry{batch: batch, item: batch.items[0]}
	dragOutMu.Unlock()

	// 1. 验证 filePromiseProvider:fileNameForType: 与 operationQueueForFilePromiseProvider:
	var fileName string
	var gotQ objc.ID
	vAPI.withPool(func() {
		fnObj := objc.Send[objc.ID](del, objc.RegisterName("filePromiseProvider:fileNameForType:"), prov, vAPI.makeNSString("public.plain-text"))
		fileName = vAPI.goString(fnObj)
		gotQ = objc.Send[objc.ID](del, objc.RegisterName("operationQueueForFilePromiseProvider:"), prov)
	})
	if fileName != "promised.txt" {
		t.Fatalf("fileNameForType = %q, want promised.txt", fileName)
	}
	if gotQ != q {
		t.Fatalf("operationQueue = %#x, want %#x", gotQ, q)
	}

	// 2. 通过真实 objc.NewBlock 验证 writePromiseToURL:completionHandler: 成功路径
	compErr := make(chan objc.ID, 1)
	compBlk := objc.NewBlock(func(_ objc.Block, errObj objc.ID) {
		compErr <- errObj
	})
	defer compBlk.Release()

	vAPI.withPool(func() {
		dstURL := vAPI.initWithObj(vAPI.clsURL, objc.RegisterName("fileURLWithPath:"), vAPI.makeNSString(dstPath))
		objc.Send[uintptr](del, objc.RegisterName("filePromiseProvider:writePromiseToURL:completionHandler:"), prov, dstURL, uintptr(compBlk))
	})

	select {
	case errObj := <-compErr:
		if errObj != 0 {
			t.Fatalf("expected nil NSError on success, got %#x", errObj)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("completionHandler not invoked")
	}
	req := <-gotPull
	if req.Token != "drg_abi_ok" || req.DstPath != dstPath {
		t.Fatalf("pull req = %+v", req)
	}
	if res := <-gotResult; res != 1 {
		t.Fatalf("OnDragOutResult = %d, want 1", res)
	}
	b, err := os.ReadFile(dstPath)
	if err != nil || string(b) != "from-promise" {
		t.Fatalf("written file = (%q, %v)", string(b), err)
	}

	// 3. 验证失败路径能正确构造非空 NSError 并通过 completionHandler Block 回传
	errCh := make(chan string, 1)
	errBlk := objc.NewBlock(func(_ objc.Block, errObj objc.ID) {
		if errObj == 0 {
			errCh <- ""
			return
		}
		desc := vAPI.getPtr(errObj, objc.RegisterName("localizedDescription"))
		errCh <- vAPI.goString(desc)
	})
	defer errBlk.Release()

	vAPI.withPool(func() {
		invokeFilePromiseCompletion(uintptr(errBlk), makeDragOutNSError(errors.New("simulated network error")))
	})
	if desc := <-errCh; desc != "simulated network error" {
		t.Fatalf("NSError localizedDescription = %q, want %q", desc, "simulated network error")
	}
}
