import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';
import 'package:posse_mobile/workspace/models.dart';

void main() {
  test('parseTabs reads lark flag and defaults to false', () {
    final tabs = parseTabs('p1::w1', [
      {
        'type': 'terminal',
        'terminal': 't1',
        'title': 'Dev Group',
        'launchAgent': 'antigravity',
        'lark': true,
      },
      {
        'type': 'terminal',
        'terminal': 't2',
        'title': 'Local Session',
        'launchAgent': 'claude',
      },
    ]);
    expect(tabs, hasLength(2));
    expect(tabs[0].lark, isTrue);
    expect(tabs[1].lark, isFalse);
  });

  testWidgets('AgentTile shows lark badge only when lark is true', (
    tester,
  ) async {
    for (final brightness in Brightness.values) {
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(brightness),
          home: const Scaffold(
            body: Row(
              children: [
                AgentTile(agent: 'antigravity', lark: true),
                AgentTile(agent: 'claude', lark: false),
              ],
            ),
          ),
        ),
      );
      expect(find.byKey(const Key('agent-tile-lark-badge')), findsOneWidget);
    }
  });
}
