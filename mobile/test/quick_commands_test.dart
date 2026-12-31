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

    // 顶部分段条含「命令 / 技能 / 片段」，命令页签无搜索框，默认 /exit 排在最前
    expect(find.byType(TextField), findsNothing);
    expect(find.text('长按拖动排序'), findsNothing);
    expect(find.byKey(const Key('quick-commands-tab-commands')), findsOneWidget);
    expect(find.byKey(const Key('quick-commands-tab-skills')), findsOneWidget);
    expect(find.byKey(const Key('quick-commands-tab-snippets')), findsOneWidget);
    final listWidget = tester.widget<ReorderableListView>(
      find.byType(ReorderableListView),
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

    // 切到片段页签：支持填入输入框与直接发送，结果带 isSnippet=true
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
    await tester.tap(find.byKey(const Key('quick-commands-tab-snippets')));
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
    await tester.tap(find.byKey(const Key('quick-commands-tab-snippets')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('snippet-send-s1')));
    await tester.pumpAndSettle();
    expect(picked?.text, '派独立agy处理');
    expect(picked?.send, isTrue);
    expect(picked?.isSnippet, isTrue);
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
}
