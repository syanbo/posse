import 'package:flutter/gestures.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';
import 'package:posse_mobile/workspace/models.dart';
import 'package:posse_mobile/workspace/swipe_action_row.dart';
import 'package:posse_mobile/workspace/workspace.dart';

class _FakeRpc implements PhoneRpc {
  _FakeRpc([this.handler]);

  final Future<Map<String, Object?>> Function(
    String method,
    Map<String, Object?> params,
  )?
  handler;

  final calls = <(String, Map<String, Object?>)>[];

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration timeout = const Duration(seconds: 20),
  }) async {
    final copy = Map<String, Object?>.from(params);
    calls.add((method, copy));
    if (handler != null) return handler!(method, copy);
    if (method == 'worktree.ps') return {'worktrees': const <Object?>[]};
    if (method == 'session.tabs.list') return {'tabs': const <Object?>[]};
    if (method == 'preflight.detectAgents') {
      return {'agents': const ['claude', 'codex']};
    }
    return const {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _TestModel extends PosseAppModel {
  _TestModel({
    this.fakeRpc,
    super.store,
    super.settingsStore,
    bool pinSupported = true,
  }) {
    saved = SavedComputers(
      computers: [SavedComputer(id: 'mac@ws://127.0.0.1:6788', code: '')],
      active: 'mac@ws://127.0.0.1:6788',
    );
    hostStatus = HostStatusInfo(
      capabilities: {if (pinSupported) 'pin'},
    );
  }

  PhoneRpc? fakeRpc;

  @override
  PhoneRpc? get rpc => fakeRpc;
}

Widget _wrap(_TestModel model) => ListenableBuilder(
  listenable: model,
  builder: (_, _) => MaterialApp(
    theme: posseTheme(Brightness.light),
    locale: const Locale('zh'),
    localizationsDelegates: AppLocalizations.localizationsDelegates,
    supportedLocales: AppLocalizations.supportedLocales,
    home: WorkspaceScreen(model: model),
  ),
);

Future<void> _swipeLeft(WidgetTester tester, Finder target) async {
  await tester.drag(target, const Offset(-200, 0));
  await tester.pumpAndSettle();
}

Future<void> _longPressDrag(
  WidgetTester tester,
  Offset from,
  Offset to,
) async {
  final gesture = await tester.startGesture(from);
  await tester.pump(kLongPressTimeout + const Duration(milliseconds: 100));
  for (var i = 1; i <= 10; i++) {
    await gesture.moveTo(Offset.lerp(from, to, i / 10)!);
    await tester.pump(const Duration(milliseconds: 16));
  }
  await tester.pump(const Duration(milliseconds: 300));
  await gesture.up();
  await tester.pumpAndSettle();
}

void main() {
  test('sessionOrder supports free mixing, persistence, and stale pruning', () async {
    final store = MemoryPairingStore();
    final rpc = _FakeRpc((method, params) async {
      if (method == 'worktree.ps') {
        return {
          'worktrees': [
            {
              'worktreeId': 'p1::w1',
              'repo': 'posse',
              'displayName': 'posse',
              'path': '/Users/x/posse',
              'isMainWorktree': true,
              'liveTerminalCount': 2,
              'posseTerminalCount': 2,
            },
          ],
        };
      }
      if (method == 'session.tabs.list') {
        return {
          'tabs': [
            {
              'type': 'terminal',
              'terminal': 't-shell',
              'title': 'zsh',
            },
            {
              'type': 'terminal',
              'terminal': 't-agent',
              'title': 'Claude',
              'launchAgent': 'claude',
            },
          ],
        };
      }
      return const {};
    });
    final model = _TestModel(
      fakeRpc: rpc,
      store: store,
      settingsStore: MemorySettingsStore(),
    );

    const tabs = [
      SessionTab(worktreeId: 'p1::w1', title: 'zsh', terminalId: 't-shell'),
      SessionTab(
        worktreeId: 'p1::w1',
        title: 'Claude',
        terminalId: 't-agent',
        agent: 'claude',
      ),
      SessionTab(
        worktreeId: 'p1::w1',
        title: 'Codex',
        terminalId: 't-agent-2',
        agent: 'codex',
      ),
    ];

    // 默认未排过序时 Agent 在前、普通终端在后
    expect(
      model.orderSessions('p1::w1', tabs).map((t) => t.terminalId).toList(),
      ['t-agent', 't-agent-2', 't-shell'],
    );

    // 自由混排：允许把普通终端排到 Agent 之间或最前
    model.setSessionOrder('p1::w1', ['t-shell', 't-agent']);
    expect(
      model.orderSessions('p1::w1', tabs).map((t) => t.terminalId).toList(),
      ['t-shell', 't-agent', 't-agent-2'],
    );

    // 持久化落盘与解码往返一致
    final encoded = await store.read();
    expect(encoded, isNotNull);
    final decoded = SavedComputers.decode(encoded!);
    expect(decoded.computers.single.sessionOrder['p1::w1'], [
      't-shell',
      't-agent',
    ]);

    // 刷新工作区时自动剔除已消失的工作区和终端 ID
    model.setSessionOrder('p1::w1', ['t-gone', 't-shell', 't-agent']);
    model.setSessionOrder('p2::removed', ['t-old']);
    await model.refreshWorktrees();
    expect(model.current!.sessionOrder['p1::w1'], ['t-shell', 't-agent']);
    expect(model.current!.sessionOrder.containsKey('p2::removed'), isFalse);
  });

  testWidgets('long-press drags sessions to mix agents and shells without triggering project drag', (
    tester,
  ) async {
    final rpc = _FakeRpc();
    final model = _TestModel(
      fakeRpc: rpc,
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'alpha',
        'displayName': 'alpha',
        'path': '/Users/x/alpha',
        'isMainWorktree': true,
      },
      {
        'worktreeId': 'p2::w2',
        'repo': 'beta',
        'displayName': 'beta',
        'path': '/Users/x/beta',
        'isMainWorktree': true,
      },
    ]);
    model.tabs = {
      'p1::w1': const [
        SessionTab(
          worktreeId: 'p1::w1',
          title: 'Claude Task',
          terminalId: 't-claude',
          agent: 'claude',
        ),
        SessionTab(
          worktreeId: 'p1::w1',
          title: 'Local Shell',
          terminalId: 't-shell',
        ),
      ],
    };

    await tester.pumpWidget(_wrap(model));
    await tester.pumpAndSettle();

    final claudeY0 = tester.getCenter(find.text('Claude Task')).dy;
    final shellY0 = tester.getCenter(find.text('Local Shell')).dy;
    expect(claudeY0, lessThan(shellY0));

    // 长按普通终端拖到 Agent 会话上方，实现自由混排
    await _longPressDrag(
      tester,
      tester.getCenter(find.text('Local Shell')),
      Offset(tester.getCenter(find.text('Claude Task')).dx, claudeY0 - 20),
    );

    expect(model.current!.sessionOrder['p1::w1'], ['t-shell', 't-claude']);
    expect(
      tester.getCenter(find.text('Local Shell')).dy,
      lessThan(tester.getCenter(find.text('Claude Task')).dy),
    );
    // 项目顺序保持不变（会话长按未被外层项目拖拽抢走）
    expect(
      tester.getCenter(find.text('alpha')).dy,
      lessThan(tester.getCenter(find.text('beta')).dy),
    );

    // 长按项目标题行仍可正常拖拽项目排序
    final alphaCenter = tester.getCenter(find.text('alpha'));
    final betaCenter = tester.getCenter(find.text('beta'));
    await _longPressDrag(
      tester,
      alphaCenter,
      Offset(betaCenter.dx, betaCenter.dy + 40),
    );

    expect(model.current!.projectOrder, ['beta', 'alpha']);
    expect(
      tester.getCenter(find.text('beta')).dy,
      lessThan(tester.getCenter(find.text('alpha')).dy),
    );
  });

  testWidgets('swipe left reveals session actions, enforces single-open, and runs RPCs', (
    tester,
  ) async {
    var activePinned = false;
    var parkedExists = true;
    var shellExists = true;
    final rpc = _FakeRpc((method, params) async {
      if (method == 'terminal.pin') {
        if (params['terminal'] == 't-active') {
          activePinned = params['pinned'] == true;
        } else if (params['terminal'] == 't-parked' &&
            params['pinned'] == false) {
          parkedExists = false;
        }
        return const {};
      }
      if (method == 'terminal.close' && params['terminal'] == 't-shell') {
        shellExists = false;
        return const {};
      }
      if (method == 'worktree.ps') {
        final count = 1 + (parkedExists ? 1 : 0) + (shellExists ? 1 : 0);
        return {
          'worktrees': [
            {
              'worktreeId': 'p1::w1',
              'repo': 'posse',
              'displayName': 'posse',
              'path': '/Users/x/posse',
              'isMainWorktree': true,
              'liveTerminalCount': count,
              'posseTerminalCount': count,
            },
          ],
        };
      }
      if (method == 'session.tabs.list') {
        return {
          'tabs': [
            {
              'type': 'terminal',
              'terminal': 't-active',
              'title': 'Active Agent',
              'launchAgent': 'claude',
              'pinned': activePinned,
            },
            if (parkedExists)
              {
                'type': 'terminal',
                'terminal': 't-parked',
                'title': 'Parked Agent',
                'launchAgent': 'codex',
                'pinned': true,
                'parked': true,
                'posseStatus': 'parked',
              },
            if (shellExists)
              {
                'type': 'terminal',
                'terminal': 't-shell',
                'title': 'Shell Row',
              },
          ],
        };
      }
      return const {};
    });
    final model = _TestModel(
      fakeRpc: rpc,
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
      pinSupported: true,
    );
    await model.refreshWorktrees();

    await tester.pumpWidget(_wrap(model));
    await tester.pumpAndSettle();

    // 未滑开时不渲染侧滑操作按钮
    expect(find.byKey(const ValueKey('swipe-action-close')), findsNothing);
    expect(find.byKey(const ValueKey('swipe-action-pin')), findsNothing);

    // 1. 活跃未固定 Agent 会话：露出「更多」「固定」「关闭」
    await _swipeLeft(tester, find.text('Active Agent'));
    expect(find.byKey(const ValueKey('swipe-action-more')), findsOneWidget);
    expect(find.byKey(const ValueKey('swipe-action-pin')), findsOneWidget);
    expect(find.byKey(const ValueKey('swipe-action-close')), findsOneWidget);

    // 轻点已展开行的前景仅收起，不打开会话页面
    final activeRow = tester.getRect(
      find.ancestor(
        of: find.text('Active Agent'),
        matching: find.byType(SwipeActionRow),
      ),
    );
    await tester.tapAt(Offset(activeRow.left + 40, activeRow.center.dy));
    await tester.pumpAndSettle();
    expect(find.byKey(const ValueKey('swipe-action-pin')), findsNothing);
    expect(find.text('posse'), findsOneWidget);

    // 2. 滑开休眠会话时，之前滑开的活跃行自动收起，仅露出「打开」「取消固定」
    await _swipeLeft(tester, find.text('Active Agent'));
    expect(find.byKey(const ValueKey('swipe-action-pin')), findsOneWidget);
    await _swipeLeft(tester, find.text('Parked Agent'));
    expect(find.byKey(const ValueKey('swipe-action-pin')), findsNothing);
    expect(find.byKey(const ValueKey('swipe-action-open')), findsOneWidget);
    expect(find.byKey(const ValueKey('swipe-action-unpin')), findsOneWidget);

    // 点击休眠项的「取消固定」触发 terminal.pin(pinned: false)
    await tester.tap(find.byKey(const ValueKey('swipe-action-unpin')));
    await tester.pumpAndSettle();
    expect(
      rpc.calls.any(
        (c) =>
            c.$1 == 'terminal.pin' &&
            c.$2['terminal'] == 't-parked' &&
            c.$2['pinned'] == false &&
            !c.$2.containsKey('ifNotParked'),
      ),
      isTrue,
    );

    // 3. 点击活跃 Agent 的「固定」触发 terminal.pin(pinned: true)
    await _swipeLeft(tester, find.text('Active Agent'));
    await tester.tap(find.byKey(const ValueKey('swipe-action-pin')));
    await tester.pumpAndSettle();
    expect(
      rpc.calls.any(
        (c) =>
            c.$1 == 'terminal.pin' &&
            c.$2['terminal'] == 't-active' &&
            c.$2['pinned'] == true,
      ),
      isTrue,
    );

    // 4. 普通终端仅露出「关闭」，点击后弹确认框，确认才发 terminal.close
    await _swipeLeft(tester, find.text('Shell Row'));
    expect(find.byKey(const ValueKey('swipe-action-close')), findsOneWidget);
    expect(find.byKey(const ValueKey('swipe-action-pin')), findsNothing);
    await tester.tap(find.byKey(const ValueKey('swipe-action-close')));
    await tester.pumpAndSettle();
    expect(find.text('关闭这个终端？'), findsOneWidget);
    await tester.tap(find.text('关闭'));
    await tester.pumpAndSettle();
    expect(
      rpc.calls.any(
        (c) => c.$1 == 'terminal.close' && c.$2['terminal'] == 't-shell',
      ),
      isTrue,
    );

    // 5. 「运行中」Tab 也支持左滑操作按钮（此时活跃 Agent 已固定，应露出「取消固定」「关闭」）
    await tester.tap(find.text('运行中'));
    await tester.pumpAndSettle();
    await _swipeLeft(tester, find.text('Active Agent'));
    expect(find.byKey(const ValueKey('swipe-action-unpin')), findsOneWidget);
    expect(find.byKey(const ValueKey('swipe-action-close')), findsOneWidget);
  });

  testWidgets('project and workspace plus buttons lock the target workspace and hide when offline', (
    tester,
  ) async {
    final rpc = _FakeRpc();
    final model = _TestModel(
      fakeRpc: rpc,
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'solo',
        'displayName': 'solo',
        'path': '/Users/x/solo',
        'branch': 'main',
        'isMainWorktree': true,
      },
      {
        'worktreeId': 'p2::main',
        'repo': 'multi',
        'displayName': 'multi',
        'path': '/Users/x/multi',
        'branch': 'main',
        'isMainWorktree': true,
      },
      {
        'worktreeId': 'p2::feat',
        'repo': 'multi',
        'displayName': 'feat-x',
        'path': '/Users/x/multi-feat',
        'branch': 'feat/x',
        'isWorktree': true,
      },
    ]);

    await tester.pumpWidget(_wrap(model));
    await tester.pumpAndSettle();

    // 1. 单工作区项目右侧 +：弹出新建会话面板并锁定该工作区（不可点开工作区选择器）
    await tester.tap(find.byKey(const ValueKey('new-session-p1::w1')));
    await tester.pumpAndSettle();
    expect(find.text('新建会话'), findsOneWidget);
    expect(find.text('solo'), findsWidgets);
    await tester.tap(find.text('solo').last);
    await tester.pumpAndSettle();
    expect(find.text('在哪个工作区'), findsNothing);
    Navigator.of(tester.element(find.text('新建会话'))).pop();
    await tester.pumpAndSettle();

    // 2. 多工作区项目顶层标题行右侧 +：锁定该项目的「主工作区」
    await tester.tap(find.byKey(const ValueKey('new-session-project-multi')));
    await tester.pumpAndSettle();
    expect(find.text('新建会话'), findsOneWidget);
    expect(find.text('multi'), findsWidgets);
    expect(find.text('multi / feat-x'), findsNothing);
    await tester.tap(find.text('multi').last);
    await tester.pumpAndSettle();
    expect(find.text('在哪个工作区'), findsNothing);
    Navigator.of(tester.element(find.text('新建会话'))).pop();
    await tester.pumpAndSettle();

    // 3. 多工作区项目下某个 worktree 子行右侧 +：锁定该 worktree
    await tester.tap(find.byKey(const ValueKey('new-session-p2::feat')));
    await tester.pumpAndSettle();
    expect(find.text('新建会话'), findsOneWidget);
    expect(find.text('multi / feat-x'), findsOneWidget);
    await tester.tap(find.text('multi / feat-x'));
    await tester.pumpAndSettle();
    expect(find.text('在哪个工作区'), findsNothing);
    Navigator.of(tester.element(find.text('新建会话'))).pop();
    await tester.pumpAndSettle();

    // 4. 断线时隐藏所有项目/工作区右侧 + 按钮，并禁用侧滑
    model.fakeRpc = null;
    model.notifyListeners();
    await tester.pumpAndSettle();
    expect(find.byKey(const ValueKey('new-session-p1::w1')), findsNothing);
    expect(find.byKey(const ValueKey('new-session-project-multi')), findsNothing);
    expect(find.byKey(const ValueKey('new-session-p2::feat')), findsNothing);
  });

  testWidgets('long-press drag proxy preserves card corner radius and clipping', (
    tester,
  ) async {
    final rpc = _FakeRpc();
    final model = _TestModel(
      fakeRpc: rpc,
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'alpha',
        'displayName': 'alpha',
        'path': '/Users/x/alpha',
        'isMainWorktree': true,
      },
      {
        'worktreeId': 'p2::w2',
        'repo': 'beta',
        'displayName': 'beta',
        'path': '/Users/x/beta',
        'isMainWorktree': true,
      },
    ]);
    model.tabs = {
      'p1::w1': const [
        SessionTab(
          worktreeId: 'p1::w1',
          title: 'Claude Task',
          terminalId: 't-claude',
          agent: 'claude',
        ),
        SessionTab(
          worktreeId: 'p1::w1',
          title: 'Local Shell',
          terminalId: 't-shell',
        ),
      ],
    };

    await tester.pumpWidget(_wrap(model));
    await tester.pumpAndSettle();

    // 长按会话行抬起期间：浮起层 Material 使用 Rd.card 圆角并开启 Clip.antiAlias
    final sessionFrom = tester.getCenter(find.text('Local Shell'));
    final g1 = await tester.startGesture(sessionFrom);
    await tester.pump(kLongPressTimeout + const Duration(milliseconds: 100));
    await g1.moveTo(sessionFrom - const Offset(0, 12));
    await tester.pump(const Duration(milliseconds: 200));

    final liftedSessionMaterials = tester
        .widgetList<Material>(find.byType(Material))
        .where(
          (m) =>
              m.elevation > 0 &&
              m.clipBehavior == Clip.antiAlias &&
              m.shape is RoundedRectangleBorder &&
              (m.shape as RoundedRectangleBorder).borderRadius ==
                  BorderRadius.circular(Rd.card),
        );
    expect(liftedSessionMaterials, isNotEmpty);

    await g1.up();
    await tester.pumpAndSettle();

    // 长按项目标题行抬起期间：阴影与 Rd.card 圆角直接落在 Section 卡片本体上，而非带 margin 的外层
    final projectFrom = tester.getCenter(find.text('alpha'));
    final g2 = await tester.startGesture(projectFrom);
    await tester.pump(kLongPressTimeout + const Duration(milliseconds: 100));
    await tester.pump(const Duration(milliseconds: 20));
    await g2.moveTo(projectFrom + const Offset(0, 12));
    await tester.pump(const Duration(milliseconds: 200));

    final liftedProjectMaterials = tester
        .widgetList<Material>(find.byType(Material))
        .where(
          (m) =>
              m.elevation > 0 &&
              m.clipBehavior == Clip.antiAlias &&
              m.borderRadius == BorderRadius.circular(Rd.card),
        );
    expect(liftedProjectMaterials, isNotEmpty);

    await g2.up();
    await tester.pumpAndSettle();
  });

  testWidgets('P1-1: replacing row mid-press never unpins the newly arrived parked session', (
    tester,
  ) async {
    final rpc = _FakeRpc();
    final model = _TestModel(
      fakeRpc: rpc,
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
      pinSupported: true,
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'posse',
        'displayName': 'posse',
        'path': '/Users/x/posse',
        'isMainWorktree': true,
      },
    ]);
    model.tabs = {
      'p1::w1': const [
        SessionTab(
          worktreeId: 'p1::w1',
          title: 'Parked A',
          terminalId: 't-a',
          agent: 'claude',
          pinned: true,
          parked: true,
          posse: 'parked',
        ),
      ],
    };

    await tester.pumpWidget(_wrap(model));
    await tester.pumpAndSettle();

    await _swipeLeft(tester, find.text('Parked A'));
    final unpinBtn = find.byKey(const ValueKey('swipe-action-unpin'));
    expect(unpinBtn, findsOneWidget);

    // 按住 A 的「取消固定」期间，列表刷新把同一位置换成了休眠 B
    final down = await tester.startGesture(tester.getCenter(unpinBtn));
    await tester.pump(const Duration(milliseconds: 50));
    model.tabs = {
      'p1::w1': const [
        SessionTab(
          worktreeId: 'p1::w1',
          title: 'Parked B',
          terminalId: 't-b',
          agent: 'codex',
          pinned: true,
          parked: true,
          posse: 'parked',
        ),
      ],
    };
    model.notifyListeners();
    await tester.pumpAndSettle();

    await down.up();
    await tester.pumpAndSettle();

    expect(rpc.calls.where((c) => c.$1 == 'terminal.pin'), isEmpty);
    expect(find.byKey(const ValueKey('swipe-action-unpin')), findsNothing);
  });

  testWidgets('P1-2: switching computer while close confirm is open never closes on new host', (
    tester,
  ) async {
    final rpcA = _FakeRpc();
    final rpcB = _FakeRpc();
    final model = _TestModel(
      fakeRpc: rpcA,
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
      pinSupported: true,
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'posse',
        'displayName': 'posse',
        'path': '/Users/x/posse',
        'isMainWorktree': true,
      },
    ]);
    model.tabs = {
      'p1::w1': const [
        SessionTab(
          worktreeId: 'p1::w1',
          title: 'Shell A',
          terminalId: 't-123',
        ),
      ],
    };

    await tester.pumpWidget(_wrap(model));
    await tester.pumpAndSettle();

    await _swipeLeft(tester, find.text('Shell A'));
    await tester.tap(find.byKey(const ValueKey('swipe-action-close')));
    await tester.pumpAndSettle();
    expect(find.text('关闭这个终端？'), findsOneWidget);

    // 确认前后台切换到电脑 B
    model.fakeRpc = rpcB;
    model.notifyListeners();
    await tester.pump();

    await tester.tap(find.text('关闭'));
    await tester.pumpAndSettle();

    expect(
      rpcA.calls.where((c) => c.$1 == 'terminal.close' || c.$1 == 'terminal.park'),
      isEmpty,
    );
    expect(
      rpcB.calls.where((c) => c.$1 == 'terminal.close' || c.$1 == 'terminal.park'),
      isEmpty,
    );
  });

  testWidgets('P1-3 & P2-5: refreshing sessions mid-drag throws no Duplicate GlobalKey and proxy omits Divider', (
    tester,
  ) async {
    final rpc = _FakeRpc();
    final model = _TestModel(
      fakeRpc: rpc,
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
    ]);
    model.tabs = {
      'p1::w1': const [
        SessionTab(worktreeId: 'p1::w1', title: 'Row A', terminalId: 't-a', agent: 'claude'),
        SessionTab(worktreeId: 'p1::w1', title: 'Row B', terminalId: 't-b', agent: 'codex'),
        SessionTab(worktreeId: 'p1::w1', title: 'Row C', terminalId: 't-c'),
      ],
    };

    await tester.pumpWidget(_wrap(model));
    await tester.pumpAndSettle();

    // 1. 拖起非首行 B，浮层中不含 Divider；途中列表从 [A, B, C] 变为 [B, C, D]
    final fromB = tester.getCenter(find.text('Row B'));
    final toA = tester.getCenter(find.text('Row A')) - const Offset(0, 16);
    final g = await tester.startGesture(fromB);
    await tester.pump(kLongPressTimeout + const Duration(milliseconds: 100));
    await g.moveTo(Offset.lerp(fromB, toA, 0.5)!);
    await tester.pump(const Duration(milliseconds: 120));

    final proxyMaterial = find.byWidgetPredicate(
      (w) =>
          w is Material &&
          w.elevation > 0 &&
          w.shape is RoundedRectangleBorder &&
          (w.shape as RoundedRectangleBorder).borderRadius ==
              BorderRadius.circular(Rd.card),
    );
    expect(proxyMaterial, findsOneWidget);
    expect(
      find.descendant(of: proxyMaterial, matching: find.byType(Divider)),
      findsNothing,
    );

    // 拖拽途中同长度换成员：[B, C, D]
    model.tabs = {
      'p1::w1': const [
        SessionTab(worktreeId: 'p1::w1', title: 'Row B', terminalId: 't-b', agent: 'codex'),
        SessionTab(worktreeId: 'p1::w1', title: 'Row C', terminalId: 't-c'),
        SessionTab(worktreeId: 'p1::w1', title: 'Row D', terminalId: 't-d', agent: 'claude'),
      ],
    };
    model.notifyListeners();
    await tester.pump(const Duration(milliseconds: 50));

    for (var i = 6; i <= 10; i++) {
      await g.moveTo(Offset.lerp(fromB, toA, i / 10)!);
      await tester.pump(const Duration(milliseconds: 16));
    }
    await tester.pump(const Duration(milliseconds: 200));
    await g.up();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(model.current!.sessionOrder['p1::w1'], ['t-b', 't-c', 't-d']);
    expect(find.text('Row D'), findsOneWidget);
  });

  testWidgets('P2-1: dragging in a long workspace auto-scrolls the outer list at the bottom edge', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(390, 640));
    addTearDown(() => tester.binding.setSurfaceSize(null));

    final rpc = _FakeRpc();
    final model = _TestModel(
      fakeRpc: rpc,
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'big',
        'displayName': 'big',
        'path': '/Users/x/big',
        'isMainWorktree': true,
      },
    ]);
    model.tabs = {
      'p1::w1': [
        for (var i = 0; i < 24; i++)
          SessionTab(
            worktreeId: 'p1::w1',
            title: 'Session $i',
            terminalId: 't-$i',
            agent: 'claude',
          ),
      ],
    };

    await tester.pumpWidget(_wrap(model));
    await tester.pumpAndSettle();

    final scrollable = tester.state<ScrollableState>(
      find.byType(Scrollable).first,
    );
    expect(scrollable.position.pixels, 0);

    final from = tester.getCenter(find.text('Session 0'));
    final bottomEdge = const Offset(195, 620);
    final g = await tester.startGesture(from);
    await tester.pump(kLongPressTimeout + const Duration(milliseconds: 100));
    for (var i = 1; i <= 10; i++) {
      await g.moveTo(Offset.lerp(from, bottomEdge, i / 10)!);
      await tester.pump(const Duration(milliseconds: 16));
    }
    // 停留在屏幕底边触发外层自动滚动
    for (var i = 0; i < 30; i++) {
      await tester.pump(const Duration(milliseconds: 20));
    }
    expect(scrollable.position.pixels, greaterThan(100));

    // 微移更新目标落点并松手
    await g.moveTo(const Offset(195, 616));
    await tester.pump(const Duration(milliseconds: 100));
    await g.up();
    await tester.pumpAndSettle();

    final savedOrder = model.current!.sessionOrder['p1::w1'];
    expect(savedOrder, isNotNull);
    expect(savedOrder!.indexOf('t-0'), greaterThan(8));
  });

  test('P2-2: truncated or incomplete refresh preserves saved sessionOrder', () async {
    final store = MemoryPairingStore();
    var mode = 'truncated';
    final rpc = _FakeRpc((method, params) async {
      if (method == 'worktree.ps') {
        if (mode == 'truncated') {
          return {'worktrees': const <Object?>[], 'truncated': true};
        }
        return {
          'worktrees': [
            {
              'worktreeId': 'p1::w1',
              'repo': 'posse',
              'displayName': 'posse',
              'path': '/Users/x/posse',
              'isMainWorktree': true,
              'liveTerminalCount': 2,
              'posseTerminalCount': 2,
            },
          ],
        };
      }
      if (method == 'session.tabs.list') {
        // 缺少 tabs 字段的异常回包
        return const {'ok': true};
      }
      return const {};
    });
    final model = _TestModel(
      fakeRpc: rpc,
      store: store,
      settingsStore: MemorySettingsStore(),
    );
    model.setSessionOrder('p1::w1', ['t-b', 't-a']);

    await model.refreshWorktrees();
    expect(model.current!.sessionOrder['p1::w1'], ['t-b', 't-a']);

    mode = 'missing-tabs';
    await model.refreshWorktrees();
    expect(model.current!.sessionOrder['p1::w1'], ['t-b', 't-a']);
  });

  testWidgets('P2-3: cached pinned tab hides unpin action when current host has not confirmed pin capability', (
    tester,
  ) async {
    final rpc = _FakeRpc();
    final model = _TestModel(
      fakeRpc: rpc,
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
      pinSupported: false,
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'posse',
        'displayName': 'posse',
        'path': '/Users/x/posse',
        'isMainWorktree': true,
      },
    ]);
    model.tabs = {
      'p1::w1': const [
        SessionTab(
          worktreeId: 'p1::w1',
          title: 'Cached Pinned',
          terminalId: 't-1',
          agent: 'claude',
          pinned: true,
        ),
      ],
    };

    await tester.pumpWidget(_wrap(model));
    await tester.pumpAndSettle();

    await _swipeLeft(tester, find.text('Cached Pinned'));
    expect(find.byKey(const ValueKey('swipe-action-unpin')), findsNothing);
    expect(find.byKey(const ValueKey('swipe-action-pin')), findsNothing);
    expect(find.byKey(const ValueKey('swipe-action-close')), findsOneWidget);
  });

  testWidgets('首页项目/工作区/会话行与长按 RowTile 不显示按压灰底高亮，且缩进在 InkWell 内部', (
    tester,
  ) async {
    final rpc = _FakeRpc();
    final model = _TestModel(
      fakeRpc: rpc,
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
    ]);
    model.tabs = {
      'p1::w1': const [
        SessionTab(
          worktreeId: 'p1::w1',
          title: 'Posse Session',
          terminalId: 't-1',
          agent: 'antigravity',
        ),
      ],
    };

    await tester.pumpWidget(_wrap(model));
    await tester.pumpAndSettle();

    final sessionInkFinder = find.ancestor(
      of: find.text('Posse Session'),
      matching: find.byType(InkWell),
    );
    final sessionInk = tester.widget<InkWell>(sessionInkFinder.first);
    expect(sessionInk.highlightColor, Colors.transparent);
    expect(sessionInk.splashColor, Colors.transparent);

    final headerInkFinder = find.ancestor(
      of: find.text('posse'),
      matching: find.byType(InkWell),
    );
    final headerInk = tester.widget<InkWell>(headerInkFinder.first);
    expect(headerInk.highlightColor, Colors.transparent);
    expect(headerInk.splashColor, Colors.transparent);

    // 缩进在 InkWell 内部，会话行 InkWell 左边缘与项目标题行一致，不再截断成半宽矩形
    expect(
      tester.getTopLeft(sessionInkFinder.first).dx,
      closeTo(tester.getTopLeft(headerInkFinder.first).dx, 0.01),
    );

    // 带 onLongPress 的 RowTile 默认透明高亮，普通点击 RowTile 保留 c.wash
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: Scaffold(
          body: Column(
            children: [
              RowTile(title: const Text('LongRow'), onLongPress: () {}),
              RowTile(title: const Text('TapRow'), onTap: () {}),
            ],
          ),
        ),
      ),
    );
    final longInk = tester.widget<InkWell>(
      find.ancestor(
        of: find.text('LongRow'),
        matching: find.byType(InkWell),
      ),
    );
    final tapInk = tester.widget<InkWell>(
      find.ancestor(
        of: find.text('TapRow'),
        matching: find.byType(InkWell),
      ),
    );
    expect(longInk.highlightColor, Colors.transparent);
    expect(longInk.splashColor, Colors.transparent);
    expect(tapInk.highlightColor, PosseColors.darkColors.wash);
  });

  testWidgets('长按拖排项目时临时收起所有展开项目，落手后恢复原展开态且不改用户折叠设置', (
    tester,
  ) async {
    final rpc = _FakeRpc();
    final model = _TestModel(
      fakeRpc: rpc,
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.worktrees = parseWorktrees([
      {
        'worktreeId': 'p1::w1',
        'repo': 'alpha',
        'displayName': 'alpha',
        'path': '/Users/x/alpha',
        'isMainWorktree': true,
      },
      {
        'worktreeId': 'p2::w2',
        'repo': 'beta',
        'displayName': 'beta',
        'path': '/Users/x/beta',
        'isMainWorktree': true,
      },
      {
        'worktreeId': 'p3::w3',
        'repo': 'gamma',
        'displayName': 'gamma',
        'path': '/Users/x/gamma',
        'isMainWorktree': true,
      },
    ]);
    model.tabs = {
      'p1::w1': const [
        SessionTab(
          worktreeId: 'p1::w1',
          title: 'Alpha 1',
          terminalId: 't-a1',
          agent: 'claude',
        ),
        SessionTab(
          worktreeId: 'p1::w1',
          title: 'Alpha 2',
          terminalId: 't-a2',
          agent: 'codex',
        ),
      ],
      'p2::w2': const [
        SessionTab(
          worktreeId: 'p2::w2',
          title: 'Beta 1',
          terminalId: 't-b1',
          agent: 'claude',
        ),
        SessionTab(
          worktreeId: 'p2::w2',
          title: 'Beta 2',
          terminalId: 't-b2',
        ),
      ],
      'p3::w3': const [
        SessionTab(
          worktreeId: 'p3::w3',
          title: 'Gamma 1',
          terminalId: 't-g1',
        ),
      ],
    };
    // 用户原本把 gamma 收起着，alpha 和 beta 展开着
    model.toggleProject('gamma');

    await tester.pumpWidget(_wrap(model));
    await tester.pumpAndSettle();

    expect(find.text('Alpha 1'), findsOneWidget);
    expect(find.text('Beta 1'), findsOneWidget);
    expect(find.text('Gamma 1'), findsNothing);
    final expandedAlphaHeight = tester
        .getSize(find.byKey(const ValueKey('alpha')))
        .height;
    expect(expandedAlphaHeight, greaterThan(150));

    // 长按 alpha 标题行触发拖拽：所有展开项目应临时收起为单行紧凑高度
    final from = tester.getCenter(find.text('alpha'));
    final g = await tester.startGesture(from);
    await tester.pump(kLongPressTimeout + const Duration(milliseconds: 50));
    await tester.pump(const Duration(milliseconds: 32));

    expect(find.text('Alpha 1'), findsNothing);
    expect(find.text('Beta 1'), findsNothing);
    expect(find.text('Gamma 1'), findsNothing);

    // 向下拖过 beta（此时卡片都是单行紧凑高度，拖动到 beta 中心即可交换 alpha 与 beta）
    final betaY = tester.getCenter(find.text('beta')).dy;
    for (var i = 1; i <= 8; i++) {
      await g.moveTo(Offset(from.dx, from.dy + (betaY - from.dy + 12) * i / 8));
      await tester.pump(const Duration(milliseconds: 16));
    }
    await tester.pump(const Duration(milliseconds: 120));

    // 拖拽浮层也是收起后的单行紧凑高度，不沿用展开前的超大高度
    final lifted = find.byWidgetPredicate(
      (w) =>
          w is Material &&
          w.elevation > 0 &&
          w.borderRadius == BorderRadius.circular(Rd.card),
    );
    expect(lifted, findsOneWidget);
    expect(tester.getSize(lifted).height, lessThan(100));

    // 松手后顺序保存为 beta 在 alpha 前，原展开项目自动恢复展开，原收起的 gamma 保持收起
    await g.up();
    await tester.pumpAndSettle();

    expect(model.current!.projectOrder, ['beta', 'alpha', 'gamma']);
    expect(find.text('Alpha 1'), findsOneWidget);
    expect(find.text('Beta 1'), findsOneWidget);
    expect(find.text('Gamma 1'), findsNothing);
    expect(model.isCollapsed('alpha'), isFalse);
    expect(model.isCollapsed('beta'), isFalse);
    expect(model.isCollapsed('gamma'), isTrue);
  });
}
