import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/desk/hardware_keys.dart';
import 'package:posse_mobile/desk/mods.dart';
import 'package:posse_mobile/desk/wire.dart';

KeyDownEvent _down(
  PhysicalKeyboardKey physical,
  LogicalKeyboardKey logical, {
  bool synthesized = false,
}) => KeyDownEvent(
  physicalKey: physical,
  logicalKey: logical,
  timeStamp: Duration.zero,
  synthesized: synthesized,
);

KeyRepeatEvent _repeat(
  PhysicalKeyboardKey physical,
  LogicalKeyboardKey logical,
) => KeyRepeatEvent(
  physicalKey: physical,
  logicalKey: logical,
  timeStamp: Duration.zero,
);

KeyUpEvent _up(
  PhysicalKeyboardKey physical,
  LogicalKeyboardKey logical, {
  bool synthesized = false,
}) => KeyUpEvent(
  physicalKey: physical,
  logicalKey: logical,
  timeStamp: Duration.zero,
  synthesized: synthesized,
);

({DeskInputLink link, List<DeskWireEvent> events}) _harness() {
  final events = <DeskWireEvent>[];
  late final DeskInputLink link;
  link = DeskInputLink(
    onPacket: (packet) {
      final decoded = decodeDeskInput(packet)!;
      for (final ev in decoded) {
        if (ev.seq > 0) link.noteAck(ev.seq);
        events.add(ev);
      }
    },
  );
  return (link: link, events: events);
}

({Set<DeskMod> once, Set<DeskMod> locked}) Function() _splitMods(
  DeskMods mods,
) => () {
  final once = <DeskMod>{};
  final locked = <DeskMod>{};
  for (final mod in DeskMod.values) {
    switch (mods.mode(mod)) {
      case DeskModMode.once:
        once.add(mod);
      case DeskModMode.locked:
        locked.add(mod);
      case DeskModMode.off:
        break;
    }
  }
  mods.consume();
  return (once: once, locked: locked);
};

