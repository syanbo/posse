import 'dart:async';
import 'dart:convert';

import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/workspace/agent_models.dart';

class _StubRpc implements PhoneRpc {
  _StubRpc(this.handler);

  final Future<Map<String, Object?>> Function(
    String method,
    Map<String, Object?> params,
  )
  handler;
  var calls = 0;

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration timeout = const Duration(seconds: 20),
  }) {
    calls++;
    return handler(method, params);
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _ModelWithRpc extends PosseAppModel {
  _ModelWithRpc({this.activeRpc})
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  PhoneRpc? activeRpc;

  @override
  PhoneRpc? get rpc => activeRpc;
}

void main() {
  test('AgentModelList parses Grok catalog and resolves fast default model', () {
    final grok = AgentModelList.fromJson({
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
    });

    expect(normalizeAgentName('cursor'), 'grok');
    expect(normalizeAgentName('cursor-agent'), 'grok');
    expect(defaultEffortsFor('grok'), ['low', 'medium', 'high', 'xhigh']);

    final g47 = findDisplayModel(grok, 'grok-4.7');
    final mini = findDisplayModel(grok, 'gpt-5.4-mini');
    expect(g47, isNotNull);
    expect(optionSupportsFast(grok, g47, 'low'), isTrue);
    expect(optionSupportsFast(grok, mini, 'high'), isFalse);

    // Grok 仅设 fast 时自动补上目录默认模型以承载 [fast=true] 参数
    expect(resolveLaunchModel('grok', grok, '', 'high', true), (
      model: 'grok-4.7',
      effort: 'high',
      fast: true,
    ));
    // 目录没有默认模型时清掉无载体的 fast
    expect(
      resolveLaunchModel('grok', const AgentModelList(agent: 'grok'), '', 'high', true),
      (model: '', effort: 'high', fast: null),
    );
    expect(resolveLaunchModel('grok', grok, 'grok-4.7', 'low', false), (
      model: 'grok-4.7',
      effort: 'low',
      fast: false,
    ));
    expect(resolveLaunchModel('grok', grok, '', '', null), (
      model: '',
      effort: '',
      fast: null,
    ));

    final capsDef = effectiveLaunchCapabilities(
      'grok',
      grok,
      const AgentLaunchPref(),
    );
    expect(capsDef.efforts, ['low', 'medium', 'high', 'xhigh']);
    expect(capsDef.supportsFast, isTrue);
  });

  test('AppSettings persists and decodes agentLaunchPrefs including false', () {
    final original = AppSettings(
      agentLaunchPrefs: {
        'claude': const AgentLaunchPref(
          model: 'claude-opus-5-5',
          modelLabel: 'Opus 5.5',
          effort: 'high',
          fast: false,
        ),
        'codex': const AgentLaunchPref(
          model: 'gpt-5.4',
          modelLabel: 'GPT-5.4',
          effort: 'xhigh',
          fast: true,
        ),
      },
    );
    final decoded = AppSettings.decode(jsonEncode(original.toJson()));
    expect(
      decoded.agentLaunchPrefs['claude'],
      original.agentLaunchPrefs['claude'],
    );
    expect(decoded.agentLaunchPrefs['claude']?.fast, isFalse);
    expect(decoded.agentLaunchPrefs['codex']?.fast, isTrue);
  });

  test('PosseAppModel binds model cache, conservative unconfirmed default, and dispose safety', () async {
    final oldRpc = _StubRpc((method, params) async {
      throw RpcException('method_not_found', 'unknown method');
    });
    final model = _ModelWithRpc(activeRpc: oldRpc);
    // 未收到 status.get 能力确认前保守返回 false，绝不对未知旧电脑发新字段
    expect(model.supportsModels, isFalse);

    // 即使主机声称支持，遇到 missingMethod 也会静默降级且不再重复请求
    model.hostStatus = const HostStatusInfo(capabilities: {'models'});
    expect(model.supportsModels, isTrue);
    await model.ensureAgentModels('claude');
    expect(model.supportsModels, isFalse);
    await model.ensureAgentModels('codex');
    expect(oldRpc.calls, 1);

    // 换用新连接（重连或升级后）：旧降级标记和缓存立即失效
    final newRpc = _StubRpc((method, params) async {
      return {
        'agent': 'claude',
        'defaultModel': 'claude-opus-5-5',
        'supportsFast': true,
        'models': [
          {
            'id': 'claude-opus-5-5',
            'label': 'Opus 5.5',
            'aliases': ['opus'],
            'default': true,
            'efforts': ['low', 'high'],
            'supportsFast': true,
          },
        ],
      };
    });
    model.activeRpc = newRpc;
    model.hostStatus = const HostStatusInfo(capabilities: {'models'});
    expect(model.supportsModels, isTrue);
    await model.ensureAgentModels('claude');
    expect(model.modelCatalog('claude')?.defaultModel, 'claude-opus-5-5');
    expect(newRpc.calls, 1);

    // 切换到明确不含 models 能力的旧主机
    model.hostStatus = const HostStatusInfo(capabilities: {'desk'});
    expect(model.supportsModels, isFalse);

    // P2-4: 请求未完成时销毁 model，随后 RPC 回包不能抛 used after disposed
    final pending = Completer<Map<String, Object?>>();
    final slowRpc = _StubRpc((method, params) => pending.future);
    final disposable = _ModelWithRpc(activeRpc: slowRpc)
      ..hostStatus = const HostStatusInfo(capabilities: {'models'});
    final fut = disposable.ensureAgentModels('claude');
    disposable.dispose();
    pending.complete({'agent': 'claude', 'models': const <Object>[]});
    await fut;

    // Round 8 P1-1 & P2-1: B 机编辑覆盖 A 机 hostId；同一主机公钥不同地址视为同一电脑
    final store = MemorySettingsStore();
    final mA = _HostIdModel(
      hostIdOverride: 'pubA@192.168.1.10:6789',
      settingsStore: store,
    );
    mA.setAgentLaunchPref(
      'grok',
      const AgentLaunchPref(model: 'grok-4.7', fast: true),
    );
    expect(mA.agentLaunchPref('grok').hostId, 'pubA');

    // 同一台 Mac 换远程地址冷启动恢复：公钥相同，不视为不同主机
    final mA2 = _HostIdModel(
      hostIdOverride: 'pubA@100.64.0.2:6789',
      settingsStore: store,
    );
    mA2.settings = AppSettings.decode(store.data);
    expect(mA2.isLaunchPrefFromDifferentHost('grok'), isFalse);

    // 切换到不同公钥的 B 机编辑保存：hostId 必须更新为 pubB，随后在 B 机冷启动恢复视为同机
    final mB = _HostIdModel(
      hostIdOverride: 'pubB@192.168.1.20:6789',
      settingsStore: store,
    );
    mB.settings = AppSettings.decode(store.data);
    expect(mB.isLaunchPrefFromDifferentHost('grok'), isTrue);
    mB.setAgentLaunchPref(
      'grok',
      mB
          .agentLaunchPref('grok')
          .copyWith(model: 'grok-4.7', effort: 'medium', fast: null),
    );
    expect(mB.agentLaunchPref('grok').hostId, 'pubB');
    final mBCold = _HostIdModel(
      hostIdOverride: 'pubB@192.168.1.20:6789',
      settingsStore: store,
    );
    mBCold.settings = AppSettings.decode(store.data);
    expect(mBCold.isLaunchPrefFromDifferentHost('grok'), isFalse);
  });
}

class _HostIdModel extends PosseAppModel {
  _HostIdModel({required this.hostIdOverride, required super.settingsStore})
    : super(store: MemoryPairingStore());

  final String hostIdOverride;

  @override
  String? get activeId => hostIdOverride;
}
