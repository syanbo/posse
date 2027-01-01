import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/cards.dart';
import 'package:posse_mobile/chat/composer.dart';
import 'package:posse_mobile/chat/dock_widgets.dart';
import 'package:posse_mobile/chat/task_jump.dart';
import 'package:posse_mobile/history/history.dart';
import 'package:posse_mobile/history/models.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';

final _png1x1 = base64Decode(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8/5+hHgAHggJ/PchI7wAAAABJRU5ErkJggg==',
);

class _HistoryRpc implements PhoneRpc {
  final calls = <({String method, Map<String, Object?> params})>[];
  bool fallbackContext = false;

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    calls.add((method: method, params: Map<String, Object?>.of(params)));
    switch (method) {
      case 'nativeChat.readSession':
        return {
          'hasMore': false,
          'messages': [
            {
              'id': 'h1',
              'role': 'assistant',
              'blocks': [
                {'type': 'text', 'text': '历史回复引用任务 k_a1b2c3d4。'},
                {
                  'type': 'image-ref',
                  'imageRef': 'hist_img_1',
                  'text': 'chart.png',
                },
              ],
            },
          ],
        };
      case 'session.chat.image':
        return {
          'content': _png1x1,
          'mime': 'image/png',
          'width': 1,
          'height': 1,
        };
      case 'session.chat.context':
        if (fallbackContext) {
          throw RpcException('method_not_found', 'Unknown method');
        }
        return {
          'known': true,
          'detailed': true,
          'totalTokens': 48000,
          'maxTokens': 200000,
          'percent': 24,
          'categories': [
            {
              'id': 'messages',
              'name': 'Messages',
              'tokens': 30000,
              'kind': 'used',
            },
          ],
        };
      case 'session.context':
        return {
          'known': true,
          'percent': 24,
          'used': 48000,
          'window': 200000,
        };
      case 'task.show':
        return {
          'id': 'k_a1b2c3d4',
          'title': '历史子任务报告',
          'status': 'done',
          'hasReport': true,
        };
      case 'task.report.read':
        return {
          'taskId': 'k_a1b2c3d4',
          'name': 'report.md',
          'content': '只读历史任务报告内容。',
          'size': 33,
        };
      default:
        return {};
    }
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _HistoryModel extends PosseAppModel {
  _HistoryModel(this._rpc)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  final _HistoryRpc _rpc;

  @override
  PhoneRpc? get rpc => _rpc;

  @override
  String? get activeId => 'mac-hist';
}

void main() {
  setUp(() => SharedPreferences.setMockInitialValues({}));

  testWidgets(
    'HistorySessionScreen supports read-only k_xxx jump, image-ref preview, offline context breakdown, and exposes zero write controls',
    (t) async {
      final rpc = _HistoryRpc();
      final model = _HistoryModel(rpc);
      addTearDown(model.dispose);

      final session = HistorySession(
        agent: 'claude',
        id: 'hist_sess_1',
        title: '只读历史',
        cwd: '/repo/posse',
        branch: 'main',
        updatedAt: DateTime.utc(2026, 12, 25),
        messages: 2,
        path: '',
      );

      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.light),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: HistorySessionScreen(model: model, session: session),
        ),
      );
      await t.pumpAndSettle();

      // 1. 绝不露出任何发送、排队、审批、软停等写入控件
      expect(find.byType(ChatComposer), findsNothing);
      expect(find.byType(ChatQueueTray), findsNothing);
      expect(find.byType(ChatPermissionDock), findsNothing);
      expect(find.byType(ApprovalCard), findsNothing);
      expect(find.byType(ChatStopButton), findsNothing);

      // 2. image-ref 经 session.chat.image 拉取安全缩略图，点击可弹大图预览
      expect(find.byKey(const Key('chat-image-ref-hist_img_1')), findsOneWidget);
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'session.chat.image' &&
              c.params['handle'] == 'hist_img_1' &&
              c.params['sessionId'] == 'hist_sess_1',
        ),
        isTrue,
      );
      await t.tap(find.byKey(const Key('chat-image-ref-hist_img_1')));
      await t.pumpAndSettle();
      expect(find.byType(InteractiveViewer), findsOneWidget);
      await t.tap(find.byTooltip('关闭'));
      await t.pumpAndSettle();

      // 3. 顶栏只读 228.5° 上下文表盘点击经 session.chat.context 弹只读构成浮卡（无压缩按钮）
      expect(find.byKey(const Key('chat-context-gauge')), findsOneWidget);
      await t.tap(find.byKey(const Key('chat-context-gauge')));
      await t.pumpAndSettle();
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'session.chat.context' &&
              c.params['agent'] == 'claude' &&
              c.params['sessionId'] == 'hist_sess_1',
        ),
        isTrue,
      );
      expect(find.text('已用 24%'), findsOneWidget);
      expect(find.text('压缩'), findsNothing);
      Navigator.of(t.element(find.text('已用 24%'))).pop();
      await t.pumpAndSettle();

      // 4. 点击正文 k_a1b2c3d4 任务号芯片打开只读报告页
      await t.tap(find.byKey(const Key('task-chip-k_a1b2c3d4')));
      await t.pumpAndSettle();
      expect(find.byType(TaskReportScreen), findsOneWidget);
      expect(find.text('只读历史任务报告内容。'), findsOneWidget);

      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
    },
  );
}
