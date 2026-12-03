import 'dart:async';

import 'package:flutter/services.dart';

import 'mods.dart';
import 'wire.dart';

const _hidPageMask = 0xFFFF0000;
const _hidKeyboardPage = 0x00070000;

/// Mac 端 internal/desk/input.go 中 hidKey 支持的 USB HID 键盘页用法（0x07）。
const Set<int> deskSupportedMacHids = {
  // A–Z
  0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0F, 0x10,
  0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x1A, 0x1B, 0x1C, 0x1D,
  // 1–0
  0x1E, 0x1F, 0x20, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27,
  // Return, Esc, Backspace, Tab, Space, 标点
  0x28, 0x29, 0x2A, 0x2B, 0x2C, 0x2D, 0x2E, 0x2F, 0x30, 0x31, 0x33, 0x34, 0x35,
  0x36, 0x37, 0x38,
  // Caps Lock, F1–F12
  0x39, 0x3A, 0x3B, 0x3C, 0x3D, 0x3E, 0x3F, 0x40, 0x41, 0x42, 0x43, 0x44, 0x45,
  // Home, PageUp, ForwardDelete, End, PageDown, 方向键
  0x4A, 0x4B, 0x4C, 0x4D, 0x4E, 0x4F, 0x50, 0x51, 0x52,
  // 左右修饰键（LCtrl/LShift/LAlt/LGUI/RCtrl/RShift/RAlt/RGUI）
  0xE0, 0xE1, 0xE2, 0xE3, 0xE4, 0xE5, 0xE6, 0xE7,
};

/// 常见小键盘键与非美式 ISO 键向标准 Mac HID 的无 Shift 等价映射（兼容现有 Mac 端）。
const Map<int, int> _aliasHids = {
  0x32: 0x31, // Non-US #~ -> \
  0x64: 0x35, // ISO \ -> `
  0x54: 0x38, // Numpad / -> /
  0x56: 0x2D, // Numpad - -> -
  0x58: 0x28, // Numpad Enter -> Return
  0x59: 0x1E, // Numpad 1 -> 1
  0x5A: 0x1F, // Numpad 2 -> 2
  0x5B: 0x20, // Numpad 3 -> 3
  0x5C: 0x21, // Numpad 4 -> 4
  0x5D: 0x22, // Numpad 5 -> 5
  0x5E: 0x23, // Numpad 6 -> 6
  0x5F: 0x24, // Numpad 7 -> 7
  0x60: 0x25, // Numpad 8 -> 8
  0x61: 0x26, // Numpad 9 -> 9
  0x62: 0x27, // Numpad 0 -> 0
  0x63: 0x37, // Numpad . -> .
  0x67: 0x2E, // Numpad = -> =
};

/// 小键盘需要附带 Shift 的符号键：映射到对应主键盘键并在发送时临时补 Shift。
const Map<int, int> _shiftedNumpadHids = {
  0x55: 0x25, // Numpad * -> Shift + 8
  0x57: 0x2E, // Numpad + -> Shift + =
};

const int _hidCapsLock = 0x39;
const int _hidLeftShift = 0xE1;

/// 左右修饰键 HID 对应的协议修饰位（对齐 internal/desk/input.go）。
const Map<int, int> deskHardwareModBit = {
  0xE0: 1 << 0, // ModLCtrl
  0xE1: 1 << 1, // ModLShift
  0xE2: 1 << 2, // ModLAlt
  0xE3: 1 << 3, // ModLGUI
  0xE4: 1 << 4, // ModRCtrl
  0xE5: 1 << 5, // ModRShift
  0xE6: 1 << 6, // ModRAlt
  0xE7: 1 << 7, // ModRGUI
};

