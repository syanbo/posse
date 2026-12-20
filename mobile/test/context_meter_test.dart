import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/context_meter.dart';
import 'package:posse_mobile/chat/send.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/terminal/frames.dart';
import 'package:posse_mobile/usage/usage.dart';
import 'package:posse_mobile/workspace/models.dart';

SessionTab _tab(String agent, String state) => SessionTab(
  worktreeId: 'w',
  title: agent,
  terminalId: 't1',
  agent: agent,
  state: state,
  sessionId: 's1',
);

void main() {
  final model = PosseAppModel(
    store: MemoryPairingStore(),
    settingsStore: MemorySettingsStore(),
  );

  testWidgets('shows the context share and rereads when a turn ends', (
    tester,
  ) async {
    var reads = 0;
    var percent = 42;
    Future<void> show(SessionTab tab) async {
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: ContextMeter(
              tab: tab,
              model: model,
              read: (_) async {
                reads++;
                return percent;
              },
            ),
          ),
        ),
      );
      await tester.pump();
    }

    await show(_tab('claude', 'working'));
    expect(find.text('42%'), findsOneWidget);
    // 和前面的状态文字同一个样式，写明字重，放进顶栏也不会继承标题的粗体
    expect(
      tester.widget<Text>(find.text('42%')).style!.fontWeight,
      FontWeight.w400,
    );
    percent = 81;
    await show(_tab('claude', 'idle'));
    expect(reads, 2);
    expect(find.text('81%'), findsOneWidget);
  });

  testWidgets('Antigravity shows tokens and offers compact without a percent', (
    tester,
  ) async {
    Future<void> show(String agent) async {
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: ContextMeter(
              tab: _tab(agent, 'idle'),
              model: model,
              read: (_) async => 12345,
            ),
          ),
        ),
      );
      await tester.pump();
    }

    await show('antigravity');
    expect(find.textContaining('12,345'), findsOneWidget);
    expect(find.textContaining('%'), findsNothing);
    await tester.tap(find.byKey(const Key('context-meter')));
    await tester.pumpAndSettle();
    expect(find.byType(BottomSheet), findsOneWidget);
    await tester.tapAt(const Offset(4, 4));
    await tester.pumpAndSettle();
    await show('codex');
    expect(find.text('12345%'), findsOneWidget);
  });

  testWidgets('agents without usage records show nothing', (tester) async {
    var reads = 0;
    await tester.pumpWidget(
      MaterialApp(
        home: ContextMeter(
          tab: _tab('grok', 'idle'),
          model: model,
          read: (_) async {
            reads++;
            return 10;
          },
        ),
      ),
    );
    await tester.pump();
    expect(reads, 0);
    expect(find.textContaining('%'), findsNothing);
  });

  // 点用量问要不要压缩：取消什么也不发；确认后先清空输入框，再发 /compact 加回车
  testWidgets('tapping the meter asks, then clears the input and compacts', (
    tester,
  ) async {
    final sent = <List<int>>[];
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: ContextMeter(
            tab: _tab('claude', 'idle'),
            model: model,
            read: (_) async => 83,
            send: (tab, raw) async {
              expect(tab.terminalId, 't1');
              sent.add(raw);
              return SendOutcome.accepted;
            },
          ),
        ),
      ),
    );
    await tester.pump();
    await tester.tap(find.byKey(const Key('context-meter')));
    await tester.pumpAndSettle();
    expect(find.text('压缩上下文？'), findsOneWidget);
    await tester.tap(find.text('取消'));
    await tester.pumpAndSettle();
    expect(sent, isEmpty);

    await tester.tap(find.byKey(const Key('context-meter')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('压缩'));
    await tester.pumpAndSettle();
    await tester.pump(const Duration(seconds: 1));
    // 清空两次、命令、回车分开写，回车不跟着命令一起进去
    expect(sent, [
      clearLines(),
      clearLines(),
      '/compact'.codeUnits,
      [0x0d],
    ]);
  });

  test('resolveContextQuotaDisplay 共享模型池提至标题行，避免同池双窗重名', () {
    final l = lookupAppLocalizations(const Locale('zh'));

    // Antigravity：两个窗口均为 Gemini Models（5h + 每周）
    final agy = resolveContextQuotaDisplay(l, const [
      UsageWindow(name: 'Gemini Models', minutes: 300, percent: 6),
      UsageWindow(name: 'Gemini Models', minutes: 10080, percent: 8),
    ]);
    expect(agy.poolTitle, 'Gemini Models');
    expect(agy.rows.map((r) => r.label).toList(), [
      l.usageWindowFiveHours,
      l.usageWindowWeek,
    ]);

    // Claude / Codex：无名总额度窗口直接按周期展示
    final claude = resolveContextQuotaDisplay(l, const [
      UsageWindow(minutes: 300, percent: 12),
      UsageWindow(minutes: 10080, percent: 34),
    ]);
    expect(claude.poolTitle, isEmpty);
    expect(claude.rows.map((r) => r.label).toList(), [
      l.usageWindowFiveHours,
      l.usageWindowWeek,
    ]);

    // Grok：Auto / API 分池经 windowName 映射为本地化池名
    final grok = resolveContextQuotaDisplay(l, const [
      UsageWindow(name: 'Auto', percent: 100),
      UsageWindow(name: 'API', percent: 20),
    ]);
    expect(grok.poolTitle, isEmpty);
    expect(grok.rows.map((r) => r.label).toList(), [
      l.usageGrokModels,
      l.usageOtherModels,
    ]);

    // 英文 locale 与单窗场景（不提 poolTitle，走 windowName 带池名 + 周期）
    final en = lookupAppLocalizations(const Locale('en'));
    final agyEn = resolveContextQuotaDisplay(en, const [
      UsageWindow(name: 'Gemini Models', minutes: 300, percent: 6),
      UsageWindow(name: 'Gemini Models', minutes: 10080, percent: 8),
    ]);
    expect(agyEn.poolTitle, 'Gemini Models');
    expect(agyEn.rows.map((r) => r.label).toList(), [
      en.usageWindowFiveHours,
      en.usageWindowWeek,
    ]);
    final single = resolveContextQuotaDisplay(en, const [
      UsageWindow(name: 'Gemini Models', minutes: 300, percent: 6),
    ]);
    expect(single.poolTitle, isEmpty);
    expect(single.rows.single.label, 'Gemini Models 5 Hours');
  });
}
