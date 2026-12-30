# Posse 发布运维手册

各发布脚本（`scripts/release.sh`、`github-release.sh`、`homebrew-cask.sh`、`build-plugins.sh`、`android-tools.sh`、`ios-adhoc.sh`、`android-release.sh`）是流程真相来源；此处只记不可从脚本推断的密钥、签名与平台坑：

- **证书与签名**：`mygo.json` 的 `macos.signingIdentity` 必须填团队 `QKSM9Z4U85` 证书 **SHA-1**（不能填名称：钥匙串有同名过期证书会导致 `codesign` 报 `unknown exception`）。ad-hoc 签名将 TCC 绑在每次构建的 cdhash 上，每次重编都会重弹授权。
- **非仓库密钥路径（丢失将破坏原地更新）**：
  - Mac 更新私钥：`~/Library/Application Support/mygo/update-keys/`
  - Android 签名 keystore：`~/Library/Application Support/Posse/android/`（与 debug 签名不可覆盖安装，须卸载重配对）
  - Cloudflare R2 存储桶 `posse-updates`（`https://posse.shaoyan.uk`），默认走缓存 `wrangler`（发布前确保 `npx wrangler login`）；若在 `~/Library/Application Support/Posse/r2.env`（`chmod 600`）写入 `R2_ACCOUNT_ID`、`R2_ACCESS_KEY_ID`、`R2_SECRET_ACCESS_KEY`，`scripts/release.sh` 会自动切换纯 Go 并发 S3 直传并用服务端 `CopyObject` 写 `Posse.dmg`/`Posse-Intel.dmg`。
- **应用图标**：源图 `design/icon-art.png`（满出血、无圆角）→ `design/Posse.icon`（关 glass/highlight/shadow）经 `actool` 编译为 `Assets.car`；预加圆角/留白会被新版 macOS 缩进底板。
- **Android 许可文件**：`plugins/android/resources/darwin/android/licenses/NOTICE.txt` 为手工维护，`android-tools.sh refresh` 不得覆盖。
- **iOS Ad Hoc**：须 iOS SDK ≥ 27.1（适配 `iPhone Duo` 展开内屏）且设备 UDID 已注册；build 号 = `commit_count + 8`（补偿开源前压平的 8 个合并提交）。本地可直接执行 `scripts/ios-adhoc.sh`，或走 CI 自动发包（`.github/workflows/ios-adhoc.yml`）。CI 发版前须先提交并推送 `mobile/pubspec.yaml` 与 `mobile/CHANGELOG.md`（中文 + `### English`）的目标版本，再推送 `ios-v<版本>` tag 触发（如 `ios-v0.2.7`；CI 只校验不自动修改或提交）；同版本登记新设备重打可推 `ios-v<版本>-2` 或手动触发 `workflow_dispatch`。CI 依赖的 GitHub Secrets：`ASC_API_KEY_P8_BASE64`、`ASC_API_KEY_ID`、`ASC_API_ISSUER_ID`、`IOS_SIGNING_CERT_P12_BASE64`、`IOS_SIGNING_CERT_PASSWORD`（含团队 `QKSM9Z4U85` 的 `Apple Development` 与 `Apple Distribution` 证书私钥，当前证书有效期至 2027-03-09，到期前须重导 `.p12` 轮换）、`R2_ACCOUNT_ID`、`R2_ACCESS_KEY_ID`、`R2_SECRET_ACCESS_KEY`。
- **桌面发布顺序**：更新 `CHANGELOG.md`（中文 + `### English`）→ `scripts/release.sh <ver>` → 推送提交与 tag → `scripts/github-release.sh`（可无参续跑）。
