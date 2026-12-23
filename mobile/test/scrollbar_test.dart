import 'package:flutter/cupertino.dart' show CupertinoScrollbar;
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';

import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/chat.dart';
import 'package:posse_mobile/discussions/api.dart';
import 'package:posse_mobile/discussions/room.dart';
import 'package:posse_mobile/history/history.dart';
import 'package:posse_mobile/history/models.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/main.dart';
import 'package:posse_mobile/ui/code.dart';
import 'package:posse_mobile/ui/theme.dart';

import 'chat_scroll_test.dart' show FakeModel, FakeRpc, para, tab, tabsFrame, text;
import 'discussions_screen_test.dart' show DiscModel, DiscRpc;

void main() {
  for (final platform in [TargetPlatform.iOS, TargetPlatform.android]) {
    testWidgets(
      'PosseScrollBehavior 在 ${platform.name} 上为竖向列表挂载 iOS 风格滚动条，横向与 PageView 不挂载',
      (tester) async {
        await tester.pumpWidget(
          MaterialApp(
            theme: posseTheme(Brightness.dark).copyWith(platform: platform),
            scrollBehavior: const PosseScrollBehavior(),
            home: Scaffold(
              body: Column(
                children: [
                  SizedBox(
                    height: 44,
                    child: ListView.builder(
                      scrollDirection: Axis.horizontal,
                      itemCount: 12,
                      itemBuilder: (_, i) => SizedBox(
                        width: 80,
                        child: Text('chip-$i'),
                      ),
                    ),
                  ),
                  SizedBox(
                    height: 60,
                    child: PageView.builder(
                      itemCount: 3,
                      itemBuilder: (_, i) => Text('page-$i'),
                    ),
                  ),
                  Expanded(
                    child: ListView.builder(
                      itemCount: 40,
                      itemBuilder: (_, i) => SizedBox(
                        height: 48,
                        child: Text('row-$i'),
                      ),
                    ),
                  ),
                ],
              ),
            ),
          ),
        );
        await tester.pump();

        // 仅竖向 ListView 挂载 CupertinoScrollbar，横向 ListView 与 PageView 不挂载
        expect(find.byType(CupertinoScrollbar), findsOneWidget);

        // 拖动竖向列表不报错，且保持唯一 iOS 滚动条
        await tester.drag(find.text('row-2'), const Offset(0, -240));
        await tester.pump();
        expect(find.byType(CupertinoScrollbar), findsOneWidget);
      },
    );
  }

  testWidgets('局部关闭 scrollbars（如终端画布）时不再叠加 CupertinoScrollbar', (
    tester,
  ) async {
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        scrollBehavior: const PosseScrollBehavior(),
        home: Scaffold(
          body: Builder(
            builder: (context) => ScrollConfiguration(
              behavior: ScrollConfiguration.of(
                context,
              ).copyWith(scrollbars: false),
              child: ListView.builder(
                itemCount: 30,
                itemBuilder: (_, i) => SizedBox(height: 40, child: Text('$i')),
              ),
            ),
          ),
        ),
      ),
    );
    await tester.pump();

    expect(find.byType(CupertinoScrollbar), findsNothing);
  });

  testWidgets('CodeLines 超宽代码时竖向 iOS 滚动条固定在视口右侧且不重复挂载', (
    tester,
  ) async {
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        scrollBehavior: const PosseScrollBehavior(),
        home: Scaffold(
          body: CodeLines(
            columns: 200,
            extra: 48,
            itemCount: 60,
            itemBuilder: (_, i) => SizedBox(
              height: 24,
              child: Text('line-$i ${'x' * 160}'),
            ),
          ),
        ),
      ),
    );
    await tester.pump();

    final bar = find.byType(CupertinoScrollbar);
    expect(bar, findsOneWidget);

    // 滚动条盒子宽度等于屏幕视口宽度（不会被撑到 200 列宽跑出屏幕右侧）
    final barBox = tester.getRect(bar);
    final scaffoldBox = tester.getRect(find.byType(Scaffold));
    expect(barBox.width, closeTo(scaffoldBox.width, 0.5));

    // 竖向拖动代码区可正常滚动且触发外层 CupertinoScrollbar
    final beforeY = tester.getTopLeft(find.textContaining('line-10 ')).dy;
    await tester.dragFrom(const Offset(100, 200), const Offset(0, -120));
    await tester.pump();
    final afterY = tester.getTopLeft(find.textContaining('line-10 ')).dy;
    expect(afterY, lessThan(beforeY));
    expect(find.byType(CupertinoScrollbar), findsOneWidget);
  });

  testWidgets('PosseApp 根 MaterialApp 启用 PosseScrollBehavior', (tester) async {
    // PosseApp 会在卸载时自动 dispose 传入的 model，无需额外 addTearDown 重复释放。
    final model = PosseAppModel();
    await tester.pumpWidget(PosseApp(model: model));
    await tester.pump();

    final app = tester.widget<MaterialApp>(find.byType(MaterialApp));
    expect(app.scrollBehavior, isA<PosseScrollBehavior>());
  });

  testWidgets('ChatScreen / HistorySessionScreen / DiscussionRoom 在左右安全区下不回注已消费 padding', (
    tester,
  ) async {
    SharedPreferences.setMockInitialValues({});
    // 模拟 iPhone Duo 右侧状态栏或横屏灵动岛（含 top/left/right/bottom 安全区）
    const safePadding = EdgeInsets.fromLTRB(20, 59, 84, 34);
    Widget wrap(Widget home) => MediaQuery(
      data: const MediaQueryData(
        size: Size(600, 900),
        padding: safePadding,
        viewPadding: safePadding,
      ),
      child: MaterialApp(
        key: UniqueKey(),
        theme: posseTheme(Brightness.dark),
        scrollBehavior: const PosseScrollBehavior(),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: home,
      ),
    );

    // 1. HistorySessionScreen
    final histRpc = FakeRpc()
      ..readSession = (_) => {
        'messages': [
          for (var i = 0; i < 6; i++)
            text('h$i', i.isEven ? 'user' : 'assistant', para(i), i * 10),
        ],
        'total': 6,
        'hasMore': false,
        'offset': 0,
      };
    final histModel = FakeModel(histRpc);
    addTearDown(histModel.dispose);
    await tester.pumpWidget(
      wrap(
        HistorySessionScreen(
          model: histModel,
          session: const HistorySession(
            agent: 'claude',
            id: 'h-session',
            title: 'History',
            cwd: '/repo',
            branch: 'main',
            updatedAt: null,
            messages: 6,
            path: '/repo/transcript.jsonl',
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
    final histList = find.byType(ListView);
    expect(histList, findsOneWidget);
    final histBar = find.descendant(
      of: histList,
      matching: find.byType(CupertinoScrollbar),
    );
    expect(histBar, findsOneWidget);
    expect(MediaQuery.paddingOf(tester.element(histBar)), EdgeInsets.zero);

    // 2. ChatScreen
    final chatRpc = FakeRpc();
    final chatModel = FakeModel(chatRpc);
    addTearDown(chatModel.dispose);
    await tester.pumpWidget(wrap(ChatScreen(model: chatModel, tab: tab)));
    await tester.pump();
    chatRpc.tabs.add(tabsFrame('idle'));
    chatRpc.chat.add({
      'type': 'snapshot',
      'messages': [
        for (var i = 0; i < 6; i++)
          text('c$i', i.isEven ? 'user' : 'assistant', para(i), i * 10),
      ],
      'hasMore': false,
      'beforeOffset': 0,
    });
    await tester.pumpAndSettle();
    final chatList = find.byType(ListView);
    expect(chatList, findsOneWidget);
    final chatBar = find.descendant(
      of: chatList,
      matching: find.byType(CupertinoScrollbar),
    );
    expect(chatBar, findsOneWidget);
    expect(MediaQuery.paddingOf(tester.element(chatBar)), EdgeInsets.zero);

    // 3. DiscussionRoom
    final discRpc = DiscRpc();
    final discModel = DiscModel(discRpc);
    addTearDown(discModel.dispose);
    await tester.pumpWidget(
      wrap(
        DiscussionRoom(
          api: DiscussionApi(discModel),
          room: 'room',
          self: 'self',
        ),
      ),
    );
    await tester.pumpAndSettle();
    final roomLists = find.byWidgetPredicate(
      (w) => w is ListView && w.scrollDirection == Axis.vertical,
    );
    expect(roomLists, findsOneWidget);
    final roomBar = find.descendant(
      of: roomLists,
      matching: find.byType(CupertinoScrollbar),
    );
    expect(roomBar, findsOneWidget);
    expect(MediaQuery.paddingOf(tester.element(roomBar)), EdgeInsets.zero);
  });
}
