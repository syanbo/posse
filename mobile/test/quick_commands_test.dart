import 'dart:async';
import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/l10n/app_localizations.dart';
import 'package:posse_mobile/snippets/snippets_model.dart';
import 'package:posse_mobile/terminal/frames.dart';
import 'package:posse_mobile/terminal/quick_commands_sheet.dart';
import 'package:posse_mobile/terminal/terminal.dart';
import 'package:posse_mobile/ui/theme.dart';

Widget _app(Widget child) => MaterialApp(
  debugShowCheckedModeBanner: false,
  locale: const Locale('zh'),
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  theme: posseTheme(Brightness.dark),
  home: child,
);

void main() {
  test('orderQuickCommands prioritizes frequent commands and applies saved order', () {
    const raw = [
      QuickCommandItem(name: '/help', insert: '/help'),
      QuickCommandItem(name: '/compact', insert: '/compact '),
      QuickCommandItem(name: '/exit', insert: '/exit'),
      QuickCommandItem(name: '/model', insert: '/model '),
    ];

    final defaults = orderQuickCommands(raw, agent: 'claude', skills: false);
    expect([for (final it in defaults) it.name], [
      '/exit',
      '/compact',
      '/model',
      '/help',
    ]);

    final custom = orderQuickCommands(
      raw,
      agent: 'claude',
      skills: false,
      savedOrder: const ['/model', '/gone', '/help'],
    );
    expect([for (final it in custom) it.name], [
      '/model',
      '/help',
      '/exit',
      '/compact',
    ]);
  });

  test('AppSettings persists quickCommandOrder round trip', () {
    final s = AppSettings(
      quickCommandOrder: {
        'claude:command': ['/model', '/exit'],
        'codex:skill': [r'$posse-review'],
      },
    );
    final back = AppSettings.decode(jsonEncode(s.toJson()));
    expect(back.quickCommandOrder, {
      'claude:command': ['/model', '/exit'],
      'codex:skill': [r'$posse-review'],
    });
  });

  test('AppSettings persists quickPanelTabOrder and quickPanelTabHintDismissed round trip', () {
    expect(
      normalizeQuickPanelTabOrder(['skills', 'bad', 'skills', 'commands']),
      ['skills', 'commands', 'snippets'],
    );
    final s = AppSettings(
      quickPanelTabOrder: ['commands', 'skills', 'snippets'],
      quickPanelTabHintDismissed: true,
    );
    final back = AppSettings.decode(jsonEncode(s.toJson()));
    expect(back.quickPanelTabOrder, ['commands', 'skills', 'snippets']);
    expect(back.quickPanelTabHintDismissed, isTrue);
  });

  testWidgets('TerminalKeyBar shows snippets key for plain shell and swaps to quick commands for agent', (
    tester,
  ) async {
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    addTearDown(model.dispose);
    var opened = 0;
    var openedSnippets = 0;

    Widget bar({required bool showCommands}) => _app(
      Scaffold(
        bottomNavigationBar: TerminalKeyBar(
          model: model,
          onKey: (_) async {},
          onCustom: (_) {},
          onQuickCommands: () => opened++,
          showQuickCommands: showCommands,
          onSnippets: () => openedSnippets++,
          onClear: () {},
          onImage: () {},
          onPaste: () {},
          keyboardUp: false,
          onKeyboard: () {},
        ),
      ),
    );

    // 普通 Shell：隐藏 `/`，保留独立片段入口
    await tester.pumpWidget(bar(showCommands: false));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('terminal-key-commands')), findsNothing);
    final snippetsFinder = find.byKey(const Key('terminal-key-snippets'));
    expect(snippetsFinder, findsOneWidget);
    await tester.tap(snippetsFinder);
    expect(openedSnippets, 1);
    expect(
      model.settings.barKeys.any((k) => k.builtin == quickCommandsKey),
      isTrue,
    );

    // Agent 终端：显示 `/`，自动隐藏重复的独立片段键，底层排序仍保留 snippetsKey
    await tester.pumpWidget(bar(showCommands: true));
    await tester.pumpAndSettle();
    final keyFinder = find.byKey(const Key('terminal-key-commands'));
    expect(keyFinder, findsOneWidget);
    expect(find.byKey(const Key('terminal-key-snippets')), findsNothing);
    expect(
      model.settings.barKeys.any((k) => k.builtin == snippetsKey),
      isTrue,
    );
    await tester.tap(keyFinder);
    expect(opened, 1);
  });

  testWidgets('Quick commands sheet switches tabs, reorders by long press, resets, and returns insert text without toast', (
    tester,
  ) async {
    final store = MemorySettingsStore();
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: store,
    );
    addTearDown(model.dispose);

    const loaded = QuickCommandsData(
      agent: 'claude',
      commands: [
        QuickCommandItem(name: '/help', desc: 'Help', insert: '/help'),
        QuickCommandItem(
          name: '/compact',
          args: '[hint]',
          desc: 'Compact context',
          insert: '/compact ',
        ),
        QuickCommandItem(name: '/exit', desc: 'Exit agent', insert: '/exit'),
      ],
      skills: [
        QuickCommandItem(
          name: '/posse-review',
          desc: 'Review diff',
          insert: '/posse-review ',
        ),
        QuickCommandItem(
          name: '/code-review',
          desc: 'Built-in review',
          insert: '/code-review ',
          builtin: true,
        ),
      ],
    );

    QuickPanelResult? picked;
    await tester.pumpWidget(
      _app(
        Builder(
          builder: (context) => Scaffold(
            body: Center(
              child: FilledButton(
                onPressed: () async {
                  picked = await showQuickCommandsSheet(
                    context,
                    model: model,
                    terminalId: 't_1',
                    agent: 'claude',
                    load: () async => loaded,
                  );
                },
                child: const Text('open'),
              ),
            ),
          ),
        ),
      ),
    );

    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    // 默认顺序「片段 / 命令 / 技能」且默认落在片段页签，展示 Tab 正下方轻提示
    expect(find.byKey(const Key('quick-commands-tab-snippets')), findsOneWidget);
    expect(find.byKey(const Key('quick-commands-tab-commands')), findsOneWidget);
    expect(find.byKey(const Key('quick-commands-tab-skills')), findsOneWidget);
    expect(find.byKey(const Key('quick-commands-tab-hint')), findsOneWidget);
    final snippetsX = tester.getTopLeft(find.byKey(const Key('quick-commands-tab-snippets'))).dx;
    final commandsX = tester.getTopLeft(find.byKey(const Key('quick-commands-tab-commands'))).dx;
    final skillsX = tester.getTopLeft(find.byKey(const Key('quick-commands-tab-skills'))).dx;
    expect(snippetsX, lessThan(commandsX));
    expect(commandsX, lessThan(skillsX));

    // 切到命令页签：无搜索框，默认 /exit 排在最前
    await tester.tap(find.byKey(const Key('quick-commands-tab-commands')));
    await tester.pumpAndSettle();
    expect(find.byType(TextField), findsNothing);
    expect(find.text('长按拖动排序'), findsNothing);
    final listWidget = tester.widget<ReorderableListView>(
      find.byType(ReorderableListView).last,
    );
    expect((listWidget.padding as EdgeInsets).bottom, greaterThanOrEqualTo(12));
    final exitPos = tester.getTopLeft(find.text('/exit')).dy;
    final compactPos = tester.getTopLeft(find.text('/compact')).dy;
    expect(exitPos, lessThan(compactPos));

    // 长按 /compact 向上拖到 /exit 之前并持久化
    final from = tester.getCenter(find.text('/compact'));
    final to = tester.getCenter(find.text('/exit')) - const Offset(0, 12);
    final gesture = await tester.startGesture(from);
    await tester.pump(const Duration(milliseconds: 600));
    for (var i = 1; i <= 10; i++) {
      await gesture.moveTo(Offset.lerp(from, to, i / 10)!);
      await tester.pump(const Duration(milliseconds: 16));
    }
    await gesture.up();
    await tester.pumpAndSettle();

    expect(model.settings.quickCommandOrder['claude:command'], [
      '/compact',
      '/exit',
      '/help',
    ]);
    expect(
      AppSettings.decode(await store.read()).quickCommandOrder['claude:command'],
      ['/compact', '/exit', '/help'],
    );
    expect(find.byKey(const Key('quick-commands-reset-order')), findsOneWidget);
    expect(find.byType(SnackBar), findsNothing);

    // 点恢复默认，回到默认排序
    await tester.tap(find.byKey(const Key('quick-commands-reset-order')));
    await tester.pumpAndSettle();
    expect(model.settings.quickCommandOrder.containsKey('claude:command'), isFalse);
    expect(find.byKey(const Key('quick-commands-reset-order')), findsNothing);

    // 切到技能页签并点选工作区技能
    await tester.tap(find.byKey(const Key('quick-commands-tab-skills')));
    await tester.pumpAndSettle();
    expect(find.text('/posse-review'), findsOneWidget);
    expect(find.text('/code-review'), findsOneWidget);

    await tester.tap(find.text('/posse-review'));
    await tester.pumpAndSettle();
    expect(picked?.text, '/posse-review ');
    expect(picked?.send, isFalse);
    expect(picked?.isSnippet, isFalse);
    expect(find.byType(SnackBar), findsNothing);

    // 重新打开默认即在片段页签：支持填入输入框与直接发送，结果带 isSnippet=true
    model
      ..snippetsLoaded = true
      ..snippets = const [
        PromptSnippet(
          id: 's1',
          title: '派活',
          text: '派独立agy处理',
          pinned: true,
        ),
      ];
    picked = null;
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    expect(find.text('派活'), findsOneWidget);
    await tester.tap(find.byKey(const Key('snippet-insert-s1')));
    await tester.pumpAndSettle();
    expect(picked?.text, '派独立agy处理');
    expect(picked?.send, isFalse);
    expect(picked?.isSnippet, isTrue);

    picked = null;
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('snippet-send-s1')));
    await tester.pumpAndSettle();
    expect(picked?.text, '派独立agy处理');
    expect(picked?.send, isTrue);
    expect(picked?.isSnippet, isTrue);
  });

  testWidgets('Reorders tabs by long press, persists default tab on reopen, and dismisses hint', (
    tester,
  ) async {
    final store = MemorySettingsStore();
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: store,
    );
    addTearDown(model.dispose);

    await tester.pumpWidget(
      _app(
        Builder(
          builder: (context) => Scaffold(
            body: Center(
              child: FilledButton(
                onPressed: () {
                  unawaited(
                    showQuickCommandsSheet(
                      context,
                      model: model,
                      terminalId: 't_1',
                      agent: 'claude',
                      initialData: const QuickCommandsData(
                        agent: 'claude',
                        commands: [
                          QuickCommandItem(name: '/exit', insert: '/exit'),
                        ],
                        skills: [
                          QuickCommandItem(
                            name: '/posse-review',
                            insert: '/posse-review ',
                          ),
                        ],
                      ),
                      load: () async => null,
                    ),
                  );
                },
                child: const Text('open'),
              ),
            ),
          ),
        ),
      ),
    );

    // 1. 首次打开显示轻提示，点关闭按钮后隐藏并持久化
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('quick-commands-tab-hint')), findsOneWidget);
    await tester.tap(find.byKey(const Key('quick-commands-tab-hint-close')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('quick-commands-tab-hint')), findsNothing);
    expect(model.settings.quickPanelTabHintDismissed, isTrue);
    expect(
      AppSettings.decode(await store.read()).quickPanelTabHintDismissed,
      isTrue,
    );

    // 2. 重置提示，长按「命令」拖到最左成为第 1 位：自动隐藏提示并持久化顺序
    model.updateSettings((s) => s.quickPanelTabHintDismissed = false);
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('quick-commands-tab-hint')), findsOneWidget);

    final from = tester.getCenter(find.byKey(const Key('quick-commands-tab-commands')));
    final to = tester.getCenter(find.byKey(const Key('quick-commands-tab-snippets'))) - const Offset(16, 0);
    final gesture = await tester.startGesture(from);
    await tester.pump(const Duration(milliseconds: 600));
    for (var i = 1; i <= 10; i++) {
      await gesture.moveTo(Offset.lerp(from, to, i / 10)!);
      await tester.pump(const Duration(milliseconds: 16));
    }
    await gesture.up();
    await tester.pumpAndSettle();

    expect(model.settings.quickPanelTabOrder, ['commands', 'snippets', 'skills']);
    expect(model.settings.quickPanelTabHintDismissed, isTrue);
    expect(find.byKey(const Key('quick-commands-tab-hint')), findsNothing);
    expect(
      AppSettings.decode(await store.read()).quickPanelTabOrder,
      ['commands', 'snippets', 'skills'],
    );

    // 3. 关闭抽屉并重新打开：自动落在新的第 1 个页签「命令」
    Navigator.of(tester.element(find.byKey(const Key('quick-commands-tab-commands')))).pop();
    await tester.pumpAndSettle();
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    expect(find.text('/exit'), findsOneWidget);
    expect(find.byKey(const Key('quick-commands-tab-hint')), findsNothing);
  });

  testWidgets('Defers async refresh while dragging and deduplicates fromJson entries', (
    tester,
  ) async {
    final parsed = QuickCommandsData.fromJson({
      'agent': 'claude',
      'commands': [
        {'name': '/exit', 'insert': '/exit'},
        {'name': '/exit', 'insert': '/exit'},
        {'name': '/compact', 'insert': '/compact '},
      ],
      'skills': [],
    }, agent: 'claude')!;
    expect(parsed.commands.length, 2);

    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    addTearDown(model.dispose);

    final completer = Completer<QuickCommandsData?>();
    await tester.pumpWidget(
      _app(
        Builder(
          builder: (context) => Scaffold(
            body: Center(
              child: FilledButton(
                onPressed: () {
                  unawaited(
                    showQuickCommandsSheet(
                      context,
                      model: model,
                      terminalId: 't_1',
                      agent: 'claude',
                      initialData: const QuickCommandsData(
                        agent: 'claude',
                        commands: [
                          QuickCommandItem(name: '/exit', insert: '/exit'),
                          QuickCommandItem(
                            name: '/compact',
                            insert: '/compact ',
                          ),
                        ],
                      ),
                      load: () => completer.future,
                    ),
                  );
                },
                child: const Text('open'),
              ),
            ),
          ),
        ),
      ),
    );

    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('quick-commands-tab-commands')));
    await tester.pumpAndSettle();

    // 长按开始拖动 /compact
    final from = tester.getCenter(find.text('/compact'));
    final to = tester.getCenter(find.text('/exit')) - const Offset(0, 12);
    final gesture = await tester.startGesture(from);
    await tester.pump(const Duration(milliseconds: 600));

    // 拖拽途中异步回包新增 /diff：暂存不打断拖拽
    completer.complete(
      const QuickCommandsData(
        agent: 'claude',
        commands: [
          QuickCommandItem(name: '/exit', insert: '/exit'),
          QuickCommandItem(name: '/compact', insert: '/compact '),
          QuickCommandItem(name: '/diff', insert: '/diff'),
        ],
      ),
    );
    await tester.pump();
    expect(find.text('/diff'), findsNothing);

    for (var i = 1; i <= 10; i++) {
      await gesture.moveTo(Offset.lerp(from, to, i / 10)!);
      await tester.pump(const Duration(milliseconds: 16));
    }
    await gesture.up();
    await tester.pumpAndSettle();

    // 松手后既正确保存拖拽顺序，也合并展示刚回包的新命令 /diff
    expect(model.settings.quickCommandOrder['claude:command'], [
      '/compact',
      '/exit',
    ]);
    expect(find.text('/diff'), findsOneWidget);
  });

  testWidgets(
    'Tab drag updates live default-tab hint dynamically and does not shift list layout when hint was dismissed',
    (tester) async {
      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
      );
      model.updateSettings((s) => s.quickPanelTabHintDismissed = true);
      addTearDown(model.dispose);

      await tester.pumpWidget(
        _app(
          Builder(
            builder: (context) => Scaffold(
              body: Center(
                child: FilledButton(
                  onPressed: () {
                    unawaited(
                      showQuickCommandsSheet(
                        context,
                        model: model,
                        terminalId: 't_1',
                        agent: 'claude',
                        initialData: const QuickCommandsData(
                          agent: 'claude',
                          commands: [
                            QuickCommandItem(name: '/exit', insert: '/exit'),
                          ],
                        ),
                        load: () async => null,
                      ),
                    );
                  },
                  child: const Text('open'),
                ),
              ),
            ),
          ),
        ),
      );

      await tester.tap(find.text('open'));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('quick-commands-tab-commands')));
      await tester.pumpAndSettle();

      // 记录拖拽前下方列表顶部位置
      final dividerBefore = tester.getTopLeft(find.byType(Divider).first).dy;
      final itemBefore = tester.getTopLeft(find.text('/exit')).dy;
      expect(find.byKey(const Key('quick-commands-tab-hint')), findsNothing);

      // 长按「命令」页签并向左拖到「片段」槽位（不松手）
      final from = tester.getCenter(
        find.byKey(const Key('quick-commands-tab-commands')),
      );
      final to =
          tester.getCenter(
            find.byKey(const Key('quick-commands-tab-snippets')),
          ) -
          const Offset(8, 0);
      final gesture = await tester.startGesture(from);
      await tester.pump(const Duration(milliseconds: 600));
      for (var i = 1; i <= 8; i++) {
        await gesture.moveTo(Offset.lerp(from, to, i / 8)!);
        await tester.pump(const Duration(milliseconds: 16));
      }

      // 拖拽中提示文案已实时更新为新的默认首页「命令」（不再停留在陈旧的「片段」）
      expect(find.byKey(const Key('quick-commands-tab-hint')), findsOneWidget);
      expect(find.text('松手保存顺序，默认首页：命令'), findsOneWidget);

      // 叠层展示实时提示，分割线与下方列表位置 0 跳动
      expect(
        tester.getTopLeft(find.byType(Divider).first).dy,
        closeTo(dividerBefore, 0.5),
      );
      expect(tester.getTopLeft(find.text('/exit')).dy, closeTo(itemBefore, 0.5));

      await gesture.up();
      await tester.pumpAndSettle();
      expect(model.settings.quickPanelTabOrder.first, 'commands');

      // 未关闭静态提示时，拖拽首位页签「命令」右移到第 2 位同样实时预览「片段」且 0 跳动
      model.updateSettings((s) => s.quickPanelTabHintDismissed = false);
      await tester.pumpAndSettle();
      final staticDivider = tester.getTopLeft(find.byType(Divider).first).dy;
      final staticItem = tester.getTopLeft(find.text('/exit')).dy;
      final fromFirst = tester.getCenter(
        find.byKey(const Key('quick-commands-tab-commands')),
      );
      final toSecond =
          tester.getCenter(
            find.byKey(const Key('quick-commands-tab-snippets')),
          ) +
          const Offset(8, 0);
      final g2 = await tester.startGesture(fromFirst);
      await tester.pump(const Duration(milliseconds: 600));
      for (var i = 1; i <= 8; i++) {
        await g2.moveTo(Offset.lerp(fromFirst, toSecond, i / 8)!);
        await tester.pump(const Duration(milliseconds: 16));
      }
      expect(find.text('松手保存顺序，默认首页：片段'), findsOneWidget);
      expect(
        tester.getTopLeft(find.byType(Divider).first).dy,
        closeTo(staticDivider, 0.5),
      );
      expect(tester.getTopLeft(find.text('/exit')).dy, closeTo(staticItem, 0.5));
      await g2.up();
      await tester.pumpAndSettle();
      expect(model.settings.quickPanelTabOrder.first, 'snippets');
    },
  );
}
