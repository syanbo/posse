import 'dart:async';
import 'dart:convert';
import 'dart:math';

import 'package:flutter/foundation.dart';
import 'package:flutter/widgets.dart';
import 'package:posse_quic/posse_quic.dart';
import 'package:shared_preferences/shared_preferences.dart';

import 'desk/pip_controller.dart';
import 'discussions/api.dart';
import 'discussions/models.dart';
import 'files/file_cache.dart';
import 'host/remote_pair.dart';
import 'l10n/l10n.dart';
import 'protocol/e2ee.dart';
import 'protocol/link.dart';
import 'protocol/pairing.dart';
import 'protocol/quic_socket.dart';
import 'protocol/race.dart';
import 'protocol/rpc.dart';
import 'protocol/tailscale_service.dart';
import 'push/push.dart';
import 'settings/custom_keys.dart';
import 'settings/phone_model.dart';
import 'snippets/snippets_model.dart';
import 'terminal/frames.dart';
import 'terminal/terminal_draft_store.dart';
import 'workspace/agent_models.dart';
import 'workspace/models.dart';

/// App 切到了后台（hidden、paused；只到 inactive 的控制中心不算）。定时轮询这时不发请求：
/// 安卓和开了「后台保持连接」的 iOS 在后台照常跑定时器，每轮 RPC 都耗电；回到前台由 [PosseAppModel.wake] 和下一轮补上。
bool get appAway {
  final state = WidgetsBinding.instance.lifecycleState;
  return state == AppLifecycleState.hidden || state == AppLifecycleState.paused;
}

/// 原位刷新已保存远程机时，远端返回的身份公钥与原记录不一致，中止替换防止覆盖错机。
class RemoteKeyMismatchException implements Exception {
  const RemoteKeyMismatchException();
}

/// 原位刷新已保存远程机时，目标记录已被用户移除，中止刷新防止静默新建或误写。
class RemoteTargetMissingException implements Exception {
  const RemoteTargetMissingException();
}

/// 把连接、协议层的报错换成看得懂的话；认不出的原样给出，方便排查。
String friendlyError(Object error, AppLocalizations l) {
  if (error is RemoteKeyMismatchException) return l.remotePairErrorKeyMismatch;
  if (error is RemoteTargetMissingException) {
    return l.remotePairErrorTargetMissing;
  }
  if (error is TimeoutException) return l.errorTimeout;
  if (error is FirstConnectFailed) return l.errorFirstConnect;
  if (error is HostTooOld) return l.errorDesktopTooOld;
  if (error is PhoneError) {
    return switch (error.code) {
      PhoneError.notConnected => l.errorNotConnected,
      PhoneError.noNewTerminal => l.errorNoNewTerminal,
      PhoneError.noPhotoAccess => l.chatNoPhotoAccess,
      PhoneError.noCameraAccess => l.chatNoCameraAccess,
      PhoneError.imageEmpty => l.chatImageEmpty,
      PhoneError.imageNotAccepted => l.chatImageNotAccepted,
      PhoneError.imageNotSaved => l.chatImageNotSaved,
      PhoneError.fileEmpty => l.chatFileEmpty,
      PhoneError.fileNotAccepted => l.chatFileNotAccepted,
      PhoneError.fileTooLargeForOldPosse => l.chatFileTooLargeForOldPosse,
      _ => error.code,
    };
  }
  if (error is RpcException) {
    // 新版电脑端已经按手机的语言给说明；旧版只给英文，常见的错误码在这里认
    return switch (error.code) {
      'closed' => l.errorConnectionLost,
      'discussion_file_large' => l.discFileLarge,
      'discussion_download' => l.discDownloadError,
      'discussion_reselect' => l.discDraftFilesExpired,
      'discussion_file_limit' => l.discFileLimit,
      'method_not_found' || 'unknown_method' => l.errorOldDesktop,
      'binary_file' => l.errorBinaryFile,
      'file_too_large' => l.errorFileTooLarge,
      'not_a_file' => l.errorNotAFile,
      'invalid_relative_path' => l.errorOutsideWorkspace,
      'password_required' => l.deskShieldPasswordRequired,
      _ => error.message,
    };
  }
  final text = '$error';
  if (error is StateError && text.contains('closed') ||
      text.contains('socket closed')) {
    return l.errorConnectionLost;
  }
  if (text.contains('SocketException') ||
      text.contains('Connection refused') ||
      text.contains('WebSocketChannelException') ||
      text.contains('no reachable endpoint')) {
    return l.errorCantConnect;
  }
  if (error is TailscaleException) {
    return localizeTailscaleError(error.message, l);
  }
  if (error is FormatException) return l.errorBadPairingCode;
  return text;
}

/// 将内置 Tailscale 原生层返回的常见英文报错映射到当前界面语言；未知明细保留原文便于排查。
String localizeTailscaleError(String raw, AppLocalizations l) {
  final msg = raw.trim();
  final lower = msg.toLowerCase();
  if (lower.contains('invalid tailscale control url')) {
    return l.tailscaleInvalidControlUrl;
  }
  if (lower.contains('state directory')) {
    return l.tailscaleErrorStateDir;
  }
  if (lower.contains('not available on this platform')) {
    return l.tailscaleErrorUnavailable;
  }
  if (lower.contains('not running')) {
    return l.tailscaleErrorNotRunning;
  }
  return msg.isEmpty ? l.tailscaleErrorGeneric : msg;
}

/// 手机自己产生的报错，显示时由 [friendlyError] 按代号取文字。
class PhoneError implements Exception {
  const PhoneError(this.code);

  final String code;

  static const notConnected = 'notConnected';
  static const noNewTerminal = 'noNewTerminal';
  static const noPhotoAccess = 'noPhotoAccess';
  static const noCameraAccess = 'noCameraAccess';
  static const imageEmpty = 'imageEmpty';
  static const imageNotAccepted = 'imageNotAccepted';
  static const imageNotSaved = 'imageNotSaved';
  static const fileEmpty = 'fileEmpty';
  static const fileNotAccepted = 'fileNotAccepted';
  static const fileTooLargeForOldPosse = 'fileTooLargeForOldPosse';

  @override
  String toString() => 'PhoneError($code)';
}

/// 第一次配对一直连不上：可能电脑没开，也可能没给网络权限，见 [PosseAppModel._start]。
class FirstConnectFailed implements Exception {
  const FirstConnectFailed();
}

/// 手机与宿主机主控连接的对外状态（区分先建后断恢复期与真正断线重连期）。
enum PosseLinkStatus { connected, resuming, reconnecting, disconnected, failed }

/// 保存配对过的电脑。内容是 [SavedComputers] 的 JSON；旧版只存一个配对码，读的时候兼容。
abstract class PairingStore {
  Future<String?> read();
  Future<void> write(String? data);
}

class MemoryPairingStore implements PairingStore {
  String? code;
  @override
  Future<String?> read() async => code;
  @override
  Future<void> write(String? value) async => code = value;
}

class PrefsPairingStore implements PairingStore {
  static const _key = 'posse.computers';
  static const _legacyKey = 'posse.pairCode';

  @override
  Future<String?> read() async {
    final prefs = await SharedPreferences.getInstance();
    return prefs.getString(_key) ?? prefs.getString(_legacyKey);
  }

  @override
  Future<void> write(String? data) async {
    final prefs = await SharedPreferences.getInstance();
    if (data == null) {
      final ok = await prefs.remove(_key);
      if (!ok) throw StateError('failed to clear saved computers');
      await prefs.remove(_legacyKey);
    } else {
      final ok = await prefs.setString(_key, data);
      if (!ok) throw StateError('failed to persist saved computers');
      await prefs.remove(_legacyKey);
    }
  }
}

/// 看桌面设置的版本。1 起看桌面不再是实验，默认打开、用触控板。
const deskVersion = 1;

/// 看桌面浮动控件坐标格式版本：1 起返回、连接状态、工具条共用全屏（含安全区）归一化坐标，
/// 旧版写进来的默认 `[1, 0]` 迁移时视为未拖动（回落到顶部状态按钮下方）。
const deskFloatingVersion = 1;

/// 看桌面能手选的帧率上限，和 Mac 认的一样；不在里面的是自动。
const deskFpsChoices = [120, 60, 30, 15];
const deskResolutionChoices = [720, 1080, 1440];

/// 手机上的偏好。存在 SharedPreferences 的 posse.settings 里，和配对分开。
class AppSettings {
  AppSettings({
    this.theme = 'dark',
    this.language = '',
    this.openMode = 'terminal',
    this.terminalFontSize = 12.5,
    this.showReasoning = true,
    this.expandTools = false,
    this.deskLayout = false,
    this.deskZoom = 1,
    this.deskWatch = true,
    this.deskLandscape = false,
    this.deskToolbarPortrait,
    this.deskToolbarLandscape,
    this.deskBackPortrait,
    this.deskBackLandscape,
    this.deskStatusPortrait,
    this.deskStatusLandscape,
    this.deskGesturesSeen = false,
    this.deskTrackpad = true,
    this.deskNaturalScroll = true,
    this.historyByFolder = false,
    this.projectMetaHidden = false,
    this.workspaceMetaHidden = false,
    this.homeByStatus = false,
    this.skippedUpdateBuild = 0,
    this.phoneId = '',
    this.pushEnabled = true,
    this.badgeEnabled = true,
    this.pushWaiting = true,
    this.pushDone = true,
    this.pushAsked = false,
    this.backgroundKeep = false,
    this.tailscaleEnabled = false,
    this.tailscaleHostname = '',
    this.tailscaleControlUrl = '',
    this.tailscaleDisableBind = false,
    this.voiceEngine = 'native',
    this.voiceBaseUrl = '',
    this.voiceModel = '',
    this.voiceLanguage = '',
    this.voiceVocab = '',
    this.voiceAllowInsecureHttp = false,
    this.terminalDraftOpenByDefault = true,
    this.terminalKeyBarOpenByDefault = false,
    Map<String, int>? deskDisplays,
    Map<String, int>? deskFps,
    Map<String, int>? deskResolution,
    Map<String, String>? deskVirtualDensity,
    Map<String, bool>? deskVirtualPrimary,
    Map<String, AgentLaunchPref>? agentLaunchPrefs,
    List<BarKey>? barKeys,
    Map<String, List<String>>? quickCommandOrder,
    List<String>? quickPanelTabOrder,
    this.quickPanelTabHintDismissed = false,
  }) : barKeys = barKeys ?? defaultBarKeys(),
       quickCommandOrder = quickCommandOrder ?? {},
       quickPanelTabOrder = normalizeQuickPanelTabOrder(quickPanelTabOrder),
       deskDisplays = deskDisplays ?? {},
       deskFps = deskFps ?? {},
       deskResolution = deskResolution ?? {},
       deskVirtualDensity = deskVirtualDensity ?? {},
       deskVirtualPrimary = deskVirtualPrimary ?? {},
       agentLaunchPrefs = agentLaunchPrefs ?? {};

  /// dark、light 或 system。默认深色。
  String theme;

  /// 界面语言：空串跟随系统，zh 或 en。
  String language;

  /// 点会话先看什么：chat 对话，terminal 终端。没有原生存档的会话总是开终端。
  String openMode;
  double terminalFontSize;
  bool showReasoning;
  bool expandTools;

  /// 终端按电脑的布局看：不改终端尺寸，把电脑的格子缩进屏幕宽度。默认按手机屏幕重排。
  bool deskLayout;

  /// 电脑布局在「刚好缩进屏幕宽度」之上的倍数，吸在 0.5–2 的固定档。1 是一整行落在屏幕里。
  double deskZoom;

  /// 电脑菜单里显示「看桌面」，默认开。只在有桌面插件的 iOS、安卓上露出开关。
  bool deskWatch;

  /// 看桌面时锁横屏。离开页面恢复原来的方向，下次进来按这个锁。
  bool deskLandscape;

  /// 看桌面浮动按钮在横竖屏各自可移动范围内的位置（0 到 1，null 用默认位置），不含键盘临时避让。
  Offset? deskToolbarPortrait;
  Offset? deskToolbarLandscape;
  Offset? deskBackPortrait;
  Offset? deskBackLandscape;
  Offset? deskStatusPortrait;
  Offset? deskStatusLandscape;

  /// 看桌面的手势提示已经关过。只出现一次。
  bool deskGesturesSeen;

  /// 看桌面把屏幕当触控板：单指滑动移指针，点按落在指针上。默认开，关了是直接点哪按哪。
  bool deskTrackpad;

  /// 看桌面双指滚动方向：true 为自然滚动（内容跟随手指），false 为反向滚动（传统滚轮方向）。
  bool deskNaturalScroll;

  /// 历史页的会话按文件夹分组，而不是按时间。
  bool historyByFolder;

  /// 首页的项目行不显示分支和路径，只留名字。和桌面设置里的同名开关一样。
  bool projectMetaHidden;

  /// 首页项目下面的工作区行不显示分支，只留名字。
  bool workspaceMetaHidden;

  /// 首页是「运行中」：所有项目的 agent 会话平铺成一列，而不是按项目分。
  bool homeByStatus;

  /// 首页更新提示点了 × 的构建号：这个构建不再提示，更新的构建照常提示。
  int skippedUpdateBuild;

  /// 每台电脑上次在看桌面里选的屏，键是电脑的公钥，值是屏的 ID（CGDirectDisplayID，同一台显示器重启后不变）。
  /// 下次看时订阅带上，那块屏不在了电脑看主屏。
  Map<String, int> deskDisplays;

  /// 每台电脑在看桌面里手选的帧率上限（60、30、15），键同 [deskDisplays]；没有就是自动（Mac 按码率选）。
  /// 下次看时订阅带上。
  Map<String, int> deskFps;

  /// 按电脑公钥保存的清晰度，缺省为自动，与帧率独立。
  Map<String, int> deskResolution;

  /// 每台电脑手机虚拟屏的逻辑密度偏好（compact / standard / wide），默认 standard。
  Map<String, String> deskVirtualDensity;

  /// 每台电脑手机虚拟屏是否临时设为主屏（Dock 随行），默认关。
  Map<String, bool> deskVirtualPrimary;

  /// 按 agent 保存上次启动选中的模型、思考深度与快速模式偏好。
  Map<String, AgentLaunchPref> agentLaunchPrefs;

  /// 这台手机的安装 ID，第一次启动时生成。电脑靠它把同一台手机扫过的几个码认成一台。
  String phoneId;

  /// 横幅、声音与图标角标独立；类型选择只筛通知，不改变角标计数。
  bool pushEnabled;
  bool badgeEnabled;
  bool pushWaiting;
  bool pushDone;

  /// 已经弹过系统的通知权限框：用户拒绝后不再每次连上都问，设置页引导去系统设置。
  bool pushAsked;

  /// iOS 切到后台后一直保持连接（播放静音音频不让系统挂起），费电，默认关。关着时也有约 30 秒的宽限。
  bool backgroundKeep;

  /// 内置 Tailscale 节点设置：默认关闭、按需懒启动；一次性 AuthKey 绝不落盘。
  bool tailscaleEnabled;
  String tailscaleHostname;
  String tailscaleControlUrl;
  bool tailscaleDisableBind;

  /// 语音输入转可编辑草稿设置（API Key 存在钥匙串 / Keystore，不写进 SharedPreferences）。
  String voiceEngine;
  String voiceBaseUrl;
  String voiceModel;
  String voiceLanguage;
  String voiceVocab;

  /// 允许自定义或自建局域网语音接口走明文 HTTP（默认关，仅允许 HTTPS）。
  bool voiceAllowInsecureHttp;

  /// 终端页默认展开底部草稿输入栏（Staged Input），方便主力终端用户直接打中文和语音。
  bool terminalDraftOpenByDefault;

  /// 常驻草稿输入栏开启时，默认展开其下方的快捷按键栏（仍可通过草稿框左侧 ⌘ 随时收起/展开）。
  bool terminalKeyBarOpenByDefault;

  /// 终端快捷键栏上的键和顺序（键盘开关除外，它固定在最左边），内置的和自己加的混排。
  List<BarKey> barKeys;

  /// 终端快捷命令面板的自定义排序：键为 `<agent>:command` 或 `<agent>:skill`，值为条目的调用名顺序。
  Map<String, List<String>> quickCommandOrder;

  /// 终端 `/` 面板三个页签的顺序（snippets / commands / skills），首位即每次打开的默认页。
  List<String> quickPanelTabOrder;

  /// `/` 面板页签拖拽排序轻提示是否已被用户关闭或拖动一次后自动收起。
  bool quickPanelTabHintDismissed;

  List<CustomKey> get customKeys => [for (final key in barKeys) ?key.custom];

