//go:build darwin

package deskclient

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	"posse/internal/desk"
)

const (
	// MF-DO-1：过期超时对齐服务端 deskDragOfferTTL（3 分钟），避免用户在 Finder 同名冲突弹窗停留超过 20s 误过期。
	dragOutIdleExpireTimeout   = 3 * time.Minute
	dragOutNextPromiseTimeout  = 3 * time.Minute
	dragOutErrSettleTimeout    = 2 * time.Second
	dragOutOperationCopyMask   = uint64(1)
	dragOutNSErrorDomain       = "com.dengbo.posse.dragout"
	dragOutLocalizedDescKey    = "NSLocalizedDescription"
	dragOutDefaultFallbackName = "file"
)

type dragOutObjCAPI struct {
	once sync.Once
	err  error

	clsPromiseProv objc.ID
	clsDragItem    objc.ID
	clsOpQueue     objc.ID
	clsWorkspace   objc.ID
	clsUTType      objc.ID
	clsError       objc.ID
	clsDict        objc.ID
	clsSrc         objc.Class
	clsPromiseDel  objc.Class

	// MF-DO-1：NSFilePromiseProvider.delegate 为 AppKit weak 引用，使用进程级常驻单例 delegate 与兜底串行队列，
	// 确保任何存活于 Finder 中的 Promise 在观看窗关闭或超时后仍可安全回调并回传 NSError，杜绝 weak 悬空与返回 nil 队列崩溃。
	sharedDelegate objc.ID
	fallbackQueue  objc.ID

	beginDrag   func(objc.ID, objc.SEL, objc.ID, objc.ID, objc.ID) objc.ID
	initPromise func(objc.ID, objc.SEL, objc.ID, objc.ID) objc.ID
	dictWithObj func(objc.ID, objc.SEL, objc.ID, objc.ID) objc.ID
	errWithDom  func(objc.ID, objc.SEL, objc.ID, int64, objc.ID) objc.ID
	setInt      func(objc.ID, objc.SEL, int64)
}

type dragOutBatch struct {
	id        uint64
	nv        *NativeView
	token     string
	items     []desk.DragSourceItem
	providers []objc.ID

	ctx    context.Context
	cancel context.CancelFunc

	mu          sync.Mutex
	finalized   bool
	dropped     bool
	reported    bool
	started     int
	finished    int
	succeeded   int
	firstErr    error
	expireTimer *time.Timer
}

type dragOutPromiseEntry struct {
	batch *dragOutBatch
	item  desk.DragSourceItem
}

type dragOutSourceEntry struct {
	nv    *NativeView
	batch *dragOutBatch
}

type objcBlockLiteral struct {
	isa      uintptr
	flags    int32
	reserved int32
	invoke   uintptr
}

var (
	dragOutAPI     dragOutObjCAPI
	dragOutSeq     atomic.Uint64
	dragOutMu      sync.Mutex
	dragOutSources = map[objc.ID]*dragOutSourceEntry{}
	dragOutPromise = map[objc.ID]*dragOutPromiseEntry{}
)

