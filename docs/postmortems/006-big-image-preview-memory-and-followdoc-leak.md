# 006: 文件标签大图预览峰值爆内存与关标签残留引用

日期：2026-11-11 · 级别：P1 · 模块：`internal/app`, `internal/media` · 修复：`0ad61a13`

## 现象

在文件标签中预览高像素 PNG/相机图片时，进程 `phys_footprint` 飙升至 1 GB 以上且关闭标签后长期不回落，重复打开大图容易持续拉高常驻内存。

## 根因

1. `docImageMaxPixels` 原设为 1 亿像素，CatmullRom 缩放中间缓冲按「缩后宽 × 原图高 × 32 B」分配，实测 5000 万像素 PNG 解码约 190 MB、缩放缓冲约 1.1 GB（合计 ~29 B/像素）。
2. 解码与缩放结束后，Go runtime 不会立即将大片空闲堆归还操作系统，`phys_footprint` 长期停在峰值附近。
3. 关闭最后一个文件标签时，`v.repos.followDoc` 不再更新但仍持有已关文档指针，把上百 MB 的位图持续拽在内存中无法回收。

## 修复与守卫

- `internal/app/files.go`：将 `docImageMaxPixels` 降至 `50_000_000`；原图超 `imageReleasePixels`（1600 万像素）时解码完立刻 `debug.FreeOSMemory()`，关标签 `dropDoc` 同步置空 `v.repos.followDoc` 并在 1 秒后（当前帧绘制结束不再引用位图）再次 `debug.FreeOSMemory()`。
- `internal/media/media.go`：无需缩放且源图已是紧凑 `*image.RGBA` 时直接复用底层像素，省掉一张原图拷贝。
- 守卫测试：`internal/app/bigimage_test.go`、`internal/media/media_test.go`、`internal/media/previewreuse_darwin_test.go`。

## 教训

- 评估内存只看 `footprint -p <pid>` 的 `phys_footprint`；大块短时解码缓冲释放后需显式 `debug.FreeOSMemory()`。
- 标签页或文档关闭时必须审计所有“记录上一次选中项”的辅助指针（如 `followDoc`），避免隐式保活整棵资源对象。