/// 当 physicalKey 不在标准键盘页时，按 logicalKey 回退解析 USB HID。
/// 不包含系统/媒体/安卓返回等非键盘键，避免误拦截系统功能。
final Map<LogicalKeyboardKey, int> _logicalFallbackHids = {
  LogicalKeyboardKey.keyA: 0x04,
  LogicalKeyboardKey.keyB: 0x05,
  LogicalKeyboardKey.keyC: 0x06,
  LogicalKeyboardKey.keyD: 0x07,
  LogicalKeyboardKey.keyE: 0x08,
  LogicalKeyboardKey.keyF: 0x09,
  LogicalKeyboardKey.keyG: 0x0A,
  LogicalKeyboardKey.keyH: 0x0B,
  LogicalKeyboardKey.keyI: 0x0C,
  LogicalKeyboardKey.keyJ: 0x0D,
  LogicalKeyboardKey.keyK: 0x0E,
  LogicalKeyboardKey.keyL: 0x0F,
  LogicalKeyboardKey.keyM: 0x10,
  LogicalKeyboardKey.keyN: 0x11,
  LogicalKeyboardKey.keyO: 0x12,
  LogicalKeyboardKey.keyP: 0x13,
  LogicalKeyboardKey.keyQ: 0x14,
  LogicalKeyboardKey.keyR: 0x15,
  LogicalKeyboardKey.keyS: 0x16,
  LogicalKeyboardKey.keyT: 0x17,
  LogicalKeyboardKey.keyU: 0x18,
  LogicalKeyboardKey.keyV: 0x19,
  LogicalKeyboardKey.keyW: 0x1A,
  LogicalKeyboardKey.keyX: 0x1B,
  LogicalKeyboardKey.keyY: 0x1C,
  LogicalKeyboardKey.keyZ: 0x1D,
  LogicalKeyboardKey.digit1: 0x1E,
  LogicalKeyboardKey.digit2: 0x1F,
  LogicalKeyboardKey.digit3: 0x20,
  LogicalKeyboardKey.digit4: 0x21,
  LogicalKeyboardKey.digit5: 0x22,
  LogicalKeyboardKey.digit6: 0x23,
  LogicalKeyboardKey.digit7: 0x24,
  LogicalKeyboardKey.digit8: 0x25,
  LogicalKeyboardKey.digit9: 0x26,
  LogicalKeyboardKey.digit0: 0x27,
  LogicalKeyboardKey.enter: 0x28,
  LogicalKeyboardKey.numpadEnter: 0x28,
  LogicalKeyboardKey.escape: 0x29,
  LogicalKeyboardKey.backspace: 0x2A,
  LogicalKeyboardKey.tab: 0x2B,
  LogicalKeyboardKey.space: 0x2C,
  LogicalKeyboardKey.minus: 0x2D,
  LogicalKeyboardKey.equal: 0x2E,
  LogicalKeyboardKey.bracketLeft: 0x2F,
  LogicalKeyboardKey.bracketRight: 0x30,
  LogicalKeyboardKey.backslash: 0x31,
  LogicalKeyboardKey.semicolon: 0x33,
  LogicalKeyboardKey.quoteSingle: 0x34,
  LogicalKeyboardKey.backquote: 0x35,
  LogicalKeyboardKey.comma: 0x36,
  LogicalKeyboardKey.period: 0x37,
  LogicalKeyboardKey.slash: 0x38,
  LogicalKeyboardKey.capsLock: 0x39,
  LogicalKeyboardKey.f1: 0x3A,
  LogicalKeyboardKey.f2: 0x3B,
  LogicalKeyboardKey.f3: 0x3C,
  LogicalKeyboardKey.f4: 0x3D,
  LogicalKeyboardKey.f5: 0x3E,
  LogicalKeyboardKey.f6: 0x3F,
  LogicalKeyboardKey.f7: 0x40,
  LogicalKeyboardKey.f8: 0x41,
  LogicalKeyboardKey.f9: 0x42,
  LogicalKeyboardKey.f10: 0x43,
  LogicalKeyboardKey.f11: 0x44,
  LogicalKeyboardKey.f12: 0x45,
  LogicalKeyboardKey.home: 0x4A,
  LogicalKeyboardKey.pageUp: 0x4B,
  LogicalKeyboardKey.delete: 0x4C,
  LogicalKeyboardKey.end: 0x4D,
  LogicalKeyboardKey.pageDown: 0x4E,
  LogicalKeyboardKey.arrowRight: 0x4F,
  LogicalKeyboardKey.arrowLeft: 0x50,
  LogicalKeyboardKey.arrowDown: 0x51,
  LogicalKeyboardKey.arrowUp: 0x52,
  LogicalKeyboardKey.controlLeft: 0xE0,
  LogicalKeyboardKey.shiftLeft: 0xE1,
  LogicalKeyboardKey.altLeft: 0xE2,
  LogicalKeyboardKey.metaLeft: 0xE3,
  LogicalKeyboardKey.controlRight: 0xE4,
  LogicalKeyboardKey.shiftRight: 0xE5,
  LogicalKeyboardKey.altRight: 0xE6,
  LogicalKeyboardKey.metaRight: 0xE7,
  LogicalKeyboardKey.numpad0: 0x27,
  LogicalKeyboardKey.numpad1: 0x1E,
  LogicalKeyboardKey.numpad2: 0x1F,
  LogicalKeyboardKey.numpad3: 0x20,
  LogicalKeyboardKey.numpad4: 0x21,
  LogicalKeyboardKey.numpad5: 0x22,
  LogicalKeyboardKey.numpad6: 0x23,
  LogicalKeyboardKey.numpad7: 0x24,
  LogicalKeyboardKey.numpad8: 0x25,
  LogicalKeyboardKey.numpad9: 0x26,
  LogicalKeyboardKey.numpadDecimal: 0x37,
  LogicalKeyboardKey.numpadDivide: 0x38,
  LogicalKeyboardKey.numpadSubtract: 0x2D,
  LogicalKeyboardKey.numpadEqual: 0x2E,
};

