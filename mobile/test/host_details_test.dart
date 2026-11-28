import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/host/host_details_screen.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';
import 'package:posse_mobile/ui/reicon.dart';
import 'package:posse_mobile/workspace/models.dart';
import 'reicon_finder.dart';

class _HostFakeRpc implements PhoneRpc {
  _HostFakeRpc(this.handler);

  final Future<Map<String, Object?>> Function(
    String method,
    Map<String, Object?> params,
  )
  handler;

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) => handler(method, params);

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _HostFakeModel extends PosseAppModel {
  _HostFakeModel({PhoneRpc? rpc, String? computerId})
    : _fakeRpc = rpc,
      _fakeActiveId = computerId,
      super(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
      );

  PhoneRpc? _fakeRpc;
  String? _fakeActiveId;

  String? _fakeConnectedUrl;
  Duration? _fakeLatency;

  @override
  PhoneRpc? get rpc => _fakeRpc;

  @override
  String? get activeId => _fakeActiveId;

  @override
  String? get connectedUrl => _fakeConnectedUrl;

  @override
  Duration? get latency => _fakeLatency;

  void swapTransport(PhoneRpc? nextRpc) {
    _fakeRpc = nextRpc;
    notifyListeners();
  }

  void switchComputer(String? nextId, PhoneRpc? nextRpc) {
    _fakeActiveId = nextId;
    _fakeRpc = nextRpc;
    notifyListeners();
  }
}

Map<String, Object?> _hostInfoPayload({required bool enabled}) => {
  'version': '0.1.55',
  'commit': '6e22247',
  'build': '6e22247',
  'platform': 'linux',
  'arch': 'amd64',
  'edition': 'headless',
  'managed': true,
  'pid': 4242,
  'home': '/home/dev/.posse',
  'terminals': 1,
  'runningTerminals': 1,
  'daemonMemoryKB': 16384,
  'autostart': {
    'supported': true,
    'kind': 'systemd',
    'managed': true,
    'writable': true,
    'installed': enabled,
    'enabled': enabled,
    'active': enabled,
    'unit': 'posse-daemon.service',
  },
};