void main() {
  test('resolveDeskHardwareKey maps ANSI, numpad, and ignores system keys', () {
    expect(
      resolveDeskHardwareKey(
        _down(PhysicalKeyboardKey.keyA, LogicalKeyboardKey.keyA),
      ),
      (hid: 0x04, forceShift: false),
    );
    expect(
      resolveDeskHardwareKey(
        _down(PhysicalKeyboardKey.enter, LogicalKeyboardKey.enter),
      ),
      (hid: 0x28, forceShift: false),
    );
    expect(
      resolveDeskHardwareKey(
        _down(PhysicalKeyboardKey.numpadEnter, LogicalKeyboardKey.numpadEnter),
      ),
      (hid: 0x28, forceShift: false),
    );
    expect(
      resolveDeskHardwareKey(
        _down(PhysicalKeyboardKey.numpad5, LogicalKeyboardKey.numpad5),
      ),
      (hid: 0x22, forceShift: false),
    );
    expect(
      resolveDeskHardwareKey(
        _down(PhysicalKeyboardKey.numpadAdd, LogicalKeyboardKey.numpadAdd),
      ),
      (hid: 0x2E, forceShift: true),
    );
    expect(
      resolveDeskHardwareKey(
        _down(
          PhysicalKeyboardKey.numpadMultiply,
          LogicalKeyboardKey.numpadMultiply,
        ),
      ),
      (hid: 0x25, forceShift: true),
    );
    expect(
      resolveDeskHardwareKey(
        _down(PhysicalKeyboardKey.metaRight, LogicalKeyboardKey.metaRight),
      ),
      (hid: 0xE7, forceShift: false),
    );
    // 非键盘系统键必须放行
    expect(
      resolveDeskHardwareKey(
        _down(PhysicalKeyboardKey.browserBack, LogicalKeyboardKey.goBack),
      ),
      isNull,
    );
    expect(
      resolveDeskHardwareKey(
        _down(
          PhysicalKeyboardKey.audioVolumeUp,
          LogicalKeyboardKey.audioVolumeUp,
        ),
      ),
      isNull,
    );
  });

  test('forwards chords, right modifiers, and key repeat cleanly', () {
    final (:link, :events) = _harness();
    final hw = DeskHardwareKeys();
    addTearDown(hw.dispose);
    final logs = <String>[];

    expect(
      hw.handle(
        _down(PhysicalKeyboardKey.metaRight, LogicalKeyboardKey.metaRight),
        link: link,
        physicalKeysPressed: {PhysicalKeyboardKey.metaRight},
        onLog: logs.add,
      ),
      isTrue,
    );
    expect(
      hw.handle(
        _down(PhysicalKeyboardKey.keyC, LogicalKeyboardKey.keyC),
        link: link,
        physicalKeysPressed: {
          PhysicalKeyboardKey.metaRight,
          PhysicalKeyboardKey.keyC,
        },
        onLog: logs.add,
      ),
      isTrue,
    );
    expect(
      hw.handle(
        _up(PhysicalKeyboardKey.keyC, LogicalKeyboardKey.keyC),
        link: link,
        physicalKeysPressed: {PhysicalKeyboardKey.metaRight},
      ),
      isTrue,
    );
    expect(
      hw.handle(
        _up(PhysicalKeyboardKey.metaRight, LogicalKeyboardKey.metaRight),
        link: link,
        physicalKeysPressed: const {},
      ),
      isTrue,
    );

    expect(events.map((e) => (e.kind, e.hid, e.mods)).toList(), [
      (deskEventKeyDown, 0xE7, 1 << 7),
      (deskEventKeyDown, 0x06, 1 << 7),
      (deskEventKeyUp, 0x06, 1 << 7),
      (deskEventKeyUp, 0xE7, 0),
    ]);
    expect(logs, ['⌘c']);

    // 长按退格连发，修饰键忽略 repeat
    events.clear();
    hw.handle(
      _down(PhysicalKeyboardKey.backspace, LogicalKeyboardKey.backspace),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.backspace},
    );
    hw.handle(
      _repeat(PhysicalKeyboardKey.backspace, LogicalKeyboardKey.backspace),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.backspace},
    );
    hw.handle(
      _repeat(PhysicalKeyboardKey.shiftLeft, LogicalKeyboardKey.shiftLeft),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.backspace},
    );
    hw.handle(
      _up(PhysicalKeyboardKey.backspace, LogicalKeyboardKey.backspace),
      link: link,
      physicalKeysPressed: const {},
    );
    expect(events.map((e) => (e.kind, e.hid, e.mods)).toList(), [
      (deskEventKeyDown, 0x2A, 0),
      (deskEventKeyDown, 0x2A, 0),
      (deskEventKeyUp, 0x2A, 0),
    ]);
  });

  test('ignores late repeat after releaseAll to prevent stuck keys', () {
    final (:link, :events) = _harness();
    final hw = DeskHardwareKeys();
    addTearDown(hw.dispose);

    hw.handle(
      _down(PhysicalKeyboardKey.backspace, LogicalKeyboardKey.backspace),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.backspace},
    );
    hw.releaseAll(link);
    expect(hw.hasPressed, isFalse);

    // 恢复后收到迟到的 repeat，必须丢弃，不得再次发 keyDown 导致 Mac 永久卡键
    events.clear();
    expect(
      hw.handle(
        _repeat(PhysicalKeyboardKey.backspace, LogicalKeyboardKey.backspace),
        link: link,
        physicalKeysPressed: {PhysicalKeyboardKey.backspace},
      ),
      isTrue,
    );
    expect(
      hw.handle(
        _up(PhysicalKeyboardKey.backspace, LogicalKeyboardKey.backspace),
        link: link,
        physicalKeysPressed: const {},
      ),
      isTrue,
    );
    expect(events, isEmpty);
    expect(hw.hasPressed, isFalse);
  });

  test(
    'tracks locked and once soft mods accurately across rolled key presses',
    () {
      const cmdBit = 1 << 3;
      const shiftBit = 1 << 1;

      // 1. 锁 ⌘ 下按住 A 再按 B，先松 A 后 B 的 repeat 仍带 ⌘
      final h1 = _harness();
      final hw1 = DeskHardwareKeys();
      addTearDown(hw1.dispose);
      final lockedMods = DeskMods()..lock(DeskMod.command);

      hw1.handle(
        _down(PhysicalKeyboardKey.keyA, LogicalKeyboardKey.keyA),
        link: h1.link,
        physicalKeysPressed: {PhysicalKeyboardKey.keyA},
        consumeSoftMods: _splitMods(lockedMods),
      );
      hw1.handle(
        _down(PhysicalKeyboardKey.keyB, LogicalKeyboardKey.keyB),
        link: h1.link,
        physicalKeysPressed: {
          PhysicalKeyboardKey.keyA,
          PhysicalKeyboardKey.keyB,
        },
        consumeSoftMods: _splitMods(lockedMods),
      );
      hw1.handle(
        _up(PhysicalKeyboardKey.keyA, LogicalKeyboardKey.keyA),
        link: h1.link,
        physicalKeysPressed: {PhysicalKeyboardKey.keyB},
      );
      hw1.handle(
        _repeat(PhysicalKeyboardKey.keyB, LogicalKeyboardKey.keyB),
        link: h1.link,
        physicalKeysPressed: {PhysicalKeyboardKey.keyB},
      );
      hw1.handle(
        _up(PhysicalKeyboardKey.keyB, LogicalKeyboardKey.keyB),
        link: h1.link,
        physicalKeysPressed: const {},
      );
      expect(h1.events.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (deskEventKeyDown, 0xE3, cmdBit),
        (deskEventKeyDown, 0x04, cmdBit),
        (deskEventKeyDown, 0x05, cmdBit),
        (deskEventKeyUp, 0x04, cmdBit),
        (deskEventKeyDown, 0x05, cmdBit),
        (deskEventKeyUp, 0x05, cmdBit),
        (deskEventKeyUp, 0xE3, 0),
      ]);

      // 2. 一次性 ⌘ 下按住 A 未松开即按 B：B 不得误带 ⌘
      final h2 = _harness();
      final hw2 = DeskHardwareKeys();
      addTearDown(hw2.dispose);
      final onceMods = DeskMods()..tap(DeskMod.command);

      hw2.handle(
        _down(PhysicalKeyboardKey.keyA, LogicalKeyboardKey.keyA),
        link: h2.link,
        physicalKeysPressed: {PhysicalKeyboardKey.keyA},
        consumeSoftMods: _splitMods(onceMods),
      );
      expect(onceMods.mode(DeskMod.command), DeskModMode.off);
      hw2.handle(
        _down(PhysicalKeyboardKey.keyB, LogicalKeyboardKey.keyB),
        link: h2.link,
        physicalKeysPressed: {
          PhysicalKeyboardKey.keyA,
          PhysicalKeyboardKey.keyB,
        },
        consumeSoftMods: _splitMods(onceMods),
      );
      hw2.handle(
        _up(PhysicalKeyboardKey.keyA, LogicalKeyboardKey.keyA),
        link: h2.link,
        physicalKeysPressed: {PhysicalKeyboardKey.keyB},
      );
      hw2.handle(
        _up(PhysicalKeyboardKey.keyB, LogicalKeyboardKey.keyB),
        link: h2.link,
        physicalKeysPressed: const {},
      );
      expect(h2.events.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (deskEventKeyDown, 0xE3, cmdBit),
        (deskEventKeyDown, 0x04, cmdBit),
        (deskEventKeyUp, 0xE3, 0),
        (deskEventKeyDown, 0x05, 0),
        (deskEventKeyUp, 0x04, 0),
        (deskEventKeyUp, 0x05, 0),
      ]);

      // 3. 物理 Shift + 一次性 ⌘ 组合：先按物理 Shift 不应消费一次性 ⌘
      final h3 = _harness();
      final hw3 = DeskHardwareKeys();
      addTearDown(hw3.dispose);
      final mods3 = DeskMods()..tap(DeskMod.command);

      hw3.handle(
        _down(PhysicalKeyboardKey.shiftLeft, LogicalKeyboardKey.shiftLeft),
        link: h3.link,
        physicalKeysPressed: {PhysicalKeyboardKey.shiftLeft},
        consumeSoftMods: _splitMods(mods3),
      );
      expect(mods3.mode(DeskMod.command), DeskModMode.once);
      hw3.handle(
        _down(PhysicalKeyboardKey.keyZ, LogicalKeyboardKey.keyZ),
        link: h3.link,
        physicalKeysPressed: {
          PhysicalKeyboardKey.shiftLeft,
          PhysicalKeyboardKey.keyZ,
        },
        consumeSoftMods: _splitMods(mods3),
      );
      hw3.handle(
        _up(PhysicalKeyboardKey.keyZ, LogicalKeyboardKey.keyZ),
        link: h3.link,
        physicalKeysPressed: {PhysicalKeyboardKey.shiftLeft},
      );
      hw3.handle(
        _up(PhysicalKeyboardKey.shiftLeft, LogicalKeyboardKey.shiftLeft),
        link: h3.link,
        physicalKeysPressed: const {},
      );
      expect(h3.events.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (deskEventKeyDown, 0xE1, shiftBit),
        (deskEventKeyDown, 0xE3, shiftBit | cmdBit),
        (deskEventKeyDown, 0x1D, shiftBit | cmdBit),
        (deskEventKeyUp, 0x1D, shiftBit | cmdBit),
        (deskEventKeyUp, 0xE3, shiftBit),
        (deskEventKeyUp, 0xE1, 0),
      ]);
    },
  );

  test('numpad shifted keys share Shift cleanly with each other and physical Shift', () {
    const shiftBit = 1 << 1;
    final (:link, :events) = _harness();
    final hw = DeskHardwareKeys();
    addTearDown(hw.dispose);

    // 按住小键盘 + 再按 *，期间再按下并松开实体左 Shift，再先松 +，* repeat 仍应带 Shift
    hw.handle(
      _down(PhysicalKeyboardKey.numpadAdd, LogicalKeyboardKey.numpadAdd),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.numpadAdd},
    );
    hw.handle(
      _down(
        PhysicalKeyboardKey.numpadMultiply,
        LogicalKeyboardKey.numpadMultiply,
      ),
      link: link,
      physicalKeysPressed: {
        PhysicalKeyboardKey.numpadAdd,
        PhysicalKeyboardKey.numpadMultiply,
      },
    );
    hw.handle(
      _down(PhysicalKeyboardKey.shiftLeft, LogicalKeyboardKey.shiftLeft),
      link: link,
      physicalKeysPressed: {
        PhysicalKeyboardKey.numpadAdd,
        PhysicalKeyboardKey.numpadMultiply,
        PhysicalKeyboardKey.shiftLeft,
      },
    );
    hw.handle(
      _up(PhysicalKeyboardKey.shiftLeft, LogicalKeyboardKey.shiftLeft),
      link: link,
      physicalKeysPressed: {
        PhysicalKeyboardKey.numpadAdd,
        PhysicalKeyboardKey.numpadMultiply,
      },
    );
    hw.handle(
      _up(PhysicalKeyboardKey.numpadAdd, LogicalKeyboardKey.numpadAdd),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.numpadMultiply},
    );
    hw.handle(
      _repeat(
        PhysicalKeyboardKey.numpadMultiply,
        LogicalKeyboardKey.numpadMultiply,
      ),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.numpadMultiply},
    );
    hw.handle(
      _up(
        PhysicalKeyboardKey.numpadMultiply,
        LogicalKeyboardKey.numpadMultiply,
      ),
      link: link,
      physicalKeysPressed: const {},
    );

    expect(events.map((e) => (e.kind, e.hid, e.mods)).toList(), [
      (deskEventKeyDown, 0xE1, shiftBit),
      (deskEventKeyDown, 0x2E, shiftBit),
      (deskEventKeyDown, 0x25, shiftBit),
      (deskEventKeyUp, 0x2E, shiftBit),
      (deskEventKeyDown, 0x25, shiftBit),
      (deskEventKeyUp, 0x25, shiftBit),
      (deskEventKeyUp, 0xE1, 0),
    ]);
  });

  test(
    'reference-counts shared target HID across main row and numpad keys',
    () {
      final (:link, :events) = _harness();
      final hw = DeskHardwareKeys();
      addTearDown(hw.dispose);

      hw.handle(
        _down(PhysicalKeyboardKey.digit1, LogicalKeyboardKey.digit1),
        link: link,
        physicalKeysPressed: {PhysicalKeyboardKey.digit1},
      );
      hw.handle(
        _down(PhysicalKeyboardKey.numpad1, LogicalKeyboardKey.numpad1),
        link: link,
        physicalKeysPressed: {
          PhysicalKeyboardKey.digit1,
          PhysicalKeyboardKey.numpad1,
        },
      );
      // 先松主排 1：小键盘 1 仍按着，不提前抬起 0x1E
      hw.handle(
        _up(PhysicalKeyboardKey.digit1, LogicalKeyboardKey.digit1),
        link: link,
        physicalKeysPressed: {PhysicalKeyboardKey.numpad1},
      );
      // 再松小键盘 1：此时归零，发出最终 keyUp(0x1E)
      hw.handle(
        _up(PhysicalKeyboardKey.numpad1, LogicalKeyboardKey.numpad1),
        link: link,
        physicalKeysPressed: const {},
      );

      expect(events.map((e) => (e.kind, e.hid)).toList(), [
        (deskEventKeyDown, 0x1E),
        (deskEventKeyDown, 0x1E),
        (deskEventKeyUp, 0x1E),
      ]);
      expect(hw.hasPressed, isFalse);
    },
  );

  test(
    'syncs stale modifiers, ignores synthesized CapsLock, and releases all',
    () {
      final (:link, :events) = _harness();
      final hw = DeskHardwareKeys();
      addTearDown(hw.dispose);

      // Flutter 启动同步 CapsLock 的合成事件不发给 Mac
      expect(
        hw.handle(
          _down(
            PhysicalKeyboardKey.capsLock,
            LogicalKeyboardKey.capsLock,
            synthesized: true,
          ),
          link: link,
          physicalKeysPressed: const {},
        ),
        isFalse,
      );
      expect(
        hw.handle(
          _up(
            PhysicalKeyboardKey.capsLock,
            LogicalKeyboardKey.capsLock,
            synthesized: true,
          ),
          link: link,
          physicalKeysPressed: const {},
        ),
        isFalse,
      );
      expect(events, isEmpty);

      // 按下 ⌘ 后丢失松开（模拟 ⌘Tab 切 App），回来再按 A 时应先自动松开 ⌘ 再按 A
      hw.handle(
        _down(PhysicalKeyboardKey.metaLeft, LogicalKeyboardKey.metaLeft),
        link: link,
        physicalKeysPressed: {PhysicalKeyboardKey.metaLeft},
      );
      hw.handle(
        _down(PhysicalKeyboardKey.keyA, LogicalKeyboardKey.keyA),
        link: link,
        physicalKeysPressed: {PhysicalKeyboardKey.keyA},
      );
      expect(events.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (deskEventKeyDown, 0xE3, 1 << 3),
        (deskEventKeyUp, 0xE3, 0),
        (deskEventKeyDown, 0x04, 0),
      ]);

      // releaseAll 按先普通键后修饰键顺序释放
      hw.handle(
        _down(PhysicalKeyboardKey.shiftLeft, LogicalKeyboardKey.shiftLeft),
        link: link,
        physicalKeysPressed: {
          PhysicalKeyboardKey.keyA,
          PhysicalKeyboardKey.shiftLeft,
        },
      );
      events.clear();
      hw.releaseAll(link);
      expect(hw.hasPressed, isFalse);
      expect(events.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (deskEventKeyUp, 0x04, 1 << 1),
        (deskEventKeyUp, 0xE1, 0),
      ]);
    },
  );

  test(
    'swallowLocalShortcut tracks physical key across non-QWERTY layouts',
    () {
      final (:link, :events) = _harness();
      final hw = DeskHardwareKeys();
      addTearDown(hw.dispose);

      // 假设非 QWERTY 布局中逻辑 T 位于物理 keyY（0x1C）
      hw.handle(
        _down(PhysicalKeyboardKey.controlLeft, LogicalKeyboardKey.controlLeft),
        link: link,
        physicalKeysPressed: {PhysicalKeyboardKey.controlLeft},
      );
      hw.swallowLocalShortcut(PhysicalKeyboardKey.keyY, link);
      events.clear();
      expect(
        hw.handle(
          _repeat(PhysicalKeyboardKey.keyY, LogicalKeyboardKey.keyT),
          link: link,
          physicalKeysPressed: {
            PhysicalKeyboardKey.controlLeft,
            PhysicalKeyboardKey.keyY,
          },
        ),
        isTrue,
      );
      expect(
        hw.handle(
          _up(PhysicalKeyboardKey.keyY, LogicalKeyboardKey.keyT),
          link: link,
          physicalKeysPressed: {PhysicalKeyboardKey.controlLeft},
        ),
        isTrue,
      );
      expect(
        hw.handle(
          _up(PhysicalKeyboardKey.controlLeft, LogicalKeyboardKey.controlLeft),
          link: link,
          physicalKeysPressed: const {},
        ),
        isTrue,
      );
      expect(events, isEmpty);
    },
  );

  test('built-in repeat timer drives long press on iPadOS and yields to native repeat', () async {
    final (:link, :events) = _harness();
    final hw = DeskHardwareKeys(
      repeatDelay: const Duration(milliseconds: 30),
      repeatInterval: const Duration(milliseconds: 20),
    );
    addTearDown(hw.dispose);
    var repeatTicks = 0;

    hw.handle(
      _down(PhysicalKeyboardKey.backspace, LogicalKeyboardKey.backspace),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.backspace},
      onRepeatEmitted: () => repeatTicks++,
    );
    await Future<void>.delayed(const Duration(milliseconds: 85));
    hw.handle(
      _up(PhysicalKeyboardKey.backspace, LogicalKeyboardKey.backspace),
      link: link,
      physicalKeysPressed: const {},
    );
    final downs = events
        .where((e) => e.kind == deskEventKeyDown && e.hid == 0x2A)
        .length;
    final ups = events
        .where((e) => e.kind == deskEventKeyUp && e.hid == 0x2A)
        .length;
    expect(downs, greaterThanOrEqualTo(2));
    expect(repeatTicks, greaterThanOrEqualTo(1));
    expect(ups, 1);

    // 收到一次原生 KeyRepeatEvent 后，自动停用内置连发定时器不双倍连发
    events.clear();
    hw.handle(
      _down(PhysicalKeyboardKey.arrowLeft, LogicalKeyboardKey.arrowLeft),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.arrowLeft},
    );
    hw.handle(
      _repeat(PhysicalKeyboardKey.arrowLeft, LogicalKeyboardKey.arrowLeft),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.arrowLeft},
    );
    await Future<void>.delayed(const Duration(milliseconds: 80));
    hw.handle(
      _up(PhysicalKeyboardKey.arrowLeft, LogicalKeyboardKey.arrowLeft),
      link: link,
      physicalKeysPressed: const {},
    );
    expect(events.map((e) => (e.kind, e.hid)).toList(), [
      (deskEventKeyDown, 0x50),
      (deskEventKeyDown, 0x50),
      (deskEventKeyUp, 0x50),
    ]);
  });
}