  Map<String, Object?> toJson() => {
    'theme': theme,
    'language': language,
    'openMode': openMode,
    'terminalFontSize': terminalFontSize,
    'showReasoning': showReasoning,
    'expandTools': expandTools,
    'deskLayout': deskLayout,
    'deskZoom': deskZoom,
    'deskWatch': deskWatch,
    'deskLandscape': deskLandscape,
    'deskFloatingVersion': deskFloatingVersion,
    if (deskToolbarPortrait case final pos?)
      'deskToolbarPortrait': [pos.dx, pos.dy],
    if (deskToolbarLandscape case final pos?)
      'deskToolbarLandscape': [pos.dx, pos.dy],
    if (deskBackPortrait case final pos?) 'deskBackPortrait': [pos.dx, pos.dy],
    if (deskBackLandscape case final pos?)
      'deskBackLandscape': [pos.dx, pos.dy],
    if (deskStatusPortrait case final pos?)
      'deskStatusPortrait': [pos.dx, pos.dy],
    if (deskStatusLandscape case final pos?)
      'deskStatusLandscape': [pos.dx, pos.dy],
    'deskGesturesSeen': deskGesturesSeen,
    'deskTrackpad': deskTrackpad,
    'deskNaturalScroll': deskNaturalScroll,
    'deskVersion': deskVersion,
    'historyByFolder': historyByFolder,
    'projectMetaHidden': projectMetaHidden,
    'workspaceMetaHidden': workspaceMetaHidden,
    'homeByStatus': homeByStatus,
    'skippedUpdateBuild': skippedUpdateBuild,
    'deskDisplays': deskDisplays,
    'deskFps': deskFps,
    'deskResolution': deskResolution,
    if (deskVirtualDensity.isNotEmpty) 'deskVirtualDensity': deskVirtualDensity,
    if (deskVirtualPrimary.isNotEmpty) 'deskVirtualPrimary': deskVirtualPrimary,
    if (agentLaunchPrefs.isNotEmpty)
      'agentLaunchPrefs': {
        for (final MapEntry(:key, :value) in agentLaunchPrefs.entries)
          if (!value.isEmpty) key: value.toJson(),
      },
    'phoneId': phoneId,
    'pushEnabled': pushEnabled,
    'badgeEnabled': badgeEnabled,
    'pushWaiting': pushWaiting,
    'pushDone': pushDone,
    'pushAsked': pushAsked,
    'backgroundKeep': backgroundKeep,
    'tailscaleEnabled': tailscaleEnabled,
    'tailscaleHostname': tailscaleHostname,
    'tailscaleControlUrl': tailscaleControlUrl,
    'tailscaleDisableBind': tailscaleDisableBind,
    'voiceEngine': voiceEngine,
    'voiceBaseUrl': voiceBaseUrl,
    'voiceModel': voiceModel,
    'voiceLanguage': voiceLanguage,
    'voiceVocab': voiceVocab,
    'voiceAllowInsecureHttp': voiceAllowInsecureHttp,
    'terminalDraftPinned': terminalDraftOpenByDefault,
    'terminalKeyBarPinned': terminalKeyBarOpenByDefault,
    'barKeys': [for (final k in barKeys) k.toJson()],
    'barKeysVersion': barKeysVersion,
    if (quickCommandOrder.isNotEmpty) 'quickCommandOrder': quickCommandOrder,
    if (!listEquals(quickPanelTabOrder, defaultQuickPanelTabOrder))
      'quickPanelTabOrder': quickPanelTabOrder,
    if (quickPanelTabHintDismissed) 'quickPanelTabHintDismissed': true,
  };

  static AppSettings decode(String? data) {
    final out = AppSettings();
    if (data == null || data.isEmpty) return out;
    try {
      final map = jsonDecode(data);
      if (map is! Map) return out;
      final theme = map['theme'];
      if (theme is String && {'dark', 'light', 'system'}.contains(theme)) {
        out.theme = theme;
      }
      final language = map['language'];
      if (language is String && {'', 'zh', 'en'}.contains(language)) {
        out.language = language;
      }
      final open = map['openMode'];
      if (open is String && {'chat', 'terminal'}.contains(open)) {
        out.openMode = open;
      }
      final size = map['terminalFontSize'];
      if (size is num) out.terminalFontSize = size.toDouble().clamp(10, 18);
      if (map['showReasoning'] is bool) {
        out.showReasoning = map['showReasoning'] as bool;
      }
      if (map['expandTools'] is bool) {
        out.expandTools = map['expandTools'] as bool;
      }
      if (map['deskLayout'] is bool) {
        out.deskLayout = map['deskLayout'] as bool;
      }
      final zoom = map['deskZoom'];
      if (zoom is num) out.deskZoom = zoom.toDouble().clamp(0.5, 2);
      // 看桌面还是实验时存下的开关是旧默认值（关、直接点按），不算用户选的：换成新的默认一次
      final deskChosen = map['deskVersion'] == deskVersion;
      if (deskChosen && map['deskWatch'] is bool) {
        out.deskWatch = map['deskWatch'] as bool;
      }
      if (map['deskLandscape'] is bool) {
        out.deskLandscape = map['deskLandscape'] as bool;
      }
      final floatingV1 = map['deskFloatingVersion'] == deskFloatingVersion;
      Offset? floatingPosition(Object? value, {bool legacyToolbar = false}) {
        if (value case [num x, num y] when x.isFinite && y.isFinite) {
          final parsed = Offset(
            x.toDouble().clamp(0, 1),
            y.toDouble().clamp(0, 1),
          );
          // 旧版每次保存都会写入工具条默认值 [1, 0]，升级后回落到新默认位置，避免盖住右上角状态按钮。
          if (legacyToolbar && !floatingV1 && parsed == const Offset(1, 0)) {
            return null;
          }
          return parsed;
        }
        return null;
      }

      out.deskToolbarPortrait = floatingPosition(
        map['deskToolbarPortrait'],
        legacyToolbar: true,
      );
      out.deskToolbarLandscape = floatingPosition(
        map['deskToolbarLandscape'],
        legacyToolbar: true,
      );
      out.deskBackPortrait = floatingPosition(map['deskBackPortrait']);
      out.deskBackLandscape = floatingPosition(map['deskBackLandscape']);
      out.deskStatusPortrait = floatingPosition(map['deskStatusPortrait']);
      out.deskStatusLandscape = floatingPosition(map['deskStatusLandscape']);
      if (map['deskGesturesSeen'] is bool) {
        out.deskGesturesSeen = map['deskGesturesSeen'] as bool;
      }
      if (deskChosen && map['deskTrackpad'] is bool) {
        out.deskTrackpad = map['deskTrackpad'] as bool;
      } else if (map['deskTrackpad'] == false) {
        // 从直接点按换成了触控板，下次进看桌面再提示一次手势
        out.deskGesturesSeen = false;
      }
      if (map['deskNaturalScroll'] is bool) {
        out.deskNaturalScroll = map['deskNaturalScroll'] as bool;
      }
      if (map['historyByFolder'] is bool) {
        out.historyByFolder = map['historyByFolder'] as bool;
      }
      if (map['projectMetaHidden'] is bool) {
        out.projectMetaHidden = map['projectMetaHidden'] as bool;
      }
      if (map['workspaceMetaHidden'] is bool) {
        out.workspaceMetaHidden = map['workspaceMetaHidden'] as bool;
      }
      if (map['homeByStatus'] is bool) {
        out.homeByStatus = map['homeByStatus'] as bool;
      }
      if (map['skippedUpdateBuild'] is int) {
        out.skippedUpdateBuild = map['skippedUpdateBuild'] as int;
      }
      final displays = map['deskDisplays'];
      if (displays is Map) {
        out.deskDisplays = {
          for (final MapEntry(:key, :value) in displays.entries)
            if (key is String && value is int) key: value,
        };
      }
      final fps = map['deskFps'];
      if (fps is Map) {
        out.deskFps = {
          for (final MapEntry(:key, :value) in fps.entries)
            if (key is String && value is int && deskFpsChoices.contains(value))
              key: value,
        };
      }
      final resolution = map['deskResolution'];
      if (resolution is Map) {
        out.deskResolution = {
          for (final MapEntry(:key, :value) in resolution.entries)
            if (key is String &&
                value is int &&
                deskResolutionChoices.contains(value))
              key: value,
        };
      }
      final vDensity = map['deskVirtualDensity'];
      if (vDensity is Map) {
        out.deskVirtualDensity = {
          for (final MapEntry(:key, :value) in vDensity.entries)
            if (key is String &&
                value is String &&
                const {'compact', 'standard', 'wide'}.contains(value))
              key: value,
        };
      }
      final vPrimary = map['deskVirtualPrimary'];
      if (vPrimary is Map) {
        out.deskVirtualPrimary = {
          for (final MapEntry(:key, :value) in vPrimary.entries)
            if (key is String && value is bool) key: value,
        };
      }
      final launchPrefs = map['agentLaunchPrefs'];
      if (launchPrefs is Map) {
        final parsed = <String, AgentLaunchPref>{};
        for (final MapEntry(:key, :value) in launchPrefs.entries) {
          if (key is! String || value is! Map) continue;
          final rawKey = key.trim().toLowerCase();
          // 跳过旧版独立的 cursor 偏好，避免旧变体 ID 污染合并后的 grok 配置。
          if (rawKey == 'cursor' ||
              rawKey == 'cursor-agent' ||
              rawKey == 'cursoragent') {
            continue;
          }
          final k = normalizeAgentName(key);
          final pref = AgentLaunchPref.fromJson(
            Map<String, Object?>.from(value),
          );
          if (k.isNotEmpty && !pref.isEmpty) parsed[k] = pref;
        }
        out.agentLaunchPrefs = parsed;
      }
      final phoneId = map['phoneId'];
      if (phoneId is String) out.phoneId = phoneId;
      if (map['pushWaiting'] is bool) {
        out.pushWaiting = map['pushWaiting'] as bool;
      }
      if (map['pushDone'] is bool) out.pushDone = map['pushDone'] as bool;
      // 旧版两类都关等于退出推送，升级不能替用户重新打开。
      final wasEnabled = out.pushWaiting || out.pushDone;
      out.pushEnabled = map['pushEnabled'] is bool
          ? map['pushEnabled'] as bool
          : wasEnabled;
      out.badgeEnabled = map['badgeEnabled'] is bool
          ? map['badgeEnabled'] as bool
          : wasEnabled;
      if (map['pushAsked'] is bool) out.pushAsked = map['pushAsked'] as bool;
      if (map['backgroundKeep'] is bool) {
        out.backgroundKeep = map['backgroundKeep'] as bool;
      }
      if (map['tailscaleEnabled'] is bool) {
        out.tailscaleEnabled = map['tailscaleEnabled'] as bool;
      }
      if (map['tailscaleHostname'] is String) {
        out.tailscaleHostname = map['tailscaleHostname'] as String;
      }
      if (map['tailscaleControlUrl'] is String) {
        out.tailscaleControlUrl = map['tailscaleControlUrl'] as String;
      }
      if (map['tailscaleDisableBind'] is bool) {
        out.tailscaleDisableBind = map['tailscaleDisableBind'] as bool;
      }
      final voiceEngine = map['voiceEngine'];
      if (voiceEngine is String &&
          {
            'native',
            'openai',
            'groq',
            'siliconflow',
            'volcengine',
            'custom',
          }.contains(voiceEngine)) {
        out.voiceEngine = voiceEngine;
      }
      if (map['voiceBaseUrl'] is String) {
        out.voiceBaseUrl = map['voiceBaseUrl'] as String;
      }
      if (map['voiceModel'] is String) {
        out.voiceModel = map['voiceModel'] as String;
      }
      final voiceLang = map['voiceLanguage'];
      if (voiceLang is String && {'', 'zh', 'en'}.contains(voiceLang)) {
        out.voiceLanguage = voiceLang;
      }
      if (map['voiceVocab'] is String) {
        out.voiceVocab = map['voiceVocab'] as String;
      }
      if (map['voiceAllowInsecureHttp'] is bool) {
        out.voiceAllowInsecureHttp = map['voiceAllowInsecureHttp'] as bool;
      }
      if (map['terminalDraftPinned'] is bool) {
        out.terminalDraftOpenByDefault = map['terminalDraftPinned'] as bool;
      }
      if (map['terminalKeyBarPinned'] is bool) {
        out.terminalKeyBarOpenByDefault = map['terminalKeyBarPinned'] as bool;
      }
      final bar = map['barKeys'];
      final custom = map['customKeys'];
      if (bar is List) {
        final version = map['barKeysVersion'] is num
            ? (map['barKeysVersion'] as num).toInt()
            : 0;
        // 版本 2 之前存的立即发送是读旧设置时补在最后的：丢掉让它回到 Enter 后面；
        // 版本 3 之前存的快捷命令键可能由旧 Exit 原地迁来停在靠后位置：丢掉让它回到最前默认位
        out.barKeys = normalizeBarKeys([
          for (final k in bar)
            if (BarKey.fromJson(k) case final key?)
              if ((version >= 2 || key.builtin != sendNowLabel) &&
                  (version >= 3 || key.builtin != quickCommandsKey))
                key,
        ]);
      } else if (custom is List) {
        out.barKeys = defaultBarKeys([
          for (final k in custom) ?CustomKey.fromJson(k),
        ]);
      }
      final cmdOrder = _parseSessionOrder(map['quickCommandOrder']);
      if (cmdOrder != null) {
        out.quickCommandOrder = cmdOrder;
      }
      if (map['quickPanelTabOrder'] case final List rawTabs) {
        out.quickPanelTabOrder = normalizeQuickPanelTabOrder(rawTabs);
      }
      if (map['quickPanelTabHintDismissed'] case final bool dismissed) {
        out.quickPanelTabHintDismissed = dismissed;
      }
    } catch (_) {}
    return out;
  }
}

/// `/` 面板三个页签的默认顺序：片段首位，其次命令与技能。
const defaultQuickPanelTabOrder = <String>['snippets', 'commands', 'skills'];

/// 规范化 `/` 面板页签顺序：去除未知项与重复项，缺失项按默认顺序补齐。
List<String> normalizeQuickPanelTabOrder(Iterable<Object?>? raw) {
  final out = <String>[];
  if (raw != null) {
    for (final entry in raw) {
      if (entry is String &&
          defaultQuickPanelTabOrder.contains(entry) &&
          !out.contains(entry)) {
        out.add(entry);
      }
    }
  }
  for (final id in defaultQuickPanelTabOrder) {
    if (!out.contains(id)) out.add(id);
  }
  return out;
}

abstract class SettingsStore {
  Future<String?> read();
  Future<void> write(String data);
}

class MemorySettingsStore implements SettingsStore {
  String? data;
  @override
  Future<String?> read() async => data;
  @override
  Future<void> write(String value) async => data = value;
}

class PrefsSettingsStore implements SettingsStore {
  static const _key = 'posse.settings';

  @override
  Future<String?> read() async =>
      (await SharedPreferences.getInstance()).getString(_key);

  @override
  Future<void> write(String data) async =>
      (await SharedPreferences.getInstance()).setString(_key, data);
}

/// 一台配对过的电脑。按主机公钥认：同一台电脑重新配对会替换掉旧的配对码。
/// 已连接电脑经 status.get 报上来的实时平台、形态与能力。旧电脑未报能力时 capabilities 为 null。
class HostStatusInfo {
  const HostStatusInfo({
    this.platform = '',
    this.arch = '',
    this.edition = '',
    this.managed = false,
    this.version = '',
    this.commit = '',
    this.capabilities,
    this.serverCapabilities,
  });

  final String platform;
  final String arch;
  final String edition;
  final bool managed;
  final String version;
  final String commit;
  final Set<String>? capabilities;
  final Set<String>? serverCapabilities;

  bool get deskSupported {
    final caps = capabilities;
    if (caps != null) return caps.contains('desk');
    return platform != 'linux' && edition != 'headless';
  }

  bool get remoteSupported =>
      (capabilities?.contains('remote') ?? false) ||
      (serverCapabilities?.contains('posse.remote.v1') ?? false);

  bool get modelsSupported =>
      (capabilities?.contains('models') ?? false) ||
      (serverCapabilities?.contains('posse.models.v1') ?? false);

  bool get pinSupported => capabilities?.contains('pin') ?? false;

  bool get renameSupported => capabilities?.contains('rename') ?? false;

  bool get restartSupported => capabilities?.contains('restart') ?? false;

  bool get chatSupported =>
      serverCapabilities?.contains('posse.chat.v1') ?? false;

  bool get snippetsSupported =>
      serverCapabilities?.contains('posse.snippets.v1') ?? false;

  bool get historyPageSupported =>
      serverCapabilities?.contains('posse.history.page.v1') ?? false;

