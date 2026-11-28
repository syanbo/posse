import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/session_bar.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';
import 'package:posse_mobile/workspace/models.dart';
import 'package:posse_mobile/workspace/session_actions.dart';

void main() {
  test('parseTabs reads pinned, parked, and parked sessionId', () {
    final tabs = parseTabs('p1::w1', [
      {
        'type': 'terminal',
        'terminal': 't1',
        'title': 'Fixed Chat',
        'launchAgent': 'claude',
        'posseStatus': 'parked',
        'pinned': true,
        'parked': true,
        'sessionId': 'sid-123',
      },
      {
        'type': 'terminal',
        'terminal': 't2',
        'title': 'Live Session',
        'launchAgent': 'codex',
        'pinned': true,
        'agentStatus': {
          'state': 'working',
          'agentType': 'codex',
          'providerSession': {'id': 'sid-456'},
        },
      },
    ]);

    expect(tabs, hasLength(2));
    expect(tabs[0].pinned, isTrue);
    expect(tabs[0].parked, isTrue);
    expect(tabs[0].sessionId, 'sid-123');
    expect(tabs[0].eligible, isFalse);
    expect(tabs[0].shown, AgentState.none);

    expect(tabs[1].pinned, isTrue);
    expect(tabs[1].parked, isFalse);
    expect(tabs[1].sessionId, 'sid-456');
    expect(tabs[1].eligible, isTrue);
  });

  test('HostStatusInfo.pinSupported reflects pin capability conservatively', () {
    expect(const HostStatusInfo().pinSupported, isFalse);
    expect(
      const HostStatusInfo(capabilities: {'desk', 'models'}).pinSupported,
      isFalse,
    );
    expect(
      const HostStatusInfo(capabilities: {'desk', 'pin'}).pinSupported,
      isTrue,
    );
  });

  testWidgets('AgentTile, SessionTitle, and action sheets reflect pinned state and capability', (
    tester,
  ) async {
    ConfirmChoice? result;
    String? moreAction;
    final pinnedTab = SessionTab(
      worktreeId: 'p1::w1',
      terminalId: 't1',
      title: 'Sticky Session',
      agent: 'claude',
      pinned: true,
    );
    final unpinnedTab = SessionTab(
      worktreeId: 'p1::w1',
      terminalId: 't2',
      title: 'Normal Session',
      agent: 'codex',
    );
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          appBar: AppBar(title: SessionTitle(tab: pinnedTab)),
          body: Builder(
            builder: (context) => Column(
              children: [
                const AgentTile(agent: 'claude', pinned: true, parked: true),
                ElevatedButton(
                  onPressed: () async {
                    result = await showPosseConfirmChoice(
                      context,
                      title: 'Close',
                      body: 'Body',
                      confirm: 'Close',
                      secondary: 'Pin and Close',
                      tone: ConfirmTone.danger,
                    );
                  },
                  child: const Text('open'),
                ),
                ElevatedButton(
                  onPressed: () async {
                    await showSessionMore(
                      context,
                      tab: unpinnedTab,
                      supportsPin: false,
                    );
                  },
                  child: const Text('more-legacy'),
                ),
                ElevatedButton(
                  onPressed: () async {
                    moreAction = await showSessionMore(
                      context,
                      tab: unpinnedTab,
                      supportsPin: true,
                    );
                  },
                  child: const Text('more-unpinned'),
                ),
                ElevatedButton(
                  onPressed: () async {
                    moreAction = await showSessionMore(
                      context,
                      tab: pinnedTab,
                      supportsPin: true,
                    );
                  },
                  child: const Text('more-pinned'),
                ),
              ],
            ),
          ),
        ),
      ),
    );

    // 顶栏 SessionTitle 内的 AgentTile 必须传入 pinned=true
    final titleTile = tester.widget<AgentTile>(
      find.descendant(
        of: find.byType(SessionTitle),
        matching: find.byType(AgentTile),
      ),
    );
    expect(titleTile.pinned, isTrue);
    expect(titleTile.parked, isFalse);

    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    expect(find.text('Pin and Close'), findsOneWidget);
    await tester.tap(find.text('Pin and Close'));
    await tester.pumpAndSettle();
    expect(result, ConfirmChoice.secondary);

    // 不支持 pin 的旧电脑隐藏「固定会话」入口
    await tester.tap(find.text('more-legacy'));
    await tester.pumpAndSettle();
    expect(find.text('固定会话'), findsNothing);
    expect(find.text('关闭会话'), findsOneWidget);
    await tester.tapAt(const Offset(10, 10));
    await tester.pumpAndSettle();

    // 更多菜单返回显式 'pin' / 'unpin' 意图，而非易在跨端竞态下反转的切换动作
    await tester.tap(find.text('more-unpinned'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('固定会话'));
    await tester.pumpAndSettle();
    expect(moreAction, 'pin');

    await tester.tap(find.text('more-pinned'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('取消固定'));
    await tester.pumpAndSettle();
    expect(moreAction, 'unpin');
  });
}