func (a *dragOutObjCAPI) load() error {
	a.once.Do(func() {
		if err := vAPI.load(); err != nil {
			a.err = err
			return
		}
		_, _ = purego.Dlopen("/System/Library/Frameworks/UniformTypeIdentifiers.framework/UniformTypeIdentifiers", purego.RTLD_GLOBAL|purego.RTLD_NOW)

		purego.RegisterFunc(&a.beginDrag, vAPI.msgSend)
		purego.RegisterFunc(&a.initPromise, vAPI.msgSend)
		purego.RegisterFunc(&a.dictWithObj, vAPI.msgSend)
		purego.RegisterFunc(&a.errWithDom, vAPI.msgSend)
		purego.RegisterFunc(&a.setInt, vAPI.msgSend)

		a.clsPromiseProv = objc.ID(objc.GetClass("NSFilePromiseProvider"))
		a.clsDragItem = objc.ID(objc.GetClass("NSDraggingItem"))
		a.clsOpQueue = objc.ID(objc.GetClass("NSOperationQueue"))
		a.clsWorkspace = objc.ID(objc.GetClass("NSWorkspace"))
		a.clsUTType = objc.ID(objc.GetClass("UTType"))
		a.clsError = objc.ID(objc.GetClass("NSError"))
		a.clsDict = objc.ID(objc.GetClass("NSDictionary"))
		if a.clsPromiseProv == 0 || a.clsDragItem == 0 || a.clsOpQueue == 0 {
			a.err = errors.New("deskclient: NSFilePromiseProvider AppKit classes unavailable")
			return
		}

		var srcProtos []*objc.Protocol
		if p := objc.GetProtocol("NSDraggingSource"); p != nil {
			srcProtos = append(srcProtos, p)
		}
		srcCls, err := objc.RegisterClass(
			"PosseDeskDragOutSource",
			objc.GetClass("NSObject"),
			srcProtos,
			nil,
			[]objc.MethodDef{
				{
					Cmd: objc.RegisterName("draggingSession:sourceOperationMaskForDraggingContext:"),
					Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID, _ int64) uint64 {
						return dragOutOperationCopyMask
					},
				},
				{
					Cmd: objc.RegisterName("draggingSession:endedAtPoint:operation:"),
					Fn:  dragOutSourceEnded,
				},
			},
		)
		if err != nil {
			a.err = err
			return
		}
		a.clsSrc = srcCls

		var delProtos []*objc.Protocol
		if p := objc.GetProtocol("NSFilePromiseProviderDelegate"); p != nil {
			delProtos = append(delProtos, p)
		}
		delCls, err := objc.RegisterClass(
			"PosseDeskFilePromiseDelegate",
			objc.GetClass("NSObject"),
			delProtos,
			nil,
			[]objc.MethodDef{
				{
					Cmd: objc.RegisterName("filePromiseProvider:fileNameForType:"),
					Fn:  filePromiseFileNameForType,
				},
				{
					Cmd: objc.RegisterName("operationQueueForFilePromiseProvider:"),
					Fn:  filePromiseOperationQueue,
				},
				{
					Cmd: objc.RegisterName("filePromiseProvider:writePromiseToURL:completionHandler:"),
					Fn:  filePromiseWriteToURL,
				},
			},
		)
		if err != nil {
			a.err = err
			return
		}
		a.clsPromiseDel = delCls

		vAPI.withPool(func() {
			a.sharedDelegate = vAPI.init(vAPI.alloc(objc.ID(delCls), objc.RegisterName("alloc")), objc.RegisterName("init"))
			q := vAPI.init(vAPI.alloc(a.clsOpQueue, objc.RegisterName("alloc")), objc.RegisterName("init"))
			if q != 0 {
				a.setInt(q, objc.RegisterName("setMaxConcurrentOperationCount:"), 1)
				vAPI.setPtr(q, objc.RegisterName("setName:"), uintptr(vAPI.makeNSString("com.dengbo.posse.dragout.fallback")))
				a.fallbackQueue = q
			}
		})
		if a.sharedDelegate == 0 || a.fallbackQueue == 0 {
			a.err = errors.New("deskclient: failed to initialize drag-out singleton delegate/queue")
			return
		}
	})
	return a.err
}

// invokeFilePromiseCompletion 直接按 Darwin Block ABI 调用 AppKit 传入的 completionHandler(NSError *)。
func invokeFilePromiseCompletion(blockPtr uintptr, nsErr objc.ID) {
	if blockPtr == 0 {
		return
	}
	invokeAddr := readWord(blockPtr + unsafe.Offsetof(objcBlockLiteral{}.invoke))
	if invokeAddr == 0 {
		return
	}
	purego.SyscallN(invokeAddr, blockPtr, uintptr(nsErr))
}

func makeDragOutNSError(err error) objc.ID {
	if err == nil || dragOutAPI.clsError == 0 {
		return 0
	}
	var userInfo objc.ID
	if dragOutAPI.clsDict != 0 {
		msg := vAPI.makeNSString(err.Error())
		key := vAPI.makeNSString(dragOutLocalizedDescKey)
		if msg != 0 && key != 0 {
			userInfo = dragOutAPI.dictWithObj(dragOutAPI.clsDict, objc.RegisterName("dictionaryWithObject:forKey:"), msg, key)
		}
	}
	dom := vAPI.makeNSString(dragOutNSErrorDomain)
	if dom == 0 {
		return 0
	}
	return dragOutAPI.errWithDom(dragOutAPI.clsError, objc.RegisterName("errorWithDomain:code:userInfo:"), dom, 1, userInfo)
}

