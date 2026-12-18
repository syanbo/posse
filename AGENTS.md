# posse

多 agent 终端管理器：单个 Go 常驻进程托管所有终端，界面可随时关闭。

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
- 端到端测试绝不碰 `~/.posse`：CLI/daemon 用 `POSSE_HOME=/tmp/posse-e2e/home`；起 App 一律走 `scripts/dev.sh`（`PosseDev.app`，`~/.posse-dev`，端口 `6790`）。严禁原地覆盖正在运行的日常 `Posse.app`。
- 内存验收看 `footprint -p <pid>` 的 `phys_footprint`，不看 RSS。
- `main` 保持线性历史：先 `git rebase main` 重跑测试，再 `git merge --ff-only`。
- 发布与 vendored 上游升级手册：`docs/release.md`、`third_party/mygo/POSSE.md`、`third_party/kubai-icons/POSSE.md`、`mobile/third_party/flterm/POSSE.md`。
