# 发布

三端都在本机打包，传到 Cloudflare R2 的 `posse-updates`，经 `https://posse.shaoyan.uk` 下载。上传用 wrangler（本机登录的 Cloudflare 账号，过期了 `npx wrangler login`）。签名证书和更新签名私钥都不进仓库，丢了已装的 App 就收不到更新或不能覆盖安装，位置写在各节里。

更新说明（`CHANGELOG.md`、`mobile/CHANGELOG.md`）每节先写中文条目，再写 `### English` 小节放对应的英文条目：Mac 端按界面语言显示其中一份（`appupdate.go` 的 `localNotes`）；手机的发布脚本把中文条目写进 `latest.json` 的 `notes` 和安装页，英文条目写进 `notes_en`。

## 签名与图标

- `mygo.json` 用 Developer ID Application 证书签名（团队 `QKSM9Z4U85`；`macos.signingIdentity` 写证书的 SHA-1：钥匙串里有一张同名的过期证书，写名字 `codesign` 会报 `unknown exception`）。临时签名（adhoc）时系统按每次构建的 cdhash 认 app，每打一次包访问桌面、文稿都要重新授权；用证书后按包 ID 加证书认，授权一直有效。正式打包带强化运行时和时间戳（要联网），libghostty 在包里、同一证书签，照常加载。换证书改这里的 SHA-1（`security find-identity -v -p codesigning`）。
- 应用图标的原图是 `design/icon-art.png`（满版、不带圆角），改图标同步改它和各端产物：桌面端用 Icon Composer 文档 `design/Posse.icon`（`mygo.json` 的 `macos.icon`，里面一层是原图缩到 1024 的版本，关了玻璃、高光和阴影），由 `actool` 编成 `Assets.car`、圆角由系统画（自带留白和圆角的图在新版 macOS 上会被缩小放进底板）；`icon` 指向的 `design/icon.png` 和那一层是同一个文件，只在编不了 `.icon` 时兜底；手机端的 AppIcon、安卓 mipmap 和 `mobile/assets/icon.png` 由原图缩放。不要放进 `resources/`（那里的文件会原样打进 app）。

## Mac

先在 `CHANGELOG.md` 加 `## <版本>` 一节（更新时显示的更新内容，可以不提交），再跑 `scripts/release.sh <版本>`：它通过 `scripts/ts-tags.sh` 注入 `internal/tslink/tslink.go` 的裁剪构建标签 `BuildTagsDarwin`（`scripts/dev-app.sh` 同源），把版本号写进 `mygo.json` 和 `internal/buildinfo/version.go`（`TestVersionMatchesPackage` 保证两处一致），连同 CHANGELOG 提交成 `chore(release): 发布 <版本>`、打标签 `v<版本>`（不推送），再打包、公证到 `build/release/<版本>`，传到 R2。Apple 芯片和 Intel 各打一个包（`darwin-arm64`、`darwin-amd64`），各有自己的更新清单；下载链接 `Posse.dmg` 是 Apple 芯片的，`Posse-Intel.dmg` 是 Intel 的，`install.sh` 按本机架构选。同时会为全部 4 个无头目标（`darwin/arm64`、`darwin/amd64` 经 Developer ID 签名，外加 `linux/amd64`、`linux/arm64`）调用 `scripts/build-server.sh --require-signing` 构建压缩包（`build/release/<版本>/server/posse-server-<版本>-<os>-<架构>.tar.gz`），并用同一份更新私钥经 `tools/servermanifest` 签发 `server-<os>-<架构>.json`，按先包后清单的顺序传到 R2 的 `server/` 目录。打包或上传失败后不带参数重跑，发布 `mygo.json` 里现在的版本：线上清单已是这个版本的桌面平台或无头服务端分别跳过，只补未完成部分。更新包的签名私钥在 `~/Library/Application Support/mygo/update-keys/`，丢了已装的 Posse 就收不到更新；只有 `release.sh` 把它交给 mygo，日常打包不做更新包（会提示 Not signing an update）。换包交互与验签流程见 `docs/features/ui.md`。推送提交和标签后跑 `scripts/github-release.sh`（不带参数是 `mygo.json` 里的版本），在 GitHub 上建这一版的 Release：说明取 CHANGELOG 这一节，附两个平台的 dmg（从 `build/release/<版本>` 取，要在发布的那台机器上跑）；重跑只更新说明、覆盖附件。桌面版上传到 R2 后，`release.sh` 会自动调用 `scripts/homebrew-cask.sh` 更新 `syanbo/homebrew-tap` 的 `Casks/posse.rb`（基于 R2 双架构 dmg 算 sha256 并通过本机 `gh` 提交推送；失败或需要单独补同步时可重跑 `scripts/homebrew-cask.sh [版本]`，支持 `--dry-run` 预览）。

