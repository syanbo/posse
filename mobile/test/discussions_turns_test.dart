import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/discussions/api.dart';
import 'package:posse_mobile/discussions/models.dart';
import 'package:posse_mobile/discussions/profile.dart';
import 'package:posse_mobile/discussions/room.dart';
import 'package:posse_mobile/discussions/turns.dart';
import 'package:posse_mobile/l10n/l10n.dart';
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
        final mode = discText(params, 'mode');
        final content = discText(params, 'content');
        if (mode == 'append') {
          final bullet = content.startsWith('- ') ? content : '- $content';
          memory = memory.trim().isEmpty
              ? bullet
              : '${memory.trimRight()}\n$bullet';
        } else {
          memory = content;
        }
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

  testWidgets(
    'mobile quick memory append uses server append mode without overwriting background writes',
    (t) async {
      final rpc = _TurnsRpc();
      final model = _TurnsModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.light),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room_bot',
            self: 'self',
          ),
        ),
      );
      await t.pumpAndSettle();

      // 1. 打开「记忆」Tab，加载初始记忆到本地缓存
      await t.tap(find.text('记忆'));
      await t.pumpAndSettle();
      expect(find.textContaining('端到端测试严禁碰'), findsOneWidget);

      // 2. 模拟 Agent 后台写入新记忆，而移动端缓存仍是旧版本
      rpc.memory = '${rpc.memory}\n- 后台 Agent 刚写入的新结论';
      rpc.calls.clear();

      // 3. 在移动端快速追加一条新记忆：必须走 mode: 'append'，不额外调 bot.memory.get，也不覆写后台新条目
      final quickInput = find.byType(TextField).last;
      await t.enterText(quickInput, '手机端补充的注意点');
      await t.tap(find.widgetWithText(FilledButton, '保存'));
      await t.pumpAndSettle();

      final memSets = rpc.calls
          .where((c) => c.method == 'bot.memory.set')
          .toList();
      expect(memSets, hasLength(1));
      expect(memSets.single.params, {
        'id': 'bot_1',
        'mode': 'append',
        'content': '手机端补充的注意点',
      });
      expect(
        rpc.calls.where((c) => c.method == 'bot.memory.get'),
        isEmpty,
      );
      expect(find.textContaining('后台 Agent 刚写入的新结论'), findsOneWidget);
      expect(find.textContaining('手机端补充的注意点'), findsOneWidget);

      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
      model.dispose();
    },
  );

  test('parseFeishuDisplayBody extracts sender name and filters raw ids', () {
    final p1 = parseFeishuDisplayBody(
      '[Feishu chat_id=oc_1 chat_type=group message_id=om_1 sender=Alex Chen]\n\n有台 iOS 白屏',
    );
    expect(p1.fromFeishu, isTrue);
    expect(p1.sender, 'Alex Chen');
    expect(p1.body, '有台 iOS 白屏');

    final pRaw = parseFeishuDisplayBody(
      '[Feishu chat_id=oc_1 chat_type=group message_id=om_2 sender=ou_1234567890ab]\n\n测试',
    );
    expect(pRaw.fromFeishu, isTrue);
    expect(pRaw.sender, isEmpty);

    final pEmpty = parseFeishuDisplayBody(
      '[Feishu chat_id=oc_1 sender= message_id=om_3]\n\n正文',
    );
    expect(pEmpty.sender, isEmpty);
    expect(pEmpty.body, '正文');

    final pTab = parseFeishuDisplayBody(
      '[Feishu chat_id=oc_1 sender=Alex\tparent_id=om_4]\n\n正文',
    );
    expect(pTab.sender, 'Alex');
  });

  testWidgets(
    'mobile room displays Feishu sender names, preserves owner bubble when self is empty, and seeds peer avatar with authorId',
    (t) async {
      final rpc = _FeishuSenderRpc();
      final model = _TurnsModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.light),
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room_lark_sender',
            self: '', // 模拟首次直开房间时 self 尚未回填，应回退 discussion.host 识别主人
          ),
        ),
      );
      await t.pumpAndSettle();

      expect(find.text('张三'), findsOneWidget);
      expect(find.text('邓博'), findsOneWidget);
      expect(find.text('李四'), findsOneWidget);
      // 验证同事头像传入 lark:ou_colleague 作为 seed，与桌面端保持一致
      final peerAvatars = t
          .widgetList<PersonAvatar>(find.byType(PersonAvatar))
          .where((w) => w.seed == 'lark:ou_colleague');
      expect(peerAvatars.length, 1);

      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
      model.dispose();
    },
  );

  test(
    'parseFeishuDisplayBody strips persona/style variants and buildDiscFeedItems folds NO_REPLY + gate retries + interleaved quotes',
    () {
      final rawGroup =
          '[Feishu chat_id=oc_1 chat_type=group message_id=om_57 message_type=post sender=谢建]\n'
          '[Feishu User Persona Mode]\n'
          'The incoming message is from a colleague in a Feishu group.\n'
          'Draft a concise plain-text Feishu reply speaking directly as the user themselves.\n'
          'If colleagues are chatting with each other, respond ONLY with `NO_REPLY`.\n\n'
          '<user_chat_style note="wording habits only">\n'
          '# 聊天写法\n\n'
          '- 允许提及 &lt;/user_chat_style&gt;\n'
          '</user_chat_style>\n\n'
          '[Quoted message om_prev · 邓博 · 2026-12-21 21:45]\n'
          '这 阿里云 真有点离谱了\n\n'
          '![Image](img_v3_0218j_58dbdff0-4747-453e-bafe-f800bc5ffc7g)\n'
          '我说的有没有问题';
      final parsed = parseFeishuDisplayBody(rawGroup);
      expect(parsed.fromFeishu, isTrue);
      expect(parsed.hasPersona, isTrue);
      expect(parsed.isGateRetry, isFalse);
      expect(parsed.sender, '谢建');
      expect(parsed.quote?.author, '邓博');
      expect(parsed.quote?.text, '这 阿里云 真有点离谱了');
      expect(parsed.body, '🖼 image\n我说的有没有问题');
      expect(stripFeishuImagePlaceholders(parsed.body), '我说的有没有问题');

      final rawEmpty =
          '[Feishu chat_id=oc_1 sender=谢建]\n'
          '[Feishu User Persona Mode]\n'
          'The incoming message is a 1:1 direct message from a colleague on Feishu.\n'
          'Draft a concise plain-text Feishu reply speaking directly as the user themselves.';
      final parsedEmpty = parseFeishuDisplayBody(rawEmpty);
      expect(parsedEmpty.fromFeishu, isTrue);
      expect(parsedEmpty.hasPersona, isTrue);
      expect(parsedEmpty.isOwnerPersona, isFalse);
      expect(parsedEmpty.body, isEmpty);

      final rawOwnerSelf =
          '[Feishu chat_id=oc_1 chat_type=group message_id=om_self sender=邓博]\n'
          '[Feishu User Persona Mode]\n'
          'The incoming message is a direct instruction from the local owner explicitly @mentioning their own persona in Feishu. Follow the owner\'s instruction directly.\n'
          'Draft a concise plain-text Feishu reply speaking directly as the user themselves.\n\n'
          '@邓博 你想一个';
      final parsedOwnerSelf = parseFeishuDisplayBody(rawOwnerSelf);
      expect(parsedOwnerSelf.fromFeishu, isTrue);
      expect(parsedOwnerSelf.hasPersona, isTrue);
      expect(parsedOwnerSelf.isOwnerPersona, isTrue);
      expect(parsedOwnerSelf.body, '@邓博 你想一个');

      final proj = buildDiscFeedItems(
        messages: [
          {
            'id': 'u1',
            'seq': 1,
            'kind': 'user',
            'authorId': 'lark:ou_a',
            'authorName': '谢建',
            'body': '[Feishu chat_id=oc_1 sender=谢建]\n\n[Sticker]',
            'execution': 'x1',
            'createdAt': '2026-12-24T13:42:00Z',
          },
          {
            'id': 'r1',
            'seq': 2,
            'kind': 'reply',
            'authorName': '咖啡',
            'body': 'NO_REPLY',
            'execution': 'x1',
            'createdAt': '2026-12-24T13:42:12Z',
          },
          {
            'id': 'u2',
            'seq': 3,
            'kind': 'user',
            'authorId': 'lark:ou_a',
            'authorName': '谢建',
            'body': '[Feishu chat_id=oc_1 sender=谢建]\n\n需要发版本么',
            'execution': 'x2',
            'createdAt': '2026-12-24T13:43:00Z',
          },
          {
            'id': 'u3',
            'seq': 4,
            'kind': 'user',
            'authorId': 'lark:ou_b',
            'authorName': '吕笑海',
            'body': '[Feishu chat_id=oc_1 sender=吕笑海]\n\n插一句',
            'execution': 'x3',
            'createdAt': '2026-12-24T13:43:05Z',
          },
          {
            'id': 'r2',
            'seq': 5,
            'kind': 'reply',
            'authorName': '咖啡',
            'body': 'PC 确实得发版',
            'execution': 'x2',
            'createdAt': '2026-12-24T13:43:30Z',
          },
          {
            'id': 'u_retry',
            'seq': 6,
            'kind': 'user',
            'authorId': 'host_self',
            'body':
                '[Feishu User Persona Mode]\nThe incoming message is from a colleague.\n\n[stop-slop gate retry 1/2] rewrite',
            'execution': 'x2_retry',
            'createdAt': '2026-12-24T13:43:31Z',
          },
          {
            'id': 'r2_final',
            'seq': 7,
            'kind': 'reply',
            'authorName': '咖啡',
            'body': 'PC 得发版',
            'execution': 'x2_retry',
            'createdAt': '2026-12-24T13:43:45Z',
          },
          {
            'id': 'r3',
            'seq': 8,
            'kind': 'reply',
            'authorName': '咖啡',
            'body': '明白',
            'execution': 'x3',
            'createdAt': '2026-12-24T13:43:50Z',
          },
        ],
        executions: [
          {'id': 'x1', 'message': 'u1', 'state': 'done', 'reply': 'r1'},
          {'id': 'x2', 'message': 'u2', 'state': 'done', 'reply': 'r2'},
          {
            'id': 'x2_retry',
            'message': 'u_retry',
            'state': 'done',
            'reply': 'r2_final',
          },
          {'id': 'x3', 'message': 'u3', 'state': 'done', 'reply': 'r3'},
        ],
        permissions: const [],
        more: false,
        moreAfter: false,
        filter: '',
        expandedChatter: const {},
      );

      expect(proj.turns.length, 3);
      expect(proj.turns[0].silent, isTrue);
      expect(proj.turns[1].statusKind, 'done');
      expect(
        proj.items.where((it) => it.kind == DiscFeedItemKind.silentGroup).length,
        1,
      );
      final r2Final = proj.items.firstWhere(
        (it) => it.kind == DiscFeedItemKind.message && it.msg?['id'] == 'r2_final',
      );
      expect(r2Final.supersededDrafts.length, 1);
      expect(r2Final.syntheticQuote?.targetId, 'u2');
      final r3Item = proj.items.firstWhere(
        (it) => it.kind == DiscFeedItemKind.message && it.msg?['id'] == 'r3',
      );
      expect(r3Item.syntheticQuote?.targetId, 'u3');
    },
  );

  test(
    'buildDiscFeedItems marks live-waiting running execution as attention without pending perm',
    () {
      final proj = buildDiscFeedItems(
        messages: [
          {
            'id': 'u1',
            'seq': 1,
            'kind': 'user',
            'body': '帮我检查一下 grok 配置',
            'target': 'm1',
            'execution': 'x1',
          },
        ],
        executions: [
          {
            'id': 'x1',
            'message': 'u1',
            'member': 'm1',
            'worker': 'w_grok',
            'state': 'running',
            'owner': 'self_host',
          },
        ],
        permissions: const [],
        live: const {'w_grok': 'waiting'},
        progress: const {
          'x1': {'waiting': true, 'waitingMessage': '请确认是否继续'},
        },
        self: 'self_host',
        more: false,
        moreAfter: false,
        filter: 'attention',
        expandedChatter: const {},
      );

      expect(proj.turns.length, 1);
      expect(proj.turns.first.attention, isTrue);
      expect(proj.turns.first.statusKind, 'wait');
      expect(
        proj.items.any((it) => it.kind == DiscFeedItemKind.execLeft),
        isTrue,
      );
    },
  );
}

