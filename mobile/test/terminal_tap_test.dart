import 'dart:convert';

import 'package:flterm/flterm.dart';
// ignore: implementation_imports
import 'package:flterm/src/rendering.dart' show measureCellMetrics;
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/terminal/keyboard_lift.dart';

Future<FocusNode> _pumpTerminal(
  WidgetTester tester,
  VoidCallback? onTap,
) async {
  final controller = TerminalController();
  addTearDown(controller.dispose);
  final focus = FocusNode();
  addTearDown(focus.dispose);
  await tester.pumpWidget(
    MaterialApp(
      home: Scaffold(
        body: TerminalView(
          controller: controller,
          focusNode: focus,
          onTap: onTap,
        ),
      ),
    ),
  );
  return focus;
}

void main() {
  testWidgets('没设 onTap 时轻点终端照常聚焦', (tester) async {
    final focus = await _pumpTerminal(tester, null);
    await tester.tap(find.byType(TerminalView));
    await tester.pump();
    expect(focus.hasFocus, isTrue);
  });

  testWidgets('设了 onTap 时轻点终端交给外层，不自己聚焦', (tester) async {
    var taps = 0;
    final focus = await _pumpTerminal(tester, () => taps++);
    await tester.tap(find.byType(TerminalView));
    await tester.pump();
    expect(taps, 1);
    expect(focus.hasFocus, isFalse);
  });

  testWidgets('键盘复制把终端选区交给外层', (tester) async {
    final controller = TerminalController();
    final focus = FocusNode();
    addTearDown(controller.dispose);
    addTearDown(focus.dispose);
    var copies = 0;
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: TerminalView(
            controller: controller,
            focusNode: focus,
            onCopy: () => copies++,
          ),
        ),
      ),
    );
    focus.requestFocus();
    await tester.pump();
    controller.write(utf8.encode('first\r\nsecond'));
    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 1, col: 5),
    );
    await tester.sendKeyDownEvent(LogicalKeyboardKey.metaLeft);
    await tester.sendKeyEvent(LogicalKeyboardKey.keyC);
    await tester.sendKeyUpEvent(LogicalKeyboardKey.metaLeft);
    expect(copies, 1);
  }, variant: const TargetPlatformVariant({TargetPlatform.iOS}));

  testWidgets('长按 OSC 8 续行取完整地址，纯文本仍可选中', (tester) async {
    final controller = TerminalController();
    addTearDown(controller.dispose);
    var opened = 0;
    final addresses = <String>[];
    final theme = TerminalTheme.dark();
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: TerminalView(
            padding: EdgeInsets.zero,
            controller: controller,
            theme: theme,
            linkSettings: LinkSettings(onActivate: (_) => opened++),
            onHyperlinkLongPress: addresses.add,
          ),
        ),
      ),
    );
    const address = 'https://example.com/%2f?x=1&y=2';
    controller.write(
      utf8.encode(
        '\x1b]8;;$address\x1b\\visible\r\nlabel\x1b]8;;\x1b\\\r\n'
        'https://example.com/partial',
      ),
    );
    await tester.pump();
    final metrics = measureCellMetrics(
      fontSize: theme.fontSize,
      fontFamily: theme.fontFamily,
      fontFamilyFallback: theme.fontFamilyFallback,
      devicePixelRatio: tester.view.devicePixelRatio,
    );
    Offset centerOfRow(int row) =>
        Offset(metrics.cellWidth / 2, metrics.cellHeight * (row + 0.5));
    await tester.longPressAt(centerOfRow(1));
    await tester.pump();
    expect(addresses, [address]);
    expect(opened, 0);
    expect(controller.hasSelection, isFalse);
    await tester.longPressAt(centerOfRow(2));
    await tester.pump();
    expect(addresses, [address]);
    expect(controller.hasSelection, isTrue);
  });

  test('键盘收着时不挪', () {
    expect(keyboardLift(contentBottom: 600, visible: 600, covered: 0), 0);
  });

  test('内容在键盘上面露得出来时不挪', () {
    // shell 刚开，提示符在第二行
    expect(keyboardLift(contentBottom: 40, visible: 300, covered: 300), 0);
  });

  test('只挪到内容底边露出来，再留一点空', () {
    expect(
      keyboardLift(contentBottom: 400, visible: 300, covered: 300, gap: 6),
      106,
    );
  });

  test('最多挪键盘盖住的高度', () {
    // 全屏程序（grok、备用屏幕）铺满整屏，终端底边贴着快捷键栏
    expect(keyboardLift(contentBottom: 600, visible: 300, covered: 300), 300);
  });

  testWidgets('终端点击无点号多段相对目录触发链接，非路径短语不误触', (tester) async {
    final controller = TerminalController();
    addTearDown(controller.dispose);
    final opened = <String>[];
    final theme = TerminalTheme.dark();
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: TerminalView(
            padding: EdgeInsets.zero,
            controller: controller,
            theme: theme,
            linkSettings: LinkSettings(onActivate: (l) => opened.add(l.text)),
          ),
        ),
      ),
    );
    controller.write(
      utf8.encode(
        'local/beadsnap-bg-candidates/backgrounds\r\nyes/no 2026/12/06',
      ),
    );
    await tester.pump();
    final metrics = measureCellMetrics(
      fontSize: theme.fontSize,
      fontFamily: theme.fontFamily,
      fontFamilyFallback: theme.fontFamilyFallback,
      devicePixelRatio: tester.view.devicePixelRatio,
    );
    await tester.tapAt(Offset(metrics.cellWidth * 2, metrics.cellHeight * 0.5));
    await tester.pump();
    expect(opened, ['local/beadsnap-bg-candidates/backgrounds']);

    await tester.tapAt(Offset(metrics.cellWidth * 2, metrics.cellHeight * 1.5));
    await tester.pump();
    expect(opened, ['local/beadsnap-bg-candidates/backgrounds']);
  });

  testWidgets('TerminalView 回报光标行并透出 onTapCell 格子坐标而不自行聚焦', (
    tester,
  ) async {
    final controller = TerminalController();
    final focus = FocusNode();
    addTearDown(controller.dispose);
    addTearDown(focus.dispose);
    final cursorRows = <int>[];
    final tapped = <Position>[];
    final theme = TerminalTheme.dark();
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: TerminalView(
            padding: EdgeInsets.zero,
            controller: controller,
            focusNode: focus,
            theme: theme,
            onCursorRow: cursorRows.add,
            onTapCell: tapped.add,
          ),
        ),
      ),
    );
    controller.write(utf8.encode('line0\r\nline1\r\nline2\r\nprompt> '));
    await tester.pump();
    await tester.pump();
    expect(cursorRows, isNotEmpty);
    expect(cursorRows.last, 3);

    final metrics = measureCellMetrics(
      fontSize: theme.fontSize,
      fontFamily: theme.fontFamily,
      fontFamilyFallback: theme.fontFamilyFallback,
      devicePixelRatio: tester.view.devicePixelRatio,
    );
    await tester.tapAt(
      Offset(metrics.cellWidth * 1.5, metrics.cellHeight * 3.5),
    );
    await tester.pump();
    expect(tapped, [const Position(row: 3, col: 1)]);
    expect(focus.hasFocus, isFalse);
  });
}
