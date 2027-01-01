# 024: 移动端 PosseLink.wake 旧连接断开、替换或关闭时永久挂起与 resuming 锁死

日期：2026-12-30 · 级别：P1 · 模块：`mobile/lib/protocol` · 修复：`1382a273`

## 现象

移动端从后台切回前台触发 `PosseLink.wake()` 时，若旧 socket 恰好断开、被其他路径切换为新连接，或唤醒期间调用了 `link.close()`，`wake()` 返回的 `Future` 永远不会结束。

由于 `PosseLink.wake()` 通过 `_wakeInFlight` 做单飞复用，且界面重连态直接读取 `resuming => _wakeInFlight != null`，一次未结算会导致后续唤醒一直复用同一悬空 `Future`，客户端永久锁死在 `resuming` 状态。

## 根因

`mobile/lib/protocol/link.dart` 的 `_runWake()` 并行竞跑旧连接探活（`currentMeter.probe`）与预拨（`_preDial`），依赖内部 `resultCompleter` 和 `_wakeOpen` 收敛，存在四条漏结算路径：
1. 旧 socket 在唤醒中途断开（`rpc == null`）或被 `_reopen`/`_learnQuic`/`_punch` 替换成新连接时，`_preDial().then(...)` 命中 `!identical(rpc, current)` 直接关闭预拨连接并 `return`，没有完成 `resultCompleter`。
2. 探活先返回 `true` 但旧连接随即断开且 `_preDial()` 失败时，`onError` 仅在 `probeDone && !probeAlive` 时结算，`probeAlive == true` 分支遗漏导致永久悬空。
3. `probe()` 抛出异常时缺少 `onError` 回调，探活链路中断且无人接管收敛。
4. `link.close()` 未取消在途唤醒，关闭发生在空连接等待、预拨定时器等待或 `_adopt` 关旧连接阶段时，`resultCompleter` 与 `_wakeOpen` 均未结算。

## 修复与守卫

- `mobile/lib/protocol/link.dart`：新增 `_cancelActiveWake` 回调并在 `close()` 中同步取消在途唤醒；统一 `finishWake`、`cancelThisWake` 与 `clearWakeOpen` 清理预拨定时器、`preDialCancel` 和 `_wakeOpen`。
- `mobile/lib/protocol/link.dart`：`_preDial().then` 区分 `rpc == null`（采纳预拨连接）与 `rpc != null && !identical(rpc, current)`（先以新连接结算再关闭多余预拨）；`onError` 在 `probeDone` 时统一收口。
- `mobile/lib/protocol/link.dart`：`probe()` 补齐 `onError: (_) => handleProbeResult(false)`；`_adopt` 外包裹 `try/finally` 确保抛错或中途关闭都结算 `resultCompleter`；空连接分支同步接入 `_cancelActiveWake`。
- 守卫测试：`mobile/test/link_wake_test.dart`。
  - 覆盖旧 socket 中途断开采纳预拨、`link.close()` 中途关闭、探活成功紧接断连且预拨失败、`rpc` 并发替换及 `_adopt` 期间关闭 5 组用例。

## 教训

- 凡被单飞变量（如 `_wakeInFlight`）缓存且直接驱动 UI 状态的异步协调流程，每个提前 `return`、异常回调和对象 `close()` 路径都必须通过统一收口函数或 `finally` 完成 `Completer` 结算。
- 多路异步连接切换（探活、预拨、重连、关闭）竞跑时，必须区分“旧连接已断开变 `null`”与“已切换到更新连接”，禁止用单一 `!identical(rpc, current)` 提前丢弃结果。
- `link.close()` 等生命周期终止方法必须维护对所有在途单飞流程的显式取消钩子，不能依赖底层连接回调自然触发结算。
