import 'dart:async';
import 'dart:typed_data';

import '../l10n/l10n.dart';
import 'mods.dart';

/// 和 internal/desk/input.go 的 EncodeInput 同一条明文。小端，版本 1。
const deskEventMove = 1;
const deskEventDown = 2;
const deskEventUp = 3;
const deskEventScroll = 4;
const deskEventKeyDown = 5;
const deskEventKeyUp = 6;
const deskEventText = 7;

/// 锁屏密码：Mac 只在锁着屏时输进锁屏的密码框再回车。只发给 ready 带 `password: true` 的 Mac。
const deskEventPassword = 8;

/// 密码最多这么多字节：一条密码事件要和别的必达事件挤进一条明文（[deskInputLimit]）。
const deskPasswordMaxBytes = 1000;

/// 密码框最多让输这么多字：每个字最多 4 字节，输满也不超过 [deskPasswordMaxBytes]。
const deskPasswordMaxChars = deskPasswordMaxBytes ~/ 4;

const deskButtonLeft = 1;
const deskButtonRight = 2;

/// 一条 input 明文的上限，和 InputPlainLimit 一致。
const deskInputLimit = 1175;

const deskKeyHid = {
  'Esc': 0x29,
  'Tab': 0x2B,
  'CapsLock': 0x39,
  'Enter': 0x28,
  'Space': 0x2C,
  'ForwardDelete': 0x4C,
  '→': 0x4F,
  '←': 0x50,
  '↓': 0x51,
  '↑': 0x52,
};

/// ANSI Mac 键盘字符键对应的 USB HID 用法（与 internal/desk/input.go 的 hidKey 一致）。
/// 经 EventKeyDown/EventKeyUp 原生键码注入，Mac 端中文输入法可正常接管拼音组字，不被 Unicode 注入绕过。
const deskCharHid = {
  'a': 0x04,
  'b': 0x05,
  'c': 0x06,
  'd': 0x07,
  'e': 0x08,
  'f': 0x09,
  'g': 0x0A,
  'h': 0x0B,
  'i': 0x0C,
  'j': 0x0D,
  'k': 0x0E,
  'l': 0x0F,
  'm': 0x10,
  'n': 0x11,
  'o': 0x12,
  'p': 0x13,
  'q': 0x14,
  'r': 0x15,
  's': 0x16,
  't': 0x17,
  'u': 0x18,
  'v': 0x19,
  'w': 0x1A,
  'x': 0x1B,
  'y': 0x1C,
  'z': 0x1D,
  '1': 0x1E,
  '2': 0x1F,
  '3': 0x20,
  '4': 0x21,
  '5': 0x22,
  '6': 0x23,
  '7': 0x24,
  '8': 0x25,
  '9': 0x26,
  '0': 0x27,
  '-': 0x2D,
  '=': 0x2E,
  '[': 0x2F,
  ']': 0x30,
  r'\': 0x31,
  ';': 0x33,
  "'": 0x34,
  '`': 0x35,
  ',': 0x36,
  '.': 0x37,
  '/': 0x38,
};

/// 快捷键栏上切空间的三个键：都是 ⌃ 加方向键，对应系统设置里调度中心的默认快捷键
/// （向左、向右移动一个空间，调度中心）。不吃掉用户按着的修饰键。
/// 键是代号，显示的文字在 [deskSpaceLabel]。
const deskSpaceKeys = {
  'spaceLeft': '←',
  'spaceRight': '→',
  'missionControl': '↑',
};

/// 常被 iOS/iPadOS 拦截的 macOS 系统组合快捷键：发送完整修饰键按下/按键/释放批次，
/// 不消耗用户当前点亮的修饰键。
const deskSystemShortcuts = <String, ({String key, Set<DeskMod> mods})>{
  'switchInput': (key: 'Space', mods: {DeskMod.control}),
  'switchApp': (key: 'Tab', mods: {DeskMod.command}),
  'spotlight': (key: 'Space', mods: {DeskMod.command}),
  'appWindows': (key: '↓', mods: {DeskMod.control}),
};

