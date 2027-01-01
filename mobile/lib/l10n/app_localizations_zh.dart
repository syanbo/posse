// ignore: unused_import
import 'package:intl/intl.dart' as intl;

import 'app_localizations.dart';

// ignore_for_file: type=lint

/// The translations for Chinese (`zh`).
class AppLocalizationsZh extends AppLocalizations {
  AppLocalizationsZh([String locale = 'zh']) : super(locale);

  @override
  String get chatAllow => '允许';

  @override
  String chatAllowTitle(String tool) {
    return '允许 $tool？';
  }

  @override
  String get chatClipboardEmpty => '剪贴板里没有文字或图片';

  @override
  String get chatCode => '代码';

  @override
  String chatCompactBodyGeneral(String agent) {
    return '$agent 会把之前的对话整理成摘要，腾出上下文空间。';
  }

  @override
  String chatCompactBody(int percent, String agent) {
    return '上下文已用 $percent%。$agent 会把之前的对话压成一份摘要（/compact），腾出空间接着聊。';
  }

  @override
  String get chatCompactButton => '压缩';

  @override
  String get chatCompactConfirm => '压缩上下文？';

  @override
  String get chatConnecting => '正在连接电脑…';

  @override
  String chatContextUsed(int percent) {
    return '上下文已用 $percent%';
  }

  @override
  String get chatCopyCode => '复制代码';

  @override
  String get chatDeny => '拒绝';

  @override
  String get chatDisconnected => '和电脑的连接断开了';

  @override
  String get chatEarlierMessages => '更早的消息';

  @override
  String get chatEndedNote => '会话已结束，可在电脑端历史页恢复。';

  @override
  String get chatFileEmpty => '文件是空的';

  @override
  String get chatFileNotAccepted => '电脑没有接受这个文件';

  @override
  String get chatFileTooLargeForOldPosse =>
      '电脑上的 Posse 太旧，传不了这么大的文件，先更新电脑上的 Posse';

  @override
  String get chatImage => '图片';

