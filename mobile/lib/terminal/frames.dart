import 'dart:convert';
import 'dart:typed_data';

import '../l10n/l10n.dart';

const termFrameMagic = 0x74;
const termFrameVersion = 1;
const termOpOutput = 1;
const termOpSnapshotStart = 2;
const termOpSnapshotChunk = 3;
const termOpSnapshotEnd = 4;

class TermFrame {
  const TermFrame({
    required this.op,
    required this.sid,
    required this.seq,
    required this.payload,
  });

  final int op;
  final int sid;
  final int seq;
  final Uint8List payload;
}

TermFrame? parseTermFrame(Uint8List bytes) {
  if (bytes.length < 16) return null;
  if (bytes[0] != termFrameMagic || bytes[1] != termFrameVersion) return null;
  final data = ByteData.sublistView(bytes);
  final hi = data.getUint32(8, Endian.little);
  final lo = data.getUint32(12, Endian.little);
  return TermFrame(
    op: bytes[2],
    sid: data.getUint32(4, Endian.little),
    seq: (hi << 32) | lo,
    payload: Uint8List.sublistView(bytes, 16),
  );
}

class TermBytes {
  const TermBytes.output(this.bytes, {this.seq = 0})
    : snapshot = false,
      cols = 0,
      rows = 0,
      epoch = 0;
  const TermBytes.snapshot(
    this.bytes, {
    this.cols = 0,
    this.rows = 0,
    this.seq = 0,
    this.epoch = 0,
  }) : snapshot = true;

  final Uint8List bytes;
  final bool snapshot;

  /// 快照时终端的列数、行数（快照开头的元数据里带着），电脑布局按它排；不知道时为 0。
  final int cols;
  final int rows;

  /// 流字节序号与终端纪元（用于检测后台丢帧缺口与 `posse.termresume.v1` 增量续接）。
  final int seq;
  final int epoch;
}

/// 把 Orca 的 16 字节头帧收成「要写进终端的一段字节」。
/// 快照按 start/chunk/end 拼好再一次性写入，输出帧原样交出。
///
/// 换尺寸时新旧两个订阅会短暂同时在推，只收 [sid] 那一路。还不知道新订阅的编号时先攒着，
/// 知道以后（[accept]）再按顺序放出来，第一份快照不会丢。
class TermAssembler {
  final BytesBuilder _chunks = BytesBuilder(copy: false);
  var _open = false;
  var _cols = 0;
  var _rows = 0;
  var _seq = 0;
  var _epoch = 0;
  int? _sid;
  var _waiting = false; // 换了订阅、还不知道新编号
  final _pending = <TermFrame>[];

  /// 换订阅时调用：之后的帧先攒着，等 [accept] 告诉收哪一路。
  void expect() {
    _sid = null;
    _waiting = true;
    _pending.clear();
    _chunks.clear();
    _open = false;
  }

  /// 只收编号为 [sid] 的帧，返回之前攒下的这一路的内容。
  List<TermBytes> accept(int sid) {
    _sid = sid;
    _waiting = false;
    final out = <TermBytes>[];
    for (final frame in _pending) {
      if (frame.sid != sid) continue;
      final piece = _frame(frame);
      if (piece != null) out.add(piece);
    }
    _pending.clear();
    return out;
  }

  TermBytes? add(Uint8List raw) {
    final frame = parseTermFrame(raw);
    if (frame == null) return null;
    if (_waiting) {
      _pending.add(frame);
      return null;
    }
    if (_sid != null && frame.sid != _sid) return null;
    return _frame(frame);
  }

  TermBytes? _frame(TermFrame frame) {
    switch (frame.op) {
      case termOpSnapshotStart:
        _chunks.clear();
        _open = true;
        _cols = 0;
        _rows = 0;
        _seq = frame.seq;
        _epoch = 0;
        try {
          final meta = jsonDecode(utf8.decode(frame.payload));
          if (meta is Map) {
            if (meta['cols'] is num) _cols = (meta['cols'] as num).toInt();
            if (meta['rows'] is num) _rows = (meta['rows'] as num).toInt();
            if (meta['seq'] is num) _seq = (meta['seq'] as num).toInt();
            if (meta['epoch'] is num) _epoch = (meta['epoch'] as num).toInt();
          }
        } catch (_) {}
        return null;
      case termOpSnapshotChunk:
        if (_open) _chunks.add(frame.payload);
        return null;
      case termOpSnapshotEnd:
        if (!_open) return null;
        _open = false;
        final bytes = _chunks.toBytes();
        _chunks.clear();
        return TermBytes.snapshot(
          bytes,
          cols: _cols,
          rows: _rows,
          seq: _seq,
          epoch: _epoch,
        );
      case termOpOutput:
        if (_open || frame.payload.isEmpty) return null;
        return TermBytes.output(
          Uint8List.fromList(frame.payload),
          seq: frame.seq,
        );
      default:
        return null;
    }
  }
}