String deskSpaceLabel(AppLocalizations l, String key) => switch (key) {
  'spaceLeft' => l.deskSpaceLeft,
  'spaceRight' => l.deskSpaceRight,
  'missionControl' => l.deskMissionControl,
  'switchInput' => l.deskShortcutSwitchInput,
  'switchApp' => l.deskShortcutSwitchApp,
  'spotlight' => l.deskShortcutSpotlight,
  'appWindows' => l.deskShortcutAppWindows,
  _ => key,
};

String? deskShortcutTooltip(AppLocalizations l, String key) => switch (key) {
  'switchInput' => l.deskShortcutSwitchInputTip,
  'switchApp' => l.deskShortcutSwitchAppTip,
  'spotlight' => l.deskShortcutSpotlightTip,
  'appWindows' => l.deskShortcutAppWindowsTip,
  _ => null,
};

/// 整屏 0–1 换成绝对坐标 0–65535。
int deskAxis(double unit) => (unit.clamp(0.0, 1.0) * 65535).round();

/// 滚动事件里一个主屏高度对应的单位数，和 ScrollPerScreen 一致。
const deskScrollPerScreen = 4096;

/// 手指位移（右、下为正，逻辑像素）换成主屏高度的 1/4096。pictureHeight 是画面
/// 此刻在手机上的高度（含缩放），Mac 再乘上主屏的高，内容就贴着手指走。
/// CGEventCreateScrollWheelEvent2（wheel1=dy, wheel2=dx）里正值使内容下移/右移；
/// [natural] 为真时内容跟随手指方向，为假时双轴取反（传统滚轮方向）。Mac 不再翻一次。
(double dx, double dy) deskScrollUnits(
  double dx,
  double dy,
  double pictureHeight, {
  bool natural = true,
}) {
  if (pictureHeight <= 0) return (0, 0);
  final k = deskScrollPerScreen / pictureHeight;
  final sign = natural ? 1.0 : -1.0;
  return (dx * k * sign, dy * k * sign);
}

/// 滚动换成整数单位，不足 1 的留着下次加上。
class DeskScrollCarry {
  double _x = 0;
  double _y = 0;

  void reset() {
    _x = 0;
    _y = 0;
  }

  (int, int) take(double dx, double dy) {
    _x += dx;
    _y += dy;
    final x = _x.truncate().clamp(-32768, 32767).toInt();
    final y = _y.truncate().clamp(-32768, 32767).toInt();
    _x -= x;
    _y -= y;
    return (x, y);
  }
}

class DeskWireException implements Exception {
  DeskWireException(this.message);
  final String message;
  @override
  String toString() => message;
}

class DeskWireEvent {
  DeskWireEvent.move(this.x, this.y)
    : kind = deskEventMove,
      seq = 0,
      button = 0,
      clicks = 0,
      dx = 0,
      dy = 0,
      hid = 0,
      mods = 0,
      text = '';

  DeskWireEvent.down({
    required this.button,
    required this.clicks,
    required this.x,
    required this.y,
  }) : kind = deskEventDown,
       seq = 0,
       dx = 0,
       dy = 0,
       hid = 0,
       mods = 0,
       text = '';

  DeskWireEvent.up({
    required this.button,
    required this.clicks,
    required this.x,
    required this.y,
  }) : kind = deskEventUp,
       seq = 0,
       dx = 0,
       dy = 0,
       hid = 0,
       mods = 0,
       text = '';

  DeskWireEvent.scroll({required this.dx, required this.dy})
    : kind = deskEventScroll,
      seq = 0,
      x = 0,
      y = 0,
      button = 0,
      clicks = 0,
      hid = 0,
      mods = 0,
      text = '';

  DeskWireEvent.keyDown({required this.hid, required this.mods})
    : kind = deskEventKeyDown,
      seq = 0,
      x = 0,
      y = 0,
      button = 0,
      clicks = 0,
      dx = 0,
      dy = 0,
      text = '';

  DeskWireEvent.keyUp({required this.hid, required this.mods})
    : kind = deskEventKeyUp,
      seq = 0,
      x = 0,
      y = 0,
      button = 0,
      clicks = 0,
      dx = 0,
      dy = 0,
      text = '';

  DeskWireEvent.text(this.text, this.mods)
    : kind = deskEventText,
      seq = 0,
      x = 0,
      y = 0,
      button = 0,
      clicks = 0,
      dx = 0,
      dy = 0,
      hid = 0;

