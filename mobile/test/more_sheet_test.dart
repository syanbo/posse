import 'package:flutter/material.dart';
import 'package:flutter/semantics.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/history/models.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';
import 'package:posse_mobile/workspace/models.dart';
import 'package:posse_mobile/workspace/session_actions.dart';

class _StubRpc implements PhoneRpc {
  final calls = <(String, Map<String, Object?>)>[];

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration timeout = const Duration(seconds: 20),
  }) async {
    calls.add((method, Map<String, Object?>.from(params)));
    if (method == 'worktree.ps') return {'worktrees': const <Object?>[]};
    return const {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _StubModel extends PosseAppModel {
  _StubModel(this._rpc)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore()) {
    hostStatus = const HostStatusInfo(
      capabilities: {'pin', 'rename', 'restart'},
    );
  }

  final PhoneRpc _rpc;

  @override
  PhoneRpc? get rpc => _rpc;
}

void main() {
  testWidgets('更多从底部滑上来：切换、电脑布局开关、关闭会话', (tester) async {
    const tab = SessionTab(
      worktreeId: 'p::w',
      title: 'demo',
      terminalId: 't1',
      agent: 'claude',
    );
    String? action;
    final flips = <bool>[];
    await tester.pumpWidget(
      MaterialApp(
        home: Builder(
          builder: (context) => TextButton(
            onPressed: () async {
              action = await showSessionMore(
                context,
                tab: tab,
                switchLabel: '切换到对话',
                desk: false,
                onDesk: flips.add,
              );
            },
            child: const Text('更多'),
          ),
        ),
      ),
    );
    await tester.tap(find.text('更多'));
    await tester.pump();
    // 有过渡：刚点下去时面板还没到位
    final start = tester.getTopLeft(find.text('关闭会话')).dy;
    await tester.pumpAndSettle();
    expect(tester.getTopLeft(find.text('关闭会话')).dy, lessThan(start));

    await tester.tap(find.text('电脑布局'));
    await tester.pumpAndSettle();
    expect(flips, [true]);
    expect(find.text('切换到对话'), findsOneWidget, reason: '拨开关面板不收');

    final sw = tester.widget<Switch>(find.byType(Switch));
    expect(sw.activeTrackColor, PosseColors.light.accent);
    final scales = tester
        .widgetList<Transform>(
          find.ancestor(
            of: find.byType(Switch),
            matching: find.byType(Transform),
          ),
        )
        .map((t) => t.transform.entry(0, 0));
    expect(scales, contains(closeTo(0.8, 0.001)));

    await tester.tap(find.text('切换到对话'));
    await tester.pumpAndSettle();
    expect(action, 'switch');
  });

  testWidgets('拨电脑布局引起外层重建，开关仍跟着拨、能拨回去', (tester) async {
    const tab = SessionTab(
      worktreeId: 'p::w',
      title: 'demo',
      terminalId: 't1',
      agent: 'claude',
    );
    // 和真机一样：改设置会让整个 App 换主题重建
    final dark = ValueNotifier(false);
    final flips = <bool>[];
    await tester.pumpWidget(
      ValueListenableBuilder<bool>(
        valueListenable: dark,
        builder: (context, isDark, _) => MaterialApp(
          theme: isDark ? ThemeData.dark() : ThemeData.light(),
          home: Builder(
            builder: (context) => TextButton(
              onPressed: () => showSessionMore(
                context,
                tab: tab,
                desk: false,
                onDesk: (value) {
                  flips.add(value);
                  dark.value = !dark.value;
                },
              ),
              child: const Text('更多'),
            ),
          ),
        ),
      ),
    );
    await tester.tap(find.text('更多'));
    await tester.pumpAndSettle();

    bool switchOn() => tester.widget<Switch>(find.byType(Switch)).value;
    await tester.tap(find.text('电脑布局'));
    await tester.pumpAndSettle();
    expect(switchOn(), isTrue);
    await tester.tap(find.text('电脑布局'));
    await tester.pumpAndSettle();
    expect(switchOn(), isFalse);
    expect(flips, [true, false]);
  });

  test('parseTabs reads customName, taskId, and lostSessionId without making lost eligible', () {
    final tabs = parseTabs('p1::w1', [
      {
        'type': 'terminal',
        'terminal': 't-lost',
        'title': 'My Custom Name',
        'customName': 'My Custom Name',
        'launchAgent': 'codex',
        'posseStatus': 'lost',
        'lostSessionId': 'sid-lost-1',
        'taskId': 'k_99',
      },
    ]);
    expect(tabs, hasLength(1));
    expect(tabs.single.customName, 'My Custom Name');
    expect(tabs.single.sessionId, 'sid-lost-1');
    expect(tabs.single.taskId, 'k_99');
    expect(tabs.single.eligible, isFalse, reason: 'lost session must open TerminalScreen to Restore');

    expect(const HostStatusInfo().renameSupported, isFalse);
    expect(const HostStatusInfo().restartSupported, isFalse);
    expect(
      const HostStatusInfo(capabilities: {'rename', 'restart'}).renameSupported,
      isTrue,
    );
    expect(
      const HostStatusInfo(capabilities: {'rename', 'restart'}).restartSupported,
      isTrue,
    );
  });

  test('formatSessionRef, historyResumeCommand, and historyHandoffText match desktop format', () async {
    final zh = await AppLocalizations.delegate.load(const Locale('zh'));
    final en = await AppLocalizations.delegate.load(const Locale('en'));

    const fullTab = SessionTab(
      worktreeId: 'p1::w1',
      title: '排查内存',
      terminalId: 'term-1',
      agent: 'claude',
      sessionId: 'sess-abc',
      taskId: 'k_42',
    );
    expect(
      formatSessionRef(zh, fullTab),
      'Claude「排查内存」：终端 term-1（posse terminal read term-1），任务 k_42（posse task show k_42），会话 sess-abc（posse history show sess-abc）',
    );
    expect(
      formatSessionRef(en, fullTab),
      'Claude “排查内存”: terminal term-1 (posse terminal read term-1), task k_42 (posse task show k_42), session sess-abc (posse history show sess-abc)',
    );

    const customSymbolTab = SessionTab(
      worktreeId: 'p1::w1',
      title: '*手写标题',
      customName: '*手写标题',
      terminalId: 'term-2',
      agent: 'claude',
    );
    expect(
      formatSessionRef(zh, customSymbolTab),
      'Claude「*手写标题」：终端 term-2（posse terminal read term-2）',
    );

    const shellTab = SessionTab(
      worktreeId: 'p1::w1',
      title: '',
      terminalId: 'term-shell',
    );
    expect(
      formatSessionRef(zh, shellTab),
      '终端：终端 term-shell（posse terminal read term-shell）',
    );

    const history = HistorySession(
      agent: 'codex',
      id: 'sid-1',
      title: 'Fix',
      cwd: "/tmp/a'b",
      branch: '',
      updatedAt: null,
      messages: 3,
      path: '',
    );
    expect(
      historyResumeCommand(history),
      r"cd '/tmp/a'\''b' && codex resume 'sid-1'",
    );
    expect(
      historyHandoffText(history),
      "session: sid-1\ndirectory: /tmp/a'b\nposse history show sid-1\n",
    );

    const cursorIde = HistorySession(
      agent: 'grok',
      id: 'comp-1',
      title: 'IDE chat',
      cwd: '/tmp/repo',
      branch: '',
      updatedAt: null,
      messages: 2,
      path: '/Users/x/Library/Application Support/Cursor/User/globalStorage/composer/comp-1',
    );
    expect(isCursorIdeChatPath(cursorIde.path), isTrue);
    expect(historyResumeCommand(cursorIde), isNull);
  });

  testWidgets('showSessionMore exposes desktop right-click items and handleSessionMoreAction runs copy/rename/restart', (
    tester,
  ) async {
    String? copied;
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(SystemChannels.platform, (call) async {
          if (call.method == 'Clipboard.setData') {
            copied = (call.arguments as Map)['text'] as String?;
          }
          return null;
        });
    addTearDown(
      () => TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
          .setMockMethodCallHandler(SystemChannels.platform, null),
    );

    final rpc = _StubRpc();
    final model = _StubModel(rpc);
    const tab = SessionTab(
      worktreeId: 'p1::w1',
      title: '自定义名',
      customName: '自定义名',
      terminalId: 'term-9',
      agent: 'codex',
      sessionId: 'ses-xyz',
      taskId: 'k_7',
    );

    Future<void> trigger(BuildContext context) async {
      final action = await showSessionMore(
        context,
        tab: tab,
        supportsPin: true,
        supportsRename: true,
        supportsRestart: true,
      );
      if (action != null && context.mounted) {
        await handleSessionMoreAction(context, model, tab, action);
      }
    }

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: Builder(
            builder: (context) => TextButton(
              onPressed: () => trigger(context),
              child: const Text('打开菜单'),
            ),
          ),
        ),
      ),
    );

    // 1. 复制会话 ID
    await tester.tap(find.text('打开菜单'));
    await tester.pumpAndSettle();
    expect(find.text('复制会话 ID'), findsOneWidget);
    expect(find.text('ses-xyz'), findsOneWidget);
    expect(find.text('复制引用'), findsOneWidget);
    expect(find.text('复制终端 ID'), findsOneWidget);
    expect(find.text('复制任务 ID'), findsOneWidget);
    expect(find.text('快速重启会话'), findsOneWidget);
    expect(find.text('重命名…'), findsOneWidget);
    expect(find.text('恢复默认名称'), findsOneWidget);
    await tester.tap(find.text('复制会话 ID'));
    await tester.pumpAndSettle();
    expect(copied, 'ses-xyz');

    // 2. 复制引用
    await tester.tap(find.text('打开菜单'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('复制引用'));
    await tester.pumpAndSettle();
    expect(copied, contains('ses-xyz'));
    expect(copied, contains('term-9'));
    expect(copied, contains('k_7'));

    // 3. 复制终端 ID 与任务 ID
    await tester.tap(find.text('打开菜单'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('复制终端 ID'));
    await tester.pumpAndSettle();
    expect(copied, 'term-9');

    await tester.tap(find.text('打开菜单'));
    await tester.pumpAndSettle();
    await tester.ensureVisible(find.text('复制任务 ID'));
    await tester.tap(find.text('复制任务 ID'));
    await tester.pumpAndSettle();
    expect(copied, 'k_7');

    // 4. 重命名对话框发送 terminal.rename
    await tester.tap(find.text('打开菜单'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('重命名…'));
    await tester.pumpAndSettle();
    await tester.enterText(find.byType(TextField), '  重构后的会话  ');
    await tester.tap(find.text('保存'));
    await tester.pumpAndSettle();
    expect(
      rpc.calls.any(
        (c) =>
            c.$1 == 'terminal.rename' &&
            c.$2['terminal'] == 'term-9' &&
            c.$2['name'] == '重构后的会话',
      ),
      isTrue,
    );

    // 5. 恢复默认名称发送空 name
    await tester.tap(find.text('打开菜单'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('恢复默认名称'));
    await tester.pumpAndSettle();
    expect(
      rpc.calls.any(
        (c) =>
            c.$1 == 'terminal.rename' &&
            c.$2['terminal'] == 'term-9' &&
            c.$2['name'] == '',
      ),
      isTrue,
    );

    // 6. 快速重启会话发送 terminal.restart
    await tester.tap(find.text('打开菜单'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('快速重启会话'));
    await tester.pumpAndSettle();
    expect(
      rpc.calls.any(
        (c) => c.$1 == 'terminal.restart' && c.$2['terminal'] == 'term-9',
      ),
      isTrue,
    );
  });

  testWidgets('showSessionMore enforces supportsPin, ended, pinned-exited-shell, and restarting guards', (
    tester,
  ) async {
    const pinnedExitedShell = SessionTab(
      worktreeId: 'p1::w1',
      title: 'Shell',
      terminalId: 'term-shell-pin',
      pinned: true,
    );
    const endedTab = SessionTab(
      worktreeId: 'p1::w1',
      title: 'Ended',
      terminalId: 'term-ended',
      agent: 'claude',
      sessionId: 'sid-ended',
    );

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: Builder(
            builder: (context) => Column(
              children: [
                TextButton(
                  onPressed: () => showSessionMore(
                    context,
                    tab: pinnedExitedShell,
                    supportsPin: false,
                  ),
                  child: const Text('no-pin-cap'),
                ),
                TextButton(
                  onPressed: () => showSessionMore(
                    context,
                    tab: pinnedExitedShell,
                    supportsPin: true,
                  ),
                  child: const Text('pinned-shell'),
                ),
                TextButton(
                  onPressed: () => showSessionMore(
                    context,
                    tab: endedTab,
                    supportsPin: true,
                    supportsRename: true,
                    supportsRestart: true,
                    ended: true,
                  ),
                  child: const Text('ended-menu'),
                ),
              ],
            ),
          ),
        ),
      ),
    );

    // 1. 不支持 pin 能力时，缓存 pinned 会话也不得露出取消固定
    await tester.tap(find.text('no-pin-cap'));
    await tester.pumpAndSettle();
    expect(find.text('取消固定'), findsNothing);
    await tester.tapAt(const Offset(10, 10));
    await tester.pumpAndSettle();

    // 2. 支持 pin 能力且已固定会话退回 shell 时，应保留取消固定入口
    await tester.tap(find.text('pinned-shell'));
    await tester.pumpAndSettle();
    expect(find.text('取消固定'), findsOneWidget);
    await tester.tapAt(const Offset(10, 10));
    await tester.pumpAndSettle();

    // 3. 已结束会话隐藏写操作，保留复制项
    await tester.tap(find.text('ended-menu'));
    await tester.pumpAndSettle();
    expect(find.text('复制会话 ID'), findsOneWidget);
    expect(find.text('复制终端 ID'), findsOneWidget);
    expect(find.text('固定会话'), findsNothing);
    expect(find.text('快速重启会话'), findsNothing);
    expect(find.text('重命名…'), findsNothing);
    expect(find.text('关闭会话'), findsNothing);
  });

  testWidgets('full 11-item session more sheet fits compactly on a phone screen without clipping close button', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(390, 844);
    tester.view.devicePixelRatio = 1.0;
    addTearDown(tester.view.reset);

    const tab = SessionTab(
      worktreeId: 'p1::w1',
      title: '1222 | 调研',
      terminalId: 't_8995be09',
      agent: 'antigravity',
      sessionId: '64d6ddd2-93fc-44a4-a8c0-f5cfa20d1839',
    );
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        builder: (context, child) => MediaQuery(
          data: MediaQuery.of(context).copyWith(
            padding: const EdgeInsets.only(top: 47, bottom: 34),
          ),
          child: child!,
        ),
        home: Scaffold(
          body: Builder(
            builder: (context) => TextButton(
              onPressed: () => showSessionMore(
                context,
                tab: tab,
                switchLabel: '切换到对话',
                media: true,
                tools: true,
                desk: false,
                onDesk: (_) {},
                supportsPin: true,
                supportsRename: true,
                supportsRestart: true,
              ),
              child: const Text('open'),
            ),
          ),
        ),
      ),
    );

    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    final sheetRect = tester.getRect(find.byType(BottomSheet));
    // 完整 11 项菜单压缩后应明显低于原先的 ~810pt（不超过 620pt）
    expect(sheetRect.height, lessThanOrEqualTo(620));
    // 末项「关闭会话」整行（含触控底边）无需滚动即可完整展示在底部安全区上方
    final closeTileRect = tester.getRect(
      find.ancestor(
        of: find.text('关闭会话'),
        matching: find.byType(RowTile),
      ),
    );
    expect(closeTileRect.bottom, lessThanOrEqualTo(844 - 34));
    // 会话 ID 与标题处于同一行展示
    final copyTitleRect = tester.getRect(find.text('复制会话 ID'));
    final copySidRect = tester.getRect(
      find.text('64d6ddd2-93fc-44a4-a8c0-f5cfa20d1839'),
    );
    expect((copyTitleRect.center.dy - copySidRect.center.dy).abs(), lessThan(4));
  });

  testWidgets('RowTile and PosseSwitch preserve default 60pt/padded sizing while compact mode shrinks height', (
    tester,
  ) async {
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        home: Scaffold(
          body: Column(
            children: [
              RowTile(
                key: const Key('default-tile'),
                title: const Text('Default'),
                onTap: () {},
              ),
              RowTile(
                key: const Key('compact-tile'),
                compact: true,
                title: const Text('Compact'),
                onTap: () {},
              ),
              Padding(
                key: const Key('settings-toggle-row'),
                padding: const EdgeInsets.fromLTRB(14, 6, 8, 6),
                child: Row(
                  children: [
                    const Expanded(child: Text('Setting')),
                    PosseSwitch(
                      key: const Key('default-switch'),
                      value: true,
                      onChanged: (_) {},
                    ),
                  ],
                ),
              ),
              PosseSwitch(
                key: const Key('compact-switch'),
                compact: true,
                value: true,
                onChanged: (_) {},
              ),
            ],
          ),
        ),
      ),
    );

    expect(tester.getSize(find.byKey(const Key('default-tile'))).height, 60);
    expect(tester.getSize(find.byKey(const Key('compact-tile'))).height, 44);
    expect(
      tester.getSize(find.byKey(const Key('settings-toggle-row'))).height,
      60,
    );

    final defaultSwitch = tester.widget<Switch>(
      find.descendant(
        of: find.byKey(const Key('default-switch')),
        matching: find.byType(Switch),
      ),
    );
    final compactSwitch = tester.widget<Switch>(
      find.descendant(
        of: find.byKey(const Key('compact-switch')),
        matching: find.byType(Switch),
      ),
    );
    expect(defaultSwitch.materialTapTargetSize, isNull);
    expect(
      compactSwitch.materialTapTargetSize,
      MaterialTapTargetSize.shrinkWrap,
    );
    expect(tester.getSize(find.byKey(const Key('default-switch'))).height, 48);
    expect(tester.getSize(find.byKey(const Key('compact-switch'))).height, 40);
  });

  testWidgets('narrow screen, scaled English text, and ultra-narrow split width avoid overflow and preserve titles', (
    tester,
  ) async {
    addTearDown(tester.view.reset);
    const tab = SessionTab(
      worktreeId: 'p1::w1',
      title: 'Demo',
      terminalId: 't_8995be09',
      agent: 'antigravity',
      sessionId: '64d6ddd2-93fc-44a4-a8c0-f5cfa20d1839',
      taskId: 'k_2eea3736',
    );

    Future<void> pumpMenu({
      required Size size,
      double scale = 1.0,
    }) async {
      tester.view.physicalSize = size;
      tester.view.devicePixelRatio = 1.0;
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('en'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          builder: (context, child) => MediaQuery(
            data: MediaQuery.of(context).copyWith(
              textScaler: TextScaler.linear(scale),
            ),
            child: child!,
          ),
          home: Scaffold(
            body: Builder(
              builder: (context) => TextButton(
                onPressed: () => showSessionMore(
                  context,
                  tab: tab,
                  desk: false,
                  onDesk: (_) {},
                ),
                child: const Text('open'),
              ),
            ),
          ),
        ),
      );
      await tester.tap(find.text('open'));
      await tester.pumpAndSettle();
      expect(tester.takeException(), isNull);
    }

    // 1. 320pt 窄屏 + 英文 1.0x：主操作标题优先完整展示，不被 UUID 反客为主挤占；电脑布局副标题保留 2 行说明
    await pumpMenu(size: const Size(320, 640));
    final enTitleRect = tester.getRect(find.text('Copy Terminal ID'));
    final enSidRect = tester.getRect(
      find.text('64d6ddd2-93fc-44a4-a8c0-f5cfa20d1839'),
    );
    expect(enTitleRect.width, greaterThan(110));
    expect(enTitleRect.width, greaterThan(enSidRect.width));
    final subtitleCtx = tester.element(
      find.text('Shrinks to the screen width; pinch to zoom, then drag to scroll'),
    );
    expect(DefaultTextStyle.of(subtitleCtx).maxLines, 2);
    Navigator.of(subtitleCtx).pop();
    await tester.pumpAndSettle();

    // 2. 375pt + 1.6x 系统大字号：不溢出，且主标题仍占行内主要宽度
    await pumpMenu(size: const Size(375, 667), scale: 1.6);
    final scaledTitleRect = tester.getRect(find.text('Copy Session ID'));
    final scaledSidRect = tester.getRect(
      find.text('64d6ddd2-93fc-44a4-a8c0-f5cfa20d1839'),
    );
    expect(scaledTitleRect.width, greaterThan(scaledSidRect.width));
    Navigator.of(tester.element(find.text('Copy Session ID'))).pop();
    await tester.pumpAndSettle();

    // 3. 200pt 极端分屏窄窗（小于旧版 96 + 150 = 246pt 阈值）：不发生水平 RenderFlex 溢出
    await pumpMenu(size: const Size(200, 568), scale: 1.3);
    expect(find.byType(BottomSheet), findsOneWidget);
  });

  testWidgets('sheet drag handle stays pinned above scroll view on short screens and supports semantic dismiss', (
    tester,
  ) async {
    final semantics = tester.ensureSemantics();
    tester.view.physicalSize = const Size(375, 480);
    tester.view.devicePixelRatio = 1.0;
    addTearDown(tester.view.reset);

    try {
      const fullTab = SessionTab(
        worktreeId: 'p1::w1',
        title: 'Worker',
        customName: 'Worker',
        terminalId: 't_8995be09',
        agent: 'antigravity',
        sessionId: '64d6ddd2-93fc-44a4-a8c0-f5cfa20d1839',
        taskId: 'k_2eea3736',
      );

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: Builder(
              builder: (context) => TextButton(
                onPressed: () => showSessionMore(
                  context,
                  tab: fullTab,
                  switchLabel: '切换到对话',
                  media: true,
                  tools: true,
                  desk: false,
                  onDesk: (_) {},
                  supportsPin: true,
                  supportsRename: true,
                  supportsRestart: true,
                ),
                child: const Text('open'),
              ),
            ),
          ),
        ),
      );

      await tester.tap(find.text('open'));
      await tester.pumpAndSettle();

      final handleFinder = find.descendant(
        of: find.byType(BottomSheet),
        matching: find.bySemanticsLabel(
          MaterialLocalizations.of(
            tester.element(find.byType(BottomSheet)),
          ).modalBarrierDismissLabel,
        ),
      );
      expect(handleFinder, findsOneWidget);
      final handleBefore = tester.getRect(handleFinder);
      final scrollBefore = tester.getRect(find.byType(SingleChildScrollView));
      expect(handleBefore.bottom, lessThanOrEqualTo(scrollBefore.top + 0.01));

      // 列表上滑滚动后，顶部拖拽条位置固定不变，不随列表滚出视口
      await tester.drag(
        find.byType(SingleChildScrollView),
        const Offset(0, -180),
      );
      await tester.pumpAndSettle();
      expect(tester.getRect(handleFinder), handleBefore);

      // 读屏双击（SemanticsAction.tap）可直接收起底部面板
      final handleNode = tester.getSemantics(handleFinder);
      handleNode.owner!.performAction(handleNode.id, SemanticsAction.tap);
      await tester.pumpAndSettle();
      expect(find.byType(BottomSheet), findsNothing);
    } finally {
      semantics.dispose();
    }
  });

  testWidgets('showHistoryMore renders inline session ID, hides resume for Cursor IDE chats, and copies actions', (
    tester,
  ) async {
    String? copied;
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(SystemChannels.platform, (call) async {
          if (call.method == 'Clipboard.setData') {
            copied = (call.arguments as Map)['text'] as String?;
          }
          return null;
        });
    addTearDown(
      () => TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
          .setMockMethodCallHandler(SystemChannels.platform, null),
    );

    const emptySession = HistorySession(
      agent: 'codex',
      id: '',
      title: 'Empty',
      cwd: '/tmp/repo',
      branch: 'main',
      updatedAt: null,
      messages: 1,
      path: '',
    );
    const cliSession = HistorySession(
      agent: 'codex',
      id: '64d6ddd2-93fc-44a4-a8c0-f5cfa20d1839',
      title: 'CLI Session',
      cwd: '/tmp/repo',
      branch: 'main',
      updatedAt: null,
      messages: 4,
      path: '/Users/x/.codex/sessions/1.jsonl',
    );
    const cursorSession = HistorySession(
      agent: 'grok',
      id: 'comp-cursor-1',
      title: 'Cursor IDE',
      cwd: '/tmp/repo',
      branch: 'main',
      updatedAt: null,
      messages: 2,
      path:
          '/Users/x/Library/Application Support/Cursor/User/globalStorage/composer/comp-cursor-1',
    );

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: Builder(
            builder: (context) => Column(
              children: [
                TextButton(
                  onPressed: () => showHistoryMore(context, emptySession),
                  child: const Text('empty-history'),
                ),
                TextButton(
                  onPressed: () => showHistoryMore(context, cliSession),
                  child: const Text('cli-history'),
                ),
                TextButton(
                  onPressed: () => showHistoryMore(context, cursorSession),
                  child: const Text('cursor-history'),
                ),
              ],
            ),
          ),
        ),
      ),
    );

    // 1. 空 ID 直接早退不弹窗
    await tester.tap(find.text('empty-history'));
    await tester.pumpAndSettle();
    expect(find.byType(BottomSheet), findsNothing);

    // 2. 常规 CLI 历史会话：同行展示会话 ID，三项复制均写入预期内容
    await tester.tap(find.text('cli-history'));
    await tester.pumpAndSettle();
    final titleRect = tester.getRect(find.text('复制会话 ID'));
    final sidRect = tester.getRect(find.text(cliSession.id));
    expect((titleRect.center.dy - sidRect.center.dy).abs(), lessThan(4));
    expect(find.text('复制恢复命令'), findsOneWidget);
    expect(find.text('复制交接'), findsOneWidget);

    await tester.tap(find.text('复制会话 ID'));
    await tester.pumpAndSettle();
    expect(copied, cliSession.id);

    await tester.tap(find.text('cli-history'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('复制恢复命令'));
    await tester.pumpAndSettle();
    expect(copied, historyResumeCommand(cliSession));

    await tester.tap(find.text('cli-history'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('复制交接'));
    await tester.pumpAndSettle();
    expect(copied, historyHandoffText(cliSession));

    // 3. Cursor IDE 历史会话：隐藏「复制恢复命令」，保留其余两项
    await tester.tap(find.text('cursor-history'));
    await tester.pumpAndSettle();
    expect(find.text('复制会话 ID'), findsOneWidget);
    expect(find.text('复制恢复命令'), findsNothing);
    expect(find.text('复制交接'), findsOneWidget);
  });

  testWidgets('closeSessionSubtitle resolves session title and PosseConfirm renders subtitle', (
    tester,
  ) async {
    expect(
      closeSessionSubtitle(
        const SessionTab(
          worktreeId: 'p1::w1',
          title: '✳ 1227｜文档｜登录页协议',
          terminalId: 't1',
          agent: 'antigravity',
        ),
        'Antigravity',
      ),
      '1227｜文档｜登录页协议',
    );
    expect(
      closeSessionSubtitle(
        const SessionTab(
          worktreeId: 'p1::w1',
          title: 'Antigravity',
          customName: '自定义会话名',
          terminalId: 't2',
          agent: 'antigravity',
        ),
        'Antigravity',
      ),
      '自定义会话名',
    );
    expect(
      closeSessionSubtitle(
        const SessionTab(
          worktreeId: 'p1::w1',
          title: 'Antigravity',
          terminalId: 't3',
          agent: 'antigravity',
        ),
        'Antigravity',
      ),
      isNull,
    );
    expect(
      closeSessionSubtitle(
        const SessionTab(
          worktreeId: 'p1::w1',
          title: '✳ Claude Code',
          terminalId: 't4',
          agent: 'claude',
        ),
        'Claude',
      ),
      isNull,
    );

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: const Scaffold(
          body: PosseConfirm(
            title: '关闭这个会话？',
            subtitle: '1227｜文档｜登录页协议',
            body: '里面正在运行的程序会被结束。',
            confirm: '关闭',
            tone: ConfirmTone.danger,
          ),
        ),
      ),
    );
    await tester.pump();

    expect(find.text('关闭这个会话？'), findsOneWidget);
    expect(find.text('1227｜文档｜登录页协议'), findsOneWidget);
    expect(find.text('里面正在运行的程序会被结束。'), findsOneWidget);
  });
}
