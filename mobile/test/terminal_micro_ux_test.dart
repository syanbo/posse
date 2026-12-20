import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/terminal/inline_action_pill.dart';
import 'package:posse_mobile/terminal/terminal_ghost_handle.dart';
import 'package:posse_mobile/terminal/terminal_micro_ux.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';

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
    test('常驻草稿模式：空闲只显示单行草稿栏，按 ⌘ 可临时展开快捷键栏', () {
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
    });

    test('常驻草稿模式：键盘弹起且焦点在终端时自动切为伴生快捷键栏', () {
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
    });

    test('折叠草稿模式：保持原有快捷键栏常驻、草稿按需展开行为', () {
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
    });
  });

  group('InlineActionPill 逻辑与组件', () {
    test('resolveInlineActionKind 与 shouldShowInlineAction', () {
      expect(
        resolveInlineActionKind(
          agentState: AgentState.working,
          typingActive: false,
        ),
        InlineActionKind.esc,
      );
      expect(
        resolveInlineActionKind(
          agentState: AgentState.idle,
          typingActive: true,
        ),
        InlineActionKind.esc,
      );
      expect(
        resolveInlineActionKind(
          agentState: AgentState.idle,
          typingActive: false,
        ),
        InlineActionKind.enter,
      );

      expect(
        shouldShowInlineAction(
          keyboardUp: false,
          agentState: AgentState.idle,
          ended: false,
          hasSelection: false,
        ),
        isTrue,
      );
      expect(
        shouldShowInlineAction(
          keyboardUp: true,
          agentState: AgentState.idle,
          ended: false,
          hasSelection: false,
        ),
        isFalse,
      );
      expect(
        shouldShowInlineAction(
          keyboardUp: true,
          agentState: AgentState.working,
          ended: false,
          hasSelection: false,
        ),
        isTrue,
      );
      expect(
        shouldShowInlineAction(
          keyboardUp: false,
          agentState: AgentState.working,
          ended: false,
          hasSelection: true,
        ),
        isFalse,
      );
      expect(
        shouldShowInlineAction(
          keyboardUp: false,
          agentState: AgentState.idle,
          ended: false,
          hasSelection: false,
          painted: false,
        ),
        isFalse,
      );
      expect(
        shouldShowInlineAction(
          keyboardUp: false,
          agentState: AgentState.idle,
          ended: false,
          hasSelection: false,
          atBottom: false,
        ),
        isFalse,
      );
    });

    testWidgets('点击 Esc / Enter 微按钮触发回调，隐藏态不响应点击', (tester) async {
      var taps = 0;
      await tester.pumpWidget(
        _wrap(
          Stack(
            children: [
              InlineActionPill(
                kind: InlineActionKind.esc,
                visible: true,
                top: 40,
                right: 20,
                onPressed: () => taps++,
              ),
            ],
          ),
        ),
      );
      expect(find.text('Esc ⎋'), findsOneWidget);
      await tester.tap(find.byKey(const Key('terminal-inline-action-pill')));
      await tester.pump();
      expect(taps, 1);

      await tester.pumpWidget(
        _wrap(
          Stack(
            children: [
              InlineActionPill(
                kind: InlineActionKind.enter,
                visible: false,
                top: 40,
                right: 20,
                onPressed: () => taps++,
              ),
            ],
          ),
        ),
      );
      expect(find.text('Enter ↵'), findsOneWidget);
      await tester.tap(
        find.byKey(const Key('terminal-inline-action-pill')),
        warnIfMissed: false,
      );
      await tester.pump();
      expect(taps, 1);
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

    testWidgets('短按小幽灵展开 5 项专属轨，纯 shell 自动隐藏看图', (tester) async {
      var switched = 0;
      var mediaOpened = 0;
      await tester.pumpWidget(
        _wrap(
          TerminalGhostHandle(
            agent: 'claude',
            showMedia: true,
            canAttach: true,
            bottomOffset: 80,
            rightOffset: 12,
            onSwitchSession: () => switched++,
            onDesk: () {},
            onAttach: () {},
            onMedia: () => mediaOpened++,
            onGit: () {},
            onRadialKey: (_) {},
          ),
        ),
      );

      await tester.tap(find.byKey(const Key('terminal-ghost-handle')));
      await tester.pump();
      expect(find.byKey(const Key('terminal-ghost-sessions')), findsOneWidget);
      expect(find.byKey(const Key('terminal-ghost-desk')), findsOneWidget);
      expect(find.byKey(const Key('terminal-ghost-attach')), findsOneWidget);
      expect(find.byKey(const Key('terminal-ghost-media')), findsOneWidget);
      expect(find.byKey(const Key('terminal-ghost-git')), findsOneWidget);

      await tester.tap(find.byKey(const Key('terminal-ghost-media')));
      await tester.pump();
      expect(mediaOpened, 1);
      expect(find.byKey(const Key('terminal-ghost-sessions')), findsNothing);

      // 纯 shell（showMedia == false）隐藏看图项
      await tester.pumpWidget(
        _wrap(
          TerminalGhostHandle(
            agent: null,
            showMedia: false,
            canAttach: true,
            bottomOffset: 80,
            rightOffset: 12,
            onSwitchSession: () => switched++,
            onDesk: () {},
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
            onDesk: () {},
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
      // 常规竖屏（无键盘，可见区 600pt）：抬高 148pt 越过底部 CLI 输入框与行尾按钮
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
}