const Map<int, String> _hidLabels = {
  0x04: 'a',
  0x05: 'b',
  0x06: 'c',
  0x07: 'd',
  0x08: 'e',
  0x09: 'f',
  0x0A: 'g',
  0x0B: 'h',
  0x0C: 'i',
  0x0D: 'j',
  0x0E: 'k',
  0x0F: 'l',
  0x10: 'm',
  0x11: 'n',
  0x12: 'o',
  0x13: 'p',
  0x14: 'q',
  0x15: 'r',
  0x16: 's',
  0x17: 't',
  0x18: 'u',
  0x19: 'v',
  0x1A: 'w',
  0x1B: 'x',
  0x1C: 'y',
  0x1D: 'z',
  0x1E: '1',
  0x1F: '2',
  0x20: '3',
  0x21: '4',
  0x22: '5',
  0x23: '6',
  0x24: '7',
  0x25: '8',
  0x26: '9',
  0x27: '0',
  0x28: '⏎',
  0x29: 'Esc',
  0x2A: '⌫',
  0x2B: 'Tab',
  0x2C: 'Space',
  0x2D: '-',
  0x2E: '=',
  0x2F: '[',
  0x30: ']',
  0x31: r'\',
  0x33: ';',
  0x34: "'",
  0x35: '`',
  0x36: ',',
  0x37: '.',
  0x38: '/',
  0x39: '⇪',
  0x3A: 'F1',
  0x3B: 'F2',
  0x3C: 'F3',
  0x3D: 'F4',
  0x3E: 'F5',
  0x3F: 'F6',
  0x40: 'F7',
  0x41: 'F8',
  0x42: 'F9',
  0x43: 'F10',
  0x44: 'F11',
  0x45: 'F12',
  0x4A: 'Home',
  0x4B: 'PgUp',
  0x4C: '⌦',
  0x4D: 'End',
  0x4E: 'PgDn',
  0x4F: '→',
  0x50: '←',
  0x51: '↓',
  0x52: '↑',
  0xE0: '⌃',
  0xE1: '⇧',
  0xE2: '⌥',
  0xE3: '⌘',
  0xE4: '⌃',
  0xE5: '⇧',
  0xE6: '⌥',
  0xE7: '⌘',
};

