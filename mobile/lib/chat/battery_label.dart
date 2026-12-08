import 'package:flutter/material.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';

/// 宿主机电量读数（[PosseAppModel.hostBattery]）：电池图标加百分比（如 `85%`）。
/// 已接电源/充电中用绿色带闪电图标；未插电电量充足用柔和灰，40% 以下琥珀色，20% 以下红色提醒。
/// 无电池主机（台式机/服务器）或旧版服务端未上报时不占位置。
class HostBatteryLabel extends StatelessWidget {
  const HostBatteryLabel({
    super.key,
    this.battery,
    this.gap = 10,
    this.size = Ic.small,
  });

  final HostBatteryInfo? battery;
  final double gap;
  final double size;

  @override
  Widget build(BuildContext context) {
    final battery = this.battery;
    if (battery == null) return const SizedBox.shrink();
    final c = PosseColors.of(context);
    final l = context.l10n;
    final color = batteryColor(c, battery);
    final label = battery.charging
        ? l.chatBatteryChargingLabel(battery.percent)
        : battery.plugged
        ? l.chatBatteryPluggedLabel(battery.percent)
        : l.chatBatteryLabel(battery.percent);
    return Semantics(
      label: label,
      excludeSemantics: true,
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          SizedBox(width: gap),
          ReiconView(batteryIcon(battery), size: size, color: color),
          const SizedBox(width: 2),
          Text('${battery.percent}%', style: statusLineStyle(color)),
        ],
      ),
    );
  }
}

Color batteryColor(PosseColors c, HostBatteryInfo battery) {
  if (battery.plugged || battery.charging) return c.sage;
  if (battery.percent <= 20) return c.danger;
  if (battery.percent <= 40) return c.honey;
  return c.muted;
}

ReiconData batteryIcon(HostBatteryInfo battery) {
  if (battery.plugged || battery.charging) return Reicons.batteryCharging;
  if (battery.percent <= 20) return Reicons.batteryLow;
  if (battery.percent <= 75) return Reicons.batteryMedium;
  return Reicons.batteryFull;
}

String batteryStateText(AppLocalizations l, HostBatteryInfo battery) {
  if (battery.charging) return l.hostBatteryCharging;
  if (battery.plugged) return l.hostBatteryPlugged;
  return l.hostBatteryOnBattery;
}
