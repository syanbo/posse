# third_party/mygo 维护与升级说明

仓内 vendored `mygo`（当前基线 `v0.11.1`），具体改动散见各文件 `Posse` 注释及 `posse_*_test.go`。

## 升级步骤（三方合并）

1. 拉取上游新 tag 到临时目录，删去裁剪项：`website/`、`examples/`、`docs/`、`docs-zh/`、`benchmarks/`、`native/internal/roundtrip/`、隐藏配置、上游 `*_test.go` / `*.test.ts` 与 `testdata/`。
2. 以旧基线、新上游、当前 `third_party/mygo` 做三方合并；保留所有 `Posse` 注释改动与 `posse_*_test.go`。
3. 跑全量 `go test ./...`、离屏预览 `POSSE_PREVIEW_DIR=/tmp/posse-preview go test ./internal/app -run TestPreview` 及 `footprint` 内存核对。

## 关键升级陷阱与不可丢弃补丁原因

- **禁跑 `go generate ./ui`**：`api_gen.go` 中的 `DoubleTap`、`MiddleClicked`、`ClickedOutside`、`ContextMenuAsked`、`DisabledStyle` 为手工补丁，重新生成会覆盖。
- **`ui.Tester` 虚拟时钟**：自 v0.5.5 起须用 `Advance` 推进时间，界面测试用 `until`/`settle`/`pass`。
- **Metal 2-drawable 上限**：Posse 的闪烁光标 + 1s 轮询让上游 2s 空闲回收永不触发，2-drawable 上限省 ~30 MB；退出 `presentsWithTransaction` 须保留后台 `presenter` 暂存与 `caPass` 重入保护防 `nextDrawable` 1s 死锁。
- **无障碍 30s 自动关闭**：仅在 VoiceOver/SwitchControl/Zoom 关闭时触发，且 `elementAsked` 须延迟重开（避免在 ObjC 方法执行中途释放当前元素）。
- **`TextGeneration` 保护**：CoreText 超 512 字体会刷新缓存，直接绘制旧 `TextLayout` 会崩溃。
- **`updater_stage.go` 拆分为 `Stage` + 立即交接**：覆盖 `.app` 会失效未用 TCC，Posse 换包后立即 `daemon handoff` 而非等退出。
- **`nsString`/`cfString` 逐字节替换 `U+FFFD`**：防 GBK 文件触发 `NSInvalidArgumentException`，同时保持 UTF-16 长度与 `rope` 一致。
- **`DiffState.IgnoreWhitespace` 故意不忽略空行**：忽略会破坏并排 diff 对齐。
