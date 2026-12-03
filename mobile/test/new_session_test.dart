import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/reicon.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/workspace/agent_models.dart';
import 'package:posse_mobile/workspace/models.dart';
import 'package:posse_mobile/workspace/new_session.dart';

class _FakeRpc implements PhoneRpc {
  _FakeRpc(this.handler);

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

class _TestAppModel extends PosseAppModel {
  _TestAppModel({this.fakeRpc})
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  PhoneRpc? fakeRpc;

  @override
  PhoneRpc? get rpc => fakeRpc;
}

WorktreeRow _sampleWorktree() => const WorktreeRow(
  id: 'w1',
  repo: 'Posse',
  name: 'main',
  path: '/repo/posse',
  branch: 'main',
  live: 0,
  isMain: true,
  lastActivityAt: 1700000000,
);

Map<String, Object?> _claudeCatalogJson() => {
  'agent': 'claude',
  'defaultModel': 'claude-opus-5-5',
  'efforts': ['low', 'medium', 'high', 'max'],
  'supportsFast': true,
  'models': [
    {
      'id': 'claude-opus-5-5',
      'label': 'Opus 5.5',
      'aliases': ['opus'],
      'default': true,
      'efforts': ['low', 'medium', 'high', 'max'],
      'supportsFast': true,
    },
    {
      'id': 'claude-haiku-5-5',
      'label': 'Haiku 5.5',
      'aliases': ['haiku'],
      'efforts': <String>[],
      'supportsFast': false,
    },
  ],
};

Map<String, Object?> _cursorCatalogJson() => {
  'agent': 'cursor',
  'groups': [
    {
      'id': 'gpt-5.4',
      'label': 'GPT-5.4',
      'efforts': ['low', 'high'],
      'defaultEffort': 'high',
      'supportsFast': true,
      'variants': [
        {'id': 'gpt-5.4-low', 'effort': 'low', 'fast': false},
        {'id': 'gpt-5.4-high', 'effort': 'high', 'fast': false},
        {'id': 'gpt-5.4-high-fast', 'effort': 'high', 'fast': true},
      ],
    },
  ],
};

Widget _wrapApp(GlobalKey ctx, Widget? child) => MaterialApp(
  locale: const Locale('en'),
  theme: posseTheme(Brightness.dark),
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: Scaffold(key: ctx, body: child ?? const SizedBox.shrink()),
);

// 新建会话面板只列电脑上能用的 agent（装了、又没在设置里关掉），加上普通终端；
// 列表变了，没点过的跟着选第一个，选中的被关掉了也换掉。
void main() {
  testWidgets('new session lists the computer agents', (tester) async {
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.agents = const ['codex', 'cursor'];
    final ctx = GlobalKey();
    await tester.pumpWidget(_wrapApp(ctx, null));
    showNewSession(ctx.currentContext!, model).ignore();
    await tester.pumpAndSettle();

    expect(find.text('Codex'), findsOneWidget);
    expect(find.text('Cursor'), findsOneWidget);
    expect(find.text('Terminal'), findsOneWidget);
    expect(find.text('Claude'), findsNothing);
    expect(find.text('Grok'), findsNothing);
    expect(find.text('Start Chat with Codex'), findsOneWidget);

    // 电脑上关掉了 Codex：默认换成剩下的第一个
    model.agents = const ['cursor'];
    // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
    model.notifyListeners();
    await tester.pumpAndSettle();
    expect(find.text('Codex'), findsNothing);
    expect(find.text('Start Chat with Cursor'), findsOneWidget);

    // 用户选了终端，列表再变也不换
    await tester.tap(find.text('Terminal'));
    await tester.pumpAndSettle();
    model.agents = const ['claude', 'cursor'];
    // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
    model.notifyListeners();
    await tester.pumpAndSettle();
    expect(find.text('Open Terminal'), findsOneWidget);
    expect(find.text('Claude'), findsOneWidget);
  });

  testWidgets(
    'supported host picks model, effort, fast, unfocuses prompt, and sends createTerminal params',
    (tester) async {
      final rpc = _FakeRpc((method, params) async {
        switch (method) {
          case 'preflight.detectAgents':
            return {
              'value': ['claude', 'cursor'],
            };
          case 'agent.models':
            if (params['agent'] == 'cursor') return _cursorCatalogJson();
            return _claudeCatalogJson();
          case 'session.tabs.createTerminal':
            // 已在 calls 里记录完整参数，返回空对象避免测试里拉起整个会话页定时器
            return const {};
          case 'session.tabs.list':
            return {
              'tabs': [
                {
                  'terminal': 't-1',
                  'title': 'Claude',
                  'agent': 'claude',
                  'eligible': true,
                },
              ],
            };
          default:
            return const {};
        }
      });
      final model = _TestAppModel(fakeRpc: rpc)
        ..agents = const ['claude', 'cursor']
        ..worktrees = [_sampleWorktree()]
        ..hostStatus = const HostStatusInfo(capabilities: {'models'});

      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(
        ctx.currentContext!,
        model,
        worktree: _sampleWorktree(),
      ).ignore();
      await tester.pumpAndSettle();

      // 显示模型行、思考深度芯片与 Reicons.bolt 快速芯片
      expect(find.text('Model'), findsOneWidget);
      expect(find.text('Default (Opus 5.5)'), findsOneWidget);
      expect(find.text('Fast'), findsOneWidget);
      expect(
        find.byWidgetPredicate(
          (w) => w is ReiconView && w.icon == Reicons.bolt,
        ),
        findsOneWidget,
      );

      // 先聚焦提示词输入框，再点 Model 打开嵌套选择器前应自动收焦点
      await tester.tap(find.byType(TextField));
      await tester.pump();
      expect(FocusManager.instance.primaryFocus, isNotNull);

      await tester.tap(find.text('Model'));
      await tester.pumpAndSettle();
      expect(find.text('Choose Claude Model'), findsOneWidget);

      // 精确别名搜索不应重复展示自定义模型项
      await tester.enterText(find.byType(TextField).last, 'opus');
      await tester.pumpAndSettle();
      expect(find.text('Opus 5.5'), findsOneWidget);
      expect(find.text('Use custom model “opus”'), findsNothing);

      // 选中 Opus 5.5 并关闭嵌套面板
      await tester.tap(find.text('Opus 5.5'));
      await tester.pumpAndSettle();
      expect(model.agentLaunchPref('claude').model, 'claude-opus-5-5');

      // 选中 High 与显式 Fast 开启 -> 再次点击保留显式 false -> 再点回 true
      await tester.tap(find.text('High'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Fast'));
      await tester.pumpAndSettle();
      expect(model.agentLaunchPref('claude').fast, isTrue);

      await tester.tap(find.text('Fast'));
      await tester.pumpAndSettle();
      expect(model.agentLaunchPref('claude').fast, isFalse);

      await tester.tap(find.text('Fast'));
      await tester.pumpAndSettle();
      expect(model.agentLaunchPref('claude').fast, isTrue);

      // 切到 Cursor，选择 GPT-5.4 + High + Fast -> 落盘真实变体 ID
      await tester.tap(find.text('Cursor'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Model'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('GPT-5.4'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Fast'));
      await tester.pumpAndSettle();
      expect(model.agentLaunchPref('cursor').model, 'gpt-5.4-high-fast');

      // 切到不支持 fast 的 Low，应清除 Fast 并更新为 gpt-5.4-low
      await tester.tap(find.text('Low'));
      await tester.pumpAndSettle();
      expect(model.agentLaunchPref('cursor').model, 'gpt-5.4-low');
      expect(model.agentLaunchPref('cursor').fast, isNull);
      expect(find.text('Fast'), findsNothing);

      // 切回 Claude 并启动，校验 createTerminal 携带 model/effort/fast
      await tester.tap(find.text('Claude'));
      await tester.pumpAndSettle();
      final startBtn = find.text('Start Chat with Claude');
      await tester.ensureVisible(startBtn);
      await tester.pumpAndSettle();
      await tester.tap(startBtn);
      await tester.pump();
      await tester.pump();

      final createCall = rpc.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .single;
      expect(createCall.$2['agent'], 'claude');
      expect(createCall.$2['model'], 'claude-opus-5-5');
      expect(createCall.$2['effort'], 'high');
      expect(createCall.$2['fast'], isTrue);
      await tester.pumpAndSettle();
    },
  );

  testWidgets(
    'unsupported host hides model UI and never sends model/effort/fast',
    (tester) async {
      final rpc = _FakeRpc((method, params) async {
        switch (method) {
          case 'preflight.detectAgents':
            return {
              'value': ['claude'],
            };
          case 'session.tabs.createTerminal':
            return const {};
          case 'session.tabs.list':
            return {
              'tabs': [
                {
                  'terminal': 't-legacy',
                  'title': 'Claude',
                  'agent': 'claude',
                  'eligible': true,
                },
              ],
            };
          default:
            throw RpcException('method_not_found', 'unsupported');
        }
      });
      final model = _TestAppModel(fakeRpc: rpc)
        ..agents = const ['claude']
        ..worktrees = [_sampleWorktree()]
        ..hostStatus = const HostStatusInfo(capabilities: {'desk'});
      model.setAgentLaunchPref(
        'claude',
        const AgentLaunchPref(
          model: 'claude-opus-5-5',
          effort: 'high',
          fast: true,
        ),
      );

      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(
        ctx.currentContext!,
        model,
        worktree: _sampleWorktree(),
      ).ignore();
      await tester.pumpAndSettle();

      expect(find.text('Model'), findsNothing);
      expect(find.text('Fast'), findsNothing);
      expect(rpc.calls.where((c) => c.$1 == 'agent.models'), isEmpty);

      final startBtn = find.text('Start Chat with Claude');
      await tester.ensureVisible(startBtn);
      await tester.pumpAndSettle();
      await tester.tap(startBtn);
      await tester.pump();
      await tester.pump();
      final createCall = rpc.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .single;
      expect(createCall.$2.containsKey('model'), isFalse);
      expect(createCall.$2.containsKey('effort'), isFalse);
      expect(createCall.$2.containsKey('fast'), isFalse);
      await tester.pumpAndSettle();
    },
  );

  testWidgets('narrow screen scrolls 5 agents + Terminal without overflow', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(360, 640);
    tester.view.devicePixelRatio = 1.0;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);

    final model = _TestAppModel()
      ..agents = const [
        'claude',
        'codex',
        'cursor',
        'grok',
        'antigravity',
      ]
      ..worktrees = [_sampleWorktree()];

    final ctx = GlobalKey();
    await tester.pumpWidget(_wrapApp(ctx, null));
    showNewSession(
      ctx.currentContext!,
      model,
      worktree: _sampleWorktree(),
    ).ignore();
    await tester.pumpAndSettle();
    expect(tester.takeException(), isNull);
    expect(find.text('Claude'), findsOneWidget);
    await tester.drag(find.text('Codex'), const Offset(-800, 0));
    await tester.pumpAndSettle();
    expect(find.text('Terminal'), findsOneWidget);
  });

  testWidgets('filters retired agents reported by older hosts', (tester) async {
    final rpc = _FakeRpc((method, params) async {
      if (method == 'preflight.detectAgents') {
        return {
          'value': ['zcode', 'claude'],
        };
      }
      return const {};
    });
    final model = _TestAppModel(fakeRpc: rpc)
      ..agents = const ['zcode', 'claude']
      ..worktrees = [_sampleWorktree()];

    final ctx = GlobalKey();
    await tester.pumpWidget(_wrapApp(ctx, null));
    showNewSession(
      ctx.currentContext!,
      model,
      worktree: _sampleWorktree(),
    ).ignore();
    await tester.pumpAndSettle();
    expect(find.text('ZCode'), findsNothing);
    expect(find.text('zcode'), findsNothing);
    expect(find.text('Start Chat with Claude'), findsOneWidget);
  });

  testWidgets(
    'Stage 3 review regressions: build-safe, unconfirmed host, hidden prefs, picker route/RPC, landscape keyboard, cursor variant & default Haiku',
    (tester) async {
      // 1. P1-1: 上层根组件监听同一 model 且冷缓存首次打开新建会话，不能报 setState during build
      final slowCatalog = Completer<Map<String, Object?>>();
      final rpc1 = _FakeRpc((method, params) async {
        switch (method) {
          case 'preflight.detectAgents':
            return {
              'value': ['claude', 'cursor'],
            };
          case 'agent.models':
            if (params['agent'] == 'cursor') return _cursorCatalogJson();
            return slowCatalog.future;
          case 'session.tabs.createTerminal':
            return const {};
          default:
            return const {};
        }
      });
      final model1 = _TestAppModel(fakeRpc: rpc1)
        ..agents = const ['claude', 'cursor']
        ..worktrees = [_sampleWorktree()]
        ..hostStatus = const HostStatusInfo(capabilities: {'models'})
        ..setAgentLaunchPref(
          'claude',
          const AgentLaunchPref(
            model: 'claude-haiku-5-5',
            effort: 'high',
            fast: true,
          ),
        );
      final ctx1 = GlobalKey();
      await tester.pumpWidget(
        AnimatedBuilder(
          animation: model1,
          builder: (_, _) => _wrapApp(ctx1, null),
        ),
      );
      showNewSession(
        ctx1.currentContext!,
        model1,
        worktree: _sampleWorktree(),
      ).ignore();
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 350));
      expect(tester.takeException(), isNull);

      // 2. P1-3: 目录仍在加载时隐藏档位与快速开关，此时立即启动绝不能发未确认的 effort=high 或 fast=true
      final startBtn1 = find.text('Start Chat with Claude');
      await tester.ensureVisible(startBtn1);
      await tester.pump(const Duration(milliseconds: 50));
      await tester.tap(startBtn1);
      await tester.pump();
      final loadingCall = rpc1.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .last;
      expect(loadingCall.$2.containsKey('effort'), isFalse);
      expect(loadingCall.$2.containsKey('fast'), isFalse);

      // 完成目录加载后，Haiku 无档位，再次启动绝不能发隐藏的 effort=high 与 fast=true
      slowCatalog.complete(_claudeCatalogJson());
      await tester.pumpAndSettle();
      await tester.ensureVisible(startBtn1);
      await tester.pumpAndSettle();
      await tester.tap(startBtn1);
      await tester.pump();
      final haikuCall = rpc1.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .last;
      expect(haikuCall.$2['model'], 'claude-haiku-5-5');
      expect(haikuCall.$2.containsKey('effort'), isFalse);
      expect(haikuCall.$2.containsKey('fast'), isFalse);

      // 3. P2-2: Cursor 手输已知真实变体 gpt-5.4-low 不应按默认 high 显示 Fast 开关
      await tester.tap(find.text('Cursor'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Model'));
      await tester.pumpAndSettle();
      await tester.enterText(find.byType(TextField).last, 'gpt-5.4-low');
      await tester.pumpAndSettle();
      await tester.tap(find.text('Use custom model “gpt-5.4-low”'));
      await tester.pumpAndSettle();
      expect(model1.agentLaunchPref('cursor').model, 'gpt-5.4-low');
      expect(model1.agentLaunchPref('cursor').effort, 'low');
      expect(find.text('Fast'), findsNothing);

      // 4. P1-4: 嵌套选择器在连续两次断线通知下只关闭自己，不误关下层新建会话面板
      await tester.tap(find.text('Model'));
      await tester.pumpAndSettle();
      expect(find.text('Choose Cursor Model'), findsOneWidget);
      model1.fakeRpc = null;
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      model1.notifyListeners();
      await tester.pump();
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      model1.notifyListeners();
      await tester.pumpAndSettle();
      expect(find.text('Choose Cursor Model'), findsNothing);
      expect(find.text('New Session'), findsOneWidget);
    },
  );

  testWidgets(
    'unconfirmed host omits model fields, default Haiku hides efforts, and landscape keyboard has no overflow',
    (tester) async {
      // 1. P1-2: hostStatus 尚未返回时（未确认能力），启动绝不发送 model/effort/fast
      final unconfirmedRpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude'],
          };
        }
        return const {};
      });
      final mUnconfirmed = _TestAppModel(fakeRpc: unconfirmedRpc)
        ..agents = const ['claude']
        ..worktrees = [_sampleWorktree()]
        ..setAgentLaunchPref(
          'claude',
          const AgentLaunchPref(
            model: 'claude-opus-5-5',
            effort: 'high',
            fast: true,
          ),
        );
      final ctxU = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctxU, null));
      showNewSession(
        ctxU.currentContext!,
        mUnconfirmed,
        worktree: _sampleWorktree(),
      ).ignore();
      await tester.pumpAndSettle();
      await tester.tap(find.text('Start Chat with Claude'));
      await tester.pump();
      final callU = unconfirmedRpc.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .single;
      expect(callU.$2.containsKey('model'), isFalse);
      expect(callU.$2.containsKey('effort'), isFalse);
      expect(callU.$2.containsKey('fast'), isFalse);

      // 2. P2-3 + P2-1: 默认模型为 Haiku 时隐藏档位，横屏键盘挤压模型选择器零溢出
      tester.view.physicalSize = const Size(700, 400);
      tester.view.devicePixelRatio = 1.0;
      tester.view.viewInsets = const FakeViewPadding(bottom: 275);
      addTearDown(() {
        tester.view.resetPhysicalSize();
        tester.view.resetDevicePixelRatio();
        tester.view.resetViewInsets();
      });

      final haikuDefRpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude'],
          };
        }
        if (method == 'agent.models') {
          return {
            'agent': 'claude',
            'defaultModel': 'claude-haiku-5-5',
            'efforts': ['low', 'high'],
            'models': [
              {
                'id': 'claude-haiku-5-5',
                'label': 'Haiku 5.5',
                'default': true,
                'efforts': <String>[],
                'supportsFast': false,
              },
            ],
          };
        }
        return const {};
      });
      final mHaiku = _TestAppModel(fakeRpc: haikuDefRpc)
        ..agents = const ['claude']
        ..worktrees = [_sampleWorktree()]
        ..hostStatus = const HostStatusInfo(capabilities: {'models'});
      final ctxH = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctxH, null));
      showNewSession(
        ctxH.currentContext!,
        mHaiku,
        worktree: _sampleWorktree(),
      ).ignore();
      await tester.pumpAndSettle();
      expect(find.text('Default (Haiku 5.5)'), findsOneWidget);
      expect(find.text('Effort'), findsNothing);

      await tester.ensureVisible(find.text('Model'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Model'));
      await tester.pumpAndSettle();
      expect(tester.takeException(), isNull);
    },
  );

  testWidgets(
    'Stage 3 Round 2 regressions: fastUnknown omits hidden fast, Cursor default group effort sends variant, pre-first-frame disconnect dismisses picker',
    (tester) async {
      // 1. fastUnknown 模型（无快速开关）启动不发隐藏 fast=true
      final fuRpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude', 'cursor'],
          };
        }
        if (method == 'agent.models') {
          if (params['agent'] == 'cursor') {
            return {..._cursorCatalogJson(), 'defaultModel': 'gpt-5.4'};
          }
          return {
            'agent': 'claude',
            'models': [
              {
                'id': 'claude-legacy-4-0',
                'label': 'Legacy 4.0',
                'efforts': ['low', 'high'],
                'supportsFast': false,
                'fastUnknown': true,
              },
            ],
          };
        }
        return const {};
      });
      final m = _TestAppModel(fakeRpc: fuRpc)
        ..agents = const ['claude', 'cursor']
        ..worktrees = [_sampleWorktree()]
        ..hostStatus = const HostStatusInfo(capabilities: {'models'})
        ..setAgentLaunchPref(
          'claude',
          const AgentLaunchPref(
            model: 'claude-legacy-4-0',
            effort: 'high',
            fast: true,
          ),
        );
      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(
        ctx.currentContext!,
        m,
        worktree: _sampleWorktree(),
      ).ignore();
      await tester.pumpAndSettle();
      expect(find.text('Fast'), findsNothing);
      final startBtn = find.text('Start Chat with Claude');
      await tester.ensureVisible(startBtn);
      await tester.pumpAndSettle();
      await tester.tap(startBtn);
      await tester.pump();
      final fuCall = fuRpc.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .last;
      expect(fuCall.$2['model'], 'claude-legacy-4-0');
      expect(fuCall.$2.containsKey('fast'), isFalse);

      // 2. Cursor 默认组为 gpt-5.4 时，选 Low 会落盘真实变体 gpt-5.4-low 且启动发出 gpt-5.4-low
      await tester.tap(find.text('Cursor'));
      await tester.pumpAndSettle();
      expect(find.text('Default (GPT-5.4)'), findsOneWidget);
      await tester.tap(find.text('Low'));
      await tester.pumpAndSettle();
      expect(m.agentLaunchPref('cursor').model, 'gpt-5.4-low');
      final startCursor = find.text('Start Chat with Cursor');
      await tester.ensureVisible(startCursor);
      await tester.pumpAndSettle();
      await tester.tap(startCursor);
      await tester.pump();
      final cursorDefCall = fuRpc.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .last;
      expect(cursorDefCall.$2['model'], 'gpt-5.4-low');

      // 2b. Cursor 切回 Default 后只点 Fast，不把 Default 改成显式 High
      await tester.ensureVisible(find.text('Default'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Default'));
      await tester.pumpAndSettle();
      expect(m.agentLaunchPref('cursor').effort, isEmpty);
      await tester.tap(find.text('Fast'));
      await tester.pumpAndSettle();
      expect(m.agentLaunchPref('cursor').model, 'gpt-5.4-high-fast');
      expect(m.agentLaunchPref('cursor').effort, isEmpty);

      // 3. 选择器推入后、首帧前断线，面板应自动收起而非盖在新建会话上
      await tester.ensureVisible(find.text('Model'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Model'));
      // 不 pump 首帧即断开 RPC 并通知
      m.fakeRpc = null;
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      m.notifyListeners();
      await tester.pumpAndSettle();
      expect(find.text('Choose Cursor Model'), findsNothing);
      expect(find.text('New Session'), findsOneWidget);
    },
  );

  testWidgets(
    'Stage 3 Round 3 regressions: cold-start explicit fast=false preserved and stale Cursor effort does not pick unrelated variant',
    (tester) async {
      // 1. 显式 fast=false 在目录尚未返回（冷启动）时也必须发送，以覆盖主机默认快速开启
      final slowClaude = Completer<Map<String, Object?>>();
      final rpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude', 'cursor'],
          };
        }
        if (method == 'agent.models') {
          if (params['agent'] == 'claude') return slowClaude.future;
          return {
            'agent': 'cursor',
            'defaultModel': 'gpt-5.5',
            'groups': [
              {
                'id': 'gpt-5.5',
                'label': 'GPT-5.5',
                'efforts': ['medium', 'high'],
                'defaultEffort': 'medium',
                'variants': [
                  {'id': 'gpt-5.5-high', 'effort': 'high', 'fast': false},
                  {'id': 'gpt-5.5-medium', 'effort': 'medium', 'fast': false},
                ],
              },
            ],
          };
        }
        return const {};
      });
      final m = _TestAppModel(fakeRpc: rpc)
        ..agents = const ['claude', 'cursor']
        ..worktrees = [_sampleWorktree()]
        ..hostStatus = const HostStatusInfo(capabilities: {'models'})
        ..setAgentLaunchPref(
          'claude',
          const AgentLaunchPref(model: 'claude-opus-5-5', fast: false),
        )
        ..setAgentLaunchPref('cursor', const AgentLaunchPref(effort: 'low'));
      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(
        ctx.currentContext!,
        m,
        worktree: _sampleWorktree(),
      ).ignore();
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 350));

      final startClaude = find.text('Start Chat with Claude');
      await tester.ensureVisible(startClaude);
      await tester.pump(const Duration(milliseconds: 50));
      await tester.tap(startClaude);
      await tester.pump();
      final coldCall = rpc.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .last;
      expect(coldCall.$2['model'], 'claude-opus-5-5');
      expect(coldCall.$2['fast'], isFalse);

      // 2. 跨机残留的 Cursor effort=low 在仅支持 medium/high 的目标默认组上绝不能误选 gpt-5.5-high
      await tester.tap(find.text('Cursor'));
      await tester.pumpAndSettle();
      final startCursor = find.text('Start Chat with Cursor');
      await tester.ensureVisible(startCursor);
      await tester.pumpAndSettle();
      await tester.tap(startCursor);
      await tester.pump();
      final staleCursorCall = rpc.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .last;
      expect(staleCursorCall.$2.containsKey('model'), isFalse);
      slowClaude.complete(_claudeCatalogJson());
      await tester.pumpAndSettle();
    },
  );

  testWidgets(
    'Stage 3 Round 4 regressions: cross-host missing Cursor -fast falls back to non-fast, exact variant ID preserved, busy blocks model picker',
    (tester) async {
      // 1. 跨机切到无 -fast 变体的同组 GPT-5.4 时，隐藏 Fast 且回落到存在的 gpt-5.4-high
      final targetRpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['cursor'],
          };
        }
        if (method == 'agent.models') {
          return {
            'agent': 'cursor',
            'defaultModel': 'gpt-5.4',
            'groups': [
              {
                'id': 'gpt-5.4',
                'label': 'GPT-5.4',
                'efforts': ['high', 'xhigh'],
                'defaultEffort': 'high',
                'supportsFast': false,
                'variants': [
                  {'id': 'gpt-5.4-high', 'effort': 'high', 'fast': false},
                  {'id': 'gpt-5.4-xhigh', 'effort': 'xhigh', 'fast': false},
                  {
                    'id': 'gpt-5.4-extra-high',
                    'effort': 'xhigh',
                    'fast': false,
                  },
                ],
              },
            ],
          };
        }
        return const {};
      });
      final m = _TestAppModel(fakeRpc: targetRpc)
        ..agents = const ['cursor']
        ..worktrees = [_sampleWorktree()]
        ..hostStatus = const HostStatusInfo(capabilities: {'models'})
        ..setAgentLaunchPref(
          'cursor',
          const AgentLaunchPref(
            model: 'gpt-5.4-high-fast',
            modelGroup: 'gpt-5.4',
            modelLabel: 'GPT-5.4',
            fast: true,
          ),
        );
      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(
        ctx.currentContext!,
        m,
        worktree: _sampleWorktree(),
      ).ignore();
      await tester.pumpAndSettle();
      expect(find.text('Fast'), findsNothing);
      final startCursor = find.text('Start Chat with Cursor');
      await tester.ensureVisible(startCursor);
      await tester.pumpAndSettle();
      await tester.tap(startCursor);
      await tester.pump();
      final fallbackCall = targetRpc.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .last;
      expect(fallbackCall.$2['model'], 'gpt-5.4-high');

      // 2. 手输同档位精确变体 gpt-5.4-extra-high 必须保留原 ID 不被 gpt-5.4-xhigh 替换
      await tester.ensureVisible(find.text('Model'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Model'));
      await tester.pumpAndSettle();
      await tester.enterText(find.byType(TextField).last, 'gpt-5.4-extra-high');
      await tester.pumpAndSettle();
      await tester.tap(find.text('Use custom model “gpt-5.4-extra-high”'));
      await tester.pumpAndSettle();
      expect(m.agentLaunchPref('cursor').model, 'gpt-5.4-extra-high');
      await tester.ensureVisible(startCursor);
      await tester.pumpAndSettle();
      await tester.tap(startCursor);
      await tester.pump();
      final exactCall = targetRpc.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .last;
      expect(exactCall.$2['model'], 'gpt-5.4-extra-high');

      // 3. 启动进行中（Starting…）点击 Model 行不能弹出嵌套模型选择器
      final pendingStart = Completer<Map<String, Object?>>();
      final busyRpc = _FakeRpc((method, params) async {
        if (method == 'session.tabs.createTerminal') return pendingStart.future;
        return const {};
      });
      m.fakeRpc = busyRpc;
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      m.notifyListeners();
      await tester.pumpAndSettle();
      await tester.tap(startCursor);
      await tester.pump();
      expect(find.text('Starting…'), findsOneWidget);
      await tester.ensureVisible(find.text('Model'));
      await tester.tap(find.text('Model'), warnIfMissed: false);
      await tester.pumpAndSettle();
      expect(find.text('Choose Cursor Model'), findsNothing);
      pendingStart.complete(const {});
      await tester.pumpAndSettle();
    },
  );

  testWidgets(
    'Stage 3 Round 5 regressions: cross-host Cursor group fallback (medium-only & xhigh-fast), unlisted custom ID preserved, stale RPC does not query new RPC',
    (tester) async {
      // 1a. 来源保存 gpt-5.4-high-fast (modelGroup: gpt-5.4)，目标同组只有 gpt-5.4-medium -> 发出 gpt-5.4-medium
      final medOnlyRpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['cursor'],
          };
        }
        if (method == 'agent.models') {
          return {
            'agent': 'cursor',
            'defaultModel': 'gpt-5.4',
            'groups': [
              {
                'id': 'gpt-5.4',
                'label': 'GPT-5.4',
                'efforts': ['medium'],
                'defaultEffort': 'medium',
                'supportsFast': false,
                'variants': [
                  {'id': 'gpt-5.4-medium', 'effort': 'medium', 'fast': false},
                ],
              },
            ],
          };
        }
        return const {};
      });
      final m = _TestAppModel(fakeRpc: medOnlyRpc)
        ..agents = const ['cursor']
        ..worktrees = [_sampleWorktree()]
        ..hostStatus = const HostStatusInfo(capabilities: {'models'})
        ..setAgentLaunchPref(
          'cursor',
          const AgentLaunchPref(
            model: 'gpt-5.4-high-fast',
            modelGroup: 'gpt-5.4',
            modelLabel: 'GPT-5.4',
            fast: true,
          ),
        );
      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(
        ctx.currentContext!,
        m,
        worktree: _sampleWorktree(),
      ).ignore();
      await tester.pumpAndSettle();
      expect(find.text('Fast'), findsNothing);
      final startCursor = find.text('Start Chat with Cursor');
      await tester.ensureVisible(startCursor);
      await tester.pumpAndSettle();
      await tester.tap(startCursor);
      await tester.pump();
      expect(
        medOnlyRpc.calls
            .where((c) => c.$1 == 'session.tabs.createTerminal')
            .last
            .$2['model'],
        'gpt-5.4-medium',
      );

      // 1b. 目标同组有 gpt-5.4-xhigh-fast + gpt-5.4-extra-high，来源记忆为 gpt-5.4-extra-high-fast (xhigh, fast=true) -> 应发出 gpt-5.4-xhigh-fast
      final xhighFastRpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['cursor'],
          };
        }
        if (method == 'agent.models') {
          return {
            'agent': 'cursor',
            'groups': [
              {
                'id': 'gpt-5.4',
                'label': 'GPT-5.4',
                'efforts': ['xhigh'],
                'defaultEffort': 'xhigh',
                'supportsFast': true,
                'variants': [
                  {
                    'id': 'gpt-5.4-extra-high',
                    'effort': 'xhigh',
                    'fast': false,
                  },
                  {'id': 'gpt-5.4-xhigh-fast', 'effort': 'xhigh', 'fast': true},
                ],
              },
            ],
          };
        }
        return const {};
      });
      m.fakeRpc = xhighFastRpc;
      m.setAgentLaunchPref(
        'cursor',
        const AgentLaunchPref(
          model: 'gpt-5.4-extra-high-fast',
          modelGroup: 'gpt-5.4',
          modelLabel: 'GPT-5.4',
          effort: 'xhigh',
          fast: true,
        ),
      );
      await tester.pumpAndSettle();
      expect(find.text('Fast'), findsOneWidget);
      await tester.ensureVisible(startCursor);
      await tester.pumpAndSettle();
      await tester.tap(startCursor);
      await tester.pump();
      expect(
        xhighFastRpc.calls
            .where((c) => c.$1 == 'session.tabs.createTerminal')
            .last
            .$2['model'],
        'gpt-5.4-xhigh-fast',
      );

      // 2. 手输目录未列出的自定义 Cursor ID（如 gpt-5.4-high-fast）必须原样保留不被静默改写
      await tester.ensureVisible(find.text('Model'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Model'));
      await tester.pumpAndSettle();
      await tester.enterText(
        find.byType(TextField).last,
        'gpt-5.4-custom-fast',
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text('Use custom model “gpt-5.4-custom-fast”'));
      await tester.pumpAndSettle();
      expect(m.agentLaunchPref('cursor').model, 'gpt-5.4-custom-fast');
      expect(m.agentLaunchPref('cursor').modelGroup, isEmpty);

      // 3. 在 RPC A 发起启动后切到 RPC B，A 回包绝不在 B 上查询 session.tabs.list
      final delayedA = Completer<Map<String, Object?>>();
      final rpcA = _FakeRpc((method, params) async {
        if (method == 'session.tabs.createTerminal') return delayedA.future;
        return const {};
      });
      final rpcB = _FakeRpc((method, params) async => const {});
      m.fakeRpc = rpcA;
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      m.notifyListeners();
      await tester.pumpAndSettle();
      await tester.ensureVisible(startCursor);
      await tester.pumpAndSettle();
      await tester.tap(startCursor);
      await tester.pump();
      // 切换到 RPC B 后，RPC A 迟到返回新终端 ID
      m.fakeRpc = rpcB;
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      m.notifyListeners();
      delayedA.complete({
        'tab': {'terminal': 't-from-a'},
      });
      await tester.pumpAndSettle();
      expect(rpcB.calls.where((c) => c.$1 == 'session.tabs.list'), isEmpty);
    },
  );

  testWidgets(
    'Stage 3 Round 6 regressions: missing entire Cursor group falls back to default, same-frame double tap creates once, connection switch updates worktree',
    (tester) async {
      // 1. 目标电脑目录只有 GPT-5.5、完全不含已记住的 modelGroup=gpt-5.4 时，不发 gpt-5.4-high-fast
      final gpt55Rpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['cursor'],
          };
        }
        if (method == 'agent.models') {
          return {
            'agent': 'cursor',
            'defaultModel': 'gpt-5.5',
            'groups': [
              {
                'id': 'gpt-5.5',
                'label': 'GPT-5.5',
                'efforts': ['high'],
                'defaultEffort': 'high',
                'supportsFast': false,
                'variants': [
                  {'id': 'gpt-5.5-high', 'effort': 'high', 'fast': false},
                ],
              },
            ],
          };
        }
        return const {};
      });
      final w1 = _sampleWorktree();
      const w2 = WorktreeRow(
        id: 'w2',
        repo: 'Other',
        name: 'main',
        path: '/repo/other',
        branch: 'main',
        live: 0,
        isMain: true,
        lastActivityAt: 1700000100,
      );
      final m = _TestAppModel(fakeRpc: gpt55Rpc)
        ..agents = const ['cursor']
        ..worktrees = [w1]
        ..hostStatus = const HostStatusInfo(capabilities: {'models'})
        ..setAgentLaunchPref(
          'cursor',
          const AgentLaunchPref(
            model: 'gpt-5.4-high-fast',
            modelGroup: 'gpt-5.4',
            modelLabel: 'GPT-5.4',
            fast: true,
          ),
        );
      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(ctx.currentContext!, m).ignore();
      await tester.pumpAndSettle();
      expect(find.text('Default (GPT-5.5)'), findsOneWidget);
      final startCursor = find.text('Start Chat with Cursor');
      await tester.ensureVisible(startCursor);
      await tester.pumpAndSettle();
      await tester.tap(startCursor);
      await tester.pump();
      expect(
        gpt55Rpc.calls
            .where((c) => c.$1 == 'session.tabs.createTerminal')
            .single
            .$2
            .containsKey('model'),
        isFalse,
      );

      // 2. 同一帧内连点两次启动按钮，绝不能发出两次 session.tabs.createTerminal
      final pendingA = Completer<Map<String, Object?>>();
      final rpcA = _FakeRpc((method, params) async {
        if (method == 'session.tabs.createTerminal') return pendingA.future;
        return const {};
      });
      m.fakeRpc = rpcA;
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      m.notifyListeners();
      await tester.pumpAndSettle();
      await tester.ensureVisible(startCursor);
      await tester.pumpAndSettle();
      await tester.tap(startCursor);
      await tester.tap(startCursor);
      await tester.pump();
      expect(
        rpcA.calls.where((c) => c.$1 == 'session.tabs.createTerminal').length,
        1,
      );

      // 3. 切到 RPC B 且工作区换成 w2 后，再次点击启动应发 w2 而非旧连接的 w1
      final rpcB = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['cursor'],
          };
        }
        return const {};
      });
      m.fakeRpc = rpcB;
      m.worktrees = const [w2];
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      m.notifyListeners();
      pendingA.complete({
        'tab': {'terminal': 't-old'},
      });
      await tester.pumpAndSettle();
      await tester.ensureVisible(startCursor);
      await tester.pumpAndSettle();
      await tester.tap(startCursor);
      await tester.pump();
      expect(
        rpcB.calls
            .where((c) => c.$1 == 'session.tabs.createTerminal')
            .single
            .$2['worktree'],
        'w2',
      );
    },
  );

  testWidgets(
    'Stage 3 Round 7 regressions: cross-host pending Cursor catalog omits old host fast variant, stale workspace picker does not overwrite new host worktree',
    (tester) async {
      // 1. 在电脑 A 选默认 GPT-5.4 的 Fast 后切到电脑 B（目录延迟返回），立即启动绝不发 A 的 gpt-5.4-high-fast
      final w1 = _sampleWorktree();
      const w2 = WorktreeRow(
        id: 'w2',
        repo: 'HostB',
        name: 'main',
        path: '/repo/hostb',
        branch: 'main',
        live: 0,
        isMain: true,
        lastActivityAt: 1700000200,
      );
      final rpcA = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['cursor'],
          };
        }
        if (method == 'agent.models') {
          return {..._cursorCatalogJson(), 'defaultModel': 'gpt-5.4'};
        }
        return const {};
      });
      final pendingB = Completer<Map<String, Object?>>();
      final rpcB = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['cursor'],
          };
        }
        if (method == 'agent.models') return pendingB.future;
        return const {};
      });
      final m = _TestAppModel(fakeRpc: rpcA)
        ..agents = const ['cursor']
        ..worktrees = [w1]
        ..hostStatus = const HostStatusInfo(capabilities: {'models'});
      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(ctx.currentContext!, m).ignore();
      await tester.pumpAndSettle();

      await tester.tap(find.text('Fast'));
      await tester.pumpAndSettle();
      expect(m.agentLaunchPref('cursor').model, 'gpt-5.4-high-fast');
      expect(m.agentLaunchPref('cursor').modelGroup, 'gpt-5.4');

      // 2. 在 A 上打开工作区选择器，然后切换到只含 w2 且目录加载中的 B
      await tester.tap(find.textContaining('Posse').first);
      await tester.pumpAndSettle();
      expect(find.text('Which Workspace'), findsOneWidget);

      m.fakeRpc = rpcB;
      m.worktrees = const [w2];
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      m.notifyListeners();
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));

      // 点旧工作区选择器里的 Posse，不能把 w1 写回 B 的面板（pendingB 仍在加载转圈，用定长 pump 结束收起动画）
      await tester.tap(find.textContaining('Posse').last);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 350));

      // 此时 B 的 Cursor 目录尚未返回，立即启动必须发 worktree=w2 且不带 A 的 gpt-5.4-high-fast
      final startCursor = find.text('Start Chat with Cursor');
      await tester.ensureVisible(startCursor);
      await tester.pump(const Duration(milliseconds: 50));
      await tester.tap(startCursor);
      await tester.pump();
      final callB = rpcB.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .single;
      expect(callB.$2['worktree'], 'w2');
      expect(callB.$2.containsKey('model'), isFalse);

      pendingB.complete({
        'agent': 'cursor',
        'defaultModel': 'gpt-5.5',
        'groups': [
          {
            'id': 'gpt-5.5',
            'label': 'GPT-5.5',
            'efforts': ['high'],
            'defaultEffort': 'high',
            'variants': [
              {'id': 'gpt-5.5-high', 'effort': 'high', 'fast': false},
            ],
          },
        ],
      });
      await tester.pumpAndSettle();
    },
  );

  testWidgets(
    'Stage 4 regression: fixed worktree rebinds when new RPC worktree list arrives late',
    (tester) async {
      final w1 = _sampleWorktree();
      final rpcA = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude'],
          };
        }
        if (method == 'agent.models') {
          return {'agent': 'claude', 'models': []};
        }
        return const {};
      });
      final rpcB = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude'],
          };
        }
        if (method == 'agent.models') {
          return {'agent': 'claude', 'models': []};
        }
        return const {};
      });
      final m = _TestAppModel(fakeRpc: rpcA)
        ..agents = const ['claude']
        ..worktrees = [w1]
        ..hostStatus = const HostStatusInfo(capabilities: {'models'});
      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(ctx.currentContext!, m, worktree: w1).ignore();
      await tester.pumpAndSettle();

      FilledButton startBtn() =>
          tester.widget<FilledButton>(find.byType(FilledButton));
      expect(startBtn().onPressed, isNotNull);

      // 模拟切机/重连：新 RPC 到来时工作区列表先被清空，按钮应暂时禁用
      m.fakeRpc = rpcB;
      m.worktrees = const [];
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      m.notifyListeners();
      await tester.pumpAndSettle();
      expect(startBtn().onPressed, isNull);

      // 随后新 RPC 拉回同 ID 工作区 w1，固定工作区应自动重绑并恢复可启动
      m.worktrees = [w1];
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      m.notifyListeners();
      await tester.pumpAndSettle();
      expect(startBtn().onPressed, isNotNull);
    },
  );

  testWidgets(
    'Stage 4 Round 3 regression: changing effort or selecting Default preserves explicit fast=false when fast capability is unknown',
    (tester) async {
      final w1 = _sampleWorktree();
      final rpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude'],
          };
        }
        if (method == 'agent.models') {
          return {
            'agent': 'claude',
            'defaultModel': 'claude-custom-5',
            'defaultFast': true,
            'supportsFast': false,
            'models': [
              {
                'id': 'claude-custom-5',
                'label': 'Custom 5',
                'default': true,
                'efforts': ['low', 'high'],
                'supportsFast': false,
              },
            ],
          };
        }
        return const {};
      });
      final m = _TestAppModel(fakeRpc: rpc)
        ..agents = const ['claude']
        ..worktrees = [w1]
        ..hostStatus = const HostStatusInfo(capabilities: {'models'})
        ..setAgentLaunchPref(
          'claude',
          const AgentLaunchPref(effort: 'low', fast: false),
        );
      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(ctx.currentContext!, m, worktree: w1).ignore();
      await tester.pumpAndSettle();

      // 快速能力未知时快速芯片隐藏，点击 High 切换档位后仍应保留显式 fast=false
      expect(find.text('Fast'), findsNothing);
      await tester.tap(find.text('High'));
      await tester.pumpAndSettle();
      expect(m.agentLaunchPref('claude').effort, 'high');
      expect(m.agentLaunchPref('claude').fast, isFalse);

      // 打开模型选择器再点「Default」行，同样保留显式 fast=false
      final modelTile = find.text('Default (Custom 5)');
      await tester.ensureVisible(modelTile);
      await tester.pumpAndSettle();
      await tester.tap(modelTile);
      await tester.pumpAndSettle();
      final pickerDefault = find.descendant(
        of: find.byType(BottomSheet).last,
        matching: find.text('Default (Custom 5)'),
      );
      await tester.tap(pickerDefault);
      await tester.pumpAndSettle();
      expect(m.agentLaunchPref('claude').fast, isFalse);

      // 实际启动请求必须携带 effort=high 与 fast=false
      final startBtn = find.text('Start Chat with Claude');
      await tester.ensureVisible(startBtn);
      await tester.pumpAndSettle();
      await tester.tap(startBtn);
      await tester.pump();
      final call = rpc.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .single;
      expect(call.$2['effort'], 'high');
      expect(call.$2['fast'], isFalse);
    },
  );

  // 草稿面板保持打开时电脑改了草稿目录：启动前必须向服务端核对最新草稿工作区，不能落到旧目录
  testWidgets(
    'forChat new session verifies current chat directory on server after chatDir changes',
    (tester) async {
      final wOld = const WorktreeRow(
        id: 'pA::wA',
        repo: 'OldDrafts',
        name: 'OldDrafts',
        path: '/Users/x/OldDrafts',
        branch: '',
        live: 0,
        isMain: true,
        isChat: true,
        lastActivityAt: 1700000000,
      );
      final rpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude'],
          };
        }
        if (method == 'posse.chat.ensure') {
          return {
            'worktree': {
              'worktreeId': 'pB::wB',
              'repo': 'NewDrafts',
              'displayName': 'NewDrafts',
              'path': '/Users/x/NewDrafts',
              'isMainWorktree': true,
              'isChat': true,
            },
          };
        }
        if (method == 'worktree.ps') {
          return {
            'worktrees': [
              {
                'worktreeId': 'pA::wA',
                'repo': 'OldDrafts',
                'displayName': 'OldDrafts',
                'path': '/Users/x/OldDrafts',
                'isMainWorktree': true,
                'isChat': false,
              },
              {
                'worktreeId': 'pB::wB',
                'repo': 'NewDrafts',
                'displayName': 'NewDrafts',
                'path': '/Users/x/NewDrafts',
                'isMainWorktree': true,
                'isChat': true,
              },
            ],
          };
        }
        if (method == 'session.tabs.createTerminal') {
          return {'terminalId': 't-new'};
        }
        return const {};
      });
      final m = _TestAppModel(fakeRpc: rpc)
        ..agents = const ['claude']
        ..worktrees = [wOld]
        ..hostStatus = const HostStatusInfo(
          serverCapabilities: {'posse.chat.v1'},
        );
      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(ctx.currentContext!, m, forChat: true).ignore();
      await tester.pumpAndSettle();

      final startBtn = find.text('Start Chat with Claude');
      await tester.ensureVisible(startBtn);
      await tester.pumpAndSettle();
      await tester.tap(startBtn);
      await tester.pumpAndSettle();

      expect(
        rpc.calls.where((c) => c.$1 == 'posse.chat.ensure'),
        hasLength(1),
      );
      final create = rpc.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .single;
      expect(create.$2['worktree'], 'pB::wB');
      expect(create.$2['requireChat'], isTrue);
    },
  );

  // ensure 返回旧目录 A、紧接着刷新表明草稿已改到 B 时，必须中止本次启动，绝不能在 A 启动 Agent
  testWidgets(
    'forChat aborts launch when refresh reveals ensured workspace is no longer chat',
    (tester) async {
      final wOld = const WorktreeRow(
        id: 'pA::wA',
        repo: 'OldDrafts',
        name: 'OldDrafts',
        path: '/Users/x/OldDrafts',
        branch: '',
        live: 0,
        isMain: true,
        isChat: true,
        lastActivityAt: 1700000000,
      );
      final rpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude'],
          };
        }
        if (method == 'posse.chat.ensure') {
          return {
            'worktree': {
              'worktreeId': 'pA::wA',
              'repo': 'OldDrafts',
              'displayName': 'OldDrafts',
              'path': '/Users/x/OldDrafts',
              'isMainWorktree': true,
              'isChat': true,
            },
          };
        }
        if (method == 'worktree.ps') {
          return {
            'worktrees': [
              {
                'worktreeId': 'pA::wA',
                'repo': 'OldDrafts',
                'displayName': 'OldDrafts',
                'path': '/Users/x/OldDrafts',
                'isMainWorktree': true,
                'isChat': false,
              },
              {
                'worktreeId': 'pB::wB',
                'repo': 'NewDrafts',
                'displayName': 'NewDrafts',
                'path': '/Users/x/NewDrafts',
                'isMainWorktree': true,
                'isChat': true,
              },
            ],
          };
        }
        return const {};
      });
      final m = _TestAppModel(fakeRpc: rpc)
        ..agents = const ['claude']
        ..worktrees = [wOld]
        ..hostStatus = const HostStatusInfo(
          serverCapabilities: {'posse.chat.v1'},
        );
      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(ctx.currentContext!, m, forChat: true).ignore();
      await tester.pumpAndSettle();

      final startBtn = find.text('Start Chat with Claude');
      await tester.ensureVisible(startBtn);
      await tester.pumpAndSettle();
      await tester.tap(startBtn);
      await tester.pumpAndSettle();

      expect(
        rpc.calls.where((c) => c.$1 == 'session.tabs.createTerminal'),
        isEmpty,
      );
    },
  );

  // 重连后主机能力尚未返回（hostStatus == null）时，草稿模式禁用启动，防止跳过服务端核对落到旧目录
  testWidgets(
    'forChat disables start while hostStatus is pending after reconnect',
    (tester) async {
      final wOld = const WorktreeRow(
        id: 'pA::wA',
        repo: 'OldDrafts',
        name: 'OldDrafts',
        path: '/Users/x/OldDrafts',
        branch: '',
        live: 0,
        isMain: true,
        isChat: true,
        lastActivityAt: 1700000000,
      );
      final rpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude'],
          };
        }
        return const {};
      });
      final m = _TestAppModel(fakeRpc: rpc)
        ..agents = const ['claude']
        ..worktrees = [wOld];
      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(ctx.currentContext!, m, forChat: true).ignore();
      await tester.pumpAndSettle();

      final btn = tester.widget<FilledButton>(find.byType(FilledButton));
      expect(btn.onPressed, isNull);
    },
  );
}
