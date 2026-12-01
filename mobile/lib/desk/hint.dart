import 'package:flutter/material.dart';

import '../l10n/l10n.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';

/// 一种手势：做什么、怎么做。
typedef DeskGestureLine = ({ReiconData icon, String action, String how});

const _tryBoxHeight = 84.0;
const _tryTargetDiameter = 36.0;
const _tryCursorDiameter = 16.0;
const _tryHitRadius = 28.0;
const _tryInitialCursor = Offset(0.22, 0.5);

/// 手势提示：第一次进看桌面时盖一层，之后从悬浮球的「手势」再打开。
/// 顶部提供对应模式的迷你练习框与可选的模式切换入口，卡片下半部手势列表与空白处点击关闭。
class DeskGestureHint extends StatefulWidget {
  const DeskGestureHint({
    super.key,
    required this.onDismiss,
    this.trackpad = false,
    this.onTrackpadChanged,
  });

  final VoidCallback onDismiss;
  final bool trackpad;

  /// 提供后在顶部显示模式切换入口，切换时不关闭引导以便即时试手感。
  final ValueChanged<bool>? onTrackpadChanged;

  static List<DeskGestureLine> trackpadLines(AppLocalizations l) => [
    (
      icon: Reicons.pointer,
      action: l.deskGestureMovePointer,
      how: l.deskGestureSlideOne,
    ),
    (
      icon: Reicons.touch,
      action: l.deskGestureClick,
      how: l.deskGestureTapAtPointer,
    ),
    (
      icon: Reicons.pointer,
      action: l.deskGestureRightClick,
      how: l.deskGestureTwoFingerTap,
    ),
    (
      icon: Reicons.openWith,
      action: l.deskGestureDrag,
      how: l.deskGestureThreeFingerDrag,
    ),
    (
      icon: Reicons.swipeVertical,
      action: l.deskGestureScroll,
      how: l.deskGestureTwoFingerDrag,
    ),
    (
      icon: Reicons.pinch,
      action: l.deskGestureZoom,
      how: l.deskGesturePinch,
    ),
  ];

  static List<DeskGestureLine> lines(AppLocalizations l) => [
    (
      icon: Reicons.touch,
      action: l.deskGestureClick,
      how: l.deskGestureTap,
    ),
    (
      icon: Reicons.pointer,
      action: l.deskGestureRightClick,
      how: l.deskGestureTwoFingerTap,
    ),
    (
      icon: Reicons.openWith,
      action: l.deskGestureDrag,
      how: l.deskGestureLongPressDrag,
    ),
    (
      icon: Reicons.hand,
      action: l.deskGesturePan,
      how: l.deskGestureZoomedDrag,
    ),
    (
      icon: Reicons.swipeVertical,
      action: l.deskGestureScroll,
      how: l.deskGestureTwoFingerDrag,
    ),
    (
      icon: Reicons.pinch,
      action: l.deskGestureZoom,
      how: l.deskGesturePinch,
    ),
  ];

  @override
  State<DeskGestureHint> createState() => _DeskGestureHintState();
}

class _DeskGestureHintState extends State<DeskGestureHint> {
  var _done = false;
  var _cursor = _tryInitialCursor;
  Offset? _padOrigin;
  var _padSlid = false;

