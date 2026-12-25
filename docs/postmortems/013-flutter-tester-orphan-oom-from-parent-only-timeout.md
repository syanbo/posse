# 013: 用外层超时包装杀 flutter test 遗留孤儿 flutter_tester 失控涨内存

日期：2026-12-23 · 级别：P1 · 模块：`mobile/`, 测试基建 · 记录：`5dfe9d77`（写入 `AGENTS.md`）

## 现象

在终端或 Agent 自动化跑 Flutter 单测时，如果单测卡死并由外层 `perl -e 'alarm ...'` 等超时包装杀掉，前台命令看似已经退出，但后台会留下 `ppid=1` 的孤儿 `flutter_tester` 进程持续失控暴涨内存，最终拖慢甚至耗尽开发机内存。

## 根因

`fvm flutter test`（以及 `go test`）属于多级子进程启动器：`fvm` → `flutter` → `dart` → `flutter_tester`。仅向最外层父 PID 发 `SIGALRM`/`SIGKILL` 的超时包装只会杀掉顶层包装进程，不会连带终止底层 `flutter_tester` 子进程组，卡死在死循环里的测试进程被收养为 `ppid=1` 后继续空转分配内存。

## 修复与守卫

- `AGENTS.md` 固化硬规矩：
  1. 跑 Flutter 单测一律用内置超时参数 `fvm flutter test --no-pub --timeout=30s <file>`；
  2. 严禁对 `fvm flutter test`、`go test` 等多级启动器套 `perl -e 'alarm ...'` 等只杀父 PID 的超时包装；
  3. 若内置 `--timeout` 仍卡死，必须先定位并修复测试死循环，清理整个子进程组并确认 `pgrep -fl flutter_tester` 无残留后再重跑；
  4. 跑 Go `-race` 仅针对改动包执行 `go test -race -p 1 ./internal/<pkg>`，避免全仓并发与模拟器叠加打爆内存。

## 教训

- 对多级测试启动器，绝不能用“只杀外层 PID”的土法超时，必须用工具原生 `--timeout` 或整组进程组（PGID）回收。
- 发现测试卡死后先查 `pgrep -fl flutter_tester` 确认无僵尸进程残留，再重跑以免多轮残留叠加撑爆机器。