  DeskWireEvent.password(this.text)
    : kind = deskEventPassword,
      seq = 0,
      x = 0,
      y = 0,
      button = 0,
      clicks = 0,
      dx = 0,
      dy = 0,
      hid = 0,
      mods = 0;

  final int kind;
  int seq;
  final int x;
  final int y;
  final int button;
  final int clicks;
  final int dx;
  final int dy;
  final int hid;
  final int mods;
  final String text;

  // 编好的字节和编的时候的序号：没确认的事件每个包都重带，不用每次重编（序号变了才重编）
  Uint8List? _wire;
  var _wireSeq = -1;
}

/// [event] 编成的字节，放不进一条明文的照样给出（调用方按长度判断）；编不了的抛 [DeskWireException]。
Uint8List _eventBytes(DeskWireEvent event) {
  final cached = event._wire;
  if (cached != null && event._wireSeq == event.seq) return cached;
  final out = BytesBuilder(copy: false);
  _writeEvent(out, event);
  final bytes = out.toBytes();
  event._wire = bytes;
  event._wireSeq = event.seq;
  return bytes;
}

Uint8List encodeDeskInput(List<DeskWireEvent> events) {
  if (events.length > 255) {
    throw DeskWireException('too many input events');
  }
  final body = BytesBuilder(copy: false);
  for (final event in events) {
    _writeEvent(body, event);
  }
  final payload = body.toBytes();
  if (2 + payload.length > deskInputLimit) {
    throw DeskWireException('input packet is too long');
  }
  final out = Uint8List(2 + payload.length);
  out[0] = 1;
  out[1] = events.length;
  out.setRange(2, out.length, payload);
  return out;
}

/// 按发生顺序切成若干条不超过上限的明文。单条放不进就丢掉这一条。
/// 每条事件只编一次、按长度往包里装：和逐个试着整批重编（放得下就加进去，放不下就先发掉手里的）切法相同、
/// 字节相同，确认迟迟不到、攒了几百条没确认的事件时不是平方级。
List<Uint8List> encodeDeskPackets(List<DeskWireEvent> events) {
  final out = <Uint8List>[];
  final batch = <Uint8List>[];
  var size = 2; // 版本号和事件数各一个字节
  void send() {
    final packet = Uint8List(size);
    packet[0] = 1;
    packet[1] = batch.length;
    var off = 2;
    for (final b in batch) {
      packet.setRange(off, off + b.length, b);
      off += b.length;
    }
    out.add(packet);
    batch.clear();
    size = 2;
  }

  for (final event in events) {
    Uint8List? bytes;
    try {
      bytes = _eventBytes(event);
    } on DeskWireException {
      bytes = null;
    }
    if (bytes != null &&
        batch.length < 255 &&
        size + bytes.length <= deskInputLimit) {
      batch.add(bytes);
      size += bytes.length;
      continue;
    }
    if (batch.isNotEmpty) send();
    // 一条就超长、或者编不了：发不出去，丢掉
    if (bytes != null && 2 + bytes.length <= deskInputLimit) {
      batch.add(bytes);
      size += bytes.length;
    }
  }
  if (batch.isNotEmpty) send();
  return out;
}

