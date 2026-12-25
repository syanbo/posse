# 007: macOS NSString 非法 UTF-8 崩溃与 NSRange 无符号回绕溢出

日期：2026-12-02 · 级别：P0 · 模块：`third_party/mygo/internal/darwin` · 修复：`44346075`

## 现象

1. 在编辑器或预览中打开含非法 UTF-8 字节（如 GBK/GB18030 CSV）的文件时，macOS 端抛出 `NSInvalidArgumentException` 崩溃。
2. AppKit 输入法或无障碍接口传入 `NSNotFound`（`^uint(0)`）或超大 `NSRange.Length` 时，范围计算发生无符号加法回绕，导致越界切片或选区错乱。

## 根因

1. `NSString initWithBytes:length:encoding:NSUTF8StringEncoding` 遇到非法 UTF-8 字节会返回 `nil`，直接传给 `[[NSAttributedString alloc] initWithString:]` 等 ObjC API 会触发异常；早期修法用 `string([]rune(s))` 还会多做一次整段 rune 切片分配。
2. `surface_input.go` 中的 `textRange` / `substring` 直接计算 `r.Location + r.Length` 再与上限取 `min`，当 `Location` 为 `NSNotFound` 或接近 `uint` 上限时，加法先回绕成小正数绕过上限检查。

## 修复与守卫

- `third_party/mygo/internal/darwin/objc.go`：新增 `sanitizeUTF8`，先快路径 `utf8.ValidString(s)`，仅在非法时按 rune 逐字节替换为 `U+FFFD`，确保 `nsString`/`cfString` 绝不返回 `nil` 且 UTF-16 长度与编辑器 `rope` 保持一致。
- `third_party/mygo/internal/darwin/surface_input.go`、`access.go`、`access_text.go`：统一改为 `clampNSRange(r, limit)`，先夹紧 `start = min(r.Location, maxOff)`，再算 `end = start + min(r.Length, maxOff-start)`，消除无符号加法溢出。
- 守卫测试：`third_party/mygo/internal/darwin/posse_nsstring_test.go`。

## 教训

- Go `string` 可以存任意字节，跨 FFI 进 Cocoa `NSString`/`CFString` 前必须做 UTF-8 合法化。
- 处理来自 AppKit 的 `NSRange` 禁止先做 `Location + Length` 再比较，必须先夹紧起点再以剩余空间夹紧长度。
