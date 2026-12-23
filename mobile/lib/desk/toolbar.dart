import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:posse_quic/posse_quic.dart' show TailscalePeerRoute;

import '../chat/latency_label.dart';
import '../l10n/l10n.dart';
import '../ui/theme.dart';
import 'chrome.dart'
    show deskBarTrack, deskFpsLabel, deskFpsValue, deskShortPathLabel;
import '../ui/reicon.dart';

const deskControlExtent = 40.0;

typedef DeskSlotDefaultPosition = Offset Function(Size size, Size childSize);

/// anchor 按未被键盘遮住前的范围保存（null 时用 [defaultPosition]），键盘只限制实际显示位置。
class DeskBarSlot extends StatefulWidget {
  const DeskBarSlot({
    super.key,
    required this.anchor,
    required this.onDragEnd,
    this.defaultPosition,
    this.bottomInset = 0,
    this.toggleAlignment,
    this.avoidBounds = const [],
    required this.child,
  });

  final ValueNotifier<Offset?> anchor;
  final VoidCallback onDragEnd;
  final DeskSlotDefaultPosition? defaultPosition;
  final double bottomInset;
  final Alignment? toggleAlignment;
  final List<Rect> avoidBounds;
  final Widget child;

  @override
  State<DeskBarSlot> createState() => _DeskBarSlotState();
}

class _DeskBarSlotState extends State<DeskBarSlot> {
  final _slot = GlobalKey();
  final _bar = GlobalKey();
  Offset? _dragAt;

  void _finishDrag() {
    if (_dragAt == null) return;
    _dragAt = null;
    widget.onDragEnd();
  }

  @override
  void dispose() {
    if (_dragAt != null) {
      _dragAt = null;
      final finish = widget.onDragEnd;
      scheduleMicrotask(finish);
    }
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return ValueListenableBuilder<Offset?>(
      valueListenable: widget.anchor,
      builder: (context, anchor, child) => CustomSingleChildLayout(
        key: _slot,
        delegate: _BarLayout(
          anchor,
          widget.defaultPosition,
          widget.bottomInset,
          widget.toggleAlignment,
          widget.avoidBounds,
        ),
        child: child,
      ),
      child: GestureDetector(
        key: _bar,
        behavior: HitTestBehavior.opaque,
        onPanStart: (_) {
          final slot = _slot.currentContext!.findRenderObject()! as RenderBox;
          final bar = _bar.currentContext!.findRenderObject()! as RenderBox;
          _dragAt = bar.localToGlobal(Offset.zero, ancestor: slot);
        },
        onPanUpdate: (details) {
          final slot = _slot.currentContext!.findRenderObject()! as RenderBox;
          final bar = _bar.currentContext!.findRenderObject()! as RenderBox;
          // 同一帧内也会收到多次移动，不能用尚未重排的 RenderBox 位置累加。
          final from = _dragAt!;
          final layout = _BarLayout(
            widget.anchor.value,
            widget.defaultPosition,
            widget.bottomInset,
            widget.toggleAlignment,
            widget.avoidBounds,
          );
          final rawAt = layout.clampToBounds(
            slot.size,
            bar.size,
            from + details.delta,
          );
          final at = layout.constrainPosition(slot.size, bar.size, rawAt);
          _dragAt = rawAt;
          widget.anchor.value = layout.anchorAfterDrag(
            slot.size,
            bar.size,
            from,
            at,
          );
        },
        onPanEnd: (_) => _finishDrag(),
        onPanCancel: _finishDrag,
        // 长按提示会赢得手势竞争，让按住后再拖失效；仍保留悬停提示和无障碍名称。
        child: TooltipTheme(
          data: TooltipTheme.of(context)
              .copyWith(triggerMode: TooltipTriggerMode.manual),
          child: widget.child,
        ),
      ),
    );
  }
}

class _BarLayout extends SingleChildLayoutDelegate {
  _BarLayout(
    this.anchor,
    this.defaultPosition,
    this.bottomInset,
    this.toggleAlignment, [
    this.avoidBounds = const [],
  ]);

  final Offset? anchor;
  final DeskSlotDefaultPosition? defaultPosition;
  final double bottomInset;
  final Alignment? toggleAlignment;
  final List<Rect> avoidBounds;