/// 解开失败时返回 null，整包作废。
List<DeskWireEvent>? decodeDeskInput(Uint8List bytes) {
  if (bytes.length < 2 || bytes[0] != 1) return null;
  final data = ByteData.sublistView(bytes);
  final n = bytes[1];
  var p = 2;
  final out = <DeskWireEvent>[];
  for (var i = 0; i < n; i++) {
    if (p >= bytes.length) return null;
    final kind = bytes[p];
    p++;
    switch (kind) {
      case deskEventMove:
        if (bytes.length - p < 4) return null;
        out.add(
          DeskWireEvent.move(
            data.getUint16(p, Endian.little),
            data.getUint16(p + 2, Endian.little),
          ),
        );
        p += 4;
      case deskEventDown:
      case deskEventUp:
        if (bytes.length - p < 10) return null;
        final event = kind == deskEventDown
            ? DeskWireEvent.down(
                button: bytes[p + 4],
                clicks: bytes[p + 5],
                x: data.getUint16(p + 6, Endian.little),
                y: data.getUint16(p + 8, Endian.little),
              )
            : DeskWireEvent.up(
                button: bytes[p + 4],
                clicks: bytes[p + 5],
                x: data.getUint16(p + 6, Endian.little),
                y: data.getUint16(p + 8, Endian.little),
              );
        event.seq = data.getUint32(p, Endian.little);
        out.add(event);
        p += 10;
      case deskEventScroll:
        if (bytes.length - p < 8) return null;
        final event = DeskWireEvent.scroll(
          dx: data.getInt16(p + 4, Endian.little),
          dy: data.getInt16(p + 6, Endian.little),
        );
        event.seq = data.getUint32(p, Endian.little);
        out.add(event);
        p += 8;
      case deskEventKeyDown:
      case deskEventKeyUp:
        if (bytes.length - p < 7) return null;
        final event = kind == deskEventKeyDown
            ? DeskWireEvent.keyDown(
                hid: data.getUint16(p + 4, Endian.little),
                mods: bytes[p + 6],
              )
            : DeskWireEvent.keyUp(
                hid: data.getUint16(p + 4, Endian.little),
                mods: bytes[p + 6],
              );
        event.seq = data.getUint32(p, Endian.little);
        out.add(event);
        p += 7;
      case deskEventText:
        if (bytes.length - p < 7) return null;
        final seq = data.getUint32(p, Endian.little);
        final mods = bytes[p + 4];
        final nb = data.getUint16(p + 5, Endian.little);
        p += 7;
        if (bytes.length - p < nb) return null;
        final text = _utf8Decode(bytes.sublist(p, p + nb));
        if (text == null) return null;
        final event = DeskWireEvent.text(text, mods);
        event.seq = seq;
        out.add(event);
        p += nb;
      case deskEventPassword:
        if (bytes.length - p < 6) return null;
        final seq = data.getUint32(p, Endian.little);
        final nb = data.getUint16(p + 4, Endian.little);
        p += 6;
        if (bytes.length - p < nb) return null;
        final text = _utf8Decode(bytes.sublist(p, p + nb));
        if (text == null) return null;
        out.add(DeskWireEvent.password(text)..seq = seq);
        p += nb;
      default:
        return null;
    }
  }
  if (p != bytes.length) return null;
  return out;
}

void _writeEvent(BytesBuilder out, DeskWireEvent event) {
  switch (event.kind) {
    case deskEventMove:
      out.addByte(deskEventMove);
      _u16(out, event.x);
      _u16(out, event.y);
    case deskEventDown:
    case deskEventUp:
      out.addByte(event.kind);
      _u32(out, event.seq);
      out.addByte(event.button & 0xff);
      out.addByte(event.clicks & 0xff);
      _u16(out, event.x);
      _u16(out, event.y);
    case deskEventScroll:
      out.addByte(deskEventScroll);
      _u32(out, event.seq);
      _i16(out, event.dx);
      _i16(out, event.dy);
    case deskEventKeyDown:
    case deskEventKeyUp:
      out.addByte(event.kind);
      _u32(out, event.seq);
      _u16(out, event.hid);
      out.addByte(event.mods & 0xff);
    case deskEventText:
      final raw = _utf8(event.text);
      if (raw == null || raw.length > 65535) {
        throw DeskWireException('bad text');
      }
      out.addByte(deskEventText);
      _u32(out, event.seq);
      out.addByte(event.mods & 0xff);
      _u16(out, raw.length);
      out.add(raw);
    case deskEventPassword:
      final raw = _utf8(event.text);
      if (raw == null || raw.length > 65535) {
        throw DeskWireException('bad text');
      }
      out.addByte(deskEventPassword);
      _u32(out, event.seq);
      _u16(out, raw.length);
      out.add(raw);
    default:
      throw DeskWireException('unknown kind');
  }
}

void _u16(BytesBuilder out, int value) {
  final n = value & 0xffff;
  out.addByte(n & 0xff);
  out.addByte((n >> 8) & 0xff);
}

void _i16(BytesBuilder out, int value) {
  _u16(out, value);
}

