import 'dart:convert';

import 'package:flterm/flterm.dart' hide Key;
// ignore: implementation_imports
import 'package:flterm/src/foundation/posse_selection.dart';
// ignore: implementation_imports
import 'package:flterm/src/rendering.dart' show measureCellMetrics;
// ignore: implementation_imports
import 'package:flterm/src/widgets/terminal_controller_impl.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/terminal/selection_chrome.dart';
import 'package:posse_mobile/ui/theme.dart';

void main() {
  testWidgets('拖一端把手拉长选区，点空白取消', (tester) async {
    final controller = TerminalController();
    addTearDown(controller.dispose);
    await tester.pumpWidget(_board(controller));
    await tester.pump();
    controller.write(utf8.encode('hello world\r\n'));
    await tester.pump();

    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 0, col: 4),
      pointTag: .viewport,
    );
    await tester.pump();
    expect(controller.selectedText().trim(), 'hello');
    expect(find.text('复制'), findsOneWidget);
    expect(find.text('全选'), findsOneWidget);
    expect(find.byKey(const Key('selection-handle-start')), findsOneWidget);
    expect(find.byKey(const Key('selection-handle-end')), findsOneWidget);

    final before = controller.selectedText().trim();
    await tester.drag(
      find.byKey(const Key('selection-handle-end')),
      const Offset(90, 0),
    );
    await tester.pump();
    final after = controller.selectedText().trim();
    expect(after.startsWith(before), isTrue);
    expect(after.length, greaterThan(before.length));
    expect(controller.selectionEnds!.startCol, 0);

    await tester.tapAt(const Offset(30, 220));
    await tester.pump();
    expect(controller.hasSelection, isFalse);
    expect(find.text('复制'), findsNothing);
  });

  testWidgets('选区浮条首位显示填入输入框，点击填入并清掉选区', (tester) async {
    final controller = TerminalController();
    addTearDown(controller.dispose);
    final inserted = <String>[];
    await tester.pumpWidget(_board(controller, onInsert: inserted.add));
    await tester.pump();
    controller.write(utf8.encode('hello world\r\n'));
    await tester.pump();

    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 0, col: 4),
      pointTag: .viewport,
    );
    await tester.pump();

    final insertFinder = find.text('填入输入框');
    final copyFinder = find.text('复制');
    final selectAllFinder = find.text('全选');
    expect(insertFinder, findsOneWidget);
    expect(copyFinder, findsOneWidget);
    expect(selectAllFinder, findsOneWidget);
    // 顺序：填入输入框 -> 复制 -> 全选
    expect(
      tester.getTopLeft(insertFinder).dx,
      lessThan(tester.getTopLeft(copyFinder).dx),
    );
    expect(
      tester.getTopLeft(copyFinder).dx,
      lessThan(tester.getTopLeft(selectAllFinder).dx),
    );

    await tester.tap(insertFinder);
    await tester.pump();
    expect(inserted, ['hello']);
    expect(controller.hasSelection, isFalse);
  });

  testWidgets('长按选出一个词，全选再扩大', (tester) async {
    final controller = TerminalController();
    addTearDown(controller.dispose);
    await tester.pumpWidget(_board(controller));
    controller.write(utf8.encode('hello world\r\n'));
    await tester.pump();
    await tester.pump();

    final gesture = await tester.startGesture(const Offset(24, 8));
    await tester.pump(const Duration(milliseconds: 600));
    await gesture.up();
    await tester.pump();

    final word = controller.selectedText().trim();
    expect(word, isNotEmpty);
    expect(word.contains('\n'), isFalse);
    expect(find.text('复制'), findsOneWidget);

    await tester.tap(find.text('全选'));
    await tester.pump();
    expect(controller.selectedText().contains('hello world'), isTrue);
    expect(controller.selectedText().trim().length, greaterThan(word.length));
  });

  testWidgets('全选只扩到空行隔开的这一段', (tester) async {
    final controller = TerminalController();
    addTearDown(controller.dispose);
    await tester.pumpWidget(_board(controller));
    await tester.pump();
    controller.write(utf8.encode('alpha beta\r\nsecond line\r\n\r\ngamma\r\n'));
    await tester.pump();

    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 0, col: 4),
      pointTag: .viewport,
    );
    await tester.pump();
    await tester.tap(find.text('全选'));
    await tester.pump();

    final text = controller.selectedText();
    expect(text.contains('alpha beta'), isTrue);
    expect(text.contains('second line'), isTrue);
    expect(text.contains('gamma'), isFalse);
  });

  testWidgets('宽字符不会只选中半个', (tester) async {
    final controller = TerminalController();
    addTearDown(controller.dispose);
    await tester.pumpWidget(_board(controller));
    await tester.pump();
    controller.write(utf8.encode('A你B\r\n'));
    await tester.pump();

    controller.selectRange(
      start: const Position(row: 0, col: 2),
      end: const Position(row: 0, col: 2),
      pointTag: .viewport,
    );
    expect(controller.selectionEnds!.startCol, 1);
    expect(controller.selectionEnds!.endCol, 2);
    expect(controller.selectedText().trim(), '你');

    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 0, col: 1),
      pointTag: .viewport,
    );
    expect(controller.selectionEnds!.startCol, 0);
    expect(controller.selectionEnds!.endCol, 2);
    expect(controller.selectedText().trim(), 'A你');
  });

  testWidgets('回滚时钉住的那一端还在原来的字上', (tester) async {
    final controller = TerminalController();
    addTearDown(controller.dispose);
    await tester.pumpWidget(_board(controller, height: 120));
    await tester.pump();
    final lines = List.generate(30, (i) => 'line $i');
    controller.write(utf8.encode('${lines.join('\r\n')}\r\n'));
    await tester.pump();

    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 0, col: 3),
      pointTag: .viewport,
    );
    final pinned = controller.selectionEnds!.screenStart;
    final row = controller.selectionEnds!.startRow;
    controller.nudgeViewport(-1);
    await tester.pump();
    expect(controller.selectionEnds!.screenStart, pinned);
    expect(controller.selectionEnds!.startRow, isNot(row));
  });

  testWidgets('选区两端都滚出屏幕时复制按钮还在', (tester) async {
    final controller = TerminalController();
    addTearDown(controller.dispose);
    await tester.pumpWidget(_board(controller, height: 120));
    await tester.pump();
    final lines = List.generate(30, (i) => 'line $i');
    controller.write(utf8.encode('${lines.join('\r\n')}\r\n'));
    await tester.pump();

    controller.selectRange(
      start: const Position(row: 2, col: 0),
      end: const Position(row: 2, col: 3),
      pointTag: .viewport,
    );
    await tester.pump();
    await tester.tap(find.text('全选'));
    await tester.pump();
    expect(controller.selectedText().contains('line 0'), isTrue);
    expect(controller.selectionEnds, isNull);
    expect(find.text('复制'), findsOneWidget);
    expect(find.byKey(const Key('selection-handle-start')), findsNothing);

    controller.clearSelection();
    await tester.pump();
    expect(find.text('复制'), findsNothing);
  });

  testWidgets('普通复制预览 xcrun 命令并用空格拼接', (tester) async {
    final controller = TerminalControllerImpl(scheduleCompressionIdle: (_) {});
    addTearDown(controller.dispose);
    final copied = _recordClipboard(tester);
    const wrapped =
        'xcrun notarytool\n'
        '  store-credentials posse --team-id\n'
        '  QKSM9Z4U85';
    const command =
        'xcrun notarytool store-credentials posse --team-id QKSM9Z4U85';
    await tester.pumpWidget(_board(controller, width: 560));
    await tester.pump();
    controller.write(utf8.encode(wrapped.replaceAll('\n', '\r\n')));
    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 2, col: 11),
      pointTag: .viewport,
    );
    expect(controller.selectedText(), wrapped);
    await tester.pump();

    await tester.tap(find.text('复制'));
    await tester.pumpAndSettle();
    expect(find.text(command), findsOneWidget);
    expect(find.byType(ChoiceChip), findsNWidgets(2));
    expect(copied, isEmpty);
    await tester.tap(_inCopyDialog('复制'));
    await tester.pumpAndSettle();
    expect(copied, [command]);
  });

  testWidgets('同缩进的命令路径仍用空格分开', (tester) async {
    final controller = TerminalControllerImpl(scheduleCompressionIdle: (_) {});
    addTearDown(controller.dispose);
    final copied = _recordClipboard(tester);
    const first = '  sudo du -sh /.Spotlight-V100';
    const last = '  /.DocumentRevisions-V100 /.fseventsd';
    final command = '${first.trim()} ${last.trim()}';
    await tester.pumpWidget(_board(controller, width: 640));
    await tester.pump();
    controller.write(utf8.encode('$first\r\n$last'));
    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 1, col: last.length - 1),
      pointTag: .viewport,
    );
    await tester.pump();
    await tester.tap(find.text('复制'));
    await tester.pumpAndSettle();
    expect(find.text(command), findsOneWidget);
    expect(find.byType(ChoiceChip), findsNWidgets(2));
    await tester.tap(_inCopyDialog('复制'));
    await tester.pumpAndSettle();
    expect(copied, [command]);
  });

  testWidgets('普通复制预览断行链接，可取消或切换到原样复制', (tester) async {
    final controller = TerminalControllerImpl(scheduleCompressionIdle: (_) {});
    addTearDown(controller.dispose);
    final copied = _recordClipboard(tester);
    const wrapped = 'https://example.com/lo  \n  ng?x=1&y=2';
    await tester.pumpWidget(_board(controller));
    await tester.pump();
    controller.write(utf8.encode(wrapped.replaceAll('\n', '\r\n')));
    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 1, col: 11),
      pointTag: .viewport,
    );
    await tester.pump();
    await tester.tap(find.text('复制'));
    await tester.pumpAndSettle();
    expect(find.text('https://example.com/long?x=1&y=2'), findsOneWidget);
    expect(find.text('不加空格拼接'), findsOneWidget);
    await tester.tap(_inCopyDialog('取消'));
    await tester.pumpAndSettle();
    expect(controller.hasSelection, isTrue);
    expect(copied, isEmpty);

    await tester.tap(find.text('复制'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('保留换行'));
    await tester.pumpAndSettle();
    const trimmed = 'https://example.com/lo\n  ng?x=1&y=2';
    expect(_inCopyDialog(trimmed), findsOneWidget);
    await tester.tap(_inCopyDialog('复制'));
    await tester.pumpAndSettle();
    expect(copied, [trimmed]);
  });

  testWidgets('普通复制默认保留多行代码和命令续行符', (tester) async {
    final controller = TerminalControllerImpl(scheduleCompressionIdle: (_) {});
    addTearDown(controller.dispose);
    final copied = _recordClipboard(tester);
    const code = 'git log --oneline \\\n    --all';
    await tester.pumpWidget(_board(controller));
    await tester.pump();
    controller.write(utf8.encode(code.replaceAll('\n', '\r\n')));
    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 1, col: 8),
      pointTag: .viewport,
    );
    await tester.pump();
    await tester.tap(find.text('复制'));
    await tester.pumpAndSettle();
    expect(_inCopyDialog(code), findsOneWidget);
    await tester.tap(_inCopyDialog('复制'));
    await tester.pumpAndSettle();
    expect(copied, [code]);
  });

  testWidgets('跨软换行的链接复制成原本的一行', (tester) async {
    var cols = 0;
    final controller = TerminalController()
      ..onResize = (width, _) => cols = width;
    addTearDown(controller.dispose);
    await tester.pumpWidget(_board(controller));
    await tester.pump();
    final url =
        'https://example.com/${List.filled(3, 'very-long-path/').join()}';
    expect(url.length, greaterThan(cols));
    controller.write(utf8.encode(url));
    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: Position(
        row: (url.length - 1) ~/ cols,
        col: (url.length - 1) % cols,
      ),
      pointTag: .viewport,
    );
    await tester.pump();
    expect(controller.selectedText(), url);
    final copied = _recordClipboard(tester);
    await tester.tap(find.text('复制'));
    await tester.pump();
    expect(find.byType(AlertDialog), findsNothing);
    expect(copied, [url]);
  });

  testWidgets('选到末尾空行时直接复制', (tester) async {
    final controller = TerminalController();
    addTearDown(controller.dispose);
    await tester.pumpWidget(_board(controller));
    await tester.pump();
    controller.write(utf8.encode('only this line\r\n\r\n'));
    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 1, col: 4),
      pointTag: .viewport,
    );
    await tester.pump();
    expect(find.text('复制'), findsOneWidget);
    final copied = _recordClipboard(tester);
    await tester.tap(find.text('复制'));
    await tester.pump();
    expect(find.byType(AlertDialog), findsNothing);
    expect(copied, ['only this line']);
  });

  testWidgets('多行缩进折行命令剥离公共左边距与行尾空白', (tester) async {
    final controller = TerminalControllerImpl(scheduleCompressionIdle: (_) {});
    addTearDown(controller.dispose);
    final copied = _recordClipboard(tester);
    const out =
        '      ssh -t host "echo a"   \r\n'
        '      >> /etc/hosts | grep -iE  \r\n'
        '      "HTTP/|REMOTE"';
    await tester.pumpWidget(_board(controller, width: 640));
    await tester.pump();
    controller.write(utf8.encode(out));

    // 从第 1 行 ssh（col 6）拖选到第 3 行末尾，且验证倒拖结果一致。
    controller.selectRange(
      start: const Position(row: 0, col: 6),
      end: const Position(row: 2, col: 19),
      pointTag: .viewport,
    );
    const expected =
        'ssh -t host "echo a"\n>> /etc/hosts | grep -iE\n"HTTP/|REMOTE"';
    expect(controller.selectedText(), expected);

    // 倒拖（右下到左上）结果一致。
    controller.selectRange(
      start: const Position(row: 2, col: 19),
      end: const Position(row: 0, col: 6),
      pointTag: .viewport,
    );
    expect(controller.selectedText(), expected);

    // 起手稍微偏左落入缩进空白（col 2）也能干净剥离，且首行浮条左右边界均收紧到有效文字范围。
    controller.selectRange(
      start: const Position(row: 0, col: 2),
      end: const Position(row: 2, col: 19),
      pointTag: .viewport,
    );
    expect(controller.selectedText(), expected);
    expect(controller.selectionAnchor!.leftCol, 6);
    expect(controller.selectionAnchor!.rightCol, 25);
    await tester.pump();

    // 弹窗默认推荐“用空格拼接”为单行命令，切换到“保留换行”仍无左右多余空格。
    const joined =
        'ssh -t host "echo a" >> /etc/hosts | grep -iE "HTTP/|REMOTE"';
    await tester.tap(find.text('复制'));
    await tester.pumpAndSettle();
    expect(_inCopyDialog(joined), findsOneWidget);
    await tester.tap(find.text('保留换行'));
    await tester.pumpAndSettle();
    expect(_inCopyDialog(expected), findsOneWidget);
    await tester.tap(_inCopyDialog('复制'));
    await tester.pumpAndSettle();
    expect(copied, [expected]);

    // 从首行文字右侧空白起拖跨行时，首行锚点收紧为单格而非拖到整行末尾。
    controller.selectRange(
      start: const Position(row: 0, col: 28),
      end: const Position(row: 1, col: 15),
      pointTag: .viewport,
    );
    expect(controller.selectionAnchor!.leftCol, 28);
    expect(controller.selectionAnchor!.rightCol, 28);
  });

  testWidgets('代码块保留内部相对缩进，单行与矩形选区不误剥空格', (tester) async {
    final controller = TerminalControllerImpl(scheduleCompressionIdle: (_) {});
    addTearDown(controller.dispose);
    await tester.pumpWidget(_board(controller, width: 640));
    await tester.pump();
    controller.write(
      utf8.encode(
        '    func f() {\r\n      return 1\r\n    }\r\nfoo bar\r\n    baz',
      ),
    );

    // 整块选择：剥离公共 4 格左边距，保留内部 2 格相对缩进。
    controller.selectRange(
      start: const Position(row: 0, col: 4),
      end: const Position(row: 2, col: 4),
      pointTag: .viewport,
    );
    expect(controller.selectedText(), 'func f() {\n  return 1\n}');

    // 从内层行（col 6）拖到外层括号行（col 4）：补回首行 2 格相对缩进。
    controller.selectRange(
      start: const Position(row: 1, col: 6),
      end: const Position(row: 2, col: 4),
      pointTag: .viewport,
    );
    expect(controller.selectedText(), '  return 1\n}');

    // 首行起点前有正文（foo ）时不剥离后续行缩进。
    controller.selectRange(
      start: const Position(row: 3, col: 4),
      end: const Position(row: 4, col: 6),
      pointTag: .viewport,
    );
    expect(controller.selectedText(), 'bar\n    baz');

    // 单行选区保留显式前导空格。
    controller.selectRange(
      start: const Position(row: 0, col: 2),
      end: const Position(row: 0, col: 7),
      pointTag: .viewport,
    );
    expect(controller.selectedText(), '  func');

    // 矩形选区不做自动去缩进。
    controller.selectRange(
      start: const Position(row: 0, col: 2),
      end: const Position(row: 1, col: 7),
      pointTag: .viewport,
      rectangle: true,
    );
    expect(controller.selectedText(), '  func\n    re');
  });

  testWidgets('多条独立 URL 与 URL 后接参数不会默认无缝拼接', (tester) async {
    final controller = TerminalControllerImpl(scheduleCompressionIdle: (_) {});
    addTearDown(controller.dispose);
    await tester.pumpWidget(_board(controller, width: 640));
    await tester.pump();
    controller.write(
      utf8.encode('https://example.com/a\r\nhttps://example.com/b'),
    );
    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 1, col: 20),
      pointTag: .viewport,
    );
    await tester.pump();
    await tester.tap(find.text('复制'));
    await tester.pumpAndSettle();
    expect(find.text('不加空格拼接'), findsNothing);
    expect(
      _inCopyDialog('https://example.com/a\nhttps://example.com/b'),
      findsOneWidget,
    );
    await tester.tap(_inCopyDialog('取消'));
    await tester.pumpAndSettle();

    controller.write(
      utf8.encode('\x1b[2J\x1b[Hhttps://example.com/api\r\n--max-time=5'),
    );
    controller.selectRange(
      start: const Position(row: 0, col: 0),
      end: const Position(row: 1, col: 11),
      pointTag: .viewport,
    );
    await tester.pump();
    await tester.tap(find.text('复制'));
    await tester.pumpAndSettle();
    expect(find.text('不加空格拼接'), findsNothing);
  });

  test('trimVisualRowSelection 收紧左右空白并保护软换行与空行', () {
    const cols = 30;
    const vis = PosseSelectionVisual(
      rectangle: false,
      multiLine: true,
      margin: 6,
      startRow: 10,
      endRow: 12,
      topRow: 10,
    );

    // 首行右侧收紧到最后一个非空格。
    expect(
      trimVisualRowSelection(
        startCol: 6,
        endCol: cols - 1,
        cols: cols,
        viewportRow: 0,
        rowWrapped: false,
        prevWrapped: false,
        lastNonBlankCol: 13,
        prefixBlankBeforeMargin: true,
        visual: vis,
      ),
      (startCol: 6, endCol: 13),
    );

    // 中间行左右同时收紧。
    expect(
      trimVisualRowSelection(
        startCol: 0,
        endCol: cols - 1,
        cols: cols,
        viewportRow: 1,
        rowWrapped: false,
        prevWrapped: false,
        lastNonBlankCol: 18,
        prefixBlankBeforeMargin: true,
        visual: vis,
      ),
      (startCol: 6, endCol: 18),
    );

    // 末行尚在左缩进空白内时暂不高亮。
    expect(
      trimVisualRowSelection(
        startCol: 0,
        endCol: 3,
        cols: cols,
        viewportRow: 2,
        rowWrapped: false,
        prevWrapped: false,
        lastNonBlankCol: -1,
        prefixBlankBeforeMargin: true,
        visual: vis,
      ),
      isNull,
    );

    // 中间纯空行收紧为单格提示。
    expect(
      trimVisualRowSelection(
        startCol: 0,
        endCol: cols - 1,
        cols: cols,
        viewportRow: 1,
        rowWrapped: false,
        prevWrapped: false,
        lastNonBlankCol: -1,
        prefixBlankBeforeMargin: true,
        visual: vis,
      ),
      (startCol: 6, endCol: 6),
    );

    // 软换行全空格行保留原右边界；软换行续行保留原左边界。
    expect(
      trimVisualRowSelection(
        startCol: 6,
        endCol: cols - 1,
        cols: cols,
        viewportRow: 0,
        rowWrapped: true,
        prevWrapped: false,
        lastNonBlankCol: -1,
        prefixBlankBeforeMargin: true,
        visual: vis,
      ),
      (startCol: 6, endCol: cols - 1),
    );
    expect(
      trimVisualRowSelection(
        startCol: 0,
        endCol: cols - 1,
        cols: cols,
        viewportRow: 1,
        rowWrapped: false,
        prevWrapped: true,
        lastNonBlankCol: 9,
        prefixBlankBeforeMargin: true,
        visual: vis,
      ),
      (startCol: 0, endCol: 9),
    );
  });
}

