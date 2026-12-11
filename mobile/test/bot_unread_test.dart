import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/discussions/api.dart';
import 'package:posse_mobile/discussions/models.dart';
import 'package:posse_mobile/discussions/room.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';

class _BotUnreadRpc implements PhoneRpc {
  _BotUnreadRpc(this.handler);
  final Future<DiscJson> Function(String method, DiscJson params) handler;

  @override
  Future<DiscJson> call(
    String method,
    DiscJson params, {
    Duration? timeout,
  }) => handler(method, params);

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _BotUnreadModel extends PosseAppModel {
  _BotUnreadModel(this.fake)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());
  final _BotUnreadRpc fake;

  @override
  PhoneRpc? get rpc => fake;

  @override
  String? get activeId => 'test-computer';
}

void main() {
  setUp(() => SharedPreferences.setMockInitialValues({}));

  testWidgets(
    'opening a bot room clears unread to msgSeq immediately even when msgSeq > last message seq',
    (tester) async {
      final rpc = _BotUnreadRpc((method, params) async {
        if (method == 'discussion.show') {
          return {
            'discussion': {
              'key': 'bot-room-1',
              'title': 'Architect',
              'status': 'active',
              'rev': 12,
              'msgSeq': 12,
            },
            'members': <DiscJson>[],
            'messages': [
              {
                'id': 'm10',
                'seq': 10,
                'kind': 'reply',
                'authorName': 'Architect',
                'body': List.filled(40, 'Long markdown paragraph line.').join('\n\n'),
                'createdAt': '2026-12-12T00:00:00Z',
              },
            ],
            'executions': <DiscJson>[],
            'more': false,
            'moreAfter': false,
          };
        }
        return {};
      });
      final model = _BotUnreadModel(rpc);
      addTearDown(model.dispose);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.light),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'bot-room-1',
            self: 'self',
          ),
        ),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));

      // 不必等待 300ms 防抖，内存与磁盘都应立即推进到 msgSeq=12（而非卡在最后一条消息 seq=10）
      expect(model.botChatReads['bot-room-1'], 12);
      final saved = await DiscussionStorage('test-computer', 'bot-room-1').read();
      expect(discInt(saved, 'read'), 12);
    },
  );

  test(
    'in-flight refreshBotChats does not roll back newer in-memory markBotChatRead',
    () async {
      final gate = Completer<DiscJson>();
      await DiscussionStorage('test-computer', 'bot-room-2').write({'read': 3});

      final rpc = _BotUnreadRpc((method, params) async {
        if (method == 'bot.chat.list') {
          return gate.future;
        }
        return {};
      });
      final model = _BotUnreadModel(rpc);
      addTearDown(model.dispose);

      // 1. 后台轮询先发出，随后用户在房间里把未读消到了 9
      final inflight = model.refreshBotChats();
      model.markBotChatRead('bot-room-2', 9, computerId: 'test-computer');
      expect(model.botChatReads['bot-room-2'], 9);

      // 2. 在途旧刷新落地（此时磁盘仍是旧值 3），不能把内存游标回退到 3
      gate.complete({
        'seq': 9,
        'self': 'self',
        'items': [
          {
            'bot': {'id': 'b1', 'name': 'Backend'},
            'directChat': {'key': 'bot-room-2', 'msgSeq': 9},
            'chats': [
              {'key': 'bot-room-2', 'msgSeq': 9},
            ],
          },
        ],
      });
      await inflight;

      expect(model.botChatReads['bot-room-2'], 9);
    },
  );

  testWidgets(
    'disposing DiscussionRoom before storage restore finishes does not reset read to 0',
    (tester) async {
      await DiscussionStorage('test-computer', 'bot-room-3').write({'read': 7});
      final neverReturns = Completer<DiscJson>();
      final rpc = _BotUnreadRpc((method, params) => neverReturns.future);
      final model = _BotUnreadModel(rpc);
      addTearDown(model.dispose);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.light),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'bot-room-3',
            self: 'self',
          ),
        ),
      );
      // 立刻销毁（未等 start() 的 storage.read() 回调）
      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pump();

      final saved = await DiscussionStorage('test-computer', 'bot-room-3').read();
      expect(discInt(saved, 'read'), 7);
    },
  );
}