func dragOutIconForItem(item desk.DragSourceItem) objc.ID {
	if dragOutAPI.clsWorkspace != 0 && dragOutAPI.clsUTType != 0 {
		uti := item.UTI
		if uti == "" {
			if item.IsDir {
				uti = "public.folder"
			} else {
				uti = "public.data"
			}
		}
		if ut := vAPI.initWithObj(dragOutAPI.clsUTType, objc.RegisterName("typeWithIdentifier:"), vAPI.makeNSString(uti)); ut != 0 {
			if ws := vAPI.getPtr(dragOutAPI.clsWorkspace, objc.RegisterName("sharedWorkspace")); ws != 0 {
				if icon := vAPI.initWithObj(ws, objc.RegisterName("iconForContentType:"), ut); icon != 0 {
					return icon
				}
			}
		}
	}
	if vAPI.clsImage != 0 {
		name := "NSMultipleDocuments"
		if item.IsDir {
			name = "NSFolder"
		}
		return vAPI.initWithObj(vAPI.clsImage, objc.RegisterName("imageNamed:"), vAPI.makeNSString(name))
	}
	return 0
}

func (nv *NativeView) ensureDragOutQueueLocked() objc.ID {
	if nv.dragOutQueue != 0 {
		return nv.dragOutQueue
	}
	if dragOutAPI.clsOpQueue == 0 {
		return 0
	}
	q := vAPI.init(vAPI.alloc(dragOutAPI.clsOpQueue, objc.RegisterName("alloc")), objc.RegisterName("init"))
	if q == 0 {
		return 0
	}
	// 串行队列确保多文件拖出按序逐一兑现，既不阻塞 Finder/Posse 主线程，又便于拥塞退让与统一进度回报。
	dragOutAPI.setInt(q, objc.RegisterName("setMaxConcurrentOperationCount:"), 1)
	vAPI.setPtr(q, objc.RegisterName("setName:"), uintptr(vAPI.makeNSString("com.dengbo.posse.dragout")))
	nv.dragOutQueue = q
	return q
}

// reportOnce 确保每个曾启动过拉取的批次无论正常完成、用户中途取消还是目标应用仅兑现部分 Promise，
// 都会且仅会向业务层回调一次 OnDragOutResult，杜绝底部 pullBusy 浮层永久卡死（MF-DO-2）。
func (b *dragOutBatch) reportOnce(fallbackErr error) {
	b.mu.Lock()
	if b.reported || b.started == 0 {
		b.mu.Unlock()
		return
	}
	b.reported = true
	succeeded := b.succeeded
	total := len(b.items)
	reportErr := b.firstErr
	if reportErr == nil {
		reportErr = fallbackErr
	}
	nv := b.nv
	b.mu.Unlock()

	if nv != nil && nv.handlers.OnDragOutResult != nil {
		nv.handlers.OnDragOutResult(b.id, succeeded, total, reportErr)
	}
}

func (b *dragOutBatch) finalize() {
	b.mu.Lock()
	if b.finalized {
		b.mu.Unlock()
		return
	}
	b.finalized = true
	if b.expireTimer != nil {
		b.expireTimer.Stop()
		b.expireTimer = nil
	}
	provs := b.providers
	b.providers = nil
	b.mu.Unlock()

	var ctxErr error
	if b.ctx != nil {
		ctxErr = b.ctx.Err()
	}
	b.reportOnce(ctxErr)

	if b.cancel != nil {
		b.cancel()
	}

	dragOutMu.Lock()
	for _, p := range provs {
		delete(dragOutPromise, p)
	}
	dragOutMu.Unlock()

	if b.nv != nil {
		b.nv.dragOutMu.Lock()
		delete(b.nv.dragOutBatches, b.id)
		b.nv.dragOutMu.Unlock()
	}

	vAPI.withPool(func() {
		for _, p := range provs {
			if p != 0 {
				vAPI.release(p, objc.RegisterName("release"))
			}
		}
	})
}

