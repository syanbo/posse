import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/scheduler.dart';
import 'package:flutter/services.dart';

import '../app_state.dart' show friendlyError;
import '../l10n/l10n.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart' show ConfirmTone, showPosseConfirm;
import 'chrome.dart' show deskHapticFor;
import 'desk_page.dart' show DeskSurfaceView;
import 'events.dart';
import 'gestures.dart';
import 'pip_controller.dart';
import 'pip_geometry.dart';
import 'unlock.dart';
import 'viewport.dart' show fitContain;

/// App 全局 2D 画中画（PiP）桌面悬浮小窗：
/// - 默认启用触控板模式：画面区整块充当相对触控板（单指滑移指针、轻点/多击左键、双指轻点右键、双指惯性滚动、三指拖拽与松手续拖宽限），并叠加跟手指针圆环；
/// - 顶栏常驻拖拽移动小窗，甩向左右边缘超 32% 自动贴边收折（降为 5fps 省电），左侧标题双击展开全屏，首按钮可在「触控板 ↔ 观看态（整窗拖拽）」间切换；
/// - 贴边小耳朵记住停靠高度并支持上下拖动挪位；
/// - 右下角 24pt 抓手支持 2D 任意宽高比拖拽缩放，松手防抖 280ms 同步虚拟屏比例；
/// - 软键盘弹出时仅做瞬态顶起避让，不污染用户持久化的偏好位置。
class DeskPipOverlay extends StatefulWidget {
  const DeskPipOverlay({
    super.key,
    required this.controller,
    required this.topSafe,
    required this.bottomInset,
    this.leftSafe = 0,
    this.rightSafe = 0,
    this.edgeMargin = 4,
    this.initialTopInset = 0,
    this.initialBottomInset = 0,
    this.navigatorKey,
    required this.onExpandFullscreen,
  });

  final DeskPipController controller;
  final double topSafe;
  final double bottomInset;
  final double leftSafe;
  final double rightSafe;
  final double edgeMargin;

  /// 首次打开尚无持久化位置时的额外顶/底避让（避开顶栏与底栏），手动拖动后不受此限。
  final double initialTopInset;
  final double initialBottomInset;

  /// 全局根层浮窗位于 [Navigator] 之上时用于弹出关闭保护二次确认框的导航键。
  final GlobalKey<NavigatorState>? navigatorKey;
  final VoidCallback onExpandFullscreen;

  @override
  State<DeskPipOverlay> createState() => _DeskPipOverlayState();
}