void _u32(BytesBuilder out, int value) {
  final n = value & 0xffffffff;
  out.addByte(n & 0xff);
  out.addByte((n >> 8) & 0xff);
  out.addByte((n >> 16) & 0xff);
  out.addByte((n >> 24) & 0xff);
}

Uint8List? _utf8(String text) {
  try {
    return _encodeUtf8(text);
  } on DeskWireException {
    return null;
  }
}

Uint8List _encodeUtf8(String text) {
  final out = BytesBuilder(copy: false);
  for (final rune in text.runes) {
    // 拒绝孤立 UTF-16 代理项：CESU-8 三字节编码会被 Mac Go utf8.Valid 与 _utf8Decode 整包拒收。
    if (rune >= 0xd800 && rune <= 0xdfff) {
      throw DeskWireException('bad text');
    }
    if (rune < 0x80) {
      out.addByte(rune);
    } else if (rune < 0x800) {
      out.addByte(0xc0 | (rune >> 6));
      out.addByte(0x80 | (rune & 0x3f));
    } else if (rune < 0x10000) {
      out.addByte(0xe0 | (rune >> 12));
      out.addByte(0x80 | ((rune >> 6) & 0x3f));
      out.addByte(0x80 | (rune & 0x3f));
    } else if (rune <= 0x10ffff) {
      out.addByte(0xf0 | (rune >> 18));
      out.addByte(0x80 | ((rune >> 12) & 0x3f));
      out.addByte(0x80 | ((rune >> 6) & 0x3f));
      out.addByte(0x80 | (rune & 0x3f));
    } else {
      throw DeskWireException('bad text');
    }
  }
  return out.toBytes();
}

/// 将字符串里的孤立 UTF-16 代理项替换为 U+FFFD，保留所有合法码点（含合法代理对）。
String _sanitizeUtf8Text(String text) {
  var hasSurrogate = false;
  for (final rune in text.runes) {
    if (rune >= 0xd800 && rune <= 0xdfff) {
      hasSurrogate = true;
      break;
    }
  }
  if (!hasSurrogate) return text;
  return String.fromCharCodes([
    for (final rune in text.runes)
      if (rune >= 0xd800 && rune <= 0xdfff) 0xfffd else rune,
  ]);
}

String? _utf8Decode(Uint8List bytes) {
  final codes = <int>[];
  var i = 0;
  while (i < bytes.length) {
    final a = bytes[i];
    if (a < 0x80) {
      codes.add(a);
      i++;
      continue;
    }
    int need;
    int min;
    int value;
    if (a & 0xe0 == 0xc0) {
      need = 1;
      min = 0x80;
      value = a & 0x1f;
    } else if (a & 0xf0 == 0xe0) {
      need = 2;
      min = 0x800;
      value = a & 0x0f;
    } else if (a & 0xf8 == 0xf0) {
      need = 3;
      min = 0x10000;
      value = a & 0x07;
    } else {
      return null;
    }
    if (i + need >= bytes.length) return null;
    for (var k = 1; k <= need; k++) {
      final cont = bytes[i + k];
      if (cont & 0xc0 != 0x80) return null;
      value = (value << 6) | (cont & 0x3f);
    }
    if (value < min || value > 0x10ffff) return null;
    if (value >= 0xd800 && value <= 0xdfff) return null;
    codes.add(value);
    i += need + 1;
  }
  return String.fromCharCodes(codes);
}

/// 全屏与 2D 小窗零重连交接时保留的输入序号快照：
/// 同一条 `desk.subscribe` 会话内 Mac 端 `InputOrder.next` 单调递增，若交接后归 1，
/// 新发的必达事件会被 Mac 当成重复旧包丢弃。
class DeskInputLinkState {
  const DeskInputLinkState({
    required this.next,
    required this.sent,
    required this.confirmed,
    required this.unacked,
  });

  final int next;
  final int sent;
  final int confirmed;
  final List<DeskWireEvent> unacked;
}

/// 一次观看里的输入。必达事件序号从 1 递增。
/// 还没被确认的，之后每个包都重带。移动按调用方的刷新合并，只留最新的一笔，确认前不重发。
class DeskInputLink {
  DeskInputLink({required this.onPacket});

  final void Function(Uint8List packet) onPacket;

  var sent = 0;
  var confirmed = 0;