class TermKey {
  const TermKey(this.id, this.bytes);

  /// 键的代号，快捷键栏的顺序按它存盘。早先的键用键帽文字当代号，存过的设置照样认。
  final String id;
  final List<int> bytes;

  /// 键帽上的文字：清空、空格按界面语言写，其余就是代号。
  String label(AppLocalizations l) => switch (id) {
    clearInputKey => l.terminalKeyClear,
    spaceKey => l.terminalKeySpace,
    _ => id,
  };
}

/// 程序开着光标键应用模式（DECCKM）时，方向键、Home、End 换成 ESC O 开头的编码：
/// htop 这类 ncurses 程序只认这种，键帽上写死的 ESC [ A 按了没反应。
List<int> cursorKeysApp(List<int> bytes) {
  if (bytes.length == 3 &&
      bytes[0] == 0x1b &&
      bytes[1] == 0x5b &&
      'ABCDHF'.codeUnits.contains(bytes[2])) {
    return [0x1b, 0x4f, bytes[2]];
  }
  return bytes;
}

/// 立即发送的键帽 ⌃↩。U+FE0E 让 ↩ 按文字画：手机字体里没有它时会退到 emoji 字体，画成彩色图标。
const sendNowLabel = '⌃↩\uFE0E';

/// 清空输入框的键的代号。按下后由终端页按有没有 agent 发 [clearLines] 或只清当前行。
const clearInputKey = 'clear';

/// 空格键的代号（多选菜单勾选、翻页等场景使用，发 ASCII 0x20）。
const spaceKey = 'Space';

/// 清空 agent 的多行输入框：Ctrl+E 到行尾、Ctrl+U 删到行首，再退格并到上一行，重复下去。
/// Claude Code 和 Codex 的 Ctrl+U 都只删当前这一行；光标一般在最后一行，往上删 [lines] 行就清空了，
/// 输入框已经空了时多出来的退格不起作用。一次只能 20 行（59 字节）：Claude Code 2.1.310 实测一次收到
/// 超过 64 字节就当成粘贴、整串丢掉，要清更多行就分几次发。不用连按两次 Esc：Claude 干活时那是打断。
List<int> clearLines([int lines = 20]) => [
  0x05,
  0x15,
  for (var i = 1; i < lines; i++) ...const [0x7f, 0x05, 0x15],
];

/// Grok 2.x（原 Cursor Agent 统一壳）把一次读到的几个按键当成一段输入，[clearLines] 一起发时 Ctrl+U、退格原样插进输入框，
/// 要一个键一个键地送（电脑那边隔 20ms 写一个，见 `terminal.send` 的 `rawKeys`）。别的 agent 一次发完。
bool sendsKeysOneByOne(String? agent) => agent == 'grok';

/// 判断 `working → idle` 的整份快照重订阅是否应该推迟，避免用户正在滑动或翻看历史时撞上
/// 同步快照回放和清屏冻帧：
/// - 正在滚动（拖动/惯性）一律推迟；
/// - 主屏有回滚且已滚离底部时推迟，直到回到最底部停稳再补刷。
bool shouldDeferFreshSnapshot({
  required bool scrolling,
  required bool atBottom,
  required bool isAlternate,
  required bool hasScrollback,
}) {
  if (scrolling) return true;
  if (!isAlternate && hasScrollback && !atBottom) return true;
  return false;
}

/// 退出 agent 的旧键帽代号：保留用于把旧设置里的 Exit 原地迁移到 [quickCommandsKey]。
const exitAgentLabel = 'Exit';

/// 快捷命令面板键的代号与键帽文字（仅在运行 agent 的终端显示，普通 shell 隐藏）。
const quickCommandsKey = 'commands';
const quickCommandsLabel = '/';

/// 常用提示词片段抽屉键代号（所有终端含普通 shell 均可用）。
const snippetsKey = 'snippets';