  @override
  void didUpdateWidget(DeskGestureHint oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.trackpad != widget.trackpad) {
      _done = false;
      _cursor = _tryInitialCursor;
      _padOrigin = null;
      _padSlid = false;
    }
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    return GestureDetector(
      key: const Key('desk-gesture-hint'),
      behavior: HitTestBehavior.opaque,
      onTap: widget.onDismiss,
      child: ColoredBox(
        color: PosseColors.scrim,
        child: SafeArea(
          child: Center(
            child: SingleChildScrollView(
              padding: const EdgeInsets.symmetric(horizontal: 24, vertical: 16),
              child: ConstrainedBox(
                constraints: const BoxConstraints(maxWidth: 360),
                child: Material(
                  color: c.raised,
                  borderRadius: BorderRadius.circular(Rd.card),
                  clipBehavior: Clip.antiAlias,
                  child: Padding(
                    padding: const EdgeInsets.all(20),
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: [
                        _header(c, l),
                        const SizedBox(height: 12),
                        // 放在标题下方、手势说明列表上方，使卡片几何中心落在不拦截点击的说明行上。
                        _tryBox(c, l),
                        const SizedBox(height: 12),
                        for (final line in widget.trackpad
                            ? DeskGestureHint.trackpadLines(l)
                            : DeskGestureHint.lines(l))
                          _row(c, line),
                        const SizedBox(height: 10),
                        Text(
                          l.deskGestureDismiss,
                          style: TextStyle(fontSize: Fs.small, color: c.muted),
                        ),
                      ],
                    ),
                  ),
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }

  Widget _header(PosseColors c, AppLocalizations l) {
    final switchMode = widget.onTrackpadChanged;
    return Row(
      children: [
        Text(
          l.deskGestureTitle,
          style: TextStyle(
            fontSize: Fs.title,
            fontWeight: Fw.bold,
            color: c.text,
          ),
        ),
        const SizedBox(width: 8),
        Flexible(
          child: DecoratedBox(
            decoration: BoxDecoration(
              color: c.tint,
              borderRadius: BorderRadius.circular(Rd.pill),
            ),
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 2),
              child: Text(
                widget.trackpad ? l.deskModeTrackpad : l.deskModeDirect,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(
                  fontSize: Fs.small,
                  fontWeight: Fw.medium,
                  color: c.accent,
                ),
              ),
            ),
          ),
        ),
        if (switchMode != null) ...[
          const SizedBox(width: 8),
          Material(
            color: c.fill,
            borderRadius: BorderRadius.circular(Rd.pill),
            clipBehavior: Clip.antiAlias,
            child: InkWell(
              key: const Key('desk-gesture-switch-mode'),
              onTap: () => switchMode(!widget.trackpad),
              child: Padding(
                padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
                child: Text(
                  widget.trackpad
                      ? l.deskGestureSwitchDirect
                      : l.deskGestureSwitchTrackpad,
                  maxLines: 1,
                  style: TextStyle(
                    fontSize: Fs.tiny,
                    fontWeight: Fw.medium,
                    color: c.muted,
                  ),
                ),
              ),
            ),
          ),
        ],
      ],
    );
  }

  Widget _tryBox(PosseColors c, AppLocalizations l) {
    final bg = _done ? c.soft(c.sage) : c.fill;
    final borderColor = _done ? c.sage : c.line;
    return DecoratedBox(
      key: const Key('desk-gesture-try'),
      decoration: BoxDecoration(
        color: bg,
        borderRadius: BorderRadius.circular(Rd.input),
        border: Border.all(color: borderColor),
      ),
      child: SizedBox(
        height: _tryBoxHeight,
        child: widget.trackpad
            ? _trackpadTryBody(c, l)
            : _directTryBody(c, l),
      ),
    );
  }

  Widget _directTryBody(PosseColors c, AppLocalizations l) {
    return GestureDetector(
      behavior: HitTestBehavior.opaque,
      onTap: () {},
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
        child: Row(
          children: [
            Expanded(
              child: Text(
                _done ? l.deskGestureTryDone : l.deskGestureTryDirect,
                style: TextStyle(
                  fontSize: Fs.small,
                  fontWeight: _done ? Fw.medium : Fw.body,
                  color: _done ? c.sage : c.muted,
                ),
              ),
            ),
            const SizedBox(width: 12),
            Material(
              color: _done ? c.sage : c.tint,
              borderRadius: BorderRadius.circular(Rd.pill),
              clipBehavior: Clip.antiAlias,
              child: InkWell(
                key: const Key('desk-gesture-try-target'),
                onTap: () => setState(() => _done = true),
                child: SizedBox(
                  width: _tryTargetDiameter,
                  height: _tryTargetDiameter,
                  child: ReiconView(
                    _done ? Reicons.check : Reicons.touch,
                    size: Ic.medium,
                    color: _done ? Colors.white : c.accent,
                  ),
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }

  Widget _trackpadTryBody(PosseColors c, AppLocalizations l) {
    return LayoutBuilder(
      builder: (context, constraints) {
        final w = constraints.maxWidth;
        final h = constraints.maxHeight;
        final target = Offset(w - 32, h / 2);
        final pointer = Offset(_cursor.dx * w, _cursor.dy * h);

        return GestureDetector(
          behavior: HitTestBehavior.opaque,
          onTap: () {},
          child: Listener(
            behavior: HitTestBehavior.opaque,
            onPointerDown: (event) {
              _padOrigin = event.localPosition;
              _padSlid = false;
            },
            onPointerMove: (event) {
              if (w <= 0 || h <= 0) return;
              final origin = _padOrigin;
              if (origin != null &&
                  (event.localPosition - origin).distance > 6) {
                _padSlid = true;
              }
              setState(() {
                _cursor = Offset(
                  (_cursor.dx + event.delta.dx / w).clamp(0.08, 0.92),
                  (_cursor.dy + event.delta.dy / h).clamp(0.18, 0.82),
                );
              });
            },
            onPointerUp: (_) {
              final wasSlide = _padSlid;
              _padOrigin = null;
              _padSlid = false;
              if (wasSlide) return;
              final now = Offset(_cursor.dx * w, _cursor.dy * h);
              if ((now - target).distance <= _tryHitRadius) {
                setState(() => _done = true);
              }
            },
            child: Stack(
            fit: StackFit.expand,
            children: [
              IgnorePointer(
                child: Padding(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 12,
                    vertical: 6,
                  ),
                  child: Align(
                    alignment: Alignment.topLeft,
                    child: Text(
                      _done ? l.deskGestureTryDone : l.deskGestureTryTrackpad,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        fontSize: Fs.tiny,
                        fontWeight: _done ? Fw.medium : Fw.body,
                        color: _done ? c.sage : c.muted,
                      ),
                    ),
                  ),
                ),
              ),
              Positioned(
                left: target.dx - _tryTargetDiameter / 2,
                top: target.dy - _tryTargetDiameter / 2,
                child: IgnorePointer(
                  child: DecoratedBox(
                    key: const Key('desk-gesture-try-target'),
                    decoration: BoxDecoration(
                      shape: BoxShape.circle,
                      color: _done ? c.sage : c.tint,
                      border: Border.all(
                        color: _done ? c.sage : c.accent,
                      ),
                    ),
                    child: SizedBox(
                      width: _tryTargetDiameter,
                      height: _tryTargetDiameter,
                      child: ReiconView(
                        _done ? Reicons.check : Reicons.touch,
                        size: Ic.small,
                        color: _done ? Colors.white : c.accent,
                      ),
                    ),
                  ),
                ),
              ),
              Positioned(
                left: pointer.dx - _tryCursorDiameter / 2,
                top: pointer.dy - _tryCursorDiameter / 2,
                child: IgnorePointer(
                  child: DecoratedBox(
                    key: const Key('desk-gesture-try-cursor'),
                    decoration: BoxDecoration(
                      shape: BoxShape.circle,
                      color: c.accent.withValues(alpha: 0.25),
                      border: Border.all(color: c.accent, width: 1.5),
                    ),
                    child: const SizedBox(
                      width: _tryCursorDiameter,
                      height: _tryCursorDiameter,
                    ),
                  ),
                ),
              ),
            ],
            ),
          ),
        );
      },
    );
  }

  Widget _row(PosseColors c, DeskGestureLine line) {
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 6),
      child: Row(
        children: [
          DecoratedBox(
            decoration: BoxDecoration(
              color: c.fill,
              borderRadius: BorderRadius.circular(Rd.button),
            ),
            child: SizedBox(
              width: _tryTargetDiameter,
              height: _tryTargetDiameter,
              child: ReiconView(line.icon, size: Ic.medium, color: c.text),
            ),
          ),
          const SizedBox(width: 12),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  line.action,
                  style: TextStyle(
                    fontSize: Fs.body,
                    fontWeight: Fw.medium,
                    color: c.text,
                  ),
                ),
                const SizedBox(height: 2),
                Text(
                  line.how,
                  style: TextStyle(fontSize: Fs.small, color: c.muted),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}
