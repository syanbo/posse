# posse

多 agent 终端管理器：单个 Go 常驻进程托管所有终端，界面可随时关闭。

## 目录对照

- 常驻进程与协议：`internal/daemon`、`internal/rpc`、`internal/store`、`internal/agent`、`internal/gitx`
- macOS 桌面端：`internal/app`、`third_party/mygo`
- 移动端（Flutter）：`mobile/`、`mobile/third_party/flterm`
- 远程桌面与插件：`internal/desk*`、`internal/plugin`、`plugins/`
- CLI 与官网：`cmd/posse`、`internal/cli`、`website/`

## 构建、测试与安全

```sh
export GOPROXY=https://goproxy.cn,direct
. scripts/ts-tags.sh && posse_apply_ts_tags && go build -o bin/posse ./cmd/posse
env -u GIT_TRACE2_EVENT -u GIT_TRACE2_ENV_VARS go vet ./...
env -u GIT_TRACE2_EVENT -u GIT_TRACE2_ENV_VARS go test ./...
go tool mygo vet && go tool mygo i18n check
```

- `go.mod` 要求 Go 1.27.4；`gofmt` 用 `$(go env GOROOT)/bin/gofmt`（勿用旧版 Homebrew gofmt）。
- 改 `locales/*.json` 后跑 `go tool mygo generate`；改 `mobile/lib/l10n/*.arb` 后跑 `fvm flutter gen-l10n`。
- 界面、多语言、PTY、errtext、插件保留字等仓库约束均已编入 `go test ./...` 与 `cd mobile && fvm flutter test` 守卫测试，以测试报错为准。
- 跑 Flutter 单测用 `fvm flutter test --no-pub --timeout=30s <file>`；严禁对 `fvm flutter test`、`go test` 等多级启动器使用 `perl -e 'alarm ...'` 等只杀外层父 PID 的超时包装（会遗留 `ppid=1` 的孤儿 `flutter_tester` 失控涨内存）。若 `--timeout` 仍卡死，先修死循环并清理整个子进程组，确认 `pgrep -fl flutter_tester` 无残留再重跑。
- 常规校验保持 `go test ./...`；跑 `-race` 仅针对改动包执行 `go test -race -p 1 ./internal/<pkg>`（勿全仓 `go test -race ./...`），且避开并发跑多个 `daemon`/`app` 测试或同时开着 iOS 模拟器。
- 端到端测试绝不碰 `~/.posse`：CLI/daemon 用 `POSSE_HOME=/tmp/posse-e2e/home`；起 App 一律走 `scripts/dev.sh`（`PosseDev.app`，`~/.posse-dev`，端口 `6790`）。严禁原地覆盖正在运行的日常 `Posse.app`。
- 内存验收看 `footprint -p <pid>` 的 `phys_footprint`，不看 RSS。
- `main` 保持线性历史：先 `git rebase main` 重跑测试，再 `git merge --ff-only`。
- 发布与 vendored 上游升级手册：`docs/release.md`、`third_party/mygo/POSSE.md`、`third_party/kubai-icons/POSSE.md`、`mobile/third_party/flterm/POSSE.md`。
- 事故复盘库：`docs/postmortems/`（排查同类故障或修改敏感模块前先检索；修复高复发、难排查或安全边界类 P0/P1 后按其 `README.md` 补记一篇）。

## 工作规则

- 跨端需求按实际影响定端，不默认桌面端、移动端和 CLI 全改。
- 独立模块才并行调研或修改；同一条调用链（如 RPC 协议 → 常驻进程 → 客户端）串行。
- 运行期间生成的临时 Markdown 文档和验证产物放到 `local/`，不要提交。
- 改动影响运行行为时，交付前按 `posse-verify` 实际运行并尝试弄坏它。
- 解释、汇报、文档和代码注释借鉴 ASD-STE100，约 80% 强度：一句只说一件事；同一概念全文用同一个词；用主动语态写清谁做什么。
