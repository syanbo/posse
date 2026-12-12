import 'dart:async';

import 'package:flutter/material.dart';
import 'package:posse_quic/posse_quic.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../protocol/quic_socket.dart';
import '../ui/theme.dart';
import '../ui/reicon.dart';

/// 当前连接是经中转、内置 Tailscale 还是直连，没连上时为空。
/// 会话页状态行在延迟读数后面写它：中转或 DERP 的延迟高，一眼能看出是不是线路的缘故。
String? routeLabel(
  AppLocalizations l,
  String? url, {
  TailscalePeerRoute? peerRoute,
}) {
  if (url == null) return null;
  if (isTsQuicUrl(url)) {
    if (peerRoute?.isDerp == true) return l.chatRouteTailscaleDerp;
    if (peerRoute?.isDirect == true || peerRoute?.isPeerRelay == true) {
      return l.chatRouteTailscaleDirect;
    }
    return l.chatRouteTailscale;
  }
  return isRelayQuicUrl(url) ? l.chatRouteRelay : l.chatRouteDirect;
}

/// 延迟位点击切换用的精简线路名：只区分「直连」「中转」（Tailscale 尚未探出直连/中继时回退「Tailscale」），
/// 两字短文案与毫秒读数宽度接近，切换时几乎不改变占位。
String? shortRouteLabel(
  AppLocalizations l,
  String? url, {
  TailscalePeerRoute? peerRoute,
}) {
  if (url == null) return null;
  if (isTsQuicUrl(url)) {
    if (peerRoute?.isDerp == true) return l.chatRouteRelay;
    if (peerRoute?.isDirect == true || peerRoute?.isPeerRelay == true) {
      return l.chatRouteDirect;
    }
    return l.chatRouteTailscale;
  }
  return isRelayQuicUrl(url) ? l.chatRouteRelay : l.chatRouteDirect;
}

/// 和电脑的往返时间（[PosseAppModel.latency]）：Wi-Fi 扇形信号波加毫秒数（如 `9ms`）。
/// 满格绿色，两格灰色，一格（300 ms 起，经跨境隧道连电脑时常见）琥珀色；ping 超时、期间也没收到
/// 任何请求的回复是红色断链扇形加「无响应」。还没测到时不占位置。
/// 传入 [route] 时默认仅显示毫秒数（不拖「直连/中转」尾巴），轻点即可原位切换显示精简线路名；
/// 通过 Stack 双层占位与等宽数字锁定槽位尺寸，切换过程零抖动。
class LatencyLabel extends StatefulWidget {
  const LatencyLabel({
    super.key,
    this.latency,
    this.unresponsive = false,
    this.route,
    this.alignment = AlignmentDirectional.centerEnd,
    this.gap = 10,
    this.size = Ic.small,
  });

  /// 读数，来自 [PosseAppModel.latency]、[PosseAppModel.unresponsive]。
  final Duration? latency;
  final bool unresponsive;

  /// 可选精简线路名（来自 [shortRouteLabel]）；非空时点击可在延迟与线路间原位切换。
  final String? route;

  /// 双层占位对齐方向：顶栏靠右对齐不推动右侧按钮，状态行靠左对齐不推动左侧状态文字。
  final AlignmentGeometry alignment;

  /// 前面空出的宽度：状态行里和上下文隔开，胶囊里顶替圆点时不要。
  final double gap;
  final double size;

  @override
  State<LatencyLabel> createState() => _LatencyLabelState();
}

class _LatencyLabelState extends State<LatencyLabel> {
  static const _routeRevertDelay = Duration(seconds: 3);
  bool _showRoute = false;
  Timer? _revertTimer;

  @override
  void didUpdateWidget(LatencyLabel oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (widget.route == null || widget.unresponsive) {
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

  Widget _buildRow(Color color, String text, {bool tabular = false}) {
    final baseStyle = statusLineStyle(color);
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        ReiconView(
          latencyIcon(widget.latency, unresponsive: widget.unresponsive),
          size: widget.size,
          color: color,
        ),
        const SizedBox(width: 2),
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
    final latency = widget.latency;
    if (latency == null && !widget.unresponsive) return const SizedBox.shrink();
    final ms = latency?.inMilliseconds ?? 0;
    final color = latencyColor(c, latency, unresponsive: widget.unresponsive);
    final route = widget.unresponsive ? null : widget.route;
    final showingRoute = _showRoute && route != null;

    final latencyRow = _buildRow(
      color,
      widget.unresponsive ? context.l10n.chatLatencyUnresponsive : '${ms}ms',
      tabular: !widget.unresponsive,
    );

    final Widget body;
    if (route == null) {
      body = latencyRow;
    } else {
      final routeRow = _buildRow(color, route);
      body = GestureDetector(
        behavior: HitTestBehavior.opaque,
        onTap: _toggleRoute,
        child: Stack(
          alignment: widget.alignment,
          children: [
            IgnorePointer(
              child: AnimatedOpacity(
                opacity: showingRoute ? 0 : 1,
                duration: const Duration(milliseconds: 140),
                curve: Curves.easeOut,
                child: latencyRow,
              ),
            ),
            IgnorePointer(
              child: AnimatedOpacity(
                opacity: showingRoute ? 1 : 0,
                duration: const Duration(milliseconds: 140),
                curve: Curves.easeOut,
                child: routeRow,
              ),
            ),
          ],
        ),
      );
    }

    final semantic = widget.unresponsive
        ? context.l10n.chatLatencyUnresponsiveLabel
        : showingRoute
        ? '$route · ${context.l10n.chatLatencyLabel(ms)}'
        : context.l10n.chatLatencyLabel(ms);

    return Semantics(
      label: semantic,
      button: route != null,
      onTap: route != null ? _toggleRoute : null,
      excludeSemantics: true,
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          if (widget.gap > 0) SizedBox(width: widget.gap),
          body,
        ],
      ),
    );
  }
}

bool latencyIsHigh(Duration? latency) => (latency?.inMilliseconds ?? 0) >= 300;

/// 信号格的颜色：满格绿色，两格灰色，一格琥珀色，没响应红色。
Color latencyColor(
  PosseColors c,
  Duration? latency, {
  bool unresponsive = false,
}) {
  if (unresponsive) return c.danger;
  final ms = latency?.inMilliseconds ?? 0;
  if (ms < 150) return c.sage;
  return latencyIsHigh(latency) ? c.honey : c.muted;
}

/// 信号格：一眼看出连接好不好。150 ms 内满格，300 ms 起只剩一格，
/// 没响应是带感叹号的空格。
ReiconData latencyIcon(Duration? latency, {bool unresponsive = false}) {
  if (unresponsive) {
    return Reicons.signalNone;
  }
  final ms = latency?.inMilliseconds ?? 0;
  if (ms < 150) return Reicons.signalFull;
  return latencyIsHigh(latency)
      ? Reicons.signalWeak
      : Reicons.signalMedium;
}