  bool get chatQueueSupported =>
      (capabilities?.contains('chatQueue') ?? false) ||
      (serverCapabilities?.contains(chatQueueCapability) ?? false);

  bool get chatExtrasSupported =>
      (capabilities?.contains('chatExtras') ?? false) ||
      (serverCapabilities?.contains(chatExtrasCapability) ?? false);

  bool get isServer => platform == 'linux' || edition == 'headless';
}

/// 宿主机电池电量与外接电源状态：经 status.get / worktree.ps / posse.host.info 下发，无电池主机为空。
class HostBatteryInfo {
  const HostBatteryInfo({
    required this.percent,
    required this.plugged,
    this.charging = false,
  });

  final int percent;
  final bool plugged;
  final bool charging;

  bool get low => !plugged && percent <= 20;

  static HostBatteryInfo? tryParse(Object? raw) {
    if (raw is! Map) return null;
    final pct = raw['percent'];
    if (pct is! num) return null;
    return HostBatteryInfo(
      percent: pct.round().clamp(0, 100),
      plugged: raw['plugged'] == true,
      charging: raw['charging'] == true,
    );
  }

  @override
  bool operator ==(Object other) =>
      other is HostBatteryInfo &&
      other.percent == percent &&
      other.plugged == plugged &&
      other.charging == charging;

  @override
  int get hashCode => Object.hash(percent, plugged, charging);
}

class SavedComputer {
  SavedComputer({
    required this.id,
    required this.code,
    this.name = '',
    this.customName = '',
    this.platform = '',
    this.edition = '',
    this.managed = false,
    this.version = '',
    this.deskAvailable,
    this.historyPageAvailable,
    this.sourceHostKey = '',
    this.sourceRemoteId = '',
    List<String>? projectOrder,
    Map<String, List<String>>? sessionOrder,
    List<String>? collapsed,
    List<String>? collapsedWorkspaces,
    List<String>? quic,
  }) : projectOrder = projectOrder ?? [],
       sessionOrder = _copySessionOrder(sessionOrder),
       collapsed = collapsed ?? [],
       collapsedWorkspaces = collapsedWorkspaces ?? [],
       quic = quic ?? [];

  final String id;
  String code;

  /// 电脑报上来的名字（status.get 的 machineName），没有时用地址。
  String name;

  /// 用户在手机上起的名字，优先于电脑报上来的。只存在手机上，不改电脑的主机名。
  String customName;

  /// 最近一次从 status.get 同步到的平台（darwin / linux）、构建形态（full / headless）、是否托管及版本。
  String platform;
  String edition;
  bool managed;
  String version;

  /// 最近一次从 status.get 确认的是否支持看桌面；null 表示旧版电脑未宣告。
  bool? deskAvailable;

  /// 最近一次从 status.get 确认的是否支持历史列表游标分页（posse.history.page.v1）。
  bool? historyPageAvailable;

  /// 通过某台主 Mac 一键接入时记录的来源主机公钥与远端机 ID，供长按原位刷新连接信息。
  String sourceHostKey;
  String sourceRemoteId;

  bool get isServer => platform == 'linux' || edition == 'headless';

  String get publicKeyB64 {
    try {
      return PairingOffer.parse(code).publicKeyB64;
    } catch (_) {
      return id.split('@').first;
    }
  }

  /// 首页项目的顺序（项目名），在手机上拖动排好的。没列到的项目排在后面。
  List<String> projectOrder;

  /// 首页工作区内的会话顺序（工作区 ID -> 终端 ID 列表），在手机上拖动排好的，支持 Agent 与普通终端混排。
  Map<String, List<String>> sessionOrder;

  /// 首页收起的项目（项目名）。
  List<String> collapsed;

  /// 首页收起的工作区（工作区 ID），项目有多个工作区时才用得上。
  List<String> collapsedWorkspaces;

  /// 电脑上次给的 QUIC 地址（[PosseLink.quicUrls]，经中转的带着这台手机的令牌）。冷启动直接拨，
  /// 在外面不用先经隧道连上 WebSocket。
  List<String> quic;

  String get label {
    if (customName.isNotEmpty) return customName;
    if (name.isNotEmpty) return name;
    try {
      final ep = PairingOffer.parse(code).endpoint;
      if (isRelayPlaceholderEndpoint(ep)) return '';
      return Uri.parse(ep).host;
    } catch (_) {
      return '';
    }
  }

  Map<String, Object?> toJson() => {
    'id': id,
    'code': code,
    'name': name,
    'customName': customName,
    if (platform.isNotEmpty) 'platform': platform,
    if (edition.isNotEmpty) 'edition': edition,
    if (managed) 'managed': managed,
    if (version.isNotEmpty) 'version': version,
    if (deskAvailable != null) 'deskAvailable': deskAvailable,
    if (historyPageAvailable != null)
      'historyPageAvailable': historyPageAvailable,
    if (sourceHostKey.isNotEmpty) 'sourceHostKey': sourceHostKey,
    if (sourceRemoteId.isNotEmpty) 'sourceRemoteId': sourceRemoteId,
    'projectOrder': projectOrder,
    if (sessionOrder.isNotEmpty) 'sessionOrder': sessionOrder,
    'collapsed': collapsed,
    'collapsedWorkspaces': collapsedWorkspaces,
    'quic': quic,
  };

  static SavedComputer? fromJson(Object? raw) {
    if (raw is! Map) return null;
    final id = raw['id'], code = raw['code'];
    if (id is! String || code is! String) return null;
    final order = raw['projectOrder'];
    final sessionOrder = raw['sessionOrder'];
    final collapsed = raw['collapsed'];
    final collapsedWorkspaces = raw['collapsedWorkspaces'];
    return SavedComputer(
      id: _migrateId(id, code),
      code: code,
      name: raw['name'] as String? ?? '',
      customName: raw['customName'] as String? ?? '',
      platform: raw['platform'] as String? ?? '',
      edition: raw['edition'] as String? ?? '',
      managed: raw['managed'] == true,
      version: raw['version'] as String? ?? '',
      deskAvailable: raw['deskAvailable'] is bool
          ? raw['deskAvailable'] as bool
          : null,
      historyPageAvailable: raw['historyPageAvailable'] is bool
          ? raw['historyPageAvailable'] as bool
          : null,
      sourceHostKey: raw['sourceHostKey'] as String? ?? '',
      sourceRemoteId: raw['sourceRemoteId'] as String? ?? '',
      projectOrder: order is List ? order.whereType<String>().toList() : null,
      sessionOrder: _parseSessionOrder(sessionOrder),
      collapsed: collapsed is List
          ? collapsed.whereType<String>().toList()
          : null,
      collapsedWorkspaces: collapsedWorkspaces is List
          ? collapsedWorkspaces.whereType<String>().toList()
          : null,
      quic: raw['quic'] is List
          ? (raw['quic'] as List).whereType<String>().toList()
          : null,
    );
  }
}

Map<String, List<String>> _copySessionOrder(Map<String, List<String>>? src) {
  if (src == null || src.isEmpty) return {};
  final out = <String, List<String>>{};
  for (final entry in src.entries) {
    if (entry.key.isEmpty || entry.value.isEmpty) continue;
    out[entry.key] = List.of(entry.value);
  }
  return out;
}

/// 合并两条电脑记录的会话排序：保留各自独有的工作区排序，同工作区冲突时以 [preferred] 为准。
Map<String, List<String>> _mergeSessionOrder(
  Map<String, List<String>> preferred,
  Map<String, List<String>> fallback,
) {
  final out = _copySessionOrder(fallback);
  for (final entry in preferred.entries) {
    if (entry.key.isEmpty || entry.value.isEmpty) continue;
    out[entry.key] = List.of(entry.value);
  }
  return out;
}

Map<String, List<String>>? _parseSessionOrder(Object? raw) {
  if (raw is! Map) return null;
  final out = <String, List<String>>{};
  for (final entry in raw.entries) {
    final key = entry.key;
    final value = entry.value;
    if (key is! String || key.isEmpty || value is! List) continue;
    final ids = value.whereType<String>().where((s) => s.isNotEmpty).toList();
    if (ids.isNotEmpty) out[key] = ids;
  }
  return out;
}

/// 手机上一台"电脑"的 ID：电脑的公钥加配对码里的主地址。同一台电脑扫远程（隧道）和局域网的码
/// 是两项，各走各的地址，可以来回切；只按公钥认的话，后扫的会把先扫的挤掉。
String computerId(PairingOffer offer) =>
    '${offer.publicKeyB64}@${offer.endpoint.trim()}';

/// 旧版只按公钥存 ID，读出来时按它的配对码补上地址。
String _migrateId(String id, String code) {
  if (id.contains('@')) return id;
  try {
    return computerId(PairingOffer.parse(code));
  } catch (_) {
    return id;
  }
}

/// 存储里的全部内容：电脑列表和当前连的是哪台。
class SavedComputers {
  SavedComputers({List<SavedComputer>? computers, this.active})
    : computers = computers ?? [];

  final List<SavedComputer> computers;
  String? active;

  SavedComputer? get current {
    for (final c in computers) {
      if (c.id == active) return c;
    }
    return null;
  }

  String encode() => jsonEncode({
    'active': active,
    'computers': [for (final c in computers) c.toJson()],
  });

  static SavedComputers decode(String? data) {
    final text = data?.trim() ?? '';
    if (text.isEmpty) return SavedComputers();
    if (!text.startsWith('{')) {
      // 旧版存的是单个配对码
      try {
        final offer = PairingOffer.parse(text);
        return SavedComputers(
          computers: [SavedComputer(id: computerId(offer), code: text)],
          active: computerId(offer),
        );
      } catch (_) {
        return SavedComputers();
      }
    }
    try {
      final map = jsonDecode(text);
      if (map is! Map) return SavedComputers();
      final list = map['computers'];
      final computers = [
        if (list is List)
          for (final item in list) ?SavedComputer.fromJson(item),
      ];
      var active = map['active'] as String?;
      if (active != null && !active.contains('@')) {
        active = computers
            .where((c) => c.id.startsWith('$active@'))
            .firstOrNull
            ?.id;
      }
      return SavedComputers(computers: computers, active: active);
    } catch (_) {
      return SavedComputers();
    }
  }
}

class PosseAppModel extends ChangeNotifier {
  PosseAppModel({
    PairingStore? store,
    SettingsStore? settingsStore,
    SnippetsStore? snippetsStore,
    SessionDraftStore? sessionDrafts,
    SocketConnector? connect,
    QuicPuncher? punch,
    PushPlatform? push,
    TailscaleBackend? tailscaleBackend,
    this.networkSignatures,
  }) : store = store ?? PrefsPairingStore(),
       // 只有 iOS 有推送；换了连接器（测试）时不碰原生通道
       push =
           push ??
           (connect == null && defaultTargetPlatform == TargetPlatform.iOS
               ? ChannelPush()
               : null),
       settingsStore = settingsStore ?? PrefsSettingsStore(),
       snippetsStore =
           snippetsStore ??
           (store is MemoryPairingStore || settingsStore is MemorySettingsStore
               ? MemorySnippetsStore()
               : PrefsSnippetsStore()),
       sessionDrafts =
           sessionDrafts ??
           SessionDraftStore(
             persistence:
                 (store is MemoryPairingStore ||
                     settingsStore is MemorySettingsStore)
                 ? MemoryDraftPersistence()
                 : PrefsDraftPersistence(),
           ),
       connect = connect ?? connectAny,
       // 换了连接器（测试）时默认不打洞：打洞要真的 UDP
       punch = punch ?? (connect == null ? punchQuic : null),
       tailscale = TailscaleController(
         backend:
             tailscaleBackend ??
             (connect == null && tailscaleSupported
                 ? const NativeTailscaleBackend()
                 : null),
       ) {
    tailscale.addListener(_onTailscaleChanged);
    tailscale.onBecameRunning = _onTailscaleBecameRunning;
  }

  final PairingStore store;
  final SettingsStore settingsStore;
  final SnippetsStore snippetsStore;

  /// 终端底栏与对话页共享的未发送草稿仓库（按电脑和终端 ID 隔离，支持防抖落盘）。
  final SessionDraftStore sessionDrafts;
  var settings = AppSettings();

  /// 常用提示词片段（按当前宿主机公钥分桶缓存，并与电脑端 Daemon 实时对齐）。
  List<PromptSnippet> snippets = const [];
  var snippetsRev = 0;
  var snippetsLoaded = false;
  var snippetsFromDefault = false;
  var _snippetsHostKey = '';
  var _snippetsSeq = 0;

  bool get snippetsSupported => hostStatus?.snippetsSupported ?? false;
  bool get canEditSnippets => rpc != null && snippetsSupported;
  final SocketConnector connect;
  final QuicPuncher? punch;
  final TailscaleController tailscale;

  DeskPipController? _deskPip;

  /// 终端内 2D 画中画桌面悬浮窗控制器（跨终端会话复用，连接断开或退出时自动清理）。
  DeskPipController get deskPip => _deskPip ??= DeskPipController(this);

  /// 主动断开或切换电脑关闭旧 [PosseLink] 前的预清理钩子（用于先发 `desk.unsubscribe`，不留 Mac 60s 宽限）。
  final List<Future<void> Function(PhoneRpc rpc)> _beforeRpcClose = [];

  void addBeforeRpcClose(Future<void> Function(PhoneRpc rpc) hook) {
    if (!_beforeRpcClose.contains(hook)) _beforeRpcClose.add(hook);
  }

  void removeBeforeRpcClose(Future<void> Function(PhoneRpc rpc) hook) {
    _beforeRpcClose.remove(hook);
  }

  Future<void> _closeLinkWithHooks(PosseLink target, PhoneRpc? oldRpc) async {
    if (oldRpc != null && _beforeRpcClose.isNotEmpty) {
      final hooks = List<Future<void> Function(PhoneRpc rpc)>.of(
        _beforeRpcClose,
      );
      try {
        await Future.wait([
          for (final hook in hooks) hook(oldRpc).catchError((Object _) {}),
        ]).timeout(const Duration(milliseconds: 600));
      } on Object {
        // 预清理超时不阻塞断链或切电脑
      }
    }
    await target.close().catchError((Object _) {});
  }
  final Stream<String>? networkSignatures;

  /// 文件树与文本文件的轻量内存缓存（按电脑隔离，带容量上限与内存警告清理）。
  final FileCache fileCache = FileCache();

  /// 高频延迟读数通知（QUIC 每秒读取平滑 RTT），与全量 model 通知解耦，避免每秒重建整棵根路由树。
  final ValueNotifier<int> latencyNotifier = ValueNotifier<int>(0);

  final Set<Object> _visibleHomes = {};
  bool _homeVisibilityTracked = false;
  int _bgPollTicks = 0;

  bool get _homeVisible => !_homeVisibilityTracked || _visibleHomes.isNotEmpty;

  @visibleForTesting
  bool get homeVisible => _homeVisible;

  /// 由首页路由按实例令牌同步可见性：支持配对页 ↔ 首页重挂载与多实例交错过渡，
  /// 用户在子页对话时放宽首页列表后台轮询间隔（3s → 15s），返回首页后立即刷新。
  void setHomeVisible(Object owner, bool visible) {
    if (_disposed) return;
    final wasVisible = _homeVisible;
    _homeVisibilityTracked = true;
    final changed = visible
        ? _visibleHomes.add(owner)
        : _visibleHomes.remove(owner);
    if (!changed && wasVisible == _homeVisible) return;
    final nowVisible = _homeVisible;
    if (nowVisible == wasVisible) return;
    _bgPollTicks = 0;
    if (nowVisible && !appAway && rpc != null) {
      unawaited(refreshWorktrees(poll: true));
      unawaited(refreshBotChats());
    }
  }

  PosseLink? _connectingLink;
  bool _tsReadyDuringConnect = false;

  void _onTailscaleChanged() {
    if (!_disposed) notifyListeners();
  }

  /// 内置 Tailscale 刚变为 Running 时：
  /// 1) 若正在冷启动/连接且尚未连上、且目标电脑存在可派生的 tsquic:// 候选，取消挂起的普通拨号立即重跑；
  /// 2) 若已停在失败态（无活跃连接），立即重连当前电脑。
  void _onTailscaleBecameRunning() {
    if (_disposed || disconnected) return;
    if (connecting) {
      final pending = _connectingLink;
      if (pending != null && pending.rpc == null) {
        final hasTsCandidates = deriveTsQuicUrls([
          ...pending.quicUrls,
          ...pending.offer.dialUrls,
        ]).isNotEmpty;
        if (hasTsCandidates) {
          _tsReadyDuringConnect = true;
          pending.cancelPendingOpen();
        }
      }
      return;
    }
    if (link != null && link!.rpc != null) return;
    final active = saved.current ?? saved.computers.firstOrNull;
    if (active != null) {
      unawaited(connectCode(active.code));
    }
  }

