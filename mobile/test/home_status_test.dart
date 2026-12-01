import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/protocol/link.dart';
import 'package:posse_mobile/protocol/pairing.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/workspace/models.dart';
import 'package:posse_mobile/workspace/workspace.dart';
import 'package:posse_mobile/ui/reicon.dart';
import 'reicon_finder.dart';

class _HomeFakeRpc implements PhoneRpc {
  _HomeFakeRpc(this.handler);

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
    Duration timeout = const Duration(seconds: 20),
  }) {
    calls.add((method, Map<String, Object?>.from(params)));
    return handler(method, params);
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _HomeTestModel extends PosseAppModel {
  _HomeTestModel({this.fakeRpc})
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  PhoneRpc? fakeRpc;

  @override
  PhoneRpc? get rpc => fakeRpc;
}

void main() {
  testWidgets('project rows show the icon set on the desktop sidebar', (
    tester,
  ) async {
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'posse',
        'displayName': 'posse',
        'path': '/Users/x/posse',
        'isMainWorktree': true,
        'repoIcon': {'text': '🚀'},
      },
      {
        'worktreeId': 'p2::w2',
        'repo': 'chat',
        'displayName': 'chat',
        'path': '/Users/x/chat',
        'isMainWorktree': true,
        // 还没连上取不了图片：先显示文件夹
        'repoIcon': {'image': 'p2-1.png'},
      },
    ]);
    expect(model.worktrees[1].iconImage, 'p2-1.png');
    await tester.pumpWidget(
      ListenableBuilder(
        listenable: model,
        builder: (_, _) => MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: WorkspaceScreen(model: model),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('🚀'), findsOneWidget);
    expect(
      find.byWidgetPredicate(
        (w) => w is ReiconView && w.icon == Reicons.folder,
      ),
      findsOneWidget,
    );
  });

  testWidgets('disconnect status lives in the computer pill, list stays put', (
    tester,
  ) async {
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'posse',
        'displayName': 'main',
        'path': '/Users/x/posse',
        'isMainWorktree': true,
      },
    ]);
    // 连上过、断线后后台在重连：有 link，没有 rpc
    model.link = _droppedLink();

    Future<Offset> projectAt() async {
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: WorkspaceScreen(model: model),
        ),
      );
      // 转圈一直在动，按时间推进
      await tester.pump(const Duration(milliseconds: 400));
      return tester.getTopLeft(find.text('posse').last);
    }

    // 没连上：电脑胶囊写全状态，点不了的历史、新建收起来；重连失败的报错不另外浮一条
    final before = await projectAt();
    expect(find.text('连接断开，正在重连…'), findsOneWidget);
    expect(find.byTooltip('历史'), findsNothing);
    model.error = '和电脑的连接断开了，正在重连';
    final after = await projectAt();
    expect(after, before);
    expect(find.text('和电脑的连接断开了，正在重连'), findsNothing);

    model.connecting = true;
    await projectAt();
    expect(find.text('正在连接电脑…'), findsOneWidget);
    expect(
      tester.getSize(find.text('正在连接电脑…')).width,
      greaterThanOrEqualTo(13.0 * 6),
    );
  });

  testWidgets(
    'workspace rows follow the desktop sidebar and the meta switches',
    (tester) async {
      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
      );
      model.worktrees = parseWorktrees([
        {
          'worktreeId': 'p1::w1',
          'repo': 'posse',
          'displayName': 'posse',
          'path': '/Users/x/posse',
          'branch': 'main',
          'isMainWorktree': true,
        },
        {
          'worktreeId': 'p1::w2',
          'repo': 'posse',
          'displayName': 'login',
          'path': '/Users/x/.posse/worktrees/posse/login',
          'branch': 'feat/login',
          'isWorktree': true,
        },
        {
          'worktreeId': 'p1::w3',
          'repo': 'posse',
          'displayName': 'fix-crash',
          'path': '/Users/x/elsewhere',
          'branch': 'fix-crash',
          'isWorktree': true,
        },
      ]);
      model.link = _droppedLink();
      Future<void> pump() async {
        await tester.pumpWidget(
          MaterialApp(
            theme: posseTheme(Brightness.dark),
            home: WorkspaceScreen(model: model),
          ),
        );
        await tester.pump(const Duration(milliseconds: 400));
      }

      await pump();
      expect(find.text('主工作区'), findsOneWidget);
      expect(find.text('login'), findsOneWidget);
      // 分支和名字不同才写；加进来的 worktree 名字就是分支，不再写一遍
      expect(find.text('feat/login'), findsOneWidget);
      expect(find.text('fix-crash'), findsOneWidget);
      expect(find.text('main'), findsOneWidget);
      expect(find.text('~/posse'), findsOneWidget);
      expect(
        find.byWidgetPredicate(
          (w) => w is ReiconView && w.icon == Reicons.branch,
        ),
        findsNWidgets(2),
      );

      model.updateSettings((s) {
        s.projectMetaHidden = true;
        s.workspaceMetaHidden = true;
      });
      await pump();
      expect(find.text('~/posse'), findsNothing);
      expect(find.text('feat/login'), findsNothing);
      expect(find.text('main'), findsNothing);
      expect(find.text('login'), findsOneWidget);
    },
  );

  testWidgets('workspace rows fold their sessions and remember it', (
    tester,
  ) async {
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.saved = SavedComputers(
      computers: [SavedComputer(id: 'k', code: '')],
      active: 'k',
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'posse',
        'displayName': 'posse',
        'path': '/Users/x/posse',
        'isMainWorktree': true,
      },
      {
        'worktreeId': 'p1::w2',
        'repo': 'posse',
        'displayName': 'login',
        'path': '/Users/x/.posse/worktrees/posse/login',
        'isWorktree': true,
      },
    ]);
    model.tabs = {
      'p1::w1': const [
        SessionTab(worktreeId: 'p1::w1', title: 'shell-a', terminalId: 't1'),
      ],
      'p1::w2': const [
        SessionTab(worktreeId: 'p1::w2', title: 'shell-b', terminalId: 't2'),
      ],
    };
    Future<void> pump() async {
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: WorkspaceScreen(model: model),
        ),
      );
      await tester.pumpAndSettle();
    }

    await pump();
    expect(find.text('shell-a').hitTestable(), findsOneWidget);
    await tester.tap(find.text('主工作区'));
    await pump();
    expect(model.isWorkspaceCollapsed('p1::w1'), isTrue);
    expect(find.text('shell-a').hitTestable(), findsNothing);
    expect(find.text('shell-b').hitTestable(), findsOneWidget);
    expect(
      SavedComputers.decode(model.saved.encode())
          .computers
          .single
          .collapsedWorkspaces,
      ['p1::w1'],
    );
    await tester.tap(find.text('主工作区'));
    await pump();
    expect(find.text('shell-a').hitTestable(), findsOneWidget);
  });

  test('running order sorts once, then only inserts new sessions', () {
    final ranks = {'a': 1, 'b': 5, 'c': 3, 'd': 1};
    int rank(String id) => ranks[id]!;
    var order = updateRunOrder(null, ['a', 'b', 'c', 'd'], rank);
    expect(order, ['b', 'c', 'a', 'd']);
    // 状态变了不挪
    ranks['a'] = 5;
    order = updateRunOrder(order, ['a', 'b', 'c', 'd'], rank);
    expect(order, ['b', 'c', 'a', 'd']);
    // 新会话插到同状态那一段末尾；关掉的去掉
    ranks['e'] = 3;
    order = updateRunOrder(order, ['a', 'b', 'd', 'e'], rank);
    expect(order, ['b', 'a', 'e', 'd']);
    // 排头降了档也不挡住：新的工作中会话接在同档的 e 后面，不插到 b 前面
    ranks['b'] = 0;
    ranks['f'] = 3;
    order = updateRunOrder(order, ['a', 'b', 'd', 'e', 'f'], rank);
    expect(order, ['b', 'a', 'e', 'f', 'd']);
  });

  testWidgets('running view lists agent sessions with where they live', (
    tester,
  ) async {
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'posse',
        'displayName': 'posse',
        'path': '/Users/x/posse',
        'isMainWorktree': true,
      },
      {
        'worktreeId': 'p1::w2',
        'repo': 'posse',
        'displayName': 'login',
        'path': '/Users/x/.posse/worktrees/posse/login',
        'isWorktree': true,
      },
      {
        'worktreeId': 'p2::w1',
        'repo': 'chat',
        'displayName': 'chat',
        'path': '/Users/x/chat',
        'isMainWorktree': true,
      },
    ]);
    model.tabs = {
      'p1::w1': const [
        SessionTab(worktreeId: 'p1::w1', title: 'shell-a', terminalId: 't1'),
      ],
      'p1::w2': const [
        SessionTab(
          worktreeId: 'p1::w2',
          title: 'fix-login',
          terminalId: 't2',
          agent: 'claude',
        ),
      ],
      'p2::w1': const [
        SessionTab(
          worktreeId: 'p2::w1',
          title: 'chat-ui',
          terminalId: 't3',
          agent: 'codex',
        ),
      ],
    };
    Future<void> pump() async {
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: WorkspaceScreen(model: model),
        ),
      );
      await tester.pumpAndSettle();
    }

    await pump();
    await tester.tap(find.text('运行中'));
    await pump();
    expect(model.settings.homeByStatus, isTrue);
    expect(find.text('shell-a'), findsNothing);
    expect(find.text('fix-login'), findsOneWidget);
    expect(find.text('posse · login · 等连上电脑'), findsOneWidget);
    expect(find.text('chat · 等连上电脑'), findsOneWidget);
    await tester.tap(find.text('项目'));
    await pump();
    expect(find.text('shell-a'), findsOneWidget);
  });

  testWidgets('a connect that failed and stopped says so, not reconnecting', (
    tester,
  ) async {
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.saved = SavedComputers(
      computers: [SavedComputer(id: 'k', code: '', name: '公司')],
      active: 'k',
    );
    model.error = 'QuicException: context deadline exceeded';
    await tester.pumpWidget(
      ListenableBuilder(
        listenable: model,
        builder: (_, _) => MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: WorkspaceScreen(model: model),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(model.failed, isTrue);
    expect(find.text('公司 · 连不上'), findsOneWidget);
    expect(find.text('连接断开，正在重连…'), findsNothing);
    expect(find.text('重试'), findsOneWidget);
  });

  // 竖屏电脑多了：只有中间的列表滚，标题和底下的按钮不动
  testWidgets('the computer sheet keeps its buttons with many computers', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(1206, 2622);
    tester.view.devicePixelRatio = 3;
    addTearDown(tester.view.reset);
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.saved = SavedComputers(
      computers: [
        for (var i = 0; i < 12; i++)
          SavedComputer(id: 'k$i', code: '', name: '电脑$i'),
      ],
      active: 'k0',
    );
    await tester.pumpWidget(
      ListenableBuilder(
        listenable: model,
        builder: (_, _) => MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: WorkspaceScreen(model: model),
        ),
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('电脑0 · 连不上'));
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pump(const Duration(milliseconds: 400));
    expect(tester.takeException(), isNull);
    final screen = tester.view.physicalSize.height / 3;
    final add = tester.getRect(find.text('扫码添加电脑'));
    final hint = tester.getRect(find.text('长按一台电脑可以改名或忘掉它'));
    expect(hint.bottom, lessThanOrEqualTo(screen));
    final first = tester.getTopLeft(find.text('电脑0'));
    await tester.drag(find.text('电脑3'), const Offset(0, -300));
    await tester.pump(const Duration(milliseconds: 400));
    expect(tester.getRect(find.text('扫码添加电脑')), add);
    // 列表滚了，按钮不动
    expect(tester.getTopLeft(find.text('电脑0')).dy, lessThan(first.dy));
    expect(tester.getRect(find.text('电脑11')).bottom, lessThan(add.top));
  });

  testWidgets('a disconnect by hand says so and offers to reconnect', (
    tester,
  ) async {
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.disconnected = true;
    await tester.pumpWidget(
      ListenableBuilder(
        listenable: model,
        builder: (_, _) => MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: WorkspaceScreen(model: model),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('已断开'), findsOneWidget);
    expect(find.text('连接断开，正在重连…'), findsNothing);
    expect(find.textContaining('可以连接的电脑 0 台'), findsOneWidget);
  });

  // 横屏只有四百高：电脑菜单要整张能滚，不能把上面的列表压没、底部溢出
  testWidgets('the computer sheet fits a phone held sideways', (tester) async {
    tester.view.physicalSize = const Size(2622, 1206);
    tester.view.devicePixelRatio = 3;
    addTearDown(tester.view.reset);
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    await tester.pumpWidget(
      ListenableBuilder(
        listenable: model,
        builder: (_, _) => MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: WorkspaceScreen(model: model),
        ),
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('连不上'));
    // 正在连时多出「断开连接」，再加一条报错：固定的几行就占满了横屏的面板高度
    model.connecting = true;
    model.error = '和电脑的连接断开了，正在重连';
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pump(const Duration(milliseconds: 400));
    expect(tester.takeException(), isNull);
    expect(find.text('断开连接'), findsOneWidget);
    await tester.scrollUntilVisible(
      find.text('长按一台电脑可以改名或忘掉它'),
      100,
      scrollable: find.byType(Scrollable).last,
    );
    expect(tester.takeException(), isNull);
  });

  testWidgets('Drafts workspace is pinned above projects and included in running', (
    tester,
  ) async {
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'posse',
        'displayName': 'posse',
        'path': '/Users/x/posse',
        'isMainWorktree': true,
      },
      {
        'worktreeId': 'p2::w2',
        'repo': '聊天',
        'displayName': '聊天',
        'path': '/Users/x/Posse',
        'isMainWorktree': true,
        'isChat': true,
        'liveTerminalCount': 1,
      },
    ]);
    model.tabs = {
      'p2::w2': const [
        SessionTab(
          worktreeId: 'p2::w2',
          title: '排查脚本',
          terminalId: 't-draft',
          agent: 'claude',
          state: 'working',
        ),
      ],
    };

    await tester.pumpWidget(
      ListenableBuilder(
        listenable: model,
        builder: (_, _) => MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: WorkspaceScreen(model: model),
        ),
      ),
    );
    await tester.pumpAndSettle();

    // 旧库项目名「聊天」不再显示，改以「草稿」单行置顶在 posse 之前，且隐藏 ~/Posse 路径副标题
    expect(find.text('聊天'), findsNothing);
    expect(find.text('/Users/x/Posse'), findsNothing);
    expect(find.text('~/Posse'), findsNothing);
    final draftPos = tester.getTopLeft(find.text('草稿'));
    final possePos = tester.getTopLeft(find.text('posse'));
    expect(draftPos.dy, lessThan(possePos.dy));
    expect(
      find.byWidgetPredicate(
        (w) => w is ReiconView && w.icon == Reicons.edit,
      ),
      findsOneWidget,
    );

    // 切到「运行中」页签：草稿会话正常列出，且归属显示为「草稿」
    await tester.tap(find.text('运行中'));
    await tester.pumpAndSettle();
    expect(find.text('排查脚本'), findsOneWidget);
    expect(find.text('草稿 · 等连上电脑'), findsOneWidget);
  });

  // 草稿项目有多个工作区时，只在下方项目列表完整显示一次，顶部不重复渲染空「草稿」卡片
  testWidgets(
    'Drafts project with multiple worktrees does not show duplicate empty top card',
    (tester) async {
      final rpc = _HomeFakeRpc((method, params) async => const {});
      final model = _HomeTestModel(fakeRpc: rpc)
        ..hostStatus = const HostStatusInfo(
          serverCapabilities: {'posse.chat.v1'},
        )
        ..worktrees = parseWorktrees([
          {
            'worktreeId': 'p2::w2',
            'repo': '草稿',
            'displayName': '草稿',
            'path': '/Users/x/Posse',
            'isMainWorktree': true,
            'isChat': true,
          },
          {
            'worktreeId': 'p2::w3',
            'repo': '草稿',
            'displayName': 'feature',
            'path': '/Users/x/Posse-feature',
            'isMainWorktree': false,
            'isChat': false,
          },
        ]);

      await tester.pumpWidget(
        ListenableBuilder(
          listenable: model,
          builder: (_, _) => MaterialApp(
            theme: posseTheme(Brightness.dark),
            home: WorkspaceScreen(model: model),
          ),
        ),
      );
      await tester.pumpAndSettle();

      // 只在下方项目列表出现一次「草稿」及其编辑图标，顶部不重复渲染空草稿卡片
      expect(
        find.byWidgetPredicate(
          (w) => w is ReiconView && w.icon == Reicons.edit,
        ),
        findsOneWidget,
      );
      expect(find.text('草稿'), findsOneWidget);
    },
  );

  // 首次点击空草稿行等待服务端响应时连点两次，只发一次 posse.chat.ensure 且只推入一层详情页
  testWidgets(
    'double tapping empty Drafts row only triggers one ensure and pushes one detail page',
    (tester) async {
      final gate = Completer<void>();
      final rpc = _HomeFakeRpc((method, params) async {
        if (method == 'posse.chat.ensure') {
          await gate.future;
          return {
            'worktree': {
              'worktreeId': 'p2::w2',
              'repo': '草稿',
              'displayName': '草稿',
              'path': '/Users/x/Posse',
              'isMainWorktree': true,
              'isChat': true,
            },
          };
        }
        if (method == 'worktree.ps') {
          return {
            'worktrees': [
              {
                'worktreeId': 'p2::w2',
                'repo': '草稿',
                'displayName': '草稿',
                'path': '/Users/x/Posse',
                'isMainWorktree': true,
                'isChat': true,
              },
            ],
          };
        }
        if (method == 'session.tabs.list') {
          return {'tabs': const <Object>[]};
        }
        return const {};
      });
      final model = _HomeTestModel(fakeRpc: rpc)
        ..hostStatus = const HostStatusInfo(
          serverCapabilities: {'posse.chat.v1'},
        );
      var pushCount = 0;
      final observer = _PushCountingObserver(() => pushCount++);

      await tester.pumpWidget(
        ListenableBuilder(
          listenable: model,
          builder: (_, _) => MaterialApp(
            theme: posseTheme(Brightness.dark),
            navigatorObservers: [observer],
            home: WorkspaceScreen(model: model),
          ),
        ),
      );
      await tester.pumpAndSettle();
      // 忽略初始 home 路由的 push
      pushCount = 0;

      await tester.tap(find.text('草稿'));
      await tester.pump();
      await tester.tap(find.text('草稿'));
      await tester.pump();

      gate.complete();
      await tester.pumpAndSettle();

      expect(
        rpc.calls.where((c) => c.$1 == 'posse.chat.ensure'),
        hasLength(1),
      );
      expect(pushCount, 1);
    },
  );

  // 首次点草稿等待服务端响应期间若已切进其他项目，迟到的草稿响应不再把详情页盖到当前页面
  testWidgets(
    'late Drafts ensure does not push over another project route',
    (tester) async {
      final gate = Completer<void>();
      final rpc = _HomeFakeRpc((method, params) async {
        if (method == 'posse.chat.ensure') {
          await gate.future;
          return {
            'worktree': {
              'worktreeId': 'p2::w2',
              'repo': '草稿',
              'displayName': '草稿',
              'path': '/Users/x/Posse',
              'isMainWorktree': true,
              'isChat': true,
            },
          };
        }
        if (method == 'worktree.ps') {
          return {
            'worktrees': [
              {
                'worktreeId': 'p1::w1',
                'repo': 'posse',
                'displayName': 'posse',
                'path': '/Users/x/posse',
                'isMainWorktree': true,
              },
              {
                'worktreeId': 'p2::w2',
                'repo': '草稿',
                'displayName': '草稿',
                'path': '/Users/x/Posse',
                'isMainWorktree': true,
                'isChat': true,
              },
            ],
          };
        }
        if (method == 'session.tabs.list') {
          return {'tabs': const <Object>[]};
        }
        return const {};
      });
      final model = _HomeTestModel(fakeRpc: rpc)
        ..hostStatus = const HostStatusInfo(
          serverCapabilities: {'posse.chat.v1'},
        )
        ..worktrees = parseWorktrees([
          {
            'worktreeId': 'p1::w1',
            'repo': 'posse',
            'displayName': 'posse',
            'path': '/Users/x/posse',
            'isMainWorktree': true,
          },
        ]);
      var pushCount = 0;
      final observer = _PushCountingObserver(() => pushCount++);

      await tester.pumpWidget(
        ListenableBuilder(
          listenable: model,
          builder: (_, _) => MaterialApp(
            theme: posseTheme(Brightness.dark),
            navigatorObservers: [observer],
            home: WorkspaceScreen(model: model),
          ),
        ),
      );
      await tester.pumpAndSettle();
      final buttons = find.byType(IconButton);
      final discussion = find.ancestor(
        of: find.byReicon(Reicons.forum),
        matching: buttons,
      );
      final history = find.ancestor(
        of: find.byReicon(Reicons.clock),
        matching: buttons,
      );
      expect(tester.getSize(discussion), tester.getSize(history));
      expect(tester.getCenter(discussion).dy, tester.getCenter(history).dy);
      pushCount = 0;

      // 点草稿发起异步 ensure，响应前先进入 posse 项目
      await tester.tap(find.text('草稿'));
      await tester.pump();
      await tester.tap(find.text('posse'));
      await tester.pumpAndSettle();
      expect(pushCount, 1);

      gate.complete();
      await tester.pumpAndSettle();
      // 迟到的草稿响应不得再推入第二层页面
      expect(pushCount, 1);
    },
  );

  testWidgets('切到后台才算 away，控制中心那样只到 inactive 不算', (tester) async {
    final binding = tester.binding;
    binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    expect(appAway, isFalse);
    binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    expect(appAway, isFalse);
    binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
    expect(appAway, isTrue);
    binding.handleAppLifecycleStateChanged(AppLifecycleState.paused);
    expect(appAway, isTrue);
    binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
    binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    expect(appAway, isFalse);
  });
}

class _PushCountingObserver extends NavigatorObserver {
  _PushCountingObserver(this.onPush);
  final VoidCallback onPush;

  @override
  void didPush(Route<dynamic> route, Route<dynamic>? previousRoute) {
    onPush();
    super.didPush(route, previousRoute);
  }
}

/// 连上过又断了的连接：后台在重连，[PosseLink.rpc] 为空。不会真的去连。
PosseLink _droppedLink() => PosseLink(
  offer: const PairingOffer(
    endpoint: 'ws://a:1',
    endpoints: ['ws://a:1'],
    deviceToken: 't',
    publicKeyB64: 'k',
  ),
  connect: (url, cancel) => throw StateError('offline'),
);