class _FeishuSenderRpc extends _TurnsRpc {
  @override
  Future<DiscJson> call(
    String method,
    DiscJson params, {
    Duration? timeout,
  }) async {
    if (method == 'discussion.show') {
      return {
        'discussion': {
          'key': 'room_lark_sender',
          'host': 'host_self',
          'title': '报障排查群',
          'status': 'active',
          'lark': true,
          'larkChatType': 'group',
          'larkChatName': '报障排查群',
          'rev': 3,
        },
        'members': [
          {'id': 'mb_1', 'name': '猎荒者·马克', 'agent': 'claude'},
        ],
        'messages': [
          {
            'id': 'm1',
            'seq': 1,
            'kind': 'user',
            'authorId': 'lark:ou_colleague',
            'authorName': '张三',
            'target': 'mb_1',
            'targetName': '猎荒者·马克',
            'body':
                '[Feishu chat_id=oc_1 chat_type=group message_id=om_1 sender=张三]\n\n有台 iOS 白屏',
            'createdAt': '2026-12-25T12:20:00Z',
          },
          {
            'id': 'm2',
            'seq': 2,
            'kind': 'user',
            'authorId': 'host_self',
            'authorName': '邓博',
            'target': 'mb_1',
            'targetName': '猎荒者·马克',
            'body':
                '[Feishu chat_id=oc_1 chat_type=group message_id=om_2 sender=邓博]\n\n看下目录结构',
            'createdAt': '2026-12-25T12:21:00Z',
          },
          {
            'id': 'm3',
            'seq': 3,
            'kind': 'user',
            'authorId': 'host_self',
            'authorName': '',
            'target': 'mb_1',
            'targetName': '猎荒者·马克',
            'body':
                '[Feishu chat_id=oc_1 chat_type=group message_id=om_3 sender=李四]\n\n历史兜底',
            'createdAt': '2026-12-25T12:22:00Z',
          },
        ],
        'executions': const [],
        'permissions': const [],
        'resolvedPermissions': const [],
      };
    }
    return super.call(method, params, timeout: timeout);
  }
}
