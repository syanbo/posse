import 'package:flutter/material.dart';

import '../ui/reicon.dart';
import '../ui/theme.dart';

/// 侧滑露出的单个操作按钮。
class SwipeAction {
  const SwipeAction({
    required this.id,
    required this.label,
    required this.icon,
    required this.onTap,
    this.danger = false,
    this.neutral = false,
  });

  final String id;
  final String label;
  final ReiconData icon;
  final VoidCallback onTap;
  final bool danger;
  final bool neutral;
}

/// 单个操作按钮的宽度：1~2 颗时 76，3 颗及以上收紧到 68（共 204），在窄屏手机上仍留出足够前景区域。
const _actionButtonWidth = 76.0;
const _compactActionButtonWidth = 68.0;

/// 支持向左滑动露出操作按钮的列表行，由 [openKey] 保证列表内同一时间最多展开一行。
///
/// 未滑开时不构建底层按钮，避免卡片右缘亚像素渗色与多余节点开销；
/// 已展开时轻点前景只收起按钮，不误触发行本身的点击。
class SwipeActionRow extends StatefulWidget {
  const SwipeActionRow({
    super.key,
    required this.actionKey,
    required this.openKey,
    required this.actions,
    required this.child,
  });

  final String actionKey;
  final ValueNotifier<String?> openKey;
  final List<SwipeAction> actions;
  final Widget child;

  @override
  State<SwipeActionRow> createState() => _SwipeActionRowState();
}

