import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/chat/session_bar.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/ui/reicon.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';
import 'package:posse_mobile/workspace/models.dart';
import 'package:posse_mobile/workspace/workspace.dart';

Map<String, Object?> _tab(String id, {String? state, String? posse}) => {
  'type': 'terminal',
  'terminal': id,
  'title': id,
  'launchAgent': 'claude',
  'agentStatus': ?state == null ? null : {'state': state},
  'posseStatus': ?posse,
};

void main() {
  test('posseStatus wins for display, state still drives logic', () {
    final tabs = parseTabs('p::w', [
      _tab('a', state: 'working', posse: 'tasks'),
      _tab('b', state: 'done', posse: 'unread'),
      _tab('bg', state: 'done', posse: 'background'),
      _tab('c', state: 'working', posse: 'starting'),
      _tab('d', posse: 'lost'),
      // 旧常驻进程不给 posseStatus：照 state
      _tab('e', state: 'working'),
    ]);
    expect(tabs.map((t) => t.shown), [
      AgentState.tasks,
      AgentState.unread,
      AgentState.background,
      AgentState.starting,
      AgentState.lost,
      AgentState.working,
    ]);
    // 等任务时 state 照旧是工作中；后台等待时 state 为 done，不按忙碌处理
    expect(agentStateOf(tabs.first.state), AgentState.working);
    expect(agentStateOf(tabs[2].state), AgentState.done);
    expect(runRank(AgentState.working), greaterThan(runRank(AgentState.background)));
    expect(runRank(AgentState.background), greaterThan(runRank(AgentState.starting)));
    final zh = lookupAppLocalizations(const Locale('zh'));
    expect(tabs.map((t) => sessionDetail(zh, t)), [
      '等待任务',
      '本轮完成，还没看',
      '后台等待',
      '启动中',
      '未恢复，点开时拉起',
      '工作中',
    ]);
  });

  test('worktrees with only lost terminals still get their tabs fetched', () {
    final rows = parseWorktrees([
      {'worktreeId': 'p::a', 'liveTerminalCount': 0, 'posseTerminalCount': 2},
      // 旧常驻进程不给 posseTerminalCount：照在跑的个数
      {'worktreeId': 'p::b', 'liveTerminalCount': 1},
    ]);
    expect(rows.map((r) => (r.live, r.terminals)), [(0, 2), (1, 1)]);
  });

  testWidgets('new states paint, animated and still', (tester) async {
    for (final still in [false, true]) {
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: MediaQuery(
            data: MediaQueryData(disableAnimations: still),
            child: const Row(
              children: [
                StatusHex(state: AgentState.starting),
                StatusHex(state: AgentState.tasks),
                StatusHex(state: AgentState.background),
                StatusHex(state: AgentState.unread),
                StatusHex(state: AgentState.lost),
              ],
            ),
          ),
        ),
      );
      await tester.pump(const Duration(milliseconds: 500));
      expect(tester.takeException(), isNull);
      expect(find.byType(StatusHex), findsNWidgets(5));
    }
    // 离开后计时器停掉，测试不会报还有挂着的计时器
    await tester.pumpWidget(const SizedBox());
  });

  test('tab frames replace the list and end keeps the caller list', () {
    final tabs = tabsFromFrame('p::w', {
      'type': 'snapshot',
      'tabs': [
        {
          'type': 'terminal',
          'terminal': 't1',
          'title': 'claude',
          'launchAgent': 'claude',
          'agentStatus': {
            'state': 'waiting',
            'toolName': 'Bash',
            'interactivePrompt':
                '{"approval":{"tool":"Bash","summary":"go test"}}',
            'providerSession': {'id': 's1', 'transcriptPath': '/tmp/s1.jsonl'},
          },
        },
        {
          'type': 'terminal',
          'terminal': 't2',
          'title': 'grok',
          'launchAgent': 'grok',
        },
      ],
    });
    expect(tabs, isNotNull);
    expect(tabs!.first.eligible, isTrue);
    expect(tabs.first.state, 'waiting');
    expect(tabs.first.sessionId, 's1');
    expect(tabs.last.eligible, isFalse);
    expect(tabsFromFrame('p::w', {'type': 'end'}), isNull);
    expect(tabsFromFrame('p::w', {'type': 'updated'}), isNull);
  });

  test('parseTabs reads lark flag and defaults to false', () {
    final tabs = parseTabs('p1::w1', [
      {
        'type': 'terminal',
        'terminal': 't1',
        'title': 'Dev Group',
        'launchAgent': 'antigravity',
        'lark': true,
      },
      {
        'type': 'terminal',
        'terminal': 't2',
        'title': 'Local Session',
        'launchAgent': 'claude',
      },
    ]);
    expect(tabs, hasLength(2));
    expect(tabs[0].lark, isTrue);
    expect(tabs[1].lark, isFalse);
  });

  testWidgets('AgentTile shows lark badge only when lark is true', (
    tester,
  ) async {
    for (final brightness in Brightness.values) {
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(brightness),
          home: const Scaffold(
            body: Row(
              children: [
                AgentTile(agent: 'antigravity', lark: true),
                AgentTile(agent: 'claude', lark: false),
              ],
            ),
          ),
        ),
      );
      expect(find.byKey(const Key('agent-tile-lark-badge')), findsOneWidget);
    }
  });

  testWidgets('SessionTitle renders background wait label and muted clock', (
    tester,
  ) async {
    final tab = parseTabs('p::w', [
      _tab('bg', state: 'done', posse: 'background'),
    ]).single;
    for (final still in [false, true]) {
      final theme = posseTheme(Brightness.dark);
      await tester.pumpWidget(
        MaterialApp(
          theme: theme,
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: MediaQuery(
            data: MediaQueryData(disableAnimations: still),
            child: Scaffold(body: SessionTitle(tab: tab)),
          ),
        ),
      );
      expect(find.text('后台等待'), findsOneWidget);
      final icon = tester.widget<ReiconView>(find.byType(ReiconView));
      expect(icon.icon, Reicons.clock);
      expect(icon.color, theme.extension<PosseColors>()!.muted);
    }
  });
}
