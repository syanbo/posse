import 'dart:convert';
import 'dart:math';

import 'package:image_picker/image_picker.dart' show XFile;

import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../terminal/frames.dart';

enum SendOutcome { accepted, refused, unknown, macUpdateRequired }

/// [raw] 是终端模拟器要写进 PTY 的原始字节。对话输入走 [text]，由服务端按 UTF-8 写入。
/// 带 [raw] 时也按 UTF-8 解出一份 text：不认 raw 的旧版 Posse 照样收得到按键。
/// [keys] 是一串按键，电脑一个一个写、中间隔一小会儿（`rawKeys`）；不认它的旧版 Posse 按 raw 一次写。
/// [requestId] 可选，供响应丢失重发时触发电脑端短期幂等去重；旧版 Posse 会自动忽略未知字段。
Future<SendOutcome> sendTerminal(
  PhoneRpc rpc, {
  required String terminal,
  String text = '',
  List<int>? raw,
  List<List<int>>? keys,
  String? expectedSessionId,
  bool requireSessionGuard = false,
  String? requestId,
  required bool enter,
}) async {
  if (requireSessionGuard && (expectedSessionId?.isEmpty ?? true)) {
    return SendOutcome.refused;
  }
  if (keys != null) raw = [for (final k in keys) ...k];
  try {
    // 旧版会忽略新参数；独立方法能在写入前确认 Mac 支持校验。
    final method = requireSessionGuard
        ? 'terminal.sendForSession'
        : 'terminal.send';
    final result = await rpc.call(method, {
      'terminal': terminal,
      'expectedSessionId': ?expectedSessionId,
      if (requestId != null && requestId.isNotEmpty) 'requestId': requestId,
      if (keys != null) 'rawKeys': [for (final k in keys) base64.encode(k)],
      if (raw != null) ...{
        'raw': base64.encode(raw),
        'text': utf8.decode(raw, allowMalformed: true),
      } else
        'text': text,
      'enter': enter,
      'requireWriteSettlement': true,
    });
    final send = result['send'];
    if (send is! Map) return SendOutcome.unknown;
    final settlement = send['writeSettlement'];
    final outcome = settlement is Map ? settlement['outcome'] : null;
    if (send['accepted'] == true && outcome == 'accepted') {
      return SendOutcome.accepted;
    }
    if (outcome == 'unknown') return SendOutcome.unknown;
    if (send['accepted'] == false || outcome == 'refused') {
      return SendOutcome.refused;
    }
    return SendOutcome.unknown;
  } on RpcException catch (error) {
    if (requireSessionGuard && error.missingMethod) {
      return SendOutcome.macUpdateRequired;
    }
    return SendOutcome.unknown;
  } catch (_) {
    return SendOutcome.unknown;
  }
}

String sendOutcomeText(AppLocalizations l, SendOutcome outcome) =>
    switch (outcome) {
      SendOutcome.accepted => '',
      SendOutcome.refused => l.chatSendRefused,
      SendOutcome.unknown => l.chatSendUnknown,
      SendOutcome.macUpdateRequired => l.chatSendRequiresMacUpdate,
    };

/// 返回中断当前活跃 Agent 生成轮次的软停原始字节（与桌面端 `agent.SendPolicy.StopKeyBytes` 一致）：
/// Grok TUI 运行中忽略 Escape，需发 Ctrl-C（0x03）；其余 Agent 一律发 Escape（0x1b）。
List<int> softStopKeyBytes(String? agent) {
  final norm = (agent ?? '').trim().toLowerCase();
  if (norm == 'grok') return const [0x03];
  return const [0x1b];
}

const _chatUploadChunkSize = 256 * 1024;

/// 经 `session.chat.upload.{begin,chunk,commit,abort}` 分块上传内存字节到设备隔离暂存区，返回 `staged` 句柄。
Future<String> uploadChatQueueBytes(
  PhoneRpc rpc, {
  required String name,
  required List<int> bytes,
  void Function(double done)? onProgress,
}) async {
  final size = bytes.length;
  final begun = await rpc.call('session.chat.upload.begin', {
    'name': name.isNotEmpty ? name : 'attachment.bin',
    'size': size,
  });
  final staged = (begun['staged'] as String? ?? '').trim();
  if (staged.isEmpty) {
    throw RpcException('bad_response', 'chat upload missing staged handle');
  }
  try {
    var offset = 0;
    while (offset < size) {
      final end = min(offset + _chatUploadChunkSize, size);
      await rpc.call('session.chat.upload.chunk', {
        'staged': staged,
        'offset': offset,
        'content': base64Encode(bytes.sublist(offset, end)),
      });
      offset = end;
      onProgress?.call(size == 0 ? 1.0 : min(offset / size, 0.99));
    }
    await rpc.call('session.chat.upload.commit', {'staged': staged});
    onProgress?.call(1.0);
    return staged;
  } catch (_) {
    try {
      await rpc.call('session.chat.upload.abort', {'staged': staged});
    } catch (_) {}
    rethrow;
  }
}

/// 经 `session.chat.upload.{begin,chunk,commit,abort}` 流式上传本地文件，返回 `staged` 句柄。
Future<String> uploadChatQueueFile(
  PhoneRpc rpc,
  XFile file, {
  required String name,
  void Function(double done)? onProgress,
}) async {
  final size = await file.length();
  final begun = await rpc.call('session.chat.upload.begin', {
    'name': name.isNotEmpty ? name : 'attachment.bin',
    'size': size,
  });
  final staged = (begun['staged'] as String? ?? '').trim();
  if (staged.isEmpty) {
    throw RpcException('bad_response', 'chat upload missing staged handle');
  }
  try {
    var offset = 0;
    await for (final chunk in file.openRead()) {
      for (var start = 0; start < chunk.length; start += _chatUploadChunkSize) {
        final end = min(start + _chatUploadChunkSize, chunk.length);
        final part = chunk.sublist(start, end);
        await rpc.call('session.chat.upload.chunk', {
          'staged': staged,
          'offset': offset,
          'content': base64Encode(part),
        });
        offset += part.length;
        onProgress?.call(size == 0 ? 1.0 : min(offset / size, 0.99));
      }
    }
    await rpc.call('session.chat.upload.commit', {'staged': staged});
    onProgress?.call(1.0);
    return staged;
  } catch (_) {
    try {
      await rpc.call('session.chat.upload.abort', {'staged': staged});
    } catch (_) {}
    rethrow;
  }
}

/// 清空 agent 的输入框，再执行一条斜杠命令（/compact）。[write] 往终端里写一串按键。
/// 三步之间各隔 [gap]（与电脑端 `agent.ClaudeSlashEnterDelay` 300ms 策略一致）：挨得太近时 Claude Code
/// 把回车和前面的字当成同一次粘贴，命令留在输入框里不执行（实测清空后马上写命令、120ms 后回车，斜杠菜单开着、没提交）。
Future<SendOutcome> sendAgentCommand(
  Future<SendOutcome> Function(List<int> raw) write,
  String command, {
  Duration gap = const Duration(milliseconds: 300),
}) async {
  for (var i = 0; i < 2; i++) {
    final cleared = await write(clearLines());
    if (cleared != SendOutcome.accepted) return cleared;
  }
  await Future<void>.delayed(gap);
  final typed = await write(utf8.encode(command));
  if (typed != SendOutcome.accepted) return typed;
  await Future<void>.delayed(gap);
  return write(const [0x0d]);
}
