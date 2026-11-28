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
  test(
    'AgentModelList parses Claude/Cursor catalogs and resolves variants',
    () {
      final cursor = AgentModelList.fromJson({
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
          {
            'id': 'opus-4.6-thinking',
            'label': 'Claude 4.6 Opus (Thinking)',
            'efforts': ['medium', 'high'],
            'defaultEffort': 'medium',
            'supportsFast': true,
            'variants': [
              {'id': 'opus-4.6-thinking', 'effort': 'medium', 'fast': false},
              {'id': 'opus-4.6-high-thinking', 'effort': 'high', 'fast': false},
              {
                'id': 'opus-4.6-high-thinking-fast',
                'effort': 'high',
                'fast': true,
              },
            ],
          },
        ],
      });

      final gpt = findDisplayModel(cursor, 'gpt-5.4');
      expect(gpt, isNotNull);
      // 非对称 -fast：low 不支持快速，high 支持快速
      expect(optionSupportsFast(cursor, gpt, 'low'), isFalse);
      expect(optionSupportsFast(cursor, gpt, 'high'), isTrue);
      expect(optionSupportsFast(cursor, gpt, ''), isTrue);

      // 组 ID + effort + fast 反查真实变体 ID
      expect(resolveLaunchModel('cursor', cursor, 'gpt-5.4', 'high', true), (
        model: 'gpt-5.4-high-fast',
        effort: '',
        fast: null,
      ));
      expect(resolveLaunchModel('cursor', cursor, 'gpt-5.4', 'low', true), (
        model: 'gpt-5.4-low',
        effort: '',
        fast: null,
      ));
      // 倒置 -<effort>-thinking 变体精确反查
      expect(
        resolveLaunchModel('cursor', cursor, 'opus-4.6-thinking', 'high', true),
        (model: 'opus-4.6-high-thinking-fast', effort: '', fast: null),
      );
      // 未覆写档位/快速时直接保留真实平铺变体 ID
      expect(
        resolveLaunchModel(
          'cursor',
          cursor,
          'opus-4.6-high-thinking',
          '',
          null,
        ),
        (model: 'opus-4.6-high-thinking', effort: '', fast: null),
      );
      // 冷启动未拉取目录时保留已持久化的真实变体 ID
      expect(
        resolveLaunchModel(
          'cursor',
          const AgentModelList(agent: 'cursor'),
          'gpt-5.4-high-fast',
          'high',
          true,
        ),
        (model: 'gpt-5.4-high-fast', effort: '', fast: null),
      );
      // 主机默认 Cursor 组支持档位时，空 pref.model + 显式档位也能反查真实变体 ID
      final cursorWithDef = AgentModelList(
        agent: 'cursor',
        defaultModel: 'gpt-5.4',
        groups: cursor.groups,
      );
      expect(resolveLaunchModel('cursor', cursorWithDef, '', 'low', null), (
        model: 'gpt-5.4-low',
        effort: '',
        fast: null,
      ));
      expect(resolveLaunchModel('cursor', cursorWithDef, '', '', null), (
        model: '',
        effort: '',
        fast: null,
      ));
      // 组默认变体（gpt-5.4-high）配合空 pref.effort 保持 effectiveEffort 为空（界面高亮 Default）
      final capsDef = effectiveLaunchCapabilities(
        'cursor',
        cursorWithDef,
        const AgentLaunchPref(model: 'gpt-5.4-high', modelLabel: 'GPT-5.4'),
      );
      expect(capsDef.effectiveEffort, isEmpty);
      expect(capsDef.supportsFast, isTrue);
      // 非默认平铺变体（gpt-5.4-low）配合空 pref.effort 反推出 low 且关闭快速支持
      final capsLow = effectiveLaunchCapabilities(
        'cursor',
        cursorWithDef,
        const AgentLaunchPref(model: 'gpt-5.4-low', modelLabel: 'GPT-5.4'),
      );
      expect(capsLow.effectiveEffort, 'low');
      expect(capsLow.supportsFast, isFalse);
    },
  );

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
      'cursor',
      const AgentLaunchPref(
        model: 'gpt-5.4-high-fast',
        modelGroup: 'gpt-5.4',
        fast: true,
      ),
    );
    expect(mA.agentLaunchPref('cursor').hostId, 'pubA');

    // 同一台 Mac 换远程地址冷启动恢复：公钥相同，不视为不同主机
    final mA2 = _HostIdModel(
      hostIdOverride: 'pubA@100.64.0.2:6789',
      settingsStore: store,
    );
    mA2.settings = AppSettings.decode(store.data);
    expect(mA2.isLaunchPrefFromDifferentHost('cursor'), isFalse);

    // 切换到不同公钥的 B 机编辑保存：hostId 必须更新为 pubB，随后在 B 机冷启动恢复视为同机
    final mB = _HostIdModel(
      hostIdOverride: 'pubB@192.168.1.20:6789',
      settingsStore: store,
    );
    mB.settings = AppSettings.decode(store.data);
    expect(mB.isLaunchPrefFromDifferentHost('cursor'), isTrue);
    mB.setAgentLaunchPref(
      'cursor',
      mB
          .agentLaunchPref('cursor')
          .copyWith(model: 'gpt-5.4-medium', effort: 'medium', fast: null),
    );
    expect(mB.agentLaunchPref('cursor').hostId, 'pubB');
    final mBCold = _HostIdModel(
      hostIdOverride: 'pubB@192.168.1.20:6789',
      settingsStore: store,
    );
    mBCold.settings = AppSettings.decode(store.data);
    expect(mBCold.isLaunchPrefFromDifferentHost('cursor'), isFalse);
  });
}

class _HostIdModel extends PosseAppModel {
  _HostIdModel({required this.hostIdOverride, required super.settingsStore})
    : super(store: MemoryPairingStore());

  final String hostIdOverride;

  @override
  String? get activeId => hostIdOverride;
}