  @override
  String chatImageCount(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '$count 张图片',
    );
    return '$_temp0';
  }

  @override
  String get chatImageEmpty => '图片是空的';

  @override
  String chatImageLimit(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '一次最多 $count 张',
    );
    return '$_temp0';
  }

  @override
  String get chatImageNotAccepted => '电脑没有接受这张图片';

  @override
  String get chatImageNotSaved => '电脑没有保存这张图片';

  @override
  String chatLatencyLabel(int ms) {
    return '和电脑的延迟 $ms 毫秒';
  }

  @override
  String get chatLatencyUnresponsive => '无响应';

  @override
  String chatBatteryLabel(int percent) {
    return '电脑电量 $percent%';
  }

  @override
  String chatBatteryChargingLabel(int percent) {
    return '电脑电量 $percent%，充电中';
  }

  @override
  String chatBatteryPluggedLabel(int percent) {
    return '电脑电量 $percent%，已接电源';
  }

  @override
  String get chatLatencyUnresponsiveLabel => '电脑没有响应';

  @override
  String get chatMediaCodeOutput => '代码产出';

  @override
  String get chatMediaGenerated => '生成的图片';

  @override
  String chatMediaImageLabel(String name) {
    return '图片 $name';
  }

  @override
  String get chatMediaMadeHeader => 'Agent 生成';

  @override
  String get chatMediaNone => '这个会话还没有图片或视频';

  @override
  String get chatMediaOldPosse => '电脑上的 posse 版本太旧，更新后才能在手机上看会话里的图片和视频';

  @override
  String get chatMediaPasted => '粘贴';

  @override
  String get chatMediaPastedHeader => '粘贴的';

  @override
  String chatMediaRecentOnly(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '只列出最近 $count 项',
    );
    return '$_temp0';
  }

  @override
  String get chatMediaTitle => '图片与视频';

  @override
  String chatMediaVideoLabel(String name) {
    return '视频 $name';
  }

  @override
  String get chatNewMessages => '新消息';

  @override
  String get chatNoCameraAccess => '没有相机权限，在系统设置里允许 Posse 使用相机';

  @override
  String get chatNoPhotoAccess => '没有照片权限，在系统设置里允许 Posse 访问照片';

  @override
  String get chatNoTranscript => '这个会话没有原生存档';

  @override
  String get chatOtherAnswer => '其他回答';

  @override
  String get chatPasteFromClipboard => '从剪贴板粘贴';

  @override
  String get chatPickFromFiles => '从「文件」选择';

  @override
  String get chatPickFromLibraryMulti => '从相册选择照片或视频';

  @override
  String get chatReadFailed => '读会话失败';

  @override
  String get chatReconnecting => '连接断开，正在重连…';

  @override
  String get chatRemoveImage => '不发这张';

  @override
  String chatReplyHint(String agent) {
    return '回复 $agent';
  }

  @override
  String get chatRoleReasoning => '思考';

  @override
  String get chatRoleSystem => '系统';

  @override
  String get chatRoleTool => '工具';

  @override
  String get chatRoleYou => '你';

  @override
  String get chatRouteDirect => '直连';

  @override
  String get chatRouteRelay => '中转';

  @override
  String get chatRouteTailscale => 'Tailscale';

  @override
  String get chatRouteTailscaleDerp => 'Tailscale 中继 (DERP)';

  @override
  String get chatRouteTailscaleDirect => 'Tailscale 直连';

  @override
  String get chatSend => '发送';

  @override
  String get chatSendImage => '发送图片';

  @override
  String get chatSendRefused => '没写进去';

  @override
  String get chatSendRequiresMacUpdate => '请更新 Mac 上的 Posse，或切到终端发送。';

  @override
  String get chatSendUnknown => '未确认，先看聊天再重试';

  @override
  String get chatSending => '发送中…';

  @override
  String get chatSent => '已发送';

  @override
  String get chatStateBackground => '后台等待';

  @override
  String get chatStateDone => '本轮完成';

  @override
  String get chatStateEnded => '会话已经结束';

  @override
  String get chatStateStarting => '启动中';

  @override
  String get chatStateTasks => '等待任务';

  @override
  String chatStateUsingTool(String tool) {
    return '正在用 $tool';
  }

  @override
  String get chatStateWaiting => '等你处理';

  @override
  String get chatStateWorking => '工作中';

  @override
  String get chatStreaming => '正在输出';

  @override
  String get chatSubmitAnswer => '提交';

  @override
  String get chatSwitchToTerminal => '切换到终端';

  @override
  String get chatTakePhoto => '拍照';

  @override
  String get chatTerminal => '终端';

  @override
  String get chatThisAction => '操作';

  @override
  String chatToolCalls(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '$count 次',
    );
    return '工具调用 $_temp0';
  }

  @override
  String get chatToolFailed => '工具失败';

  @override
  String get chatToolsCliOther => '其他命令行';

  @override
  String get chatToolsCliSystem => '系统自带';

  @override
  String chatToolsCopied(String name) {
    return '已复制 $name';
  }

  @override
  String get chatToolsCopyCommand => '复制命令';

  @override
  String get chatToolsCopyUrl => '复制网址';

  @override
  String get chatToolsNoFile => '还没找到会话文件，agent 开始对话后会出现';

  @override
  String get chatToolsNoSkills => '这个会话还没用到技能和 MCP';

  @override
  String get chatToolsNoWeb => '这个会话还没访问网址';

  @override
  String get chatToolsNone => '这个会话还没用到技能、MCP、命令行工具和网址';

  @override
  String get chatToolsOldPosse => '电脑上的 posse 版本太旧，更新后才能在手机上看会话用到的技能和工具';

  @override
  String get chatToolsOpenInBrowser => '在浏览器中打开';

  @override
  String chatToolsSearchVia(String via) {
    return '搜索 · $via';
  }

  @override
  String chatToolsServerFailed(String server) {
    return '$server · 失败';
  }

  @override
  String get chatToolsSkill => '技能';

  @override
  String get chatToolsSkillsMcp => '技能和 MCP';

  @override
  String get chatToolsTimeline => '时间线';

  @override
  String get chatToolsTitle => '技能与工具';

  @override
  String get chatToolsViaUser => '你发的';

  @override
  String get chatToolsWeb => '网址';

  @override
  String chatToolsWebSearches(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '网址  搜索 $count 次',
    );
    return '$_temp0';
  }

  @override
  String chatUsingTool(String tool) {
    return '正在用 $tool…';
  }

  @override
  String get chatWorking => '工作中…';

  @override
  String get commonAll => '全部';

  @override
  String get commonCancel => '取消';

  @override
  String get commonClose => '关闭';

  @override
  String get commonCopied => '已复制';

  @override
  String get commonCopy => '复制';

  @override
  String get commonDelete => '删除';

  @override
  String get commonLoading => '正在加载';

  @override
  String get commonMore => '更多';

  @override
  String get commonPaste => '粘贴';

  @override
  String get commonRefresh => '刷新';

  @override
  String get commonResetToDefault => '恢复默认';

  @override
  String get commonRetry => '重试';

  @override
  String get commonSave => '保存';

  @override
  String get commonSelectAll => '全选';

  @override
  String get deskAddressRequired => '先填地址';

  @override
  String get deskAlreadyUnlocked => 'Mac 已经解锁，密码没有发送';

  @override
  String get deskBack => '返回';

  @override
  String get deskCaptureFailed => '采集失败';

  @override
  String get deskChangePasswordTip => '换密码或忘掉';

  @override
  String get deskConnecting => '正在连接';

  @override
  String get deskConnectionDetails => '连接详情';

  @override
  String get deskConnectionSettings => '连接设置';

  @override
  String deskDebugControlLatency(int ms) {
    return '控制延迟 $ms ms';
  }

  @override
  String deskDebugDecode(String ms) {
    return '解码 $ms ms';
  }

  @override
  String deskDebugHeadline(String fps, String received) {
    return '$fps  收到 $received fps';
  }

  @override
  String deskDebugInput(String sent, String acked) {
    return '输入：已发 $sent、已确认 $acked';
  }

  @override
  String deskDebugKeyframes(String count) {
    return '关键帧 $count';
  }

  @override
  String deskDebugLoss(String loss) {
    return '丢包 $loss';
  }

  @override
  String deskDebugPath(String path) {
    return '线路 $path';
  }

  @override
  String deskDebugRate(String bitrate, String bytes, String peak) {
    return '码率 $bitrate（$bytes）  峰值 $peak';
  }

  @override
  String get deskDebugShieldOff => '屏幕保护：未开启';

  @override
  String get deskDebugShieldOn => '屏幕保护：已开启';

  @override
  String deskDebugStreamLatency(int ms) {
    return '画面延迟 $ms ms';
  }

  @override
  String deskDebugView(String zoom, String x, String y) {
    return '缩放 $zoom  平移 $x, $y';
  }

  @override
  String get deskDisconnected => '已断开';

  @override
  String deskDisplayNumbered(String number) {
    return '显示器 $number';
  }

  @override
  String get deskEndGeneric => '连接已结束';

  @override
  String get deskEndNoReport => '电脑没有收到画面报告';

  @override
  String get deskEndStopped => '已在 Mac 上停止';

  @override
  String get deskEndTakenOver => '已被其他设备接管';

  @override
  String get deskEndUnsubscribed => '已停止观看';

  @override
  String get deskEnterPassword => '输入密码';

  @override
  String get deskEntireScreen => '整块屏';

  @override
  String deskEventClick(String point) {
    return '单击 $point';
  }

  @override
  String deskEventClicks(int count, String point) {
    return '$count 击 $point';
  }

  @override
  String deskEventDown(String point) {
    return '按下 $point';
  }

  @override
  String deskEventMove(String point) {
    return '拖动 $point';
  }

  @override
  String deskEventPoint(String point) {
    return '指向 $point';
  }

  @override
  String deskEventRightClick(String point) {
    return '右键 $point';
  }

  @override
  String deskEventScroll(String dx, String dy) {
    return '滚动 $dx, $dy';
  }

  @override
  String deskEventScrollInertia(String dx, String dy) {
    return '滚动 $dx, $dy 惯性';
  }

  @override
  String deskEventText(String text) {
    return '文字 $text';
  }

  @override
  String deskEventUp(String point) {
    return '松开 $point';
  }

  @override
  String get deskFailBusy => '另一台手机正在看';

  @override
  String get deskFailCodec => '这台电脑不支持手机的视频编码';

  @override
  String get deskFailDisconnected => '连接已断开';

  @override
  String get deskFailGeneric => '连接失败';

  @override
  String get deskFailHostUnsupported => '这台主机不支持看桌面';

  @override
  String get deskFailLan => '手机和这台 Mac 不在同一个局域网';

  @override
  String get deskFailNoPlugin => '这台设备不能看桌面';

  @override
  String get deskFailOutdated => '这台电脑的 Posse 需要更新';

  @override
  String get deskFailRoute => '直连和中转都不通';

  @override
  String get deskFailScreenPermission => '请到 Mac 上允许屏幕录制';

  @override
  String get deskFitScreen => '适应屏幕';

  @override
  String get deskForgetPassword => '忘掉密码';

  @override
  String get deskFpsStill => '静止';

  @override
  String get deskQuality => '清晰度';

  @override
  String get deskQualityAuto => '自动';

  @override
  String get deskFrameRate => '帧率';

  @override
  String get deskFrameRateAuto => '自动';

  @override
  String get deskGestureClick => '单击';

  @override
  String get deskGestureDismiss => '点任意处关闭';

  @override
  String get deskGestureDrag => '拖动';

  @override
  String get deskGestureLongPressDrag => '长按到震一下，再拖';

  @override
  String get deskGestureMovePointer => '移动指针';

  @override
  String get deskGesturePan => '移动画面';

  @override
  String get deskGesturePinch => '双指捏合';

  @override
  String get deskGestureRightClick => '右键';

  @override
  String get deskGestureScroll => '滚动';

  @override
  String get deskGestureSlideOne => '单指滑动';

  @override
  String get deskGestureTap => '单指轻点';

  @override
  String get deskGestureTapAtPointer => '单指轻点，点在指针处';

  @override
  String get deskGestureThreeFingerDrag => '三指滑动';

  @override
  String get deskGestureSwitchDirect => '换直接点按';

  @override
  String get deskGestureSwitchTrackpad => '换触控板';

  @override
  String get deskGestureTitle => '手势';

  @override
  String get deskGestureTryDirect => '点一下右侧目标试试';

  @override
  String get deskGestureTryDone => '成功！';

  @override
  String get deskGestureTryTrackpad => '滑指针到目标再轻点';

  @override
  String get deskGestureTwoFingerDrag => '双指拖动';

  @override
  String get deskGestureTwoFingerTap => '双指轻点';

  @override
  String get deskGestureZoom => '缩放';

  @override
  String get deskGestureZoomedDrag => '放大后单指拖动';

  @override
  String get deskHost => '主机';

  @override
  String get deskIndirect => '画面过不了隧道，请在同一个 Wi-Fi 下扫这台 Mac 的局域网码，或改用 Tailscale';

  @override
  String get deskKeyboard => '键盘';

  @override
  String get deskLaptopBackspace => '退格';

  @override
  String get deskLaptopCapsLock => '大写锁定';

  @override
  String get deskLaptopForwardDelete => '向后删除';

  @override
  String get deskLaptopPadOnly => '大触控板';

  @override
  String get deskLaptopReturn => '回车';

  @override
  String get deskLaptopShowKeyboard => '内置键盘';

  @override
  String get deskLaptopSpace => '空格';

  @override
  String get deskLaptopSystemKeyboard => '系统键盘';

  @override
  String get deskLaptopTrackpad => '触控板';

  @override
  String get deskListingWindows => '正在列出窗口…';

  @override
  String get deskMacLocked => 'Mac 已锁屏';

  @override
  String get deskMainDisplay => '主显示器';

  @override
  String get deskMissionControl => '调度中心';

  @override
  String get deskModeDirect => '直接点按模式';

  @override
  String get deskModeTrackpad => '触控板模式';

  @override
  String get deskNoAccessibility => '能看不能操作，请到 Mac 上打开辅助功能';

  @override
  String get deskFallbackAutoRetry => '回退自动设置并重试';

  @override
  String get deskObserveBadge => '观察模式';

  @override
  String get deskObserveExit => '切回控制';

  @override
  String get deskObserveNote => '只看画面，不操作电脑';

  @override
  String get deskObserveTitle => '观察模式';

  @override
  String get deskNoComputer => '没有连着的电脑';

  @override
  String get deskPasswordForgotten => '已忘掉记住的密码';

  @override
  String get deskPasswordHint => '登录密码';

  @override
  String get deskPasswordSaveFailed => '没能记住密码';

  @override
  String get deskPasswordSaved => '已记住密码';

  @override
  String get deskPathLan => '直连';

  @override
  String get deskPathPunched => '打洞直连';

  @override
  String get deskPathRelay => '中转';

  @override
  String get deskPathTailscale => 'Tailscale';

  @override
  String get deskPathTailscaleDerp => 'Tailscale 中继 (DERP)';

  @override
  String get deskPathTailscaleDirect => 'Tailscale 直连';

  @override
  String get deskPaused => '已暂停（后台）';

  @override
  String get deskPort => '端口';

  @override
  String get deskPortRange => '端口要在 1 到 65535';

  @override
  String get deskReconnect => '重新连接';

  @override
  String get deskReconnecting => '正在重连';

  @override
  String get deskRemember => '记住';

  @override
  String deskResolutionMain(String width, String height) {
    return '$width × $height · 主屏';
  }

  @override
  String get deskScreenPermissionHint =>
      'Mac 上打开「系统设置 › 隐私与安全性 › 录屏与系统录音」里的 Posse，再重试';

  @override
  String get deskShieldBadge => '保护';

  @override
  String get deskShieldDisabledNote => '已关闭屏幕保护';

  @override
  String get deskShieldEnabledNote => '已开启屏幕保护';

  @override
  String get deskShieldNote => '电脑实体屏保持黑屏防窥，手机正常查看和操作';

  @override
  String get deskShieldOffConfirmAction => '关闭保护';

  @override
  String get deskShieldOffConfirmBody => '关闭后，电脑实体屏幕会立刻恢复显示当前桌面内容。';

  @override
  String get deskShieldOffConfirmTitle => '关闭屏幕保护？';

  @override
  String get deskShieldPasswordRequired => '请先在电脑端设置隐私屏保密码';

  @override
  String get deskShieldTitle => '屏幕保护';

  @override
  String get deskShortcuts => '快捷键';

  @override
  String get deskShortcutAppWindows => '窗口';

  @override
  String get deskShortcutAppWindowsTip => '应用窗口 (⌃↓)';

  @override
  String get deskShortcutSpotlight => '搜索';

  @override
  String get deskShortcutSpotlightTip => '聚焦搜索 (⌘Space)';

  @override
  String get deskShortcutSwitchApp => '切换';

  @override
  String get deskShortcutSwitchAppTip => '切换 App (⌘Tab)';

  @override
  String get deskShortcutSwitchInput => '中/英';

  @override
  String get deskShortcutSwitchInputTip => '切换电脑输入法 (⌃Space)';

  @override
  String get deskSpaceLeft => '◀ 空间';

  @override
  String get deskSpaceRight => '空间 ▶';

  @override
  String get deskStepChannel => '建立通道';

  @override
  String get deskStepConnect => '连接电脑';

  @override
  String get deskStepPicture => '等待画面';

  @override
  String get deskToLandscape => '切到横屏';

  @override
  String get deskToPortrait => '切到竖屏';

  @override
  String get deskToolbarCollapse => '收起工具条';

  @override
  String get deskToolbarExpand => '展开工具条';

  @override
  String get deskToolbarHiddenHint => '已隐藏浮动控件，点右侧恢复钮或三指轻点恢复';

  @override
  String get deskToolbarHide => '隐藏浮动控件';

  @override
  String get deskToolbarHideNote => '保留右侧恢复钮';

  @override
  String get deskToolbarRestore => '恢复控件';

  @override
  String get deskToolbarRestoreAction => '恢复';

  @override
  String get deskUdpAddress => 'UDP 地址';

  @override
  String get deskUnlock => '解锁';

  @override
  String get deskUnlocking => '正在解锁…';

  @override
  String get deskUnlockNoteRemember => '「记住」仅将密码保存在本机';

  @override
  String get deskUse => '使用';

  @override
  String get deskViewTip => '画面';

  @override
  String get deskWaitingPicture => '已连上，等画面';

  @override
  String get deskWindowGone => '窗口关掉了或不在这个空间，回到整块屏';

  @override
  String get deskWindows => '窗口';

  @override
  String get deskWindowsEmpty => '这个空间里没有可以单独看的窗口';

  @override
  String get deskWindowsError => '列不出窗口，稍后再试';

  @override
  String get errorBadPairingCode => '配对码不对，重新扫一次或者重新复制';

  @override
  String get errorBinaryFile => '这是二进制文件，没法当文本打开';

  @override
  String get errorCantConnect => '连不上电脑：确认电脑上的 Posse 开着，手机和电脑在同一个网络';

  @override
  String get errorConnectionLost => '和电脑的连接断开了，正在重连';

  @override
  String get errorFileTooLarge => '文件太大，手机上打不开';

  @override
  String get errorFirstConnect =>
      '连不上电脑：确认电脑上的 Posse 开着、手机和电脑在同一个网络，并在手机设置里允许 Posse 使用无线数据和本地网络';

  @override
  String get errorNoNewTerminal => '电脑没有返回新终端';

  @override
  String get errorNotAFile => '这不是文件';

  @override
  String get errorNotConnected => '还没连上电脑';

  @override
  String get errorDesktopTooOld => '电脑上的 Posse 是旧版，连不上这个 App：在电脑上更新 Posse';

  @override
  String get errorOldDesktop => '电脑上的 Posse 是旧版，不支持这个功能：在电脑上更新 Posse';

  @override
  String get errorOutsideWorkspace => '路径不在工作区里';

  @override
  String get errorTimeout => '电脑没有回应，可能已经休眠或者网络断了';

  @override
  String get filesBinary => '二进制文件，手机上看不了内容';

  @override
  String filesCantOpenLink(String url) {
    return '打不开这个链接：$url';
  }

  @override
  String get filesChangesAndFiles => '改动和文件';

  @override
  String get filesDetails => '详细信息';

  @override
  String get filesDownloadDisconnected => '和电脑的连接断了，下好的部分留着';

  @override
  String get filesDownloadOldPosse => '电脑上的 posse 版本太旧，更新后才能下载';

  @override
  String get filesDownloadSlow => '网络太慢，没下完，下好的部分留着';

  @override
  String get filesEmptyFolder => '目录是空的';

  @override
  String get filesFetching => '正在从电脑取文件…';

  @override
  String get filesFetchingVideo => '正在从电脑取视频…';

  @override
  String filesFetchingVideoProgress(String done, String total) {
    return '正在从电脑取视频  $done / $total';
  }

  @override
  String get filesFindButton => '按文件名或路径找';

  @override
  String get filesNoAlbumAccess => '没有相册权限：在系统设置里允许 Posse 访问照片';

  @override
  String get filesNoHighlight => '文件较大，不着色';

  @override
  String get filesNoSpace => '手机空间不够，没存进相册';

  @override
  String get filesNoStorageAccess => '没有存储权限：在系统设置里允许 Posse 访问存储';

  @override
  String get filesNotInWorkspace => '这个文件不在当前工作区里，手机上打不开';

  @override
  String get filesPause => '暂停';

  @override
  String get filesPlay => '播放';

  @override
  String get filesPreview => '预览';

  @override
  String get filesResumeDownload => '接着下载';

  @override
  String get filesSaveToAlbum => '存到相册';

  @override
  String get filesSaveToAlbumFailed => '没存进相册，稍后再试';

  @override
  String get filesSaveToDownloads => '存到下载';

  @override
  String get filesSaveToDownloadsFailed => '没存进下载目录，稍后再试';

  @override
  String get filesSavedToAlbum => '已存到相册的「Posse」相簿';

  @override
  String filesSavedToDownloads(String name) {
    return '已存到「下载/Posse」：$name';
  }

  @override
  String get filesShare => '分享';

  @override
  String get filesSource => '源码';

  @override
  String get filesSvgError => '无法渲染这个 SVG';

  @override
  String get filesTitle => '文件';

  @override
  String get filesTooLarge => '文件超过 500 MB，不往手机上下载';

  @override
  String get filesTruncated => '文件太大，只显示前 512 KB';

  @override
  String filesVideoCantPlay(String error) {
    return '这个视频手机上放不了：$error';
  }

  @override
  String get filesVideoOldPosse => '电脑上的 posse 版本太旧，更新后才能在手机上播放视频';

  @override
  String get filesVideoSlow => '网络太慢，视频没下完，下好的部分留着';

  @override
  String get filesVideoTooLarge => '视频超过 500 MB，手机上不下载';

  @override
  String gitAhead(int count) {
    return '领先 $count';
  }

  @override
  String gitBehind(int count) {
    return '落后 $count';
  }

  @override
  String get gitBranchesTitle => '切换分支';

  @override
  String get gitBranchesPickRepo => '在哪个仓库切换分支';

  @override
  String get gitBranchesSearch => '搜索分支';

  @override
  String get gitBranchesLocal => '本地';

  @override
  String get gitBranchesRemote => '远程';

  @override
  String get gitBranchesNoMatch => '没有匹配的分支';

  @override
  String get gitBranchCurrent => '当前分支';

  @override
  String gitBranchInWorkspace(String workspace) {
    return '在 $workspace 里检出着';
  }

  @override
  String gitBranchInWorktree(String dir) {
    return '在 worktree $dir 里检出着';
  }

  @override
  String gitBranchesBusy(String operation) {
    return '$operation 还没做完，不能切换分支';
  }

  @override
  String gitCheckoutAgentTitle(String agent) {
    return '$agent 正在这个工作区里工作';
  }

  @override
  String get gitCheckoutAgentBody => '切换分支会改动工作目录里的文件，可能打乱它正在做的修改。';

  @override
  String get gitCheckoutAnyway => '仍然切换';

  @override
  String gitSwitchedTo(String branch) {
    return '已切换到 $branch';
  }

  @override
  String get gitBinaryDiff => '二进制文件，手机上看不了差异';

  @override
  String gitChangedFiles(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '$count 个文件有改动',
    );
    return '$_temp0';
  }

  @override
  String get gitChanges => '改动';

  @override
  String get gitClean => '工作区是干净的，没有改动';

  @override
  String get gitConflicts => '冲突';

  @override
  String get gitDeleted => '已删除';

  @override
  String get gitDetachedHead => '分离头指针';

  @override
  String get gitDiffTruncated => '差异太长，只显示前面一部分';

  @override
  String get gitFlatView => '平铺';

  @override
  String gitHunkLine(int line) {
    return '第 $line 行';
  }

  @override
  String get gitImageBefore => '改之前';

  @override
  String get gitImageNewFile => '新文件，之前没有';

  @override
  String get gitImageNow => '现在';

  @override
  String get gitImageTooLarge => '图片超过 10 MB，手机上不显示';

  @override
  String get gitImageUndrawable => '这张图手机上画不出来';

  @override
  String get gitNoDifferences => '没有差异';

  @override
  String get gitStatsBinary => '二进制';

  @override
  String get gitStatsImage => '图片';

  @override
  String get gitStatsNewFile => '新文件';

  @override
  String gitTracking(String upstream) {
    return '跟踪 $upstream';
  }

  @override
  String get gitTreeView => '按目录';

  @override
  String get gitUnversioned => '未跟踪';

  @override
  String get gitViewFullFile => '查看完整文件';

  @override
  String get historyAlreadyOpen => '这个会话已经在电脑上开着';

  @override
  String get historyAnyWordNotice => '没有同时含所有词的会话，下面是含其中任一个词的';

  @override
  String get historyByFolderTip => '按文件夹分组，点按时间';

  @override
  String get historyByTimeTip => '按时间分组，点按文件夹';

  @override
  String get historyClearSearch => '清除';

  @override
  String get historyContinueOnComputer => '在电脑上继续';

  @override
  String get historyCopyHandoff => '复制交接';

  @override
  String get historyCopyResumeCommand => '复制恢复命令';

  @override
  String get historyEmptyComputer => '电脑上还没有会话历史';

  @override
  String historyEmptyComputerAgent(String agent) {
    return '电脑上还没有 $agent 的会话历史';
  }

  @override
  String get historyEmptyFolder => '这个目录还没有会话历史';

  @override
  String historyEmptyFolderAgent(String agent) {
    return '这个目录还没有 $agent 的会话历史';
  }

  @override
  String get historyLast30Days => '最近 30 天';

  @override
  String get historyLast7Days => '最近 7 天';

  @override
  String get historyNoResults => '没有找到';

  @override
  String get historyNotYetOpen => '电脑上的会话还没出现，稍后在首页找它';

  @override
  String get historyOldPosse => '电脑上的 Posse 太旧，更新后才能看历史';

  @override
  String get historyOlder => '1 个月前';

  @override
  String get historyOpening => '正在打开…';

  @override
  String get historyResumed => '已在电脑上接着这个会话';

  @override
  String get historySearchHint => '搜索提问、回复和工具输出';

  @override
  String get historyToday => '今天';

  @override
  String get historyUnknownFolder => '未知文件夹';

  @override
  String get historyUntitled => '（没有标题）';

  @override
  String get historyViewOnPhone => '在手机上看';

  @override
  String get historyYesterday => '昨天';

  @override
  String get homeAddressDirect => '直连 · QUIC';

  @override
  String get homeAddressRelay => '经中转 · QUIC';

  @override
  String get homeCantConnect => '连不上这台电脑。';

  @override
  String get homeComputerFallback => '电脑';

  @override
  String homeComputerWithHost(String name, String host) {
    return '$name（$host）';
  }

  @override
  String get homeConnecting => '正在连接电脑…';

  @override
  String get homeDisconnect => '断开连接';

  @override
  String get homeDisconnected => '已断开';

  @override
  String homeDisconnectedList(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '已断开 · 可以连接的电脑 $count 台',
    );
    return '$_temp0';
  }

  @override
  String homeDisconnectedNamed(String name) {
    return '$name · 已断开';
  }

  @override
  String get homeFailed => '连不上';

  @override
  String homeFailedNamed(String name) {
    return '$name · 连不上';
  }

  @override
  String get homeForget => '忘掉';

  @override
  String get homeForgetBody => '之后要重新扫码才能连上它。';

  @override
  String get homeForgetComputer => '忘掉这台电脑';

  @override
  String homeForgetConfirm(String name) {
    return '忘掉 $name';
  }

  @override
  String get homeHistoryTip => '历史';

  @override
  String get homeLongPressHint => '长按一台电脑可以改名或忘掉它';

  @override
  String get homeNoRunning => '没有运行中的会话';

  @override
  String get homeNoWorkspaces => '电脑上的 Posse 还没有工作区';

  @override
  String get homeReconnecting => '连接断开，正在重连…';

  @override
  String get homeRemoteDesktop => '看桌面';

  @override
  String get homeHostLinux => 'Linux';

  @override
  String get homeHostHeadless => '无头服务端';

  @override
  String homeHostSubtitleWithTag(String tag, String endpoint) {
    return '$tag · $endpoint';
  }

  @override
  String get hostDetailsTitle => '主机详情';

  @override
  String get hostDetailDisconnected => '连接主机后可查看服务端详情与资源占用。';

  @override
  String get hostDetailLegacyNote => '升级电脑端 Posse 后可查看内存明细。';

  @override
  String get hostDetailLoading => '正在读取…';

  @override
  String get hostDetailCopied => '已复制';

  @override
  String get hostSectionServer => '服务端';

  @override
  String get hostSectionResources => '资源占用';

  @override
  String get hostFieldConnection => '连接';

  @override
  String get hostFieldEdition => '形态';

  @override
  String get hostEditionHeadlessManaged => '无头服务端（托管）';

  @override
  String get hostEditionHeadlessCustom => '无头服务端（自定义）';

  @override
  String get hostEditionFull => 'Posse.app（完整版）';

  @override
  String get hostFieldVersion => '版本';

  @override
  String get hostFieldPlatform => '系统';

  @override
  String get hostFieldProcess => '进程';

  @override
  String hostProcessPid(String pid) {
    return 'PID $pid';
  }

  @override
  String hostProcessUp(String uptime) {
    return '已运行 $uptime';
  }

  @override
  String get hostFieldDataDir => '数据目录';

  @override
  String get hostResTotalMem => '总内存';

  @override
  String get hostResDaemonMem => '常驻进程内存';

  @override
  String get hostResTerminals => '终端';

  @override
  String hostResTerminalsCount(int running, int total) {
    return '运行中 $running / 共 $total';
  }

  @override
  String get hostResTermsMem => '终端进程';

  @override
  String get hostResCounting => '正在统计…';

  @override
  String get hostResNoProcs => '无子进程明细';

  @override
  String get hostResOpenSession => '打开会话';

  @override
  String get hostResTruncated => '部分深层进程树已截断。';

  @override
  String hostResProcGroup(String name, int count) {
    return '$name ×$count';
  }

  @override
  String get hostFieldBattery => '电源';

  @override
  String get hostBatteryCharging => '充电中';

  @override
  String get hostBatteryPlugged => '已接电源';

  @override
  String get hostBatteryOnBattery => '使用电池';

  @override
  String get hostUptimeSeconds => '不足 1 分钟';

  @override
  String hostUptimeMins(int mins) {
    return '$mins 分钟';
  }

  @override
  String hostUptimeHours(int hours, int mins) {
    return '$hours 小时 $mins 分钟';
  }

  @override
  String hostUptimeDays(int days, int hours) {
    return '$days 天 $hours 小时';
  }

  @override
  String get homeRename => '重命名';

  @override
  String get homeRenameHelper => '只改手机上显示的名字，清空就用电脑自己的名字';

  @override
  String get homeRenameHint => '名字';

  @override
  String get homeRenameTitle => '给电脑改名';

  @override
  String get homeScanToAdd => '扫码添加电脑';

  @override
  String get homeSettingsTip => '设置';

  @override
  String get homeTabProjects => '项目';

  @override
  String get homeTabRunning => '运行中';

  @override
  String homeWaitingBanner(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '$count 个会话等你处理',
    );
    return '$_temp0';
  }

  @override
  String get homeWaitingConnection => '等连上电脑';

  @override
  String get keysAltHint => '例如 b、f、.';

  @override
  String get keysAltM => 'Alt + M：触发追问';

  @override
  String get keysAltWhich => 'Alt 加哪个键';

  @override
  String get keysBar => '快捷键栏';

  @override
  String get keysBuiltin => '内置';

  @override
  String get keysClear => '清空输入框';

  @override
  String get keysCtrlC => 'Ctrl + C：结束程序';

  @override
  String get keysCtrlHint => '例如 r、d、z、l';

  @override
  String get keysCtrlInvalid => 'Ctrl 只能加字母或 @ [ \\ ] ^ _ ?';

  @override
  String get keysCtrlWhich => 'Ctrl 加哪个键';

  @override
  String get keysDown => '方向键：下';

  @override
  String get keysEdit => '编辑快捷键';

  @override
  String get keysEnter => '回车';

  @override
  String get keysEnterAfter => '输入后回车';

  @override
  String get keysEsc => 'Esc：中断、退出';

  @override
  String get keysImage => '发送文件（照片、视频、文件）';

  @override
  String get keysKindSpecial => '特殊键';

  @override
  String get keysKindText => '文字';

  @override
  String get keysLabel => '按钮上的字';

  @override
  String keysLabelHint(String shown) {
    return '不填就用 $shown';
  }

  @override
  String get keysLabelHintEmpty => '不填就用要输入的文字';

  @override
  String get keysLeft => '方向键：左';

  @override
  String get keysNew => '新建快捷键';

  @override
  String get keysPaste => '粘贴剪贴板';

  @override
  String get keysResetOrder => '恢复默认顺序';

  @override
  String get keysResetOrderNote => '保留自定义键';

  @override
  String get keysRight => '方向键：右';

  @override
  String get keysSendNow => 'Ctrl + Enter：排队的消息马上交给 Claude';

  @override
  String get keysShiftTab => 'Shift + Tab：切换模式';

  @override
  String get keysSpace => '空格：多选勾选';

  @override
  String get keysSpecialWhich => '哪个键';

  @override
  String get keysTab => 'Tab：补全';

  @override
  String get keysText => '输入的文字';

  @override
  String get keysTextHint => '例如 /compact';

  @override
  String get keysTitle => '终端快捷键';

  @override
  String keysTypeText(String text) {
    return '输入「$text」';
  }

  @override
  String keysTypeTextEnter(String text) {
    return '输入「$text」并回车';
  }

  @override
  String get keysUp => '方向键：上';

  @override
  String mermaidCantDraw(String error) {
    return '画不出图：$error';
  }

  @override
  String get mermaidNoSize => '图的尺寸为空';

  @override
  String get mermaidNoSvg => 'Pele 没有画出 SVG';

  @override
  String get mermaidTimeout => '画图超时';

  @override
  String get pairAddTitle => '添加电脑';

  @override
  String get pairCameraDenied => '需要相机权限才能扫码：在系统设置里允许 Posse 使用相机，也可以把配对码贴进来。';

  @override
  String get pairCameraFailed => '打不开相机，可以把配对码贴进来。';

  @override
  String get pairClipboardEmpty => '剪贴板是空的。';

  @override
  String get pairClipboardNotCode => '剪贴板里不是配对码。';

  @override
  String get pairConnect => '连接';

  @override
  String get pairConnectTitle => '连接 Posse';

  @override
  String pairConnected(String name) {
    return '已连上 $name';
  }

  @override
  String pairConnectedAt(String name, String address) {
    return '已连上 $name，地址 $address';
  }

  @override
  String get pairConnecting => '正在连接…';

  @override
  String get pairHideManual => '收起';

  @override
  String get pairManual => '手动输入';

  @override
  String get pairPasteCode => '粘贴配对码';

  @override
  String get pairScanAim => '对准电脑上 Posse 的配对码';

  @override
  String get pairScanButton => '扫码配对';

  @override
  String get pairScanClipboardEmpty => '剪贴板是空的';

  @override
  String get pairScanClipboardNotCode => '剪贴板里不是配对码';

  @override
  String get pairStepOpenDetail => '点窗口左下角的手机图标';

  @override
  String get pairStepOpenTitle => '在电脑上打开 Posse';

  @override
  String get sessionCloseSession => '关闭会话';

  @override
  String sessionClosePinOfferBody(String agent) {
    return '$agent 会被结束。选择「固定并关闭」可将其保留在工作区，点击可随时恢复。';
  }

  @override
  String sessionClosePinnedBody(String agent) {
    return '$agent 会被结束。这个已固定的会话会保留在工作区，点击可随时恢复。';
  }

  @override
  String sessionCloseSessionBody(String agent) {
    return '$agent 会被结束，还没做完的事会中断。对话记录留在电脑的会话历史里，之后可以在桌面端恢复。';
  }

  @override
  String get sessionCloseSessionConfirm => '关闭这个会话？';

  @override
  String get sessionCloseTerminal => '关闭终端';

  @override
  String sessionCloseTerminalBody(String title) {
    return '「$title」里正在运行的程序会被结束。';
  }

  @override
  String get sessionCloseTerminalConfirm => '关闭这个终端？';

  @override
  String get sessionDeskLayout => '电脑布局';

  @override
  String get sessionDeskLayoutNote => '缩到屏幕宽度，双指放大后可以滑动';

  @override
  String sessionDetailApprove(String tool) {
    return '等你批准 $tool';
  }

  @override
  String get sessionDetailDone => '本轮完成';

  @override
  String get sessionDetailLost => '未恢复，点开时拉起';

  @override
  String get sessionDetailParked => '已固定';

  @override
  String get sessionOpen => '打开会话';

  @override
  String get sessionPin => '固定会话';

  @override
  String get sessionPinAndClose => '固定并关闭';

  @override
  String get sessionUnpin => '取消固定';

  @override
  String get sessionQuickRestart => '快速重启会话';

  @override
  String get sessionRestarted => '已快速重启会话';

  @override
  String get sessionRename => '重命名…';

  @override
  String get sessionRenameTitle => '重命名会话';

  @override
  String get sessionRenameHint => '会话名称';

  @override
  String get sessionRenameHelper => '留空可恢复默认名称。';

  @override
  String get sessionResetName => '恢复默认名称';

  @override
  String get sessionCopyRef => '复制引用';

  @override
  String get sessionCopyTerminalId => '复制终端 ID';

  @override
  String get sessionCopyTaskId => '复制任务 ID';

  @override
  String get sessionCopySessionId => '复制会话 ID';

  @override
  String sessionRefLine(String name, String parts) {
    return '$name：$parts';
  }

  @override
  String sessionRefNamed(String name, String title) {
    return '$name「$title」';
  }

  @override
  String get sessionRefSeparator => '，';

  @override
  String sessionRefTerminal(String id) {
    return '终端 $id（posse terminal read $id）';
  }

  @override
  String sessionRefTask(String id) {
    return '任务 $id（posse task show $id）';
  }

  @override
  String sessionRefSession(String id) {
    return '会话 $id（posse history show $id）';
  }

  @override
  String get sessionSwipeOpen => '打开';

  @override
  String get sessionSwipePin => '固定';

  @override
  String get sessionSwipeUnpin => '取消固定';

  @override
  String get sessionDetailTerminalOnly => '只能看终端';

  @override
  String sessionDetailUsing(String tool) {
    return '正在用 $tool';
  }

  @override
  String get sessionDetailWaiting => '等你处理';

  @override
  String get sessionMedia => '图片与视频';

  @override
  String get sessionNew => '新建会话';

  @override
  String get sessionNoWorkspaces => '还没有工作区';

  @override
  String get sessionOpenTerminal => '打开终端';

  @override
  String get sessionOpenWith => '用什么开';

  @override
  String get sessionPickWorkspace => '在哪个工作区';

  @override
  String get sessionPromptHint => '第一句话（可选）';

  @override
  String sessionStartChat(String agent) {
    return '开始和 $agent 对话';
  }

  @override
  String get sessionStarting => '正在启动…';

  @override
  String get sessionStateBackground => '后台等待';

  @override
  String get sessionStateIdle => '空闲';

  @override
  String get sessionStateStarting => '启动中';

  @override
  String get sessionStateTasks => '等待任务';

  @override
  String get sessionStateUnread => '本轮完成，还没看';

  @override
  String get sessionStateWaiting => '待处理';

  @override
  String get sessionStateWorking => '工作中';

  @override
  String get sessionTerminal => '终端';

  @override
  String get sessionTools => '技能与工具';

  @override
  String get sessionWorkspace => '工作区';

  @override
  String get settingsAbout => '关于';

  @override
  String get settingsAppearance => '外观';

  @override
  String get settingsChat => '对话';

  @override
  String get settingsCheckFailed => '检查失败，稍后再试';

  @override
  String get settingsCheckUpdate => '检查更新';

  @override
  String get settingsComputer => '电脑';

  @override
  String get settingsDeskDirect => '直接点按';

  @override
  String get settingsDeskDirectNote => '直接点按目标，长按拖动，放大后单指平移。';

  @override
  String get settingsDeskPasswords => '记住的 Mac 密码';

  @override
  String settingsDeskPasswordsCount(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '记着 $count 台电脑的登录密码',
    );
    return '$_temp0';
  }

  @override
  String get settingsDeskPasswordsForget => '全部忘掉';

  @override
  String get settingsDeskPasswordsNone => '没有记住的密码';

  @override
  String get settingsDeskScrollNatural => '自然';

  @override
  String get settingsDeskScrollNaturalNote => '内容跟随手指方向移动。';

  @override
  String get settingsDeskScrollReverse => '反向';

  @override
  String get settingsDeskScrollReverseNote => '双指下滑时页面向下滚动。';

  @override
  String get settingsDeskScrollTitle => '双指滚动方向';

  @override
  String get settingsDeskTrackpad => '触控板';

  @override
  String get settingsDeskTrackpadNote => '单指移动指针、轻点单击、三指拖动。';

  @override
  String get settingsExpandTools => '工具调用默认展开';

  @override
  String get settingsFontSample => 'agent 正在运行 Claude Code';

  @override
  String get settingsFontSize => '字号';

  @override
  String get settingsHome => '首页';

  @override
  String get settingsKeys => '快捷键';

  @override
  String settingsKeysCustom(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '自定义 $count 个',
    );
    return '$_temp0';
  }

  @override
  String get settingsLanguageSystem => '跟随系统';

  @override
  String get settingsLanguageTitle => '语言';

  @override
  String get settingsNotConnected => '没有连接';

  @override
  String get settingsOpenChat => '对话';

  @override
  String get settingsOpenFirst => '点开会话时先看';

  @override
  String get settingsOpenTerminal => '终端';

  @override
  String settingsPairedCount(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '共配对 $count 台',
    );
    return '$_temp0';
  }

  @override
  String get settingsProjectMeta => '项目显示分支和路径';

  @override
  String get settingsPushDenied => '已开启的通知或角标被 iOS 限制，请在系统设置中允许。';

  @override
  String get settingsPushDone => 'agent 完成时';

  @override
  String get settingsPushFailed => '没能开启通知，重新连上电脑后会再试。';

  @override
  String get settingsPushNoRelay => '需在电脑端「手机 › 外网中转」配置后才能推送。';

  @override
  String get settingsPushOldComputer => '更新这台电脑上的 Posse，才能独立控制通知和角标。';

  @override
  String get settingsPushOn => 'App 在后台且 Mac 空闲时推送。';

  @override
  String get settingsPushBadge => '角标';

  @override
  String get settingsPushOldRelay => '当前中转不支持仅更新角标，请更新中转或重连。';

  @override
  String get settingsPushSystemSettings => '打开系统设置';

  @override
  String get settingsPushTitle => '通知';

  @override
  String get settingsBackgroundTitle => '后台';

  @override
  String get settingsBackgroundKeep => '后台保持连接';

  @override
  String get settingsBackgroundKeepOff => '切到后台后约 30 秒自动断开。';

  @override
  String get settingsBackgroundKeepOn => '会增加耗电。';

  @override
  String get settingsPushUnknown => '连上电脑后生效。';

  @override
  String get settingsPushWaiting => 'agent 等你处理时';

  @override
  String get settingsShowReasoning => '显示思考过程';

  @override
  String get settingsTerminal => '终端';

  @override
  String get settingsThemeDark => '深色';

  @override
  String get settingsThemeLight => '浅色';

  @override
  String get settingsThemeSystem => '跟随系统';

  @override
  String get settingsTitle => '设置';

  @override
  String get settingsUpToDate => '已是最新';

  @override
  String settingsUpdateTo(String version, String build) {
    return '更新到 $version（$build）';
  }

  @override
  String settingsVersionBuild(String version, String build) {
    return '$version（$build）';
  }

  @override
  String get settingsWorkspaceMeta => '工作区显示分支';

  @override
  String get tailscaleAdvanced => '高级设置';

  @override
  String get tailscaleAuthKey => '认证密钥（可选）';

  @override
  String get tailscaleAuthKeyNote => '仅用于一次性登录，不写入磁盘。';

  @override
  String get tailscaleAuthKeyPlaceholder => 'tskey-auth-…';

  @override
  String get tailscaleControlUrl => '控制服务器地址（Headscale）';

  @override
  String get tailscaleControlUrlPlaceholder => '留空使用官方 Tailscale';

  @override
  String get tailscaleCopyLoginUrl => '复制登录链接';

  @override
  String tailscaleCurrentRoute(String route) {
    return '当前路径：$route';
  }

  @override
  String get tailscaleDisableBind => '跟随系统代理或 VPN 路由';

  @override
  String get tailscaleEnable => '开启内置 Tailscale';

  @override
  String get tailscaleError => '出错';

  @override
  String get tailscaleErrorGeneric => '内置 Tailscale 操作失败，请重试。';

  @override
  String get tailscaleErrorNotRunning => '内置 Tailscale 节点尚未运行。';

  @override
  String get tailscaleErrorStateDir => '无法访问本地 Tailscale 状态目录。';

  @override
  String get tailscaleErrorUnavailable => '当前设备不支持内置 Tailscale。';

  @override
  String get tailscaleHostname => '节点名称';

  @override
  String get tailscaleHostnamePlaceholder => '默认：posse-mobile';

  @override
  String get tailscaleInvalidAuthUrl => '登录链接不是有效的 http/https 地址。';

  @override
  String get tailscaleInvalidControlUrl => '控制服务器地址必须是有效的 http/https 地址。';

  @override
  String get tailscaleNeedsApproval => '等待审批';

  @override
  String get tailscaleNeedsApprovalNote => '请在 Tailscale 管理后台批准这台设备以完成连接。';

  @override
  String get tailscaleNeedsLogin => '需要登录';

  @override
  String get tailscaleNote => '独立内置节点，不占用系统 VPN，可与代理工具共存。';

  @override
  String get tailscaleOff => '未开启';

  @override
  String get tailscaleOpenLogin => '打开登录页面';

  @override
  String get tailscaleOpenLoginFailed => '无法在浏览器中打开登录链接。';

  @override
  String get tailscaleRefreshLogin => '刷新链接';

  @override
  String get tailscaleReset => '重置节点身份';

  @override
  String get tailscaleResetBody =>
      '将注销内置 Tailscale 节点、清除本地密钥与状态并关闭开关，下次使用需要重新登录。';

  @override
  String get tailscaleResetConfirm => '重置内置 Tailscale 节点身份？';

  @override
  String tailscaleResetLocalOnly(String reason) {
    return '本地状态已清除，但远端注销失败：$reason';
  }

  @override
  String get tailscaleRunning => '已连接';

  @override
  String get tailscaleSaved => '设置已保存';

  @override
  String get tailscaleStarting => '正在启动';

  @override
  String get tailscaleStopped => '已停止';

  @override
  String get tailscaleTitle => '内置 Tailscale';

  @override
  String terminalCantOpenLink(String url) {
    return '打不开这个链接：$url';
  }

  @override
  String get terminalClipboardEmpty => '剪贴板里没有文字或图片';

  @override
  String get terminalCopyJoinDirectly => '不加空格拼接';

  @override
  String get terminalCopyJoinWithSpace => '用空格连接';

  @override
  String get terminalCopyKeepLineBreaks => '保留换行';

  @override
  String get terminalCopySelection => '复制选区';

  @override
  String get terminalInsertToInput => '填入输入框';

  @override
  String get terminalExited => '终端已经退出';

  @override
  String get terminalKeyClear => '清空';

  @override
  String get terminalKeySpace => '空格';

  @override
  String get terminalNotInWorkspace => '这个文件不在当前工作区里，手机上打不开';

  @override
  String get terminalSendFile => '发送文件';

  @override
  String get terminalSendNow => '立即发送';

  @override
  String get terminalSwitchToChat => '切换到对话';

  @override
  String timeDaysAgo(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '$count 天前',
    );
    return '$_temp0';
  }

  @override
  String timeHoursAgo(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '$count 小时前',
    );
    return '$_temp0';
  }

  @override
  String get timeJustNow => '刚刚';

  @override
  String timeMinutesAgo(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '$count 分钟前',
    );
    return '$_temp0';
  }

  @override
  String get updateAndroidNote => '更新不丢配对；首次更新需在系统设置中允许安装应用。';

  @override
  String get updateBadPackage => '打不开安装：安装包不在更新目录里';

  @override
  String updateBanner(String version, String build) {
    return '新版本 $version（$build）';
  }

  @override
  String updateBuild(String build) {
    return '构建 $build';
  }

  @override
  String get updateButton => '更新';

  @override
  String get updateCantInstall => '打不开安装，稍后再试';

  @override
  String updateCurrent(String version, String build) {
    return '当前 $version（$build）';
  }

  @override
  String get updateDownloadFailed => '下载失败，稍后再试';

  @override
  String get updateDownloading => '正在下载…';

  @override
  String updateDownloadingPercent(int percent) {
    return '正在下载 $percent%';
  }

  @override
  String get updateInstallDenied => '要在系统设置里允许 Posse 安装应用，才能更新';

  @override
  String get updateIosNote => '后台下载，可在主屏幕图标查看进度，更新不丢配对。';

  @override
  String get updateOpening => '正在打开安装…';

  @override
  String get updateRequesting => '正在请求安装…';

  @override
  String get updateSkip => '不再提示这个版本';

  @override
  String updateTitle(String version) {
    return '新版本 $version';
  }

  @override
  String uploadSendingFile(int count, int index) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '正在发送文件 $index/$count',
      one: '正在发送文件',
      zero: '正在发送文件',
    );
    return '$_temp0';
  }

  @override
  String uploadSendingImage(int count, int index) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '正在发送图片 $index/$count',
      one: '正在发送图片',
      zero: '正在发送图片',
    );
    return '$_temp0';
  }

  @override
  String get usageGrokModels => 'Grok 模型';

  @override
  String get usageGrokModelsShort => 'Grok';

  @override
  String get usageListSeparator => '，';

  @override
  String usageNamedWindow(String name, String window) {
    return '$name $window';
  }

  @override
  String get usageNotConnected => '电脑没有连上';

  @override
  String get usageOldPosse => '电脑上的 Posse 太旧，更新后才能刷新';

  @override
  String get usageAICreditActivity => '积分明细';

  @override
  String usageAICreditBalance(int count, String stale) {
    return 'AI 积分余额 $count$stale';
  }

  @override
  String usageOnDemand(String used, String stale) {
    return '按需用量 $used$stale';
  }

  @override
  String usageOnDemandLimited(String used, String limit, String stale) {
    return '按需用量 $used，上限 $limit$stale';
  }

  @override
  String get usageOtherModels => '其他模型';

  @override
  String get usageOtherModelsShort => '其他';

  @override
  String get usagePerMonth => '/月';

  @override
  String get usageOldValue => '旧值';

  @override
  String get usagePendingUpdate => '待更新';

  @override
  String get usageReading => '正在更新…';

  @override
  String get usageQueryDisabled => '在线查询已关闭，显示上次读数';

  @override
  String get usageCodexLoginRequired =>
      '请在电脑上运行 codex login，用 ChatGPT 账号重新登录后刷新用量。';

  @override
  String get usageCodexFileStorageRequired =>
      'Codex 用量查询只支持 file 登录存储。请在电脑上将 cli_auth_credentials_store 设为 file，再运行 codex login 登录。';

  @override
  String get usageCodexDetailsFailed => '用量已更新，但重置卡明细读取失败。显示上次重置卡读数，请稍后刷新重试。';

  @override
  String get usageCodexReadFailed => 'Codex 用量更新失败，请稍后重试。';

  @override
  String usageOldReading(String time) {
    return '旧值 · $time';
  }

  @override
  String usageReadingFrom(String time) {
    return '$time的读数';
  }

  @override
  String get usageRemaining => '剩余';

  @override
  String usageResetCards(int count, String stale) {
    return '重置卡 $count 张$stale';
  }

  @override
  String usageResetCardsExpiring(int count, String date, String stale) {
    return '重置卡 $count 张，最早一张 $date 过期$stale';
  }

  @override
  String get usageResetDone => '已重置';

  @override
  String usageResetsAt(String date) {
    return '$date 重置';
  }

  @override
  String usageResetsInHours(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '$count 小时后重置',
    );
    return '$_temp0';
  }

  @override
  String usageResetsInHoursMinutes(int hours, int minutes) {
    return '$hours 小时 $minutes 分钟后重置';
  }

  @override
  String usageResetsInMinutes(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '$count 分钟后重置',
    );
    return '$_temp0';
  }

  @override
  String usageShares(String shares, String stale) {
    return '本周用量用在 $shares$stale';
  }

  @override
  String usageShownPercent(String kind, String percent) {
    return '$kind $percent';
  }

  @override
  String usageStaleReading(String time) {
    return '（$time的读数）';
  }

  @override
  String get usageTitle => '套餐用量';

  @override
  String get usageUsed => '已用';

  @override
  String get usageWindowDay => '每天';

  @override
  String get usageWindowDayShort => '天';

  @override
  String usageWindowDays(int count) {
    return '$count 天';
  }

  @override
  String get usageWindowFiveHours => '5 小时';

  @override
  String usageWindowHours(int count) {
    return '$count 小时';
  }

  @override
  String get usageWindowMonth => '每月';

  @override
  String get usageWindowMonthShort => '月';

  @override
  String get usageWindowPeriod => '本期';

  @override
  String get usageWindowWeek => '每周';

  @override
  String get usageWindowWeekShort => '周';

  @override
  String get workspaceMain => '主工作区';

  @override
  String get workspaceTabChanges => '改动';

  @override
  String get workspaceTabFiles => '文件';

  @override
  String get workspaceTabHistory => '历史';

  @override
  String get discTitle => '机器人';

  @override
  String get botNewChat => '重置当前会话';

  @override
  String get botNewChatActiveConfirm =>
      '当前还有进行中的回复。现在换新会话会中止本轮并归档当前记录（保留 SOUL 与长期记忆），确定继续吗？';

  @override
  String get discRestartSession => '重启会话';

  @override
  String get discRestartSessionSubtitle => '清空上下文，保留当前聊天记录';

  @override
  String get discRestartSessionActiveConfirm =>
      '当前有进行中或排队中的请求。重启会话会中止这些请求并清空上下文，不会归档当前记录，确定继续吗？';

  @override
  String get discRestartSessionDone => '已重启会话，下条消息将开启新上下文';

  @override
  String get botLarkDm => '飞书单聊';

  @override
  String get botLarkGroup => '飞书群';

  @override
  String get discName => '名称';

  @override
  String get discDescription => '说明';

  @override
  String get discWorkspace => '这台电脑的工作区';

  @override
  String get discSave => '保存';

  @override
  String get discCancel => '取消';

  @override
  String get discRetry => '重试';

  @override
  String get discClose => '关闭';

  @override
  String get discSearch => '搜索消息';

  @override
  String get discDetails => '会话详情';

  @override
  String get discMembers => 'Agent 成员';

  @override
  String get discAgent => 'Agent';

  @override
  String get discBase => '基准分支（可选）';

  @override
  String get discApplyNow => '用这些设置重启 worker';

  @override
  String get discRestart => '重新启动并继续';

  @override
  String get discResume => '继续已领取的请求';

  @override
  String get discKey => '关键消息';

  @override
  String get discMarkKey => '标为关键';

  @override
  String get discUnmarkKey => '取消关键标记';

  @override
  String get discQuote => '引用';

  @override
  String get discAnswer => '回答';

  @override
  String get discSubmitAnswer => '提交';

  @override
  String get discMultiAddNote => '补充说明…';

  @override
  String get discMultiNoteHint => '补充说明或其他回答（可选）…';

  @override
  String get discSend => '发送';

  @override
  String get discMessageHint => '输入消息…';

  @override
  String get discLater => '加载更新的消息';

  @override
  String get discLatest => '跳到最新';

  @override
  String get discReadOnly => '此会话已归档，只能阅读';

  @override
  String get discOffline => '连接已断开，草稿已保留。';

  @override
  String get discRename => '编辑会话';

  @override
  String get discArchive => '归档';

  @override
  String get discRestore => '恢复';

  @override
  String get discStop => '停止执行';

  @override
  String get discConfirm => '仍在同一目录执行';

  @override
  String get discIsolate => '改用独立 worktree';

  @override
  String get discConcurrentWarning => '其他 Agent 可能正在修改此目录的文件，请确认不会冲突后继续。';

  @override
  String get discOpenWorker => '打开 worker 终端';

  @override
  String get discAddFile => '添加文件';

  @override
  String get discAddPhoto => '添加图片';

  @override
  String get discFileLarge => '每个附件不能超过 20 MiB';

  @override
  String get discFileLimit => '每条消息最多 10 个附件';

  @override
  String get discDownloadError => '附件未下载完整';

  @override
  String get discUnknown => '结果尚未确认。请重试同一请求，避免重复操作。';

  @override
  String get discEditDraft => '作为新消息编辑';

  @override
  String get discEditDraftWarning => '上一条消息可能已经发出。请先查看会话，再发送新消息。';

  @override
  String get discNoMessages => '还没有消息';

  @override
  String get discWaiting => '等待你回答';

  @override
  String get discStateQueued => '排队中';

  @override
  String get discStateHeld => '等待确认';

  @override
  String get discStateBlocked => '受阻';

  @override
  String get discStateStarting => '启动中';

  @override
  String get discStateRunning => '执行中';

  @override
  String get discStateWaiting => '等待回答';

  @override
  String get discStateDone => '已完成';

  @override
  String get discStateFailed => '失败';

  @override
  String get discStateInterrupted => '已中断';

  @override
  String get discStateStopped => '已停止';

  @override
  String get discStateCancelled => '已取消';

  @override
  String get discDraftFilesExpired => '请重新选择附件后重试。';

  @override
  String get discReport => '查看汇报文件';

  @override
  String get discNewRequest => '重新填写';

  @override
  String get discNewRequestWarning => '上一次请求可能已经添加成员或创建 worktree。请核实结果后再发起新请求。';

  @override
  String get discCopy => '复制';

  @override
  String get profileTitle => '名字和头像';

  @override
  String profileNote(String computer) {
    return '用于 $computer 上的所有会话。';
  }

  @override
  String profileRowNote(String computer) {
    return '$computer 的个人资料';
  }

  @override
  String get profileName => '名字';

  @override
  String get profileNameInvalid => '名字要 1 到 60 个字';

  @override
  String get profileChoose => '选择图片';

  @override
  String get profileRemove => '移除头像';

  @override
  String get profileSave => '保存';

  @override
  String get profileImageTooLarge => '图片太大，请换一张小一点的。';

  @override
  String get discEditMember => '编辑 Agent';

  @override
  String get discNoAgents => '这台电脑上没有可用的 Agent';

  @override
  String get discModelLabel => '模型';

  @override
  String get discEffortLabel => '思考深度';

  @override
  String get discDefault => '默认';

  @override
  String get discWorkDir => '工作目录';

  @override
  String get discExistingWorkspace => '已有工作区';

  @override
  String get discNewWorktreeMode => '新建 worktree';

  @override
  String get discNoHits => '没有找到相关消息';

  @override
  String get discAnswerHint => '输入回答…';

  @override
  String discAnswerTo(String name) {
    return '回答 $name';
  }

  @override
  String get discWorktreeName => 'worktree 名称';

  @override
  String get discSummary => '摘要';

  @override
  String get discSummarize => '更新摘要';

  @override
  String get discSummaryClear => '清除摘要';

  @override
  String get discSummarizeRequest =>
      '总结这个会话到目前为止的内容，并保存为会话摘要：已经定下的结论、还没解决的问题、谁在做什么。';

  @override
  String get discStateMerged => '已并入上一条请求';

  @override
  String discMessageHintTo(String name) {
    return '给 $name 的请求';
  }

  @override
  String get discTrace => '过程';

  @override
  String discTraceCount(int count) {
    return '过程 ($count)';
  }

  @override
  String get discTraceLoading => '正在读取过程…';

  @override
  String get discTraceEmpty => '本轮暂无工具调用记录';

  @override
  String discSubagents(int count) {
    return '$count 个子代理';
  }

  @override
  String chatContextTokens(int used) {
    final intl.NumberFormat usedNumberFormat = intl.NumberFormat.decimalPattern(
      localeName,
    );
    final String usedString = usedNumberFormat.format(used);

    return '$usedString token';
  }

  @override
  String get voiceButtonTooltip => '语音输入';

  @override
  String get voiceCancelTooltip => '取消录音';

  @override
  String get voiceFinishTooltip => '完成并转写';

  @override
  String get voiceTranscribing => '正在转写…';

  @override
  String get voiceListening => '正在聆听…';

  @override
  String get voiceSlideUpToCancel => '上滑取消';

  @override
  String get voiceReleaseToCancel => '松手取消';

  @override
  String get voiceRetry => '重试';

  @override
  String get voiceDiscard => '丢弃';

  @override
  String get voiceLimitReached => '已达单次时长上限，正在转写';

  @override
  String get voiceInterruptedSaved => '录音已暂停，点重试可继续转写';

  @override
  String get voicePermissionTitle => '需要麦克风权限';

  @override
  String get voicePermissionBody => '在系统设置里允许访问麦克风，才能录制语音草稿。';

  @override
  String get voiceSpeechPermissionBody =>
      '在系统设置里允许麦克风和语音识别权限，或在「语音输入」设置中切换为云端引擎。';

  @override
  String get voiceOpenSettings => '打开设置';

  @override
  String get voiceConfigureCloud => '语音设置';

  @override
  String get voiceErrorMissingKey => '当前语音引擎未配置 API Key';

  @override
  String get voiceErrorInvalidUrl => '语音接口地址无效';

  @override
  String get voiceErrorAuth => '语音 API Key 无效或无权限';

  @override
  String get voiceErrorRateLimit => '语音接口触发限流，请稍后重试';

  @override
  String get voiceErrorNetwork => '转写时网络异常';

  @override
  String get voiceErrorTimeout => '转写超时';

  @override
  String get voiceErrorEmpty => '未识别到有效语音';

  @override
  String get voiceErrorUnavailable => '当前设备不支持系统语音识别';

  @override
  String get voiceErrorFailed => '语音转写失败';

  @override
  String get voiceSettingsTitle => '语音输入';

  @override
  String get voiceEngineSection => '识别引擎';

  @override
  String get voiceEngineNative => '系统本机识别';

  @override
  String get voiceEngineOpenAI => 'OpenAI';

  @override
  String get voiceEngineGroq => 'Groq Whisper';

  @override
  String get voiceEngineSiliconFlow => '硅基流动';

  @override
  String get voiceEngineVolcengine => '火山豆包极速版';

  @override
  String get voiceEngineCustom => '自定义（OpenAI 兼容）';

  @override
  String get voiceSummaryNative => '系统本机识别';

  @override
  String voiceSummaryCloudReady(String engine) {
    return '$engine · 已配置 Key';
  }

  @override
  String voiceSummaryCloudMissing(String engine) {
    return '$engine · 需配置 API Key';
  }

  @override
  String get voiceCloudNote => '直连所选服务商转写，音频用完即删，Key 存于系统钥匙串。';

  @override
  String get voiceCredentialsSection => '接口配置';

  @override
  String get voiceApiKeyLabel => 'API Key';

  @override
  String get voiceApiKeySavedHint => '输入新 Key 可覆盖';

  @override
  String get voiceApiKeyEmptyHint => '粘贴 API Key';

  @override
  String get voiceApiKeySave => '保存 Key';

  @override
  String get voiceApiKeyClear => '清除';

  @override
  String get voiceApiKeySaved => 'API Key 已保存';

  @override
  String get voiceApiKeyCleared => 'API Key 已清除';

  @override
  String get voiceBaseUrlLabel => '接口地址';

  @override
  String get voiceModelLabel => '模型';

  @override
  String get voiceLanguageSection => '识别语言';

  @override
  String get voiceLanguageAuto => '自动';

  @override
  String get voiceLanguageZh => '中文';

  @override
  String get voiceLanguageEn => '英文';

  @override
  String get voiceVocabSection => '编程术语提示词';

  @override
  String get voiceVocabHint => 'Posse, worktree, rebase, Tailscale, QUIC…';

  @override
  String get voiceVocabNote => '逗号分隔，转写时连同项目和分支名一起提示。';

  @override
  String get settingsTerminalDraftDefault => '常驻语音与草稿输入栏';

  @override
  String get settingsTerminalKeyBarDefault => '默认展开快捷按键栏';

  @override
  String get terminalKeyVoice => '草稿 / 语音';

  @override
  String get terminalDraftHint => '输入或口述草稿…';

  @override
  String get terminalDraftPaste => '填入终端（不回车）';

  @override
  String get terminalDraftSend => '发送到终端';

  @override
  String get terminalDraftHide => '收起草稿栏';

  @override
  String get terminalDraftPasteUnsafe => '「仅填入」只支持单行纯文本；多行或含控制字符请改用「发送」';

  @override
  String get voiceApiKeySaveFailed => '保存 API Key 失败';

  @override
  String get voiceApiKeyClearFailed => '清除 API Key 失败';

  @override
  String get voiceHttpsRequired => '请使用 https:// 地址，或在下方显式开启局域网明文 HTTP';

  @override
  String get voiceAllowInsecureHttp => '允许明文 HTTP（仅局域网）';

  @override
  String get voiceAllowInsecureHttpNote => '不经 TLS 加密传输，仅用于可信局域网服务。';

  @override
  String get voiceKeyStateSaved => '已配置 Key';

  @override
  String get voiceKeyStateMissing => '需配置 API Key';

  @override
  String get voiceAdvancedSection => '高级设置';

  @override
  String get voiceCustomUrlRequired => '自定义引擎需要填写接口地址';

  @override
  String get terminalKeyVoiceHasDraft => '草稿 / 语音，有未发送的草稿';

  @override
  String remoteHostsSectionTitle(String host) {
    return '$host 的 SSH 远程机';
  }

  @override
  String get remoteHostsLoading => '正在加载远程主机…';

  @override
  String get remoteHostsSync => '同步';

  @override
  String get remoteHostPaired => '已配对';

  @override
  String remoteRefreshViaHost(String host) {
    return '经 $host 刷新连接信息';
  }

  @override
  String get remotePairTitle => '接入远程主机';

  @override
  String get remotePairRefreshTitle => '刷新远程主机连接';

  @override
  String get remotePairStageAuth => '正在通过主 Mac 进行 SSH 认证…';

  @override
  String get remotePairStageProbe => '正在探测远端 Posse 服务…';

  @override
  String get remotePairStageStart => '正在启动远端 Posse 常驻进程…';

  @override
  String get remotePairStageHandshake => '正在与远端 Posse 握手…';

  @override
  String get remotePairStagePairing => '正在签发手机直连凭据…';

  @override
  String get remotePairStageConnecting => '正在直连远程主机…';

  @override
  String get remotePairStageReattaching => '正在续连主 Mac 配对任务…';

  @override
  String get remotePairPromptSecretTitle => '需要 SSH 认证';

  @override
  String get remotePairPromptSecretHint => '输入密码或密钥口令';

  @override
  String get remotePairPromptConfirmTitle => '确认 SSH 主机指纹';

  @override
  String get remotePairPromptConfirmTrust => '信任并继续';

  @override
  String get remotePairPromptNotifyTitle => '等待安全密钥确认';

  @override
  String get remotePairPromptNotifyHint => '请在主 Mac 上轻触或确认您的安全密钥以继续。';

  @override
  String get remotePairSubmit => '提交';

  @override
  String get remotePairCancel => '取消';

  @override
  String get remotePairRetry => '重试';

  @override
  String get remotePairClose => '关闭';

  @override
  String get remotePairNoOffLanHint =>
      '直连失败。该远程主机尚未就绪 Tailscale 或外网中转，跨网可能无法直连。';

  @override
  String get remotePairErrorConnectionLost => '配对期间与主 Mac 断开连接。';

  @override
  String get remotePairErrorKeyMismatch => '远程主机返回的身份公钥与已保存记录不一致，已中止刷新以保护现有配置。';

  @override
  String get remotePairErrorTargetMissing => '已保存的电脑已被移除，已中止刷新。';

  @override
  String get remotePairReject => '拒绝';

  @override
  String get sessionModel => '模型';

  @override
  String get sessionModelDefault => '默认';

  @override
  String sessionModelDefaultWith(String model) {
    return '默认（$model）';
  }

  @override
  String sessionPickModel(String agent) {
    return '选择 $agent 模型';
  }

  @override
  String get sessionSearchModels => '搜索模型或输入 ID…';

  @override
  String sessionUseCustomModel(String model) {
    return '使用自定义模型「$model」';
  }

  @override
  String get sessionLoadModelsError => '模型列表加载失败';

  @override
  String get sessionEffort => '思考深度';

  @override
  String get sessionFast => '快速';

  @override
  String get sessionEffortNone => '无';

  @override
  String get sessionEffortMinimal => '极简';

  @override
  String get sessionEffortLow => 'Low';

  @override
  String get sessionEffortMedium => 'Med';

  @override
  String get sessionEffortHigh => 'High';

  @override
  String get sessionEffortXHigh => 'XHigh';

  @override
  String get sessionEffortMax => 'Max';

  @override
  String get sessionEffortUltra => 'Ultra';

  @override
  String get homeDrafts => '草稿';

  @override
  String get homeNewDraft => '新草稿';

  @override
  String get keysQuickCommands => '快捷命令面板（仅 agent 会话）';

  @override
  String get quickCommandsOpenLabel => '快捷命令';

  @override
  String get quickCommandsTabCommands => '命令';

  @override
  String get quickCommandsTabSkills => '技能';

  @override
  String get quickCommandsTabSnippets => '片段';

  @override
  String get quickCommandsTabOrderHint => '长按页签左右拖动排序，排第 1 个为默认页';

  @override
  String quickCommandsTabOrderLive(String tab) {
    return '松手保存顺序，默认首页：$tab';
  }

  @override
  String get quickCommandsDismissHint => '关闭提示';

  @override
  String get quickCommandsEmptyCommands => '暂无可用命令';

  @override
  String get quickCommandsEmptySkills => '暂无可用技能';

  @override
  String get quickCommandsSkillBuiltin => '内置';

  @override
  String get quickCommandsSkillWorkspace => '工作区';

  @override
  String get quickCommandsResetOrder => '恢复默认';

  @override
  String get quickCmdExitDesc => '退出当前 agent，回到 shell';

  @override
  String get quickCmdCompactDesc => '压缩对话，腾出上下文';

  @override
  String get quickCmdClearDesc => '清空上下文，开始新会话';

  @override
  String get quickCmdNewDesc => '结束当前对话，开始新对话';

  @override
  String get quickCmdModelDesc => '切换模型';

  @override
  String get quickCmdEffortDesc => '调整推理力度';

  @override
  String get quickCmdPlanDesc => '进入计划模式';

  @override
  String get quickCmdResumeDesc => '继续之前的会话';

  @override
  String get quickCmdDiffDesc => '查看当前改动';

  @override
  String get quickCmdContextDesc => '查看上下文占用';

  @override
  String get quickCmdUsageDesc => '查看用量与额度';

  @override
  String get quickCmdSkillsDesc => '查看可用技能';

  @override
  String get quickCmdReviewDesc => '审查当前改动';

  @override
  String get quickCmdTasksDesc => '查看后台任务';

  @override
  String homeLinkedWaitingBadge(int total, int waiting) {
    return '$total · $waiting待';
  }

  @override
  String homeLinkedExpandTip(int count) {
    return '展开 $count 个关联会话';
  }

  @override
  String homeLinkedCollapseTip(int count) {
    return '收起 $count 个关联会话';
  }

  @override
  String homeLinkedFromProject(String project) {
    return '来自 $project';
  }

  @override
  String get botsNewParallelChat => '新建并行会话';

  @override
  String get botsMainChat => '主聊天';

  @override
  String get botsUntitledChat => '新会话';

  @override
  String get botsSwitchWorkspace => '切换工作项目';

  @override
  String botsDefaultWorkspace(String name) {
    return '默认（$name）';
  }

  @override
  String get botsAutoWorkspace => '自动选择工作项目';

  @override
  String get botsWorkspaceUpdated => '已切换工作项目';

  @override
  String get botsWorkspacePending => '已切换工作项目，当前轮次结束后生效';

  @override
  String get botsOpenTerminal => 'Agent 终端';

  @override
  String get avatarPresetChoose => '内置头像';

  @override
  String get avatarPresetRandom => '随机换一个';

  @override
  String get avatarPresetTitle => '选择内置头像';

  @override
  String get avatarPackDoodles => '涂鸦';

  @override
  String get avatarPackBlocks => '积木';

  @override
  String get avatarPackProfiles => '肖像';

  @override
  String get avatarPackBloom => '水彩';

  @override
  String get avatarPackStamps => '邮票';

  @override
  String get avatarPackPixels => '像素';

  @override
  String discPermAllowSessionRule(String rule) {
    return '本会话允许：$rule';
  }

  @override
  String get discExtCardOpenOriginal => '查看原消息';

  @override
  String discExtCardTemplateRef(String id) {
    return '模板：$id';
  }

  @override
  String discExtCardEntityRef(String id) {
    return '卡片实体：$id';
  }

  @override
  String get discExtCardBadge => '飞书卡片（只读）';

  @override
  String discExtCardDisabledHint(String label) {
    return '$label（需在飞书操作）';
  }

  @override
  String get discExtCardQuoteInspect => '引用排查';

  @override
  String get discExtCardPanelDefault => '展开详情';

  @override
  String discFilterAll(int count) {
    return '全部（$count）';
  }

  @override
  String discFilterAttention(int count) {
    return '待处理（$count）';
  }

  @override
  String discFilterStarred(int count) {
    return '关键（$count）';
  }

  @override
  String get discFilterEmpty => '当前筛选下暂无匹配回合。';

  @override
  String discTurnIndex(int num) {
    return '#$num';
  }

  @override
  String discChatterSynced(int count) {
    return '飞书群同步了 $count 条讨论';
  }

  @override
  String get discChatterExpand => '展开';

  @override
  String get discChatterCollapse => '收起';

  @override
  String discSilentSkipped(int count) {
    return '静默跳过 $count 条飞书消息';
  }

  @override
  String get discTurnSilent => '已静默';

  @override
  String discTurnsShowSilent(int count) {
    return '显示静默（$count）';
  }

  @override
  String get discTurnsHideSilent => '隐藏静默';

  @override
  String get discGateRetryDraft => '查看门禁重写前草稿';

  @override
  String get discGateRetryDraftHide => '收起门禁重写前草稿';

  @override
  String get discLarkSource => '飞书群';

  @override
  String get discLarkSendLocal => '仅本机追问';

  @override
  String get discLarkSendGroup => '同步发飞书群';

  @override
  String get discTabTurns => '回合';

  @override
  String get discTabMemory => '记忆';

  @override
  String get discTabEnv => '环境';

  @override
  String get discTabLark => '飞书';

  @override
  String get discTurnsTitle => '本会话回合';

  @override
  String get discTurnsEmpty => '暂无回合记录';

  @override
  String get discMemoryTitle => '长期记忆';

  @override
  String get discMemorySharedBadge => '跨会话共享';

  @override
  String discMemoryBudget(String used, String limit) {
    return '注入预算 $used / $limit';
  }

  @override
  String get discMemoryQuickPlaceholder => '快速追加一条长期记忆…';

  @override
  String get discMemoryEmpty => '暂无长期记忆';

  @override
  String get discMemorySaveToBot => '记入长期记忆';

  @override
  String get discMemorySavedNotice => '已记入长期记忆';

  @override
  String get discSoulTitle => '原则与规范';

  @override
  String get discSoulEmpty => '尚未填写机器人原则';

  @override
  String get discSummaryShortBadge => '仅本会话';

  @override
  String get discLarkSyncTitle => '群消息同步策略';

  @override
  String get discLarkSyncChatterLabel => '入站旁听普通群消息';

  @override
  String get discLarkSyncChatterHint => '未 @ 机器人的同事讨论自动折叠同步，不触发执行';

  @override
  String get discLarkSyncOutboundHint => '默认仅本机追问不刷屏；需要时可在输入框上方单条开启「同步发飞书群」';

  @override
  String get discQueuePreempt => '插队';

  @override
  String get discInterruptPrev => '中止前序并执行';

  @override
  String discQueueManage(int count) {
    return '$count 排队';
  }

  @override
  String get discTestPassed => '测试通过';

  @override
  String get discTestFailed => '测试失败';

  @override
  String get discPermResolvedAllow => '已允许';

  @override
  String get discPermResolvedAllowSession => '本会话已允许';

  @override
  String get discPermResolvedDeny => '已拒绝';

  @override
  String get discPermSourceDesktop => '桌面端';

  @override
  String get discPermSourceMobile => '手机端';

  @override
  String get discPermSourceFeishu => '飞书';

  @override
  String get terminalToggleKeyBar => '快捷按键栏';

  @override
  String get terminalSwitchToDraft => '切回草稿栏';

  @override
  String get terminalGhostTooltip => '单手快捷菜单（短按展开，按住拖出快捷键环）';

  @override
  String get terminalGhostSessions => '切换会话';

  @override
  String get terminalGhostSessionsEmpty => '暂无其他活跃会话';

  @override
  String get terminalGhostAttach => '发图 / 文件';

  @override
  String get terminalGhostMedia => '看图';

  @override
  String get terminalGhostGit => 'Git 改动';

  @override
  String get terminalRadialCancel => '滑回取消';

  @override
  String get terminalRadialTasks => '后台任务';

  @override
  String get terminalRadialExpand => '展开详情';

  @override
  String get terminalRadialSendNow => '立即插队';

  @override
  String get terminalRadialMode => '切换模式';

  @override
  String get terminalRadialInterrupt => '中断任务';

  @override
  String get terminalRadialSearch => '历史搜索';

  @override
  String get terminalRadialRewind => '回退消息';

  @override
  String get terminalRadialTranscript => '查看记录';

  @override
  String get terminalRadialPlan => '计划模式';

  @override
  String get terminalRadialPrevOption => '上一选项';

  @override
  String get terminalRadialNextOption => '下一选项';

  @override
  String get terminalRadialAnswer => '回答问题';

  @override
  String get terminalRadialSubagent => '子代理';

  @override
  String get terminalRadialPrompt => '提示词';

  @override
  String get terminalRadialClear => '清屏';

  @override
  String get terminalRadialCommands => '命令面板';

  @override
  String get terminalRadialTimeline => '时间线';

  @override
  String get terminalRadialModel => '切模型';

  @override
  String get terminalRadialSessions => '会话列表';

  @override
  String get terminalRadialComplete => '补全';

  @override
  String get terminalRadialLineStart => '行首';

  @override
  String get terminalRadialLineEnd => '行尾';

  @override
  String get terminalRadialEof => '退出/EOF';

  @override
  String get chatContextSheetCurrent => '当前会话上下文';

  @override
  String get chatContextSheetQuota => '套餐额度';

  @override
  String get chatContextSheetHighWarn => '上下文接近上限，建议尽快压缩，避免细节丢失。';

  @override
  String get deskVirtualSection => '手机虚拟屏';

  @override
  String get deskVirtualToggle => '按手机比例创建虚拟屏';

  @override
  String get deskVirtualOffHint => '已关闭（使用物理屏）';

  @override
  String deskVirtualSpec(int width, int height, int fps) {
    return '$width × $height ${fps}Hz';
  }

  @override
  String get deskVirtualDensity => '缩放密度';

  @override
  String get deskVirtualDensityCompact => '紧凑';

  @override
  String get deskVirtualDensityStandard => '标准';

  @override
  String get deskVirtualDensityWide => '宽阔';

  @override
  String get deskVirtualPrimary => '临时设为主屏（Dock 随行）';

  @override
  String get deskVirtualPrimaryHint => '会临时接管 Dock 与菜单栏，关闭后自动还原';

  @override
  String get deskVirtualMoveWindow => '将活跃窗口移入虚拟屏';

  @override
  String get deskVirtualMoved => '已将活跃窗口移入虚拟屏';

  @override
  String get deskShrinkToPip => '缩为小窗';

  @override
  String get terminalGhostDeskPip => '桌面小窗';

  @override
  String get terminalGhostDeskPipActive => '小窗运行中';

  @override
  String get deskPipTitleVirtual => '虚拟屏';

  @override
  String get deskPipTitleDesktop => '桌面小窗';

  @override
  String get deskPipWatchMode => '双击启触控板';

  @override
  String get deskPipControlMode => '触控板';

  @override
  String get deskPipToggleControl => '切换触控板 / 观看';

  @override
  String get deskPipSwitchSource => '切换画面源';

  @override
  String get deskPipDockEdge => '贴边收折';

  @override
  String get deskPipExpandFull => '全屏展开';

  @override
  String get deskPipClose => '关闭小窗';

  @override
  String get deskPipConnecting => '连接桌面中…';

  @override
  String get deskPipUnavailable => '桌面小窗暂不可用';

  @override
  String get deskPipRetry => '重试';

  @override
  String get deskSwitchDisplay => '切换显示器';

  @override
  String get deskVirtualQuickMoveActive => '移入当前';

  @override
  String get deskVirtualQuickPickWindow => '挑窗口';

  @override
  String get deskVirtualQuickSpotlight => '聚焦';

  @override
  String get deskVirtualPickWindowTitle => '移入窗口到虚拟屏';

  @override
  String deskVirtualMovedNamed(String name) {
    return '已将「$name」移入虚拟屏';
  }

  @override
  String discReplyPrefix(String summary) {
    return '回复：$summary';
  }

  @override
  String discReplyTo(String author, String summary) {
    return '回复 $author：$summary';
  }

  @override
  String get composerRemoveAttachment => '移除附件';

  @override
  String composerAttachmentCount(int count) {
    String _temp0 = intl.Intl.pluralLogic(
      count,
      locale: localeName,
      other: '$count 个附件',
    );
    return '$_temp0';
  }

  @override
  String get composerAttachmentPathLabel => '电脑端路径';

  @override
  String get composerAttachmentPendingPath => '发送时自动上传到电脑';

  @override
  String composerInsertRef(int index) {
    return '插入引用 #$index';
  }

  @override
  String get composerInsertPath => '插入路径到正文';

  @override
  String get composerCopyPath => '复制路径';

  @override
  String get composerPathCopied => '已复制路径';

  @override
  String get botPermReadOnly => '只读';

  @override
  String get botPermAsk => '需审批';

  @override
  String get botPermWorkspace => '工作区';

  @override
  String get botPermSkip => '自动';

  @override
  String get keysSnippets => '常用片段';

  @override
  String get snippetsTitle => '常用片段';

  @override
  String get snippetsSearchHint => '搜索常用片段…';

  @override
  String get snippetsNew => '新建片段';

  @override
  String get snippetsEdit => '编辑片段';

  @override
  String get snippetsTitleLabel => '标题（可选）';

  @override
  String get snippetsTitleHint => '例如：审查代码';

  @override
  String get snippetsBodyLabel => '内容';

  @override
  String get snippetsBodyHint => '输入常用提示词…';

  @override
  String get snippetsPin => '置顶';

  @override
  String get snippetsUnpin => '取消置顶';

  @override
  String get snippetsPinToggle => '置顶到顶部';

  @override
  String get snippetsInsert => '填入';

  @override
  String get snippetsManage => '管理片段';

  @override
  String get snippetsExitManage => '退出管理';

  @override
  String get snippetsMoveUp => '上移';

  @override
  String get snippetsMoveDown => '下移';

  @override
  String get snippetsSend => '直接发送';

  @override
  String get snippetsCopy => '复制全文';

  @override
  String get snippetsCopied => '已复制片段';

  @override
  String get snippetsDelete => '删除片段';

  @override
  String get snippetsDeleteConfirmTitle => '删除常用片段？';

  @override
  String snippetsDeleteConfirmBody(String title) {
    return '将同步从电脑和手机删除「$title」。';
  }

  @override
  String get snippetsEmpty => '还没有常用片段，点右上角 + 新建';

  @override
  String get snippetsNoMatch => '没有匹配的片段';

  @override
  String get snippetsUpgradeHint => '升级电脑端 Posse 后可编辑并双向同步片段';

  @override
  String get snippetsOfflineHint => '离线只读模式，连上电脑后可编辑同步';

  @override
  String get snippetsSendShellTitle => '直接发送到普通终端？';

  @override
  String get snippetsSendShellBody => '当前终端没有运行 AI Agent，直接发送会回车执行这段文本。';

  @override
  String get snippetsSendLarkTitle => '直接发送到飞书群？';

  @override
  String get snippetsSendLarkBody => '当前会话已开启同步到飞书群，直接发送会把这段提示词发进群聊。';

  @override
  String get snippetsAgentWaiting => '当前 Agent 正在等待确认，请先处理审批后再发送';

  @override
  String get snippetsDefaultReviewTitle => '审查代码';

  @override
  String get snippetsDefaultReviewText =>
      '审查当前改动，重点指出潜在 Bug、边界条件、并发安全和回归风险，按严重程度列出问题与具体修改建议。';

  @override
  String get snippetsDefaultRestateTitle => '先复述目的';

  @override
  String get snippetsDefaultRestateText =>
      '先不要动手改代码。先用自己的话复述我想要达成什么目的、涉及哪些影响范围，以及你打算怎么实现，确认后再开始。';

  @override
  String get snippetsDefaultSummaryTitle => '总结改动与验证';

  @override
  String get snippetsDefaultSummaryText =>
      '简洁总结这次改了哪些文件、核心原因和已执行的验证结果；如果有未验证项或遗留风险请单独列出。';

  @override
  String get chatQueueTitle => '排队消息';

  @override
  String get chatQueueWaiting => '等待当前回复完成后按序发送';

  @override
  String get chatQueueWaitingApproval => '等待工具审批后按序发送';

  @override
  String get chatQueuePaused => '已暂停，确认后点继续发送';

  @override
  String get chatQueueResume => '继续发送';

  @override
  String get chatQueueSendNow => '立即发送';

  @override
  String get chatQueueRecall => '召回编辑';

  @override
  String get chatQueueRemove => '删除';

  @override
  String get chatQueueCancelExec => '取消执行';

  @override
  String get chatQueuePreempt => '插队执行';

  @override
  String get chatQueueSyncLarkTag => '发飞书群';

  @override
  String chatQueueReplyHint(String who) {
    return '向 $who 发送消息或加入排队…';
  }

  @override
  String get chatQueueRecalledOldDesktop => '旧版电脑不支持召回附件，请先移除召回附件后再发送。';

  @override
  String get chatSoftStop => '停止当前回复';

  @override
  String get chatTodoAllDone => '已完成全部任务';

  @override
  String get chatTodoDismiss => '收起任务清单';

  @override
  String chatTasksRunningSummary(int count) {
    return '$count 个后台任务运行中';
  }

  @override
  String chatTasksRunningBadge(int count) {
    return '$count 运行中';
  }

  @override
  String chatTasksEndedSummary(int count) {
    return '$count 个后台任务已结束';
  }

  @override
  String chatTasksEndedBadge(int count) {
    return '$count 已结束';
  }

  @override
  String chatTasksMoreUntracked(int count) {
    return '另有 $count 个后台任务';
  }

  @override
  String get chatTasksDismiss => '关闭任务条';

  @override
  String get chatTasksOpenTerminal => '打开终端';

  @override
  String get chatTaskStatusRunning => '运行中';

  @override
  String get chatTaskStatusCompleted => '已完成';

  @override
  String get chatTaskStatusFailed => '已失败';

  @override
  String get chatTaskStatusStopped => '已停止';

  @override
  String chatTaskStatusExitCode(int code) {
    return '退出码 $code';
  }

  @override
  String get chatTaskKindShell => 'shell';

  @override
  String get chatTaskKindDaemon => 'daemon';

  @override
  String get chatTaskKindCron => 'cron';

  @override
  String get chatTaskKindSubagent => '子代理';

  @override
  String get chatTaskKindWorker => '任务';

  @override
  String get chatTaskKindMonitor => '监控';

  @override
  String get chatTaskKindUnknown => '任务';

  @override
  String get chatPermAllowDetail => '仅本次工具调用';

  @override
  String get chatPermAllowRound => '本轮允许同类';

  @override
  String get chatPermAllowRoundDetail => '仅当前回复周期生效';

  @override
  String get chatPermAllowSession => '本会话允许同类';

  @override
  String get chatPermDenyDetail => '停止该命令并由助手调整';

  @override
  String chatPermBlockedWarning(String segments) {
    return '含受限命令段：$segments';
  }

  @override
  String get chatPermExpandCommand => '展开完整命令';

  @override
  String get chatPermCollapseCommand => '收起命令';

  @override
  String get chatPermCopyCommand => '复制命令';

  @override
  String get chatPermPeekTerminal => '打开终端';

  @override
  String get chatContextTitle => '上下文';

  @override
  String chatContextUsedPct(int percent) {
    return '已用 $percent%';
  }

  @override
  String chatContextUsedOnly(String used) {
    return '已用 $used';
  }

  @override
  String get chatContextUnavailable => '暂无上下文构成明细';

  @override
  String get chatContextLoading => '加载上下文构成…';

  @override
  String chatContextAutoCompact(String threshold) {
    return '自动压缩阈值 $threshold';
  }

  @override
  String get chatContextFreeSpace => '剩余空间';

  @override
  String get chatContextDeferred => '延迟加载';

  @override
  String get chatContextCatMessages => '对话消息';

  @override
  String get chatContextCatSystemTools => '系统工具';

  @override
  String get chatContextCatSystemPrompt => '系统提示词';

  @override
  String get chatContextCatMcpTools => 'MCP 工具';

  @override
  String get chatContextCatSkills => '技能';

  @override
  String get chatContextCatMcpInstructions => 'MCP 说明';

  @override
  String get chatContextCatMemoryFiles => '记忆文件';

  @override
  String get chatContextCatAutoCompact => '自动压缩预留';

  @override
  String get chatContextCatFreeSpace => '剩余空间';

  @override
  String get chatContextCatMcpDeferred => 'MCP 工具（延迟）';

  @override
  String get chatContextCatSystemDeferred => '系统工具（延迟）';

  @override
  String get chatTaskReportTitle => '任务报告';

  @override
  String chatTaskNotFound(String taskId) {
    return '未找到任务 $taskId';
  }

  @override
  String chatTaskJumpUnavailable(String taskId) {
    return '任务 $taskId 暂无可查看的终端、报告或会话记录';
  }

  @override
  String chatWorkedDuration(String duration) {
    return '用时 $duration';
  }

  @override
  String get discExtCardZoomTable => '放大表格';

  @override
  String get discExtCardShowRaw => '查看原始文本';

  @override
  String get discExtCardHideRaw => '收起原始文本';

  @override
  String get discExtCardReadOnlyFoot => '飞书卡片 · 只读视图';

  @override
  String get discLarkLocalShort => '仅本地';

  @override
  String get chatContextCatCachedInput => '缓存输入';

  @override
  String get chatContextCatCacheWrite => '缓存写入';

  @override
  String get chatContextCatNewInput => '新增输入';

  @override
  String get chatContextCatOutput => '输出';

  @override
  String get chatContextCatReasoning => '推理';

  @override
  String get chatContextCatRules => '规则文件';

  @override
  String get chatContextCatCustomAgents => '自定义子代理';

  @override
  String get chatContextCatSlashCommands => '斜杠命令';

  @override
  String get chatContextCatSummarized => '历史摘要';

  @override
  String get chatContextSecMcpServers => 'MCP 服务';

  @override
  String get filesSvgTooLarge => 'SVG 超过 512 KB，暂不预览，可查看源码或保存';
}
