# 015: macOS 文件承诺含 public.url 触发重复 URIList 主线程 panic

日期：2026-12-25 · 级别：P0 · 模块：`third_party/mygo/internal/darwin` · 修复：`571e2f4e`（关联 `88b47574`）

## 现象

拖入同时携带 `public.url` 与 `NSFilePromiseProvider`（但不带 `public.file-url`）的粘贴板项到接受 `URIList` 的目标时，承诺落盘完成回主线程后直接触发 `panic("transfer: invalid or duplicate representation")`，导致整个应用退出。

## 根因

1. `transfer.NewItem`（`third_party/mygo/transfer/data.go`）强制要求同一 `Item` 内每种 `Representation.Format` 唯一，重复直接 panic。
2. `surface_drop_promise.go` 中 `isRealFileType` 仅排除了 `public.file-url`、`NSFilenamesPboardType`、`dev.mygo.file-list`，未排除映射为 `transfer.URIList` 的 `public.url` / `dev.mygo.uri-list`。
3. 同步阶段 `macClipboardReadItem` 先从 `public.url` 读出了一份 `transfer.URIList` 放进 `repsByItem[i]`；异步落盘完成后 `buildPromiseDropItems` 直接 `append(r, fr...)` 又追加了一份本地 `file://` 的 `transfer.URIList`，未按 `Format` 去重就传给 `transfer.NewItem`。

## 修复与守卫

- `third_party/mygo/internal/darwin/surface_drop_promise.go`：`buildPromiseDropItems` 合入承诺生成的 `FileList`/`URIList` 前按 `Format` 去重替换已有同格式表示，彻底杜绝重复格式 panic；同步修复单 receiver 多文件先于 `setExpect` 到达被初始 `expect=1` 截断、异步等待期未发 `DataDragLeave` 停边缘自动滚动及超时忽略 `timedOut` 问题。
- 守卫测试：`third_party/mygo/internal/darwin/posse_drop_promise_test.go`（覆盖 `public.url` + 文件承诺无 panic 去重、多文件交错、超时与混合拖入，10 次 `-race` 通过）。

## 教训

- 调用带“输入唯一性 panic 断言”的底层构造器（如 `transfer.NewItem`）前，跨同步/异步阶段拼装切片时必须按 key 显式去重，不能假设上游类型集合互斥。
- 异步接管拖拽落盘后必须立刻发 `DataDragLeave` 结束悬停态与边缘自动滚动定时器，超时分支必须严格以 `timedOut` 阻断 `DataDrop`。