  final _unacked = <DeskWireEvent>[];
  final _buttons = <int, (int, int, int)>{};
  final _keys = <int, int>{};
  DeskWireEvent? _move;
  var _moveAfter = 0;
  var _moveFresh = false;
  var _next = 1;
  var _hold = 0;

  bool get needsRetry => _unacked.isNotEmpty;
  bool get hasFreshMove => _moveFresh;

  DeskInputLinkState exportState() => DeskInputLinkState(
    next: _next,
    sent: sent,
    confirmed: confirmed,
    unacked: List<DeskWireEvent>.of(_unacked),
  );

  void restoreState(DeskInputLinkState state) {
    _unacked
      ..clear()
      ..addAll(state.unacked);
    _buttons.clear();
    _keys.clear();
    _move = null;
    _moveAfter = 0;
    _moveFresh = false;
    _next = state.next < 1 ? 1 : state.next;
    sent = state.sent;
    confirmed = state.confirmed;
    _hold = 0;
  }

  void reset() {
    _unacked.clear();
    _buttons.clear();
    _keys.clear();
    _move = null;
    _moveAfter = 0;
    _moveFresh = false;
    _next = 1;
    sent = 0;
    confirmed = 0;
    _hold = 0;
  }

  /// 确认号之前的必达事件丢掉。确认号只往前走。
  bool noteAck(int ack) {
    if (ack <= confirmed) return false;
    confirmed = ack;
    _unacked.removeWhere((event) => event.seq <= ack);
    return true;
  }

  void move(int x, int y) {
    _move = DeskWireEvent.move(x, y);
    _moveAfter = _unacked.isEmpty ? 0 : _unacked.last.seq;
    _moveFresh = true;
    for (final button in _buttons.keys.toList()) {
      final clicks = _buttons[button]!.$3;
      _buttons[button] = (x, y, clicks);
    }
  }

  void flushMove() {
    if (!_moveFresh) return;
    _emit();
  }

  void retransmit() => _emit();

  /// 一组事件进同一个包。松开和按键松开走这里，不进移动的刷新合并。
  void batch(void Function() body) {
    _hold++;
    try {
      body();
    } finally {
      _hold--;
      if (_hold == 0) _emit();
    }
  }

  void buttonDown(int button, int clicks, int x, int y) {
    _buttons[button] = (x, y, clicks);
    _reliable(DeskWireEvent.down(button: button, clicks: clicks, x: x, y: y));
  }

  void buttonUp(int button, int clicks, int x, int y) {
    _buttons.remove(button);
    _reliable(DeskWireEvent.up(button: button, clicks: clicks, x: x, y: y));
  }

  void scroll(int dx, int dy) {
    if (dx == 0 && dy == 0) return;
    _reliable(DeskWireEvent.scroll(dx: dx, dy: dy));
  }

  void keyDown(int hid, int mods) {
    _keys[hid] = mods;
    _reliable(DeskWireEvent.keyDown(hid: hid, mods: mods));
  }

  void keyUp(int hid, int mods) {
    _keys.remove(hid);
    _reliable(DeskWireEvent.keyUp(hid: hid, mods: mods));
  }

  void text(String value, int mods) {
    if (value.isEmpty) return;
    final parts = _textChunks(_sanitizeUtf8Text(value), 1000);
    if (parts.length == 1) {
      _reliable(DeskWireEvent.text(parts.first, mods));
      return;
    }
    batch(() {
      for (final part in parts) {
        _reliable(DeskWireEvent.text(part, mods));
      }
    });
  }

  /// 锁屏密码，一条必达事件：Mac 当场查锁屏，没锁就不打。
  /// 空的、一条明文装不下的不发（返回 false）：装不下的占着序号却永远发不出去。
  bool password(String value) {
    final raw = _utf8(value);
    if (raw == null || raw.isEmpty || raw.length > deskPasswordMaxBytes) {
      return false;
    }
    _reliable(DeskWireEvent.password(value));
    return true;
  }

  /// 还按着的鼠标键和键盘键各补一条松开。
  void release() {
    final buttons = _buttons.entries.toList();
    final keys = _keys.entries.toList();
    if (buttons.isEmpty && keys.isEmpty) return;
    batch(() {
      for (final entry in buttons) {
        final (x, y, clicks) = entry.value;
        buttonUp(entry.key, clicks, x, y);
      }
      for (final entry in keys) {
        keyUp(entry.key, entry.value);
      }
    });
  }