/// 解析硬件按键事件对应的 Mac USB HID 用法；返回 (hid, forceShift)。
/// 非键盘系统键（音量、返回等）返回 null。
({int hid, bool forceShift})? resolveDeskHardwareKey(KeyEvent event) {
  final usage = event.physicalKey.usbHidUsage;
  if ((usage & _hidPageMask) == _hidKeyboardPage) {
    final id = usage & 0xFFFF;
    if (deskSupportedMacHids.contains(id)) {
      return (hid: id, forceShift: false);
    }
    if (_aliasHids[id] case final alias?) {
      return (hid: alias, forceShift: false);
    }
    if (_shiftedNumpadHids[id] case final shifted?) {
      return (hid: shifted, forceShift: true);
    }
  }
  if (event.logicalKey == LogicalKeyboardKey.numpadMultiply) {
    return (hid: 0x25, forceShift: true);
  }
  if (event.logicalKey == LogicalKeyboardKey.numpadAdd) {
    return (hid: 0x2E, forceShift: true);
  }
  final fallback = _logicalFallbackHids[event.logicalKey];
  if (fallback != null) {
    return (hid: fallback, forceShift: false);
  }
  return null;
}

/// 生成调试面板显示的按键文案，与快捷键栏日志风格一致。
String deskHardwareKeyLabel(int hid, int modBits) {
  final base = _hidLabels[hid] ?? '0x${hid.toRadixString(16)}';
  if (deskHardwareModBit.containsKey(hid)) return base;
  final mods = <DeskMod>{
    if ((modBits & ((1 << 3) | (1 << 7))) != 0) DeskMod.command,
    if ((modBits & ((1 << 1) | (1 << 5))) != 0) DeskMod.shift,
    if ((modBits & ((1 << 2) | (1 << 6))) != 0) DeskMod.option,
    if ((modBits & ((1 << 0) | (1 << 4))) != 0) DeskMod.control,
  };
  return deskChord(mods, base);
}

class _HeldKey {
  _HeldKey({
    required this.physical,
    required this.hid,
    required this.persistentTempMods,
    required this.onceTempMods,
  });

  final PhysicalKeyboardKey physical;
  final int hid;

  /// 该键持续需要的临时修饰键（如小键盘 +/* 的 Shift 或快捷键栏 locked 修饰键），松开此键时释放。
  final Set<int> persistentTempMods;

  /// 来自快捷键栏 once 的一次性修饰键：松开此键或紧接着按下不带该修饰键的新普通键时释放。
  final Set<int> onceTempMods;
}

/// 看桌面外接硬件键盘（蓝牙键盘 / 妙控键盘）HID 直通状态机。
///
/// 以物理键（[PhysicalKeyboardKey]）为主键追踪状态：
/// - 统一管理硬件修饰键、小键盘临时 Shift 与屏幕快捷键栏 once/locked 修饰键的持有引用，
///   仅在持有状态由无变有 / 由有变无时收发修饰键 Down/Up，避免多键滚动或与触屏操作冲突；
/// - 对共享同一目标 HID 的物理键（如主排 1 与小键盘 1）做引用计数，防提前抬键；
/// - 为不派发原生 [KeyRepeatEvent] 的平台（如 iPadOS Flutter 引擎）提供定时长按连发，
///   一旦收到原生连发事件自动让位，避免双倍连发；
/// - 在切后台/失活/弹窗/锁屏/观察模式时统一释放全部按键防卡键。
class DeskHardwareKeys {
  DeskHardwareKeys({
    this.repeatDelay = const Duration(milliseconds: 450),
    this.repeatInterval = const Duration(milliseconds: 40),
  });

  final Duration repeatDelay;
  final Duration repeatInterval;

  /// 已向 Mac 发出 Down 且尚未发出 Up 的普通物理键。
  final Map<PhysicalKeyboardKey, _HeldKey> _heldKeys = {};

  /// 同目标 HID 的活跃普通物理键计数（解决主排键与小键盘别名共享 HID 撞键）。
  final Map<int, int> _hidRefCount = {};

  /// 已按住的实体修饰键：物理键 -> 修饰键 HID（0xE0–0xE7）。
  final Map<PhysicalKeyboardKey, int> _hwModsByPhysical = {};

  /// 已被本地快捷键（如 ⌃⌥⌘T）消费的物理键，吞掉后续 repeat/up，兼容非 QWERTY 布局。
  final Set<PhysicalKeyboardKey> _swallowed = {};