/// 软键盘上方的专用键。方向键是 VT 的 A/B/C/D，不带回车。
const termKeys = <TermKey>[
  TermKey('Esc', [0x1b]),
  TermKey('Tab', [0x09]),
  TermKey('Enter', [0x0d]),
  // Claude Code 的 chat:sendNow：干活时排着队的消息马上交给模型，不等这一轮做完。
  // 键帽照它的默认绑定 Ctrl+Enter 写，但那要 kitty 键盘协议，手机终端发不出来，发的是同样绑定的 Ctrl+X Ctrl+S
  TermKey(sendNowLabel, [0x18, 0x13]),
  TermKey('⇧Tab', [0x1b, 0x5b, 0x5a]),
  // Alt+M（ESC m）：触发 agent 追问
  TermKey('⌥M', [0x1b, 0x6d]),
  TermKey('^C', [0x03]),
  // 清空输入框，实际发的见 [clearLines]。不用 ^C：agent 干活时它是打断
  TermKey(clearInputKey, [0x05, 0x15]),
  TermKey('↑', [0x1b, 0x5b, 0x41]),
  TermKey('↓', [0x1b, 0x5b, 0x42]),
  TermKey('←', [0x1b, 0x5b, 0x44]),
  TermKey('→', [0x1b, 0x5b, 0x43]),
  // 紧跟方向键之后，方便多选菜单里上下移动后直接按空格勾选
  TermKey(spaceKey, [0x20]),
];

/// Claude Code 每条回复前的圆点是 ⏺（U+23FA）。手机的等宽字体里没有它，iOS 退到 Apple Color Emoji，
/// 画成一个蓝底的按钮图标；换成同宽的 ●（U+25CF）。两个都是三字节 UTF-8，长度不变。
/// 输出是分块来的，一个字符可能被切在两块之间，切开的前半截留到下一块再接上。
class BulletFix {
  final _carry = <int>[];

  static const _from = [0xe2, 0x8f, 0xba];
  static const _to = [0xe2, 0x97, 0x8f];

  Uint8List apply(Uint8List chunk) {
    final input = _carry.isEmpty
        ? chunk
        : Uint8List.fromList([..._carry, ...chunk]);
    _carry.clear();
    var end = input.length;
    // 末尾是 ⏺ 的前一两个字节时先留着
    if (end >= 1 && input[end - 1] == _from[0]) {
      end -= 1;
    } else if (end >= 2 &&
        input[end - 2] == _from[0] &&
        input[end - 1] == _from[1]) {
      end -= 2;
    }
    _carry.addAll(input.sublist(end));
    Uint8List? out;
    for (var i = 0; i + 2 < end; i++) {
      if (input[i] == _from[0] &&
          input[i + 1] == _from[1] &&
          input[i + 2] == _from[2]) {
        out ??= Uint8List.fromList(input.sublist(0, end));
        out.setRange(i, i + 3, _to);
        i += 2;
      }
    }
    return out ??
        (end == input.length ? input : Uint8List.sublistView(input, 0, end));
  }
}

/// flterm 在每次布局后都按算出来的格子数改本地终端，哪怕只是页面推入、键盘弹起途中的一瞬间很小的尺寸。
/// 备用屏幕（Claude Code 的全屏界面）缩小时被裁掉的格子回不来，agent 又只重画变了的格子，
/// 所以本地尺寸只要变过，回到能用的尺寸时就得重新订阅拿一份快照，哪怕和上次订阅的一样大。
class ResizeGate {
  int cols = 0;
  int rows = 0;
  var _dirty = false;

  /// 本地尺寸变过。动画途中的尺寸不逐个 [report]（等稳定下来才报），但本地内容已经按它们裁过了。
  void changed() => _dirty = true;
  bool get isDirty => _dirty;

  /// 记下 flterm 报上来的尺寸，返回要不要按 [cols]、[rows] 重新订阅。
  bool report(int c, int r) {
    if (c == cols && r == rows && !_dirty) return false;
    // 太小的尺寸不订阅（常驻进程会按它排版），但本地内容已经被裁过了
    if (c < 20 || r < 8) {
      _dirty = true;
      return false;
    }
    cols = c;
    rows = r;
    _dirty = false;
    return true;
  }

  /// 电脑布局时本地终端按电脑的尺寸排，手机这块的列数另算（[set]），不走 [report]。
  void set(int c, int r) {
    cols = c;
    rows = r;
  }
}