  /// 当前连接走 `tsquic://` 时的对端路径（Direct / PeerRelay / DERP）。
  TailscalePeerRoute? get tailscalePeerRoute => link?.peerRoute;

  /// 推送的原生一侧，没有推送的平台为空，见 [registerPush]。
  final PushPlatform? push;

  /// 设置页显示的推送状态。
  late PushStatus pushStatus = push == null
      ? PushStatus.unsupported
      : PushStatus.unknown;

  /// 点了通知、要打开的会话，由首页（main.dart）接走后打开。
  void Function(SessionTab tab)? onOpenSession;

  /// 第一次配对时连不上，每隔 [firstConnectRetry] 重试，App 在前台累计 [firstConnectWindow] 为止，见 [_start]。
  Duration firstConnectWindow = const Duration(seconds: 30);

  /// 通过主 Mac 首次接入含局域网私网地址的远程机时的有限重试窗口（兼容 iOS 首次本地网络权限弹窗）。
  Duration remoteLanConnectWindow = const Duration(seconds: 15);
  Duration firstConnectRetry = const Duration(seconds: 1);

  /// 系统权限弹窗开着时 App 不在前台（inactive）。测试里替换。
  bool Function() inForeground = () =>
      WidgetsBinding.instance.lifecycleState != AppLifecycleState.inactive &&
      WidgetsBinding.instance.lifecycleState != AppLifecycleState.paused;

  PairingOffer? offer;
  PosseLink? link;
  List<WorktreeRow> worktrees = const [];

  /// 电脑上装了、又没在设置里关掉的 agent，按电脑给的顺序；新建会话面板只列这些。
  List<String> agents = const [];

  /// 项目图标的图片，键是文件名：桌面每次导入都换一个名字，取过的不会过期。正在取的值是 null。
  final Map<String, Uint8List?> _projectIcons = {};

  /// 取失败、等着再取的图标：首页每 3 秒重建一次，等的时候不每次重建都去要；
  /// 到时候自己再取，不指望首页正好被别的原因重建。
  final Map<String, Timer> _iconRetry = {};
  static const _iconRetryAfter = Duration(seconds: 30);
  var _disposed = false;

  /// 项目图标的图片；还没取过就向电脑要，取到后刷新界面。
  Uint8List? projectIcon(String name) {
    if (_projectIcons.containsKey(name)) return _projectIcons[name];
    if (_iconRetry.containsKey(name)) return null;
    final current = rpc;
    if (current == null) return null;
    _projectIcons[name] = null;
    current
        .call('posse.projectIcon', {'name': name})
        .then((res) {
          final data = res['data'];
          if (data is! String) throw const FormatException('no data');
          if (_disposed) return;
          _projectIcons[name] = base64Decode(data);
          notifyListeners();
        })
        .catchError((Object _) {
          if (_disposed) return;
          _projectIcons.remove(name);
          _iconRetry[name]?.cancel();
          _iconRetry[name] = Timer(_iconRetryAfter, () => _retryIcon(name));
        });
    return null;
  }

  /// 首页上还用着这张图标才再取。断线或在后台时不取：重连、回到前台都会通知，首页重建时再取。
  void _retryIcon(String name) {
    _iconRetry.remove(name);
    if (_disposed || appAway || rpc == null) return;
    if (!worktrees.any((r) => r.iconImage == name)) return;
    projectIcon(name);
  }

  /// 有运行中终端的工作区的标签，首页照桌面侧栏把会话直接列在工作区下面。
  Map<String, List<SessionTab>> tabs = const {};

  /// 首页「运行中」里会话的顺序（终端 ID），null 表示下次按状态重排。只在内存里，见 [updateRunOrder]。
  List<String>? runOrder;

  /// 首页派发树被用户手动折叠的父会话终端 ID（仅内存态，切电脑或断开时清空）。
  final Set<String> _collapsedSessionTrees = {};

  /// 首页机器人子树展开态（对齐桌面端 botTreeOpenPtr：默认收起，点开或新建会话后展开，切电脑/断开时清空）。
  final Map<String, bool> _botTreeOpen = {};

  bool isBotTreeOpen(String botId) => _botTreeOpen[botId] ?? false;

  void toggleBotTree(String botId) {
    if (botId.isEmpty) return;
    _botTreeOpen[botId] = !(_botTreeOpen[botId] ?? false);
    notifyListeners();
  }

  void setBotTreeOpen(String botId, bool open) {
    if (botId.isEmpty || (_botTreeOpen[botId] ?? false) == open) return;
    _botTreeOpen[botId] = open;
    notifyListeners();
  }

  /// 首页「机器人」卡片数据（优先 bot.chat.list，旧桌面端降级 discussion.list）。
  bool botChatsLoaded = false;
  bool botChatsMode = true;
  List<DiscJson> botChatItems = const [];
  List<DiscJson> botOrphanLark = const [];
  List<DiscJson> legacyDiscussions = const [];
  Map<String, int> botChatReads = const {};
  String botSelf = '';
  bool _botListUnsupported = false;
  int _botSeq = 0;
  int _botLoadSeq = 0;
  bool _botRefreshing = false;
  bool _botRefreshPending = false;
  DateTime? lastBotChatsRefreshedAt;
  DateTime? lastWorktreesRefreshedAt;

  /// 是否在首页「项目」顶部显示「机器人」卡片。
  bool get hasHomeBots =>
      botChatsLoaded ||
      botChatItems.isNotEmpty ||
      botOrphanLark.isNotEmpty ||
      legacyDiscussions.isNotEmpty;

  /// 断过线、重连后还没拉到新的会话列表：[tabs] 里的状态是断线前的，「运行中」先不按它排。
  bool tabsStale = false;
  var connecting = false;

  /// 用户在电脑列表里点了断开：停在首页、不自动重连，点重新连接或选一台电脑才再连。只在这次运行里有效。
  var disconnected = false;

  /// 最近一次连接或刷新的报错（原样的异常），显示时经 [friendlyError] 按界面语言写。
  Object? error;
  HostStatusInfo? hostStatus;
  HostBatteryInfo? hostBattery;

  /// 由主机详情页等实时接口同步宿主机电量，数值变化时通知顶栏刷新。
  void syncHostBattery(HostBatteryInfo? next) {
    if (hostBattery == next) return;
    hostBattery = next;
    notifyListeners();
  }

  List<RemoteHostSummary> remoteHosts = const [];
  var remoteHostsLoading = false;
  Object? remoteHostsError;
  var _remoteHostsSeq = 0;
  var _storeSeq = 0;
  Timer? _poll;
  var _connectGen = 0;
  var saved = SavedComputers();

  PhoneRpc? get rpc => link?.rpc;

  /// 回前台先建后断收敛期（保留旧 rpc 不置空，UI 保持原状态行不闪黄色重连条）。
  bool get resuming => (link?.resuming ?? false) && rpc != null;

  /// 明确的五态连接状态，供顶栏与会话状态行区分恢复期与真实重连期。
  PosseLinkStatus get linkStatus {
    if (disconnected && !connecting) return PosseLinkStatus.disconnected;
    if (!connecting && !disconnected && link == null) {
      return PosseLinkStatus.failed;
    }
    if (rpc != null) {
      return resuming ? PosseLinkStatus.resuming : PosseLinkStatus.connected;
    }
    return PosseLinkStatus.reconnecting;
  }

  /// 当前已连接主机的公钥，未连接时为 null。
  String? get currentPublicKey => offer?.publicKeyB64;

  /// 当前连接的主机是否支持暴露 SSH 远程机清单与托管配对作业。
  bool get currentRemoteSupported =>
      rpc != null && (hostStatus?.remoteSupported ?? false);

  /// 查找主 Mac 的某台 SSH 远程机是否已在手机配对，返回对应的已保存电脑。
  SavedComputer? pairedComputerForRemoteHost(RemoteHostSummary host) {
    final curKey = currentPublicKey;
    if (host.remotePublicKey.isNotEmpty) {
      if (host.remotePublicKey == curKey) return null;
      for (final c in saved.computers) {
        if (c.publicKeyB64 == host.remotePublicKey) return c;
      }
      return null;
    }
    if (curKey != null && curKey.isNotEmpty) {
      for (final c in saved.computers) {
        if (c.sourceHostKey == curKey &&
            c.sourceRemoteId == host.id &&
            c.publicKeyB64 != curKey) {
          return c;
        }
      }
    }
    return null;
  }

  /// 查找与已保存远程机关联的当前主 Mac SSH 主机条目，供长按原位「经主 Mac 刷新连接信息」。
  RemoteHostSummary? linkedRemoteHostFor(SavedComputer computer) {
    if (!currentRemoteSupported) return null;
    final curKey = currentPublicKey;
    if (curKey == null || curKey.isEmpty) return null;
    final targetKey = computer.publicKeyB64;
    if (targetKey == curKey) return null;
    if (computer.sourceHostKey == curKey &&
        computer.sourceRemoteId.isNotEmpty) {
      for (final h in remoteHosts) {
        if (h.id == computer.sourceRemoteId &&
            h.remotePublicKey != curKey &&
            (h.remotePublicKey.isEmpty ||
                targetKey.isEmpty ||
                h.remotePublicKey == targetKey)) {
          return h;
        }
      }
    }
    if (targetKey.isNotEmpty) {
      for (final h in remoteHosts) {
        if (h.remotePublicKey == targetKey) return h;
      }
    }
    return null;
  }

  void _clearBotChats() {
    _botLoadSeq++;
    botChatsLoaded = false;
    botChatsMode = true;
    botChatItems = const [];
    botOrphanLark = const [];
    legacyDiscussions = const [];
    botChatReads = const {};
    botSelf = '';
    _botListUnsupported = false;
    _botSeq = 0;
    _botRefreshing = false;
    _botRefreshPending = false;
    lastBotChatsRefreshedAt = null;
    _botTreeOpen.clear();
  }

  /// 同步推进某条机器人/讨论会话的内存已读游标（单调递增，避免退出会话与在途轮询竞态导致未读红点消不掉）。
  void markBotChatRead(String key, int seq, {String? computerId}) {
    if (_disposed || key.isEmpty || seq <= 0) return;
    if (computerId != null && computerId != activeId) return;
    final cur = botChatReads[key] ?? 0;
    if (seq <= cur) return;
    botChatReads = {...botChatReads, key: seq};
    notifyListeners();
  }

  /// 拉取当前电脑的机器人会话清单（供首页置顶「机器人」卡片展示）；
  /// 优先走新版 `bot.chat.list`，旧桌面端不支持时降级到 `discussion.list`。
  Future<void> refreshBotChats() async {
    final targetRpc = rpc;
    final computerId = activeId;
    final gen = _connectGen;
    if (_disposed || targetRpc == null) return;
    if (_botRefreshing) {
      _botRefreshPending = true;
      return;
    }
    _botRefreshing = true;
    _botRefreshPending = false;
    final seq = ++_botLoadSeq;
    try {
      Future<int> readProgress(String key) async {
        if (key.isEmpty || computerId == null) return 0;
        try {
          final saved = await DiscussionStorage(computerId, key).read();
          return discInt(saved, 'read');
        } catch (_) {
          return 0;
        }
      }

      if (!_botListUnsupported) {
        try {
          final res = await targetRpc.call('bot.chat.list', const {});
          if (_disposed ||
              seq != _botLoadSeq ||
              gen != _connectGen ||
              !identical(rpc, targetRpc)) {
            return;
          }
          if (res.containsKey('items')) {
            final bots = discList(res['items']);
            final orphans = discList(res['unassignedLark']);
            final readsNext = <String, int>{};
            Future<void> collect(DiscJson d) async {
              final key = discText(d, 'key');
              if (key.isEmpty || readsNext.containsKey(key)) return;
              readsNext[key] = max(
                await readProgress(key),
                botChatReads[key] ?? 0,
              );
            }

            for (final it in bots) {
              await collect(discMap(it['directChat']));
              for (final ch in discList(it['chats'])) {
                await collect(ch);
              }
              for (final g in discList(it['larkGroups'])) {
                await collect(discMap(g['discussion']));
              }
            }
            for (final o in orphans) {
              await collect(o);
            }
            if (_disposed ||
                seq != _botLoadSeq ||
                gen != _connectGen ||
                !identical(rpc, targetRpc)) {
              return;
            }
            // 读取磁盘期间房间内可能再次推进了内存游标，落盘前再做一次单调合并
            for (final entry in botChatReads.entries) {
              final cur = readsNext[entry.key] ?? 0;
              if (entry.value > cur) readsNext[entry.key] = entry.value;
            }
            botChatsLoaded = true;
            botChatsMode = true;
            botChatItems = bots;
            botOrphanLark = orphans;
            legacyDiscussions = const [];
            botChatReads = readsNext;
            botSelf = discText(res, 'self');
            _botSeq = discInt(res, 'seq');
            lastBotChatsRefreshedAt = DateTime.now();
            notifyListeners();
            return;
          }
          return;
        } on RpcException catch (e) {
          if (!e.missingMethod) return;
          _botListUnsupported = true;
        }
      }

      final res = await targetRpc.call('discussion.list', {'since': _botSeq});
      if (_disposed ||
          seq != _botLoadSeq ||
          gen != _connectGen ||
          !identical(rpc, targetRpc)) {
        return;
      }
      if (!res.containsKey('items') && !botChatsLoaded) return;
      final next = res.containsKey('items')
          ? discList(res['items'])
          : legacyDiscussions;
      final readsNext = <String, int>{};
      for (final item in next) {
        final key = discText(item, 'key');
        if (key.isEmpty) continue;
        readsNext[key] = max(await readProgress(key), botChatReads[key] ?? 0);
      }
      if (_disposed ||
          seq != _botLoadSeq ||
          gen != _connectGen ||
          !identical(rpc, targetRpc)) {
        return;
      }
      for (final entry in botChatReads.entries) {
        final cur = readsNext[entry.key] ?? 0;
        if (entry.value > cur) readsNext[entry.key] = entry.value;
      }
      botChatsLoaded = true;
      botChatsMode = false;
      botChatItems = const [];
      botOrphanLark = const [];
      legacyDiscussions = next;
      botChatReads = readsNext;
      botSelf = discText(res, 'self');
      _botSeq = discInt(res, 'seq');
      notifyListeners();
    } catch (_) {
      // 首页机器人卡片刷新失败静默忽略，不覆盖工作区主报错。
    } finally {
      if (seq == _botLoadSeq) {
        _botRefreshing = false;
        if (_botRefreshPending && !_disposed && identical(rpc, targetRpc)) {
          _botRefreshPending = false;
          unawaited(refreshBotChats());
        }
      }
    }
  }

  /// 从当前支持 `posse.remote.v1` 的主 Mac 拉取只读 SSH 远程机清单（按请求代次防乱序覆盖）。
  Future<void> refreshRemoteHosts() async {
    final targetLink = link;
    final targetRpc = targetLink?.rpc;
    final gen = _connectGen;
    if (targetLink == null || targetRpc == null || !currentRemoteSupported) {
      return;
    }
    final seq = ++_remoteHostsSeq;
    remoteHostsLoading = true;
    remoteHostsError = null;
    notifyListeners();
    try {
      final res = await targetRpc.call(
        'posse.remote.list',
        const {},
        timeout: const Duration(seconds: 6),
      );
      if (seq != _remoteHostsSeq ||
          gen != _connectGen ||
          !identical(link, targetLink) ||
          !identical(targetLink.rpc, targetRpc)) {
        return;
      }
      final raw = res['hosts'];
      final next = <RemoteHostSummary>[];
      if (raw is List) {
        for (final item in raw) {
          final parsed = RemoteHostSummary.fromJson(item);
          if (parsed != null && parsed.remotePublicKey != currentPublicKey) {
            next.add(parsed);
          }
        }
      }
      remoteHosts = next;
      remoteHostsError = null;
    } catch (caught) {
      if (seq != _remoteHostsSeq ||
          gen != _connectGen ||
          !identical(link, targetLink) ||
          !identical(targetLink.rpc, targetRpc)) {
        return;
      }
      remoteHostsError = caught;
    } finally {
      if (seq == _remoteHostsSeq &&
          gen == _connectGen &&
          identical(link, targetLink)) {
        remoteHostsLoading = false;
        notifyListeners();
      }
    }
  }

  /// 当前连接或选中的电脑是否支持看桌面；旧版电脑未宣告能力时默认支持，不破坏向后兼容。
  bool get currentDeskSupported {
    final live = hostStatus;
    if (live != null) return live.deskSupported;
    final c = current;
    if (c == null) return true;
    if (c.deskAvailable != null) return c.deskAvailable!;
    return !c.isServer;
  }

