import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/chat/echo.dart';
import 'package:posse_mobile/chat/models.dart';
import 'package:posse_mobile/chat/send.dart';
import 'package:posse_mobile/terminal/frames.dart';

ChatMessage user(String id, DateTime at) => ChatMessage(
  id: id,
  role: 'user',
  blocks: const [ChatBlock(type: 'text', text: 'x')],
  timestamp: at.millisecondsSinceEpoch,
  source: 'transcript',
);

void main() {
  final now = DateTime(2026, 10, 18, 21);

  test('新出现的用户消息按顺序认领最早的回显', () {
    final echoes = LocalEchoes();
    final old = user('u0', now.subtract(const Duration(hours: 1)));
    expect(echoes.reconcile([old], now: now), isFalse);
    final first = echoes.add('一', now: now);
    echoes.add('二', now: now);
    // 已经见过的旧消息不认领
    expect(echoes.reconcile([old], now: now), isFalse);
    expect(echoes.items, hasLength(2));
    expect(
      echoes.reconcile([
        old,
        user('u1', now.add(const Duration(seconds: 2))),
      ], now: now),
      isTrue,
    );
    expect(echoes.items.single.text, '二');
    expect(echoes.items.contains(first), isFalse);
  });

  test('往上翻出来的更早消息不认领，电脑时钟慢一点也认', () {
    final echoes = LocalEchoes()..add('一', now: now);
    echoes.reconcile([
      user('older', now.subtract(const Duration(minutes: 10))),
    ], now: now);
    expect(echoes.items, hasLength(1));
    echoes.reconcile([
      user('skewed', now.subtract(const Duration(seconds: 5))),
    ], now: now);
    expect(echoes.isEmpty, isTrue);
  });

  test('一直等不到的回显过一阵撤掉', () {
    final echoes = LocalEchoes()..add('一', now: now);
    expect(
      echoes.reconcile(const [], now: now.add(const Duration(minutes: 6))),
      isTrue,
    );
    expect(echoes.isEmpty, isTrue);
  });

  // 清空、命令、回车之间各隔 300ms：挨着发时 Claude Code 把回车当成粘贴的一部分，/exit 留在输入框里
  testWidgets('a slash command waits between clearing, typing and enter', (
    tester,
  ) async {
    final sent = <List<int>>[];
    final done = sendAgentCommand((raw) async {
      sent.add(raw);
      return SendOutcome.accepted;
    }, '/exit');
    await tester.pump();
    expect(sent, [clearLines(), clearLines()]);
    await tester.pump(const Duration(milliseconds: 299));
    expect(sent, hasLength(2));
    await tester.pump(const Duration(milliseconds: 1));
    expect(sent.last, '/exit'.codeUnits);
    await tester.pump(const Duration(milliseconds: 300));
    expect(sent.last, [0x0d]);
    expect(await done, SendOutcome.accepted);
  });

  testWidgets('a refused command is not followed by enter', (tester) async {
    final sent = <List<int>>[];
    final done = sendAgentCommand((raw) async {
      sent.add(raw);
      return raw.length == 5 ? SendOutcome.refused : SendOutcome.accepted;
    }, '/exit');
    await tester.pump(const Duration(seconds: 1));
    expect(sent, hasLength(3));
    expect(await done, SendOutcome.refused);
  });
}
