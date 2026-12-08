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
    'host details shows overview and resources without autostart section',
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
              'managed': true,
              'writable': true,
              'installed': true,
              'enabled': true,
              'active': true,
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

      // 主机详情页不再展示开机自启区块与开关
      expect(find.text('开机自启'), findsNothing);
      expect(find.byType(PosseSwitch), findsNothing);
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

      // 不再渲染开机自启开关
      expect(find.byType(PosseSwitch), findsNothing);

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
          return {
            ..._hostInfoPayload(enabled: true),
            'battery': {'percent': 100, 'plugged': true, 'charging': false},
          };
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