  void _reliable(DeskWireEvent event) {
    event.seq = _next++;
    sent = event.seq;
    _unacked.add(event);
    if (_hold == 0) _emit();
  }

  void _emit() {
    if (_unacked.isEmpty && !_moveFresh) return;
    final events = <DeskWireEvent>[];
    var placed = !_moveFresh;
    for (final event in _unacked) {
      if (!placed && event.seq > _moveAfter) {
        events.add(_move!);
        placed = true;
      }
      events.add(event);
    }
    if (!placed && _move != null) events.add(_move!);
    _moveFresh = false;
    for (final packet in encodeDeskPackets(events)) {
      onPacket(packet);
    }
  }
}

/// 指针移动刷出节流：起手经微任务立刻发出（零 VSync 等待，并保留同栈 move+scroll 合包），
/// 4 ms 内高频连续移动合并为一次尾包，页面释放时取消定时器。
class DeskMoveFlusher {
  DeskMoveFlusher(
    this._link, {
    this.minInterval = const Duration(milliseconds: 4),
    Duration Function()? now,
  }) : _now = now ?? _defaultClock();

  static Duration Function() _defaultClock() {
    final watch = Stopwatch()..start();
    return () => watch.elapsed;
  }

  final DeskInputLink _link;
  final Duration minInterval;
  final Duration Function() _now;
  var _microtaskPending = false;
  var _disposed = false;
  Duration? _lastFlushed;
  Timer? _timer;

  bool get hasPendingTimer => _timer != null;

  void schedule() {
    if (_disposed || _microtaskPending) return;
    _microtaskPending = true;
    scheduleMicrotask(_onMicrotask);
  }

  void _onMicrotask() {
    _microtaskPending = false;
    if (_disposed || !_link.hasFreshMove) return;
    final current = _now();
    final last = _lastFlushed;
    if (last == null || current - last >= minInterval) {
      _timer?.cancel();
      _timer = null;
      _lastFlushed = current;
      _link.flushMove();
      return;
    }
    if (_timer != null) return;
    final wait = minInterval - (current - last);
    _timer = Timer(wait, () {
      _timer = null;
      if (_disposed || !_link.hasFreshMove) return;
      _lastFlushed = _now();
      _link.flushMove();
    });
  }

  void cancel() {
    _timer?.cancel();
    _timer = null;
  }

  void dispose() {
    _disposed = true;
    cancel();
  }
}

List<String> _textChunks(String value, int maxBytes) {
  final codes = value.runes.toList();
  final out = <String>[];
  var from = 0;
  var bytes = 0;
  for (var i = 0; i < codes.length; i++) {
    final n = _runeBytes(codes[i]);
    if (bytes + n > maxBytes && i > from) {
      out.add(String.fromCharCodes(codes.sublist(from, i)));
      from = i;
      bytes = 0;
    }
    bytes += n;
  }
  if (from < codes.length) {
    out.add(String.fromCharCodes(codes.sublist(from)));
  }
  return out;
}

int _runeBytes(int rune) {
  if (rune < 0x80) return 1;
  if (rune < 0x800) return 2;
  if (rune < 0x10000) return 3;
  return 4;
}

/// 退格键的 HID 码，系统键盘删字时发它。
const deskBackspaceHid = 0x2A;

/// 隐藏输入框里垫着的几个零宽空格：框里有字，系统键盘按退格才有反应。
const deskTypingPad = '​​​​';

/// 隐藏输入框从 [before] 变成 [after]：按字符（不拆代理对）比出共同的开头，后面删掉了几个字（每个是一次退格）、
/// 新打了什么。不在每次打字后清空输入框：打得快时系统输入法还没收到清空，下一次又把前面的字带回来，
/// Mac 上就重复打出前缀。
(int deleted, String added) deskTypedDiff(String before, String after) {
  final a = before.runes.toList();
  final b = after.runes.toList();
  var same = 0;
  while (same < a.length && same < b.length && a[same] == b[same]) {
    same++;
  }
  return (a.length - same, String.fromCharCodes(b.sublist(same)));
}
