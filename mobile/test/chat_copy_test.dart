import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/chat/bubbles.dart';
import 'package:posse_mobile/chat/markdown_view.dart';
import 'package:posse_mobile/chat/models.dart';
import 'package:posse_mobile/ui/file_icons.dart';
import 'package:posse_mobile/ui/theme.dart';

void main() {
  testWidgets('会话和历史的消息卡片复制 Markdown 链接目标和代码内容', (tester) async {
    const address = 'https://example.com/a%2fb?first=1&second=2';
    const code = 'if ready:\n    start()  \n\n';
    const blocks = [
      ChatBlock(type: 'text', text: '[**Release notes**]($address)'),
      ChatBlock(type: 'text', text: '```python\n$code```'),
    ];
    const message = ChatMessage(
      id: 'reply',
      role: 'assistant',
      blocks: blocks,
      timestamp: null,
      source: 'transcript',
    );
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

    for (final agent in ['claude', 'codex', 'grok', 'antigravity']) {
      await tester.pumpWidget(
        MaterialApp(
          key: ValueKey(agent),
          home: Scaffold(
            body: SelectionArea(
              child: MessageBubble(
                agent: agent,
                message: message,
                blocks: blocks,
              ),
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();
      await tester.longPress(find.text('Release notes', findRichText: true));
      await tester.pumpAndSettle();
      await tester.tap(find.byTooltip('复制代码'));
      await tester.pumpAndSettle();
      expect(copied.sublist(copied.length - 2), [address, code], reason: agent);
    }
  });

  testWidgets('列表和引用里的代码块也可复制原文', (tester) async {
    var copied = '';
    final messenger = tester.binding.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(SystemChannels.platform, (call) async {
      if (call.method == 'Clipboard.setData') {
        copied = (call.arguments as Map)['text'] as String;
      }
      return null;
    });
    addTearDown(() {
      messenger.setMockMethodCallHandler(SystemChannels.platform, null);
    });
    for (final data in [
      '> ```shell\n>   printf hi  \n> ```',
      '- Run this:\n\n  ```shell\n    printf hi  \n  ```',
    ]) {
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: SelectionArea(child: MarkdownView(data, copyActions: true)),
          ),
        ),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.byTooltip('复制代码'));
      await tester.pumpAndSettle();
      expect(copied, '  printf hi  \n');
      copied = '';
    }
  });

  testWidgets('深色主文字提亮且行内代码、文件链接与网页链接样式分层', (tester) async {
    expect(PosseColors.darkColors.text, const Color(0xFFF8F8F6));
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: const Scaffold(
          body: SelectionArea(
            child: MarkdownView(
              '任务 `k_d895feba` 见 [parked.go](file:///repo/internal/app/parked.go:18) 与 [文档](https://example.com)',
              copyActions: true,
            ),
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();

    // 本地文件链接前置类型图标
    expect(find.byType(FileIconView), findsOneWidget);
    final rich = tester.widget<RichText>(
      find.byWidgetPredicate(
        (w) => w is RichText && w.text.toPlainText().contains('k_d895feba'),
      ),
    );
    final spans = <TextSpan>[];
    void collect(InlineSpan s) {
      if (s is TextSpan) {
        if ((s.text ?? '').isNotEmpty) spans.add(s);
        for (final child in s.children ?? const <InlineSpan>[]) {
          collect(child);
        }
      }
    }
    collect(rich.text);

    final c = PosseColors.darkColors;
    final codeSpan = spans.firstWhere((s) => s.text == 'k_d895feba');
    expect(codeSpan.style?.color, c.inlineCodeFg);
    expect(codeSpan.style?.backgroundColor, c.inlineCodeBg);

    final fileSpan = spans.firstWhere((s) => s.text == 'parked.go');
    expect(fileSpan.style?.color, c.sky);
    expect(fileSpan.style?.fontFamily, monoFamily);
    expect(fileSpan.style?.backgroundColor, isNull);

    final webSpan = spans.firstWhere((s) => s.text == '文档');
    expect(webSpan.style?.color, c.accent);
  });
}