func (b *dragOutBatch) armExpireTimerLocked(d time.Duration) {
	if b.finalized {
		return
	}
	if b.expireTimer != nil {
		b.expireTimer.Stop()
	}
	b.expireTimer = time.AfterFunc(d, func() {
		b.finalize()
	})
}

func dragOutSourceEnded(self objc.ID, _ objc.SEL, _ objc.ID, _ nsPoint, op uint64) {
	dragOutMu.Lock()
	se := dragOutSources[self]
	delete(dragOutSources, self)
	dragOutMu.Unlock()

	if se != nil {
		if se.nv != nil {
			se.nv.dragOutActive.Store(false)
		}
		if se.batch != nil {
			if op == 0 {
				// 用户取消拖出或落点无效：零字节传输并立即回收 delegate 与 provider
				se.batch.finalize()
			} else {
				se.batch.mu.Lock()
				se.batch.dropped = true
				if se.batch.started == 0 && !se.batch.finalized {
					se.batch.armExpireTimerLocked(dragOutIdleExpireTimeout)
				}
				se.batch.mu.Unlock()
			}
		}
	}

	vAPI.withPool(func() {
		vAPI.release(self, objc.RegisterName("release"))
	})
}

func filePromiseFileNameForType(_ objc.ID, _ objc.SEL, provider objc.ID, _ objc.ID) objc.ID {
	dragOutMu.Lock()
	entry := dragOutPromise[provider]
	dragOutMu.Unlock()
	name := dragOutDefaultFallbackName
	if entry != nil && entry.item.Name != "" {
		name = entry.item.Name
	}
	return vAPI.makeNSString(name)
}

func filePromiseOperationQueue(_ objc.ID, _ objc.SEL, provider objc.ID) objc.ID {
	dragOutMu.Lock()
	entry := dragOutPromise[provider]
	dragOutMu.Unlock()
	if entry != nil && entry.batch != nil && entry.batch.nv != nil {
		nv := entry.batch.nv
		nv.dragOutMu.Lock()
		q := nv.dragOutQueue
		nv.dragOutMu.Unlock()
		if q != 0 {
			return q
		}
	}
	// MF-DO-1：永不返回 0，确保会话已关闭或过期后的迟到 Promise 仍可安全调度并回传 NSError。
	return dragOutAPI.fallbackQueue
}

// filePromiseWriteToURL 运行在后台串行 NSOperationQueue 线程中，不阻塞 Finder 或 Posse 主线程；
// 拉取完成后立即同步调用 AppKit 传入的 completionHandler Block 通知目标应用落地结果。
func filePromiseWriteToURL(_ objc.ID, _ objc.SEL, provider objc.ID, dstURL objc.ID, completionHandler uintptr) {
	dragOutMu.Lock()
	entry := dragOutPromise[provider]
	dragOutMu.Unlock()

	vAPI.withPool(func() {
		if entry == nil || entry.batch == nil || entry.batch.nv == nil {
			invokeFilePromiseCompletion(completionHandler, makeDragOutNSError(errors.New("drag-out session expired")))
			return
		}
		batch := entry.batch
		nv := batch.nv

		batch.mu.Lock()
		if batch.finalized {
			batch.mu.Unlock()
			invokeFilePromiseCompletion(completionHandler, makeDragOutNSError(context.Canceled))
			return
		}
		if batch.expireTimer != nil {
			batch.expireTimer.Stop()
			batch.expireTimer = nil
		}
		ordinal := batch.started
		batch.started++
		batch.mu.Unlock()

		var dstPath string
		if dstURL != 0 {
			if resolved := vAPI.getPtr(dstURL, objc.RegisterName("filePathURL")); resolved != 0 {
				dstURL = resolved
			}
			dstPath = vAPI.goString(vAPI.getPtr(dstURL, objc.RegisterName("path")))
		}

		var pullErr error
		if dstPath == "" {
			pullErr = errors.New("empty file promise destination path")
		} else if nv.handlers.OnDragOutPull == nil {
			pullErr = errors.New("drag-out pull handler unavailable")
		} else {
			pullErr = nv.handlers.OnDragOutPull(batch.ctx, DragOutPullRequest{
				BatchID:     batch.id,
				Token:       batch.token,
				Item:        entry.item,
				ItemOrdinal: ordinal,
				BatchCount:  len(batch.items),
				DstPath:     dstPath,
			})
		}

		invokeFilePromiseCompletion(completionHandler, makeDragOutNSError(pullErr))

		batch.mu.Lock()
		batch.finished++
		if pullErr == nil {
			batch.succeeded++
		} else if batch.firstErr == nil {
			batch.firstErr = pullErr
		}
		cancelled := batch.ctx.Err() != nil
		allDone := batch.finished >= len(batch.items) || cancelled
		if !allDone && !batch.finalized {
			if pullErr != nil {
				// MF-DO-2：首文件失败后 Finder 通常直接中止后续条目，缩短收口等待避免浮层久挂。
				batch.armExpireTimerLocked(dragOutErrSettleTimeout)
			} else {
				batch.armExpireTimerLocked(dragOutNextPromiseTimeout)
			}
		}
		batch.mu.Unlock()

		if allDone {
			batch.reportOnce(batch.ctx.Err())
			batch.finalize()
		}
	})
}