class _DeskPipOverlayState extends State<DeskPipOverlay>
    with SingleTickerProviderStateMixin {
  static const _edgeDockTabHeight = 60.0;
  static const _edgeDockBadgeExtraHeight = 16.0;
  static const _pipCursorRingSize = 12.0;
  static const _pipNoteDuration = Duration(milliseconds: 2400);

  late final DeskGestures _gestures;
  final _watch = Stopwatch();
  late final Ticker _ticker;
  final _cursorTick = ValueNotifier<int>(0);
  final _activeTrackpadPointers = <int>{};
  var _lastVideoFitHeight = 1.0;
  var _lastCursorSyncEpoch = -1;
  var _lastCanControl = false;

  Rect? _liveRect;
  Rect? _gestureOrigin;
  Offset _gestureAccum = Offset.zero;
  var _resizing = false;
  double? _liveDockTop;
  double? _dockDragOrigin;
  var _lastVisible = false;
  var _lastDocked = false;
  var _suspendingForModal = false;
  String? _pipNote;
  Timer? _pipNoteTimer;
  StreamSubscription<DeskPipPasswordNotice>? _passwordNoticeSub;

  final _pointerClock = DeskPointerClock();

  Duration get _now => _watch.elapsed;

  Duration _pointerTime(PointerEvent event) =>
      _pointerClock.sample(event.timeStamp, _now);

  @override
  void initState() {
    super.initState();
    _gestures = DeskGestures(
      width: 1,
      height: 1,
      aspect: 16 / 9,
      onEvent: _onTrackpadEvent,
      onArm: () => unawaited(HapticFeedback.lightImpact()),
      zoomAtCursor: true,
      zoomEnabled: false,
    )..trackpad = true;
    _watch.start();
    _ticker = createTicker((_) {
      if (!mounted) return;
      _gestures.advance(_now);
      _lockTrackpadViewport();
      widget.controller.setCursor(_gestures.cursor);
      _cursorTick.value++;
      _syncTicker();
    });
    _syncControllerCursor(force: true);
    _lastVisible = widget.controller.visible;
    _lastDocked = widget.controller.docked;
    _lastCanControl = widget.controller.interactive && widget.controller.up;
    widget.controller.addListener(_onControllerChanged);
    _passwordNoticeSub = widget.controller.passwordNotices.listen(
      _onPasswordNotice,
    );
  }

  @override
  void didUpdateWidget(covariant DeskPipOverlay oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (!identical(oldWidget.controller, widget.controller)) {
      oldWidget.controller.removeListener(_onControllerChanged);
      unawaited(_passwordNoticeSub?.cancel());
      _resetGestureState();
      _syncControllerCursor(force: true);
      _lastVisible = widget.controller.visible;
      _lastDocked = widget.controller.docked;
      _lastCanControl = widget.controller.interactive && widget.controller.up;
      widget.controller.addListener(_onControllerChanged);
      _passwordNoticeSub = widget.controller.passwordNotices.listen(
        _onPasswordNotice,
      );
    }
  }

  @override
  void dispose() {
    widget.controller.removeListener(_onControllerChanged);
    unawaited(_passwordNoticeSub?.cancel());
    _pipNoteTimer?.cancel();
    _cancelTrackpadGestures();
    _ticker.dispose();
    _cursorTick.dispose();
    super.dispose();
  }

  void _lockTrackpadViewport() {
    _gestures.viewport
      ..zoom = 1.0
      ..panX = 0
      ..panY = 0;
  }

  void _syncTicker() {
    final need = _gestures.needsTick;
    if (need && !_ticker.isActive) {
      _ticker.start();
    } else if (!need && _ticker.isActive) {
      _ticker.stop();
    }
  }

  void _syncControllerCursor({bool force = false}) {
    final epoch = widget.controller.cursorSyncEpoch;
    if (!force && epoch == _lastCursorSyncEpoch) return;
    _lastCursorSyncEpoch = epoch;
    _gestures.cursor = widget.controller.cursor;
    _cursorTick.value++;
  }

  void _cancelTrackpadGestures() {
    if (_activeTrackpadPointers.isNotEmpty) {
      final ids = _activeTrackpadPointers.toList(growable: false);
      _activeTrackpadPointers.clear();
      for (final id in ids) {
        _gestures.cancel(id, _now);
      }
    }
    _gestures.releaseGrace();
    _lockTrackpadViewport();
    if (_ticker.isActive) _ticker.stop();
    _cursorTick.value++;
  }

  void _onTrackpadEvent(DeskEvent event) {
    if (deskHapticFor(event)) {
      unawaited(HapticFeedback.lightImpact());
    }
    widget.controller.setCursor(_gestures.cursor);
    widget.controller.sendDeskEvent(event, _lastVideoFitHeight);
  }

  void _onTrackpadPointerDown(PointerDownEvent e) {
    _activeTrackpadPointers.add(e.pointer);
    _gestures.down(
      e.pointer,
      e.localPosition.dx,
      e.localPosition.dy,
      _pointerTime(e),
    );
    _lockTrackpadViewport();
    widget.controller.setCursor(_gestures.cursor);
    _cursorTick.value++;
    _syncTicker();
  }

  void _onTrackpadPointerMove(PointerMoveEvent e) {
    if (!_activeTrackpadPointers.contains(e.pointer)) return;
    _gestures.move(
      e.pointer,
      e.localPosition.dx,
      e.localPosition.dy,
      _pointerTime(e),
    );
    _lockTrackpadViewport();
    widget.controller.setCursor(_gestures.cursor);
    _cursorTick.value++;
    _syncTicker();
  }

  void _onTrackpadPointerUp(PointerUpEvent e) {
    if (!_activeTrackpadPointers.remove(e.pointer)) return;
    _gestures.up(
      e.pointer,
      e.localPosition.dx,
      e.localPosition.dy,
      _pointerTime(e),
    );
    _lockTrackpadViewport();
    widget.controller.setCursor(_gestures.cursor);
    _cursorTick.value++;
    _syncTicker();
  }

  void _onTrackpadPointerCancel(PointerCancelEvent e) {
    if (!_activeTrackpadPointers.remove(e.pointer)) return;
    _gestures.cancel(e.pointer, _pointerTime(e));
    _lockTrackpadViewport();
    widget.controller.setCursor(_gestures.cursor);
    _cursorTick.value++;
    _syncTicker();
  }

  void _clearPipNote({bool rebuild = false}) {
    _pipNoteTimer?.cancel();
    _pipNoteTimer = null;
    if (_pipNote == null) return;
    if (rebuild && mounted) {
      setState(() => _pipNote = null);
    } else {
      _pipNote = null;
    }
  }

  void _showPipNote(String text) {
    _pipNoteTimer?.cancel();
    setState(() => _pipNote = text);
    _pipNoteTimer = Timer(_pipNoteDuration, () {
      _pipNoteTimer = null;
      if (mounted) setState(() => _pipNote = null);
    });
  }

  void _onPasswordNotice(DeskPipPasswordNotice notice) {
    if (!mounted) return;
    final l = context.l10n;
    final text = switch (notice) {
      DeskPipPasswordNotice.saved => l.deskPasswordSaved,
      DeskPipPasswordNotice.saveFailed => l.deskPasswordSaveFailed,
      DeskPipPasswordNotice.forgotten => l.deskPasswordForgotten,
      DeskPipPasswordNotice.alreadyUnlocked => l.deskAlreadyUnlocked,
      DeskPipPasswordNotice.oldDesktop => l.errorOldDesktop,
    };
    _showPipNote(text);
  }

  BuildContext? _resolveModalContext() =>
      widget.navigatorKey?.currentContext ??
      (Navigator.maybeOf(context) != null ? context : null);

  Future<void> _onUnlockSavedTap() async {
    _cancelTrackpadGestures();
    await widget.controller.unlockWithSavedPassword();
  }

  Future<void> _onAskPasswordTap() async {
    final ctrl = widget.controller;
    if (_suspendingForModal || !ctrl.canSendPassword()) return;
    _cancelTrackpadGestures();
    final dialogContext = _resolveModalContext();
    if (dialogContext == null) return;
    final sessionGen = ctrl.sessionGen;
    // 浮窗位于 Navigator 之上，弹出密码输入底栏期间暂避让显示，避免遮挡输入框与按钮。
    setState(() => _suspendingForModal = true);
    final MacPasswordAnswer? answer;
    try {
      answer = await askMacPassword(
        dialogContext,
        canRemember: ctrl.canRememberPassword,
        saved: ctrl.passwordSaved,
      );
    } finally {
      if (mounted) setState(() => _suspendingForModal = false);
    }
    if (!mounted || answer == null) return;
    await ctrl.submitPasswordAnswer(answer, sessionGen: sessionGen);
  }

  Future<void> _onShieldTap() async {
    final ctrl = widget.controller;
    if (_suspendingForModal ||
        ctrl.shieldBusy ||
        !ctrl.up ||
        !ctrl.shieldSupported) {
      return;
    }
    final turningOff = ctrl.shielded;
    if (turningOff) {
      _cancelTrackpadGestures();
      final dialogContext = _resolveModalContext();
      if (dialogContext == null) return;
      final l = context.l10n;
      // 浮窗位于 Navigator 之上，弹出底部确认框期间暂避让显示，防止小窗停在底部时遮挡确认按钮。
      setState(() => _suspendingForModal = true);
      final bool confirmed;
      try {
        confirmed = await showPosseConfirm(
          dialogContext,
          title: l.deskShieldOffConfirmTitle,
          body: l.deskShieldOffConfirmBody,
          confirm: l.deskShieldOffConfirmAction,
          tone: ConfirmTone.warning,
        );
      } finally {
        if (mounted) setState(() => _suspendingForModal = false);
      }
      if (!mounted ||
          !confirmed ||
          !ctrl.up ||
          !ctrl.shieldSupported ||
          !ctrl.shielded) {
        return;
      }
    }
    try {
      final actual = await ctrl.setShield(!turningOff);
      if (!mounted) return;
      final l = context.l10n;
      _showPipNote(
        actual ? l.deskShieldEnabledNote : l.deskShieldDisabledNote,
      );
    } on Object catch (error) {
      if (!mounted) return;
      _showPipNote(friendlyError(error, context.l10n));
    }
  }

  void _resetGestureState() {
    _cancelTrackpadGestures();
    _clearPipNote();
    _liveRect = null;
    _gestureOrigin = null;
    _gestureAccum = Offset.zero;
    _resizing = false;
    _liveDockTop = null;
    _dockDragOrigin = null;
  }

  /// 常驻根树期间若在拖动/缩放/触控板手势中途隐藏、切贴边或退出触控板，Flutter 卸载内层手势节点不会发 cancel，
  /// 必须由控制器状态变化统一复位瞬态手势状态，杜绝残留 _liveRect / _resizing / 左键按住。
  void _onControllerChanged() {
    _syncControllerCursor();
    final visible = widget.controller.visible;
    final docked = widget.controller.docked;
    final canControl = widget.controller.interactive && widget.controller.up;
    if (visible != _lastVisible || docked != _lastDocked) {
      _lastVisible = visible;
      _lastDocked = docked;
      _lastCanControl = canControl;
      _resetGestureState();
      return;
    }
    if (canControl != _lastCanControl) {
      _lastCanControl = canControl;
      if (!canControl) _cancelTrackpadGestures();
    }
  }

  Rect _resolveRect(Size bounds) {
    if (_liveRect != null) return _liveRect!;
    final base =
        widget.controller.rect ??
        defaultPipRect(
          bounds,
          topSafe: widget.topSafe + widget.initialTopInset,
          bottomInset: widget.bottomInset + widget.initialBottomInset,
          leftSafe: widget.leftSafe,
          rightSafe: widget.rightSafe,
          margin: math.max(widget.edgeMargin, 8),
        );
    // 仅做瞬态安全区/键盘避让收敛，不写回 controller.rect，键盘收起后自动回落到用户原位。
    return clampPipRect(
      base,
      bounds,
      topSafe: widget.topSafe,
      bottomInset: widget.bottomInset,
      leftSafe: widget.leftSafe,
      rightSafe: widget.rightSafe,
      margin: widget.edgeMargin,
    );
  }

  void _startDrag(Size bounds) {
    if (_resizing) return;
    _cancelTrackpadGestures();
    _gestureOrigin = _resolveRect(bounds);
    _gestureAccum = Offset.zero;
    setState(() {
      _liveRect = _gestureOrigin;
    });
  }

  void _updateDrag(Offset delta, Size bounds) {
    if (_resizing) return;
    final origin = _gestureOrigin;
    if (origin == null) return;
    _gestureAccum += delta;
    final minY = widget.topSafe + widget.edgeMargin;
    final maxY =
        (bounds.height - widget.bottomInset - origin.height - widget.edgeMargin)
            .clamp(minY, double.infinity);
    final next = Rect.fromLTWH(
      origin.left + _gestureAccum.dx,
      (origin.top + _gestureAccum.dy).clamp(minY, maxY),
      origin.width,
      origin.height,
    );
    setState(() => _liveRect = next);
  }

  void _endDrag(Size bounds) {
    if (_resizing) return;
    final current = _liveRect;
    _gestureOrigin = null;
    if (current == null) return;
    final dock = detectPipEdgeDock(current, bounds.width);
    if (dock != null) {
      unawaited(HapticFeedback.selectionClick());
      setState(() => _liveRect = null);
      widget.controller.dockToEdge(dock, top: current.top);
      return;
    }
    final clamped = clampPipRect(
      current,
      bounds,
      topSafe: widget.topSafe,
      bottomInset: widget.bottomInset,
      leftSafe: widget.leftSafe,
      rightSafe: widget.rightSafe,
      margin: widget.edgeMargin,
    );
    widget.controller.updateRect(clamped);
    setState(() => _liveRect = null);
  }

  void _startResize(Size bounds) {
    if (_liveRect != null && !_resizing) return;
    _cancelTrackpadGestures();
    _clearPipNote();
    _gestureOrigin = _resolveRect(bounds);
    _gestureAccum = Offset.zero;
    setState(() {
      _resizing = true;
      _liveRect = _gestureOrigin;
    });
  }

  void _updateResize(Offset delta, Size bounds) {
    if (!_resizing) return;
    final origin = _gestureOrigin;
    if (origin == null) return;
    _gestureAccum += delta;
    final next = resizePipRect(
      origin,
      _gestureAccum,
      bounds,
      topSafe: widget.topSafe,
      bottomInset: widget.bottomInset,
      leftSafe: widget.leftSafe,
      rightSafe: widget.rightSafe,
      margin: widget.edgeMargin,
    );
    setState(() => _liveRect = next);
  }

  void _endResize(Size bounds) {
    if (!_resizing) return;
    final current = _liveRect;
    _gestureOrigin = null;
    if (current != null) {
      final clamped = clampPipRect(
        current,
        bounds,
        topSafe: widget.topSafe,
        bottomInset: widget.bottomInset,
        leftSafe: widget.leftSafe,
        rightSafe: widget.rightSafe,
        margin: widget.edgeMargin,
      );
      widget.controller.notifyResized(clamped);
      setState(() {
        _resizing = false;
        _liveRect = null;
      });
    } else {
      setState(() => _resizing = false);
    }
  }

  String _title(AppLocalizations l) {
    final ctrl = widget.controller;
    if (ctrl.displays.window case final w?) return w.label;
    if (ctrl.virtualActive) return l.deskPipTitleVirtual;
    if (ctrl.displays.currentDisplay case final d?) {
      if (d.name.isNotEmpty) return d.name;
    }
    return l.deskPipTitleDesktop;
  }

  @override
  Widget build(BuildContext context) {
    return ListenableBuilder(
      listenable: widget.controller,
      builder: (context, _) {
        final ctrl = widget.controller;
        if (!ctrl.visible || _suspendingForModal) {
          return const SizedBox.shrink();
        }
        final c = PosseColors.of(context);
        final l = context.l10n;
        return LayoutBuilder(
          builder: (context, constraints) {
            final bounds = constraints.biggest;
            if (ctrl.docked) {
              final left = ctrl.dockSide == DeskPipDockSide.left;
              final dockShielded = ctrl.up && ctrl.shielded;
              final dockLocked = ctrl.up && ctrl.macLocked;
              final tabHeight =
                  _edgeDockTabHeight +
                  (dockShielded ? _edgeDockBadgeExtraHeight : 0) +
                  (dockLocked ? _edgeDockBadgeExtraHeight : 0);
              final minDockY = widget.topSafe + widget.edgeMargin;
              final maxDockY = math.max(
                minDockY,
                bounds.height -
                    widget.bottomInset -
                    tabHeight -
                    widget.edgeMargin,
              );
              final dockTop =
                  (_liveDockTop ??
                          ctrl.dockTop ??
                          (widget.topSafe + widget.initialTopInset + 24))
                      .clamp(minDockY, maxDockY)
                      .toDouble();
              return Stack(
                children: [
                  Positioned(
                    top: dockTop,
                    left: left ? widget.leftSafe : null,
                    right: left ? null : widget.rightSafe,
                    child: GestureDetector(
                      onVerticalDragStart: (_) {
                        _dockDragOrigin = dockTop;
                        setState(() => _liveDockTop = dockTop);
                      },
                      onVerticalDragUpdate: (d) {
                        final next = ((_liveDockTop ?? dockTop) + d.delta.dy)
                            .clamp(minDockY, maxDockY)
                            .toDouble();
                        setState(() => _liveDockTop = next);
                      },
                      onVerticalDragEnd: (_) {
                        final saved = _liveDockTop;
                        _dockDragOrigin = null;
                        if (saved != null) ctrl.updateDockTop(saved);
                        setState(() => _liveDockTop = null);
                      },
                      onVerticalDragCancel: () {
                        final saved = _liveDockTop ?? _dockDragOrigin;
                        _dockDragOrigin = null;
                        if (saved != null) ctrl.updateDockTop(saved);
                        setState(() => _liveDockTop = null);
                      },
                      child: _EdgeDockTab(
                        left: left,
                        shielded: dockShielded,
                        locked: dockLocked,
                        onTap: ctrl.undock,
                      ),
                    ),
                  ),
                ],
              );
            }
            final rect = _resolveRect(bounds);
            final canControl = ctrl.interactive && ctrl.up;
            final borderColor = _resizing
                ? c.sky
                : canControl
                ? c.accent
                : c.line;
            return Stack(
              children: [
                Positioned(
                  left: rect.left,
                  top: rect.top,
                  width: rect.width,
                  height: rect.height,
                  child: Material(
                    key: const Key('terminal-desk-pip'),
                    color: DeskColors.picture,
                    elevation: 8,
                    shadowColor: c.shadow,
                    shape: RoundedRectangleBorder(
                      borderRadius: BorderRadius.circular(Rd.card),
                      side: BorderSide(color: borderColor, width: 1.5),
                    ),
                    clipBehavior: Clip.antiAlias,
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: [
                        // 顶栏（整条可拖拽移动；左侧标题区双击展开全屏，避免与右侧按钮抢点击竞技场）
                        GestureDetector(
                          key: const Key('terminal-desk-pip-dragbar'),
                          behavior: HitTestBehavior.opaque,
                          onPanStart: (_) => _startDrag(bounds),
                          onPanUpdate: (d) => _updateDrag(d.delta, bounds),
                          onPanEnd: (_) => _endDrag(bounds),
                          onPanCancel: () => _endDrag(bounds),
                          child: Container(
                            color: c.card.withValues(alpha: 0.94),
                            padding: const EdgeInsets.symmetric(
                              horizontal: 6,
                              vertical: 6,
                            ),
                            child: Row(
                              children: [
                                Expanded(
                                  child: GestureDetector(
                                    key: const Key('terminal-desk-pip-title'),
                                    behavior: HitTestBehavior.opaque,
                                    onDoubleTap: widget.onExpandFullscreen,
                                    child: Row(
                                      children: [
                                        Container(
                                          width: 6,
                                          height: 6,
                                          decoration: BoxDecoration(
                                            color: ctrl.up && !ctrl.resuming
                                                ? c.sage
                                                : c.honey,
                                            shape: BoxShape.circle,
                                          ),
                                        ),
                                        const SizedBox(width: 6),
                                        Expanded(
                                          child: Text(
                                            _title(l),
                                            maxLines: 1,
                                            overflow: TextOverflow.ellipsis,
                                            style: TextStyle(
                                              fontSize: Fs.small,
                                              fontWeight: Fw.medium,
                                              color: c.text,
                                            ),
                                          ),
                                        ),
                                      ],
                                    ),
                                  ),
                                ),
                                _PipIconButton(
                                  buttonKey: const Key(
                                    'terminal-desk-pip-interact',
                                  ),
                                  icon: ctrl.interactive
                                      ? Reicons.touch
                                      : Reicons.eye,
                                  tooltip: l.deskPipToggleControl,
                                  active: ctrl.interactive,
                                  onTap: ctrl.toggleInteractive,
                                ),
                                _PipIconButton(
                                  buttonKey: const Key(
                                    'terminal-desk-pip-source',
                                  ),
                                  icon: Reicons.swapHorizontal,
                                  tooltip: l.deskPipSwitchSource,
                                  onTap: () => unawaited(ctrl.cycleSource()),
                                ),
                                _PipIconButton(
                                  buttonKey: const Key(
                                    'terminal-desk-pip-dock',
                                  ),
                                  icon: Reicons.chevronRight,
                                  tooltip: l.deskPipDockEdge,
                                  onTap: () => ctrl.dockToEdge(
                                    DeskPipDockSide.right,
                                    top: rect.top,
                                  ),
                                ),
                                _PipIconButton(
                                  buttonKey: const Key(
                                    'terminal-desk-pip-expand',
                                  ),
                                  icon: Reicons.openExternal,
                                  tooltip: l.deskPipExpandFull,
                                  onTap: widget.onExpandFullscreen,
                                ),
                                _PipIconButton(
                                  buttonKey: const Key(
                                    'terminal-desk-pip-close',
                                  ),
                                  icon: Reicons.close,
                                  tooltip: l.deskPipClose,
                                  onTap: () => unawaited(ctrl.close()),
                                ),
                              ],
                            ),
                          ),
                        ),
                        // 画面区
                        Expanded(
                          child: LayoutBuilder(
                            builder: (context, viewBox) {
                              final viewSize = viewBox.biggest;
                              final aspect =
                                  (ctrl.stats.width > 0 &&
                                      ctrl.stats.height > 0)
                                  ? ctrl.stats.width / ctrl.stats.height
                                  : 16.0 / 9.0;
                              _gestures.resize(
                                viewSize.width,
                                viewSize.height,
                                aspect,
                              );
                              _lockTrackpadViewport();
                              _lastVideoFitHeight = _gestures.fit.height;
                              return Stack(
                                fit: StackFit.expand,
                                children: [
                                  if (canControl)
                                    Listener(
                                      key: const Key(
                                        'terminal-desk-pip-trackpad',
                                      ),
                                      behavior: HitTestBehavior.opaque,
                                      onPointerDown: _onTrackpadPointerDown,
                                      onPointerMove: _onTrackpadPointerMove,
                                      onPointerUp: _onTrackpadPointerUp,
                                      onPointerCancel: _onTrackpadPointerCancel,
                                      child: _PipSurface(controller: ctrl),
                                    )
                                  else
                                    GestureDetector(
                                      key: const Key('terminal-desk-pip-watch'),
                                      behavior: HitTestBehavior.opaque,
                                      onDoubleTap: ctrl.up
                                          ? ctrl.toggleInteractive
                                          : null,
                                      onPanStart: (_) => _startDrag(bounds),
                                      onPanUpdate: (d) =>
                                          _updateDrag(d.delta, bounds),
                                      onPanEnd: (_) => _endDrag(bounds),
                                      onPanCancel: () => _endDrag(bounds),
                                      child: _PipSurface(controller: ctrl),
                                    ),
                                  // 触控板跟手指针圆环（仅更新圆环层，不触发整窗重建）
                                  if (canControl &&
                                      viewSize.width > 0 &&
                                      viewSize.height > 0)
                                    ValueListenableBuilder<int>(
                                      valueListenable: _cursorTick,
                                      builder: (context, _, _) {
                                        final at = _gestures.cursorView;
                                        final ringColor = c.accent.withValues(
                                          alpha: 0.9,
                                        );
                                        final held = _gestures.buttonHeld;
                                        final left = _gestures.graceLeft(_now);
                                        return Stack(
                                          children: [
                                            Positioned(
                                              left:
                                                  at.dx -
                                                  _pipCursorRingSize / 2,
                                              top:
                                                  at.dy -
                                                  _pipCursorRingSize / 2,
                                              child: IgnorePointer(
                                                child: Container(
                                                  key: const Key(
                                                    'terminal-desk-pip-cursor',
                                                  ),
                                                  width: _pipCursorRingSize,
                                                  height: _pipCursorRingSize,
                                                  decoration: BoxDecoration(
                                                    shape: BoxShape.circle,
                                                    color: !held
                                                        ? null
                                                        : left == null
                                                        ? ringColor
                                                        : ringColor.withValues(
                                                            alpha: 0.9 * left,
                                                          ),
                                                    border: Border.all(
                                                      color: ringColor,
                                                      width: 1.5,
                                                    ),
                                                  ),
                                                ),
                                              ),
                                            ),
                                          ],
                                        );
                                      },
                                    ),
                                  // 右上角屏幕保护状态徽标（与全屏状态一致；支持时可一键开启，关闭需二次确认）
                                  if (ctrl.up &&
                                      (ctrl.shielded || ctrl.shieldSupported))
                                    Positioned(
                                      right: 2,
                                      top: 2,
                                      child: _PipShieldBadge(
                                        shielded: ctrl.shielded,
                                        supported: ctrl.shieldSupported,
                                        busy: ctrl.shieldBusy,
                                        onTap: ctrl.shieldSupported
                                            ? () => unawaited(_onShieldTap())
                                            : null,
                                      ),
                                    ),
                                  // 左下模式小徽标（仅流就绪时展示）
                                  if (ctrl.up)
                                    Positioned(
                                      left: 6,
                                      bottom: 6,
                                      child: IgnorePointer(
                                        child: DecoratedBox(
                                          decoration: BoxDecoration(
                                            color: PosseColors.scrimHeavy,
                                            borderRadius: BorderRadius.circular(
                                              Rd.pill,
                                            ),
                                          ),
                                          child: Padding(
                                            padding: const EdgeInsets.symmetric(
                                              horizontal: 6,
                                              vertical: 2,
                                            ),
                                            child: Text(
                                              ctrl.interactive
                                                  ? l.deskPipControlMode
                                                  : l.deskPipWatchMode,
                                              style: TextStyle(
                                                fontSize: Fs.tiny,
                                                fontWeight: Fw.medium,
                                                color: ctrl.interactive
                                                    ? c.accent
                                                    : DeskColors.onPicture,
                                              ),
                                            ),
                                          ),
                                        ),
                                      ),
                                    ),
                                  // 中央锁屏一键解锁胶囊与操作反馈提示（同列排布避免互相遮挡）
                                  if (!_resizing &&
                                      ((ctrl.up && ctrl.macLocked) ||
                                          _pipNote != null))
                                    Center(
                                      child: Padding(
                                        padding: const EdgeInsets.symmetric(
                                          horizontal: 8,
                                        ),
                                        child: Column(
                                          mainAxisSize: MainAxisSize.min,
                                          children: [
                                            if (_pipNote case final note?)
                                              IgnorePointer(
                                                child: DecoratedBox(
                                                  key: const Key(
                                                    'terminal-desk-pip-note',
                                                  ),
                                                  decoration: BoxDecoration(
                                                    color:
                                                        PosseColors.scrimHeavy,
                                                    borderRadius:
                                                        BorderRadius.circular(
                                                          Rd.button,
                                                        ),
                                                  ),
                                                  child: Padding(
                                                    padding:
                                                        const EdgeInsets.symmetric(
                                                          horizontal: 8,
                                                          vertical: 4,
                                                        ),
                                                    child: Text(
                                                      note,
                                                      maxLines: 2,
                                                      overflow:
                                                          TextOverflow.ellipsis,
                                                      textAlign:
                                                          TextAlign.center,
                                                      style: TextStyle(
                                                        fontSize: Fs.tiny,
                                                        fontWeight: Fw.medium,
                                                        color: DeskColors
                                                            .onPicture,
                                                      ),
                                                    ),
                                                  ),
                                                ),
                                              ),
                                            if (_pipNote != null &&
                                                ctrl.up &&
                                                ctrl.macLocked)
                                              const SizedBox(height: 6),
                                            if (ctrl.up && ctrl.macLocked)
                                              _PipLockPill(
                                                maxWidth: math.max(
                                                  0,
                                                  viewSize.width - 16,
                                                ),
                                                showLabel:
                                                    viewSize.width >= 260,
                                                passwordSaved:
                                                    ctrl.passwordSaved,
                                                unlocking: ctrl.unlocking,
                                                onUnlockSaved: () => unawaited(
                                                  _onUnlockSavedTap(),
                                                ),
                                                onAskPassword: () => unawaited(
                                                  _onAskPasswordTap(),
                                                ),
                                              ),
                                          ],
                                        ),
                                      ),
                                    ),
                                  // 缩放实时尺寸 HUD
                                  if (_resizing)
                                    Center(
                                      child: IgnorePointer(
                                        child: DecoratedBox(
                                          decoration: BoxDecoration(
                                            color: PosseColors.scrimHeavy,
                                            borderRadius: BorderRadius.circular(
                                              Rd.button,
                                            ),
                                          ),
                                          child: Padding(
                                            padding: const EdgeInsets.symmetric(
                                              horizontal: 8,
                                              vertical: 4,
                                            ),
                                            child: Text(
                                              '${rect.width.round()} × ${rect.height.round()}',
                                              style: TextStyle(
                                                fontSize: Fs.small,
                                                fontWeight: Fw.bold,
                                                color: DeskColors.onPicture,
                                              ),
                                            ),
                                          ),
                                        ),
                                      ),
                                    ),
                                  // 右下角 2D 自由缩放抓手
                                  Positioned(
                                    right: 0,
                                    bottom: 0,
                                    child: GestureDetector(
                                      key: const Key(
                                        'terminal-desk-pip-resize',
                                      ),
                                      behavior: HitTestBehavior.opaque,
                                      onPanStart: (_) => _startResize(bounds),
                                      onPanUpdate: (d) =>
                                          _updateResize(d.delta, bounds),
                                      onPanEnd: (_) => _endResize(bounds),
                                      onPanCancel: () => _endResize(bounds),
                                      child: SizedBox(
                                        width: 24,
                                        height: 24,
                                        child: Align(
                                          alignment: Alignment.bottomRight,
                                          child: Padding(
                                            padding: const EdgeInsets.all(4),
                                            child: CustomPaint(
                                              size: const Size.square(10),
                                              painter: _ResizeGripPainter(
                                                color: _resizing
                                                    ? c.sky
                                                    : DeskColors.onPicture,
                                              ),
                                            ),
                                          ),
                                        ),
                                      ),
                                    ),
                                  ),
                                ],
                              );
                            },
                          ),
                        ),
                      ],
                    ),
                  ),
                ),
              ],
            );
          },
        );
      },
    );
  }
}

