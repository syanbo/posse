import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../l10n/l10n.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import 'desk_page.dart' show DeskSurfaceView;
import 'pip_controller.dart';
import 'pip_geometry.dart';
import 'viewport.dart' show fitContain;

/// 将 PiP 画面区域内的本地坐标 [localPosition] 扣除 `BoxFit.contain` 留白黑边后换算为远程画面归一化坐标 `(0..1, 0..1)`。
/// 若点落在留白黑边内则返回 null（不误发远程点击）。
({Offset normalized, double fitHeight})? mapPipContentPoint({
  required Offset localPosition,
  required Size viewSize,
  required int videoWidth,
  required int videoHeight,
}) {
  if (viewSize.width <= 0 || viewSize.height <= 0) return null;
  final aspect = (videoWidth > 0 && videoHeight > 0)
      ? videoWidth / videoHeight
      : viewSize.width / viewSize.height;
  final fit = fitContain(viewSize.width, viewSize.height, aspect);
  final fitRect = Rect.fromLTWH(fit.left, fit.top, fit.width, fit.height);
  if (fit.width <= 0 || fit.height <= 0 || !fitRect.contains(localPosition)) {
    return null;
  }
  return (
    normalized: Offset(
      ((localPosition.dx - fit.left) / fit.width).clamp(0.0, 1.0),
      ((localPosition.dy - fit.top) / fit.height).clamp(0.0, 1.0),
    ),
    fitHeight: fit.height,
  );
}

/// 终端页内嵌 2D 画中画（PiP）桌面悬浮小窗：
/// - 顶栏与观看态画面区支持自由拖拽，甩向左右边缘超 32% 自动贴边收折（降为 5fps 省电）；
/// - 右下角 24pt 抓手支持 2D 任意宽高比拖拽缩放，松手防抖 280ms 同步虚拟屏比例；
/// - 观看态双击或点顶栏按钮切入直控态（直控态卸载双击竞技场以消除 300ms 点击延迟，坐标扣除黑边）；
/// - 软键盘弹出时仅做瞬态顶起避让，不污染用户持久化的偏好位置；点展开按钮无缝交接全屏 [DeskPage]。
class DeskPipOverlay extends StatefulWidget {
  const DeskPipOverlay({
    super.key,
    required this.controller,
    required this.topSafe,
    required this.bottomInset,
    this.leftSafe = 0,
    this.rightSafe = 0,
    required this.onExpandFullscreen,
  });

  final DeskPipController controller;
  final double topSafe;
  final double bottomInset;
  final double leftSafe;
  final double rightSafe;
  final VoidCallback onExpandFullscreen;

  @override
  State<DeskPipOverlay> createState() => _DeskPipOverlayState();
}

class _DeskPipOverlayState extends State<DeskPipOverlay> {
  Rect? _liveRect;
  Rect? _gestureOrigin;
  Offset _gestureAccum = Offset.zero;
  var _resizing = false;

  Rect _resolveRect(Size bounds) {
    if (_liveRect != null) return _liveRect!;
    final base =
        widget.controller.rect ??
        defaultPipRect(
          bounds,
          topSafe: widget.topSafe,
          bottomInset: widget.bottomInset,
          leftSafe: widget.leftSafe,
          rightSafe: widget.rightSafe,
        );
    // 仅做瞬态安全区/键盘避让收敛，不写回 controller.rect，键盘收起后自动回落到用户原位。
    return clampPipRect(
      base,
      bounds,
      topSafe: widget.topSafe,
      bottomInset: widget.bottomInset,
      leftSafe: widget.leftSafe,
      rightSafe: widget.rightSafe,
    );
  }

  void _startDrag(Size bounds) {
    _gestureOrigin = _resolveRect(bounds);
    _gestureAccum = Offset.zero;
    setState(() {
      _liveRect = _gestureOrigin;
    });
  }

  void _updateDrag(Offset delta, Size bounds) {
    final origin = _gestureOrigin;
    if (origin == null) return;
    _gestureAccum += delta;
    final minY = widget.topSafe + 8;
    final maxY = (bounds.height - widget.bottomInset - origin.height - 8).clamp(
      minY,
      double.infinity,
    );
    final next = Rect.fromLTWH(
      origin.left + _gestureAccum.dx,
      (origin.top + _gestureAccum.dy).clamp(minY, maxY),
      origin.width,
      origin.height,
    );
    setState(() => _liveRect = next);
  }