  Size _anchorSize(Size bar) =>
      toggleAlignment == null ? bar : const Size.square(deskControlExtent);

  Offset _toggleOffset(Size bar) =>
      toggleAlignment?.alongOffset(
        Offset(bar.width - deskControlExtent, bar.height - deskControlExtent),
      ) ??
      Offset.zero;

  Offset clampToBounds(Size size, Size bar, Offset position) => Offset(
    position.dx.clamp(0.0, math.max(0.0, size.width - bar.width)),
    position.dy.clamp(
      0.0,
      math.max(0.0, size.height - bar.height - bottomInset),
    ),
  );

  Offset constrainPosition(Size size, Size bar, Offset position) {
    final clamped = clampToBounds(size, bar, position);
    if (avoidBounds.isEmpty) return clamped;
    return _resolveNonOverlapping(
      size: size,
      childSize: bar,
      desired: clamped,
      placed: avoidBounds,
      constrain: (p) => clampToBounds(size, bar, p),
    );
  }

  Offset anchorAfterDrag(Size size, Size bar, Offset from, Offset at) {
    final reference = _anchorSize(bar);
    final toggle = at + _toggleOffset(bar);
    final current = anchor;
    return Offset(
      current != null && from.dx == at.dx
          ? current.dx
          : (toggle.dx / deskBarTrack(size.width, reference.width)).clamp(0, 1),
      current != null && from.dy == at.dy
          ? current.dy
          : (toggle.dy / deskBarTrack(size.height, reference.height)).clamp(
              0,
              1,
            ),
    );
  }

  @override
  BoxConstraints getConstraintsForChild(BoxConstraints constraints) =>
      BoxConstraints.loose(
        Size(
          constraints.maxWidth,
          math.max(0, constraints.maxHeight - bottomInset),
        ),
      );

  @override
  Offset getPositionForChild(Size size, Size childSize) {
    final current = anchor;
    if (current == null) {
      final raw = defaultPosition?.call(size, childSize) ?? Offset.zero;
      return constrainPosition(size, childSize, raw);
    }
    final reference = _anchorSize(childSize);
    final x = math.max(0.0, size.width - reference.width);
    final y = math.max(0.0, size.height - reference.height);
    // 以收起按钮为锚点，有足够空间时展开和收起都留在手指下。
    return constrainPosition(
      size,
      childSize,
      Offset(current.dx * x, current.dy * y) - _toggleOffset(childSize),
    );
  }

  @override
  bool shouldRelayout(_BarLayout oldDelegate) =>
      anchor != oldDelegate.anchor ||
      defaultPosition != oldDelegate.defaultPosition ||
      bottomInset != oldDelegate.bottomInset ||
      toggleAlignment != oldDelegate.toggleAlignment ||
      !listEquals(avoidBounds, oldDelegate.avoidBounds);
}

/// 一个可拖动浮动控件的规格，供 [DeskFloatingLayer] 统一排布并避免互相遮挡。
class DeskFloatingItem {
  const DeskFloatingItem({
    required this.id,
    required this.anchor,
    required this.onDragEnd,
    required this.defaultPosition,
    required this.child,
    this.toggleAlignment,
  });

  final Object id;
  final ValueNotifier<Offset?> anchor;
  final VoidCallback onDragEnd;
  final DeskSlotDefaultPosition defaultPosition;
  final Alignment? toggleAlignment;
  final Widget child;
}

/// 共同排布多个可拖动浮动控件：在拖放、重开、键盘挤压、折痕避让或状态胶囊变宽时自动避开重叠，
/// 确保每个控件都保持可点击。空白区域不拦截手势，触摸照常透传给下层桌面画面。
class DeskFloatingLayer extends StatefulWidget {
  const DeskFloatingLayer({
    super.key,
    required this.items,
    this.bottomInset = 0,
    this.avoidBounds = const [],
    this.layoutKey,
  });

  final List<DeskFloatingItem> items;
  final double bottomInset;
  final List<Rect> avoidBounds;

  /// `defaultPosition` 依赖的外部布局签名（如安全区 `viewPadding` 与顶栏偏移），
  /// 供 `_FloatingLayout.shouldRelayout` 在横屏 180° 翻转等安全区变更时准确触发重排。
  final Object? layoutKey;

