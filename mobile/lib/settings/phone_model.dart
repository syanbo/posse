import 'dart:io';

import 'package:device_info_plus/device_info_plus.dart';
import 'package:flutter/foundation.dart' show visibleForTesting;

/// 补充 device_info_plus 尚未收录的 Apple 机型标识映射。
const Map<String, String> _iosModelOverrides = {
  'iPhone19,4': 'iPhone Duo',
  'iPad15,3': 'iPad Air 11-inch (M3)',
  'iPad15,4': 'iPad Air 11-inch (M3)',
  'iPad15,5': 'iPad Air 13-inch (M3)',
  'iPad15,6': 'iPad Air 13-inch (M3)',
  'iPad15,7': 'iPad (A16)',
  'iPad15,8': 'iPad (A16)',
  'iPad16,1': 'iPad mini (A17 Pro)',
  'iPad16,2': 'iPad mini (A17 Pro)',
};

const Set<String> _simulatorArchs = {'x86_64', 'arm64', 'i386'};

bool _isUnknownModelName(String name) {
  final lower = name.toLowerCase();
  return lower.isEmpty || lower == 'unknown device' || lower == 'unknown';
}

/// 解析 iOS 设备的展示型号：优先本地补充表，其次 plugin 映射，
/// 未收录的新机回退到 utsname.machine（如 iPhone20,1）而非 "Unknown device"。
@visibleForTesting
String resolveIosPhoneModel({
  required String machine,
  required String modelName,
  required String model,
}) {
  final id = machine.trim();
  final override = _iosModelOverrides[id];
  if (override != null) return override;
  final known = modelName.trim();
  if (!_isUnknownModelName(known)) return known;
  if (id.isNotEmpty && !_simulatorArchs.contains(id)) return id;
  return model.trim();
}

/// 手机型号，电脑的「手机」页拿它当名字，如 iPhone 16 Pro、Pixel 8。
/// iOS 16 起不给用户起的设备名（要额外权限），用型号；Android 先用设置里的设备名。
Future<String> phoneModel() async {
  try {
    final info = DeviceInfoPlugin();
    if (Platform.isIOS) {
      final ios = await info.iosInfo;
      return resolveIosPhoneModel(
        machine: ios.utsname.machine,
        modelName: ios.modelName,
        model: ios.model,
      );
    }
    if (Platform.isAndroid) {
      final android = await info.androidInfo;
      if (android.name.isNotEmpty && android.name != android.model) {
        return android.name;
      }
      final brand = android.manufacturer;
      final model = android.model;
      if (brand.isEmpty ||
          model.toLowerCase().startsWith(brand.toLowerCase())) {
        return model;
      }
      return '${brand[0].toUpperCase()}${brand.substring(1)} $model'.trim();
    }
  } catch (_) {}
  return '';
}
