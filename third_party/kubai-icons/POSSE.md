# kubai-icons vendoring 说明

- 上游仓库：`https://github.com/kubai087/kubai-icons`（`packages/mygo`）
- 上游基准：`v0.28.2`（commit `7b2e805`）
- 授权协议：图标数据与 Go 包均为 MIT（见本目录 `LICENSE`、`licenses/kubai-icons.txt`、`licenses/go-fonts.txt`）

## 裁剪范围

- 保留运行时与按需链接图标包：`kubai/`、`line/`、`duotone/`、`internal/flat/`、`LICENSE`、`licenses/`。
- 刻意移除 `all/`（全量索引表会强制链接全部 3,166 个图标，增大二进制约 3.95 MB）、`examples/`、`assets/`、`gen/`、`internal/compare/`、`internal/brand/`。

## Posse 本地补丁

1. **MyGo v1 适配**（`kubai/color.go`、`kubai/kubai.go`、`internal/flat/view.go`）：
   - 颜色迁移至 `style.Color`，绘制期经 `pt.Theme().Resolve` 动态解析主题令牌（`SVG()` 同样自动解析主题令牌，不落回 `#000000`）；`flat` 未显式指定 `Light`/`FillColor` 时向当前主题背景混色，修正深色主题下 `LineDuo` 明度反转。
   - `View(o Options)` 去掉旧版 `*ui.Context` 参数并设置 `ui.RoleImage`，直接从 `Painter` 读取 `Hovered()`、`ReduceMotion()`、`Now()`、`Scale()`，并用 `pt.RepaintAfter` 替代 `pt.After`。
   - 新增 `Options.HoveredFunc func() bool`（传值时不再冗余订阅 `pt.Hovered()`）、`Options.HoverColor`（悬停提亮颜色）与 `Options.Trigger *Trigger`（点击/按压单次动效触发器，跨 View 重建无缝续播、循环图标自动播满一圈即停、不随无关 `markDirty` 重播），并给 `flat.Icon.View` 补齐首帧 `inited` 守卫防止悬停模式重建重播动画。
   - `kubai` 帧预算窗口改按帧时钟 `pt.Now()` 切分，兜底位图 `last` 按 `View` 闭包隔离（不共享在全局 `*Icon` 上），首帧静息态不跳过光栅化。
2. **内存与 GPU 纹理防线**（`kubai/kubai.go`、`internal/flat/view.go`）：
   - 上游默认 `bitmapMax = 96` 会永久驻留动画中间帧 `*ui.Bitmap` 与 Metal 纹理；Posse 改为 `BitmapMax = 16`、`CacheMax = 32`，并通过 `activeMovers` 计数配合 `ui.OnCleanup` 在动画结束或中途卸载时自动清理所有中间帧，仅保留 `v=0` / `v=1` 终态。
   - `internal/flat/view.go` 静止态缓存最近解析的 `*ui.SVG`；动画进行中复用单个每视图 `*ui.Bitmap` 原地 `Update`，避免每帧新建 `*svg.Doc` 在闲置窗口滞留过渡 Metal 纹理。
