# 020: iOS Runner Keep-Alive 写前探活调 RawConn.Read 与 readLoop 竞争 readLock 死锁

日期：2026-12-31 · 级别：P0 · 模块：`plugins/ios/internal/iosrunner` · 修复：`dce91f7f`

## 现象

`posse ios` 控制 USB 真机经 `PosseIOSRunner` 复用 HTTP Keep-Alive 连接时，若连接空闲超过 `idleProbeThreshold`（500ms），第二次请求在写出请求头前卡死，直到 `http.Client.Timeout` 超时才报错退出。

脱离 `http.Transport` 的单协程裸连接单测（如 `TestPeekableConnDetectsPeerCloseBeforeWrite`）可以正常通过，只有真实 HTTP Keep-Alive 连接复用链路会稳定触发死锁。

## 根因

1. `plugins/ios/internal/iosrunner/peek_unix.go` 通过 `wrapPeekableConn` 包装 `http.Transport.DialContext` 返回的底层 `net.Conn`。
2. `peekableConn.Write` 在连接空闲满 500ms 后调用 `isPeerClosed()`，在向 socket 写出字节前用 `MSG_PEEK|MSG_DONTWAIT` 检测对端是否已发 FIN 或 RST，以便返回 `errStaleIdleConn` 让调用方无副作用重拨。
3. `isPeerClosed()` 此前调用 `syscall.RawConn.Read` 获取底层 `fd`。Go 标准库 `net/http` 的 `persistConn.readLoop` 在 Keep-Alive 连接空闲复用期间持续阻塞在 `Conn.Read` 上，长期持有 `internal/poll.FD` 的 `readLock`。
4. 发起第二次请求时，`writeLoop` 在 `peekableConn.Write` 内调用 `rc.Read` 申请同一把 `fd.readLock`。`readLoop` 等对端回包，`writeLoop` 等 `readLoop` 放锁，双方永久互锁。

## 修复与守卫

- `plugins/ios/internal/iosrunner/peek_unix.go`：`isPeerClosed()` 将 `rc.Read(func(fd uintptr) bool { ... })` 改为 `rc.Control(func(fd uintptr) { ... })`。
- `RawControl` 仅增加底层 `fd` 引用计数并执行回调，不获取 `readLock` 或 `writeLock`，消除与 `net/http` `readLoop` 的锁竞争，同时保持 `unix.Recvfrom(..., MSG_PEEK|MSG_DONTWAIT)` 非阻塞探活语义不变。
- 守卫测试：`plugins/ios/internal/iosrunner/iosrunner_test.go`（`TestPeekableConnKeepAliveIdleWithConcurrentReadLoopDoesNotDeadlock`）。
  - 使用真实 `httptest.Server` 与 `http.Transport`，首次 POST 后等待 600ms 越过 `idleProbeThreshold` 再复用连接发起第二次 POST，验证在 3s 超时内正常返回。

## 教训

- 在 `net.Conn.Write` 或并发协程中通过 `syscall.RawConn` 执行非阻塞 `MSG_PEEK`、`getsockopt` 等探活或查询操作时，必须使用 `rc.Control`，禁止使用 `rc.Read` 或 `rc.Write`。
- 对 `net.Conn` 的连接包装若要挂载到 `http.Transport`，单测必须覆盖真实 `http.Client` 的 Keep-Alive 空闲复用路径，不能只用单协程裸 socket 验证。
- 使用 `MSG_PEEK|MSG_DONTWAIT` 判活时，仅在 `rerr == nil && n == 0` 或错误不属于 `EAGAIN`/`EWOULDBLOCK` 时视为对端已关闭，避免把无数据误判为断连。
