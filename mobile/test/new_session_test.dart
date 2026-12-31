import 'dart:async';
import 'dart:typed_data';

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

Map<String, Object?> _grokCatalogJson() => {
  'agent': 'grok',
  'defaultModel': 'grok-4.7',
  'models': [
    {
      'id': 'grok-4.7',
      'label': 'Grok 4.7',
      'default': true,
      'efforts': ['low', 'medium', 'high', 'xhigh'],
      'defaultEffort': 'high',
      'supportsFast': true,
    },
    {
      'id': 'gpt-5.4-mini',
      'label': 'GPT-5.4 Mini',
      'efforts': ['low', 'high'],
      'supportsFast': false,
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
    model.agents = const ['codex', 'grok'];
    final ctx = GlobalKey();
    await tester.pumpWidget(_wrapApp(ctx, null));
    showNewSession(ctx.currentContext!, model).ignore();
    await tester.pumpAndSettle();

    expect(find.text('Codex'), findsOneWidget);
    expect(find.text('Grok'), findsOneWidget);
    expect(find.text('Terminal'), findsOneWidget);
    expect(find.text('Claude'), findsNothing);
    expect(find.text('Start Chat with Codex'), findsOneWidget);

    // 电脑上关掉了 Codex：默认换成剩下的第一个
    model.agents = const ['grok'];
    // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
    model.notifyListeners();
    await tester.pumpAndSettle();
    expect(find.text('Codex'), findsNothing);
    expect(find.text('Start Chat with Grok'), findsOneWidget);

    // 用户选了终端，列表再变也不换
    await tester.tap(find.text('Terminal'));
    await tester.pumpAndSettle();
    model.agents = const ['claude', 'grok'];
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
              'value': ['claude', 'grok'],
            };
          case 'agent.models':
            if (params['agent'] == 'grok') return _grokCatalogJson();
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
        ..agents = const ['claude', 'grok']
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

      // 切到 Grok，选择 Grok 4.7 + Fast，再切到不支持 fast 的 GPT-5.4 Mini
      await tester.tap(find.text('Grok'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Model'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Grok 4.7'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Fast'));
      await tester.pumpAndSettle();
      expect(model.agentLaunchPref('grok').model, 'grok-4.7');
      expect(model.agentLaunchPref('grok').fast, isTrue);

      await tester.tap(find.text('Model'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('GPT-5.4 Mini'));
      await tester.pumpAndSettle();
      expect(model.agentLaunchPref('grok').model, 'gpt-5.4-mini');
      expect(model.agentLaunchPref('grok').fast, isNull);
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

  testWidgets('narrow screen scrolls 4 agents + Terminal without overflow', (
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
    'Stage 3 review regressions: build-safe, unconfirmed host, hidden prefs, picker route/RPC, landscape keyboard & default Haiku',
    (tester) async {
      // 1. P1-1: 上层根组件监听同一 model 且冷缓存首次打开新建会话，不能报 setState during build
      final slowCatalog = Completer<Map<String, Object?>>();
      final rpc1 = _FakeRpc((method, params) async {
        switch (method) {
          case 'preflight.detectAgents':
            return {
              'value': ['claude', 'grok'],
            };
          case 'agent.models':
            if (params['agent'] == 'grok') return _grokCatalogJson();
            return slowCatalog.future;
          case 'session.tabs.createTerminal':
            return const {};
          default:
            return const {};
        }
      });
      final model1 = _TestAppModel(fakeRpc: rpc1)
        ..agents = const ['claude', 'grok']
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

      // 3. 切到 Grok，手输自定义模型原样保存
      await tester.tap(find.text('Grok'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Model'));
      await tester.pumpAndSettle();
      await tester.enterText(find.byType(TextField).last, 'grok-custom');
      await tester.pumpAndSettle();
      await tester.tap(find.text('Use custom model “grok-custom”'));
      await tester.pumpAndSettle();
      expect(model1.agentLaunchPref('grok').model, 'grok-custom');

      // 4. P1-4: 嵌套选择器在连续两次断线通知下只关闭自己，不误关下层新建会话面板
      await tester.tap(find.text('Model'));
      await tester.pumpAndSettle();
      expect(find.text('Choose Grok Model'), findsOneWidget);
      model1.fakeRpc = null;
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      model1.notifyListeners();
      await tester.pump();
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      model1.notifyListeners();
      await tester.pumpAndSettle();
      expect(find.text('Choose Grok Model'), findsNothing);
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
    'Stage 3 Round 2 regressions: fastUnknown omits hidden fast, Grok default fast fills defaultModel, pre-first-frame disconnect dismisses picker',
    (tester) async {
      // 1. fastUnknown 模型（无快速开关）启动不发隐藏 fast=true
      final fuRpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude', 'grok'],
          };
        }
        if (method == 'agent.models') {
          if (params['agent'] == 'grok') {
            return _grokCatalogJson();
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
        ..agents = const ['claude', 'grok']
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

      // 2. Grok 默认模型为 grok-4.7 时，未显式选模型仅点 Fast，启动自动补发 model=grok-4.7 与 fast=true
      await tester.tap(find.text('Grok'));
      await tester.pumpAndSettle();
      expect(find.text('Default (Grok 4.7)'), findsOneWidget);
      await tester.tap(find.text('Low'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Fast'));
      await tester.pumpAndSettle();
      final startGrok = find.text('Start Chat with Grok');
      await tester.ensureVisible(startGrok);
      await tester.pumpAndSettle();
      await tester.tap(startGrok);
      await tester.pump();
      final grokDefCall = fuRpc.calls
          .where((c) => c.$1 == 'session.tabs.createTerminal')
          .last;
      expect(grokDefCall.$2['model'], 'grok-4.7');
      expect(grokDefCall.$2['effort'], 'low');
      expect(grokDefCall.$2['fast'], isTrue);

      // 3. 选择器推入后、首帧前断线，面板应自动收起而非盖在新建会话上
      await tester.ensureVisible(find.text('Model'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Model'));
      // 不 pump 首帧即断开 RPC 并通知
      m.fakeRpc = null;
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      m.notifyListeners();
      await tester.pumpAndSettle();
      expect(find.text('Choose Grok Model'), findsNothing);
      expect(find.text('New Session'), findsOneWidget);
    },
  );

  testWidgets(
    'Stage 3 Round 3 regressions: cold-start explicit fast=false preserved and busy/stale RPC/workspace switch guards hold',
    (tester) async {
      // 1. 显式 fast=false 在目录尚未返回（冷启动）时也必须发送，以覆盖主机默认快速开启
      final slowClaude = Completer<Map<String, Object?>>();
      final rpc = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude', 'grok'],
          };
        }
        if (method == 'agent.models') {
          if (params['agent'] == 'claude') return slowClaude.future;
          return _grokCatalogJson();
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
      final m = _TestAppModel(fakeRpc: rpc)
        ..agents = const ['claude', 'grok']
        ..worktrees = [w1]
        ..hostStatus = const HostStatusInfo(capabilities: {'models'})
        ..setAgentLaunchPref(
          'claude',
          const AgentLaunchPref(model: 'claude-opus-5-5', fast: false),
        );
      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(ctx.currentContext!, m).ignore();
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
      slowClaude.complete(_claudeCatalogJson());
      await tester.pumpAndSettle();

      // 2. 启动进行中（Starting…）点击 Model 行不能弹出嵌套选择器，同帧连点两次只发一次
      final pendingA = Completer<Map<String, Object?>>();
      final rpcA = _FakeRpc((method, params) async {
        if (method == 'session.tabs.createTerminal') return pendingA.future;
        return const {};
      });
      m.fakeRpc = rpcA;
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      m.notifyListeners();
      await tester.pumpAndSettle();
      await tester.ensureVisible(startClaude);
      await tester.pumpAndSettle();
      await tester.tap(startClaude);
      await tester.tap(startClaude);
      await tester.pump();
      expect(
        rpcA.calls.where((c) => c.$1 == 'session.tabs.createTerminal').length,
        1,
      );
      expect(find.text('Starting…'), findsOneWidget);
      await tester.ensureVisible(find.text('Model'));
      await tester.tap(find.text('Model'), warnIfMissed: false);
      await tester.pumpAndSettle();
      expect(find.text('Choose Claude Model'), findsNothing);

      // 3. 在 RPC A 发起启动后切到 RPC B + 工作区 w2：A 迟到回包不查 B 的 tabs，且旧选择器不覆盖 B 的 w2
      final rpcB = _FakeRpc((method, params) async {
        if (method == 'preflight.detectAgents') {
          return {
            'value': ['claude'],
          };
        }
        if (method == 'agent.models') return _claudeCatalogJson();
        return const {};
      });
      m.fakeRpc = rpcB;
      m.worktrees = const [w2];
      // ignore: invalid_use_of_protected_member, invalid_use_of_visible_for_testing_member
      m.notifyListeners();
      pendingA.complete({
        'tab': {'terminal': 't-from-a'},
      });
      await tester.pumpAndSettle();
      expect(rpcB.calls.where((c) => c.$1 == 'session.tabs.list'), isEmpty);

      await tester.ensureVisible(startClaude);
      await tester.pumpAndSettle();
      await tester.tap(startClaude);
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

  testWidgets(
    'starting pre-seeded opencode in terminal mode syncs model.tabs immediately and does not show session ended',
    (tester) async {
      final w1 = _sampleWorktree();
      final subscribed = <Map<String, Object?>>[];
      final rpc = _SubscribingFakeRpc(
        onCall: (method, params) async {
          switch (method) {
            case 'preflight.detectAgents':
              return {
                'value': ['opencode'],
              };
            case 'agent.models':
              return {'agent': 'opencode', 'models': <Object?>[]};
            case 'session.tabs.createTerminal':
              return {
                'tab': {'terminal': 't-opencode', 'title': 'opencode'},
              };
            case 'session.tabs.list':
              return {
                'tabs': [
                  {
                    'type': 'terminal',
                    'terminal': 't-opencode',
                    'title': 'opencode',
                    'launchAgent': 'opencode',
                    'sessionId': 'ses_preseeded123',
                    'posseStatus': 'starting',
                    'agentStatus': {'state': 'working'},
                  },
                ],
              };
            case 'worktree.ps':
              return {
                'worktrees': [
                  {
                    'worktreeId': w1.id,
                    'repo': w1.repo,
                    'displayName': w1.name,
                    'path': w1.path,
                    'branch': w1.branch,
                    'liveTerminalCount': 1,
                    'posseTerminalCount': 1,
                    'isMainWorktree': true,
                  },
                ],
              };
            default:
              return const {};
          }
        },
        onSubscribe: (method, params) {
          if (method == 'terminal.subscribe') {
            subscribed.add(Map<String, Object?>.from(params));
          }
        },
      );
      final m = _TestAppModel(fakeRpc: rpc)
        ..agents = const ['opencode']
        ..worktrees = [w1]
        ..settings.openMode = 'terminal'
        ..hostStatus = const HostStatusInfo(capabilities: {'models'});

      final ctx = GlobalKey();
      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(key: ctx, body: const SizedBox.shrink()),
        ),
      );
      showNewSession(ctx.currentContext!, m, worktree: w1).ignore();
      await tester.pumpAndSettle();

      final startBtn = find.byType(FilledButton);
      await tester.ensureVisible(startBtn);
      await tester.pumpAndSettle();
      await tester.tap(startBtn);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 200));

      // 提前命中 tab.eligible 返回时也必须已合入 model.tabs 并触发 refreshWorktrees
      expect(
        m.tabs[w1.id]?.any((t) => t.terminalId == 't-opencode'),
        isTrue,
      );
      expect(rpc.calls.where((c) => c.$1 == 'worktree.ps'), isNotEmpty);
      // 推入的 TerminalScreen 绝不能显示「会话已经结束」，且必须立刻订阅终端流
      expect(find.text('会话已经结束'), findsNothing);
      expect(subscribed, isNotEmpty);
      expect(subscribed.last['terminal'], 't-opencode');

      await tester.pumpWidget(const SizedBox());
    },
  );

  testWidgets(
    'starting plain shell upserts model.tabs immediately and rejects stale inflight refreshWorktrees',
    (tester) async {
      final w1 = _sampleWorktree();
      final stalePs = Completer<Map<String, Object?>>();
      var psCount = 0;
      final rpc = _SubscribingFakeRpc(
        onCall: (method, params) async {
          switch (method) {
            case 'preflight.detectAgents':
              return {
                'value': ['opencode'],
              };
            case 'session.tabs.createTerminal':
              return {
                'tab': {'terminal': 't-shell', 'title': 'shell'},
              };
            case 'worktree.ps':
              psCount++;
              if (psCount == 1) return stalePs.future;
              return {
                'worktrees': [
                  {
                    'worktreeId': w1.id,
                    'repo': w1.repo,
                    'displayName': w1.name,
                    'path': w1.path,
                    'branch': w1.branch,
                    'liveTerminalCount': 1,
                    'posseTerminalCount': 1,
                    'isMainWorktree': true,
                  },
                ],
              };
            case 'session.tabs.list':
              return {
                'tabs': [
                  {'type': 'terminal', 'terminal': 't-shell', 'title': 'zsh'},
                ],
              };
            default:
              return const {};
          }
        },
      );
      final m = _TestAppModel(fakeRpc: rpc)
        ..agents = const ['opencode']
        ..worktrees = [w1];

      // 模拟启动前已有一轮旧轮询在途
      final staleRefresh = m.refreshWorktrees();

      final ctx = GlobalKey();
      await tester.pumpWidget(_wrapApp(ctx, null));
      showNewSession(ctx.currentContext!, m, worktree: w1).ignore();
      await tester.pumpAndSettle();

      await tester.tap(find.text('Terminal'));
      await tester.pumpAndSettle();
      final startBtn = find.text('Open Terminal');
      await tester.ensureVisible(startBtn);
      await tester.pumpAndSettle();
      await tester.tap(startBtn);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 200));

      expect(m.tabs[w1.id]?.any((t) => t.terminalId == 't-shell'), isTrue);

      // 旧轮询迟到返回空列表，不得盖掉刚创建的新终端
      stalePs.complete({
        'worktrees': [
          {
            'worktreeId': w1.id,
            'repo': w1.repo,
            'displayName': w1.name,
            'path': w1.path,
            'branch': w1.branch,
            'liveTerminalCount': 0,
            'posseTerminalCount': 0,
            'isMainWorktree': true,
          },
        ],
      });
      await staleRefresh;
      await tester.pump();
      expect(m.tabs[w1.id]?.any((t) => t.terminalId == 't-shell'), isTrue);

      await tester.pumpWidget(const SizedBox());
    },
  );
}

class _SubscribingFakeRpc extends _FakeRpc {
  _SubscribingFakeRpc({
    required Future<Map<String, Object?>> Function(
      String method,
      Map<String, Object?> params,
    )
    onCall,
    this.onSubscribe,
  }) : super(onCall);

  final void Function(String method, Map<String, Object?> params)? onSubscribe;
  final _binary = StreamController<Uint8List>.broadcast();
  var _sid = 1;

  @override
  Stream<Uint8List> get binary => _binary.stream;

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async {
    onSubscribe?.call(method, params);
    final sid = _sid++;
    final ctl = StreamController<Map<String, Object?>>();
    scheduleMicrotask(() {
      if (!ctl.isClosed) {
        ctl.add({'type': 'subscribed', 'streamId': sid, 'epoch': 1, 'seq': 0});
      }
    });
    return RpcStream('rpc-$sid', ctl.stream, () async {
      await ctl.close();
    });
  }
}
