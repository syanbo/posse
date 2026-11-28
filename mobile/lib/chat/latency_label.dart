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

/// 顶栏与状态行用的精简线路名：普通直连省略不写，仅非直连（中转或 Tailscale）时显示。
String? nonDirectRouteLabel(
  AppLocalizations l,
  String? url, {
  TailscalePeerRoute? peerRoute,
}) {
  if (url == null) return null;
  if (!isTsQuicUrl(url) && !isRelayQuicUrl(url)) return null;
  return routeLabel(l, url, peerRoute: peerRoute);
}

/// 和电脑的往返时间（[PosseAppModel.latency]）：Wi-Fi 扇形信号波加毫秒数（如 `9ms`）。
/// 满格绿色，两格灰色，一格（300 ms 起，经跨境隧道连电脑时常见）琥珀色；ping 超时、期间也没收到
/// 任何请求的回复是红色断链扇形加「无响应」。还没测到时不占位置。会话页状态行末尾、首页顶栏和主机详情页共用。
class LatencyLabel extends StatelessWidget {
  const LatencyLabel({
    super.key,
    this.latency,
    this.unresponsive = false,
    this.gap = 10,
    this.size = Ic.small,
  });

  /// 读数，来自 [PosseAppModel.latency]、[PosseAppModel.unresponsive]。
  final Duration? latency;
  final bool unresponsive;

  /// 前面空出的宽度：状态行里和上下文隔开，胶囊里顶替圆点时不要。
  final double gap;
  final double size;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final latency = this.latency;
    if (latency == null && !unresponsive) return const SizedBox.shrink();
    final ms = latency?.inMilliseconds ?? 0;
    final color = latencyColor(c, latency, unresponsive: unresponsive);
    return Semantics(
      label: unresponsive
          ? context.l10n.chatLatencyUnresponsiveLabel
          : context.l10n.chatLatencyLabel(ms),
      excludeSemantics: true,
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          SizedBox(width: gap),
          ReiconView(
            latencyIcon(latency, unresponsive: unresponsive),
            size: size,
            color: color,
          ),
          const SizedBox(width: 2),
          Text(
            unresponsive ? context.l10n.chatLatencyUnresponsive : '${ms}ms',
            style: statusLineStyle(color),
          ),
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
