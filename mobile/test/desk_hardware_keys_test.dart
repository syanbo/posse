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
    final hw = DeskHardwareKeys();
    final logs = <String>[];

    // Right Command + C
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

  test('merges soft keybar mods without consuming them on modifier keys', () {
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
    final hw = DeskHardwareKeys();
    final mods = DeskMods()..tap(DeskMod.command);

    // 先按物理 Shift 不应消费快捷键栏里一次性的 ⌘
    hw.handle(
      _down(PhysicalKeyboardKey.shiftLeft, LogicalKeyboardKey.shiftLeft),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.shiftLeft},
      consumeSoftMods: mods.consume,
    );
    expect(mods.mode(DeskMod.command), DeskModMode.once);

    // 再按物理 Z，合并物理 Shift + 软 ⌘ 发出 ⌘⇧Z
    hw.handle(
      _down(PhysicalKeyboardKey.keyZ, LogicalKeyboardKey.keyZ),
      link: link,
      physicalKeysPressed: {
        PhysicalKeyboardKey.shiftLeft,
        PhysicalKeyboardKey.keyZ,
      },
      consumeSoftMods: mods.consume,
    );
    expect(mods.mode(DeskMod.command), DeskModMode.off);

    hw.handle(
      _up(PhysicalKeyboardKey.keyZ, LogicalKeyboardKey.keyZ),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.shiftLeft},
    );
    hw.handle(
      _up(PhysicalKeyboardKey.shiftLeft, LogicalKeyboardKey.shiftLeft),
      link: link,
      physicalKeysPressed: const {},
    );

    const shiftBit = 1 << 1;
    const cmdBit = 1 << 3;
    expect(events.map((e) => (e.kind, e.hid, e.mods)).toList(), [
      (deskEventKeyDown, 0xE1, shiftBit),
      (deskEventKeyDown, 0xE3, shiftBit | cmdBit),
      (deskEventKeyDown, 0x1D, shiftBit | cmdBit),
      (deskEventKeyUp, 0x1D, shiftBit | cmdBit),
      (deskEventKeyUp, 0xE3, shiftBit),
      (deskEventKeyUp, 0xE1, 0),
    ]);
  });

  test('numpad plus wraps temporary Shift and releases cleanly', () {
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
    final hw = DeskHardwareKeys();

    hw.handle(
      _down(PhysicalKeyboardKey.numpadAdd, LogicalKeyboardKey.numpadAdd),
      link: link,
      physicalKeysPressed: {PhysicalKeyboardKey.numpadAdd},
    );
    hw.handle(
      _up(PhysicalKeyboardKey.numpadAdd, LogicalKeyboardKey.numpadAdd),
      link: link,
      physicalKeysPressed: const {},
    );

    const shiftBit = 1 << 1;
    expect(events.map((e) => (e.kind, e.hid, e.mods)).toList(), [
      (deskEventKeyDown, 0xE1, shiftBit),
      (deskEventKeyDown, 0x2E, shiftBit),
      (deskEventKeyUp, 0x2E, shiftBit),
      (deskEventKeyUp, 0xE1, 0),
    ]);
  });

  test(
    'syncs stale modifiers, ignores synthesized CapsLock, and releases all',
    () {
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
      final hw = DeskHardwareKeys();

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
      events.clear();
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
    'swallowLocalShortcut drops trigger key repeat/up and releases held mods',
    () {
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
      final hw = DeskHardwareKeys();

      hw.handle(
        _down(PhysicalKeyboardKey.controlLeft, LogicalKeyboardKey.controlLeft),
        link: link,
        physicalKeysPressed: {PhysicalKeyboardKey.controlLeft},
      );
      hw.swallowLocalShortcut(0x17, link);
      // 后续 T 的 repeat/up 以及已释放修饰键的 up 均不再发往 Mac
      events.clear();
      expect(
        hw.handle(
          _repeat(PhysicalKeyboardKey.keyT, LogicalKeyboardKey.keyT),
          link: link,
          physicalKeysPressed: {
            PhysicalKeyboardKey.controlLeft,
            PhysicalKeyboardKey.keyT,
          },
        ),
        isTrue,
      );
      expect(
        hw.handle(
          _up(PhysicalKeyboardKey.keyT, LogicalKeyboardKey.keyT),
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
}