class _PipSurface extends StatelessWidget {
  const _PipSurface({required this.controller});

  final DeskPipController controller;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final tex = controller.textureId;
    if ((controller.up || controller.showingFrozenFrame) && tex != null) {
      final aspect = (controller.stats.width > 0 && controller.stats.height > 0)
          ? controller.stats.width / controller.stats.height
          : 16.0 / 9.0;
      return ColoredBox(
        color: DeskColors.letterbox,
        child: LayoutBuilder(
          builder: (context, box) {
            final fit = fitContain(box.maxWidth, box.maxHeight, aspect);
            return Stack(
              children: [
                Positioned(
                  left: fit.left,
                  top: fit.top,
                  width: fit.width,
                  height: fit.height,
                  child: controller.stats.view
                      ? const DeskSurfaceView()
                      : Texture(textureId: tex),
                ),
                if (controller.resumingSlow)
                  Align(
                    alignment: Alignment.topCenter,
                    child: Padding(
                      padding: const EdgeInsets.only(top: 6),
                      child: DecoratedBox(
                        decoration: BoxDecoration(
                          color: DeskColors.picture.withValues(alpha: 0.72),
                          borderRadius: BorderRadius.circular(Rd.pill),
                        ),
                        child: Padding(
                          padding: const EdgeInsets.symmetric(
                            horizontal: 8,
                            vertical: 4,
                          ),
                          child: Text(
                            l.deskReconnecting,
                            style: const TextStyle(
                              fontSize: Fs.tiny,
                              color: DeskColors.onPicture,
                            ),
                          ),
                        ),
                      ),
                    ),
                  ),
              ],
            );
          },
        ),
      );
    }
    if (controller.errorCode != null) {
      return ColoredBox(
        color: DeskColors.picture,
        child: Center(
          child: Padding(
            padding: const EdgeInsets.all(10),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                ReiconView(Reicons.desktopOff, size: Ic.medium, color: c.muted),
                const SizedBox(height: 6),
                Text(
                  l.deskPipUnavailable,
                  textAlign: TextAlign.center,
                  style: TextStyle(
                    fontSize: Fs.small,
                    color: DeskColors.onPicture,
                  ),
                ),
                const SizedBox(height: 8),
                TextButton(
                  onPressed: () {
                    unawaited(
                      controller.close().then((_) => controller.open()),
                    );
                  },
                  child: Text(
                    l.deskPipRetry,
                    style: TextStyle(fontSize: Fs.small, color: c.accent),
                  ),
                ),
              ],
            ),
          ),
        ),
      );
    }
    return ColoredBox(
      color: DeskColors.picture,
      child: Center(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            SizedBox(
              width: 16,
              height: 16,
              child: CircularProgressIndicator(strokeWidth: 2, color: c.accent),
            ),
            const SizedBox(height: 8),
            Text(
              l.deskPipConnecting,
              style: TextStyle(fontSize: Fs.small, color: DeskColors.onPicture),
            ),
          ],
        ),
      ),
    );
  }
}