  Timer? _repeatDelayTimer;
  Timer? _repeatPeriodicTimer;
  PhysicalKeyboardKey? _repeatingPhysical;
  var _nativeRepeatObserved = false;

  bool get hasPressed => _heldKeys.isNotEmpty || _hwModsByPhysical.isNotEmpty;

  /// 某侧修饰键 HID（0xE0–0xE7）此刻是否在 Mac 端处于按下状态（实体按住或被任意活跃键临时持有）。
  bool isModHeld(int modHid) {
    if (_hwModsByPhysical.values.contains(modHid)) return true;
    for (final held in _heldKeys.values) {
      if (held.persistentTempMods.contains(modHid) ||
          held.onceTempMods.contains(modHid)) {
        return true;
      }
    }
    return false;
  }

  /// 当前所有活跃修饰键（硬件 + 临时）组合的 8 位协议掩码。
  int get activeModBits {
    var bits = 0;
    for (final entry in deskHardwareModBit.entries) {
      if (isModHeld(entry.key)) {
        bits |= entry.value;
      }
    }
    return bits;
  }

  /// 是否有某语义修饰键（不区分左右）已由硬件实体按住。
  bool _isSemanticHwModHeld(int leftModHid) {
    final rightModHid = leftModHid + 4;
    return _hwModsByPhysical.values.contains(leftModHid) ||
        _hwModsByPhysical.values.contains(rightModHid);
  }

  void dispose() {
    _cancelRepeat();
  }

  /// 本地快捷键消费某个物理键：按物理键吞掉后续 repeat/up，并释放此前已发给 Mac 的全部按键。
  void swallowLocalShortcut(PhysicalKeyboardKey physical, DeskInputLink link) {
    _swallowed.add(physical);
    releaseAll(link);
  }

  /// 释放全部已发往 Mac 且未抬起的硬件按键与临时修饰键（先普通键，后修饰键）。
  void releaseAll(DeskInputLink link) {
    _cancelRepeat();
    if (_heldKeys.isEmpty && _hwModsByPhysical.isEmpty) return;
    final activeHids = _hidRefCount.keys.toList();
    final activeMods = [
      for (final hid in deskHardwareModBit.keys)
        if (isModHeld(hid)) hid,
    ];
    link.batch(() {
      var bits = activeModBits;
      _heldKeys.clear();
      _hidRefCount.clear();
      for (final hid in activeHids) {
        link.keyUp(hid, bits);
      }
      _hwModsByPhysical.clear();
      for (final modHid in activeMods) {
        bits &= ~(deskHardwareModBit[modHid] ?? 0);
        link.keyUp(modHid, bits);
      }
    });
  }

