import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/discussions/api.dart';
import 'package:posse_mobile/discussions/room.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/ui/theme.dart';

import 'discussions_screen_test.dart';

void main() {
  test('formatMultiAnswer matches Go store.FormatMultiAnswer rules', () {
    const choices = ['A 宋保', 'B 翁杰杰', 'C 杨俊杰'];
    expect(formatMultiAnswer(choices, {}, ''), '');
    expect(formatMultiAnswer(choices, {}, '   '), '');
    expect(formatMultiAnswer(choices, {}, '\uFEFF  '), '');
    expect(formatMultiAnswer(choices, {0}, ''), 'A 宋保');
    expect(formatMultiAnswer(choices, {0}, '  \n '), 'A 宋保');
    expect(formatMultiAnswer(choices, {0}, '\uFEFF'), 'A 宋保');
    expect(formatMultiAnswer(choices, {2, 0}, ''), '- A 宋保\n- C 杨俊杰');
    expect(formatMultiAnswer(choices, {}, ' 明天再看 '), '明天再看');
    expect(formatMultiAnswer(choices, {1}, '先查日志'), '- B 翁杰杰\n\n先查日志');
    expect(
      formatMultiAnswer(choices, {0, 2}, '明天中午前'),
      '- A 宋保\n- C 杨俊杰\n\n明天中午前',
    );
  });

  testWidgets(
    'multi-choice note dialog saves and dismisses without disposed controller error',
    (tester) async {
      SharedPreferences.setMockInitialValues({});
      final rpc = DiscRpc();
      var answered = false;
      rpc.handler = (method, params) async {
        if (method == 'discussion.answer') {
          answered = true;
          return {'ok': true};
        }
        return {
          'discussion': {
            'key': 'room',
            'title': 'Triage',
            'status': 'active',
            'rev': answered ? 3 : 2,
            'msgSeq': answered ? 2 : 1,
          },
          'members': [
            {'id': 'mb1', 'name': 'Bot', 'agent': 'antigravity', 'owner': ''},
          ],
          'messages': [
            {
              'id': 'dm_1',
              'seq': 1,
              'kind': 'question',
              'authorMember': 'mb1',
              'authorName': 'Bot',
              'authorAgent': 'antigravity',
              'execution': 'x_1',
              'question': 'm_q1',
              'body': 'Assign who?',
              'choices': ['A 宋保', 'B 翁杰杰'],
              'multi': true,
              'createdAt': '2026-11-30T08:00:00Z',
            },
            if (answered)
              {
                'id': 'dm_2',
                'seq': 2,
                'kind': 'answer',
                'question': 'm_q1',
                'execution': 'x_1',
                'body': '- A 宋保\n\n明天中午前',
                'createdAt': '2026-11-30T08:01:00Z',
              },
          ],
          'executions': [
            {
              'id': 'x_1',
              'member': 'mb1',
              'message': 'm0',
              'state': answered ? 'running' : 'waiting',
              'agent': 'antigravity',
              'owner': '',
              'createdAt': '2026-11-30T08:00:00Z',
            },
          ],
          'more': false,
        };
      };

      final model = DiscModel(rpc);
      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          theme: posseTheme(Brightness.light),
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await tester.pumpAndSettle();

      // 勾选第一项
      await tester.tap(find.text('A 宋保'));
      await tester.pump();

      // 打开「补充说明…」，输入文字并点击「保存」，确认退场动画无控制器销毁异常
      await tester.tap(find.text('补充说明…'));
      await tester.pumpAndSettle();
      await tester.enterText(find.byType(TextField).last, '明天中午前');
      await tester.tap(find.text('保存'));
      await tester.pumpAndSettle();
      expect(tester.takeException(), isNull);
      expect(find.text('明天中午前'), findsOneWidget);

      // 点击「提交」并验证 RPC payload（提交后轮次转 running 带循环动画，用定长 pump）
      await tester.tap(find.text('提交'));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 250));
      final ansCall = rpc.calls.firstWhere((c) => c.method == 'discussion.answer');
      expect(ansCall.params['question'], 'm_q1');
      expect(ansCall.params['body'], '- A 宋保\n\n明天中午前');
      expect((ansCall.params['clientId'] as String).startsWith('multi-m_q1-'), isTrue);
    },
  );
}