/// 全局根层浮窗位于 [Navigator] 之上时无 [Overlay]，降级跳过 [Tooltip] 保留 [Semantics]。
Widget _maybeTooltip(BuildContext context, String message, Widget child) {
  if (Overlay.maybeOf(context) == null) return child;
  return Tooltip(message: message, child: child);
}

class _PipIconButton extends StatelessWidget {
  const _PipIconButton({
    required this.buttonKey,
    required this.icon,
    required this.tooltip,
    required this.onTap,
    this.active = false,
  });

  final Key buttonKey;
  final ReiconData icon;
  final String tooltip;
  final VoidCallback onTap;
  final bool active;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return _maybeTooltip(
      context,
      tooltip,
      Semantics(
        button: true,
        label: tooltip,
        child: InkWell(
          key: buttonKey,
          borderRadius: BorderRadius.circular(Rd.small),
          onTap: onTap,
          child: ConstrainedBox(
            constraints: const BoxConstraints(minWidth: 28, minHeight: 28),
            child: DecoratedBox(
              decoration: BoxDecoration(
                color: active ? c.tint : null,
                borderRadius: BorderRadius.circular(Rd.small),
              ),
              child: Padding(
                padding: const EdgeInsets.all(6),
                child: Center(
                  child: ReiconView(
                    icon,
                    size: Ic.inline,
                    color: active ? c.accent : c.muted,
                  ),
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class _PipShieldBadge extends StatelessWidget {
  const _PipShieldBadge({
    required this.shielded,
    required this.supported,
    required this.busy,
    required this.onTap,
  });

  final bool shielded;
  final bool supported;
  final bool busy;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final interactive = supported && onTap != null;
    final pill = Padding(
      // 外扩 4pt 透明热区，使视觉胶囊对齐右上 6pt 边距的同时更易单手点中
      padding: const EdgeInsets.all(4),
      child: AnimatedOpacity(
        opacity: busy ? 0.45 : 1,
        duration: const Duration(milliseconds: 140),
        child: DecoratedBox(
          decoration: BoxDecoration(
            color: PosseColors.scrimHeavy,
            borderRadius: BorderRadius.circular(Rd.pill),
          ),
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
            child: Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                ReiconView(
                  shielded ? Reicons.shieldCheck : Reicons.shieldOff,
                  size: Ic.glyph,
                  color: shielded ? c.accent : DeskColors.onPicture,
                ),
                if (shielded) ...[
                  const SizedBox(width: 4),
                  Text(
                    l.deskShieldBadge,
                    maxLines: 1,
                    softWrap: false,
                    style: TextStyle(
                      fontSize: Fs.tiny,
                      fontWeight: Fw.medium,
                      color: c.accent,
                    ),
                  ),
                ],
              ],
            ),
          ),
        ),
      ),
    );
    final badge = Semantics(
      container: true,
      button: interactive,
      label: l.deskShieldTitle,
      value: shielded ? l.deskShieldEnabledNote : l.deskShieldDisabledNote,
      excludeSemantics: true,
      child: interactive
          ? GestureDetector(
              key: const Key('terminal-desk-pip-shield'),
              behavior: HitTestBehavior.opaque,
              // 切换进行中吞掉连点，避免透传到底层触控板或观看态拖动
              onTap: busy ? () {} : onTap,
              child: pill,
            )
          : IgnorePointer(
              key: const Key('terminal-desk-pip-shield'),
              child: pill,
            ),
    );
    return _maybeTooltip(
      context,
      shielded ? l.deskShieldEnabledNote : l.deskShieldTitle,
      badge,
    );
  }
}

class _PipLockPill extends StatelessWidget {
  const _PipLockPill({
    required this.maxWidth,
    required this.showLabel,
    required this.passwordSaved,
    required this.unlocking,
    required this.onUnlockSaved,
    required this.onAskPassword,
  });

  final double maxWidth;
  final bool showLabel;
  final bool passwordSaved;
  final bool unlocking;
  final VoidCallback onUnlockSaved;
  final VoidCallback onAskPassword;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final buttonStyle = FilledButton.styleFrom(
      minimumSize: const Size(0, 28),
      padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 4),
      tapTargetSize: MaterialTapTargetSize.shrinkWrap,
      shape: const StadiumBorder(),
      textStyle: const TextStyle(fontSize: Fs.small, fontWeight: Fw.medium),
    );
    return GestureDetector(
      behavior: HitTestBehavior.opaque,
      // 吞掉胶囊区域点击命中，避免透传到底层触控板或观看态拖动
      onTap: () {},
      child: ConstrainedBox(
        constraints: BoxConstraints(maxWidth: maxWidth),
        child: FittedBox(
          fit: BoxFit.scaleDown,
          child: Semantics(
            container: true,
            label: showLabel ? null : l.deskMacLocked,
            child: Material(
              key: const Key('terminal-desk-pip-locked'),
              color: c.glass,
              shape: StadiumBorder(side: BorderSide(color: c.line)),
              clipBehavior: Clip.antiAlias,
              child: Padding(
                padding: const EdgeInsets.fromLTRB(10, 4, 4, 4),
                child: Row(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    ReiconView(Reicons.lock, size: Ic.small, color: c.muted),
                    if (showLabel) ...[
                      const SizedBox(width: 6),
                      Text(
                        l.deskMacLocked,
                        maxLines: 1,
                        softWrap: false,
                        style: TextStyle(fontSize: Fs.small, color: c.text),
                      ),
                    ],
                    const SizedBox(width: 6),
                    if (passwordSaved) ...[
                      _maybeTooltip(
                        context,
                        l.deskChangePasswordTip,
                        Semantics(
                          button: true,
                          enabled: !unlocking,
                          label: l.deskChangePasswordTip,
                          child: InkWell(
                            key: const Key('terminal-desk-pip-unlock-edit'),
                            borderRadius: BorderRadius.circular(Rd.pill),
                            onTap: unlocking ? null : onAskPassword,
                            child: ConstrainedBox(
                              constraints: const BoxConstraints(
                                minWidth: 28,
                                minHeight: 28,
                              ),
                              child: Center(
                                child: Opacity(
                                  opacity: unlocking ? 0.45 : 1,
                                  child: ReiconView(
                                    Reicons.key,
                                    size: Ic.inline,
                                    color: c.muted,
                                  ),
                                ),
                              ),
                            ),
                          ),
                        ),
                      ),
                      const SizedBox(width: 4),
                      FilledButton(
                        key: const Key('terminal-desk-pip-unlock'),
                        style: buttonStyle,
                        onPressed: unlocking ? null : onUnlockSaved,
                        child: Text(unlocking ? l.deskUnlocking : l.deskUnlock),
                      ),
                    ] else
                      FilledButton(
                        key: const Key('terminal-desk-pip-unlock'),
                        style: buttonStyle,
                        onPressed: unlocking ? null : onAskPassword,
                        child: Text(
                          unlocking ? l.deskUnlocking : l.deskEnterPassword,
                        ),
                      ),
                  ],
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class _EdgeDockTab extends StatelessWidget {
  const _EdgeDockTab({
    required this.left,
    this.shielded = false,
    this.locked = false,
    required this.onTap,
  });

  final bool left;
  final bool shielded;
  final bool locked;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final radius = left
        ? const BorderRadius.only(
            topRight: Radius.circular(Rd.card),
            bottomRight: Radius.circular(Rd.card),
          )
        : const BorderRadius.only(
            topLeft: Radius.circular(Rd.card),
            bottomLeft: Radius.circular(Rd.card),
          );
    final statusParts = <String>[
      if (locked) l.deskMacLocked,
      if (shielded) l.deskShieldBadge,
    ];
    final tooltipText = statusParts.isEmpty
        ? l.deskPipTitleDesktop
        : '${l.deskPipTitleDesktop} · ${statusParts.join(' · ')}';
    final semanticValueParts = <String>[
      if (locked) l.deskMacLocked,
      if (shielded) l.deskShieldEnabledNote,
    ];
    return _maybeTooltip(
      context,
      tooltipText,
      Semantics(
        container: true,
        button: true,
        label: l.deskPipTitleDesktop,
        value: semanticValueParts.isEmpty
            ? null
            : semanticValueParts.join(' · '),
        child: Material(
          key: const Key('terminal-desk-pip-edge'),
          color: c.accent,
          elevation: 6,
          shadowColor: c.shadow,
          borderRadius: radius,
          clipBehavior: Clip.antiAlias,
          child: InkWell(
            onTap: onTap,
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 10),
              child: Column(
                mainAxisSize: MainAxisSize.min,
                children: [
                  ReiconView(Reicons.window, size: Ic.inline, color: c.card),
                  if (locked) ...[
                    const SizedBox(height: 4),
                    ReiconView(
                      key: const Key('terminal-desk-pip-edge-lock'),
                      Reicons.lock,
                      size: Ic.glyph,
                      color: c.card,
                    ),
                  ],
                  if (shielded) ...[
                    const SizedBox(height: 4),
                    ReiconView(
                      key: const Key('terminal-desk-pip-edge-shield'),
                      Reicons.shieldCheck,
                      size: Ic.glyph,
                      color: c.card,
                    ),
                  ],
                  const SizedBox(height: 4),
                  ReiconView(
                    left ? Reicons.chevronRight : Reicons.chevronLeft,
                    size: Ic.inline,
                    color: c.card,
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class _ResizeGripPainter extends CustomPainter {
  const _ResizeGripPainter({required this.color});

  final Color color;

  @override
  void paint(Canvas canvas, Size size) {
    final p = Paint()
      ..color = color
      ..strokeWidth = 2
      ..style = PaintingStyle.stroke
      ..strokeCap = StrokeCap.round;
    final path = Path()
      ..moveTo(size.width, 2)
      ..lineTo(size.width, size.height)
      ..lineTo(2, size.height);
    canvas.drawPath(path, p);
  }

  @override
  bool shouldRepaint(_ResizeGripPainter old) => old.color != color;
}