  void _endDrag(Size bounds) {
    final current = _liveRect;
    _gestureOrigin = null;
    if (current == null) return;
    final dock = detectPipEdgeDock(current, bounds.width);
    if (dock != null) {
      unawaited(HapticFeedback.selectionClick());
      setState(() => _liveRect = null);
      widget.controller.dockToEdge(dock);
      return;
    }
    final clamped = clampPipRect(
      current,
      bounds,
      topSafe: widget.topSafe,
      bottomInset: widget.bottomInset,
      leftSafe: widget.leftSafe,
      rightSafe: widget.rightSafe,
    );
    widget.controller.updateRect(clamped);
    setState(() => _liveRect = null);
  }

  void _startResize(Size bounds) {
    _gestureOrigin = _resolveRect(bounds);
    _gestureAccum = Offset.zero;
    setState(() {
      _resizing = true;
      _liveRect = _gestureOrigin;
    });
  }

  void _updateResize(Offset delta, Size bounds) {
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
    );
    setState(() => _liveRect = next);
  }

  void _endResize(Size bounds) {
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
        if (!ctrl.visible) return const SizedBox.shrink();
        final c = PosseColors.of(context);
        final l = context.l10n;
        return LayoutBuilder(
          builder: (context, constraints) {
            final bounds = constraints.biggest;
            if (ctrl.docked) {
              final left = ctrl.dockSide == DeskPipDockSide.left;
              return Stack(
                children: [
                  Positioned(
                    top: widget.topSafe + 32,
                    left: left ? widget.leftSafe : null,
                    right: left ? null : widget.rightSafe,
                    child: _EdgeDockTab(left: left, onTap: ctrl.undock),
                  ),
                ],
              );
            }
            final rect = _resolveRect(bounds);
            final borderColor = _resizing
                ? c.sky
                : ctrl.interactive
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
                        // 顶栏（拖拽移动 + 单手微按钮）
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
                              vertical: 4,
                            ),
                            child: Row(
                              children: [
                                Container(
                                  width: 6,
                                  height: 6,
                                  decoration: BoxDecoration(
                                    color: ctrl.up ? c.sage : c.honey,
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
                                  onTap: () =>
                                      ctrl.dockToEdge(DeskPipDockSide.right),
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
                            builder: (context, viewBox) => Stack(
                              fit: StackFit.expand,
                              children: [
                                GestureDetector(
                                  behavior: HitTestBehavior.opaque,
                                  // 直控态卸掉 onDoubleTap，避免竞技场对每次远程单击增加 300ms 延迟
                                  onDoubleTap: ctrl.interactive
                                      ? null
                                      : ctrl.toggleInteractive,
                                  onPanStart: ctrl.interactive
                                      ? null
                                      : (_) => _startDrag(bounds),
                                  onPanUpdate: ctrl.interactive
                                      ? (d) {
                                          final mapped = mapPipContentPoint(
                                            localPosition: d.localPosition,
                                            viewSize: viewBox.biggest,
                                            videoWidth: ctrl.stats.width,
                                            videoHeight: ctrl.stats.height,
                                          );
                                          if (mapped != null) {
                                            ctrl.sendScroll(
                                              mapped.normalized,
                                              d.delta,
                                              mapped.fitHeight,
                                            );
                                          }
                                        }
                                      : (d) => _updateDrag(d.delta, bounds),
                                  onPanEnd: ctrl.interactive
                                      ? null
                                      : (_) => _endDrag(bounds),
                                  onPanCancel: ctrl.interactive
                                      ? null
                                      : () => _endDrag(bounds),
                                  onTapUp: ctrl.interactive
                                      ? (d) {
                                          final mapped = mapPipContentPoint(
                                            localPosition: d.localPosition,
                                            viewSize: viewBox.biggest,
                                            videoWidth: ctrl.stats.width,
                                            videoHeight: ctrl.stats.height,
                                          );
                                          if (mapped != null) {
                                            ctrl.sendTap(mapped.normalized);
                                          }
                                        }
                                      : null,
                                  child: _PipSurface(controller: ctrl),
                                ),
                                // 左下模式小徽标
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
                                    key: const Key('terminal-desk-pip-resize'),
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
                            ),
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
    if (controller.up && tex != null) {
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
    return Tooltip(
      message: tooltip,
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
    );
  }
}

class _EdgeDockTab extends StatelessWidget {
  const _EdgeDockTab({required this.left, required this.onTap});

  final bool left;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final radius = left
        ? const BorderRadius.only(
            topRight: Radius.circular(Rd.card),
            bottomRight: Radius.circular(Rd.card),
          )
        : const BorderRadius.only(
            topLeft: Radius.circular(Rd.card),
            bottomLeft: Radius.circular(Rd.card),
          );
    return Tooltip(
      message: context.l10n.deskPipTitleDesktop,
      child: Semantics(
        button: true,
        label: context.l10n.deskPipTitleDesktop,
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