  /// 连接停在失败上：没在连，也没有连接在后台重连（[PosseLink] 只在连上过之后断线时一直重连，
  /// 一开始就没连上时没有它），等用户点重试。
  bool get failed => !connecting && !disconnected && link == null;

  /// 和电脑之间的往返延迟，没连上或还没测到时为空。
  Duration? get latency => link?.rpc == null ? null : link?.meter?.latency;

  /// 最近一次测延迟超时，期间也没收到电脑对任何请求的回复（推送不算）。
  bool get unresponsive =>
      link?.rpc != null && (link?.meter?.unresponsive ?? false);

  /// 现在连着的地址，没连上时为空。
  String? get connectedUrl => link?.rpc == null ? null : link?.url;

  /// 配对过的电脑，同一时间只连其中一台。
  List<SavedComputer> get computers => saved.computers;

  SavedComputer? get current => saved.current;

  /// 列表里显示的名字：同一台电脑存了几个地址（远程、局域网）时，没改过名的后面带上地址区分。
  String labelOf(SavedComputer? c, AppLocalizations l) {
    if (c == null) return '';
    final base = c.label.isNotEmpty ? c.label : l.homeAddressRelay;
    if (c.customName.isNotEmpty) return base;
    final key = c.id.split('@').first;
    final twins = saved.computers.where((o) => o.id.split('@').first == key);
    if (twins.length < 2) return base;
    try {
      final ep = PairingOffer.parse(c.code).endpoint;
      if (isRelayPlaceholderEndpoint(ep)) {
        return l.homeComputerWithHost(base, l.homeAddressRelay);
      }
      final uri = Uri.parse(ep);
      return l.homeComputerWithHost(base, uri.host);
    } catch (_) {
      return base;
    }
  }

  /// 正在连（或连着）的那一项的 ID，见 [computerId]。
  String? get activeId {
    final o = offer;
    return o == null ? null : computerId(o);
  }

  /// 当前草稿分桶的主机 ID，与 [removeComputer] 清理键对齐。
  String get draftHostKey => activeId ?? saved.active ?? '';

  /// 改一项设置：先改内存里的再存盘，界面马上跟着变。
  void updateSettings(void Function(AppSettings s) change) {
    change(settings);
    unawaited(settingsStore.write(jsonEncode(settings.toJson())));
    notifyListeners();
  }

  /// 界面语言变了（设置里换了，或跟随的系统语言变了）：再报一次给连着的电脑，之后的报错和说明按新语言给。
  void localeChanged() {
    unawaited(push?.setLanguage(posseLocale()).catchError((Object _) {}));
    final o = offer;
    if (o == null) return;
    final activeLink = link;
    unawaited(
      activeLink?.rpc
          ?.declareCapabilities(
            phone: _phoneInfo(o),
            disableDeflate: activeLink.deflateDisabled,
            foreground: _foreground,
          )
          .catchError((Object _) {}),
    );
  }

  /// 本地的设置和电脑列表读完了，闪屏等它再退。
  bool restored = false;

  Future<void> restore() async {
    settings = AppSettings.decode(await settingsStore.read());
    if (settings.phoneId.isEmpty) {
      settings.phoneId = hexOf(randomBytes(16));
      unawaited(settingsStore.write(jsonEncode(settings.toJson())));
    }
    _phoneName ??= await phoneModel();
    saved = SavedComputers.decode(await store.read());
    await sessionDrafts.load();
    restored = true;
    notifyListeners();
    push?.onOpened = () => unawaited(_openFromPush());
    await registerPush();
    // 仅在用户已开启内置 Tailscale 且恢复期间尚未在界面操作过节点时后台懒启动，
    // 不阻塞局域网/中转冷启动，也不取代用户在设置页刚提交的带 AuthKey 启动。
    if (settings.tailscaleEnabled &&
        tailscale.supported &&
        !tailscale.hasStartedOrQueued) {
      unawaited(
        tailscale
            .start(
              hostname: settings.tailscaleHostname,
              controlUrl: settings.tailscaleControlUrl,
              disableBindInterface: settings.tailscaleDisableBind,
            )
            .catchError((Object _) => false),
      );
    }
    final active = saved.current ?? saved.computers.firstOrNull;
    // 冷启动是点通知起来的：连上默认那台之后再处理，要的是另一台就切过去；默认那台连不上也照样处理
    try {
      if (active != null) await connectCode(active.code);
    } finally {
      await _openFromPush();
    }
  }

  /// 连一台电脑：新配对码或已保存的电脑都走这里。连上之后才断开原来那台，连不上时原来的连接不受影响。
  /// 支持通过 [initialQuicUrls] 在首连竞速直接投入预签发 QUIC/中转地址，
  /// 以及通过 [existingComputerId] 原位刷新已有远程机并保留自定义名称、项目排序与折叠状态。
  /// 返回这次有没有连上；连不上的原因在 [error]。
  Future<bool> connectCode(
    String raw, {
    List<String>? initialQuicUrls,
    String? existingComputerId,
    String? sourceHostKey,
    String? sourceRemoteId,
    String? preferredName,
    String? preferredPlatform,
    String? preferredEdition,
    bool? preferredManaged,
    String? preferredVersion,
    bool isNewRemotePair = false,
    CancelToken? cancelToken,
  }) async {
    final gen = ++_connectGen;
    connecting = true;
    disconnected = false;
    error = null;
    notifyListeners();
    PosseLink? next;
    void Function()? onCancelDirect;
    try {
      if (cancelToken?.cancelled ?? false) {
        throw const RaceCancelled();
      }
      final parsed = PairingOffer.parse(raw);
      final targetExisting = existingComputerId == null
          ? null
          : saved.computers
                .where((c) => c.id == existingComputerId)
                .firstOrNull;
      if (existingComputerId != null && targetExisting == null) {
        throw const RemoteTargetMissingException();
      }
      if (targetExisting != null &&
          targetExisting.publicKeyB64.isNotEmpty &&
          targetExisting.publicKeyB64 != parsed.publicKeyB64) {
        throw const RemoteKeyMismatchException();
      }
      final created = PosseLink(
        offer: parsed,
        connect: connect,
        networkSignatures: networkSignatures ?? connectivitySignatures(),
        phone: () => _phoneInfo(parsed),
        tailscaleRunning: () => tailscale.isRunning,
        tailscalePeerRoute: (ip) => tailscale.peerRoute(ip),
        onTailscaleWake: () {
          if (settings.tailscaleEnabled) tailscale.wake();
        },
      );
      next = created;
      final id = computerId(parsed);
      _switchSnippetsHost(id);
      final seededQuic = initialQuicUrls != null && initialQuicUrls.isNotEmpty
          ? List.of(initialQuicUrls)
          : List.of(
              saved.computers.where((c) => c.id == id).firstOrNull?.quic ??
                  targetExisting?.quic ??
                  const <String>[],
            );
      created.quicUrls = seededQuic;
      created.punch = punch;
      created.onQuicUrls = (urls) {
        if (gen != _connectGen ||
            !identical(link, created) ||
            offer?.deviceToken != parsed.deviceToken) {
          return;
        }
        final computer = saved.computers.where((c) => c.id == id).firstOrNull;
        if (computer == null || listEquals(computer.quic, urls)) return;
        computer.quic = List.of(urls);
        _storeSeq++;
        unawaited(store.write(saved.encode()));
      };
      PhoneRpc? seen;
      created.onActivity = () {
        if (gen != _connectGen || !identical(link, created)) return;
        final now = created.rpc;
        if (now == null) {
          // 断线期间按项目的先后排，连上后拉到新的状态再按状态排；同时清理实时主机能力回退已保存信息
          hostStatus = null;
          hostBattery = null;
          if (seen != null) {
            runOrder = null;
            tabsStale = true;
          }
          if (created.lastError != null) {
            error = created.lastError!;
          }
        } else if (!identical(now, seen)) {
          // 换上了新连接（重连、升级到 QUIC）：同链路 WS→QUIC / 打洞热升级时保留已有主机能力与电量，
          // 避免瞬时塌陷为 null 导致历史页误退化全量请求或顶栏闪隐，待紧随其后的 status.get 返回后平滑覆盖。
          error = null;
          if (seen == null) {
            hostStatus = null;
            hostBattery = null;
          }
          // 兼容旧版 Mac 服务端：换上新连接（后台重连、打洞、WS→QUIC 升级）后立刻补发当前前后台状态，防止误判前台吞推送。
          unawaited(
            now
                .call('posse.push.presence', {'foreground': _foreground})
                .catchError((Object _) => <String, Object?>{}),
          );
          unawaited(_fetchName(created, now, id, gen));
          unawaited(refreshWorktrees());
          unawaited(registerPush());
          unawaited(refreshAgents());
          unawaited(refreshBotChats());
        }
        seen = now;
        notifyListeners();
      };
      created.onLatency = () {
        if (gen == _connectGen && identical(link, created) && !_disposed) {
          latencyNotifier.value++;
        }
      };
      created.onPeerRoute = () {
        if (gen == _connectGen && identical(link, created)) notifyListeners();
      };
      created.setForeground(_foreground);
      _connectingLink = created;
      if (cancelToken != null) {
        onCancelDirect = () {
          if (gen == _connectGen && identical(_connectingLink, created)) {
            _connectGen++;
            _connectingLink = null;
            connecting = false;
            error = null;
            created.cancelPendingOpen();
            notifyListeners();
          }
        };
        cancelToken.onCancel(onCancelDirect);
      }
      final isFirstEver = saved.computers.isEmpty;
      final retryWindow = isFirstEver
          ? firstConnectWindow
          : (isNewRemotePair && _hasPrivateLanAddress(parsed, created.quicUrls))
          ? remoteLanConnectWindow
          : null;
      final budget = retryWindow == null
          ? null
          : _ForegroundBudget(retryWindow);
      var tsRetried = false;
      while (true) {
        _tsReadyDuringConnect = false;
        try {
          // 首次配对或新接入含私网局域网地址的远程机，即使被 TS 就绪打断重跑也共享剩余前台预算
          await _start(
            created,
            gen,
            budget: budget,
            firstEver: isFirstEver,
            cancelToken: cancelToken,
          );
          break;
        } catch (caught) {
          if (tsRetried ||
              !_tsReadyDuringConnect ||
              gen != _connectGen ||
              disconnected ||
              (cancelToken?.cancelled ?? false) ||
              !tailscale.isRunning ||
              caught is HostTooOld ||
              caught is E2eeException ||
              caught is RpcException) {
            rethrow;
          }
          tsRetried = true;
        }
      }
      if (gen != _connectGen ||
          disconnected ||
          (cancelToken?.cancelled ?? false)) {
        await created.close();
        return false;
      }
      // 原位刷新提交前复查目标条目仍在，防止建连期间被删除后静默新建。
      if (existingComputerId != null &&
          !saved.computers.any((c) => c.id == existingComputerId)) {
        await created.close();
        throw const RemoteTargetMissingException();
      }
      // 先在副本计算新存储并落盘，期间保持原连接与内存状态不变；
      // 写盘失败或写盘期间用户取消/断开时回滚磁盘（若无更新写入抢占）并保留原连接与旧列表。
      final nextSaved = _buildRemembered(
        parsed,
        raw.trim(),
        quicUrls: created.quicUrls,
        existingComputerId: existingComputerId,
        sourceHostKey: sourceHostKey,
        sourceRemoteId: sourceRemoteId,
        preferredName: preferredName,
        preferredPlatform: preferredPlatform,
        preferredEdition: preferredEdition,
        preferredManaged: preferredManaged,
        preferredVersion: preferredVersion,
      );
      final prevEncoded = saved.computers.isEmpty ? null : saved.encode();
      final writeSeq = ++_storeSeq;
      await store.write(nextSaved.encode());
      if (gen != _connectGen ||
          disconnected ||
          (cancelToken?.cancelled ?? false) ||
          (existingComputerId != null &&
              !saved.computers.any((c) => c.id == existingComputerId))) {
        if (writeSeq == _storeSeq) {
          try {
            await store.write(prevEncoded);
          } catch (_) {}
        }
        await created.close();
        if (existingComputerId != null &&
            !saved.computers.any((c) => c.id == existingComputerId)) {
          throw const RemoteTargetMissingException();
        }
        return false;
      }
      // 提交点：已确认写盘成功且仍为当前尝试，同步切换内存列表与连接，再异步收尾旧连接并上报新 token 集。
      if (identical(_connectingLink, created)) _connectingLink = null;
      final previous = link;
      final switched = offer?.publicKeyB64 != parsed.publicKeyB64;
      saved = nextSaved;
      link = next;
      offer = parsed;
      // 无论是否同公钥（同主机不同地址也算切换），一律清理旧实时能力，先回退目标已保存数据
      hostStatus = null;
      hostBattery = null;
      if (switched) {
        agents = const [];
        worktrees = const [];
        tabs = const {};
        runOrder = null;
        _collapsedSessionTrees.clear();
        _clearBotChats();
        remoteHosts = const [];
        remoteHostsError = null;
        _remoteHostsSeq++;
      }
      if (previous != null) {
        if (switched) {
          unawaited(_closeLinkWithHooks(previous, previous.rpc));
        } else {
          unawaited(previous.close().catchError((Object _) {}));
        }
      }
      // 新扫的码或原位刷新的码顶掉了同一项里的旧码：落盘确认后再报一次，电脑那边安全作废旧码与旧中转出口
      unawaited(
        created.rpc
            ?.declareCapabilities(
              phone: _phoneInfo(parsed),
              disableDeflate: created.deflateDisabled,
              foreground: _foreground,
            )
            .catchError((Object _) {}),
      );
      // 先登记 status.get 单飞 Future 再通知监听者，避免 HistoryScreen 等监听者在 notifyListeners() 时
      // 调 ensureHostStatus() 空转并误判能力抢发 limit: 0 全量包。
      if (created.rpc case final initialRpc?) {
        unawaited(_fetchName(created, initialRpc, id, gen));
      }
      // 先离开配对页。工作区列表回来再补，不让扫码结果卡在「正在连接」。
      notifyListeners();
      unawaited(registerPush());
      unawaited(refreshAgents());
      unawaited(refreshBotChats());
      await refreshWorktrees();
      // 等的时候用户断开了：不再起轮询
      if (gen != _connectGen) return false;
      _poll?.cancel();
      _bgPollTicks = 0;
      _poll = Timer.periodic(const Duration(seconds: 3), (_) {
        if (appAway) return;
        if (!_homeVisible) {
          _bgPollTicks++;
          if (_bgPollTicks % 5 != 0) return;
        }
        unawaited(refreshWorktrees(poll: true));
        unawaited(refreshBotChats());
      });
      return true;
    } catch (caught) {
      if (!identical(link, next)) await next?.close();
      if (gen == _connectGen && !(cancelToken?.cancelled ?? false)) {
        error = caught;
      }
      return false;
    } finally {
      if (onCancelDirect != null) {
        cancelToken?.removeListener(onCancelDirect);
      }
      if (identical(_connectingLink, next)) _connectingLink = null;
      if (gen == _connectGen) {
        connecting = false;
        notifyListeners();
      }
    }
  }

  /// 从后台回到前台，见 [PosseLink.wake]。
  Future<void> wake() async {
    if (settings.tailscaleEnabled && tailscale.supported) {
      tailscale.wake();
    }
    if (disconnected) return;
    await link?.wake();
    // 在后台时轮询停着，列表停在离开时的样子：回来马上拉一次。连接死了的话重连上之后会拉
    unawaited(refreshBotChats());
    await refreshWorktrees();
  }

