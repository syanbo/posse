# 002: Apple Silicon 上 Vision OCR 连续识别报 E5RT 错误

日期：2026-12-18 · 级别：P1 · 模块：`internal/deviceocr` · 修复：`50729941`

## 现象

在部分 Apple Silicon Mac 上，首次调用 `deviceocr.RecognizeImage` 正常，随后连续识别开始报错 `CRImageReaderError error 1`，设备插件 OCR 识屏不可用。

## 根因

macOS 默认使用的 `VNRecognizeTextRequestRevision3` 在部分 Apple Silicon 机型上首次执行后会污染进程内 E5RT 运行时状态，导致同一进程内的后续文本识别全部失败。

此外 `scripts/dev.sh` 的插件增量重建清单遗漏了 `internal/deviceocr`，修改 OCR 代码后开发态插件未自动重编。

## 修复与守卫

- `internal/deviceocr/ocr_darwin.go`：创建 `VNRecognizeTextRequest` 后显式调用 `setRevision:` 固定为 `VNRecognizeTextRequestRevision2`，规避 Revision 3 的 E5RT 状态污染，同时保留中英文高精度识别与 `boundingBoxForRange:error:` 子串定位。
- `scripts/dev.sh`：将 `$repo/internal/deviceocr` 加入 `ensure_dev_plugins` 变更检测目录。
- 守卫测试：`internal/deviceocr/ocr_test.go`（`TestRecognizeImageRepeatedCallsDarwin`，单进程连续识别 3 次）。

## 教训

- 调用 macOS Vision/CoreML 等带进程级硬件加速状态的系统框架，单测必须覆盖同一进程内连续多次调用，单次通过不能证明稳定。
- 新增或修改被设备插件引用的公共 `internal/*` 包时，同步核对 `scripts/dev.sh` 的重建触发路径。
