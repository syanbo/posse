# Ferry 的 iPhone 交互与 Duo 半折布局

2026-12-01。**Ferry 把远端桌面放在 Duo 立起来的一半，把键盘和指针操作放在平放的一半。** 键盘下面还有独立触控板，用户可以一边看远端输入框，一边打字、移动指针，不必反复收起键盘找目标。这份调研关注布局和操作，视频链路与帧率另见[流畅度对比](phone-desktop-ferry.md)。

## Duo 半折时，画面和手分别在哪里

![Ferry 在半折的 iPhone Duo 上显示远端 Mac，上半部是桌面，下半部依次是键盘和触控板](https://www.macotakara.jp/archives/001/202611/0e17382dcd8b9b9d.jpg)

照片来自 Mac OTAKARA 2026-11-30 的现场实拍。图中上下两区属于**同一块可折叠内屏**。上半部能看到与后方 Mac 相同的系统设置窗口，下半部靠折痕的一侧是多排键盘，更靠用户的一侧是矩形触控板。11 月 19 日开发者预告了完整 Mac 布局键盘和半折笔记本模式。实拍确认这种布局已经出现，报道没有披露所用构建号。[现场报道](https://www.macotakara.jp/iphone_app_store/entry-52469.html) · [开发者预告](https://x.com/ostreamsb/status/2123315439321366563)

**1.0.5 安装包也留下了折叠适配的线索。** 这个构建（`2611252211`）使用 iOS 27.2 SDK。主程序弱链接 `UIHingeInteraction`，并引用 `UIView.reservedRegions(kind:options:)`、`.division`、`.occlusion` 和区域的 `frame`。UIKit 用这些接口报告铰链变化、折痕分隔区域和遮挡位置。导入表能确认程序引用了这些能力。进入半折布局的角度、如何避免在临界角度反复切换、接入实体键盘后下半屏如何变化，仍缺运行证据。[Apple 铰链接口](https://developer.apple.com/documentation/uikit/uihingeinteraction) · [Apple 对折痕和遮挡的讲解](https://developer.apple.com/videos/play/tech-talks/111463/)

### 四种姿态，分别看什么

- **合盖，用外屏。** 可用宽度收窄，单手操作时最重要的是能找到指针、键盘和返回入口。Ferry 的通用工具条可以收成把手，也能完全隐藏。它在 Duo 外屏的准确落点、折回外屏后是否延续同一会话，这次未验证。
- **展平，用整块内屏。** 展平后折痕分隔区不再占宽度。Ferry 的「跟随本机」虚拟屏可以按可用尺寸重排 Mac 桌面，固定横屏是另一种选择。折叠前后的视口能否保持原来的缩放、指针和输入焦点，不能从设置文案判定。[Ferry 显示器说明](https://apps.apple.com/us/app/ferry-remote-desktop/id6833728061) · [Apple 的 Duo 布局说明](https://developer.apple.com/iphone-duo/prepare/)
- **横向半折，像笔记本。** 实拍确认上方看、下方操作。它解决了普通手机上一个常见问题：键盘盖住屏幕下半部时，仍要拖窗口或点另一个输入框。这里手指可以留在键盘下面的触控板上，目标始终在上方。[半折实拍原图](https://www.macotakara.jp/archives/001/202611/0e17382dcd8b9b9d.jpg)
- **竖向半折，像翻书。** 此时折痕从上到下，更适合按左右可用区域安排内容。没有找到 Ferry 在这一姿态的实拍。对 Posse 而言，至少应保证确认按钮和可拖动工具条不会停在折痕上。横向半折的上下布局不能直接套在这里。[Apple 折叠布局示例](https://developer.apple.com/videos/play/tech-talks/111463/)

## 平时怎样操作，哪些细节值得学

以下操作来自 1.0.5 的中英文手势说明、设置和连接提示。资源位于 IPA 的 `Payload/Ferry.app/{zh-Hans,en}.lproj/Localizable.strings`。它们可以核对操作含义，手势触发距离、触感和动画时序仍需上机体验。

1. **第一次先让人试一下。** Ferry 先让用户选「直接点按」或「触控板」。前者提示点一个图标，后者提示单指移动指针，然后展示对应手势，再询问是否同步剪贴板。Posse 已有两种模式和随时可重看的手势图例，可以借鉴这一步小练习，让用户先体验“点手指下面”和“点指针所在处”的区别。对应资源为 `intro.input.try.direct`、`intro.input.try.trackpad`、`intro.gestures.next`。[Posse 手势引导](../../mobile/lib/desk/hint.dart)
2. **放大之后，明确手指是在挪视口还是滚网页。** Ferry 的直接点按模式中，单指可按住远端左键拖窗口、选文字。双指平时滚动远端，放大后先平移手机上看得见的区域，抵达边缘再继续滚动远端。触控板模式下单指移指针、双指滚动，长按后松手是右键，长按后移动则变成左键拖动。Posse 直接模式当前用单指平移、长按后拖窗口，触控板模式用三指拖动。借鉴 Ferry 时要把同一模式的手势成套试用，保留现有用户熟悉的拖动方式。对应 `gesture.twoDrag.direct`、`gesture.pressDrag.does`、`desktop.drag.pendingRightClick`。[Posse 手势判定](../../mobile/lib/desk/gestures.dart)
3. **工具条能彻底让出画面，隐藏的一刻就教人怎么找回。** Ferry 的工具条轻点收起、按住可拖。完全隐藏时提示用双指轻点两下恢复。软修饰键轻点一次用于下一键，再点锁定，也能配合实体键盘。iPadOS 截获 ⌘Tab 时，可以从工具条直接发送「切换 App」。Posse 已有可拖动的悬浮工具条，修饰键点一次、长按锁定。更值得借的是隐藏后的找回提示，以及为系统拦下的快捷键提供可点的入口。对应 `desktop.toolbarHiddenHint`、`toolbar.modifiers.hint`、`help.shortcuts.toolbar`。[Posse 快捷键栏](../../mobile/lib/desk/key_bar.dart) · [Ferry 作者的工具条配图](https://github.com/reallinzc/ferry-app/blob/main/promo/forum/04-toolbar.jpg)
4. **发生等待或降级时，把下一步放在原地。** 首连能区分正在登录、等 Mac 上的人批准、等第一帧。高性能画面失效时，Ferry 告知已切普通画面、声音不可用，并给重试入口。连续两次连接失败才建议更改这台电脑的默认值。另可从「观察模式」直接进入，只看不控。对应 `desktop.status.step.*`、`desktop.event.media.fallback.*`、`desktop.notice.suggestStandardDefault`、`library.menu.connectObserving`。
5. **跨设备拖文件要有清楚的放手时机。** 从 Mac 拖文件到手机顶部下载区，要停约一秒，看见实心箭头再松手。过早松手有提示，文件仍在原处。断开前若还有传输，用户可以选择继续传或断开并取消。Ferry 也提供画中画，切去其他 App 时可以继续观察桌面。Posse 已有独立的工作区文件和附件入口，这里的借鉴点是让人区分“拖到了”“可以松手”“远端写完了”。对应 `desktop.downloadZone.hint`、`transfers.status.confirming`、`transfers.disconnect.*`、`settings.pip.automatic`。[Ferry 功能说明](https://apps.apple.com/us/app/ferry-remote-desktop/id6833728061) · [Posse 文件与媒体](../features/mobile.md#文件与媒体)

## Posse 在 Duo 上可以先验证哪一步

Posse 已能识别 iPhone Duo 机型，宽屏底部面板也能铺满。当前「看桌面」按窗口方向、安全区和系统键盘高度布置一块桌面视口，键盘挡住目标时会把画面上移。此次在该页源码中未找到按铰链姿态拆成上下两个操作区的逻辑。[机型识别](../../mobile/lib/settings/phone_model.dart#L8) · [桌面页布局](../../mobile/lib/desk/desk_page.dart#L1835) · [手机设计规范](../mobile-design.md)

**最小的验证场景是“打字中途移动指针”。** 让用户在 Mac 文本框里输入半句，将 Duo 横向半折，用下半部触控板点击上半部的另一个文本框，再继续输入。如果整个过程不用收键盘、重新缩放或重新连接，半折适配就解决了一个实际问题。之后再测展平、合盖、竖向半折，以及接入实体键盘的情况。下半部切成更大的触控板可作为 Posse 的设计选项，Ferry 在外接键盘时的实机行为仍待核实。

## 这份 Ferry IPA 能装进 Duo 模拟器吗

**实际试装失败。** 本机使用 Xcode 27.1，启动 iOS 27.1 的 iPhone Duo 模拟器，通过 `iphone-sim` 对 App Store IPA 解出的原始 `Ferry.app` 执行安装。安装器返回 `IXUserPresentableErrorDomain`、错误码 `4`，明确指出可执行文件面向 `iOS, arm64`，目标设备需要 `iOS-simulator`。安装后复查，模拟器里没有 Ferry。

随后在副本上对内嵌动态库和主 App 使用 ad hoc 临时签名重签。`codesign --verify --deep --strict` 校验通过，`vtool -show-build` 显示重签前后的编译平台均为 `IOS`。用同一台 Duo 模拟器安装重签副本，仍返回相同的平台不兼容错误，复查已安装列表也没有 Ferry。

两端即使都是 ARM64，构建目标仍不同。要在模拟器逐项操作 Ferry，需要开发者提供为 iOS Simulator 编译的 `.app`。现有商店版可在 Duo 真机核对，Posse 自己的模拟器构建也可以用来验证上面的交互方案。本次 Ferry 画面来自注明出处的实机照片。[Apple 的模拟器安装说明](https://developer.apple.com/library/archive/documentation/IDEs/Conceptual/iOS_Simulator_Guide/InteractingwiththeiOSSimulator/InteractingwiththeiOSSimulator.html)

## Posse 优化落地方案

基于上述调研与现有 `mobile/lib/desk/`、`internal/desk/` 代码核对，在不改动 Mac 端 UDP 输入协议的前提下，分两波在手机端落地折叠姿态适配与日常交互优化。

### 关键架构决策

1. **双源姿态感知与临界角度防抖（`DeskPosture`）**
   - iOS 端在 `PosseFlutterViewController`（`mobile/ios/Runner/DeskEdges.swift`，用 `#if compiler(>=6.4)` 与 `@available(iOS 27.1, *)` 守卫以兼容旧版 Xcode 编译）挂载 `UIHingeInteraction`，并在铰链回调与 `viewDidLayoutSubviews` 中读取活跃的 `reservedRegions(kind: .division)` 与 `.occlusion`，经 `posse/desk/posture` 事件流推送去重后的状态、角度与折痕矩形。
   - Dart 端 `mobile/lib/desk/posture.dart` 合并原生事件流与 Flutter `MediaQuery.displayFeaturesOf(context)`（同时覆盖 Android 折叠屏与组件测试注入），以 `partiallyOpen` + 活跃分隔区为主判据并加角度回差（进入 `[45°, 145°]`、退出 `[35°, 155°]`；无角度读数时直接采用系统状态），归一为四种姿态：`compact`（合盖外屏）、`flat`（展平内屏）、`laptop`（横向半折，水平折痕）、`book`（竖向半折，竖直折痕）。
2. **半折姿态与方向锁协调（`DeskOrientation`）**
   - iPhone Duo 内屏（`669×951` pt）在横向半折时几何为竖向（`width < height`）、竖向半折时几何为横向（`width > height`）。检测到 `partiallyOpen` 时临时放开单向方向锁，允许跟随设备握持自然进入笔记本或翻书姿态；回到合盖或展平后恢复用户的 `deskLandscape` 偏好。姿态切换全程经 `keepDesktopCenter` 保持视口中心、`zoom`、指针位置与输入焦点，不触发重连。
3. **横向半折笔记本操控台（`DeskLaptopDeck`）**
   - 上半屏（`0 .. division.top`）独立承载远端桌面舞台与浮动控件，禁用 `deskLift` 键盘上移裁剪，目标输入框始终完整露在上方。
   - 下半屏（`division.bottom .. height`）复现「靠折痕键盘 + 靠用户触控板」布局：顶排为控制条（修饰键 `⌃ ⌥ ⇧ ⌘` 单击单次/长按锁定、常用与系统快捷键、「系统键盘」与「收起键盘 / 大触控板」切换），中段为内置紧凑 Mac 多排键盘（ASCII 键位、`⌫`、`⌦`、`Return`、`Space`），底段为独立矩形触控板（固定按触控板手势驱动上半屏指针，支持单指加速移指针、轻点左键、双指右键/滚动、三指拖动及 1s 续拖）。
   - 点「系统键盘」唤出系统输入法（`viewInsets.bottom > 0`，用于中文拼音/听写）时自动收起内置键盘，折痕与系统键盘之间的剩余区域自动转为快捷键条加横向触控条；收起键盘或使用外接实体键盘时，整块下半屏展开为大触控板。
4. **竖向半折（翻书）折痕避让**
   - `DeskFloatingLayer` 接收 `avoidBounds`（折痕矩形外扩安全边距），约束并错开返回、状态胶囊与悬浮工具条，确保默认位置与拖放落点不停在折痕上。
   - 居中浮层（连接/重试卡片、锁屏胶囊、连接详情、手势引导）与竖直折痕相交时，改在左半屏可用区居中。
5. **日常交互优化与手势兼容边界**
   - **手势引导互动练习**：`DeskGestureHint` 保留轻点空白关闭与现有测试契约，新增模式分段切换与迷你练习框（`desk-gesture-try`），直观对比“移指针再点”与“直接点目标”。
   - **保留成套手势，新增放大视口定位框**：保留直接模式「单指平移 + 长按拖窗口 + 双指滚远端」与触控板模式「单指移指针 + 三指拖动」肌肉记忆；新增 `zoom > 1` 时的非阻塞视口缩略定位指示（`desk-viewport-hud`，平移/缩放时显示、静止后淡出），区分挪动本地视口与远端滚动。
   - **隐藏悬浮控件与零冲突唤回**：展开工具条新增「隐藏控件」（`desk-toolbar-hide`），隐藏瞬间提示唤回方式；避开会误发右键的“双指双击”，支持**三指轻点**（不移动即抬起）、外接键盘 `⌃⌥⌘T` 与屏幕边缘微弱恢复把手（`desk-chrome-restore`，兼顾外屏单手操作）恢复显示。
   - **系统拦截快捷键可点入口**：`DeskKeyBar` 与笔记本控制条补齐「切换 App」（`⌘Tab`）、「聚焦搜索」（`⌘Space`）、「应用窗口」（`⌃↓`），经完整修饰键按下/按键/释放批次发送（`Space` 补入 `deskKeyHid: 0x2C`，`ForwardDelete: 0x4C`）。
   - **观察模式与等待/降级原地操作**：页内设置新增「观察模式（只看不控）」，保留本地缩放平移但拦截全部远端输入包（开启时先释放已按住键鼠），顶部显示切回控制胶囊，并将「缺辅助功能」提示统一为顶部非阻塞胶囊；首连等待按阶段展示（连接电脑 → 协商线路 → 等待画面），同机连续两次失败且手选了高清晰度/高帧率或自定义地址时，在错误卡片内提供一键回退自动设置并重试按钮。
6. **范围边界（明确不做）**
   - 不在视频流中叠加跨设备拖放下载区，也不做系统画中画（Posse 已有独立的工作区文件页与会话附件传输，保持 `desk` 通道职责单一）。

### 组件与文件结构

```
DeskPage (mobile/lib/desk/desk_page.dart)
├── Posture 感知 (mobile/lib/desk/posture.dart + ios/Runner/DeskEdges.swift)
├── 上半屏 / 整屏舞台 (_stage)
│   ├── 画面与指针层 (_pictureLayer + _viewportHud)
│   ├── 顶部状态提示条 (_lockPill / 观察模式胶囊 / 缺辅助功能胶囊)
│   ├── 折痕避让浮动层 (DeskFloatingLayer + avoidBounds / 边缘恢复把手)
│   └── 分步等待与降级重试卡片 (_bannerView)
└── 下半屏操控台 [仅 laptop 横向半折] (mobile/lib/desk/laptop_deck.dart)
    ├── 操控顶栏 (修饰键 / 系统快捷键 / 系统键盘切换 / 大触控板切换)
    ├── 内置紧凑 Mac 键盘 (系统软键盘收起且未折叠为大触控板时显示)
    └── 独立触控板面板 (DeskTrackpadPad -> 共享 DeskPage 指针与输入链路)
```

### 实施步骤

1. **第一波：Duo / 折叠屏四姿态适配与半折笔记本操控台**
   - 在 `mobile/ios/Runner/DeskEdges.swift` 与 `DeskPlugin.swift` 接入 `posse/desk/posture` 事件流及半折方向锁放行逻辑，验证 Xcode 27.1 Simulator 编译通过且默认 Xcode 兼容。
   - 新建 `mobile/lib/desk/posture.dart` 与 `mobile/lib/desk/laptop_deck.dart`，在 `toolbar.dart` 接入 `avoidBounds`，在 `desk_page.dart` 完成 `laptop` 上下分屏、`book` 折痕避让与跨姿态视口/焦点保持。
   - 补齐 `app_en.arb` / `app_zh.arb` 译文并生成 `l10n`，编写 `desk_posture_test.dart` 与 `desk_laptop_deck_test.dart` 覆盖四姿态切换、“打字中途移动指针”最小闭环、外接/收起键盘大触控板切换与竖向折痕避让。
2. **第二波：日常交互五项细节优化、模拟器实测与文档同步**
   - 在 `hint.dart` 实现模式切换与迷你互动练习框；在 `wire.dart`、`key_bar.dart` 补齐 `⌘Tab`、`⌘Space`、`⌃↓` 可点入口与完整修饰键批次注入。
   - 在 `gestures.dart`、`toolbar.dart`、`settings_sheet.dart`、`desk_page.dart` 实现「隐藏控件 + 三指轻点/边缘把手/`⌃⌥⌘T` 恢复」、`zoom > 1` 视口缩略定位框、「观察模式（只看不控）」及首连分步状态与连续失败一键降级重试。
   - 同步更新 `docs/features/mobile.md`，通过 `fvm flutter analyze`、`fvm flutter test`（含 `design_rules_test`、`l10n_test`）及 iOS 27.1 `iPhone Duo` 模拟器构建验收。
