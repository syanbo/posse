import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/history/history.dart';
import 'package:posse_mobile/history/models.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/workspace/models.dart';

final _zh = lookupAppLocalizations(const Locale('zh'));

class _PagingRpc implements PhoneRpc {
  _PagingRpc(this.handler);

  final Future<Map<String, Object?>> Function(
    String method,
    Map<String, Object?> params,
  )
  handler;
  final calls = <(String, Map<String, Object?>)>[];

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) {
    calls.add((method, Map<String, Object?>.from(params)));
    return handler(method, params);
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _PagingModel extends PosseAppModel {
  _PagingModel(
    this._fakeRpc, {
    HostStatusInfo? initialStatus,
    this.ensureStatusFn,
  }) : super(
         store: MemoryPairingStore(),
         settingsStore: MemorySettingsStore(),
       ) {
    hostStatus = initialStatus;
  }

  PhoneRpc? _fakeRpc;
  final Future<HostStatusInfo?> Function()? ensureStatusFn;

  @override
  PhoneRpc? get rpc => _fakeRpc;

  void setFakeRpc(PhoneRpc? next, {bool notify = true}) {
    _fakeRpc = next;
    if (notify) notifyListeners();
  }

  @override
  Future<HostStatusInfo?> ensureHostStatus({
    Duration timeout = const Duration(seconds: 3),
  }) async {
    if (hostStatus != null) return hostStatus;
    if (ensureStatusFn != null) {
      hostStatus = await ensureStatusFn!();
    }
    return hostStatus;
  }
}

const _pagedHostStatus = HostStatusInfo(
  platform: 'darwin',
  arch: 'arm64',
  edition: 'full',
  managed: false,
  version: '0.2.9',
  commit: 'test',
  serverCapabilities: {'posse.history.page.v1'},
);

Map<String, Object?> _sessJson(
  String id,
  String title, {
  String agent = 'claude',
  String cwd = '/repo/a',
  String path = '',
  DateTime? updatedAt,
}) => {
  'agent': agent,
  'id': id,
  'title': title,
  'cwd': cwd,
  'path': path.isEmpty ? '/p/$id.jsonl' : path,
  'updatedAt': (updatedAt ?? DateTime.now()).toUtc().toIso8601String(),
  'messages': 3,
  'model': 'claude-opus-5-5',
  'effort': 'high',
  'lastMsg': {'role': 'assistant', 'text': '最后一句'},
};

void main() {
  test('HistorySession parses reserved preview fields, filters Go zero time, and builds canonical keys', () {
    final s = HistorySession.fromJson({
      'agent': 'codex',
      'id': 'cx-1',
      'title': 'T',
      'cwd': '/repo',
      'path': '/p/part-2.jsonl',
      'updatedAt': '0001-01-01T00:00:00Z',
      'messages': 2,
      'model': 'gpt-5.4',
      'effort': 'high',
      'lastMsg': {'role': 'assistant', 'text': '完成'},
      'prevMsg': {'role': 'user', 'text': '继续'},
    })!;
    expect(s.updatedAt, isNull);
    expect(s.model, 'gpt-5.4');
    expect(s.effort, 'high');
    expect(s.lastMsg?.text, '完成');
    expect(s.prevMsg?.text, '继续');
    expect(historySessionKey(s), 'codex:cx-1');

    final cl = HistorySession.fromJson({
      'agent': 'claude',
      'id': 'same-id',
      'title': 'C',
      'path': '/p/a.jsonl',
    })!;
    expect(historySessionKey(cl), 'claude:/p/a.jsonl');
  });

  test('computeHistoryTimeBounds matches groupHistory calendar boundaries', () {
    final now = DateTime(2026, 3, 9, 10, 0);
    final bounds = computeHistoryTimeBounds(now);
    final cases = <(DateTime, int, String)>[
      (DateTime(2026, 3, 9, 8, 0), 0, _zh.historyToday),
      (DateTime(2026, 3, 8, 15, 0), 1, _zh.historyYesterday),
      (DateTime(2026, 3, 3, 12, 0), 2, _zh.historyLast7Days), // days == 6
      (DateTime(2026, 3, 2, 12, 0), 3, _zh.historyLast30Days), // days == 7
      (DateTime(2026, 2, 8, 12, 0), 3, _zh.historyLast30Days), // days == 29
      (DateTime(2026, 2, 7, 12, 0), 4, _zh.historyOlder), // days == 30
    ];
    for (final (dt, wantIdx, wantLabel) in cases) {
      expect(historyTimeBucketIndex(dt, bounds), wantIdx);
      final grouped = groupHistory(_zh, [
        HistorySession(
          agent: 'claude',
          id: 'id',
          title: 't',
          cwd: '',
          branch: '',
          updatedAt: dt,
          messages: 1,
          path: '',
        ),
      ], now);
      expect(grouped.single.$1, wantLabel);
    }
  });

  testWidgets('cold start waits for ensureHostStatus before sending history.list (never limit: 0)', (
    tester,
  ) async {
    final statusCompleter = Completer<HostStatusInfo?>();
    final rpc = _PagingRpc((method, params) async {
      if (method == 'history.list') {
        return {
          'sessions': [_sessJson('s1', '今天第一条')],
          'total': 1,
          'hasMore': false,
          'timeCounts': [1, 0, 0, 0, 0],
          'status': {'indexing': false},
        };
      }
      return {};
    });
    final model = _PagingModel(
      rpc,
      initialStatus: null,
      ensureStatusFn: () => statusCompleter.future,
    );

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: HistoryScreen(model: model),
      ),
    );
    await tester.pump();
    // status.get 未返回前绝不抢发 history.list
    expect(rpc.calls.where((c) => c.$1 == 'history.list'), isEmpty);

    statusCompleter.complete(_pagedHostStatus);
    await tester.pumpAndSettle();

    final listCalls = rpc.calls.where((c) => c.$1 == 'history.list').toList();
    expect(listCalls, hasLength(1));
    expect(listCalls.single.$2['limit'], 60);
    expect(listCalls.single.$2['staleOk'], isTrue);
    expect(listCalls.single.$2['compactPreview'], isTrue);
    expect(listCalls.single.$2['timeBounds'], isA<List<int>>());
    expect(find.text('今天第一条'), findsOneWidget);
  });

  testWidgets('time buckets support direct old bucket open and independent sentinel paging', (
    tester,
  ) async {
    final now = DateTime.now();
    final oldAt = DateTime(now.year, now.month, now.day - 40);
    final rpc = _PagingRpc((method, params) async {
      if (method != 'history.list') return {};
      // 1) 展开“1 个月前”直拉请求
      if (params['beforeMs'] != null && params['afterMs'] == null) {
        return {
          'sessions': [_sessJson('old-1', '旧月第一条', updatedAt: oldAt)],
          'total': 1,
          'hasMore': false,
          'status': {'indexing': false},
        };
      }
      // 2) “今天”桶续拉第 2 页
      if (params['cursor'] == 'cur-today-1') {
        return {
          'sessions': [_sessJson('t2', '今天第二条', updatedAt: now)],
          'total': 2,
          'hasMore': false,
          'status': {'indexing': false},
        };
      }
      // 3) 首屏：今天有 2 条但本页只给 1 条，1 个月前有 1 条未下发
      return {
        'sessions': [_sessJson('t1', '今天第一条', updatedAt: now)],
        'total': 3,
        'hasMore': true,
        'nextCursor': 'cur-today-1',
        'timeCounts': [2, 0, 0, 0, 1],
        'status': {'indexing': false},
      };
    });
    final model = _PagingModel(rpc, initialStatus: _pagedHostStatus);

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: HistoryScreen(model: model),
      ),
    );
    await tester.pumpAndSettle();

    // 今天桶尾部哨兵自动触发续拉，拿到 t1 和 t2
    expect(find.text('今天第一条'), findsOneWidget);
    expect(find.text('今天第二条'), findsOneWidget);
    // 点开“1 个月前”直拉该桶
    expect(find.text('1 个月前'), findsOneWidget);
    await tester.tap(find.text('1 个月前'));
    await tester.pumpAndSettle();
    expect(find.text('旧月第一条'), findsOneWidget);
  });

  testWidgets('folder view auto-backfills partial first open group and switch button reloads', (
    tester,
  ) async {
    final now = DateTime.now();
    final rpc = _PagingRpc((method, params) async {
      if (method != 'history.list') return {};
      if (params['exactCwds'] != null) {
        return {
          'sessions': [
            _sessJson('a1', '项目A-1', cwd: '/repo/a', updatedAt: now),
            _sessJson('a2', '项目A-2', cwd: '/repo/a', updatedAt: now),
          ],
          'total': 2,
          'hasMore': false,
          'status': {'indexing': false},
        };
      }
      if (params['includeFolders'] == true) {
        // 首屏全局仅返回项目 A 的 1 条，但项目 A 总共有 2 条（默认展开第 1 组），应自动补拉 exactCwds
        return {
          'sessions': [
            _sessJson('a1', '项目A-1', cwd: '/repo/a', updatedAt: now),
          ],
          'total': 3,
          'hasMore': false,
          'folders': [
            {
              'cwd': '/repo/a',
              'count': 2,
              'latestAt': now.toUtc().toIso8601String(),
            },
            {
              'cwd': '/repo/b',
              'count': 1,
              'latestAt': now
                  .subtract(const Duration(hours: 1))
                  .toUtc()
                  .toIso8601String(),
            },
          ],
          'status': {'indexing': false},
        };
      }
      return {
        'sessions': [_sessJson('a1', '项目A-1', cwd: '/repo/a', updatedAt: now)],
        'total': 1,
        'hasMore': false,
        'timeCounts': [1, 0, 0, 0, 0],
        'status': {'indexing': false},
      };
    });
    final model = _PagingModel(rpc, initialStatus: _pagedHostStatus);
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p::a',
        'repo': 'Alpha',
        'displayName': 'main',
        'path': '/repo/a',
        'isMainWorktree': true,
      },
    ]);

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: HistoryScreen(model: model),
      ),
    );
    await tester.pumpAndSettle();

    // 切到“按文件夹”分组：必须重发 includeFolders 请求并自动补拉默认展开的首组 Alpha
    await tester.tap(find.byTooltip('按时间分组，点按文件夹'));
    await tester.pumpAndSettle();

    expect(find.text('Alpha'), findsOneWidget);
    expect(find.text('项目A-1'), findsOneWidget);
    expect(find.text('项目A-2'), findsOneWidget);
    expect(
      rpc.calls.any(
        (c) =>
            c.$1 == 'history.list' &&
            c.$2['exactCwds'] is List &&
            (c.$2['exactCwds'] as List).contains('/repo/a'),
      ),
      isTrue,
    );
  });

  testWidgets('staleOk empty indexing response automatically refreshes when indexing finishes', (
    tester,
  ) async {
    var attempt = 0;
    final rpc = _PagingRpc((method, params) async {
      if (method != 'history.list') return {};
      attempt++;
      if (attempt == 1) {
        return {
          'sessions': const <Object?>[],
          'total': 0,
          'hasMore': false,
          'timeCounts': [0, 0, 0, 0, 0],
          'status': {'indexing': true},
        };
      }
      return {
        'sessions': [_sessJson('fresh-1', '索引完成后出现')],
        'total': 1,
        'hasMore': false,
        'timeCounts': [1, 0, 0, 0, 0],
        'status': {'indexing': false},
      };
    });
    final model = _PagingModel(rpc, initialStatus: _pagedHostStatus);

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: HistoryScreen(model: model),
      ),
    );
    await tester.pumpAndSettle();
    expect(attempt, 1);

    // 推进 2.1 秒触发 indexing 静默跟进刷新
    await tester.pump(const Duration(milliseconds: 2100));
    await tester.pumpAndSettle();
    expect(attempt, 2);
    expect(find.text('索引完成后出现'), findsOneWidget);
  });

  test('historyFolderLabel matches trailing slash workspace root', () {
    final label = historyFolderLabel(
      _zh,
      '/repo/a',
      const [('/repo/a/', 'Posse')],
    );
    expect(label, 'Posse');
  });

  testWidgets('热升级换 rpc 期间等待 ensureHostStatus 会切到新连接而非卡死转圈', (tester) async {
    final statusGate = Completer<HostStatusInfo?>();
    final rpc1 = _PagingRpc((method, params) async => throw RpcException('closed', 'closed'));
    final rpc2 = _PagingRpc((method, params) async {
      if (method != 'history.list') return {};
      return {
        'sessions': [_sessJson('quic-1', '热升级后加载成功')],
        'total': 1,
        'hasMore': false,
        'timeCounts': [1, 0, 0, 0, 0],
        'status': {'indexing': false},
      };
    });
    final model = _PagingModel(
      rpc1,
      initialStatus: null,
      ensureStatusFn: () => statusGate.future,
    );

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: HistoryScreen(model: model),
      ),
    );
    await tester.pump();

    // 模拟 WS→QUIC 热升级：先切换 rpc1 -> rpc2（hadRpc 从 true 到 true，不触发 reconnected），再结束旧 status.get
    model.hostStatus = _pagedHostStatus;
    model.setFakeRpc(rpc2);
    statusGate.complete(null);
    await tester.pumpAndSettle();

    expect(find.text('热升级后加载成功'), findsOneWidget);
    expect(rpc1.calls.where((c) => c.$1 == 'history.list'), isEmpty);
    expect(rpc2.calls.where((c) => c.$1 == 'history.list').length, 1);
  });

  testWidgets('项目详情页 cwd 接入 timeBounds 分桶，不瀑布拉穿全库且组头计数准确', (tester) async {
    final now = DateTime.now();
    final rpc = _PagingRpc((method, params) async {
      if (method != 'history.list') return {};
      return {
        'sessions': [
          for (var i = 0; i < 3; i++)
            _sessJson(
              'today-$i',
              '今天项-$i',
              cwd: '/repo/a',
              updatedAt: now.subtract(Duration(minutes: i + 1)),
            ),
        ],
        'total': 123,
        'hasMore': true,
        'nextCursor': 'cur-1',
        'timeCounts': [3, 0, 0, 120, 0],
        'status': {'indexing': false},
      };
    });
    final model = _PagingModel(rpc, initialStatus: _pagedHostStatus);

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: Scaffold(body: HistoryScreen(model: model, cwd: '/repo/a')),
      ),
    );
    await tester.pumpAndSettle();

    final listCalls = rpc.calls.where((c) => c.$1 == 'history.list').toList();
    expect(listCalls.length, 1);
    expect(listCalls.first.$2['cwd'], '/repo/a');
    expect(listCalls.first.$2['timeBounds'], isA<List<Object?>>());
    expect(find.text('3'), findsOneWidget);
    expect(find.text('120'), findsOneWidget);
  });

  testWidgets('文件夹视图 indexing 2 秒静默补拉保留已补拉齐的首组不闪烁回退', (tester) async {
    var seedCalls = 0;
    var exactCalls = 0;
    final rpc = _PagingRpc((method, params) async {
      if (method != 'history.list') return {};
      if (params['includeFolders'] == true) {
        seedCalls++;
        return {
          'sessions': [
            _sessJson('seed-1', '种子1', cwd: '/repo/alpha'),
            _sessJson('seed-2', '种子2', cwd: '/repo/alpha'),
          ],
          'total': 10,
          'hasMore': false,
          'folders': [
            {
              'cwd': '/repo/alpha',
              'count': 10,
              'latestAt': DateTime.now().toIso8601String(),
            },
          ],
          'status': {'indexing': seedCalls == 1},
        };
      }
      if (params['exactCwds'] != null) {
        exactCalls++;
        return {
          'sessions': [
            for (var i = 0; i < 10; i++)
              _sessJson('alpha-$i', '补齐条目-$i', cwd: '/repo/alpha'),
          ],
          'total': 10,
          'hasMore': false,
          'status': {'indexing': false},
        };
      }
      return {};
    });
    final model = _PagingModel(rpc, initialStatus: _pagedHostStatus);
    model.updateSettings((s) => s.historyByFolder = true);

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: HistoryScreen(model: model),
      ),
    );
    await tester.pumpAndSettle();
    expect(seedCalls, 1);
    expect(exactCalls, 1);
    expect(find.text('补齐条目-0'), findsOneWidget);

    // 推进 2.1 秒触发 indexing 静默补拉：不应重置回 2 条也不应重发 exactCwds
    await tester.pump(const Duration(milliseconds: 2100));
    await tester.pumpAndSettle();
    expect(seedCalls, 2);
    expect(exactCalls, 1);
    expect(find.text('补齐条目-0'), findsOneWidget);
  });

  testWidgets('哨兵触发遇闪断写入错误态并在重连后自动清除续拉，不锁死静态加载中', (tester) async {
    var page2Calls = 0;
    final firstPageGate = Completer<Map<String, Object?>>();
    final rpc = _PagingRpc((method, params) async {
      if (method != 'history.list') return {};
      if (params['cursor'] == 'cur-p2') {
        page2Calls++;
        return {
          'sessions': [_sessJson('t-61', '第2页条目')],
          'total': 61,
          'hasMore': false,
          'status': {'indexing': false},
        };
      }
      return firstPageGate.future;
    });
    final model = _PagingModel(rpc, initialStatus: _pagedHostStatus);

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: HistoryScreen(model: model),
      ),
    );
    // 先释放首屏，再在 _LoadMoreSentinel 挂载帧前切换 rpc=null 模拟哨兵触发瞬间闪断
    firstPageGate.complete({
      'sessions': [_sessJson('t-1', '首屏条目')],
      'total': 61,
      'hasMore': true,
      'nextCursor': 'cur-p2',
      'timeCounts': [61, 0, 0, 0, 0],
      'status': {'indexing': false},
    });
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
    model.setFakeRpc(null);
    await tester.pump();
    await tester.pump();
    expect(page2Calls, 0);
    // 尾行进入可重试错误态而非静态加载中
    expect(find.text(_zh.commonRetry), findsOneWidget);

    // 恢复连接后自动清错并触发哨兵续拉第 2 页
    model.setFakeRpc(rpc);
    await tester.pumpAndSettle();
    expect(page2Calls, 1);
    expect(find.text('第2页条目'), findsOneWidget);
  });

  testWidgets('列表下滑后切换时间/文件夹分组会自动回到顶部', (tester) async {
    final now = DateTime.now();
    final rpc = _PagingRpc((method, params) async {
      if (method != 'history.list') return {};
      if (params['includeFolders'] == true) {
        return {
          'sessions': [
            for (var i = 0; i < 30; i++)
              _sessJson(
                'f-$i',
                '文件夹项-$i',
                cwd: '/repo/alpha',
                updatedAt: now.subtract(Duration(minutes: i + 1)),
              ),
          ],
          'total': 30,
          'hasMore': false,
          'folders': [
            {
              'cwd': '/repo/alpha',
              'count': 30,
              'latestAt': now.toIso8601String(),
            },
          ],
          'status': {'indexing': false},
        };
      }
      return {
        'sessions': [
          for (var i = 0; i < 30; i++)
            _sessJson(
              't-$i',
              '时间项-$i',
              cwd: '/repo/alpha',
              updatedAt: now.subtract(Duration(minutes: i + 1)),
            ),
        ],
        'total': 30,
        'hasMore': false,
        'timeCounts': [30, 0, 0, 0, 0],
        'status': {'indexing': false},
      };
    });
    final model = _PagingModel(rpc, initialStatus: _pagedHostStatus);

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: HistoryScreen(model: model),
      ),
    );
    await tester.pumpAndSettle();

    final listView = tester.widget<CustomScrollView>(
      find.byType(CustomScrollView),
    );
    final controller = listView.controller!;
    controller.jumpTo(400);
    await tester.pumpAndSettle();
    expect(controller.offset, greaterThan(0));

    // 点击顶栏切换分组按钮（时间 -> 文件夹），新分组列表应回到顶部
    await tester.tap(find.byTooltip(_zh.historyByTimeTip));
    await tester.pumpAndSettle();

    expect(controller.offset, 0);
    expect(find.text('文件夹项-0'), findsOneWidget);
  });

  testWidgets(
    '390x844 viewport with 60 first-page items sends only 1 history.list without scrolling and fetches page 2 only after scrolling to bottom',
    (tester) async {
      tester.view.physicalSize = const Size(390, 844);
      tester.view.devicePixelRatio = 1.0;
      addTearDown(tester.view.reset);

      final now = DateTime.now();
      final rpc = _PagingRpc((method, params) async {
        if (method != 'history.list') return {};
        final cursor = params['cursor'];
        if (cursor == null) {
          return {
            'sessions': [
              for (var i = 0; i < 60; i++)
                _sessJson(
                  'p1-$i',
                  '首页会话-$i',
                  updatedAt: now.subtract(Duration(seconds: i + 1)),
                ),
            ],
            'total': 180,
            'hasMore': true,
            'nextCursor': 'cur_page_2',
            'timeCounts': [180, 0, 0, 0, 0],
            'status': {'indexing': false},
          };
        }
        if (cursor == 'cur_page_2') {
          return {
            'sessions': [
              for (var i = 0; i < 60; i++)
                _sessJson(
                  'p2-$i',
                  '第二页会话-$i',
                  updatedAt: now.subtract(Duration(minutes: 2, seconds: i + 1)),
                ),
            ],
            'total': 180,
            'hasMore': true,
            'nextCursor': 'cur_page_3',
            'status': {'indexing': false},
          };
        }
        return {
          'sessions': [
            _sessJson(
              'p3-0',
              '第三页会话-0',
              updatedAt: now.subtract(const Duration(minutes: 5)),
            ),
          ],
          'total': 180,
          'hasMore': false,
          'status': {'indexing': false},
        };
      });
      final model = _PagingModel(rpc, initialStatus: _pagedHostStatus);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: HistoryScreen(model: model),
        ),
      );
      await tester.pumpAndSettle();

      // 0 滚动状态下绝不瀑布拉穿第 2 页 / 第 3 页
      final initialCalls = rpc.calls
          .where((c) => c.$1 == 'history.list')
          .toList();
      expect(initialCalls.length, 1);
      expect(initialCalls.single.$2['cursor'], isNull);
      expect(find.text('首页会话-0'), findsOneWidget);
      expect(find.text('第二页会话-0'), findsNothing);

      // 用户滚动到底部后触发第 2 页加载，且不会自动连环拉穿第 3 页
      final scrollView = tester.widget<CustomScrollView>(
        find.byType(CustomScrollView),
      );
      final controller = scrollView.controller!;
      controller.jumpTo(controller.position.maxScrollExtent);
      await tester.pumpAndSettle();

      final afterScrollCalls = rpc.calls
          .where((c) => c.$1 == 'history.list')
          .toList();
      expect(afterScrollCalls.length, 2);
      expect(afterScrollCalls[1].$2['cursor'], 'cur_page_2');
      // 再往下滚动一屏进入第 2 页条目确认渲染出来
      controller.jumpTo(controller.offset + 300);
      await tester.pumpAndSettle();
      expect(find.text('第二页会话-0'), findsOneWidget);
      expect(
        rpc.calls.where((c) => c.$1 == 'history.list').length,
        2,
      );
    },
  );
}