  @override
  State<DeskFloatingLayer> createState() => _DeskFloatingLayerState();
}

class _DeskFloatingLayerState extends State<DeskFloatingLayer> {
  final _layerKey = GlobalKey();
  final _itemKeys = <Object, GlobalKey>{};
  final _dragAt = <Object, Offset>{};
  final _dragEnd = <Object, VoidCallback>{};

  GlobalKey _keyOf(Object id) => _itemKeys.putIfAbsent(id, GlobalKey.new);

  void _finishDrag(Object id) {
    final end = _dragEnd.remove(id);
    if (_dragAt.remove(id) == null) return;
    end?.call();
  }

  @override
  void dispose() {
    if (_dragAt.isNotEmpty) {
      final pending = List<VoidCallback>.from(_dragEnd.values);
      _dragAt.clear();
      _dragEnd.clear();
      for (final finish in pending) {
        scheduleMicrotask(finish);
      }
    }
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final listenable = Listenable.merge([
      for (final item in widget.items) item.anchor,
    ]);
    return ListenableBuilder(
      listenable: listenable,
      builder: (context, _) => CustomMultiChildLayout(
        key: _layerKey,
        delegate: _FloatingLayout(
          widget.items,
          widget.bottomInset,
          widget.avoidBounds,
          widget.layoutKey,
        ),
        children: [
          for (final item in widget.items)
            LayoutId(
              id: item.id,
              child: RepaintBoundary(
                child: GestureDetector(
                  key: _keyOf(item.id),
                  behavior: HitTestBehavior.opaque,
                  onPanStart: (_) {
                    final layer =
                        _layerKey.currentContext!.findRenderObject()!
                            as RenderBox;
                    final box =
                        _keyOf(item.id).currentContext!.findRenderObject()!
                            as RenderBox;
                    _dragAt[item.id] = box.localToGlobal(
                      Offset.zero,
                      ancestor: layer,
                    );
                    _dragEnd[item.id] = item.onDragEnd;
                  },
                  onPanUpdate: (details) {
                    final layer =
                        _layerKey.currentContext!.findRenderObject()!
                            as RenderBox;
                    final box =
                        _keyOf(item.id).currentContext!.findRenderObject()!
                            as RenderBox;
                    final from = _dragAt[item.id]!;
                    final layout = _BarLayout(
                      item.anchor.value,
                      item.defaultPosition,
                      widget.bottomInset,
                      item.toggleAlignment,
                      widget.avoidBounds,
                    );
                    final rawAt = layout.clampToBounds(
                      layer.size,
                      box.size,
                      from + details.delta,
                    );
                    final at = layout.constrainPosition(
                      layer.size,
                      box.size,
                      rawAt,
                    );
                    _dragAt[item.id] = rawAt;
                    item.anchor.value = layout.anchorAfterDrag(
                      layer.size,
                      box.size,
                      from,
                      at,
                    );
                  },
                  onPanEnd: (_) => _finishDrag(item.id),
                  onPanCancel: () => _finishDrag(item.id),
                  child: TooltipTheme(
                    data: TooltipTheme.of(context)
                        .copyWith(triggerMode: TooltipTriggerMode.manual),
                    child: item.child,
                  ),
                ),
              ),
            ),
        ],
      ),
    );
  }
}

class _FloatingLayout extends MultiChildLayoutDelegate {
  _FloatingLayout(
    this.items,
    this.bottomInset, [
    List<Rect> avoidBounds = const [],
    this.layoutKey,
  ]) : avoidBounds = List.of(avoidBounds),
       _ids = [for (final item in items) item.id],
       _anchors = [for (final item in items) item.anchor.value],
       _toggleAlignments = [for (final item in items) item.toggleAlignment];

  final List<DeskFloatingItem> items;
  final double bottomInset;
  final List<Rect> avoidBounds;
  final Object? layoutKey;
  final List<Object> _ids;
  final List<Offset?> _anchors;
  final List<Alignment?> _toggleAlignments;

