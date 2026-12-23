import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/discussions/api.dart';
import 'package:posse_mobile/discussions/models.dart';
import 'package:posse_mobile/discussions/room.dart';
import 'package:posse_mobile/discussions/turns.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';

class _TurnsRpc implements PhoneRpc {
  final calls = <({String method, DiscJson params})>[];
  String memory = '- 端到端测试严禁碰 ~/.posse';
  String soul = '先读源码再下结论';
  bool syncChatter = false;

  @override
  Future<DiscJson> call(
    String method,
    DiscJson params, {
    Duration? timeout,
  }) async {
    calls.add((method: method, params: Map.of(params)));
    switch (method) {
      case 'discussion.show':
        return {
          'discussion': {
            'key': 'room_bot',
            'title': '研发架构群',
            'status': 'active',
            'botId': 'bot_1',
            'lark': true,
            'larkChatType': 'group',
            'larkChatName': '研发架构群',
            'larkSyncChatter': syncChatter,
            'rev': 3,
            'msgSeq': 4,
          },
          'members': [
            {
              'id': 'mb_1',
              'name': 'Keke',
              'agent': 'claude',
              'botId': 'bot_1',
              'owner': 'self',
            },
          ],
          'messages': [
            {
              'id': 'm_u1',
              'seq': 1,
              'kind': 'user',
              'body': '定位布局问题',
              'target': 'mb_1',
              'execution': 'x1',
              'createdAt': '2026-12-23T08:00:00Z',
            },
            {
              'id': 'm_r1',
              'seq': 2,
              'kind': 'reply',
              'authorMember': 'mb_1',
              'authorName': 'Keke',
              'authorAgent': 'claude',
              'execution': 'x1',
              'body': '已完成定位并补齐单测。',
              'createdAt': '2026-12-23T08:01:00Z',
            },
            {
              'id': 'm_c1',
              'seq': 3,
              'kind': 'user',
              'authorId': 'lark:ou_a',
              'authorName': '陈默',
              'body': '同步讨论 1',
              'createdAt': '2026-12-23T08:02:00Z',
            },
            {
              'id': 'm_c2',
              'seq': 4,
              'kind': 'user',
              'authorId': 'lark:ou_b',
              'authorName': '林悦',
              'body': '同步讨论 2',
              'createdAt': '2026-12-23T08:02:30Z',
            },
            {
              'id': 'm_card',
              'seq': 5,
              'kind': 'user',
              'authorId': 'lark:cli_bot',
              'authorName': 'DeployBot',
              'createdAt': '2026-12-23T08:03:00Z',
              'card': {
                'source': 'DeployBot',
                'title': '灰度发布告警',
                'headerColor': 'red',
                'headerTags': ['P1 告警'],
                'tables': [
                  {
                    'columns': ['节点', '错误率'],
                    'rows': [
                      ['sh-edge-01', '4.82%'],
                    ],
                  },
                ],
                'panels': [
                  {'title': '错误堆栈', 'body': 'handshake timeout'},
                ],
                'disabledActions': ['一键回滚'],
              },
            },
          ],
          'executions': [
            {
              'id': 'x1',
              'member': 'mb_1',
              'message': 'm_u1',
              'reply': 'm_r1',
              'state': 'done',
              'worker': 't1',
              'startedAt': '2026-12-23T08:00:00Z',
              'endedAt': '2026-12-23T08:01:00Z',
              'deliverable': {
                'files': [
                  {'path': 'internal/app/discussions.go'},
                ],
                'tests': [
                  {'command': 'go test', 'status': 'passed'},
                ],
              },
            },
          ],
          'resolvedPermissions': [
            {
              'id': 'rp1',
              'worker': 't1',
              'tool': 'Bash',
              'behavior': 'allow',
              'source': 'desktop',
              'createdAt': '2026-12-23T08:00:20Z',
            },
          ],
          'more': false,
          'moreAfter': false,
        };
      case 'bot.memory.get':
        return {'content': memory};
      case 'bot.memory.set':
        memory = discText(params, 'content');
        return {'content': memory};
      case 'bot.soul.get':
        return {'content': soul};
      case 'lark.chat.sync.set':
        syncChatter = params['syncGroupChatter'] == true;
        return {'syncGroupChatter': syncChatter};
      default:
        return {};
    }
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _TurnsModel extends PosseAppModel {
  _TurnsModel(this.fake)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());
  final _TurnsRpc fake;
  @override
  PhoneRpc? get rpc => fake;
  @override
  String? get activeId => 'mac-1';
}

void main() {
  setUp(() => SharedPreferences.setMockInitialValues({}));

  test('buildDiscFeedItems folds lark chatter and separates left execs', () {
    final res = buildDiscFeedItems(
      messages: [
        {'id': 'u1', 'kind': 'user', 'body': '修 bug', 'execution': 'x1'},
        {'id': 'c1', 'kind': 'user', 'authorId': 'lark:a', 'body': 'hi'},
        {'id': 'c2', 'kind': 'user', 'authorId': 'lark:b', 'body': 'yo'},
      ],
      executions: [
        {'id': 'x1', 'message': 'u1', 'state': 'running'},
      ],
      permissions: const [],
      more: false,
      moreAfter: false,
      filter: '',
      expandedChatter: const {},
    );
    expect(res.turns.length, 1);
    expect(res.items.map((e) => e.kind).toList(), [
      DiscFeedItemKind.turnDivider,
      DiscFeedItemKind.message,
      DiscFeedItemKind.execLeft,
      DiscFeedItemKind.chatterGroup,
    ]);
  });

  testWidgets('mobile room renders deliverables, Card 2.0, and 4-tab memory sheet', (
    t,
  ) async {
    final rpc = _TurnsRpc();
    final model = _TurnsModel(rpc);
    await t.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        home: DiscussionRoom(
          api: DiscussionApi(model),
          room: 'room_bot',
          self: 'self',
        ),
      ),
    );
    await t.pumpAndSettle();

    // 1. 验证交付物文件、测试通过、已审批回显、飞书旁听折叠与卡片 2.0
    expect(find.text('discussions.go'), findsOneWidget);
    expect(find.text('测试通过'), findsOneWidget);
    expect(find.textContaining('Bash'), findsOneWidget);
    expect(find.text('飞书群同步了 2 条讨论'), findsOneWidget);
    expect(find.text('P1 告警'), findsOneWidget);
    expect(find.text('sh-edge-01'), findsOneWidget);
    expect(find.text('一键回滚（需在飞书操作）'), findsOneWidget);

    // 2. 点击顶部「记忆」直接打开 4-Tab 底部抽屉的「记忆」Tab
    await t.tap(find.text('记忆'));
    await t.pumpAndSettle();
    expect(find.text('长期记忆 · 跨会话共享'), findsOneWidget);
    expect(find.textContaining('端到端测试严禁碰'), findsOneWidget);
    expect(find.text('先读源码再下结论'), findsOneWidget);

    // 3. 切到「飞书」Tab 验证旁听同步开关
    await t.tap(find.text('飞书'));
    await t.pumpAndSettle();
    expect(find.text('入站旁听普通群消息'), findsOneWidget);

    await t.pumpWidget(const SizedBox());
    await t.pumpAndSettle();
    model.dispose();
  });
}