// SetRemoteDragOffer 更新远端正在拖起的文件报价；传 nil 或左键已松开时不会装载。
func (nv *NativeView) SetRemoteDragOffer(offer *desk.DragSourceOffer) {
	if nv == nil {
		return
	}
	nv.dragOutMu.Lock()
	nv.dragOut.SetOffer(offer)
	nv.dragOutMu.Unlock()
}

// CancelDragOut 取消指定或全部在途的远端→本机拖出拉取批次（供 UI 取消按钮与窗口关闭使用）。
func (nv *NativeView) CancelDragOut() {
	if nv == nil {
		return
	}
	nv.dragOutMu.Lock()
	batches := make([]*dragOutBatch, 0, len(nv.dragOutBatches))
	for _, b := range nv.dragOutBatches {
		batches = append(batches, b)
	}
	nv.dragOutMu.Unlock()
	for _, b := range batches {
		if b.cancel != nil {
			b.cancel()
		}
	}
}

func (nv *NativeView) closeDragOut() {
	nv.CancelDragOut()
	nv.dragOutMu.Lock()
	nv.dragOut.OnLeftUp()
	q := nv.dragOutQueue
	nv.dragOutQueue = 0
	batches := make([]*dragOutBatch, 0, len(nv.dragOutBatches))
	for _, b := range nv.dragOutBatches {
		batches = append(batches, b)
	}
	nv.dragOutBatches = nil
	nv.dragOutMu.Unlock()

	for _, b := range batches {
		b.mu.Lock()
		unstarted := b.started == 0
		b.mu.Unlock()
		if unstarted {
			b.finalize()
		}
	}
	if q != 0 {
		vAPI.withPool(func() {
			vAPI.voidCall(q, objc.RegisterName("cancelAllOperations"))
			vAPI.release(q, objc.RegisterName("release"))
		})
	}
}