  /// iOS 在 App 第一次连局域网地址时才弹「本地网络」权限，弹窗开着时连接直接失败。
  /// 所以第一次配对或首次接入局域网远程机时保留有限重试窗口，等用户点完允许自然连上。
  /// 弹窗开着时 App 不在前台，这段时间不算进时限，用户看多久都行；前景预算耗尽时立即中断在途拨号，
  /// 防止单次长超时跨过预算上限。已配对电脑常规切换只连一次。
  Future<void> _start(
    PosseLink link,
    int gen, {
    _ForegroundBudget? budget,
    required bool firstEver,
    CancelToken? cancelToken,
  }) async {
    if (budget == null) {
      await link.start();
      return;
    }
    Object? lastFailure;
    while (true) {
      if (gen != _connectGen || (cancelToken?.cancelled ?? false)) {
        throw const RaceCancelled();
      }
      if (budget.exhausted) {
        if (firstEver) throw const FirstConnectFailed();
        throw lastFailure ?? TimeoutException('connect');
      }
      var budgetExpired = false;
      var lastTick = DateTime.now();
      final watcher = Timer.periodic(const Duration(milliseconds: 25), (t) {
        final now = DateTime.now();
        final dt = now.difference(lastTick);
        lastTick = now;
        if (inForeground()) {
          budget.consume(dt);
          if (budget.exhausted) {
            budgetExpired = true;
            t.cancel();
            link.cancelPendingOpen();
          }
        }
      });
      try {
        await link.start();
        watcher.cancel();
        return;
      } catch (error) {
        watcher.cancel();
        final now = DateTime.now();
        if (inForeground()) {
          budget.consume(now.difference(lastTick));
        }
        if (budgetExpired || budget.exhausted) {
          if (error is E2eeException ||
              error is RpcException ||
              error is HostTooOld) {
            rethrow;
          }
          if (firstEver) throw const FirstConnectFailed();
          throw lastFailure ?? TimeoutException('connect');
        }
        // 电脑回了话（密钥不对、拒绝能力声明、版本过旧），等多久都一样
        if (error is E2eeException ||
            error is RpcException ||
            error is HostTooOld ||
            error is RaceCancelled) {
          rethrow;
        }
        if (gen != _connectGen || (cancelToken?.cancelled ?? false)) rethrow;
        lastFailure = error;
      }
      final sleepStarted = DateTime.now();
      await Future<void>.delayed(firstConnectRetry);
      if (gen != _connectGen || (cancelToken?.cancelled ?? false)) {
        throw const RaceCancelled();
      }
      if (inForeground()) {
        budget.consume(DateTime.now().difference(sleepStarted));
      }
      if (budget.exhausted) {
        if (firstEver) throw const FirstConnectFailed();
        throw lastFailure;
      }
    }
  }

  static bool _hasPrivateLanAddress(PairingOffer offer, List<String> quicUrls) {
    final urls = [...offer.dialUrls, ...quicUrls];
    for (final raw in urls) {
      if (isRelayQuicUrl(raw) || isPunchedQuicUrl(raw) || isTsQuicUrl(raw)) {
        continue;
      }
      final host = Uri.tryParse(raw)?.host.toLowerCase() ?? '';
      if (host.isEmpty || isTailscaleIp(host)) continue;
      if (host.endsWith('.local')) return true;
      final parts = host.split('.');
      if (parts.length == 4) {
        final a = int.tryParse(parts[0]);
        final b = int.tryParse(parts[1]);
        if (a == 10) return true;
        if (a == 192 && b == 168) return true;
        if (a == 172 && b != null && b >= 16 && b <= 31) return true;
        if (a == 169 && b == 254) return true;
      }
    }
    return false;
  }

  String? _phoneName;

  /// 报给电脑的手机身份：安装 ID、型号，和存着的这台电脑（同一个公钥）的全部 token。
  Map<String, Object?>? _phoneInfo(PairingOffer offer) {
    if (settings.phoneId.isEmpty) return null;
    final tokens = <String>{offer.deviceToken};
    for (final c in saved.computers) {
      try {
        final o = PairingOffer.parse(c.code);
        if (o.publicKeyB64 == offer.publicKeyB64) tokens.add(o.deviceToken);
      } catch (_) {}
    }
    return {
      'id': settings.phoneId,
      'name': _phoneName ?? '',
      'tokens': tokens.toList(),
    };
  }

  SavedComputers _buildRemembered(
    PairingOffer offer,
    String code, {
    List<String> quicUrls = const [],
    String? existingComputerId,
    String? sourceHostKey,
    String? sourceRemoteId,
    String? preferredName,
    String? preferredPlatform,
    String? preferredEdition,
    bool? preferredManaged,
    String? preferredVersion,
  }) {
    final nextSaved = SavedComputers.decode(saved.encode());
    final id = computerId(offer);
    SavedComputer target;
    final oldIdx = existingComputerId == null
        ? -1
        : nextSaved.computers.indexWhere((c) => c.id == existingComputerId);
    final newIdx = nextSaved.computers.indexWhere((c) => c.id == id);

    if (oldIdx >= 0 && oldIdx != newIdx) {
      // 原位刷新且目标主地址发生变化（例如从局域网切到纯中转）：
      // 始终以用户主动长按选中的 old 条目偏好（自定义名、项目排序、折叠态、来源关联）优先，
      // 即使目标地址已存在旧条目也不静默吞掉用户选中项的偏好。
      final old = nextSaved.computers[oldIdx];
      if (newIdx >= 0) {
        final other = nextSaved.computers[newIdx];
        final merged = SavedComputer(
          id: id,
          code: code,
          name: old.name.isNotEmpty ? old.name : other.name,
          customName: old.customName.isNotEmpty
              ? old.customName
              : other.customName,
          platform: old.platform.isNotEmpty ? old.platform : other.platform,
          edition: old.edition.isNotEmpty ? old.edition : other.edition,
          managed: old.managed || other.managed,
          version: old.version.isNotEmpty ? old.version : other.version,
          deskAvailable: old.deskAvailable ?? other.deskAvailable,
          historyPageAvailable:
              old.historyPageAvailable ?? other.historyPageAvailable,
          sourceHostKey: old.sourceHostKey.isNotEmpty
              ? old.sourceHostKey
              : other.sourceHostKey,
          sourceRemoteId: old.sourceRemoteId.isNotEmpty
              ? old.sourceRemoteId
              : other.sourceRemoteId,
          projectOrder: List.of(
            old.projectOrder.isNotEmpty ? old.projectOrder : other.projectOrder,
          ),
          sessionOrder: _mergeSessionOrder(
            old.sessionOrder,
            other.sessionOrder,
          ),
          collapsed: List.of(
            old.collapsed.isNotEmpty ? old.collapsed : other.collapsed,
          ),
          collapsedWorkspaces: List.of(
            old.collapsedWorkspaces.isNotEmpty
                ? old.collapsedWorkspaces
                : other.collapsedWorkspaces,
          ),
          quic: List.of(old.quic.isNotEmpty ? old.quic : other.quic),
        );
        nextSaved.computers[oldIdx] = merged;
        nextSaved.computers.removeAt(newIdx);
        target = merged;
      } else {
        final migrated = SavedComputer(
          id: id,
          code: code,
          name: old.name,
          customName: old.customName,
          platform: old.platform,
          edition: old.edition,
          managed: old.managed,
          version: old.version,
          deskAvailable: old.deskAvailable,
          historyPageAvailable: old.historyPageAvailable,
          sourceHostKey: old.sourceHostKey,
          sourceRemoteId: old.sourceRemoteId,
          projectOrder: List.of(old.projectOrder),
          sessionOrder: _copySessionOrder(old.sessionOrder),
          collapsed: List.of(old.collapsed),
          collapsedWorkspaces: List.of(old.collapsedWorkspaces),
          quic: List.of(old.quic),
        );
        nextSaved.computers[oldIdx] = migrated;
        target = migrated;
      }
    } else if (newIdx >= 0) {
      target = nextSaved.computers[newIdx];
      target.code = code;
    } else {
      target = SavedComputer(id: id, code: code);
      nextSaved.computers.add(target);
    }

    // 合并建连阶段预置或 _learnQuic 已早于提交返回的 QUIC 地址，避免新节点首连丢盘。
    if (quicUrls.isNotEmpty) {
      target.quic = List.of(quicUrls);
    }
    if (sourceHostKey != null && sourceHostKey.isNotEmpty) {
      target.sourceHostKey = sourceHostKey;
    }
    if (sourceRemoteId != null && sourceRemoteId.isNotEmpty) {
      target.sourceRemoteId = sourceRemoteId;
    }
    if (preferredName != null &&
        preferredName.isNotEmpty &&
        target.name.isEmpty) {
      target.name = preferredName;
    }
    if (preferredPlatform != null && preferredPlatform.isNotEmpty) {
      target.platform = preferredPlatform;
    }
    if (preferredEdition != null && preferredEdition.isNotEmpty) {
      target.edition = preferredEdition;
    }
    if (preferredManaged != null) {
      target.managed = preferredManaged;
    }
    if (preferredVersion != null && preferredVersion.isNotEmpty) {
      target.version = preferredVersion;
    }
    nextSaved.active = id;
    return nextSaved;
  }

  PhoneRpc? _hostStatusRpc;
  Future<HostStatusInfo?>? _hostStatusFuture;

  /// 确保当前连接已拿到 status.get 主机能力（单飞复用在途 _fetchName，不发额外 RPC）；
  /// 若当前连接已有有效 link 但尚未启动 _fetchName，主动补发一次单飞探测。
  Future<HostStatusInfo?> ensureHostStatus({
    Duration timeout = const Duration(seconds: 3),
  }) async {
    if (_disposed) return null;
    final current = rpc;
    if (current == null) return null;
    if (hostStatus != null) return hostStatus;
    Future<HostStatusInfo?>? pending;
    if (identical(_hostStatusRpc, current) && _hostStatusFuture != null) {
      pending = _hostStatusFuture;
    } else if (link != null &&
        identical(link!.rpc, current) &&
        activeId != null) {
      pending = _fetchName(link!, current, activeId!, _connectGen);
    }
    if (pending != null) {
      try {
        return await pending.timeout(timeout, onTimeout: () => hostStatus);
      } catch (_) {
        return hostStatus;
      }
    }
    return hostStatus;
  }

  /// 当前连接的服务端是否支持 history.list 游标分页与分组计数（posse.history.page.v1）。
  /// 优先看本次连接实测的 hostStatus；尚未返回时回退最近一次持久化能力记忆。
  bool get supportsHistoryPage {
    if (_disposed || rpc == null) return false;
    final info = hostStatus;
    if (info != null) return info.historyPageSupported;
    final c = activeId == null
        ? null
        : saved.computers.where((x) => x.id == activeId).firstOrNull;
    return c?.historyPageAvailable ?? false;
  }

  /// 电脑名与主机元信息取自 status.get，桌面端报的是 "Posse 主机名"。
  /// 严格校验连接代次、当前链路、精确 RPC 实例与电脑 ID，防止 WS→QUIC 切换或切主机后的迟到回复覆盖新状态。
  Future<HostStatusInfo?> _fetchName(
    PosseLink targetLink,
    PhoneRpc targetRpc,
    String id,
    int gen,
  ) {
    if (identical(_hostStatusRpc, targetRpc) && _hostStatusFuture != null) {
      return _hostStatusFuture!;
    }
    final f = _runFetchName(targetLink, targetRpc, id, gen);
    _hostStatusRpc = targetRpc;
    _hostStatusFuture = f;
    f.whenComplete(() {
      if (identical(_hostStatusFuture, f)) {
        _hostStatusFuture = null;
      }
    });
    return f;
  }

  Future<HostStatusInfo?> _runFetchName(
    PosseLink targetLink,
    PhoneRpc targetRpc,
    String id,
    int gen,
  ) async {
    try {
      final status = await targetRpc.call('status.get', const {});
      if (gen != _connectGen ||
          !identical(link, targetLink) ||
          !identical(targetLink.rpc, targetRpc) ||
          activeId != id) {
        return null;
      }
      var name = status['machineName'] as String? ?? '';
      name = name.replaceFirst(RegExp(r'^Posse\s+'), '').trim();
      final platform = status['hostPlatform'] as String? ?? '';
      final arch = status['hostArch'] as String? ?? '';
      final edition = status['hostEdition'] as String? ?? '';
      final managed = status['hostManaged'] == true;
      final version = status['posseVersion'] as String? ?? '';
      final commit = status['posseCommit'] as String? ?? '';
      final rawCaps = status['hostCapabilities'];
      final Set<String>? caps = rawCaps is List
          ? rawCaps.whereType<String>().toSet()
          : null;
      final rawServerCaps = status['capabilities'];
      final Set<String>? serverCaps = rawServerCaps is List
          ? rawServerCaps.whereType<String>().toSet()
          : null;
      final info = HostStatusInfo(
        platform: platform,
        arch: arch,
        edition: edition,
        managed: managed,
        version: version,
        commit: commit,
        capabilities: caps,
        serverCapabilities: serverCaps,
      );
      hostStatus = info;
      hostBattery = HostBatteryInfo.tryParse(status['hostBattery']);
      final statusSnippetsRev = (status['snippetsRev'] as num?)?.toInt();
      if (info.snippetsSupported &&
          (!snippetsLoaded ||
              (statusSnippetsRev != null &&
                  statusSnippetsRev != snippetsRev))) {
        unawaited(refreshSnippets(force: true));
      }
      if (info.remoteSupported) {
        unawaited(refreshRemoteHosts());
      } else if (remoteHosts.isNotEmpty || remoteHostsError != null) {
        remoteHosts = const [];
        remoteHostsError = null;
      }

      final computer = saved.computers.where((c) => c.id == id).firstOrNull;
      var persisted = false;
      if (computer != null) {
        if (name.isNotEmpty && computer.name != name) {
          computer.name = name;
          persisted = true;
        }
        if (platform.isNotEmpty && computer.platform != platform) {
          computer.platform = platform;
          persisted = true;
        }
        if (edition.isNotEmpty && computer.edition != edition) {
          computer.edition = edition;
          persisted = true;
        }
        if (computer.managed != managed) {
          computer.managed = managed;
          persisted = true;
        }
        if (version.isNotEmpty && computer.version != version) {
          computer.version = version;
          persisted = true;
        }
        final deskAvail = caps != null
            ? caps.contains('desk')
            : (platform.isNotEmpty || edition.isNotEmpty)
            ? info.deskSupported
            : null;
        if (deskAvail != null && computer.deskAvailable != deskAvail) {
          computer.deskAvailable = deskAvail;
          persisted = true;
        }
        final histPageAvail = info.historyPageSupported;
        if (computer.historyPageAvailable != histPageAvail) {
          computer.historyPageAvailable = histPageAvail;
          persisted = true;
        }
        if (persisted) {
          await store.write(saved.encode());
        }
      }
      notifyListeners();
      return info;
    } catch (_) {
      return null;
    }
  }

  /// 连不上时重试当前这台；还没选过就连第一台。
  Future<void> retry() async {
    final computer = saved.current ?? saved.computers.firstOrNull;
    if (computer == null) return;
    if (rpc != null) return refreshWorktrees();
    await connectCode(computer.code);
  }

  /// 在手机上给电脑改名；传空字符串退回电脑报上来的名字。
  void renameComputer(String id, String name) {
    final computer = saved.computers.where((c) => c.id == id).firstOrNull;
    if (computer == null) return;
    computer.customName = name.trim();
    unawaited(store.write(saved.encode()));
    notifyListeners();
  }

  Future<void> switchTo(String id) async {
    final computer = saved.computers.where((c) => c.id == id).firstOrNull;
    if (computer == null || computer.id == activeId) return;
    await connectCode(computer.code);
  }

  /// 忘掉一台电脑。忘掉的是正在连的那台时，接着连剩下的第一台，一台都没有就回到配对页。
  Future<void> removeComputer(String id) async {
    saved.computers.removeWhere((c) => c.id == id);
    fileCache.clearComputer(id);
    await sessionDrafts.clearHost(id);
    final wasActive = activeId == id || saved.active == id;
    if (wasActive) saved.active = null;
    _storeSeq++;
    await store.write(saved.computers.isEmpty ? null : saved.encode());
    if (!wasActive) {
      notifyListeners();
      return;
    }
    await _disconnect();
    final next = saved.computers.firstOrNull;
    if (next != null) await connectCode(next.code);
  }

  /// 忘掉当前这台电脑。
  Future<void> forget() async {
    final id = activeId ?? saved.active;
    if (id == null) {
      await _disconnect();
      return;
    }
    await removeComputer(id);
  }

  /// 主动断开当前这台电脑，配对留着。
  /// 先置 disconnected=true 再等旧连接关闭，防止关闭间隙内 Tailscale Running 回调自动重连。
  Future<void> disconnect() async {
    disconnected = true;
    await _disconnect();
    notifyListeners();
  }

  Future<void> _disconnect() async {
    _connectGen++;
    _poll?.cancel();
    _connectingLink?.cancelPendingOpen();
    _connectingLink = null;
    final current = link;
    link = null;
    offer = null;
    agents = const [];
    worktrees = const [];
    tabs = const {};
    runOrder = null;
    _collapsedSessionTrees.clear();
    _clearBotChats();
    hostStatus = null;
    hostBattery = null;
    _resetModelCatalogs(null);
    remoteHosts = const [];
    remoteHostsLoading = false;
    remoteHostsError = null;
    _remoteHostsSeq++;
    error = null;
    connecting = false;
    final prevRpc = current?.rpc;
    notifyListeners();
    if (current != null) {
      await _closeLinkWithHooks(current, prevRpc);
    }
  }