  /// 处理单条硬件按键事件。
  /// 返回 true 表示事件已识别并处理（应阻断 FocusManager 冒泡），false 表示放行。
  bool handle(
    KeyEvent event, {
    required DeskInputLink link,
    required Set<PhysicalKeyboardKey> physicalKeysPressed,
    ({Set<DeskMod> once, Set<DeskMod> locked}) Function()? consumeSoftMods,
    void Function(String label)? onLog,
    void Function()? onRepeatEmitted,
  }) {
    final resolved = resolveDeskHardwareKey(event);
    if (resolved == null) return false;
    final physical = event.physicalKey;
    final hid = resolved.hid;
    final isMod = deskHardwareModBit.containsKey(hid);

    if (event is KeyDownEvent) {
      // Flutter 启动或恢复焦点时同步 CapsLock 锁态会派发合成按下，不发给 Mac。
      if (event.synthesized && hid == _hidCapsLock) return false;
      _swallowed.remove(physical);
      if (isMod) {
        if (_hwModsByPhysical.containsKey(physical)) return true;
        final wasHeld = isModHeld(hid);
        _hwModsByPhysical[physical] = hid;
        if (!wasHeld) {
          link.keyDown(hid, activeModBits);
        }
        return true;
      }
      if (event.synthesized) return false;
      link.batch(() {
        _syncModifiers(link, physicalKeysPressed);
        // 清理上一个键遗留的 once 临时修饰键，避免按住前键滚按新键时串味。
        _releaseOnceMods(link);
        final persistentMods = <int>{};
        final onceMods = <int>{};
        if (resolved.forceShift && !_isSemanticHwModHeld(_hidLeftShift)) {
          persistentMods.add(_hidLeftShift);
        }
        if (consumeSoftMods != null) {
          final soft = consumeSoftMods();
          for (final mod in deskModPressOrder) {
            final modHid = deskModHid(mod);
            if (_isSemanticHwModHeld(modHid)) continue;
            if (soft.locked.contains(mod)) {
              persistentMods.add(modHid);
            } else if (soft.once.contains(mod)) {
              onceMods.add(modHid);
            }
          }
        }
        // 已按住同一物理键又来 Down（极端平台乱序）时，先拆旧引用避免计数泄漏。
        final previous = _heldKeys.remove(physical);
        if (previous != null) {
          _decrementHid(previous.hid);
          _releaseModsIfUnheld(link, {
            ...previous.persistentTempMods,
            ...previous.onceTempMods,
          });
        }
        final neededMods = [
          for (final mod in deskModPressOrder)
            if (persistentMods.contains(deskModHid(mod)) ||
                onceMods.contains(deskModHid(mod)))
              deskModHid(mod),
        ];
        final wasModHeld = <int, bool>{
          for (final modHid in neededMods) modHid: isModHeld(modHid),
        };
        final held = _HeldKey(
          physical: physical,
          hid: hid,
          persistentTempMods: persistentMods,
          onceTempMods: onceMods,
        );
        var modBits = activeModBits;
        _heldKeys[physical] = held;
        for (final modHid in neededMods) {
          if (!(wasModHeld[modHid] ?? false)) {
            modBits |= deskHardwareModBit[modHid] ?? 0;
            link.keyDown(modHid, modBits);
          }
        }
        final prevCount = _hidRefCount[hid] ?? 0;
        _hidRefCount[hid] = prevCount + 1;
        final bits = activeModBits;
        link.keyDown(hid, bits);
        onLog?.call(deskHardwareKeyLabel(hid, bits));
      });
      _armRepeat(
        physical: physical,
        hid: hid,
        link: link,
        onLog: onLog,
        onRepeatEmitted: onRepeatEmitted,
      );
      return true;
    }

    if (event is KeyRepeatEvent) {
      if (_swallowed.contains(physical)) return true;
      if (isMod || hid == _hidCapsLock) return true;
      // 平台原生派发 repeat 时自动停用内置连发定时器，永不双倍连发。
      _nativeRepeatObserved = true;
      _cancelRepeat();
      // 只有当前仍处于已转发按住状态的物理键才允许连发，防止释放后迟到 repeat 导致卡键。
      final held = _heldKeys[physical];
      if (held == null) return true;
      final bits = activeModBits;
      link.keyDown(held.hid, bits);
      onLog?.call(deskHardwareKeyLabel(held.hid, bits));
      return true;
    }

    if (event is KeyUpEvent) {
      if (_swallowed.remove(physical)) return true;
      if (isMod) {
        if (!_hwModsByPhysical.containsKey(physical)) {
          return !event.synthesized;
        }
        final modHid = _hwModsByPhysical.remove(physical)!;
        if (!isModHeld(modHid)) {
          link.keyUp(modHid, activeModBits);
        }
        return true;
      }
      final held = _heldKeys[physical];
      if (held == null) {
        // 合成松开仅补发给已按下的键；非合成残余松开静默消费。
        return !event.synthesized;
      }
      if (_repeatingPhysical == physical) {
        _cancelRepeat();
      }
      link.batch(() {
        final keyUpBits = activeModBits;
        _heldKeys.remove(physical);
        if (_decrementHid(held.hid)) {
          link.keyUp(held.hid, keyUpBits);
        }
        _releaseModsIfUnheld(link, {
          ...held.persistentTempMods,
          ...held.onceTempMods,
        });
      });
      return true;
    }

    return false;
  }

  /// 减一次目标 HID 引用计数；归零时返回 true（调用方应发 keyUp）。
  bool _decrementHid(int hid) {
    final next = (_hidRefCount[hid] ?? 1) - 1;
    if (next <= 0) {
      _hidRefCount.remove(hid);
      return true;
    }
    _hidRefCount[hid] = next;
    return false;
  }