  @override
  void performLayout(Size size) {
    final childConstraints = BoxConstraints.loose(
      Size(size.width, math.max(0, size.height - bottomInset)),
    );
    final placed = <Rect>[...avoidBounds];
    for (final item in items) {
      final childSize = layoutChild(item.id, childConstraints);
      final single = _BarLayout(
        item.anchor.value,
        item.defaultPosition,
        bottomInset,
        item.toggleAlignment,
        avoidBounds,
      );
      final desired = single.getPositionForChild(size, childSize);
      final pos = _resolveNonOverlapping(
        size: size,
        childSize: childSize,
        desired: desired,
        placed: placed,
        constrain: (p) => single.clampToBounds(size, childSize, p),
      );
      positionChild(item.id, pos);
      placed.add(pos & childSize);
    }
  }

  @override
  bool shouldRelayout(_FloatingLayout oldDelegate) =>
      bottomInset != oldDelegate.bottomInset ||
      layoutKey != oldDelegate.layoutKey ||
      !listEquals(avoidBounds, oldDelegate.avoidBounds) ||
      !listEquals(_ids, oldDelegate._ids) ||
      !listEquals(_anchors, oldDelegate._anchors) ||
      !listEquals(_toggleAlignments, oldDelegate._toggleAlignments);
}

Offset _resolveNonOverlapping({
  required Size size,
  required Size childSize,
  required Offset desired,
  required List<Rect> placed,
  required Offset Function(Offset) constrain,
}) {
  bool free(Offset p) {
    final rect = p & childSize;
    for (final other in placed) {
      if (rect.overlaps(other)) return false;
    }
    return true;
  }

  if (free(desired)) return desired;
  final candidates = <Offset>[];
  void addAround(Rect r, Offset ref) {
    candidates.addAll([
      constrain(Offset(r.left - childSize.width, ref.dy)),
      constrain(Offset(r.right, ref.dy)),
      constrain(Offset(ref.dx, r.top - childSize.height)),
      constrain(Offset(ref.dx, r.bottom)),
      constrain(Offset(r.left - childSize.width, r.top)),
      constrain(Offset(r.right, r.top)),
      constrain(Offset(r.left, r.top - childSize.height)),
      constrain(Offset(r.left, r.bottom)),
    ]);
  }

  for (final r in placed) {
    addAround(r, desired);
  }
  // 多个控件或折痕挤在一起时，从第一轮贴边位置再外扩一步，确保都能错开。
  final firstWave = List<Offset>.from(candidates);
  for (final c in firstWave) {
    for (final r in placed) {
      addAround(r, c);
    }
  }
  Offset? best;
  var bestDist = double.infinity;
  for (final c in candidates) {
    if (!free(c)) continue;
    final d = (c - desired).distanceSquared;
    if (d < bestDist) {
      bestDist = d;
      best = c;
    }
  }
  return best ?? desired;
}

class DeskBackButton extends StatelessWidget {
  const DeskBackButton({
    super.key,
    required this.onBack,
    this.onLongPress,
    this.shrinkToPip = false,
  });

  final VoidCallback onBack;
  final VoidCallback? onLongPress;
  final bool shrinkToPip;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    return Material(
      color: c.glass,
      borderRadius: BorderRadius.circular(Rd.pill),
      clipBehavior: Clip.antiAlias,
      child: _DeskButton(
        buttonKey: const Key('desk-toolbar-back'),
        icon: Reicons.chevronDown,
        tooltip: shrinkToPip ? l.deskShrinkToPip : l.deskBack,
        onTap: onBack,
        onLongPress: onLongPress,
      ),
    );
  }
}

class DeskStatusPill extends StatefulWidget {
  const DeskStatusPill({
    super.key,
    required this.latency,
    required this.unresponsive,
    required this.reconnecting,
    required this.detailsOpen,
    required this.onTap,
    this.fps = -1,
    this.video = false,
    this.still = false,
    this.path,
    this.peerRoute,
    this.shielded = false,
    this.shieldSupported = false,
    this.shieldBusy = false,
    this.onShieldTap,
  });

  final Duration? latency;
  final bool unresponsive;
  final bool reconnecting;
  final bool detailsOpen;
  final VoidCallback onTap;
  final double fps;
  final bool video;
  final bool still;
  final String? path;
  final TailscalePeerRoute? peerRoute;
  final bool shielded;
  final bool shieldSupported;
  final bool shieldBusy;
  final VoidCallback? onShieldTap;

  @override
  State<DeskStatusPill> createState() => _DeskStatusPillState();
}

