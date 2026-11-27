import 'package:flutter/widgets.dart';
import 'package:flutter_svg/flutter_svg.dart';

import 'theme.dart';

export 'reicon_data.dart';

/// Reicon 图标数据：统一归一化为 24×24 透明外框、18px 图标本体、1.5px 线条粗细。
class ReiconData {
  const ReiconData(this.name, this.svg);

  final String name;
  final String svg;
}

/// 渲染 Reicon 图标。未传 [size] / [color] 时自动继承 [IconTheme]，
/// 与 `IconButton`、`FilledButton.icon`、`TextButton.icon` 等组件自然衔接。
class ReiconView extends StatelessWidget {
  const ReiconView(
    this.icon, {
    super.key,
    this.size,
    this.color,
    this.semanticLabel,
  });

  final ReiconData icon;
  final double? size;
  final Color? color;
  final String? semanticLabel;

  @override
  Widget build(BuildContext context) {
    final theme = IconTheme.of(context);
    final dim = size ?? theme.size ?? Ic.button;
    var tint = color ?? theme.color ?? PosseColors.of(context).text;
    final opacity = theme.opacity;
    if (opacity != null && opacity != 1.0) {
      tint = tint.withValues(alpha: tint.a * opacity);
    }
    // 外层 Center(widthFactor: 1, heightFactor: 1) 让 ReiconView 在 TextField.prefixIcon 等
    // 带 minWidth/minHeight 的槽位里居中保形，不被父约束强行拉大。
    return Center(
      widthFactor: 1,
      heightFactor: 1,
      child: SizedBox.square(
        dimension: dim,
        child: SvgPicture.string(
          icon.svg,
          width: dim,
          height: dim,
          theme: SvgTheme(currentColor: tint),
          semanticsLabel: semanticLabel,
        ),
      ),
    );
  }
}
