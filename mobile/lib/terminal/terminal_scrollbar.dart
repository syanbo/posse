import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../ui/theme.dart';

/// 终端滚动条的滑块几何状态（纯数值，供绘制与单测共用）。
class ScrollbarThumb {
  const ScrollbarThumb({
    required this.top,
    required this.height,
    required this.progress,
    required this.atBottom,
  });

  final double top;
  final double height;

  /// 当前位置比例：0.0 在回滚最顶，1.0 在最新底部。
  final double progress;
  final bool atBottom;
}

/// 根据滚动位置和轨道高度计算滑块位置；备用屏幕（无限边界）或无回滚历史时返回 null。
ScrollbarThumb? computeScrollbarThumb({
  required double pixels,
  required double minExtent,
  required double maxExtent,
  required double viewportDimension,
  required double trackHeight,
  double minThumbHeight = 32.0,
}) {
  if (!minExtent.isFinite || !maxExtent.isFinite) return null;
  if (trackHeight <= 0 || viewportDimension <= 0) return null;
  final span = maxExtent - minExtent;
  if (span <= 1.0) return null;

  final total = span + viewportDimension;
  final minH = math.min(minThumbHeight, trackHeight);
  final height = ((viewportDimension / total) * trackHeight).clamp(
    minH,
    trackHeight,
  );
  final progress = ((pixels - minExtent) / span).clamp(0.0, 1.0);
  final travel = math.max(0.0, trackHeight - height);
  return ScrollbarThumb(
    top: travel * progress,
    height: height,
    progress: progress,
    atBottom: (maxExtent - pixels) <= 1.0,
  );
}

/// 把滑块顶部位置线性反算回 [ScrollPosition.pixels]。
double scrollbarPixelsForThumbTop({
  required double thumbTop,
  required double thumbHeight,
  required double trackHeight,
  required double minExtent,
  required double maxExtent,
}) {
  final travel = trackHeight - thumbHeight;
  if (travel <= 0 || !minExtent.isFinite || !maxExtent.isFinite) {
    return maxExtent.isFinite ? maxExtent : 0.0;
  }
  final ratio = (thumbTop / travel).clamp(0.0, 1.0);
  return minExtent + (maxExtent - minExtent) * ratio;
}

/// 终端右侧叠加滚动条（不依赖 flterm，可独立做组件测试）：
/// - 备用屏幕或无回滚历史时完全隐藏；
/// - 贴底静止时隐藏，不打扰日常输入与流式输出；
/// - 向上翻看历史时滑块保持轻度可见，随时一眼看出上方余量并可按住滑块快拖定位。
class TerminalScrollbar extends StatefulWidget {
  const TerminalScrollbar({
    super.key,
    required this.controller,
    required this.color,
    this.metricsListenable,
    this.isDisabled,
  });

  final ScrollController controller;

  /// 一般传当前终端前景色，自动适配深浅主题与电脑配色。
  final Color color;

  /// 输出增长或切换备用屏时同步刷新滑块长度（例如 TerminalController）。
  final Listenable? metricsListenable;

  /// 选区拖动期间返回 true，让出右侧手势避免和选区把手冲突。
  final bool Function()? isDisabled;

  @override
  State<TerminalScrollbar> createState() => _TerminalScrollbarState();
}

class _TerminalScrollbarState extends State<TerminalScrollbar> {
  static const _idleDelay = Duration(milliseconds: 1200);
  static const _trackInset = 6.0;
  static const _hitWidth = 24.0;
  static const _thumbWidth = 4.0;
  static const _dragThumbWidth = 6.0;

  Timer? _fadeTimer;
  var _active = false;
  var _dragging = false;
  var _lastAtBottom = true;
  double? _dragGrabOffset;
  int _edgeHaptic = 0; // -1 顶，1 底，0 中间

  @override
  void initState() {
    super.initState();
    widget.controller.addListener(_onScroll);
    widget.metricsListenable?.addListener(_onMetrics);
  }