### 官方插件与 Android 真机工具

Android 与 iOS 投屏操控能力已拆分为独立进程外官方插件（`posse.android`、`posse.ios`），不打入 `Posse.app` 主包，由 `scripts/build-plugins.sh` 单独构建与签名；`scripts/github-release.sh` 会自动将 `build/release/<版本>/plugins/posse.*.zip` 与签名清单 `posse.*-manifest.json` 作为 GitHub Release 附件上传，供桌面端按需下载安装。

`posse.android` 插件在 `PossePluginAndroid.app/Contents/Resources/android` 下携带 ADB 35.0.2 与 scrcpy-server 4.1。ADB 按目标 Mac 架构打包，scrcpy-server 和第三方许可由两种架构共用。源码仓库在 `plugins/android/resources/` 下已保存这三类资源，构建时无需下载。

用 `scripts/android-tools.sh verify` 核对分架构 ADB、server 与上游许可的 SHA-256。`scripts/android-tools.sh refresh` 会从固定的上游地址重建它们（`plugins/android/resources/darwin/android/licenses/NOTICE.txt` 为仓库手写汇总声明，不由 `refresh` 覆盖）。ADB 来自 Google 的 macOS Platform-Tools，原归档的 `NOTICE.txt` 单列了 `/bin/adb` 的许可，压缩后完整保存在包内。scrcpy-server 来自 Genymobile 的发布件。[Platform-Tools 与开源组件条款](https://developer.android.com/tools/releases/platform-tools) · [scrcpy 4.1 发布件](https://github.com/Genymobile/scrcpy/releases/tag/v4.1)

## iOS（Ad Hoc）

先在 `mobile/CHANGELOG.md` 加 `## <版本>` 一节（App 提示更新时显示的更新内容，可以不提交），再跑 `scripts/ios-adhoc.sh <版本>`：脚本要求 iOS SDK ≥ 27.1（适配 iPhone Duo 展开内屏；当前默认 Xcode 低于门槛时会自动在 `/Applications/Xcode*.app` 查找高版本，构建后也会解包核对 `Info.plist` 与 Mach-O 版本号）；它把版本号写进 `mobile/pubspec.yaml`，连同 CHANGELOG 提交成 `chore(release): 发布 iOS <版本>`（不推送；`mobile`、`internal/mquic`、`internal/tslink` 有别的未提交改动时拒绝），用 Apple Distribution 证书打 ipa（导出设置 `mobile/ios/ExportOptions-adhoc.plist`，`--dart-define` 写进版本号和构建号），连同 itms-services 清单、安装页和 `latest.json` 传到 R2 的 `ios/`，iPhone 用 Safari 打开 `https://posse.shaoyan.uk/ios/index.html` 安装，装过的 App 读 `latest.json` 在首页提示更新。不带参数时，CHANGELOG 最上面一节的版本和 `pubspec.yaml` 不同就照它发新版，相同就按现在的版本重新打包上传（登记新设备、上传失败后）。只有开发者账号里登记过 UDID 的设备装得上；构建号是提交数加 8（开源前捋直历史去掉了 8 个合并提交，见脚本），覆盖安装不清配对。

## 安卓

同样先在 `mobile/CHANGELOG.md` 加一节（和 iOS 共用版本号，iOS 刚发过同一版就不用改），再跑 `scripts/android-release.sh <版本>`：版本号逻辑和 iOS 脚本一样（提交成 `chore(release): 发布安卓 <版本>`），打 arm64 的 APK（构建号同 iOS，写成 versionCode），连同下载页和 `latest.json` 传到 R2 的 `android/`，手机浏览器打开 `https://posse.shaoyan.uk/android/index.html` 下载安装，装过的 App 在首页提示更新、应用内下载后交给系统安装器。发布证书在 `~/Library/Application Support/Posse/android/`（第一次运行时生成），丢了已装的 App 不能覆盖更新，只能卸载重装、重新配对。