  /// 按手机上排好的顺序排项目名；新出现的项目保持电脑给的顺序，排在后面。
  List<String> orderProjects(List<String> names) {
    final order = current?.projectOrder ?? const <String>[];
    final ranked = [
      for (final name in order)
        if (names.contains(name)) name,
    ];
    return [
      ...ranked,
      for (final name in names)
        if (!ranked.contains(name)) name,
    ];
  }

  bool isCollapsed(String project) =>
      current?.collapsed.contains(project) ?? false;

  /// 展开或收起首页的一个项目，按电脑分别记住。
  void toggleProject(String project) {
    final computer = current;
    if (computer == null) return;
    if (!computer.collapsed.remove(project)) computer.collapsed.add(project);
    unawaited(store.write(saved.encode()));
    notifyListeners();
  }

  bool isWorkspaceCollapsed(String id) =>
      current?.collapsedWorkspaces.contains(id) ?? false;

  /// 首页派发树的折叠状态（默认展开）。
  bool isSessionTreeCollapsed(String terminalId) =>
      _collapsedSessionTrees.contains(terminalId);

  /// 切换指定派发方终端的子会话树折叠态。
  void toggleSessionTree(String terminalId) {
    if (!_collapsedSessionTrees.remove(terminalId)) {
      _collapsedSessionTrees.add(terminalId);
    }
    notifyListeners();
  }

  /// 展开或收起首页的一个工作区，按电脑分别记住。
  void toggleWorkspace(String id) {
    final computer = current;
    if (computer == null) return;
    if (!computer.collapsedWorkspaces.remove(id)) {
      computer.collapsedWorkspaces.add(id);
    }
    unawaited(store.write(saved.encode()));
    notifyListeners();
  }

  void setProjectOrder(List<String> names) {
    final computer = current;
    if (computer == null) return;
    computer.projectOrder = List.of(names);
    unawaited(store.write(saved.encode()));
    notifyListeners();
  }

  /// 按手机上排好的顺序排某个工作区的会话；未排过序的默认 Agent 在前、普通终端在后。
  /// 已保存顺序的终端按保存位置排（支持 Agent 与普通终端混排），新出现的会话按默认顺序追加在末尾。
  List<SessionTab> orderSessions(String worktreeId, List<SessionTab> list) {
    final natural = [
      ...list.where((t) => t.agent != null),
      ...list.where((t) => t.agent == null),
    ];
    final order = current?.sessionOrder[worktreeId];
    if (order == null || order.isEmpty) return natural;
    final byId = {for (final tab in natural) tab.terminalId: tab};
    final out = <SessionTab>[];
    final seen = <String>{};
    for (final id in order) {
      final tab = byId[id];
      if (tab != null && seen.add(id)) out.add(tab);
    }
    for (final tab in natural) {
      if (seen.add(tab.terminalId)) out.add(tab);
    }
    return out;
  }

  /// 保存单个工作区内用户拖动排好的会话顺序，按电脑分别存在手机本地。
  void setSessionOrder(String worktreeId, List<String> terminalIds) {
    final computer = current;
    if (computer == null) return;
    final cleaned = <String>[];
    final seen = <String>{};
    for (final id in terminalIds) {
      if (id.isNotEmpty && seen.add(id)) cleaned.add(id);
    }
    if (cleaned.isEmpty) {
      computer.sessionOrder.remove(worktreeId);
    } else {
      computer.sessionOrder[worktreeId] = cleaned;
    }
    unawaited(store.write(saved.encode()));
    notifyListeners();
  }

  void _pruneSessionOrder(
    List<WorktreeRow> rows,
    Map<String, List<SessionTab>> fetchedTabs, {
    required bool pruneMissingWorktrees,
  }) {
    final computer = current;
    if (computer == null || computer.sessionOrder.isEmpty) return;
    final validWorktrees = {for (final r in rows) r.id};
    var changed = false;
    final keys = computer.sessionOrder.keys.toList();
    for (final wid in keys) {
      if (pruneMissingWorktrees && !validWorktrees.contains(wid)) {
        computer.sessionOrder.remove(wid);
        changed = true;
        continue;
      }
      final fetched = fetchedTabs[wid];
      if (fetched == null) continue;
      final liveIds = {for (final t in fetched) t.terminalId};
      final oldList = computer.sessionOrder[wid]!;
      final nextList = [
        for (final id in oldList)
          if (liveIds.contains(id)) id,
      ];
      if (nextList.length != oldList.length) {
        if (nextList.isEmpty) {
          computer.sessionOrder.remove(wid);
        } else {
          computer.sessionOrder[wid] = nextList;
        }
        changed = true;
      }
    }
    if (changed) unawaited(store.write(saved.encode()));
  }

  /// 模型目录与不支持降级标记严格绑定到当前 [PhoneRpc] 实例，重连或切电脑自动失效。
  PhoneRpc? _modelsRpc;
  Map<String, AgentModelList> _modelCatalogs = {};
  Map<String, bool> _modelLoading = {};
  Map<String, int> _modelReqSeq = {};
  bool _modelsUnsupported = false;

  void _resetModelCatalogs(PhoneRpc? targetRpc) {
    _modelsRpc = targetRpc;
    _modelCatalogs = {};
    _modelLoading = {};
    _modelReqSeq = {};
    _modelsUnsupported = false;
  }

  void _syncModelsRpc() {
    final current = rpc;
    if (!identical(_modelsRpc, current)) {
      _resetModelCatalogs(current);
    }
  }

  /// 当前连接的服务端是否支持 `agent.models` 与按模型/思考深度/快速模式启动。
  /// 未拿到 `status.get` 能力确认前保守返回 false，避免对尚未确认能力的旧电脑误发新字段。
  bool get supportsModels {
    _syncModelsRpc();
    if (_disposed || rpc == null || _modelsUnsupported) return false;
    final info = hostStatus;
    if (info == null) return false;
    return info.modelsSupported;
  }

  /// 当前连接的服务端是否支持 Agent 会话固定与休眠（terminal.pin / terminal.park / terminal.resume）。
  /// 未拿到 `status.get` 能力确认前保守返回 false，避免对旧电脑误发固定操作。
  bool get supportsPin {
    if (_disposed || rpc == null) return false;
    return hostStatus?.pinSupported ?? false;
  }

  /// 当前连接的服务端是否支持远程重命名会话（terminal.rename）。
  bool get supportsRename {
    if (_disposed || rpc == null) return false;
    return hostStatus?.renameSupported ?? false;
  }

  /// 当前连接的服务端是否支持原地快速重启会话（terminal.restart）。
  bool get supportsRestart {
    if (_disposed || rpc == null) return false;
    return hostStatus?.restartSupported ?? false;
  }

  final _restartingTerminals = <String>{};

  bool isRestarting(String terminalId) =>
      _restartingTerminals.contains(terminalId);

  bool beginRestart(String terminalId) {
    if (!_restartingTerminals.add(terminalId)) return false;
    notifyListeners();
    return true;
  }

  void endRestart(String terminalId) {
    if (_restartingTerminals.remove(terminalId)) {
      notifyListeners();
    }
  }

  bool get supportsChat {
    if (_disposed || rpc == null) return false;
    return hostStatus?.chatSupported ?? false;
  }

  /// 当前连接的服务端是否宣告支持活跃会话预发送队列与分块暂存上传（posse.chatQueue.v1 / hostCapabilities.chatQueue）。
  bool get supportsChatQueue {
    if (_disposed || rpc == null) return false;
    return hostStatus?.chatQueueSupported ?? false;
  }

  /// 当前连接的服务端是否宣告支持多级任务树、安全图片句柄、真实上下文明细与任务跳转（posse.chatExtras.v1 / hostCapabilities.chatExtras）。
  bool get supportsChatExtras {
    if (_disposed || rpc == null) return false;
    return hostStatus?.chatExtrasSupported ?? false;
  }

  /// 当前正在打开草稿详情页的连接，防止服务端响应前连续双击叠出多层页面。
  PhoneRpc? _openingDraftsRpc;
  bool isOpeningDraftsFor(PhoneRpc? targetRpc) =>
      targetRpc != null && identical(_openingDraftsRpc, targetRpc);
  void setOpeningDrafts(PhoneRpc? targetRpc) {
    _openingDraftsRpc = targetRpc;
  }

  /// 按需创建或获取当前连接电脑的草稿工作区，绑定发起时的 [expectedRpc]。
  /// [verifyServer] 为 true 时始终向服务端确认当前草稿目录，防止电脑改目录后落到旧目录。
  Future<WorktreeRow?> ensureChatWorktree(
    String preferredName, {
    PhoneRpc? expectedRpc,
    bool verifyServer = false,
  }) async {
    final targetRpc = expectedRpc ?? rpc;
    if (_disposed || targetRpc == null || !identical(rpc, targetRpc)) {
      return null;
    }
    if (!verifyServer) {
      final existing = worktrees.where((w) => w.isChat).firstOrNull;
      if (existing != null) return existing;
    }
    final res = await targetRpc.call('posse.chat.ensure', {
      if (preferredName.trim().isNotEmpty) 'name': preferredName.trim(),
    });
    if (_disposed || !identical(rpc, targetRpc)) return null;
    final created = parseWorktree(res['worktree']);
    await refreshWorktrees();
    if (_disposed || !identical(rpc, targetRpc)) return null;
    final currentChat = worktrees.where((w) => w.isChat).firstOrNull;
    if (created != null) {
      // 刷新后必须核对 created 仍是当前草稿工作区；若服务端已改到新目录，绝不返回旧目录。
      final matched = worktrees.where((w) => w.id == created.id).firstOrNull;
      if (matched != null) {
        return matched.isChat ? matched : null;
      }
      if (currentChat != null) return null;
      return created.isChat ? created : null;
    }
    return currentChat;
  }

  AgentModelList? modelCatalog(String agent) {
    _syncModelsRpc();
    final name = normalizeAgentName(agent);
    return _modelCatalogs[name];
  }

  bool isLoadingModels(String agent) {
    _syncModelsRpc();
    final name = normalizeAgentName(agent);
    return _modelLoading[name] == true;
  }

  /// 向当前连接的电脑拉取指定 agent 的模型列表，与当前 [PhoneRpc] 实例绑定避免串台。
  Future<void> ensureAgentModels(String agent, {bool refresh = false}) async {
    _syncModelsRpc();
    final name = normalizeAgentName(agent);
    final current = rpc;
    if (_disposed ||
        !canConfigureAgentModel(name) ||
        current == null ||
        !supportsModels) {
      return;
    }
    if (_modelLoading[name] == true) return;
    if (!refresh && _modelCatalogs.containsKey(name)) return;
    final seq = (_modelReqSeq[name] ?? 0) + 1;
    _modelReqSeq[name] = seq;
    _modelLoading[name] = true;
    // 异步微任务通知加载态，避免由 initState 同步触发上层监听器在 build 期间调用 setState。
    scheduleMicrotask(() {
      if (_disposed ||
          !identical(current, rpc) ||
          !identical(_modelsRpc, current) ||
          _modelReqSeq[name] != seq) {
        return;
      }
      notifyListeners();
    });
    try {
      final res = await current.call('agent.models', {
        'agent': name,
        'refresh': refresh,
      });
      if (_disposed ||
          !identical(current, rpc) ||
          !identical(_modelsRpc, current) ||
          _modelReqSeq[name] != seq) {
        return;
      }
      _modelLoading[name] = false;
      _modelCatalogs[name] = AgentModelList.fromJson(res);
      notifyListeners();
    } on RpcException catch (error) {
      if (_disposed ||
          !identical(current, rpc) ||
          !identical(_modelsRpc, current) ||
          _modelReqSeq[name] != seq) {
        return;
      }
      _modelLoading[name] = false;
      if (error.missingMethod) {
        _modelsUnsupported = true;
      } else if (!_modelCatalogs.containsKey(name) || refresh) {
        _modelCatalogs[name] = AgentModelList(
          agent: name,
          error: error.message,
        );
      }
      notifyListeners();
    } catch (error) {
      if (_disposed ||
          !identical(current, rpc) ||
          !identical(_modelsRpc, current) ||
          _modelReqSeq[name] != seq) {
        return;
      }
      _modelLoading[name] = false;
      if (!_modelCatalogs.containsKey(name) || refresh) {
        _modelCatalogs[name] = AgentModelList(
          agent: name,
          error: error.toString(),
        );
      }
      notifyListeners();
    }
  }

  /// 记录本次进程内各 agent 偏好最后是在哪条 [PhoneRpc] 上保存的，
  /// 用于在未设置 activeId 的场景或切机后目录尚未返回时，区分「同机冷启动」与「跨机旧变体」。
  final Map<String, PhoneRpc> _prefSavedRpc = {};

  AgentLaunchPref agentLaunchPref(String agent) {
    final name = normalizeAgentName(agent);
    return settings.agentLaunchPrefs[name] ?? const AgentLaunchPref();
  }

  /// 提取物理主机身份标识（优先主机公钥，兼容带 `@endpoint` 的 `computerId` 写法），
  /// 避免同一台 Mac 的局域网与远程配对地址被误判为两台不同电脑。
  static String _normalizeHostIdentity(String raw) {
    final s = raw.trim();
    if (s.isEmpty) return '';
    final at = s.indexOf('@');
    return at > 0 ? s.substring(0, at) : s;
  }

  String get _currentHostIdentity {
    final pub = offer?.publicKeyB64.trim() ?? '';
    if (pub.isNotEmpty) return pub;
    return _normalizeHostIdentity(activeId ?? '');
  }

  /// 报告已记住的偏好是否来自与当前连接不同的另一台电脑。
  bool isLaunchPrefFromDifferentHost(String agent) {
    final name = normalizeAgentName(agent);
    final pref = agentLaunchPref(name);
    final savedHost = _normalizeHostIdentity(pref.hostId);
    final curHost = _currentHostIdentity;
    if (savedHost.isNotEmpty && curHost.isNotEmpty) {
      return savedHost != curHost;
    }
    final savedRpc = _prefSavedRpc[name];
    final curRpc = rpc;
    if (savedRpc != null && curRpc != null && !identical(savedRpc, curRpc)) {
      return true;
    }
    return false;
  }

  void setAgentLaunchPref(String agent, AgentLaunchPref pref) {
    final name = normalizeAgentName(agent);
    if (!canConfigureAgentModel(name)) return;
    final curHost = _currentHostIdentity;
    final curRpc = rpc;
    // 在当前主机编辑保存偏好时，始终以当前主机身份覆盖旧 hostId，避免 B 机修改仍沿用 A 机来源标记。
    final stamped = pref.isEmpty
        ? pref
        : pref.copyWith(
            hostId: curHost.isNotEmpty
                ? curHost
                : _normalizeHostIdentity(pref.hostId),
          );
    if (stamped.isEmpty) {
      _prefSavedRpc.remove(name);
    } else if (curRpc != null) {
      _prefSavedRpc[name] = curRpc;
    }
    updateSettings((s) {
      if (stamped.isEmpty) {
        s.agentLaunchPrefs.remove(name);
      } else {
        s.agentLaunchPrefs[name] = stamped;
      }
    });
  }

  /// 向电脑要一次能用的 agent：每条新连接一次，打开新建会话面板时再一次（电脑上刚改了开关）。
  Future<void> refreshAgents() async {
    final current = rpc;
    if (current == null) return;
    try {
      final res = await current.call('preflight.detectAgents', const {});
      if (!identical(current, rpc)) return;
      final value = res['value'];
      agents = [
        if (value is List)
          for (final a in value)
            if (a is String && isSupportedAgent(a)) a,
      ];
      notifyListeners();
    } catch (_) {
      // 拿不到时沿用上一次的，下次打开面板再要
    }
  }

  /// 发出过几轮 [refreshWorktrees]、已经用上的是第几轮的结果、还有几轮在路上。
  var _worktreeSeq = 0;
  var _worktreeApplied = 0;
  var _worktreeInflight = 0;
  DateTime? _worktreeSentAt;

  /// 轮询最多等上一轮这么久：请求的超时从发出去之后才开始计，发送本身卡住时那一轮可能永远不结束，
  /// 不能让它把之后的轮询永久挡住。两个请求各有 20 秒超时，上限比它们加起来长一点
  static const worktreePollWait = Duration(seconds: 45);

  /// 测试换掉的时钟。
  @visibleForTesting
  DateTime Function() worktreeClock = DateTime.now;

