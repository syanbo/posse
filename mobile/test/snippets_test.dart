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

    // 1. 打开抽屉并搜索，常态每行展示「填入」与「直发」（填入在直发左侧），离线只读态隐藏管理与新建按钮
    await tester.tap(find.text('OPEN'));
    await tester.pumpAndSettle();
    expect(find.text('审查代码'), findsOneWidget);
    expect(find.text('总结改动'), findsOneWidget);
    expect(find.byKey(const Key('snippets-sheet-new')), findsNothing);
    expect(find.byKey(const Key('snippets-sheet-manage')), findsNothing);
    expect(find.byKey(const Key('snippet-delete-s1')), findsNothing);
    final insertX = tester.getTopLeft(find.byKey(const Key('snippet-insert-s1'))).dx;
    final sendX = tester.getTopLeft(find.byKey(const Key('snippet-send-s1'))).dx;
    expect(insertX, lessThan(sendX));

    await tester.enterText(find.byKey(const Key('snippets-sheet-search')), '总结');
    await tester.pumpAndSettle();
    expect(find.text('审查代码'), findsNothing);
    expect(find.text('总结改动'), findsOneWidget);

    await tester.tap(find.byKey(const Key('snippet-insert-s2')));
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

  testWidgets('snippets manage mode toggles inline actions and inline delete confirm', (
    tester,
  ) async {
    final model = _EditableSnippetsModel()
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
        PromptSnippet(
          id: 's3',
          title: '先复述目的',
          text: '先不要动手改代码',
        ),
      ];

    SnippetPickResult? picked;
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        locale: const Locale('zh'),
        home: Scaffold(
          body: SnippetsPanelBody(
            model: model,
            onPick: (res) => picked = res,
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();

    // 常态显示管理开关、新建按钮、填入/直发，不显示行内管理按钮
    expect(find.byKey(const Key('snippets-sheet-manage')), findsOneWidget);
    expect(find.byKey(const Key('snippets-sheet-new')), findsOneWidget);
    expect(find.byKey(const Key('snippet-insert-s1')), findsOneWidget);
    expect(find.byKey(const Key('snippet-send-s1')), findsOneWidget);
    expect(find.byKey(const Key('snippet-pin-s1')), findsNothing);
    expect(find.byKey(const Key('snippet-delete-s1')), findsNothing);

    // 开启管理模式：隐藏填入/直发，展示行内置顶/排序/编辑/删除
    await tester.tap(find.byKey(const Key('snippets-sheet-manage')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('snippet-insert-s1')), findsNothing);
    expect(find.byKey(const Key('snippet-send-s1')), findsNothing);
    expect(find.byKey(const Key('snippet-pin-s1')), findsOneWidget);
    expect(find.byKey(const Key('snippet-down-s2')), findsOneWidget);
    expect(find.byKey(const Key('snippet-up-s3')), findsOneWidget);
    expect(find.byKey(const Key('snippet-edit-s2')), findsOneWidget);
    expect(find.byKey(const Key('snippet-delete-s2')), findsOneWidget);

    // 管理模式下点行本身不会触发填入
    await tester.tap(find.text('审查代码'));
    await tester.pumpAndSettle();
    expect(picked, isNull);

    // 上下移：s3 上移到 s2 之前
    await tester.tap(find.byKey(const Key('snippet-up-s3')));
    await tester.pumpAndSettle();
    expect(model.snippets.map((e) => e.id).toList(), ['s1', 's3', 's2']);

    // 行内删除确认：先取消，再确认删除 s2
    await tester.tap(find.byKey(const Key('snippet-delete-s2')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('snippet-delete-confirm-s2')), findsOneWidget);
    await tester.tap(find.byKey(const Key('snippet-delete-cancel-s2')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('snippet-delete-confirm-s2')), findsNothing);
    expect(model.snippets.length, 3);

    await tester.tap(find.byKey(const Key('snippet-delete-s2')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('snippet-delete-confirm-s2')));
    await tester.pumpAndSettle();
    expect(model.snippets.map((e) => e.id).toList(), ['s1', 's3']);

    // 再次点击管理开关退出管理模式：恢复填入/直发
    await tester.tap(find.byKey(const Key('snippets-sheet-manage')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('snippet-insert-s1')), findsOneWidget);
    expect(find.byKey(const Key('snippet-send-s1')), findsOneWidget);
    expect(find.byKey(const Key('snippet-pin-s1')), findsNothing);
  });
}

class _EditableSnippetsModel extends PosseAppModel {
  _EditableSnippetsModel()
    : super(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
        snippetsStore: MemorySnippetsStore(),
      );

  @override
  bool get snippetsSupported => true;

  @override
  bool get canEditSnippets => true;

  @override
  Future<void> refreshSnippets({bool force = false}) async {}

  @override
  Future<PromptSnippet> saveSnippet({
    String id = '',
    String title = '',
    required String text,
    bool pinned = false,
  }) async {
    final item = PromptSnippet(
      id: id.isEmpty ? 'new-${snippets.length + 1}' : id,
      title: title,
      text: text,
      pinned: pinned,
    );
    final next = [
      for (final it in snippets)
        if (it.id == item.id) item else it,
      if (snippets.every((it) => it.id != item.id)) item,
    ];
    snippets = normalizeSnippetOrder(next);
    notifyListeners();
    return item;
  }

  @override
  Future<void> deleteSnippet(String id) async {
    snippets = snippets.where((it) => it.id != id).toList();
    notifyListeners();
  }

  @override
  Future<void> reorderSnippets(List<PromptSnippet> ordered) async {
    snippets = normalizeSnippetOrder(ordered);
    notifyListeners();
  }
}
