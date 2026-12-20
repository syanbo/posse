import 'dart:ui' show ImageFilter;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../l10n/l10n.dart';
import '../ui/theme.dart';
import 'terminal_micro_ux.dart';

/// 光标行尾自适应微按钮（复刻原型胶囊样式）：
/// - 24pt 轻薄毛玻璃胶囊（无硬边框），靠柔和语义底色与轻投影分层；
/// - 空闲 / 待确认态呈现鼠尾草绿 `Enter ↵`；
/// - Agent 工作中或输入态切换为陶土强调色 `Esc ⎋`。
class InlineActionPill extends StatelessWidget {
  const InlineActionPill({
    super.key,
    required this.kind,
    required this.visible,
    required this.top,
    required this.right,
    this.extraRight = 0,
    required this.onPressed,
  });

  final InlineActionKind kind;
  final bool visible;
  final double top;
  final double right;
  final double extraRight;
  final VoidCallback onPressed;

  static const height = 24.0;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final isEsc = kind == InlineActionKind.esc;
    final reduced = reduceMotionOf(context);
    final duration = reduced ? Duration.zero : const Duration(milliseconds: 160);
    final radius = BorderRadius.circular(Rd.pill);
    final fg = isEsc ? c.accent : c.sage;
    final wash = isEsc ? c.tint : c.soft(c.sage);
    final label = isEsc ? 'Esc ⎋' : 'Enter ↵';

    // 纵向使用 Positioned 零滞后锁死在光标行尾（键盘 lift 与滚动回弹零拖尾）；
    // 横向避让小幽灵的 extraRight 通过内部 AnimatedPadding 平滑过渡。
    return Positioned(
      top: top,
      right: right,
      child: AnimatedPadding(
        duration: duration,
        curve: Curves.easeOutCubic,
        padding: EdgeInsets.only(right: extraRight),
        child: IgnorePointer(
          ignoring: !visible,
          child: AnimatedOpacity(
            duration: duration,
            opacity: visible ? 1.0 : 0.0,
            child: Semantics(
              button: true,
              label: isEsc ? l.terminalInlineEsc : l.terminalInlineEnter,
              child: DecoratedBox(
                decoration: BoxDecoration(
                  borderRadius: radius,
                  boxShadow: [
                    BoxShadow(
                      color: c.shadow,
                      blurRadius: 10,
                      offset: const Offset(0, 2),
                    ),
                  ],
                ),
                child: ClipRRect(
                  borderRadius: radius,
                  child: BackdropFilter(
                    filter: ImageFilter.blur(sigmaX: 8, sigmaY: 8),
                    child: Material(
                      key: const Key('terminal-inline-action-pill'),
                      color: c.raised.withValues(alpha: 0.86),
                      borderRadius: radius,
                      child: InkWell(
                        borderRadius: radius,
                        onTap: () {
                          HapticFeedback.lightImpact();
                          onPressed();
                        },
                        child: Container(
                          height: height,
                          color: wash,
                          padding: const EdgeInsets.symmetric(horizontal: 10),
                          alignment: Alignment.center,
                          child: Text(
                            label,
                            maxLines: 1,
                            style: mono(Fs.small, color: fg).copyWith(
                              fontWeight: Fw.bold,
                            ),
                          ),
                        ),
                      ),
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
}