  /// 清掉当前所有已按住键上的 once 临时修饰键，释放不再有持有者的修饰键。
  void _releaseOnceMods(DeskInputLink link) {
    final candidates = <int>{};
    for (final held in _heldKeys.values) {
      if (held.onceTempMods.isEmpty) continue;
      candidates.addAll(held.onceTempMods);
      held.onceTempMods.clear();
    }
    if (candidates.isNotEmpty) {
      _releaseModsIfUnheld(link, candidates);
    }
  }

  /// 检查候选修饰键集合：凡是已没有任何持有者的，按逆序补发 keyUp。
  void _releaseModsIfUnheld(DeskInputLink link, Set<int> candidates) {
    if (candidates.isEmpty) return;
    final toRelease = [
      for (final mod in deskModPressOrder.reversed)
        if (candidates.contains(deskModHid(mod)) && !isModHeld(deskModHid(mod)))
          deskModHid(mod),
    ];
    if (toRelease.isEmpty) return;
    var remainingBits = activeModBits;
    for (final modHid in toRelease) {
      remainingBits |= deskHardwareModBit[modHid] ?? 0;
    }
    for (final modHid in toRelease) {
      remainingBits &= ~(deskHardwareModBit[modHid] ?? 0);
      link.keyUp(modHid, remainingBits);
    }
  }

  void _armRepeat({
    required PhysicalKeyboardKey physical,
    required int hid,
    required DeskInputLink link,
    void Function(String label)? onLog,
    void Function()? onRepeatEmitted,
  }) {
    _cancelRepeat();
    if (_nativeRepeatObserved || hid == _hidCapsLock) return;
    _repeatingPhysical = physical;
    void emit() {
      final held = _heldKeys[physical];
      if (held == null || _repeatingPhysical != physical) {
        _cancelRepeat();
        return;
      }
      final bits = activeModBits;
      link.keyDown(held.hid, bits);
      onLog?.call(deskHardwareKeyLabel(held.hid, bits));
      onRepeatEmitted?.call();
    }

    _repeatDelayTimer = Timer(repeatDelay, () {
      _repeatDelayTimer = null;
      if (_repeatingPhysical != physical || !_heldKeys.containsKey(physical)) {
        return;
      }
      emit();
      _repeatPeriodicTimer = Timer.periodic(repeatInterval, (_) => emit());
    });
  }

  void _cancelRepeat() {
    _repeatDelayTimer?.cancel();
    _repeatDelayTimer = null;
    _repeatPeriodicTimer?.cancel();
    _repeatPeriodicTimer = null;
    _repeatingPhysical = null;
  }

  /// 在真实普通键按下前，与 Flutter 当前物理按键表对齐实体修饰键状态，
  /// 修复系统快捷键（如 ⌘Tab / ⌘Space）切走后丢失 KeyUp 或切回后已按住的偏差。
  void _syncModifiers(
    DeskInputLink link,
    Set<PhysicalKeyboardKey> physicalKeysPressed,
  ) {
    final currentMods = <PhysicalKeyboardKey, int>{};
    for (final key in physicalKeysPressed) {
      final usage = key.usbHidUsage;
      if ((usage & _hidPageMask) != _hidKeyboardPage) continue;
      final id = usage & 0xFFFF;
      if (deskHardwareModBit.containsKey(id)) {
        currentMods[key] = id;
      }
    }
    final stale = [
      for (final entry in _hwModsByPhysical.entries)
        if (!currentMods.containsKey(entry.key)) entry.key,
    ];
    for (final physical in stale) {
      final modHid = _hwModsByPhysical.remove(physical)!;
      if (!isModHeld(modHid)) {
        link.keyUp(modHid, activeModBits);
      }
    }
    for (final entry in currentMods.entries) {
      if (_hwModsByPhysical.containsKey(entry.key)) continue;
      final wasHeld = isModHeld(entry.value);
      _hwModsByPhysical[entry.key] = entry.value;
      if (!wasHeld) {
        link.keyDown(entry.value, activeModBits);
      }
    }
  }
}
