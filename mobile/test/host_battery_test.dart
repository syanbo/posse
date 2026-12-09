import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/battery_label.dart';
import 'package:posse_mobile/chat/session_bar.dart';
import 'package:posse_mobile/host/host_details_screen.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/reicon.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/workspace/models.dart';

Widget _app(Widget child, {Locale locale = const Locale('zh')}) => MaterialApp(
  locale: locale,
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  theme: posseTheme(Brightness.dark),
  home: Scaffold(body: child),
);

class _FakeRpc implements PhoneRpc {
  _FakeRpc(this.handler);

  final Future<Map<String, Object?>> Function(
    String method,
    Map<String, Object?> params,
  )
  handler;

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration timeout = const Duration(seconds: 20),
  }) => handler(method, params);

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _ConnectedModel extends PosseAppModel {
  _ConnectedModel(this.fake, {this.fakeLatency})
    : super(store: MemoryPairingStore());

  final PhoneRpc fake;
  final Duration? fakeLatency;

  @override
  PhoneRpc? get rpc => fake;

  @override
  Duration? get latency => fakeLatency;
}

void main() {
  test('HostBatteryInfo.tryParse parses and clamps battery payload', () {
    expect(HostBatteryInfo.tryParse(null), isNull);
    expect(HostBatteryInfo.tryParse('bad'), isNull);
    expect(HostBatteryInfo.tryParse({'plugged': true}), isNull);

    final low = HostBatteryInfo.tryParse({'percent': 15, 'plugged': false});
    expect(low, const HostBatteryInfo(percent: 15, plugged: false));
    expect(low!.low, isTrue);

    final charging = HostBatteryInfo.tryParse({
      'percent': 120,
      'plugged': true,
      'charging': true,
    });
    expect(
      charging,
      const HostBatteryInfo(percent: 100, plugged: true, charging: true),
    );
    expect(charging!.low, isFalse);
  });

  test('batteryColor and batteryIcon reflect power state and thresholds', () {
    final c = posseTheme(Brightness.dark).extension<PosseColors>()!;

    const low = HostBatteryInfo(percent: 20, plugged: false);
    expect(batteryColor(c, low), c.danger);
    expect(batteryIcon(low), Reicons.batteryLow);

    const warn = HostBatteryInfo(percent: 35, plugged: false);
    expect(batteryColor(c, warn), c.honey);
    expect(batteryIcon(warn), Reicons.batteryMedium);

    const normal = HostBatteryInfo(percent: 82, plugged: false);
    expect(batteryColor(c, normal), c.muted);
    expect(batteryIcon(normal), Reicons.batteryFull);

    const plugged = HostBatteryInfo(percent: 18, plugged: true);
    expect(batteryColor(c, plugged), c.sage);
    expect(batteryIcon(plugged), Reicons.batteryCharging);
  });

  testWidgets('HostBatteryLabel renders percentage and hides when null', (
    tester,
  ) async {
    await tester.pumpWidget(_app(const HostBatteryLabel(battery: null)));
    expect(find.byType(ReiconView), findsNothing);

    await tester.pumpWidget(
      _app(
        const HostBatteryLabel(
          battery: HostBatteryInfo(percent: 64, plugged: false),
        ),
      ),
    );
    expect(find.text('64%'), findsOneWidget);
    expect(find.bySemanticsLabel('电脑电量 64%'), findsOneWidget);

    await tester.pumpWidget(
      _app(
        const HostBatteryLabel(
          battery: HostBatteryInfo(percent: 80, plugged: true, charging: true),
        ),
      ),
    );
    expect(find.text('80%'), findsOneWidget);
    expect(find.bySemanticsLabel('电脑电量 80%，充电中'), findsOneWidget);
  });

  testWidgets('SessionTitle shows host battery when connected and available', (
    tester,
  ) async {
    const tab = SessionTab(
      worktreeId: 'r::w',
      title: '测试会话',
      terminalId: 't1',
      agent: 'claude',
      state: 'working',
    );
    final model = PosseAppModel(store: MemoryPairingStore())
      ..hostBattery = const HostBatteryInfo(percent: 38, plugged: false);

    // 断线时显示重连状态，不展示过期的电量。
    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        theme: posseTheme(Brightness.dark),
        home: Scaffold(
          appBar: AppBar(title: SessionTitle(tab: tab, model: model)),
        ),
      ),
    );
    await tester.pump(const Duration(milliseconds: 300));
    expect(find.text('38%'), findsNothing);

    // 仅验证已结束会话也不展示电量。
    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        theme: posseTheme(Brightness.dark),
        home: Scaffold(
          appBar: AppBar(
            title: SessionTitle(tab: tab, model: model, ended: true),
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('38%'), findsNothing);

    // 连接态下从 worktree.ps 同步到宿主机电量，并展示在会话顶栏。
    final connected = _ConnectedModel(
      _FakeRpc((method, _) async {
        if (method == 'worktree.ps') {
          return {
            'worktrees': const <Object?>[],
            'totalCount': 0,
            'truncated': false,
            'hostBattery': {'percent': 38, 'plugged': false},
          };
        }
        return {};
      }),
    );
    await connected.refreshWorktrees();
    expect(
      connected.hostBattery,
      const HostBatteryInfo(percent: 38, plugged: false),
    );

    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        theme: posseTheme(Brightness.dark),
        home: Scaffold(
          appBar: AppBar(title: SessionTitle(tab: tab, model: connected)),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('38%'), findsOneWidget);
    expect(find.bySemanticsLabel(RegExp('电脑电量 38%')), findsOneWidget);

    // worktree.ps 不再包含 hostBattery（无电池或拔除）时应归零隐藏。
    final cleared = _ConnectedModel(
      _FakeRpc((method, _) async {
        if (method == 'worktree.ps') {
          return {
            'worktrees': const <Object?>[],
            'totalCount': 0,
            'truncated': false,
          };
        }
        return {};
      }),
    )..hostBattery = const HostBatteryInfo(percent: 50, plugged: false);
    await cleared.refreshWorktrees();
    expect(cleared.hostBattery, isNull);
  });

  testWidgets(
    'SessionTitle shows host battery alongside context and latency on 360dp phone AppBar',
    (tester) async {
      // 加载随包 Geist 字体以贴近真机数字/英文排版宽度（Flutter 测试默认 Ahem 把 ASCII 算成全角方块）。
      final fontBytes = File('assets/fonts/Geist-Regular.ttf').readAsBytesSync();
      final loader = FontLoader('Geist')
        ..addFont(Future.value(ByteData.sublistView(fontBytes)));
      await loader.load();

      tester.view.physicalSize = const Size(360 * 3, 800 * 3);
      tester.view.devicePixelRatio = 3;
      addTearDown(tester.view.reset);

      const doneTab = SessionTab(
        worktreeId: 'r::w',
        title: 'App全量测试',
        terminalId: 't1',
        agent: 'antigravity',
        sessionId: 's1',
        state: 'done',
      );
      final connected = _ConnectedModel(
        _FakeRpc((method, _) async {
          if (method == 'session.context') {
            return {'known': true, 'percent': 9, 'used': 9000};
          }
          return {};
        }),
        fakeLatency: const Duration(milliseconds: 72),
      )..hostBattery = const HostBatteryInfo(percent: 100, plugged: true);

      for (final scale in [1.0, 1.15]) {
        await tester.pumpWidget(
          MaterialApp(
            locale: const Locale('zh'),
            localizationsDelegates: AppLocalizations.localizationsDelegates,
            supportedLocales: AppLocalizations.supportedLocales,
            theme: posseTheme(Brightness.dark),
            home: MediaQuery(
              data: MediaQueryData(
                size: const Size(360, 800),
                textScaler: TextScaler.linear(scale),
              ),
              child: Scaffold(
                appBar: AppBar(
                  titleSpacing: 0,
                  leading: const BackButton(),
                  title: SessionTitle(tab: doneTab, model: connected),
                  actions: [
                    IconButton(
                      onPressed: () {},
                      icon: const Icon(Icons.folder),
                    ),
                    IconButton(
                      onPressed: () {},
                      icon: const Icon(Icons.more_horiz),
                    ),
                  ],
                ),
              ),
            ),
          ),
        );
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        // _RenderSingleLineFitRow.visitChildrenForSemantics 仅暴露真正可见绘制的子项。
        expect(find.bySemanticsLabel(RegExp('上下文已用 9%')), findsOneWidget);
        expect(find.bySemanticsLabel(RegExp('72 毫秒')), findsOneWidget);
        expect(
          find.bySemanticsLabel(RegExp('电脑电量 100%')),
          findsOneWidget,
          reason: '360dp phone at textScale=$scale should show host battery',
        );
      }

      // 带 StatusHex 图标的 working 状态 + 两位数上下文 42% 在 360dp 屏幕也应完整显示电脑电量。
      const workingTab = SessionTab(
        worktreeId: 'r::w',
        title: 'App全量测试',
        terminalId: 't1',
        agent: 'antigravity',
        sessionId: 's2',
        state: 'working',
      );
      final workingModel = _ConnectedModel(
        _FakeRpc((method, _) async {
          if (method == 'session.context') {
            return {'known': true, 'percent': 42, 'used': 42000};
          }
          return {};
        }),
        fakeLatency: const Duration(milliseconds: 72),
      )..hostBattery = const HostBatteryInfo(percent: 100, plugged: true);

      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          theme: posseTheme(Brightness.dark),
          home: MediaQuery(
            data: const MediaQueryData(size: Size(360, 800)),
            child: Scaffold(
              appBar: AppBar(
                titleSpacing: 0,
                leading: const BackButton(),
                title: SessionTitle(tab: workingTab, model: workingModel),
                actions: [
                  IconButton(onPressed: () {}, icon: const Icon(Icons.folder)),
                  IconButton(
                    onPressed: () {},
                    icon: const Icon(Icons.more_horiz),
                  ),
                ],
              ),
            ),
          ),
        ),
      );
      await tester.pump(const Duration(milliseconds: 300));
      expect(tester.takeException(), isNull);
      expect(find.bySemanticsLabel(RegExp('上下文已用 42%')), findsOneWidget);
      expect(find.bySemanticsLabel(RegExp('72 毫秒')), findsOneWidget);
      expect(find.bySemanticsLabel(RegExp('电脑电量 100%')), findsOneWidget);
    },
  );

  testWidgets(
    'SessionTitle hides battery cleanly without RenderFlex overflow on narrow screen with long tool name',
    (tester) async {
      tester.view.physicalSize = const Size(320 * 3, 640 * 3);
      tester.view.devicePixelRatio = 3;
      addTearDown(tester.view.reset);

      const longTab = SessionTab(
        worktreeId: 'r::w',
        title: '长标题测试',
        terminalId: 't1',
        agent: 'claude',
        state: 'working',
        toolName: 'VeryLongExternalToolNameThatFillsStateRow',
      );
      final connected = _ConnectedModel(_FakeRpc((_, _) async => {}))
        ..hostBattery = const HostBatteryInfo(percent: 18, plugged: false);

      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          theme: posseTheme(Brightness.dark),
          home: MediaQuery(
            data: const MediaQueryData(
              size: Size(320, 640),
              textScaler: TextScaler.linear(2.0),
            ),
            child: Scaffold(
              appBar: AppBar(
                title: SessionTitle(tab: longTab, model: connected),
              ),
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();
      expect(tester.takeException(), isNull);
    },
  );

  test('HostDetailsData parses optional battery field', () {
    final parsed = HostDetailsData.fromJson({
      'version': '0.1.58',
      'platform': 'darwin',
      'arch': 'arm64',
      'edition': 'full',
      'managed': false,
      'pid': 100,
      'home': '/tmp',
      'terminals': 1,
      'runningTerminals': 1,
      'daemonMemoryKB': 1024,
      'battery': {'percent': 55, 'plugged': false},
    });
    expect(
      parsed.battery,
      const HostBatteryInfo(percent: 55, plugged: false),
    );
  });
}
