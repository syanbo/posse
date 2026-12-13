import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/chat/chat.dart';
import 'package:posse_mobile/discussions/api.dart';
import 'package:posse_mobile/discussions/models.dart';
import 'package:posse_mobile/discussions/room.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/pair/scan.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/usage/usage.dart';
import 'package:shared_preferences/shared_preferences.dart';

import 'chat_card_test.dart' show line;
import 'discussions_screen_test.dart' show DiscModel, DiscRpc, settle;

void main() {
  setUp(() => SharedPreferences.setMockInitialValues({}));
  for (final (size, scale, brightness, keyboard) in [
    (const Size(320, 640), 1.6, Brightness.dark, 0.0),
    (const Size(375, 667), 1.3, Brightness.light, 0.0),
    (const Size(740, 360), 1.0, Brightness.dark, 0.0),
    (const Size(390, 844), 1.0, Brightness.light, 0.0),
    (const Size(740, 360), 1.3, Brightness.dark, 150.0),
    (const Size(720, 800), 1.6, Brightness.light, 0.0),
  ]) {
    group('$size × $scale', () {
      Future<void> show(
        WidgetTester t,
        Widget page, {
        bool english = false,
      }) async {
        t.view.devicePixelRatio = 1;
        t.view.physicalSize = size;
        t.view.padding = const FakeViewPadding(top: 24, bottom: 20);
        t.view.viewInsets = FakeViewPadding(bottom: keyboard);
        addTearDown(t.view.reset);
        await t.pumpWidget(
          MaterialApp(
            theme: posseTheme(brightness),
            locale: Locale(english ? 'en' : 'zh'),
            localizationsDelegates: AppLocalizations.localizationsDelegates,
            supportedLocales: AppLocalizations.supportedLocales,
            builder: (context, child) => MediaQuery(
              data: MediaQuery.of(context)
                  .copyWith(textScaler: TextScaler.linear(scale)),
              child: child!,
            ),
            home: page,
          ),
        );
      }

      testWidgets('message timestamp stays inside the bubble', (t) async {
        final msg = line('user', '你好');
        await show(
          t,
          Scaffold(
            body: MessageBubble(
              message: msg,
              blocks: msg.blocks,
              agent: 'grok',
            ),
          ),
        );
        final time = find.textContaining('15:04');
        expect(t.getRect(time).right, lessThanOrEqualTo(size.width - 28));
        expect(
          t.getRect(time).bottom,
          lessThanOrEqualTo(t.getRect(find.text('你好')).top),
        );
      });

      testWidgets('usage keeps plan visible alongside stale status', (t) async {
        final u = AgentUsage.fromJson({
          'agent': 'antigravity',
          'plan': 'Google AI Ultra',
          'aiCredits': {'remaining': 0, 'at': 1},
          'updatedAt': 1,
        });
        await show(t, Scaffold(body: UsageSheet(usages: [u])));
        final plan = find.text('Google AI Ultra');
        await t.ensureVisible(plan);
        expect(t.getSize(plan).width, greaterThan(60));
        expect(t.getRect(plan).right, lessThanOrEqualTo(size.width - 20));
      });

      if (keyboard == 0) {
        testWidgets('scanner actions fit inside the safe area', (t) async {
          final messenger = t.binding.defaultBinaryMessenger;
          messenger.setMockMethodCallHandler(
            SystemChannels.platform_views,
            (call) async => null,
          );
          addTearDown(
            () => messenger.setMockMethodCallHandler(
              SystemChannels.platform_views,
              null,
            ),
          );
          await show(t, const QrScanPage(), english: true);
          await t.pump();
          for (final label in ['Paste Pairing Code', 'Enter Manually']) {
            final action = find.text(label);
            expect(action.hitTestable(), findsOneWidget);
            expect(
              t.getRect(action).bottom,
              lessThanOrEqualTo(size.height - 20),
            );
          }
        });
      }
    });
  }

  testWidgets('discussion attachment and progress share narrow message width', (
    t,
  ) async {
    t.view.devicePixelRatio = 1;
    t.view.physicalSize = const Size(320, 740);
    addTearDown(t.view.reset);
    t.platformDispatcher.textScaleFactorTestValue = 1.6;
    addTearDown(t.platformDispatcher.clearTextScaleFactorTestValue);
    final base = DiscRpc();
    final rpc = DiscRpc();
    rpc.handler = (method, params) async {
      final out = await base.call(method, params);
      if (method == 'discussion.show') {
        final m = discList(out['messages']).first;
        m['body'] = 'Review';
        m['attachments'] = [
          {'id': 'a1', 'name': 'notes.txt', 'type': 'text/plain', 'size': 4},
        ];
        out['executions'] = [
          {
            'id': 'x',
            'message': 'm1',
            'member': 'a2',
            'state': 'running',
            'owner': 'self',
          },
        ];
        out['progress'] = {
          'x': {'tool': 'shell', 'toolInput': 'pwd', 'subagents': 1},
        };
      }
      return out;
    };
    final model = DiscModel(rpc);
    await t.pumpWidget(
      MaterialApp(
        home: DiscussionRoom(
          api: DiscussionApi(model),
          room: 'room',
          self: 'self',
        ),
      ),
    );
    await settle(t);
    expect(t.getSize(find.text('notes.txt')).width, greaterThan(40));
    expect(t.getSize(find.text('pwd')).width, greaterThan(20));
    expect(t.getRect(find.text('1 个子代理')).right, lessThanOrEqualTo(304));
    await t.pumpWidget(const SizedBox());
    model.dispose();
  });
}
