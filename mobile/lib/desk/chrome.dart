import 'package:flutter/painting.dart';
import 'package:flutter/services.dart';
import 'package:posse_quic/posse_quic.dart';

import '../l10n/l10n.dart';
import 'events.dart';

/// 方向锁和边缘手势是进程里的全局状态。页面滑出要等转场结束才 dispose，
/// 这时新页面可能已经锁上了。只有当前持有者离开才恢复。
class DeskChromeLease {
  Object? _holder;

  void acquire(Object holder) => _holder = holder;

  /// 还是自己持有才清掉并返回 true。已经被下一页接走时什么都不做。
  bool release(Object holder) {
    if (!identical(_holder, holder)) return false;
    _holder = null;
    return true;
  }
}

final deskChromeLease = DeskChromeLease();

/// 横屏快捷键栏的键高。竖屏仍是 [deskKeyBarBody]。
const deskKeyBarDense = 32.0;

class DeskChrome {
  var shortcuts = false;

  /// 自己打开了快捷键，或系统键盘正开着（扩展键行贴在键盘上）。
  bool keysVisible(bool keyboardUp) => shortcuts || keyboardUp;

  void toggleShortcuts() => shortcuts = !shortcuts;
}

/// 拖动时手指移动占「轨道长度减去胶囊在该方向上的长度」的比例。
double deskBarTrack(double safeExtent, double barExtent) =>
    (safeExtent - barExtent).clamp(1.0, double.infinity);

/// 横屏画面让开左右刘海，宽度铺满剩下的。竖屏用整块舞台。
EdgeInsets deskPicturePadding({
  required bool landscape,
  required EdgeInsets viewPadding,
}) {
  if (!landscape) return EdgeInsets.zero;
  return EdgeInsets.only(left: viewPadding.left, right: viewPadding.right);
}

/// 进页面锁住的方向。横屏给两个方向，躺哪边都行。
List<DeviceOrientation> deskLockedOrientations(bool landscape) => landscape
    ? const [DeviceOrientation.landscapeLeft, DeviceOrientation.landscapeRight]
    : const [DeviceOrientation.portraitUp];

/// 离开页面传空列表。iOS 上 Flutter 把空列表收成全部方向，系统再和 Info.plist
/// 取交集：iPhone 是竖屏加两个横屏，iPad 还留着倒置竖屏。写死三项会把 iPad 的倒置拿掉。
const deskAppOrientations = <DeviceOrientation>[];

/// iOS 上方向由插件锁（`DeskOrientation`）：SystemChrome 放开时让系统重新挑方向，回到首页先闪一下横屏。
/// 没有插件（安卓、测试）时用 SystemChrome。
const _orientation = MethodChannel('posse/desk/orientation');

Future<void> lockDeskOrientation(bool landscape) async {
  try {
    await _orientation.invokeMethod<void>('lock', landscape);
  } on MissingPluginException {
    await SystemChrome.setPreferredOrientations(
      deskLockedOrientations(landscape),
    );
  }
}

Future<void> restoreDeskOrientation() async {
  try {
    await _orientation.invokeMethod<void>('release');
  } on MissingPluginException {
    await SystemChrome.setPreferredOrientations(deskAppOrientations);
  }
}

/// 右键没有指针，靠这一下知道点中了。开始拖动另走手势的 onArm，不在事件里。
bool deskHapticFor(DeskEvent event) => event is DeskRightClickEvent;

/// 调试面板里画面走的路，取值见 [DeskStats.path]。
String deskPathLabel(
  AppLocalizations l,
  String? path, {
  TailscalePeerRoute? peerRoute,
}) {
  if (path == 'tailscale') {
    if (peerRoute?.isDerp == true) return l.deskPathTailscaleDerp;
    if (peerRoute?.isDirect == true || peerRoute?.isPeerRelay == true) {
      return l.deskPathTailscaleDirect;
    }
    return l.deskPathTailscale;
  }
  return switch (path) {
    'lan' => l.deskPathLan,
    'relay' => l.deskPathRelay,
    'punched' => l.deskPathPunched,
    _ => '—',
  };
}

/// 看桌面状态胶囊延迟位点击切换用的精简链路名：直连、中转（Tailscale 尚未探出直连/中继时回退 Tailscale），
/// 与会话页的 shortRouteLabel 保持一致，两字短文案与毫秒读数宽度接近。
String? deskShortPathLabel(
  AppLocalizations l,
  String? path, {
  TailscalePeerRoute? peerRoute,
}) {
  if (path == 'tailscale') {
    if (peerRoute?.isDerp == true) return l.deskPathRelay;
    if (peerRoute?.isDirect == true || peerRoute?.isPeerRelay == true) {
      return l.deskPathLan;
    }
    return l.deskPathTailscale;
  }
  return switch (path) {
    'lan' || 'punched' => l.deskPathLan,
    'relay' => l.deskPathRelay,
    _ => null,
  };
}

/// 还没收到视频、还没满 1 秒的读数（fps 为负）时不写 0；画面没动、没有新帧时写「静止」，免得看成卡住了。
String deskFpsLabel(
  AppLocalizations l,
  double fps, {
  required bool video,
  bool still = false,
}) {
  if (!video || fps < 0) return '— fps';
  if (still) return l.deskFpsStill;
  return '${fps.toStringAsFixed(0)} fps';
}

/// 状态胶囊里的紧凑帧率文字：带紧凑 fps 单位（或「静止」「—」），避免和延迟数字混淆。
String deskFpsValue(
  AppLocalizations l,
  double fps, {
  required bool video,
  bool still = false,
}) {
  if (!video || fps < 0) return '—';
  if (still) return l.deskFpsStill;
  return '${fps.toStringAsFixed(0)}fps';
}

/// 键盘弹出时画面上移多少：当前操作位置露在被盖住的部分上面，
/// 留一行字的余量。位置已在视口外或本来就露着时不动，最多移被盖住的那么高。
double deskLift({
  required double? targetY,
  required double screenHeight,
  required double covered,
}) {
  if (targetY == null ||
      targetY < 0 ||
      targetY > screenHeight ||
      covered <= 0) {
    return 0;
  }
  const margin = 48.0;
  final need = targetY + margin - (screenHeight - covered);
  return need.clamp(0.0, covered);
}