class _DeskStatusPillState extends State<DeskStatusPill> {
  static const _routeRevertDelay = Duration(seconds: 3);
  bool _showRoute = false;
  Timer? _revertTimer;

  @override
  void didUpdateWidget(DeskStatusPill oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (widget.reconnecting ||
        widget.unresponsive ||
        widget.detailsOpen ||
        widget.latency == null ||
        widget.path == null) {
      _revertTimer?.cancel();
      _revertTimer = null;
      _showRoute = false;
    }
  }

  @override
  void dispose() {
    _revertTimer?.cancel();
    super.dispose();
  }

  void _toggleRoute() {
    _revertTimer?.cancel();
    _revertTimer = null;
    if (_showRoute) {
      setState(() => _showRoute = false);
      return;
    }
    setState(() => _showRoute = true);
    _revertTimer = Timer(_routeRevertDelay, () {
      _revertTimer = null;
      if (mounted && _showRoute) {
        setState(() => _showRoute = false);
      }
    });
  }

  Widget _buildLatencyRow(
    ReiconData icon,
    Color color,
    String text, {
    bool tabular = false,
  }) {
    final baseStyle = statusLineStyle(color);
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        ReiconView(icon, size: Ic.small, color: color),
        const SizedBox(width: 4),
        Text(
          text,
          maxLines: 1,
          softWrap: false,
          style: tabular
              ? baseStyle.copyWith(
                  fontFeatures: const [FontFeature.tabularFigures()],
                )
              : baseStyle,
        ),
      ],
    );
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final latency = widget.latency;
    final unknown = latency == null && !widget.unresponsive;
    final alert = widget.reconnecting
        ? l.deskReconnecting
        : widget.unresponsive
        ? l.chatLatencyUnresponsive
        : null;
    final icon = widget.reconnecting
        ? latencyIcon(null, unresponsive: true)
        : latencyIcon(latency, unresponsive: widget.unresponsive);
    final color = widget.reconnecting
        ? c.honey
        : unknown
        ? c.faint
        : latencyColor(c, latency, unresponsive: widget.unresponsive);
    final fpsText = deskFpsValue(
      l,
      widget.fps,
      video: widget.video,
      still: widget.still,
    );
    final fpsSemantic = deskFpsLabel(
      l,
      widget.fps,
      video: widget.video,
      still: widget.still,
    );
    final shortRoute = alert == null && latency != null
        ? deskShortPathLabel(l, widget.path, peerRoute: widget.peerRoute)
        : null;
    final canToggleRoute = shortRoute != null && !widget.detailsOpen;
    final showingRoute = _showRoute && canToggleRoute;
    final showShieldSlot =
        alert == null && (widget.shielded || widget.shieldSupported);
    final shieldInteractive =
        showShieldSlot && widget.onShieldTap != null && !widget.detailsOpen;
    final maxW = MediaQuery.sizeOf(context).width * 0.65;

    final Widget leadingSlot;
    if (alert != null) {
      leadingSlot = _buildLatencyRow(icon, color, alert);
    } else if (latency == null) {
      leadingSlot = ReiconView(icon, size: Ic.small, color: color);
    } else if (!canToggleRoute) {
      leadingSlot = _buildLatencyRow(
        icon,
        color,
        '${latency.inMilliseconds}ms',
        tabular: true,
      );
    } else {
      // 不包 KeyedSubtree，点击切换时原地复用 Row 与 SvgPicture，仅更新文本避免多余重建。
      leadingSlot = GestureDetector(
        key: const Key('desk-status-route'),
        behavior: HitTestBehavior.opaque,
        onTap: _toggleRoute,
        child: Padding(
          // 扩充垂直可点区域；直接切换避免在 FittedBox + CustomMultiChildLayout 里逐帧触发布局重排造成卡顿
          padding: const EdgeInsets.symmetric(vertical: 8),
          child: _buildLatencyRow(
            icon,
            color,
            showingRoute ? shortRoute : '${latency.inMilliseconds}ms',
            tabular: !showingRoute,
          ),
        ),
      );
    }

    final semanticParts = <String>[
      if (alert != null)
        alert
      else ...[
        if (latency != null) l.chatLatencyLabel(latency.inMilliseconds),
        ?shortRoute,
        fpsSemantic,
        if (widget.shielded) l.deskShieldBadge,
      ],
    ];

    return Tooltip(
      message: l.deskConnectionDetails,
      excludeFromSemantics: true,
      child: Semantics(
        button: true,
        expanded: widget.detailsOpen,
        label: l.deskConnectionDetails,
        value: semanticParts.join(' · '),
        excludeSemantics: true,
        child: Material(
          color: widget.detailsOpen ? c.tint : c.glass,
          borderRadius: BorderRadius.circular(Rd.pill),
          clipBehavior: Clip.antiAlias,
          child: InkWell(
            key: const Key('desk-status'),
            onTap: widget.onTap,
            child: ConstrainedBox(
              constraints: BoxConstraints(
                minHeight: deskControlExtent,
                maxHeight: deskControlExtent,
                maxWidth: maxW,
              ),
              child: Padding(
                padding: const EdgeInsets.symmetric(horizontal: 12),
                child: FittedBox(
                  fit: BoxFit.scaleDown,
                  alignment: Alignment.center,
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    crossAxisAlignment: CrossAxisAlignment.center,
                    children: [
                      leadingSlot,
                      if (alert == null) ...[
                        const SizedBox(width: 8),
                        Text(
                          fpsText,
                          maxLines: 1,
                          softWrap: false,
                          style: statusLineStyle(c.muted),
                        ),
                        if (showShieldSlot) ...[
                          const SizedBox(width: 4),
                          GestureDetector(
                            key: const Key('desk-status-shield'),
                            behavior: HitTestBehavior.opaque,
                            // 切换进行中吞掉连点，避免透传到外层 InkWell 误开连接详情
                            onTap: shieldInteractive
                                ? (widget.shieldBusy
                                      ? () {}
                                      : widget.onShieldTap)
                                : null,
                            child: Padding(
                              // 适当留出左侧缓冲与垂直热区，单手点保护图标不误触中间帧率/连接详情
                              padding: const EdgeInsets.fromLTRB(4, 8, 2, 8),
                              child: AnimatedOpacity(
                                opacity: widget.shieldBusy ? 0.45 : 1,
                                duration: const Duration(milliseconds: 140),
                                child: Row(
                                  mainAxisSize: MainAxisSize.min,
                                  children: [
                                    ReiconView(
                                      widget.shielded
                                          ? Reicons.shieldCheck
                                          : Reicons.shieldOff,
                                      size: Ic.inline,
                                      color: widget.shielded
                                          ? c.accent
                                          : c.faint,
                                    ),
                                    if (widget.shielded) ...[
                                      const SizedBox(width: 4),
                                      Text(
                                        l.deskShieldBadge,
                                        maxLines: 1,
                                        softWrap: false,
                                        style: statusLineStyle(c.accent),
                                      ),
                                    ],
                                  ],
                                ),
                              ),
                            ),
                          ),
                        ],
                      ],
                    ],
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

class DeskToolbar extends StatelessWidget {
  const DeskToolbar({
    super.key,
    required this.landscape,
    this.compact = false,
    required this.expanded,
    this.toggleAlignment = Alignment.topLeft,
    required this.keyboardUp,
    required this.shortcuts,
    required this.onToggle,
    required this.onOrientation,
    required this.onKeyboard,
    required this.onShortcuts,
    required this.onSettings,
    this.onView,
    this.onCycleDisplay,
  });

  final bool landscape;

  /// 键盘上方放不下一行时临时放进顶部两端控件之间，横向滚动访问所有操作。
  final bool compact;
  final bool expanded;
  final Alignment toggleAlignment;
  final bool keyboardUp;
  final bool shortcuts;
  final VoidCallback onToggle;
  final VoidCallback onOrientation;
  final VoidCallback onKeyboard;
  final VoidCallback onShortcuts;
  final VoidCallback onSettings;

  /// 有屏幕可选或画面已放大时才显示入口。
  final VoidCallback? onView;

  /// 多块屏（含已开启的手机虚拟屏）时一键轮切下一块显示器。
  final VoidCallback? onCycleDisplay;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final toggle = Semantics(
      button: true,
      expanded: expanded,
      child: _DeskButton(
        buttonKey: const Key('desk-toolbar-toggle'),
        icon: expanded ? Reicons.close : Reicons.more,
        tooltip: expanded ? l.deskToolbarCollapse : l.deskToolbarExpand,
        onTap: onToggle,
      ),
    );
    if (!expanded) {
      return Material(
        key: const Key('desk-toolbar'),
        color: c.glass,
        borderRadius: BorderRadius.circular(Rd.pill),
        clipBehavior: Clip.antiAlias,
        child: toggle,
      );
    }
    final icons = <Widget>[
      _DeskButton(
        buttonKey: const Key('desk-toolbar-keyboard'),
        icon: keyboardUp ? Reicons.keyboardHide : Reicons.keyboard,
        tooltip: l.deskKeyboard,
        on: keyboardUp,
        onTap: onKeyboard,
      ),
      _DeskButton(
        buttonKey: const Key('desk-toolbar-shortcuts'),
        icon: Reicons.command,
        tooltip: l.deskShortcuts,
        on: shortcuts,
        onTap: onShortcuts,
      ),
      if (onView case final pick?)
        _DeskButton(
          buttonKey: const Key('desk-toolbar-view'),
          icon: Reicons.desktop,
          tooltip: l.deskViewTip,
          onTap: pick,
        ),
      if (onCycleDisplay case final cycle?)
        _DeskButton(
          buttonKey: const Key('desk-toolbar-cycle-display'),
          icon: Reicons.swapHorizontal,
          tooltip: l.deskSwitchDisplay,
          onTap: cycle,
        ),
      _DeskButton(
        buttonKey: const Key('desk-toolbar-orientation'),
        icon: landscape ? Reicons.landscape : Reicons.portrait,
        tooltip: landscape ? l.deskToPortrait : l.deskToLandscape,
        onTap: onOrientation,
      ),
      _DeskButton(
        buttonKey: const Key('desk-toolbar-settings'),
        icon: Reicons.settings,
        tooltip: l.settingsTitle,
        onTap: onSettings,
      ),
    ];
    return LayoutBuilder(
      builder: (context, constraints) {
        final extent = (icons.length + 1) * deskControlExtent;
        final horizontal =
            compact || landscape || constraints.maxHeight < extent;
        final toggleAtEnd =
            !compact &&
            (horizontal ? toggleAlignment.x : toggleAlignment.y) > 0;
        final scroll = horizontal && extent > constraints.maxWidth;
        final children = [
          if (!toggleAtEnd) toggle,
          if (scroll)
            Flexible(
              child: SingleChildScrollView(
                scrollDirection: Axis.horizontal,
                child: Row(mainAxisSize: MainAxisSize.min, children: icons),
              ),
            )
          else
            ...icons,
          if (toggleAtEnd) toggle,
        ];
        return Material(
          key: const Key('desk-toolbar'),
          color: c.glass,
          borderRadius: BorderRadius.circular(Rd.card),
          clipBehavior: Clip.antiAlias,
          child: horizontal
              ? Row(mainAxisSize: MainAxisSize.min, children: children)
              : Column(mainAxisSize: MainAxisSize.min, children: children),
        );
      },
    );
  }
}

class _DeskButton extends StatelessWidget {
  const _DeskButton({
    required this.buttonKey,
    required this.icon,
    required this.tooltip,
    required this.onTap,
    this.onLongPress,
    this.on = false,
  });

  final Key buttonKey;
  final ReiconData icon;
  final String tooltip;
  final VoidCallback onTap;
  final VoidCallback? onLongPress;
  final bool on;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return Tooltip(
      message: tooltip,
      triggerMode: onLongPress != null ? TooltipTriggerMode.manual : null,
      child: Material(
        color: Colors.transparent,
        child: InkWell(
          key: buttonKey,
          onTap: onTap,
          onLongPress: onLongPress,
          borderRadius: BorderRadius.circular(Rd.input),
          child: SizedBox(
            width: deskControlExtent,
            height: deskControlExtent,
            child: Padding(
              padding: const EdgeInsets.all(4),
              child: DecoratedBox(
                decoration: BoxDecoration(
                  color: on ? c.tint : Colors.transparent,
                  borderRadius: BorderRadius.circular(Rd.input),
                ),
                child: Center(
                  child: ReiconView(
                    icon,
                    size: Ic.medium,
                    color: on ? c.accent : c.text,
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