void main() {
  test('HostDetailsData and HostMemoryData parse JSON accurately', () {
    final info = HostDetailsData.fromJson({
      'version': '0.1.55',
      'commit': '6e22247abcdef',
      'build': '6e22247',
      'platform': 'linux',
      'arch': 'amd64',
      'edition': 'headless',
      'managed': true,
      'pid': 4242,
      'startedAt': 1700000000000,
      'home': '/home/dev/.posse',
      'terminals': 3,
      'runningTerminals': 2,
      'daemonMemoryKB': 45056,
      'autostart': {
        'supported': true,
        'kind': 'systemd',
        'managed': true,
        'writable': true,
        'installed': true,
        'enabled': true,
        'active': true,
        'unit': 'posse-daemon.service',
        'path': '/home/dev/.config/systemd/user/posse-daemon.service',
        'linger': 'no',
        'noteCode': 'systemd_linger_disabled',
      },
    });
    expect(info.platform, 'linux');
    expect(info.edition, 'headless');
    expect(info.managed, isTrue);
    expect(info.autostart?.kind, 'systemd');
    expect(info.autostart?.writable, isTrue);
    expect(info.autostart?.linger, 'no');

    final mem = HostMemoryData.fromJson({
      'totalKB': 131072,
      'truncated': true,
      'workspaces': [
        {
          'id': 'w1',
          'label': 'posse/main',
          'kb': 131072,
          'terminals': [
            {
              'id': 't1',
              'title': 'codex',
              'agent': 'codex',
              'kb': 131072,
              'procs': [
                {'name': 'node', 'kb': 102400, 'count': 3},
                {'name': 'bash', 'kb': 2048, 'count': 1},
              ],
            },
          ],
        },
      ],
    });
    expect(mem.totalKB, 131072);
    expect(mem.truncated, isTrue);
    final procs = mem.workspaces.single.terminals.single.procs;
    expect(procs.first.name, 'node');
    expect(procs.first.count, 3);
    expect(procs.last.name, 'bash');
    expect(procs.last.count, 1);
  });

  testWidgets('HostDetailsScreen renders disconnected fallback safely', (
    tester,
  ) async {
    final model = PosseAppModel(store: MemoryPairingStore());
    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('zh'),
        theme: posseTheme(Brightness.light),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: HostDetailsScreen(model: model),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('主机详情'), findsOneWidget);
    expect(find.textContaining('连接主机后可查看'), findsOneWidget);
  });

  testWidgets(
    'same-computer transport swap reconciles after late write finishes',
    (tester) async {
      var serverEnabled = true;
      final writeCompleter = Completer<Map<String, Object?>>();

      final wsRpc = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') {
          return _hostInfoPayload(enabled: serverEnabled);
        }
        if (method == 'posse.host.memory') {
          return {'totalKB': 0, 'workspaces': []};
        }
        if (method == 'posse.host.autostartSet') {
          return writeCompleter.future;
        }
        return {};
      });

      var quicInfoReads = 0;
      final quicRpc = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') {
          quicInfoReads++;
          return _hostInfoPayload(enabled: serverEnabled);
        }
        if (method == 'posse.host.memory') {
          return {'totalKB': 0, 'workspaces': []};
        }
        return {};
      });

      final model = _HostFakeModel(rpc: wsRpc, computerId: 'comp-a');
      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          theme: posseTheme(Brightness.light),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: HostDetailsScreen(model: model),
        ),
      );
      await tester.pumpAndSettle();

      // 初始为开启
      Switch sw() => tester.widget<Switch>(find.byType(Switch));
      expect(sw().value, isTrue);
      expect(sw().onChanged, isNotNull);

      // 在 WS 上触发关闭写入（保持在途）
      await tester.tap(find.byType(Switch));
      await tester.pump();
      expect(sw().onChanged, isNull);

      // 同机切换传输 WS -> QUIC；QUIC 首次读先返回仍为开启（写还没落盘）
      model.swapTransport(quicRpc);
      await tester.pump();
      await tester.pump();
      expect(quicInfoReads, 1);
      // 旧写未结束前开关必须保持锁定，防止重复提交
      expect(sw().onChanged, isNull);

      // 随后旧 WS 写操作落盘成功，把服务端改为关闭
      serverEnabled = false;
      writeCompleter.complete(
        (_hostInfoPayload(enabled: false)['autostart'] as Map<String, Object?>),
      );
      await tester.pumpAndSettle();

      // 应自动在 QUIC 新连接上重拉对账，显示真实状态 false 并解锁开关
      expect(quicInfoReads, 2);
      expect(sw().value, isFalse);
      expect(sw().onChanged, isNotNull);
    },
  );

  testWidgets(
    'failed autostart write with failed reconcile keeps switch locked until refresh',
    (tester) async {
      var failInfo = false;
      final rpc = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') {
          if (failInfo) throw Exception('network lost');
          return _hostInfoPayload(enabled: true);
        }
        if (method == 'posse.host.memory') {
          return {'totalKB': 0, 'workspaces': []};
        }
        if (method == 'posse.host.autostartSet') {
          failInfo = true;
          throw Exception('timeout');
        }
        return {};
      });

      final model = _HostFakeModel(rpc: rpc, computerId: 'comp-a');
      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          theme: posseTheme(Brightness.light),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: HostDetailsScreen(model: model),
        ),
      );
      await tester.pumpAndSettle();

      Switch sw() => tester.widget<Switch>(find.byType(Switch));
      expect(sw().onChanged, isNotNull);

      // 写失败且随后的对账读也失败 -> 开关应保持禁用，不拿未知终态误解锁
      await tester.tap(find.byType(Switch));
      await tester.pumpAndSettle();
      expect(sw().onChanged, isNull);

      // 网络恢复后下拉刷新 -> 成功对账后重新解锁开关
      failInfo = false;
      final refresh = tester
          .state<RefreshIndicatorState>(find.byType(RefreshIndicator))
          .show();
      await tester.pumpAndSettle();
      await refresh;
      await tester.pumpAndSettle();
      expect(sw().onChanged, isNotNull);
    },
  );

  testWidgets(
    'switching A -> B -> A isolates stale write reply from first visit to A',
    (tester) async {
      final oldWriteA = Completer<Map<String, Object?>>();
      final newWriteA = Completer<Map<String, Object?>>();
      var writeCallsA = 0;

      final rpcA1 = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') {
          return _hostInfoPayload(enabled: true);
        }
        if (method == 'posse.host.memory') {
          return {'totalKB': 0, 'workspaces': []};
        }
        if (method == 'posse.host.autostartSet') {
          writeCallsA++;
          return oldWriteA.future;
        }
        return {};
      });
      final rpcB = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') {
          return _hostInfoPayload(enabled: false);
        }
        if (method == 'posse.host.memory') {
          return {'totalKB': 0, 'workspaces': []};
        }
        return {};
      });
      final rpcA2 = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') {
          return _hostInfoPayload(enabled: true);
        }
        if (method == 'posse.host.memory') {
          return {'totalKB': 0, 'workspaces': []};
        }
        if (method == 'posse.host.autostartSet') {
          writeCallsA++;
          return newWriteA.future;
        }
        return {};
      });

      final model = _HostFakeModel(rpc: rpcA1, computerId: 'comp-a');
      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          theme: posseTheme(Brightness.light),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: HostDetailsScreen(model: model),
        ),
      );
      await tester.pumpAndSettle();

      Switch sw() => tester.widget<Switch>(find.byType(Switch));

      // 第 1 次在 A 发起写入（挂起）
      await tester.tap(find.byType(Switch));
      await tester.pump();
      expect(writeCallsA, 1);

      // 切到 B，再切回 A（新代次）
      model.switchComputer('comp-b', rpcB);
      await tester.pumpAndSettle();
      model.switchComputer('comp-a', rpcA2);
      await tester.pumpAndSettle();

      // 第 2 次在 A 发起新写入（挂起）
      await tester.tap(find.byType(Switch));
      await tester.pump();
      expect(writeCallsA, 2);
      expect(sw().onChanged, isNull);

      // 此时第 1 次旧 A 写入迟到返回 -> 绝不能消耗第 2 次写入的锁定状态
      oldWriteA.complete(
        (_hostInfoPayload(enabled: false)['autostart'] as Map<String, Object?>),
      );
      await tester.pump();
      await tester.pump();
      expect(sw().onChanged, isNull);

      // 第 2 次新 A 写入真正完成后才解锁
      newWriteA.complete(
        (_hostInfoPayload(enabled: false)['autostart'] as Map<String, Object?>),
      );
      await tester.pumpAndSettle();
      expect(sw().value, isFalse);
      expect(sw().onChanged, isNotNull);
    },
  );

  testWidgets('a late reconcile cannot overwrite a more recent write', (
    tester,
  ) async {
    var infoCall = 0;
    var writeCall = 0;
    final staleReconcile = Completer<Map<String, Object?>>();

    final rpc = _HostFakeRpc((method, params) async {
      if (method == 'posse.host.info') {
        infoCall++;
        // 第 1 次初始读返回开启；第 2 次自动对账挂起；第 3 次手动刷新返回开启。
        if (infoCall == 2) return staleReconcile.future;
        return _hostInfoPayload(enabled: true);
      }
      if (method == 'posse.host.memory') {
        return {'totalKB': 0, 'workspaces': []};
      }
      if (method == 'posse.host.autostartSet') {
        writeCall++;
        if (writeCall == 1) throw Exception('first write failed');
        return (_hostInfoPayload(enabled: false)['autostart']
            as Map<String, Object?>);
      }
      return {};
    });

    final model = _HostFakeModel(rpc: rpc, computerId: 'comp-a');
    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('zh'),
        theme: posseTheme(Brightness.light),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: HostDetailsScreen(model: model),
      ),
    );
    await tester.pumpAndSettle();

    Switch sw() => tester.widget<Switch>(find.byType(Switch));

    // 第 1 次写失败 -> 触发自动对账（挂起）
    await tester.tap(find.byType(Switch));
    await tester.pump();
    await tester.pump();
    expect(sw().onChanged, isNull);

    // 下拉刷新成功并解锁
    final refresh = tester
        .state<RefreshIndicatorState>(find.byType(RefreshIndicator))
        .show();
    await tester.pumpAndSettle();
    await refresh;
    await tester.pumpAndSettle();
    expect(sw().onChanged, isNotNull);

    // 第 2 次写成功关闭自启
    await tester.tap(find.byType(Switch));
    await tester.pumpAndSettle();
    expect(sw().value, isFalse);

    // 第 1 次失败写留下的旧对账此刻迟到返回开启 -> 绝不能覆盖第 2 次成功写入
    staleReconcile.complete(_hostInfoPayload(enabled: true));
    await tester.pumpAndSettle();
    expect(sw().value, isFalse);
  });

  testWidgets(
    'full macOS edition hides headless LaunchAgent status and plist path',
    (tester) async {
      final rpc = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') {
          return {
            'version': '0.1.55',
            'platform': 'darwin',
            'arch': 'arm64',
            'edition': 'full',
            'managed': false,
            'pid': 1234,
            'home': '/Users/dev/.posse',
            'terminals': 1,
            'runningTerminals': 1,
            'daemonMemoryKB': 91852,
            'autostart': {
              'supported': true,
              'kind': 'launchd',
              'managed': false,
              'writable': false,
              'installed': false,
              'enabled': false,
              'active': false,
              'path':
                  '/Users/dev/Library/LaunchAgents/com.dengbo.posse.server.plist',
            },
          };
        }
        if (method == 'posse.host.memory') {
          return {'totalKB': 102400, 'workspaces': []};
        }
        return {};
      });
      final model = _HostFakeModel(rpc: rpc, computerId: 'mac-1')
        .._fakeConnectedUrl = 'quic://192.168.1.2:6789'
        .._fakeLatency = const Duration(milliseconds: 12);

      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: HostDetailsScreen(model: model),
        ),
      );
      await tester.pumpAndSettle();

      // 顶栏无手动刷新按钮；概览展示连接线路、延迟与总内存
      expect(find.byReicon(Reicons.refresh), findsNothing);
      expect(find.text('直连'), findsOneWidget);
      expect(find.text('12ms'), findsOneWidget);
      expect(find.text('总内存'), findsOneWidget);

      // 「连接」「进程」键值右边缘与「数据目录」复制图标右边缘严格对齐
      final connRight = tester.getTopRight(find.text('12ms')).dx;
      final pidRight = tester.getTopRight(find.text('PID 1234')).dx;
      final copyRight = tester.getTopRight(find.byReicon(Reicons.copy)).dx;
      expect((connRight - copyRight).abs(), lessThan(1.0));
      expect((pidRight - copyRight).abs(), lessThan(1.0));

      // 完整版只提示在目标机 Posse.app 管理，不误导展示无头 LaunchAgent 与 plist 路径
      expect(find.textContaining('Posse.app'), findsWidgets);
      expect(find.text('macOS LaunchAgent'), findsNothing);
      expect(find.textContaining('com.dengbo.posse.server.plist'), findsNothing);
    },
  );

  testWidgets(
    'terminal rows resolve readable names, show counting/empty states, and expose actions',
    (tester) async {
      final expandCompleter = Completer<Map<String, Object?>>();
      var memCalls = 0;
      final rpc = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') {
          return _hostInfoPayload(enabled: true);
        }
        if (method == 'posse.host.memory') {
          memCalls++;
          if (memCalls == 1) {
            return {
              'totalKB': 307200,
              'workspaces': [
                {
                  'id': 'w1',
                  'label': 'posse/main',
                  'kb': 307200,
                  'terminals': [
                    {
                      'id': 't_agy_1',
                      'title': '',
                      'agent': 'antigravity',
                      'kb': 204800,
                      'procs': [],
                    },
                    {
                      'id': 't_shell_1',
                      'title': '',
                      'agent': '',
                      'kb': 102400,
                      'procs': [],
                    },
                  ],
                },
              ],
            };
          }
          return expandCompleter.future;
        }
        return {};
      });

      final model = _HostFakeModel(rpc: rpc, computerId: 'comp-a')
        ..tabs = {
          'w1': const [
            SessionTab(
              worktreeId: 'w1',
              title: '✳ API 使用额度限制咨询',
              terminalId: 't_agy_1',
              agent: 'antigravity',
            ),
          ],
        };

      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: HostDetailsScreen(model: model),
        ),
      );
      await tester.pumpAndSettle();

      // 托管自启使用统一的 PosseSwitch
      expect(find.byType(PosseSwitch), findsOneWidget);

      // 滚到终端列表：限定在工作区卡片内验证，不显示裸 ID，匹配到的会话显示清洗后的标题，普通无标题终端回退为「终端」
      final wsCard = find.byKey(const ValueKey('host-ws-w1'));
      await tester.scrollUntilVisible(
        find.text('API 使用额度限制咨询'),
        200,
        scrollable: find.byType(Scrollable).first,
      );
      expect(find.text('t_agy_1'), findsNothing);
      expect(find.text('t_shell_1'), findsNothing);
      expect(
        find.descendant(of: wsCard, matching: find.text('API 使用额度限制咨询')),
        findsOneWidget,
      );
      expect(
        find.descendant(of: wsCard, matching: find.text('终端')),
        findsOneWidget,
      );

      // 展开 t_agy_1 -> 行内显示「正在统计…」与操作按钮
      await tester.tap(find.text('API 使用额度限制咨询'));
      await tester.pump();
      expect(find.text('正在统计…'), findsOneWidget);
      expect(find.text('打开会话'), findsOneWidget);
      expect(find.text('关闭'), findsOneWidget);

      // 采集完成但子进程为空 -> 显示「无子进程明细」
      expandCompleter.complete({
        'totalKB': 307200,
        'workspaces': [
          {
            'id': 'w1',
            'label': 'posse/main',
            'kb': 307200,
            'terminals': [
              {
                'id': 't_agy_1',
                'title': '',
                'agent': 'antigravity',
                'kb': 204800,
                'procs': [],
              },
              {
                'id': 't_shell_1',
                'title': '',
                'agent': '',
                'kb': 102400,
                'procs': [],
              },
            ],
          },
        ],
      });
      await tester.pumpAndSettle();
      expect(find.text('无子进程明细'), findsOneWidget);

      // 即使 model.tabs 没有 t_shell_1，展开后仍提供「关闭」入口（仅隐藏「打开会话」）
      final shellRow = find.descendant(of: wsCard, matching: find.text('终端'));
      await tester.ensureVisible(shellRow);
      await tester.pumpAndSettle();
      await tester.tap(shellRow);
      await tester.pump();
      expect(find.text('关闭'), findsNWidgets(2));
    },
  );

  testWidgets(
    'closing terminal confirmation switched to another host never closes on new host',
    (tester) async {
      final closedOnA = <String>[];
      final closedOnB = <String>[];

      final rpcA = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') return _hostInfoPayload(enabled: true);
        if (method == 'posse.host.memory') {
          return {
            'totalKB': 10240,
            'workspaces': [
              {
                'id': 'w1',
                'label': 'posse/main',
                'kb': 10240,
                'terminals': [
                  {
                    'id': 't_shared',
                    'title': 'Alpha Term',
                    'agent': 'codex',
                    'kb': 10240,
                    'procs': [
                      {'name': 'node', 'kb': 10240, 'count': 1},
                    ],
                  },
                ],
              },
            ],
          };
        }
        if (method == 'terminal.close') {
          closedOnA.add(params['terminal'] as String);
          return {};
        }
        return {};
      });

      final rpcB = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') return _hostInfoPayload(enabled: true);
        if (method == 'posse.host.memory') {
          return {'totalKB': 0, 'workspaces': []};
        }
        if (method == 'terminal.close') {
          closedOnB.add(params['terminal'] as String);
          return {};
        }
        return {};
      });

      final model = _HostFakeModel(rpc: rpcA, computerId: 'comp-a');
      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: HostDetailsScreen(model: model),
        ),
      );
      await tester.pumpAndSettle();

      await tester.scrollUntilVisible(
        find.text('Alpha Term'),
        200,
        scrollable: find.byType(Scrollable).first,
      );
      await tester.tap(find.text('Alpha Term'));
      await tester.pumpAndSettle();

      // 点「关闭」弹出确认框
      final closeBtn = find.text('关闭');
      await tester.ensureVisible(closeBtn);
      await tester.pumpAndSettle();
      await tester.tap(closeBtn);
      await tester.pumpAndSettle();

      // 确认框仍开着时切到主机 B，随后点确认 -> A 和 B 均不应收到误关请求
      model.switchComputer('comp-b', rpcB);
      await tester.pump();
      await tester.tap(find.widgetWithText(FilledButton, '关闭'));
      await tester.pumpAndSettle();

      expect(closedOnA, isEmpty);
      expect(closedOnB, isEmpty);
    },
  );

  testWidgets(
    'poll started before a failed autostart write cannot unlock switch or discard reconcile',
    (tester) async {
      final stalePoll = Completer<Map<String, Object?>>();
      final reconcile = Completer<Map<String, Object?>>();
      var infoCall = 0;

      final rpc = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') {
          infoCall++;
          if (infoCall == 1) return _hostInfoPayload(enabled: true);
          if (infoCall == 2) return stalePoll.future; // 写前发出的后台轮询
          return reconcile.future; // 写失败后的权威对账
        }
        if (method == 'posse.host.memory') {
          return {'totalKB': 0, 'workspaces': []};
        }
        if (method == 'posse.host.autostartSet') {
          throw Exception('write failed');
        }
        return {};
      });

      final model = _HostFakeModel(rpc: rpc, computerId: 'comp-a');
      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: HostDetailsScreen(model: model),
        ),
      );
      await tester.pumpAndSettle();

      Switch sw() => tester.widget<Switch>(find.byType(Switch));
      expect(sw().value, isTrue);

      // 推进 10s 触发一轮静默轮询（挂起在 stalePoll）
      await tester.pump(const Duration(seconds: 10));
      expect(infoCall, 2);

      // 轮询在途期间发起写自启 -> 写失败并启动对账（挂起在 reconcile）
      await tester.tap(find.byType(Switch));
      await tester.pump();
      await tester.pump();
      expect(infoCall, 3);
      expect(sw().onChanged, isNull);

      // 写前旧轮询此刻返回 enabled=false -> 绝不能提前解锁开关，也不能作废 reconcile
      stalePoll.complete(_hostInfoPayload(enabled: false));
      await tester.pump();
      await tester.pump();
      expect(sw().onChanged, isNull);
      expect(sw().value, isTrue);

      // 权威对账返回 enabled=true -> 正确保持 true 并解锁开关
      reconcile.complete(_hostInfoPayload(enabled: true));
      await tester.pumpAndSettle();
      expect(sw().value, isTrue);
      expect(sw().onChanged, isNotNull);
    },
  );

  testWidgets(
    'slow poll survives next tick, expand queues behind in-flight memory, and background errors stay silent',
    (tester) async {
      final slowInfo = Completer<Map<String, Object?>>();
      final slowMem = Completer<Map<String, Object?>>();
      final expandedCalls = <List<String>>[];
      var infoCalls = 0;
      var memCalls = 0;

      final rpc = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') {
          infoCalls++;
          if (infoCalls == 1) return _hostInfoPayload(enabled: true);
          if (infoCalls == 2) return slowInfo.future;
          throw Exception('transient background error');
        }
        if (method == 'posse.host.memory') {
          memCalls++;
          final rawExp = (params['expanded'] as List?)?.cast<String>() ?? [];
          expandedCalls.add(rawExp);
          if (memCalls == 1) {
            return {
              'totalKB': 10240,
              'workspaces': [
                {
                  'id': 'w1',
                  'label': 'posse/main',
                  'kb': 10240,
                  'terminals': [
                    {
                      'id': 't1',
                      'title': 'Work Term',
                      'agent': 'claude',
                      'kb': 10240,
                      'procs': [],
                    },
                  ],
                },
              ],
            };
          }
          if (memCalls == 2) return slowMem.future;
          if (memCalls == 3) {
            return {
              'totalKB': 10240,
              'workspaces': [
                {
                  'id': 'w1',
                  'label': 'posse/main',
                  'kb': 10240,
                  'terminals': [
                    {
                      'id': 't1',
                      'title': 'Work Term',
                      'agent': 'claude',
                      'kb': 10240,
                      'procs': [
                        {'name': 'claude', 'kb': 10240, 'count': 1},
                      ],
                    },
                  ],
                },
              ],
            };
          }
          throw Exception('transient background memory error');
        }
        return {};
      });

      final model = _HostFakeModel(rpc: rpc, computerId: 'comp-a');
      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: HostDetailsScreen(model: model),
        ),
      );
      await tester.pumpAndSettle();

      // 第 1 次 10s 轮询发出 slowInfo + slowMem（共 2 席）
      await tester.pump(const Duration(seconds: 10));
      expect(infoCalls, 2);
      expect(memCalls, 2);

      // 慢请求跨过下一个 10s tick -> 不应另发第 3 次而丢弃慢回执
      await tester.pump(const Duration(seconds: 10));
      expect(infoCalls, 2);
      expect(memCalls, 2);

      // 此时展开 t1 -> 排队等待 slowMem 结束，不并发撞服务端限流
      await tester.scrollUntilVisible(
        find.text('Work Term'),
        200,
        scrollable: find.byType(Scrollable).first,
      );
      await tester.tap(find.text('Work Term'));
      await tester.pump();
      expect(memCalls, 2);
      expect(find.text('正在统计…'), findsOneWidget);

      // 慢回执返回 -> 更新开关，且队列自动补发带 expanded=['t1'] 的第 3 次 memory
      slowInfo.complete(_hostInfoPayload(enabled: false));
      slowMem.complete({
        'totalKB': 10240,
        'workspaces': [
          {
            'id': 'w1',
            'label': 'posse/main',
            'kb': 10240,
            'terminals': [
              {
                'id': 't1',
                'title': 'Work Term',
                'agent': 'claude',
                'kb': 10240,
                'procs': [],
              },
            ],
          },
        ],
      });
      await tester.pumpAndSettle();
      expect(memCalls, 3);
      expect(expandedCalls.last, ['t1']);
      expect(find.text('claude'), findsOneWidget);

      // 下一次后台静默刷新失败 -> 保留已有数据与布局，不弹出 NoticeBar
      await tester.pump(const Duration(seconds: 10));
      await tester.pumpAndSettle();
      expect(find.byType(NoticeBar), findsNothing);
      expect(find.text('claude'), findsOneWidget);
    },
  );

  testWidgets(
    'narrow screen with 3x text scale renders without RenderFlex overflow',
    (tester) async {
      final rpc = _HostFakeRpc((method, params) async {
        if (method == 'posse.host.info') {
          return _hostInfoPayload(enabled: true);
        }
        if (method == 'posse.host.memory') {
          return {
            'totalKB': 524288,
            'workspaces': [
              {
                'id': 'w1',
                'label': 'posse/main-very-long-workspace-name',
                'kb': 524288,
                'terminals': [
                  {
                    'id': 't1',
                    'title': 'Very Long English Terminal Session Title',
                    'agent': 'codex',
                    'kb': 524288,
                    'procs': [
                      {'name': 'node', 'kb': 524288, 'count': 4},
                    ],
                  },
                ],
              },
            ],
          };
        }
        return {};
      });

      final model = _HostFakeModel(rpc: rpc, computerId: 'comp-a')
        .._fakeConnectedUrl = 'quic://192.168.1.2:6789'
        .._fakeLatency = const Duration(milliseconds: 24)
        ..tabs = {
          'w1': const [
            SessionTab(
              worktreeId: 'w1',
              title: 'Very Long English Terminal Session Title',
              terminalId: 't1',
              agent: 'codex',
            ),
          ],
        };

      tester.view.physicalSize = const Size(320, 800);
      tester.view.devicePixelRatio = 1.0;
      addTearDown(tester.view.reset);

      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('en'),
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          builder: (context, child) => MediaQuery(
            data: MediaQuery.of(
              context,
            ).copyWith(textScaler: const TextScaler.linear(3.0)),
            child: child!,
          ),
          home: HostDetailsScreen(model: model),
        ),
      );
      await tester.pumpAndSettle();

      await tester.scrollUntilVisible(
        find.text('Very Long English Terminal Session Title'),
        200,
        scrollable: find.byType(Scrollable).first,
      );
      await tester.tap(find.text('Very Long English Terminal Session Title'));
      await tester.pumpAndSettle();
      expect(tester.takeException(), isNull);
    },
  );
}