Finder _inCopyDialog(String text) =>
    find.descendant(of: find.byType(AlertDialog), matching: find.text(text));

List<String> _recordClipboard(WidgetTester tester) {
  final copied = <String>[];
  final messenger = tester.binding.defaultBinaryMessenger;
  messenger.setMockMethodCallHandler(SystemChannels.platform, (call) async {
    if (call.method == 'Clipboard.setData') {
      copied.add((call.arguments as Map)['text'] as String);
    }
    return null;
  });
  addTearDown(() {
    messenger.setMockMethodCallHandler(SystemChannels.platform, null);
  });
  return copied;
}

Widget _board(
  TerminalController controller, {
  double width = 420,
  double height = 280,
  ValueChanged<String>? onInsert,
}) {
  return MaterialApp(
    home: Scaffold(
      body: Align(
        alignment: Alignment.topLeft,
        child: SizedBox(
          width: width,
          height: height,
          child: LayoutBuilder(
            builder: (context, constraints) {
              const fontSize = 14.0;
              final theme = TerminalTheme.dark().copyWith(
                fontSize: fontSize,
                fontFamily: monoFamily,
                fontFamilyFallback: monoFallback,
              );
              final cell = measureCellMetrics(
                fontSize: fontSize,
                fontFamily: monoFamily,
                fontFamilyFallback: monoFallback,
                devicePixelRatio: MediaQuery.devicePixelRatioOf(context),
              );
              return Stack(
                children: [
                  TerminalView(
                    controller: controller,
                    theme: theme,
                    padding: EdgeInsets.zero,
                    showKeyboard: false,
                    autofocus: false,
                  ),
                  Positioned.fill(
                    child: SelectionChrome(
                      controller: controller,
                      width: constraints.maxWidth,
                      height: constraints.maxHeight,
                      covered: 0,
                      cellWidth: cell.cellWidth,
                      cellHeight: cell.cellHeight,
                      padLeft: 0,
                      padTop: 0,
                      lift: 0,
                      pinch: 1,
                      panX: 0,
                      panY: 0,
                      cropX: 0,
                      onInsert: onInsert,
                    ),
                  ),
                ],
              );
            },
          ),
        ),
      ),
    ),
  );
}