// beginLocalDragOut 在 mouseDragged: 越过窗口边缘时于主线程同步启动本机原生 NSDraggingSession（NSFilePromiseProvider）。
func (nv *NativeView) beginLocalDragOut(self objc.ID, ev objc.ID, pt nsPoint, offer *desk.DragSourceOffer) bool {
	if nv == nil || self == 0 || ev == 0 || offer == nil || len(offer.Items) == 0 {
		return false
	}
	if nv.handlers.OnDragOutPull == nil {
		return false
	}
	if err := dragOutAPI.load(); err != nil {
		return false
	}
	if !nv.dragOutActive.CompareAndSwap(false, true) {
		return false
	}

	started := false
	vAPI.withPool(func() {
		nv.dragOutMu.Lock()
		q := nv.ensureDragOutQueueLocked()
		nv.dragOutMu.Unlock()
		if q == 0 {
			return
		}

		del := dragOutAPI.sharedDelegate
		if del == 0 {
			return
		}
		bctx, bcancel := context.WithCancel(context.Background())
		batch := &dragOutBatch{
			id:     dragOutSeq.Add(1),
			nv:     nv,
			token:  offer.Token,
			items:  append([]desk.DragSourceItem(nil), offer.Items...),
			ctx:    bctx,
			cancel: bcancel,
		}

		dragItems := make([]uintptr, 0, len(offer.Items))
		provs := make([]objc.ID, 0, len(offer.Items))
		acceptedItems := make([]desk.DragSourceItem, 0, len(offer.Items))
		for idx, item := range offer.Items {
			uti := item.UTI
			if uti == "" {
				if item.IsDir {
					uti = "public.folder"
				} else {
					uti = "public.data"
				}
			}
			prov := dragOutAPI.initPromise(
				vAPI.alloc(dragOutAPI.clsPromiseProv, objc.RegisterName("alloc")),
				objc.RegisterName("initWithFileType:delegate:"),
				vAPI.makeNSString(uti),
				del,
			)
			if prov == 0 {
				continue
			}
			di := vAPI.initWithObj(
				vAPI.alloc(dragOutAPI.clsDragItem, objc.RegisterName("alloc")),
				objc.RegisterName("initWithPasteboardWriter:"),
				prov,
			)
			if di == 0 {
				vAPI.release(prov, objc.RegisterName("release"))
				continue
			}
			icon := dragOutIconForItem(item)
			itemFrame := nsRect{
				Origin: nsPoint{X: pt.X - 24 + float64(idx*3), Y: pt.Y - 24 - float64(idx*3)},
				Size:   nsSize{W: 48, H: 48},
			}
			objc.Send[uintptr](di, objc.RegisterName("setDraggingFrame:contents:"), itemFrame, icon)
			provs = append(provs, prov)
			acceptedItems = append(acceptedItems, item)
			dragItems = append(dragItems, uintptr(di))
		}
		if len(dragItems) == 0 {
			bcancel()
			return
		}
		batch.items = acceptedItems
		batch.providers = provs

		itemsArr := vAPI.arrayCount(vAPI.clsArray, objc.RegisterName("arrayWithObjects:count:"), unsafe.Pointer(&dragItems[0]), len(dragItems))
		for _, raw := range dragItems {
			vAPI.release(objc.ID(raw), objc.RegisterName("release"))
		}
		if itemsArr == 0 {
			batch.finalize()
			return
		}

		src := vAPI.init(vAPI.alloc(objc.ID(dragOutAPI.clsSrc), objc.RegisterName("alloc")), objc.RegisterName("init"))
		if src == 0 {
			batch.finalize()
			return
		}

		dragOutMu.Lock()
		for i, p := range provs {
			dragOutPromise[p] = &dragOutPromiseEntry{batch: batch, item: batch.items[i]}
		}
		dragOutSources[src] = &dragOutSourceEntry{nv: nv, batch: batch}
		dragOutMu.Unlock()

		nv.dragOutMu.Lock()
		if nv.dragOutBatches == nil {
			nv.dragOutBatches = map[uint64]*dragOutBatch{}
		}
		nv.dragOutBatches[batch.id] = batch
		nv.dragOutMu.Unlock()

		sess := dragOutAPI.beginDrag(
			self,
			objc.RegisterName("beginDraggingSessionWithItems:event:source:"),
			itemsArr,
			ev,
			src,
		)
		if sess == 0 {
			dragOutMu.Lock()
			delete(dragOutSources, src)
			dragOutMu.Unlock()
			vAPI.release(src, objc.RegisterName("release"))
			batch.finalize()
			return
		}
		vAPI.setBool(sess, objc.RegisterName("setAnimatesToStartingPositionsOnCancelOrFail:"), false)
		started = true
	})

	if !started {
		nv.dragOutActive.Store(false)
		return false
	}

	// 启动本机拖放会话后立刻清理本地按住的左键记录，并回调业务层向远端发 Esc + LeftUp 取消远端拖拽。
	nv.mu.Lock()
	delete(nv.heldButtons, desk.ButtonLeft)
	lx, ly := nv.lastX, nv.lastY
	nv.mu.Unlock()
	if nv.handlers.OnDragOutStart != nil {
		go nv.handlers.OnDragOutStart(*offer, lx, ly)
	}
	return true
}
