import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/files/files.dart';
import 'package:posse_mobile/history/history.dart';
import 'package:posse_mobile/history/models.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';

final zh = lookupAppLocalizations(const Locale('zh'));
final en = lookupAppLocalizations(const Locale('en'));

void main() {
  test('parses list and search results', () {
    final list = parseHistory({
      'sessions': [
        {
          'agent': 'claude',
          'id': 's1',
          'title': ' 修登录 ',
          'cwd': '/Users/x/Apps/posse',
          'branch': 'main',
          'updatedAt': '2026-10-18T10:00:00Z',
          'messages': 12,
          'path': '/p/s1.jsonl',
          'children': [
            {
              'agent': 'claude',
              'id': 'child',
              'title': '子任务',
              'path': '/p/child.jsonl',
            },
          ],
        },
        {'agent': 'codex'}, // 没有 ID 的不要
      ],
    });
    expect(list, hasLength(1));
    expect(list.single.title, '修登录');
    expect(list.single.children, hasLength(1));
    expect(list.single.children.single.id, 'child');
    expect(list.single.children.single.title, '子任务');
    expect(list.single.folder, 'posse');
    expect(list.single.updatedAt!.isUtc, isFalse);
    final hits = parseHistory({
      'hits': [
        {'agent': 'grok', 'id': 'g', 'snippet': '  命中的那句 '},
      ],
    });
    expect(hits.single.snippet, '命中的那句');
  });

  test('groups by day like the desktop history page', () {
    final now = DateTime(2026, 10, 18, 9);
    HistorySession at(DateTime t) => HistorySession(
      agent: 'claude',
      id: '$t',
      title: '',
      cwd: '',
      branch: '',
      updatedAt: t,
      messages: 0,
      path: '',
    );
    final groups = groupHistory(zh, [
      at(DateTime(2026, 10, 18, 8)),
      at(DateTime(2026, 10, 17, 23)),
      at(DateTime(2026, 10, 14)),
      at(DateTime(2026, 10, 1)),
      at(DateTime(2026, 8, 1)),
    ], now);
    expect(groups.map((g) => g.$1), ['今天', '昨天', '最近 7 天', '最近 30 天', '1 个月前']);
  });

  test('a tree follows its newest child when grouping by day', () {
    final now = DateTime(2026, 10, 18, 9);
    HistorySession at(String id, DateTime t, [List<HistorySession>? kids]) =>
        HistorySession(
          agent: 'claude',
          id: id,
          title: '',
          cwd: '/work/app',
          branch: '',
          updatedAt: t,
          messages: 0,
          path: '',
          children: kids ?? const [],
        );
    final parent = at('parent', DateTime(2026, 8, 1), [
      at('kid', DateTime(2026, 10, 18, 8)),
    ]);
    final other = at('other', DateTime(2026, 10, 17));
    final groups = groupHistory(zh, [other, parent], now);
    expect(groups.map((g) => g.$1), ['今天', '昨天']);
    expect(groups.first.$2.single.id, 'parent');
    expect(parent.updatedAt, DateTime(2026, 8, 1));
    expect(parent.latest, DateTime(2026, 10, 18, 8));
    final folders = groupHistoryByFolder(zh, [other, parent], const []);
    expect(folders.single.$2.map((s) => s.id), ['parent', 'other']);
  });

  test('time label', () {
    final now = DateTime(2026, 10, 18, 9, 30);
    expect(historyTime(zh, null, now, h24: true), '');
    expect(
      historyTime(zh, DateTime(2026, 10, 18, 9, 29, 30), now, h24: true),
      '刚刚',
    );
    expect(
      historyTime(zh, DateTime(2026, 10, 18, 9, 10), now, h24: true),
      '20 分钟前',
    );
    expect(
      historyTime(zh, DateTime(2026, 10, 18, 7, 5), now, h24: true),
      '07:05',
    );
    expect(historyTime(zh, DateTime(2026, 9, 3), now, h24: true), '9月3日');
    expect(historyTime(zh, DateTime(2025, 9, 3), now, h24: true), '2025年9月3日');
    expect(
      historyTime(en, DateTime(2026, 10, 18, 9, 29, 30), now, h24: true),
      'Just now',
    );
    expect(
      historyTime(en, DateTime(2026, 10, 18, 9, 10), now, h24: true),
      '20 min ago',
    );
    expect(
      historyTime(en, DateTime(2026, 10, 18, 7, 5), now, h24: true),
      '07:05',
    );
    expect(historyTime(en, DateTime(2026, 9, 3), now, h24: true), 'Sep 3');
    expect(
      historyTime(en, DateTime(2025, 9, 3), now, h24: true),
      'Sep 3, 2025',
    );
    // 12 小时制只改今天的时刻
    final morning = DateTime(2026, 10, 18, 7, 5);
    expect(historyTime(en, morning, now, h24: false), '7:05 AM');
    expect(historyTime(zh, morning, now, h24: false), '上午7:05');
    expect(historyTime(zh, DateTime(2026, 9, 3), now, h24: false), '9月3日');
  });

  test('ago text', () {
    final now = DateTime(2026, 10, 18, 9, 30);
    String ago(AppLocalizations l, Duration d) =>
        agoText(l, now.subtract(d), now);
    expect(ago(zh, const Duration(seconds: 59)), '刚刚');
    expect(ago(zh, const Duration(minutes: 1)), '1 分钟前');
    expect(ago(zh, const Duration(minutes: 59)), '59 分钟前');
    expect(ago(zh, const Duration(hours: 1)), '1 小时前');
    expect(ago(zh, const Duration(hours: 23, minutes: 59)), '23 小时前');
    expect(ago(zh, const Duration(days: 3)), '3 天前');
    expect(ago(en, const Duration(seconds: 59)), 'Just now');
    expect(ago(en, const Duration(minutes: 1)), '1 min ago');
    expect(ago(en, const Duration(hours: 1)), '1 hr ago');
    expect(ago(en, const Duration(hours: 5)), '5 hr ago');
    expect(ago(en, const Duration(days: 1)), '1 day ago');
    expect(ago(en, const Duration(days: 3)), '3 days ago');
  });

  test('orderedHistoryAgents defaults antigravity first and follows custom order', () {
    expect(historyAgents, ['', 'antigravity', 'claude', 'codex', 'grok', 'opencode']);
    expect(orderedHistoryAgents(const []), historyAgents);
    expect(
      orderedHistoryAgents(const ['codex', 'antigravity', 'unknown', 'codex']),
      ['', 'codex', 'antigravity', 'claude', 'grok', 'opencode'],
    );
  });

  testWidgets(
    'disconnected HistoryScreen and FileViewer do not throw context.l10n initState FlutterError',
    (tester) async {
      final model = _DisconnectedModel();
      addTearDown(model.dispose);
      Widget wrap(Widget child) => MaterialApp(
        theme: posseTheme(Brightness.light),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        locale: const Locale('zh'),
        home: child,
      );

      await tester.pumpWidget(wrap(HistoryScreen(model: model)));
      await tester.pump();
      expect(tester.takeException(), isNull);
      expect(find.text('还没连上电脑'), findsOneWidget);

      await tester.pumpWidget(
        wrap(FileViewer(model: model, worktree: 'w', path: '/a.txt')),
      );
      await tester.pump();
      expect(tester.takeException(), isNull);
      expect(find.text('还没连上电脑'), findsOneWidget);

      await tester.pumpWidget(
        wrap(FileViewer(model: model, worktree: 'w', path: '/')),
      );
      await tester.pump();
      expect(tester.takeException(), isNull);
      expect(find.text('还没连上电脑'), findsOneWidget);
    },
  );
}

class _DisconnectedModel extends PosseAppModel {
  _DisconnectedModel()
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());
  @override
  PhoneRpc? get rpc => null;
}
