# 023: MyGo 编辑器历史副本、样式表、富文本节点与终端缓存长驻内存滞留

日期：2026-12-29 · 级别：P1 · 模块：`third_party/mygo` · 修复：`30869959`

## 现象

Posse 桌面端长驻运行后，`phys_footprint` 随外部文件重载、大块文本编辑、状态持续刷新、富文本卸载及关闭含图终端不断攀升，回到空闲或关闭标签后内存仍不回落。

## 根因

`third_party/mygo` 存在四处相互独立的对象滞留链路：
1. `third_party/mygo/ui/editor/buffer.go`：`Buffer.Reset` 构造不共享 chunk 的全新 rope 后未清空旧 `b.log`（最多保留 256 条），后台反复重载大文件会滞留上百份完整 rope 副本；撤销栈只有条数上限（`undoMax=10000`）而无总字节上限，大块替换可滞留数 GB 文本。
2. `third_party/mygo/ui/style.go`、`third_party/mygo/ui/window.go`：`styleTable.canonState` 与 `join` 写入缓存后漏递增 `t.grown`，经 `hashOwn` 复用路径绕过 `sweep`；同时 `windowHost` 仅在连续 2s 无渲染进入 `idle()` 时调用 `restStyles()`，1Hz 持续刷新会长期饿死样式表紧缩。
3. `third_party/mygo/ui/node.go`：`engine.recycle()` 仅清理 `old.kind == kindText` 对应的 `e.texts[id]`，漏掉同样写入 `e.texts[id]` 的 `RichText` 子节点（`kindRun`）。
4. `third_party/mygo/plugins/terminal/{images,view,terminal,paste}.go`：`v.images`、`v.shownImages` 缩容重切片及 `inputQueue.run` 出队未清零旧元素，底层数组持续引用离屏 `*ui.Bitmap`、大粘贴切片与回调闭包；`view.release()` 未释放图像表与字形 LRU 缓存；`clipReads` 队列无长度上限。

## 修复与守卫

- `third_party/mygo/ui/editor/buffer.go`：`Reset` 先清空 `b.log` 再写入本次变更；新增 `undoMaxBytes = 32 << 20` 与 `trimUndo()` 按条数与总字节双重收口撤销栈（至少保留最新一条）。
- `third_party/mygo/ui/style.go`、`third_party/mygo/ui/window.go`：`canonState` 和 `join` 补上 `t.grown++`；`windowHost.present` 增加 `restStylesEvery = 60 * time.Second` 保底调度 `restStyles()`。
- `third_party/mygo/ui/node.go`：`recycle()` 将文本清空条件扩为 `old.kind == kindText || old.kind == kindRun`。
- `third_party/mygo/plugins/terminal/{images,view,terminal,paste}.go`：缩容前 `clear()`、出队槽位置零并在空队列容量超过 64 时释放底层数组；`view.release()` 清空 `bitmaps`/`images`/`shownImages`/`virtual`/`shaped`/`lines`/`spare`；`clipReads` 复用 `maxQueued = 16` 队列上限，并在 `third_party/mygo/POSSE.md` 登记补丁。
- 守卫测试：
  - `third_party/mygo/ui/editor/posse_buffer_mem_test.go`（`TestPosseBufferResetDropsPriorFullCopiesFromLog`、`TestPosseBufferUndoRespectsByteBudget`）；
  - `third_party/mygo/ui/posse_mem_reclaim_test.go`（`TestPosseStyleTableStateAndJoinCountAsGrowth`、`TestPosseRecycleClearsKindRunText`）；
  - `third_party/mygo/plugins/terminal/posse_mem_test.go`（`TestPosseViewReleaseClearsCachedBitmapsAndShapedLRU`、`TestPosseQueueBoundsAndZeroesDroppedTail`、`TestPosseInputQueueClearsDequeuedSlot`）。

## 教训

- 对含指针、切片、map 或闭包的切片做 `s[:0]` 复用或 `q[1:]` 出队时，必须先 `clear()` 或把出队槽位置零，避免底层数组拖住大对象。
- 撤销栈与变更日志必须同时约束条数与总字节数；挂在 `idle()` 里的缓存紧缩必须有定时保底，避免低频重绘饿死回收。
- 升级 vendored `third_party/mygo` 前须核对 `POSSE.md` 与 `posse_*_mem*_test.go`，防止上游覆盖本地内存滞留补丁。
