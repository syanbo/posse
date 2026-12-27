import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/snippets/snippets_model.dart';
import 'package:posse_mobile/snippets/snippets_sheet.dart';
import 'package:posse_mobile/ui/theme.dart';

void main() {
  test('normalizeSnippetOrder keeps pinned items first and preserves relative order', () {
    final items = [
      const PromptSnippet(id: 'n1', title: 'N1', text: 'body1'),
      const PromptSnippet(id: 'p1', title: 'P1', text: 'body2', pinned: true),
      const PromptSnippet(id: 'n2', title: 'N2', text: 'body3'),
      const PromptSnippet(id: 'p2', title: 'P2', text: 'body4', pinned: true),
    ];
    expect(
      normalizeSnippetOrder(items).map((e) => e.id).toList(),
      ['p1', 'p2', 'n1', 'n2'],
    );
  });

  test('sanitizeSnippetForTerminal strips control bytes and 8-bit CSI while keeping newlines', () {
    final raw = 'line1\r\n\x1b[31mred\x9b2J\tline2\x00\x7f';
    expect(sanitizeSnippetForTerminal(raw), 'line1\n[31mred2J line2');
  });

  test('MemorySnippetsStore isolates cache entries by hostKey', () async {
    final store = MemorySnippetsStore();
    await store.write(
      'hostA',
      const SnippetsCacheEntry(
        rev: 3,
        items: [PromptSnippet(id: 'a1', title: 'Host A', text: 'alpha', pinned: true)],
      ),
    );
    await store.write(
      'hostB',
      const SnippetsCacheEntry(
        rev: 1,
        items: [PromptSnippet(id: 'b1', title: 'Host B', text: 'beta')],
      ),
    );
    final a = await store.read('hostA');
    final b = await store.read('hostB');
    expect(a?.rev, 3);
    expect(a?.items.single.id, 'a1');
    expect(b?.rev, 1);
    expect(b?.items.single.id, 'b1');
  });

  testWidgets('snippets sheet filters, returns insert on card tap and send on arrow tap', (
    tester,
  ) async {
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
      snippetsStore: MemorySnippetsStore(),
    )
      ..snippetsLoaded = true
      ..snippets = const [
        PromptSnippet(
          id: 's1',
          title: '审查代码',
          text: '检查潜在 Bug 和并发安全',
          pinned: true,
        ),
        PromptSnippet(
          id: 's2',
          title: '总结改动',
          text: '列出修改文件和测试结论',
        ),
      ];

    SnippetPickResult? picked;
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        locale: const Locale('zh'),
        home: Builder(
          builder: (ctx) => Scaffold(
            body: Center(
              child: TextButton(
                onPressed: () async {
                  picked = await showSnippetsSheet(ctx, model: model);
                },
                child: const Text('OPEN'),
              ),
            ),
          ),
        ),
      ),
    );

    // 1. 打开抽屉并搜索，轻点卡片返回 send=false
    await tester.tap(find.text('OPEN'));
    await tester.pumpAndSettle();
    expect(find.text('审查代码'), findsOneWidget);
    expect(find.text('总结改动'), findsOneWidget);
    // 离线只读态下显示提示，不展示新建按钮
    expect(find.byKey(const Key('snippets-sheet-new')), findsNothing);

    await tester.enterText(find.byKey(const Key('snippets-sheet-search')), '总结');
    await tester.pumpAndSettle();
    expect(find.text('审查代码'), findsNothing);
    expect(find.text('总结改动'), findsOneWidget);

    await tester.tap(find.byKey(const Key('snippet-card-s2')));
    await tester.pumpAndSettle();
    expect(picked?.text, '列出修改文件和测试结论');
    expect(picked?.send, isFalse);

    // 2. 再次打开点直发按钮返回 send=true
    picked = null;
    await tester.tap(find.text('OPEN'));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('snippet-send-s1')));
    await tester.pumpAndSettle();
    expect(picked?.text, '检查潜在 Bug 和并发安全');
    expect(picked?.send, isTrue);
  });
}