class _SwipeActionRowState extends State<SwipeActionRow>
    with SingleTickerProviderStateMixin {
  late final AnimationController _anim = AnimationController(
    vsync: this,
    duration: const Duration(milliseconds: 220),
  );
  // 复用单一曲线实例，避免反复展开/收起向父控制器累积状态监听器。
  late final CurvedAnimation _curve = CurvedAnimation(
    parent: _anim,
    curve: Curves.easeOutCubic,
  );
  Animation<double>? _tween;
  double _offset = 0;

  double get _buttonWidth => widget.actions.length >= 3
      ? _compactActionButtonWidth
      : _actionButtonWidth;

  double get _maxExtent => widget.actions.length * _buttonWidth;

  bool get _hasActions => widget.actions.isNotEmpty;

  @override
  void initState() {
    super.initState();
    widget.openKey.addListener(_onOpenKeyChanged);
    _anim.addListener(_onTick);
  }

  @override
  void didUpdateWidget(SwipeActionRow old) {
    super.didUpdateWidget(old);
    if (old.openKey != widget.openKey) {
      old.openKey.removeListener(_onOpenKeyChanged);
      widget.openKey.addListener(_onOpenKeyChanged);
    }
    // 目标行身份改变时立刻复位，避免按压中的旧按钮把回调发给换进来的新行。
    if (old.actionKey != widget.actionKey) {
      if (_offset != 0) _jumpTo(0);
      if (widget.openKey.value == old.actionKey) {
        final stale = old.actionKey;
        final notifier = widget.openKey;
        WidgetsBinding.instance.addPostFrameCallback((_) {
          if (notifier.value == stale) notifier.value = null;
        });
      }
    }
    if (!_hasActions) {
      if (_offset != 0) _jumpTo(0);
      if (widget.openKey.value == widget.actionKey) {
        final key = widget.actionKey;
        final notifier = widget.openKey;
        WidgetsBinding.instance.addPostFrameCallback((_) {
          if (notifier.value == key) notifier.value = null;
        });
      }
      return;
    }
    // 操作数量变化（如切换固定态或断线重连）时把展开偏移夹回新范围。
    if (_offset < -_maxExtent) {
      _jumpTo(-_maxExtent);
    }
    if (widget.openKey.value != widget.actionKey && _offset < 0) {
      _animateTo(0);
    }
  }

  @override
  void dispose() {
    widget.openKey.removeListener(_onOpenKeyChanged);
    _anim.removeListener(_onTick);
    _curve.dispose();
    _anim.dispose();
    super.dispose();
  }

  void _onTick() {
    final value = _tween?.value;
    if (value != null && mounted) {
      setState(() => _offset = value);
    }
  }

  void _onOpenKeyChanged() {
    if (!mounted) return;
    if (widget.openKey.value != widget.actionKey && _offset != 0) {
      _animateTo(0);
    }
  }

  void _jumpTo(double target) {
    _anim.stop();
    _tween = null;
    if (_offset != target && mounted) {
      setState(() => _offset = target);
    }
  }

  void _animateTo(double target) {
    if ((_offset - target).abs() < 0.5) {
      _jumpTo(target);
      return;
    }
    if (reduceMotionOf(context)) {
      _jumpTo(target);
      return;
    }
    _anim.stop();
    _tween = Tween<double>(begin: _offset, end: target).animate(_curve);
    _anim.forward(from: 0);
  }

  void _close() {
    if (widget.openKey.value == widget.actionKey) {
      widget.openKey.value = null;
    }
    _animateTo(0);
  }

  void _handleDragStart(DragStartDetails details) {
    if (!_hasActions) return;
    _anim.stop();
    _tween = null;
    if (widget.openKey.value != null &&
        widget.openKey.value != widget.actionKey) {
      widget.openKey.value = null;
    }
  }

  void _handleDragUpdate(DragUpdateDetails details) {
    if (!_hasActions) return;
    final dx = details.delta.dx;
    var next = _offset + dx;
    if (next > 0) {
      next = 0;
    } else if (next < -_maxExtent) {
      // 超过按钮总宽后施加轻阻尼，松手弹回对齐。
      final over = -_maxExtent - next;
      next = -_maxExtent - over * 0.25;
    }
    if (next == _offset) return;
    setState(() => _offset = next);
    if (_offset < -0.5 && widget.openKey.value != widget.actionKey) {
      widget.openKey.value = widget.actionKey;
    }
  }

  void _handleDragEnd(DragEndDetails details) {
    if (!_hasActions) return;
    final vx = details.primaryVelocity ?? 0;
    final open = vx < -300 || (vx <= 300 && _offset <= -_maxExtent * 0.4);
    if (open) {
      widget.openKey.value = widget.actionKey;
      _animateTo(-_maxExtent);
    } else {
      _close();
    }
  }

  void _handleDragCancel() {
    if (!_hasActions) return;
    if (_offset <= -_maxExtent * 0.4) {
      widget.openKey.value = widget.actionKey;
      _animateTo(-_maxExtent);
    } else {
      _close();
    }
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final revealed = _hasActions && _offset < -0.5;
    final interactive = _hasActions && _offset <= -_maxExtent * 0.4;

    // 未侧滑时不额外铺直角 Material 或 ClipRect，让行背景与按下高亮自然贴合外层卡片/拖拽浮层的圆角。
    Widget content;
    if (!revealed) {
      content = widget.child;
    } else {
      final foreground = GestureDetector(
        behavior: HitTestBehavior.opaque,
        onTap: _close,
        child: Material(
          color: c.card,
          child: AbsorbPointer(child: widget.child),
        ),
      );
      content = ClipRect(
        child: Stack(
          children: [
            Positioned.fill(
              child: IgnorePointer(
                ignoring: !interactive,
                child: ExcludeSemantics(
                  excluding: !interactive,
                  child: Align(
                    alignment: Alignment.centerRight,
                    child: Row(
                      mainAxisSize: MainAxisSize.min,
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: [
                        for (final action in widget.actions)
                          _SwipeActionButton(
                            action: action,
                            width: _buttonWidth,
                            onPressed: () {
                              _close();
                              action.onTap();
                            },
                          ),
                      ],
                    ),
                  ),
                ),
              ),
            ),
            Transform.translate(offset: Offset(_offset, 0), child: foreground),
          ],
        ),
      );
    }

    return GestureDetector(
      behavior: HitTestBehavior.translucent,
      onHorizontalDragStart: _hasActions ? _handleDragStart : null,
      onHorizontalDragUpdate: _hasActions ? _handleDragUpdate : null,
      onHorizontalDragEnd: _hasActions ? _handleDragEnd : null,
      onHorizontalDragCancel: _hasActions ? _handleDragCancel : null,
      child: content,
    );
  }
}

class _SwipeActionButton extends StatelessWidget {
  const _SwipeActionButton({
    required this.action,
    required this.width,
    required this.onPressed,
  });

  final SwipeAction action;
  final double width;
  final VoidCallback onPressed;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final bg = action.danger
        ? c.danger
        : action.neutral
        ? c.fill
        : c.tint;
    final fg = action.danger
        ? Colors.white
        : action.neutral
        ? c.text
        : c.accent;
    return Material(
      color: bg,
      child: InkWell(
        key: ValueKey('swipe-action-${action.id}'),
        onTap: onPressed,
        child: Container(
          width: width,
          padding: const EdgeInsets.symmetric(horizontal: 6),
          alignment: Alignment.center,
          child: Column(
            mainAxisAlignment: MainAxisAlignment.center,
            children: [
              ReiconView(action.icon, size: Ic.medium, color: fg),
              const SizedBox(height: 4),
              Text(
                action.label,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(
                  fontSize: Fs.small,
                  fontWeight: Fw.medium,
                  color: fg,
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
