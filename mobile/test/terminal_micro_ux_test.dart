import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/terminal/terminal_ghost_handle.dart';
import 'package:posse_mobile/terminal/terminal_micro_ux.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/workspace/models.dart';

Widget _wrap(Widget child) => MaterialApp(
  locale: const Locale('zh'),
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  theme: posseTheme(Brightness.dark),
  home: Scaffold(body: child),
);

void main() {
  group('decideTerminalTap 防误弹键盘热区决策', () {
    test('光标行 ±2 命中热区时总是拉起键盘', () {
      for (final row in [8, 9, 10, 11, 12]) {
        expect(
          decideTerminalTap(tapRow: row, anchorRow: 10, keyboardUp: false),
          TerminalTapDecision.showKeyboard,
        );
        expect(
          decideTerminalTap(tapRow: row, anchorRow: 10, keyboardUp: true),
          TerminalTapDecision.showKeyboard,
        );
      }
    });

    test('热区外点击：键盘收起时忽略，键盘弹起时收起；鼠标跟踪模式下不收起', () {
      expect(
        decideTerminalTap(tapRow: 2, anchorRow: 10, keyboardUp: false),
        TerminalTapDecision.ignore,
      );
      expect(
        decideTerminalTap(tapRow: 2, anchorRow: 10, keyboardUp: true),
        TerminalTapDecision.dismissKeyboard,
      );
      expect(
        decideTerminalTap(
          tapRow: 2,
          anchorRow: 10,
          keyboardUp: true,
          dismissOutsideWhenKeyboardUp: false,
        ),
        TerminalTapDecision.ignore,
      );
    });
  });

  group('resolveTerminalDock 方案 2 智能焦点伴生状态机', () {
    test('常驻草稿模式：空闲只显示单行草稿栏，按 ⌘ 可临时展开快捷键栏且不显示键盘开关', () {
      final idle = resolveTerminalDock(
        draftPinned: true,
        draftOpen: true,
        keyboardUp: false,
        terminalFocused: false,
        manualKeyBarOpen: false,
      );
      expect(idle.showDraft, isTrue);
      expect(idle.showKeyBar, isFalse);
      expect(idle.showExpandKeysInDraft, isTrue);
      expect(idle.showSwitchToDraft, isFalse);
      expect(idle.showKeyboardToggle, isFalse);

      final expanded = resolveTerminalDock(
        draftPinned: true,
        draftOpen: true,
        keyboardUp: false,
        terminalFocused: false,
        manualKeyBarOpen: true,
      );
      expect(expanded.showDraft, isTrue);
      expect(expanded.showKeyBar, isTrue);
      expect(expanded.showExpandKeysInDraft, isTrue);
      expect(expanded.showKeyboardToggle, isFalse);
    });

    test('常驻草稿模式：键盘弹起且焦点在终端时自动切为伴生快捷键栏并保留键盘收起键', () {
      final pty = resolveTerminalDock(
        draftPinned: true,
        draftOpen: true,
        keyboardUp: true,
        terminalFocused: true,
        manualKeyBarOpen: false,
      );
      expect(pty.showDraft, isFalse);
      expect(pty.showKeyBar, isTrue);
      expect(pty.showSwitchToDraft, isTrue);
      expect(pty.showExpandKeysInDraft, isFalse);
      expect(pty.showKeyboardToggle, isTrue);
    });

    test('折叠草稿模式：仅快捷键栏时显示键盘开关，展开临时草稿框时隐藏键盘开关', () {
      final legacy = resolveTerminalDock(
        draftPinned: false,
        draftOpen: false,
        keyboardUp: false,
        terminalFocused: false,
        manualKeyBarOpen: false,
      );
      expect(legacy.showDraft, isFalse);
      expect(legacy.showKeyBar, isTrue);
      expect(legacy.showSwitchToDraft, isFalse);
      expect(legacy.showExpandKeysInDraft, isFalse);
      expect(legacy.showKeyboardToggle, isTrue);

      final tempDraft = resolveTerminalDock(
        draftPinned: false,
        draftOpen: true,
        keyboardUp: true,
        terminalFocused: false,
        manualKeyBarOpen: false,
      );
      expect(tempDraft.showDraft, isTrue);
      expect(tempDraft.showKeyBar, isTrue);
      expect(tempDraft.showKeyboardToggle, isFalse);
    });
  });

  group('7 键上下文快捷键弧环与小幽灵手柄', () {
    test('所有 Agent 映射均为 7 键且中轴固定在索引 3 与 4，Claude 保留 ⚡ 插队键', () {
      for (final agent in [
        'claude',
        'codex',
        'antigravity',
        'grok',
        'opencode',
        null,
      ]) {
        final keys = radialShortcutsForAgent(agent);
        expect(keys.length, 7, reason: 'agent=$agent');
        expect(keys[3].isPrimaryAxis, isTrue, reason: 'agent=$agent');
        expect(keys[4].isPrimaryAxis, isTrue, reason: 'agent=$agent');
        expect(keys[4].bytes, const [0x03], reason: 'agent=$agent');
      }
      final claude = radialShortcutsForAgent('claude');
      expect(claude[2].keyLabel, '⚡');
      expect(claude[2].bytes, const [0x18, 0x13]);
    });

    test('hitTestRadialRing 中心与外圈安全区取消且准确命中全部 7 扇区', () {
      expect(
        hitTestRadialRing(
          delta: const Offset(-10, 8),
          count: 7,
          onRightEdge: true,
        ),
        -1,
      );
      expect(
        hitTestRadialRing(
          delta: const Offset(-260, 0),
          count: 7,
          onRightEdge: true,
        ),
        -1,
      );
      for (final rightEdge in [true, false]) {
        for (var i = 0; i < 7; i++) {
          final pos = radialKeyOffset(
            index: i,
            count: 7,
            onRightEdge: rightEdge,
          );
          expect(
            hitTestRadialRing(delta: pos, count: 7, onRightEdge: rightEdge),
            i,
          );
        }
      }
    });

    testWidgets('短按小幽灵展开 5 项专属轨（桌面仅保留小窗，长按直进全屏、断连置灰），纯 shell 自动隐藏看图', (
      tester,
    ) async {
      var switched = 0;
      var mediaOpened = 0;
      var pipTapped = 0;
      var fullLongPressed = 0;
      await tester.pumpWidget(
        _wrap(
          TerminalGhostHandle(
            agent: 'claude',
            showMedia: true,
            canAttach: true,
            bottomOffset: 80,
            rightOffset: 12,
            onSwitchSession: () => switched++,
            onDeskPip: () => pipTapped++,
            onDeskFullscreen: () => fullLongPressed++,
            onAttach: () {},
            onMedia: () => mediaOpened++,
            onGit: () {},
            onRadialKey: (_) {},
          ),
        ),
      );

      expect(find.byKey(const Key('terminal-ghost-bee')), findsOneWidget);
      expect(find.byKey(const Key('terminal-ghost-close')), findsNothing);

      await tester.tap(find.byKey(const Key('terminal-ghost-handle')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('terminal-ghost-close')), findsOneWidget);
      expect(find.byKey(const Key('terminal-ghost-bee')), findsNothing);
      expect(find.byKey(const Key('terminal-ghost-sessions')), findsOneWidget);
      expect(find.byKey(const Key('terminal-ghost-desk')), findsNothing);
      expect(find.byKey(const Key('terminal-ghost-desk-pip')), findsOneWidget);
      expect(find.byKey(const Key('terminal-ghost-attach')), findsOneWidget);
      expect(find.byKey(const Key('terminal-ghost-media')), findsOneWidget);
      expect(find.byKey(const Key('terminal-ghost-git')), findsOneWidget);

      await tester.tap(find.byKey(const Key('terminal-ghost-desk-pip')));
      await tester.pump();
      expect(pipTapped, 1);

      await tester.tap(find.byKey(const Key('terminal-ghost-handle')));
      await tester.pump();
      await tester.longPress(find.byKey(const Key('terminal-ghost-desk-pip')));
      await tester.pump();
      expect(fullLongPressed, 1);

      await tester.tap(find.byKey(const Key('terminal-ghost-handle')));
      await tester.pump();
      await tester.tap(find.byKey(const Key('terminal-ghost-media')));
      await tester.pump();
      expect(mediaOpened, 1);
      expect(find.byKey(const Key('terminal-ghost-sessions')), findsNothing);

      // 纯 shell（showMedia == false）隐藏看图项；断连时桌面小窗保留原位置灰不响应
      await tester.pumpWidget(
        _wrap(
          TerminalGhostHandle(
            agent: null,
            showMedia: false,
            canAttach: true,
            bottomOffset: 80,
            rightOffset: 12,
            onSwitchSession: () => switched++,
            onDeskPip: null,
            onDeskFullscreen: null,
            onAttach: () {},
            onMedia: () => mediaOpened++,
            onGit: () {},
            onRadialKey: (_) {},
          ),
        ),
      );
      await tester.tap(find.byKey(const Key('terminal-ghost-handle')));
      await tester.pump();
      expect(find.byKey(const Key('terminal-ghost-media')), findsNothing);
      expect(find.byKey(const Key('terminal-ghost-desk-pip')), findsOneWidget);
      await tester.tap(find.byKey(const Key('terminal-ghost-desk-pip')));
      await tester.pump();
      expect(pipTapped, 1);
      await tester.tap(find.byKey(const Key('terminal-ghost-sessions')));
      await tester.pump();
      expect(switched, 1);
    });

    testWidgets('按住小幽灵拖入弧环扇区松手发键（含底部 clamp 校准），拖回中心取消，220ms 轻点仍展轨', (
      tester,
    ) async {
      final sent = <RadialShortcutKey>[];
      await tester.pumpWidget(
        _wrap(
          TerminalGhostHandle(
            agent: 'claude',
            showMedia: true,
            canAttach: true,
            // 贴近底部的真实位置，触发圆心向上 clamp，验证绘制节点与命中圆心完全对齐
            bottomOffset: 90,
            rightOffset: 16,
            onSwitchSession: () {},
            onDeskPip: () {},
            onAttach: () {},
            onMedia: () {},
            onGit: () {},
            onRadialKey: sent.add,
          ),
        ),
      );

      final handleCenter = tester.getCenter(
        find.byKey(const Key('terminal-ghost-handle')),
      );

      // 0. 220ms 真机轻点节奏仍按短按打开 5 项专属轨
      final tapGesture = await tester.startGesture(handleCenter);
      await tester.pump(const Duration(milliseconds: 220));
      await tapGesture.up();
      await tester.pump();
      expect(find.byKey(const Key('terminal-ghost-sessions')), findsOneWidget);
      await tester.tap(find.byKey(const Key('terminal-ghost-scrim')));
      await tester.pump();
      expect(find.byKey(const Key('terminal-ghost-sessions')), findsNothing);

      // 1. 按住 340ms 展开弧环，直接拖到视觉渲染的第 4 颗键（^C）中心松手，应准确发出 ^C
      final gesture1 = await tester.startGesture(handleCenter);
      await tester.pump(const Duration(milliseconds: 340));
      expect(find.byKey(const Key('terminal-radial-overlay')), findsOneWidget);
      final key4Center = tester.getCenter(
        find.byKey(const Key('terminal-radial-key-4')),
      );
      await gesture1.moveTo(key4Center);
      await tester.pump();
      await gesture1.up();
      await tester.pump();
      expect(sent.length, 1);
      expect(sent.single.keyLabel, '^C');
      expect(sent.single.bytes, const [0x03]);
      expect(find.byKey(const Key('terminal-radial-overlay')), findsNothing);

      // 2. 按住展开并拖到第 3 颗后再滑回圆心取消区内松手：不发送任何按键
      final gesture2 = await tester.startGesture(handleCenter);
      await tester.pump(const Duration(milliseconds: 340));
      final key3Center = tester.getCenter(
        find.byKey(const Key('terminal-radial-key-3')),
      );
      final cancelCenter = tester.getCenter(find.text('滑回取消'));
      await gesture2.moveTo(key3Center);
      await tester.pump();
      await gesture2.moveTo(cancelCenter);
      await tester.pump();
      await gesture2.up();
      await tester.pump();
      expect(sent.length, 1);
    });

    test('resolveGhostBottomOffset 常规视口抬离底栏避开输入区，矮视口按比例收敛', () {
      // 常规竖屏（无键盘，可见区 600pt）：抬高 88pt 刚好越过底部 CLI 输入框与状态栏
      expect(
        resolveGhostBottomOffset(dockTop: 130, visibleHeight: 600),
        130 + ghostHandleDefaultAboveDock,
      );
      // 弹键盘/小屏（可见区 280pt）：按比例收敛并保持距离顶部至少 24pt
      final keyboardOffset = resolveGhostBottomOffset(
        dockTop: 320,
        visibleHeight: 280,
      );
      final above = keyboardOffset - 320;
      expect(above, greaterThan(60));
      expect(above, lessThan(ghostHandleDefaultAboveDock));
      expect(280 - above - 40, greaterThanOrEqualTo(24));

      // 极矮横屏视口：visibleHeight < 56pt 时收敛下限不顶出 body 顶部
      expect(resolveGhostBottomOffset(dockTop: 200, visibleHeight: 60), 216);
      expect(resolveGhostBottomOffset(dockTop: 200, visibleHeight: 48), 208);
      expect(resolveGhostBottomOffset(dockTop: 200, visibleHeight: 0), 200);
    });
  });

  group('TerminalCursorAnchorTracker 跨全 Agent 锚点根本解', () {
    testWidgets('Codex / Antigravity / Claude 工作态完全免疫画笔光标乱跳与持久隐藏，并随内容底边同步移动', (
      tester,
    ) async {
      final emitted = <int>[];
      final tracker = TerminalCursorAnchorTracker(onAnchorRow: emitted.add);
      addTearDown(tracker.dispose);

      // 1. 空闲态：总内容 29 行（lastInkRow=28），输入框光标在 26 行（自动学到 offsetFromBottom=2）
      tracker.updateMode(agent: 'codex', working: false);
      tracker.updateContentRows(29);
      tracker.updateCursor(26, cursorVisible: true);
      expect(tracker.anchorRow, 26);
      expect(tracker.offsetFromBottom, 2);

      // 2. 进入 Working 态（Codex / agy 刷 Working 流光动画、Claude/agy 持续隐藏光标）：
      tracker.updateMode(agent: 'codex', working: true);
      tracker.updateCursor(24, cursorVisible: true);
      await tester.pump(const Duration(milliseconds: 500));
      tracker.updateCursor(28, cursorVisible: false);
      await tester.pump(const Duration(milliseconds: 500));
      // 模拟 agy 流式输出时最后画笔停在思考区（18）且 cursorVisible=true：
      tracker.updateCursor(18, cursorVisible: true);
      await tester.pump(const Duration(seconds: 1));
      expect(tracker.anchorRow, 26);

      // 3. Working 期间流式输出把总内容从 29 行涨到 35 行（lastInkRow=34，输入框随底边下移到 32 行）：
      tracker.updateContentRows(35);
      expect(tracker.anchorRow, 32);
      // 后台任务结束合并掉 1 行（35 -> 34，lastInkRow=33），同帧跟着上移 1 行到 31：
      tracker.updateContentRows(34);
      expect(tracker.anchorRow, 31);

      // 4. 退出 Working 时绝不把工作期残留的脏画笔 row=18 重放出来跳位：
      tracker.updateMode(agent: 'codex', working: false);
      await tester.pump(const Duration(milliseconds: 400));
      expect(tracker.anchorRow, 31);

      // 5. 退出 Working 后收到真实无光标确认卡（持续隐藏 >= 280ms）：回退末行 33
      tracker.updateCursor(33, cursorVisible: false);
      await tester.pump(const Duration(milliseconds: 250));
      expect(tracker.anchorRow, 31);
      await tester.pump(const Duration(milliseconds: 40));
      expect(tracker.anchorRow, 33);
    });

    testWidgets('进页即处于 Working 态时使用安全默认偏移，流式增长打断过期校准，稳定后自动校准', (
      tester,
    ) async {
      final emitted = <int>[];
      final tracker = TerminalCursorAnchorTracker(onAnchorRow: emitted.add);
      addTearDown(tracker.dispose);

      // 打开一个已经在 Working 的 Codex 会话（状态栏折成 3 行，输入框在 lastInkRow - 3）
      tracker.updateMode(agent: 'codex', working: true);
      tracker.updateContentRows(30); // lastInkRow = 29
      expect(tracker.anchorRow, 27);

      // 光标停在 26（candidateOffset=3），但 100ms 后内容增长到 32 行打断定时器：不得固化过期偏移
      tracker.updateCursor(26, cursorVisible: true);
      await tester.pump(const Duration(milliseconds: 100));
      tracker.updateContentRows(32); // lastInkRow = 31，按默认 offset=2 落到 29
      await tester.pump(const Duration(milliseconds: 200));
      expect(tracker.offsetFromBottom, 2);
      expect(tracker.anchorRow, 29);

      // 内容稳定在 32 行，真实输入框位于 28 行（距底 3 行）且稳定停留满 180ms：自动学到 offset=3 并校准
      tracker.updateCursor(28, cursorVisible: true);
      await tester.pump(const Duration(milliseconds: 200));
      expect(tracker.offsetFromBottom, 3);
      expect(tracker.anchorRow, 28);

      // 校准后再次重绘闪到 24 行或隐藏，完全免疫不再抖动
      tracker.updateCursor(24, cursorVisible: true);
      await tester.pump(const Duration(milliseconds: 500));
      expect(tracker.anchorRow, 28);
    });

    testWidgets('Shell 切到 Agent 与多行输入发送后不沿用过时偏移', (tester) async {
      final emitted = <int>[];
      final tracker = TerminalCursorAnchorTracker(onAnchorRow: emitted.add);
      addTearDown(tracker.dispose);

      // 普通 Shell 运行后（offset=0），在同终端里启动 claude 进入 Working：
      // Shell 阶段不得固化 offset=0，必须回退 Agent 默认安全偏移 2
      tracker.updateMode(agent: null, working: false);
      tracker.updateContentRows(20);
      tracker.updateCursor(19, cursorVisible: true);
      expect(tracker.anchorRow, 19);

      tracker.updateMode(agent: 'claude', working: true);
      expect(tracker.offsetFromBottom, 2);
      expect(tracker.anchorRow, 17);

      // Idle 态多行输入框编辑首行学到 offset=5，发送进入 Working 后自动放弃多行偏移回退安全默认 2
      tracker.updateMode(agent: 'claude', working: false);
      tracker.updateContentRows(30);
      tracker.updateCursor(24, cursorVisible: true);
      await tester.pump(const Duration(milliseconds: 150));
      expect(tracker.offsetFromBottom, 5);

      tracker.updateMode(agent: 'claude', working: true);
      expect(tracker.offsetFromBottom, 2);
      expect(tracker.anchorRow, 27);
    });

    testWidgets('普通 Shell 过滤偶发重绘闪烁，保留真实换行与 dispose 清理', (tester) async {
      final emitted = <int>[];
      final tracker = TerminalCursorAnchorTracker(onAnchorRow: emitted.add);
      addTearDown(tracker.dispose);

      tracker.updateMode(agent: null, working: false);
      tracker.updateContentRows(10);
      tracker.updateCursor(9, cursorVisible: false);
      expect(emitted, [9]);
      tracker.updateCursor(8, cursorVisible: true);
      expect(emitted, [9, 8]);

      // 短暂借道 < 120ms 被吞掉
      tracker.updateCursor(5, cursorVisible: true);
      await tester.pump(const Duration(milliseconds: 80));
      tracker.updateCursor(8, cursorVisible: true);
      await tester.pump(const Duration(milliseconds: 200));
      expect(emitted, [9, 8]);

      // 真实换行稳定满 120ms 更新
      tracker.updateCursor(9, cursorVisible: true);
      await tester.pump(const Duration(milliseconds: 130));
      expect(emitted, [9, 8, 9]);

      // dispose 取消待提交计时器
      tracker.updateCursor(4, cursorVisible: true);
      tracker.dispose();
      await tester.pump(const Duration(milliseconds: 200));
      expect(emitted, [9, 8, 9]);
    });
  });

  testWidgets('切会话底部面板延伸至底部安全区并保留列表末尾安全间距', (tester) async {
    tester.view.devicePixelRatio = 1;
    tester.view.physicalSize = const Size(390, 844);
    tester.view.viewPadding = const FakeViewPadding(top: 47, bottom: 34);
    tester.view.padding = const FakeViewPadding(top: 47, bottom: 34);
    addTearDown(tester.view.reset);

    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    addTearDown(model.dispose);

    const wt = WorktreeRow(
      id: 'wt_1',
      repo: 'posse',
      name: 'main',
      path: '/tmp/posse',
      branch: 'main',
      live: 12,
      isMain: true,
    );
    final tabs = [
      for (var i = 0; i < 12; i++)
        SessionTab(
          terminalId: 't_$i',
          worktreeId: wt.id,
          title: 'Session $i',
          agent: 'claude',
          state: 'working',
        ),
    ];
    model.worktrees = const [wt];
    model.tabs = {wt.id: tabs};

    SessionTab? selected;
    await tester.pumpWidget(
      _wrap(
        Builder(
          builder: (context) => Center(
            child: TextButton(
              onPressed: () => showTerminalSessionSwitcherSheet(
                context,
                model: model,
                current: tabs.first,
                onSelect: (tab) => selected = tab,
              ),
              child: const Text('open'),
            ),
          ),
        ),
      ),
    );

    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    final listFinder = find.byKey(const Key('terminal-session-switcher-list'));
    expect(listFinder, findsOneWidget);
    // 列表滚动视口须贴齐屏幕最底边（844），不被外层 SafeArea/Padding 截断在安全区上方
    expect(tester.getRect(listFinder).bottom, closeTo(844, 0.5));

    final listView = tester.widget<ListView>(listFinder);
    final pad = listView.padding! as EdgeInsets;
    expect(pad.bottom, closeTo(34 + 16, 0.5));
    expect(pad.left, closeTo(16, 0.5));
    expect(pad.right, closeTo(16, 0.5));

    // 点击其他会话触发回调并收起弹框
    await tester.tap(find.text('Session 1'));
    await tester.pumpAndSettle();
    expect(selected?.terminalId, 't_1');
  });
}
