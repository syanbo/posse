import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/workspace/models.dart';
import 'package:posse_mobile/workspace/session_tree.dart';
import 'package:posse_mobile/workspace/workspace.dart';

class _StubRpc implements PhoneRpc {
  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration timeout = const Duration(seconds: 20),
  }) async => const {};

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _TreeTestModel extends PosseAppModel {
  _TreeTestModel()
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore()) {
    saved = SavedComputers(
      computers: [SavedComputer(id: 'mac@ws://127.0.0.1:6788', code: '')],
      active: 'mac@ws://127.0.0.1:6788',
    );
  }

  final _rpc = _StubRpc();

  @override
  PhoneRpc? get rpc => _rpc;
}

Widget _app(_TreeTestModel model) => ListenableBuilder(
  listenable: model,
  builder: (_, _) => MaterialApp(
    theme: posseTheme(Brightness.dark),
    locale: const Locale('zh'),
    localizationsDelegates: AppLocalizations.localizationsDelegates,
    supportedLocales: AppLocalizations.supportedLocales,
    home: WorkspaceScreen(model: model),
  ),
);

void main() {
  test('parseTabs parses coordinatorId and ignores empty values', () {
    final tabs = parseTabs('p1::w1', [
      {
        'type': 'terminal',
        'terminal': 't1',
        'title': 'Root',
        'launchAgent': 'antigravity',
        'coordinatorId': '',
      },
      {
        'type': 'terminal',
        'terminal': 't2',
        'title': 'Worker',
        'launchAgent': 'claude',
        'coordinatorId': 't1',
      },
    ]);
    expect(tabs[0].coordinatorId, isNull);
    expect(tabs[1].coordinatorId, 't1');
  });

  test(
    'HomeSessionIndex builds nested trees, cross-worktree shadows, cross-project tags, and cycle guard',
    () {
      final worktrees = parseWorktrees([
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
          'displayName': 'apns-retry',
          'path': '/Users/x/.posse/wt/apns-retry',
          'branch': 'wt/apns-retry',
          'isWorktree': true,
        },
        {
          'worktreeId': 'p2::w1',
          'repo': 'posse-relay',
          'displayName': 'posse-relay',
          'path': '/Users/x/posse-relay',
          'branch': 'main',
          'isMainWorktree': true,
        },
      ]);

      final ordered = <String, List<SessionTab>>{
        'p1::w1': const [
          SessionTab(
            worktreeId: 'p1::w1',
            title: '重构移动端推送通道',
            terminalId: 't-root',
            agent: 'antigravity',
            posse: 'tasks',
          ),
          SessionTab(
            worktreeId: 'p1::w1',
            title: '排查 QUIC 断线重连死锁',
            terminalId: 't-w1',
            agent: 'claude',
            posse: 'waiting',
            coordinatorId: 't-root',
          ),
          // 环引用保护：A <-> B 不会死循环
          SessionTab(
            worktreeId: 'p1::w1',
            title: 'Cycle A',
            terminalId: 't-cyc-a',
            agent: 'codex',
            coordinatorId: 't-cyc-b',
          ),
          SessionTab(
            worktreeId: 'p1::w1',
            title: 'Cycle B',
            terminalId: 't-cyc-b',
            agent: 'codex',
            coordinatorId: 't-cyc-a',
          ),
        ],
        'p1::w2': const [
          SessionTab(
            worktreeId: 'p1::w2',
            title: '补全 APNs 退避重试单测',
            terminalId: 't-w2',
            agent: 'codex',
            posse: 'working',
            coordinatorId: 't-root',
          ),
        ],
        'p2::w1': const [
          SessionTab(
            worktreeId: 'p2::w1',
            title: '核对中继服务状态码',
            terminalId: 't-w2-1',
            agent: 'claude',
            posse: 'working',
            coordinatorId: 't-w2',
          ),
        ],
      };

      final idx = HomeSessionIndex(
        worktrees: worktrees,
        orderedTabs: ordered,
        draftsLabel: '草稿',
        mainLabel: '主工作区',
      );

      final mainTree = idx.buildWorkspace(
        worktrees[0],
        isCollapsed: (_) => false,
        stateOf: (t) => t.shown,
      );
      final rootGroup = mainTree.groups.first;
      expect(rootGroup.root.terminalId, 't-root');
      expect(rootGroup.totalDescendants, 3);
      expect(rootGroup.waitingDescendants, 1);
      expect(
        rootGroup.entries.map((e) => (e.tab.terminalId, e.depth)).toList(),
        [('t-root', 0), ('t-w1', 1), ('t-w2', 1), ('t-w2-1', 2)],
      );
      expect(rootGroup.entries[1].remoteLabel, isNull);
      expect(rootGroup.entries[2].remoteLabel, 'wt/apns-retry');
      expect(rootGroup.entries[2].isShadow, isTrue);
      expect(rootGroup.entries[3].remoteLabel, 'posse-relay');
      expect(rootGroup.entries[3].isShadow, isTrue);

      // 同项目跨 worktree 已被吸收到上方派发树，原 worktree 不重复展示
      final wtTree = idx.buildWorkspace(
        worktrees[1],
        isCollapsed: (_) => false,
        stateOf: (t) => t.shown,
      );
      expect(wtTree.groups, isEmpty);
      expect(wtTree.absorbedCount, 1);

      // 跨项目保留原位入口并标注来源项目
      final relayTree = idx.buildWorkspace(
        worktrees[2],
        isCollapsed: (_) => false,
        stateOf: (t) => t.shown,
      );
      expect(relayTree.groups, hasLength(1));
      expect(relayTree.groups.single.entries.single.fromProjectLabel, 'posse');
    },
  );

  testWidgets(
    'home projects & running views render tree guides, subtitle branch badges, and collapsible parent chip',
    (tester) async {
      final model = _TreeTestModel();
      model.worktrees = parseWorktrees([
        {
          'worktreeId': 'p1::w1',
          'repo': 'posse',
          'displayName': 'posse',
          'path': '/Users/x/posse',
          'branch': 'main',
          'isMainWorktree': true,
          'liveTerminalCount': 2,
        },
        {
          'worktreeId': 'p1::w2',
          'repo': 'posse',
          'displayName': 'apns-retry',
          'path': '/Users/x/.posse/wt/apns-retry',
          'branch': 'wt/apns-retry',
          'isWorktree': true,
          'liveTerminalCount': 1,
        },
        {
          'worktreeId': 'p2::w1',
          'repo': 'notes',
          'displayName': 'notes',
          'path': '/Users/x/notes',
          'branch': 'main',
          'isMainWorktree': true,
          'liveTerminalCount': 1,
        },
      ]);
      model.tabs = {
        'p1::w1': const [
          SessionTab(
            worktreeId: 'p1::w1',
            title: '重构移动端推送通道',
            terminalId: 't-root',
            agent: 'antigravity',
            posse: 'tasks',
          ),
          SessionTab(
            worktreeId: 'p1::w1',
            title: '排查 QUIC 断线重连死锁',
            terminalId: 't-w1',
            agent: 'claude',
            posse: 'waiting',
            coordinatorId: 't-root',
          ),
        ],
        'p1::w2': const [
          SessionTab(
            worktreeId: 'p1::w2',
            title: '补全 APNs 退避重试单测',
            terminalId: 't-w2',
            agent: 'codex',
            posse: 'working',
            coordinatorId: 't-root',
          ),
        ],
        'p2::w1': const [
          SessionTab(
            worktreeId: 'p2::w1',
            title: '整理周报',
            terminalId: 't-idle',
            agent: 'claude',
            posse: 'idle',
          ),
        ],
      };

      await tester.pumpWidget(_app(model));
      await tester.pumpAndSettle();

      // 树形展开态：主会话、同区子会话、跨区影子行均可见；跨区子会话只出现一次，原 worktree 保持简洁单行
      expect(find.text('重构移动端推送通道'), findsOneWidget);
      expect(find.text('排查 QUIC 断线重连死锁'), findsOneWidget);
      expect(find.text('补全 APNs 退避重试单测'), findsOneWidget);
      expect(find.text('apns-retry'), findsOneWidget);
      expect(
        find.byWidgetPredicate(
          (w) => w is CustomPaint && w.painter is SessionTreeGuidePainter,
        ),
        findsNWidgets(3),
      );

      // 点主会话行尾折叠胶囊：收起子树并在胶囊上显示「2 · 1待」
      final chip = find.byKey(const ValueKey('linked-tree-toggle-t-root'));
      expect(chip, findsOneWidget);
      await tester.tap(chip);
      await tester.pumpAndSettle();
      expect(model.isSessionTreeCollapsed('t-root'), isTrue);
      expect(find.text('排查 QUIC 断线重连死锁'), findsNothing);
      expect(find.text('补全 APNs 退避重试单测'), findsNothing);
      expect(find.text('2 · 1待'), findsOneWidget);

      // 再点一次恢复展开
      await tester.tap(chip);
      await tester.pumpAndSettle();
      expect(find.text('排查 QUIC 断线重连死锁'), findsOneWidget);

      // 切到「运行中」视图：主会话带着待处理子会话整体排在空闲会话前面
      await tester.tap(find.text('运行中'));
      await tester.pumpAndSettle();
      expect(find.text('重构移动端推送通道'), findsOneWidget);
      expect(find.text('排查 QUIC 断线重连死锁'), findsOneWidget);
      expect(find.text('补全 APNs 退避重试单测'), findsOneWidget);
      expect(
        tester.getTopLeft(find.text('重构移动端推送通道')).dy,
        lessThan(tester.getTopLeft(find.text('整理周报')).dy),
      );
      expect(
        tester.getTopLeft(find.text('排查 QUIC 断线重连死锁')).dy,
        lessThan(tester.getTopLeft(find.text('整理周报')).dy),
      );
    },
  );
}