  @override
  void didUpdateWidget(TerminalScrollbar oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.controller != widget.controller) {
      oldWidget.controller.removeListener(_onScroll);
      widget.controller.addListener(_onScroll);
    }
    if (oldWidget.metricsListenable != widget.metricsListenable) {
      oldWidget.metricsListenable?.removeListener(_onMetrics);
      widget.metricsListenable?.addListener(_onMetrics);
    }
  }

  @override
  void dispose() {
    _fadeTimer?.cancel();
    widget.controller.removeListener(_onScroll);
    widget.metricsListenable?.removeListener(_onMetrics);
    super.dispose();
  }

  ScrollPosition? get _position {
    if (!widget.controller.hasClients) return null;
    final pos = widget.controller.position;
    if (!pos.hasPixels || !pos.hasContentDimensions) return null;
    return pos;
  }

  ScrollbarThumb? _thumbFor(double trackHeight) {
    final pos = _position;
    if (pos == null) return null;
    return computeScrollbarThumb(
      pixels: pos.pixels,
      minExtent: pos.minScrollExtent,
      maxExtent: pos.maxScrollExtent,
      viewportDimension: pos.viewportDimension,
      trackHeight: trackHeight,
    );
  }

  void _armFade() {
    _fadeTimer?.cancel();
    _fadeTimer = Timer(_idleDelay, () {
      if (!mounted || _dragging) return;
      if (_active) setState(() => _active = false);
    });
  }

  void _onScroll() {
    if (!mounted) return;
    final pos = _position;
    if (pos == null ||
        !pos.minScrollExtent.isFinite ||
        !pos.maxScrollExtent.isFinite ||
        pos.maxScrollExtent - pos.minScrollExtent <= 1.0) {
      _lastAtBottom = true;
      if (_active) setState(() => _active = false);
      return;
    }
    final atBottom = (pos.maxScrollExtent - pos.pixels) <= 1.0;
    final stayedAtBottom = _lastAtBottom && atBottom;
    _lastAtBottom = atBottom;
    if (!stayedAtBottom) {
      _active = true;
      _armFade();
    }
    setState(() {});
  }

  void _onMetrics() {
    if (!mounted) return;
    setState(() {});
  }

  void _jumpByLocalY(double localY, double trackHeight) {
    final pos = _position;
    if (pos == null) return;
    final thumb = _thumbFor(trackHeight);
    if (thumb == null) return;
    final grab = _dragGrabOffset ?? (thumb.height / 2);
    final thumbTop = (localY - _trackInset - grab)
        .clamp(0.0, math.max(0.0, trackHeight - thumb.height))
        .toDouble();
    final target = scrollbarPixelsForThumbTop(
      thumbTop: thumbTop,
      thumbHeight: thumb.height,
      trackHeight: trackHeight,
      minExtent: pos.minScrollExtent,
      maxExtent: pos.maxScrollExtent,
    );
    final edge = target <= pos.minScrollExtent + 0.5
        ? -1
        : (target >= pos.maxScrollExtent - 0.5 ? 1 : 0);
    if (edge != 0 && edge != _edgeHaptic) {
      unawaited(HapticFeedback.selectionClick());
    }
    _edgeHaptic = edge;
    if ((target - pos.pixels).abs() > 0.5) {
      widget.controller.jumpTo(target);
    }
  }

  void _onDragStart(DragStartDetails details, double trackHeight) {
    final thumb = _thumbFor(trackHeight);
    if (thumb == null) return;
    _fadeTimer?.cancel();
    final yInTrack = details.localPosition.dy - _trackInset;
    // 点在滑块上保持相对抓点，不跳动；点在轨道空白处直接把滑块中心挪到手指位置。
    if (yInTrack >= thumb.top && yInTrack <= thumb.top + thumb.height) {
      _dragGrabOffset = yInTrack - thumb.top;
    } else {
      _dragGrabOffset = thumb.height / 2;
    }
    _edgeHaptic = 0;
    setState(() {
      _dragging = true;
      _active = true;
    });
    _jumpByLocalY(details.localPosition.dy, trackHeight);
  }

  void _onDragUpdate(DragUpdateDetails details, double trackHeight) {
    if (!_dragging) return;
    _jumpByLocalY(details.localPosition.dy, trackHeight);
  }

  void _onDragEnd() {
    if (!_dragging) return;
    _dragGrabOffset = null;
    _edgeHaptic = 0;
    setState(() => _dragging = false);
    _armFade();
  }

  @override
  Widget build(BuildContext context) {
    final disabled = widget.isDisabled?.call() ?? false;
    final reduced = reduceMotionOf(context);
    return LayoutBuilder(
      builder: (context, constraints) {
        final trackHeight = math.max(
          0.0,
          constraints.maxHeight - _trackInset * 2,
        );
        final thumb = disabled ? null : _thumbFor(trackHeight);
        final visible =
            thumb != null && (_dragging || _active || !thumb.atBottom);
        final opacity = !visible
            ? 0.0
            : _dragging
            ? 1.0
            : _active
            ? 0.9
            : 0.45;
        final width = _dragging ? _dragThumbWidth : _thumbWidth;
        final thumbColor = widget.color.withValues(
          alpha: _dragging ? 0.72 : 0.46,
        );
        final trackColor = widget.color.withValues(alpha: 0.12);

        return SizedBox(
          width: _hitWidth,
          height: constraints.maxHeight,
          child: IgnorePointer(
            ignoring: !visible,
            child: GestureDetector(
              key: const Key('terminal-scrollbar'),
              behavior: HitTestBehavior.translucent,
              onVerticalDragStart: (d) => _onDragStart(d, trackHeight),
              onVerticalDragUpdate: (d) => _onDragUpdate(d, trackHeight),
              onVerticalDragEnd: (_) => _onDragEnd(),
              onVerticalDragCancel: _onDragEnd,
              child: AnimatedOpacity(
                opacity: opacity,
                duration: reduced
                    ? Duration.zero
                    : const Duration(milliseconds: 180),
                child: thumb == null
                    ? const SizedBox.shrink()
                    : Stack(
                        children: [
                          if (_dragging)
                            Positioned(
                              top: _trackInset,
                              bottom: _trackInset,
                              right: 2,
                              child: Container(
                                width: _dragThumbWidth,
                                decoration: BoxDecoration(
                                  color: trackColor,
                                  borderRadius: BorderRadius.circular(Rd.pill),
                                ),
                              ),
                            ),
                          Positioned(
                            top: _trackInset + thumb.top,
                            right: 2,
                            child: AnimatedContainer(
                              key: const Key('terminal-scrollbar-thumb'),
                              duration: reduced
                                  ? Duration.zero
                                  : const Duration(milliseconds: 120),
                              width: width,
                              height: thumb.height,
                              decoration: BoxDecoration(
                                color: thumbColor,
                                borderRadius: BorderRadius.circular(Rd.pill),
                              ),
                            ),
                          ),
                        ],
                      ),
              ),
            ),
          ),
        );
      },
    );
  }
}