  /// 将已知属于当前连接的单个工作区标签快照即时合入本地 [tabs] 缓存，
  /// 避免新建会话后切离首页进入 15 秒低频轮询窗口导致顶栏元信息与会话切换列表滞后。
  void syncWorktreeTabs(
    String worktreeId,
    List<SessionTab> nextTabs, {
    PhoneRpc? expectedRpc,
  }) {
    if (_disposed || worktreeId.isEmpty) return;
    if (expectedRpc != null && !identical(rpc, expectedRpc)) return;
    if (worktrees.isNotEmpty) {
      // 使早于本次写入发出且尚在途的旧轮询结果过期，避免其稍后返回时把刚合入的新会话盖掉。
      _worktreeApplied = ++_worktreeSeq;
    }
    final next = Map<String, List<SessionTab>>.of(tabs);
    next[worktreeId] = List<SessionTab>.unmodifiable(nextTabs);
    tabs = next;
    _updateBadge();
    notifyListeners();
  }

  /// 在尚未拿到完整工作区标签快照时（如新建普通终端或拉列表失败），将单个新建终端补入本地 [tabs]。
  void upsertWorktreeTab(SessionTab tab, {PhoneRpc? expectedRpc}) {
    if (_disposed || tab.worktreeId.isEmpty || tab.terminalId.isEmpty) return;
    if (expectedRpc != null && !identical(rpc, expectedRpc)) return;
    final existing = tabs[tab.worktreeId] ?? const <SessionTab>[];
    final idx = existing.indexWhere((t) => t.terminalId == tab.terminalId);
    final updated = List<SessionTab>.of(existing);
    if (idx >= 0) {
      updated[idx] = tab;
    } else {
      updated.add(tab);
    }
    syncWorktreeTabs(tab.worktreeId, updated, expectedRpc: expectedRpc);
  }

  /// 拉工作区列表和各工作区的标签。几轮同时在路上时只用最新发出的那轮：慢线路上先发的后回来，不盖掉新的。
  /// [poll] 是定时轮询：上一轮还没回来（发出不到 [worktreePollWait]）就不再发；
  /// 回到前台、操作之后的刷新照常马上发。
  Future<void> refreshWorktrees({bool poll = false}) async {
    final current = rpc;
    if (current == null) return;
    final sent = _worktreeSentAt;
    if (poll &&
        _worktreeInflight > 0 &&
        sent != null &&
        worktreeClock().difference(sent) < worktreePollWait) {
      return;
    }
    final seq = ++_worktreeSeq;
    _worktreeSentAt = worktreeClock();
    _worktreeInflight++;
    try {
      await _refreshWorktrees(current, seq);
    } finally {
      _worktreeInflight--;
    }
  }

  Future<void> _refreshWorktrees(PhoneRpc current, int seq) async {
    try {
      final result = await current.call('worktree.ps', {'limit': 10000});
      final rawWorktrees = result['worktrees'];
      final rows = parseWorktrees(rawWorktrees);
      // 仅当服务端返回完整且非空的工作区列表时才清理已删除工作区的排序，避免异常空快照误清本地偏好。
      final completeWorktrees =
          rawWorktrees is List &&
          result['truncated'] != true &&
          result['hasMore'] != true &&
          rows.isNotEmpty;
      // 全是还没恢复的终端时也要拉，首页才列得出它们
      final live = rows.where((r) => r.terminals > 0).toList();
      final fetchedTabs = <String, List<SessionTab>>{};
      final lists = await Future.wait([
        for (final row in live)
          current
              .call('session.tabs.list', {'worktree': row.id})
              .then((res) {
                final rawTabs = res['tabs'];
                if (rawTabs is! List) {
                  return tabs[row.id] ?? const <SessionTab>[];
                }
                final parsed = parseTabs(row.id, rawTabs);
                fetchedTabs[row.id] = parsed;
                return parsed;
              })
              // 单个工作区读失败时沿用上一次的，不让整页报错
              .catchError((Object _) => tabs[row.id] ?? const <SessionTab>[]),
      ]);
      if (!identical(current, rpc) || seq < _worktreeApplied) return;
      _worktreeApplied = seq;
      hostBattery = HostBatteryInfo.tryParse(result['hostBattery']);
      final remoteSnippetsRev = (result['snippetsRev'] as num?)?.toInt();
      if (snippetsSupported &&
          remoteSnippetsRev != null &&
          (remoteSnippetsRev != snippetsRev || !snippetsLoaded)) {
        unawaited(refreshSnippets(force: true));
      }
      worktrees = rows;
      tabs = {for (var i = 0; i < live.length; i++) live[i].id: lists[i]};
      _pruneSessionOrder(
        rows,
        fetchedTabs,
        pruneMissingWorktrees: completeWorktrees,
      );
      tabsStale = false;
      lastWorktreesRefreshedAt = DateTime.now();
      error = null;
      _updateBadge();
    } catch (caught) {
      // 换了连接（升级到 QUIC、重连）后旧连接上的失败不算：新连接马上会再拉一次。
      // 比已经用上的结果早发的那轮失败了也不算
      if (!identical(current, rpc) || seq < _worktreeApplied) return;
      _worktreeApplied = seq;
      error = caught;
    }
    notifyListeners();
  }

  var _registering = false;
  var _registerAgain = false;

  /// 向连着的电脑注册推送（每条新连接一次，改了开关再一次）：第一次时弹系统的通知权限框。
  /// 开关和系统权限分别同步；角标不依赖通知类型选择。
  Future<void> registerPush() async {
    final p = push;
    if (p == null) return;
    // 正在注册时又要一次（换了连接、改了开关）：这次完了再来一遍
    if (_registering) {
      _registerAgain = true;
      return;
    }
    _registering = true;
    try {
      do {
        _registerAgain = false;
        await _registerOnce(p);
      } while (_registerAgain);
    } finally {
      _registering = false;
    }
    notifyListeners();
  }

  Future<void> _registerOnce(PushPlatform p) async {
    final current = rpc;
    Future<void> unregister(PushStatus status) async {
      pushStatus = status;
      await current?.call('posse.push.register', {'token': ''});
    }

    try {
      await p.configure(
        alerts: settings.pushEnabled,
        badge: settings.badgeEnabled,
      );
      _badge = null;
      _updateBadge();
      final wantsAlerts =
          settings.pushEnabled && (settings.pushWaiting || settings.pushDone);
      if (!wantsAlerts && !settings.badgeEnabled) {
        return await unregister(PushStatus.off);
      }
      var auth = await p.authorization();
      if (auth.status == 'notDetermined' &&
          !settings.pushAsked &&
          current != null) {
        updateSettings((s) => s.pushAsked = true);
        await p.request();
        auth = await p.authorization();
      }
      _badgeAllowed = auth.badge;
      _updateBadge();
      final alerts = wantsAlerts && auth.alerts;
      final badge = settings.badgeEnabled && auth.badge;
      final denied =
          (wantsAlerts && !auth.alerts) ||
          (settings.badgeEnabled && !auth.badge);
      if (!alerts && !badge) {
        return await unregister(PushStatus.denied);
      }
      if (current == null) {
        pushStatus = denied ? PushStatus.denied : PushStatus.unknown;
        return;
      }
      final params = <String, Object?>{
        'token': await p.token(),
        'key': await p.key(),
        'sandbox': await p.sandbox(),
        'waiting': settings.pushWaiting,
        'done': settings.pushDone,
        'alerts': alerts,
        'badge': badge,
      };
      Map<String, Object?> res;
      try {
        res = await current.call('posse.push.configure', params);
      } on RpcException catch (e) {
        if (!e.missingMethod) rethrow;
        // 旧电脑关闭某一类型时也不推角标；只有全部开启的默认组合兼容。
        if (!alerts || !badge || !settings.pushWaiting || !settings.pushDone) {
          return await unregister(PushStatus.unsupportedComputer);
        }
        res = await current.call('posse.push.register', params);
      }
      pushStatus = denied
          ? PushStatus.denied
          : res['relay'] != true
          ? PushStatus.noRelay
          : res['badgeOnly'] == false
          ? PushStatus.unsupportedRelay
          : PushStatus.on;
      unawaited(p.setLanguage(posseLocale()).catchError((Object _) {}));
    } on RpcException catch (e) {
      pushStatus = e.missingMethod
          ? PushStatus.unsupportedComputer
          : PushStatus.failed;
    } catch (_) {
      pushStatus = PushStatus.failed;
    }
  }

  var _foreground = true;

  /// App 到了前台或后台：同步切换延迟探测节拍，并告诉电脑前台不推、后台照常推（同时对齐服务端后台静默阈值）。
  void presence({required bool foreground}) {
    _foreground = foreground;
    link?.setForeground(foreground);
    unawaited(
      rpc
          ?.call('posse.push.presence', {'foreground': foreground})
          .catchError((Object _) => <String, Object?>{}),
    );
  }

  int? _badge;
  bool _badgeAllowed = false;

  /// App 图标上的角标：等你处理和完成没看的会话数，和电脑推送带的口径一样。
  void _updateBadge() {
    final p = push;
    if (p == null) return;
    var n = 0;
    if (settings.badgeEnabled && _badgeAllowed) {
      for (final list in tabs.values) {
        for (final t in list) {
          if (t.posse == 'waiting' || t.posse == 'unread') n++;
        }
      }
    }
    if (n == _badge) return;
    _badge = n;
    unawaited(p.setBadge(n).catchError((Object _) {}));
  }

  /// 点了通知：找到发通知的那台电脑（按公钥，当前连着的优先），需要就切过去，等会话列表里有它再打开。
  Future<void> _openFromPush() async {
    final p = push;
    if (p == null || !restored) return;
    final Map<String, String>? info;
    try {
      info = await p.takeOpened();
    } catch (_) {
      return;
    }
    if (info == null) return;
    final key = info['c'] ?? '',
        wt = info['wt'] ?? '',
        term = info['tab'] ?? '';
    String keyOf(SavedComputer c) {
      try {
        return PairingOffer.parse(c.code).publicKeyB64;
      } catch (_) {
        return '';
      }
    }

    if (offer?.publicKeyB64 != key) {
      final target = saved.computers.where((c) => keyOf(c) == key).firstOrNull;
      if (target == null) return;
      await connectCode(target.code);
      if (offer?.publicKeyB64 != key) return;
    }
    for (var i = 0; i < 20; i++) {
      final tab = tabs[wt]?.where((t) => t.terminalId == term).firstOrNull;
      if (tab != null) {
        onOpenSession?.call(tab);
        return;
      }
      await refreshWorktrees();
      await Future<void>.delayed(const Duration(milliseconds: 500));
    }
  }

  void _switchSnippetsHost(String hostKey) {
    if (hostKey == _snippetsHostKey) return;
    _snippetsHostKey = hostKey;
    final seq = ++_snippetsSeq;
    snippets = const [];
    snippetsRev = 0;
    snippetsLoaded = false;
    snippetsFromDefault = false;
    if (hostKey.isEmpty) return;
    unawaited(() async {
      final cached = await snippetsStore.read(hostKey);
      if (_disposed || seq != _snippetsSeq || cached == null) return;
      if (snippetsLoaded && snippetsRev >= cached.rev) return;
      snippets = cached.items;
      snippetsRev = cached.rev;
      snippetsFromDefault = cached.fromDefault;
      snippetsLoaded = true;
      notifyListeners();
    }());
  }

  List<PromptSnippet> _parseSnippetsList(Object? raw) {
    if (raw is! List) return const [];
    return normalizeSnippetOrder([
      for (final entry in raw) ?PromptSnippet.fromJson(entry),
    ]);
  }

  Future<void> _applySnippetsSnapshot({
    required String hostKey,
    required int rev,
    required List<PromptSnippet> items,
    bool fromDefault = false,
  }) async {
    snippets = normalizeSnippetOrder(items);
    snippetsRev = rev;
    snippetsFromDefault = fromDefault;
    snippetsLoaded = true;
    notifyListeners();
    if (hostKey.isNotEmpty) {
      await snippetsStore.write(
        hostKey,
        SnippetsCacheEntry(
          rev: rev,
          items: snippets,
          fromDefault: fromDefault,
        ),
      );
    }
  }

  /// 从宿主机拉取最新常用提示词片段列表并写入按宿主机隔离的本地缓存。
  Future<void> refreshSnippets({bool force = false}) async {
    final current = rpc;
    if (current == null || !snippetsSupported) return;
    if (!force && snippetsLoaded) return;
    final gen = _connectGen;
    final seq = _snippetsSeq;
    final hostKey = _snippetsHostKey;
    try {
      final res = await current.call('snippets.list', {
        'locale': posseLocale(),
      });
      if (_disposed ||
          gen != _connectGen ||
          seq != _snippetsSeq ||
          !identical(current, rpc)) {
        return;
      }
      final rev = (res['rev'] as num?)?.toInt() ?? snippetsRev;
      final items = _parseSnippetsList(res['items']);
      final fromDefault = res['fromDefault'] == true;
      await _applySnippetsSnapshot(
        hostKey: hostKey,
        rev: rev,
        items: items,
        fromDefault: fromDefault,
      );
    } catch (_) {}
  }

  Future<PromptSnippet> saveSnippet({
    String id = '',
    String title = '',
    required String text,
    bool pinned = false,
  }) async {
    final current = rpc;
    if (current == null || !snippetsSupported) {
      throw StateError('snippets unavailable');
    }
    final gen = _connectGen;
    final seq = _snippetsSeq;
    final hostKey = _snippetsHostKey;
    final res = await current.call('snippets.save', {
      if (id.isNotEmpty) 'id': id,
      'title': title,
      'text': text,
      'pinned': pinned,
      'locale': posseLocale(),
    });
    final rev = (res['rev'] as num?)?.toInt() ?? (snippetsRev + 1);
    final items = _parseSnippetsList(res['items']);
    final saved =
        PromptSnippet.fromJson(res['item']) ??
        PromptSnippet(id: id, title: title, text: text, pinned: pinned);
    if (!_disposed &&
        gen == _connectGen &&
        seq == _snippetsSeq &&
        identical(current, rpc)) {
      await _applySnippetsSnapshot(hostKey: hostKey, rev: rev, items: items);
    }
    return saved;
  }

  Future<void> deleteSnippet(String id) async {
    final current = rpc;
    if (current == null || !snippetsSupported) {
      throw StateError('snippets unavailable');
    }
    final gen = _connectGen;
    final seq = _snippetsSeq;
    final hostKey = _snippetsHostKey;
    final res = await current.call('snippets.delete', {
      'id': id,
      'locale': posseLocale(),
    });
    final rev = (res['rev'] as num?)?.toInt() ?? (snippetsRev + 1);
    final items = _parseSnippetsList(res['items']);
    if (!_disposed &&
        gen == _connectGen &&
        seq == _snippetsSeq &&
        identical(current, rpc)) {
      await _applySnippetsSnapshot(hostKey: hostKey, rev: rev, items: items);
    }
  }

  Future<void> reorderSnippets(List<PromptSnippet> ordered) async {
    final current = rpc;
    if (current == null || !snippetsSupported) {
      throw StateError('snippets unavailable');
    }
    final gen = _connectGen;
    final seq = _snippetsSeq;
    final hostKey = _snippetsHostKey;
    final normalized = normalizeSnippetOrder(ordered);
    // 拖拽落位瞬间先过渡为新顺序防止列表闪回，随后以宿主机权威回包覆盖
    snippets = normalized;
    notifyListeners();
    final res = await current.call('snippets.reorder', {
      'ids': [for (final it in normalized) it.id],
      'pinnedIds': [
        for (final it in normalized)
          if (it.pinned) it.id,
      ],
      'locale': posseLocale(),
    });
    final rev = (res['rev'] as num?)?.toInt() ?? (snippetsRev + 1);
    final items = _parseSnippetsList(res['items']);
    if (!_disposed &&
        gen == _connectGen &&
        seq == _snippetsSeq &&
        identical(current, rpc)) {
      await _applySnippetsSnapshot(hostKey: hostKey, rev: rev, items: items);
    }
  }

  @override
  void dispose() {
    _disposed = true;
    _deskPip?.dispose();
    _deskPip = null;
    sessionDrafts.dispose();
    fileCache.clear();
    _resetModelCatalogs(null);
    _connectGen++;
    _poll?.cancel();
    for (final t in _iconRetry.values) {
      t.cancel();
    }
    unawaited(link?.close());
    tailscale.removeListener(_onTailscaleChanged);
    tailscale.onBecameRunning = null;
    tailscale.dispose();
    latencyNotifier.dispose();
    super.dispose();
  }
}

/// 跨多轮重试与 Tailscale 触发重跑共享的前台耗时预算，仅在 App 处于前台时扣减。
class _ForegroundBudget {
  _ForegroundBudget(this.remaining);

  Duration remaining;

  bool get exhausted => remaining <= Duration.zero;

  void consume(Duration dt) {
    if (dt > Duration.zero) {
      remaining -= dt;
    }
  }
}
