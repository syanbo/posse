import 'dart:async';
import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/chat.dart';
import 'package:posse_mobile/chat/draft.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/workspace/models.dart';
import 'package:posse_mobile/ui/reicon.dart';
import 'reicon_finder.dart';

/// 只实现对话页用到的那几条 RPC：订阅由测试往里推帧。
class FakeRpc implements PhoneRpc {
  final chat = StreamController<Map<String, Object?>>();
  final tabs = StreamController<Map<String, Object?>>();
  final calls = <String>[];
  Map<String, Object?> Function(Map<String, Object?> params)? readSession;

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async {
    final controller = method == 'nativeChat.subscribe' ? chat : tabs;
    return RpcStream(method, controller.stream, () async {});
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    calls.add(method);
    if (method == 'terminal.send' || method == 'terminal.sendForSession') {
      return {
        'send': {
          'accepted': true,
          'writeSettlement': {'outcome': 'accepted'},
        },
      };
    }
    if (method == 'nativeChat.readSession' && readSession != null) {
      return readSession!(params);
    }
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class FakeModel extends PosseAppModel {
  FakeModel(this.fake)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  final FakeRpc fake;

  @override
  PhoneRpc? get rpc => fake;
}

class _SwitchingRpc extends FakeRpc {
  final _streams = <String, StreamController<Map<String, Object?>>>{};
  final sentSessions = <Object?>[];
  Future<Map<String, Object?>>? sendReply;

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async {
    if (method != 'nativeChat.subscribe') {
      return super.subscribe(method, params);
    }
    final id = params['sessionId'] as String;
    final stream = StreamController<Map<String, Object?>>();
    _streams[id] = stream;
    return RpcStream(id, stream.stream, () async {});
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) {
    if (method == 'terminal.sendForSession') {
      sentSessions.add(params['expectedSessionId']);
      if (sendReply case final reply?) {
        calls.add(method);
        return reply;
      }
    }
    return super.call(method, params, timeout: timeout);
  }

  void snapshot(String id, String body) {
    _streams[id]!.add({
      'type': 'snapshot',
      'messages': [text('reply', 'assistant', body, 4)],
    });
  }
}

class _ImageSendRpc extends _SwitchingRpc {
  final requests = <Map<String, Object?>>[];
  var uploads = 0;

  @override
  Future<T> upload<T>(Future<T> Function() body) => body();

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) {
    if (method == 'clipboard.saveImageAsTempFile') {
      return Future.value({'value': '/tmp/test dir/image-${++uploads}.png'});
    }
    if (method == 'terminal.sendForSession') requests.add(params);
    return super.call(method, params, timeout: timeout);
  }
}

const tab = SessionTab(
  worktreeId: 'w',
  title: 'claude',
  terminalId: 't1',
  agent: 'claude',
  state: 'idle',
  sessionId: 's1',
);

const _antigravityTab = SessionTab(
  worktreeId: 'w',
  title: 'First session',
  terminalId: 't1',
  agent: 'antigravity',
  state: 'idle',
  sessionId: 's1',
);

Map<String, Object?> tabsFrame(
  String state, {
  String agent = 'claude',
  String title = 'claude',
  String? sessionId = 's1',
}) => {
  'type': 'snapshot',
  'tabs': [
    {
      'type': 'terminal',
      'terminal': 't1',
      'title': title,
      'launchAgent': agent,
      'agentStatus': {
        'state': state,
        'agentType': agent,
        if (sessionId != null) 'providerSession': {'id': sessionId},
      },
    },
  ],
};

Map<String, Object?> text(String id, String role, String body, int offset) => {
  'id': id,
  'role': role,
  'source': 'transcript',
  'transcriptOffset': offset,
  'blocks': [
    {'type': 'text', 'text': body},
  ],
};

Map<String, Object?> tool(String id, String call, int offset) => {
  'id': id,
  'role': 'assistant',
  'source': 'transcript',
  'transcriptOffset': offset,
  'blocks': [
    {
      'type': 'tool-call',
      'name': 'Bash',
      'callId': call,
      'input': {'command': 'sleep 8; echo $call'},
    },
  ],
};

String para(int n) =>
    List.generate(6, (i) => '第 $n 段的第 $i 行，用来把一条消息撑高一些。').join('\n');

Future<FakeRpc> pumpChat(
  WidgetTester tester,
  List<Map<String, Object?>> messages, {
  bool hasMore = false,
  int beforeOffset = 0,
}) async {
  tester.view.physicalSize = const Size(1080, 2340);
  tester.view.devicePixelRatio = 3;
  addTearDown(tester.view.reset);
  final fake = FakeRpc();
  final model = FakeModel(fake);
  await tester.pumpWidget(
    MaterialApp(
      home: ChatScreen(model: model, tab: tab),
    ),
  );
  await tester.pump();
  fake.tabs.add(tabsFrame('idle'));
  fake.chat.add({
    'type': 'snapshot',
    'messages': messages,
    'hasMore': hasMore,
    'beforeOffset': beforeOffset,
  });
  await tester.pumpAndSettle();
  return fake;
}

ScrollPosition listPosition(WidgetTester tester) {
  final scrollable = tester.state<ScrollableState>(
    find
        .descendant(
          of: find.byType(ListView),
          matching: find.byType(Scrollable),
        )
        .first,
  );
  return scrollable.position;
}

void main() {
  testWidgets('Antigravity 切换时更换正文并隔离草稿', (tester) async {
    final rpc = _SwitchingRpc();
    await tester.pumpWidget(
      MaterialApp(
        home: ChatScreen(model: FakeModel(rpc), tab: _antigravityTab),
      ),
    );
    await tester.pump();
    rpc.snapshot('s1', 'First transcript');
    await tester.pumpAndSettle();
    expect(find.text('First transcript', findRichText: true), findsOneWidget);
    await tester.enterText(find.byType(TextField), 'First draft');

    rpc.tabs.add(tabsFrame('idle', agent: 'antigravity', sessionId: null));
    await tester.pumpAndSettle();
    expect(find.text('First transcript', findRichText: true), findsNothing);
    expect(find.text('First draft'), findsNothing);

    rpc.tabs.add(tabsFrame('idle', agent: 'antigravity', sessionId: 's2'));
    await tester.pump();
    rpc.snapshot('s1', 'Late old transcript');
    rpc.snapshot('s2', 'Second transcript');
    await tester.pumpAndSettle();
    expect(find.text('Late old transcript', findRichText: true), findsNothing);
    expect(find.text('Second transcript', findRichText: true), findsOneWidget);
    expect(find.text('First draft'), findsNothing);
    await tester.enterText(find.byType(TextField), 'Second message');
    await tester.pump();
    await tester.tap(find.byReicon(Reicons.arrowUp));
    await tester.pumpAndSettle();
    expect(rpc.sentSessions, ['s2']);

    rpc.tabs.add(tabsFrame('idle', agent: 'antigravity'));
    await tester.pumpAndSettle();
    expect(find.text('First draft'), findsOneWidget);
    expect(find.text('Second transcript', findRichText: true), findsNothing);
    await tester.pumpWidget(const SizedBox());
  });

  for (final accepted in [true, false]) {
    testWidgets('切换后按迟到回执整理原会话的草稿（写入成功 $accepted）', (tester) async {
      final reply = Completer<Map<String, Object?>>();
      final rpc = _SwitchingRpc()..sendReply = reply.future;
      await tester.pumpWidget(
        MaterialApp(
          home: ChatScreen(model: FakeModel(rpc), tab: _antigravityTab),
        ),
      );
      await tester.pump();
      final field = find.byType(TextField);
      await tester.enterText(field, 'Original message');
      await tester.pump();
      await tester.tap(find.byReicon(Reicons.arrowUp));
      await tester.pump();
      expect(rpc.sentSessions, ['s1']);

      rpc.tabs.add(tabsFrame('idle', agent: 'antigravity', sessionId: null));
      rpc.tabs.add(tabsFrame('idle', agent: 'antigravity', sessionId: 's2'));
      await tester.pump();
      await tester.enterText(field, 'Other session draft');
      reply.complete({
        'send': {
          'accepted': accepted,
          'writeSettlement': {'outcome': accepted ? 'accepted' : 'refused'},
        },
      });
      await tester.pumpAndSettle();
      expect(
        tester.widget<TextField>(field).controller!.text,
        'Other session draft',
      );

      rpc.tabs.add(tabsFrame('idle', agent: 'antigravity'));
      await tester.pumpAndSettle();
      expect(
        tester.widget<TextField>(field).controller!.text,
        accepted ? '' : 'Original message',
      );
    });
  }

  testWidgets('旧 Mac 拒绝 Antigravity 对话写入时保留输入', (tester) async {
    final reply = Completer<Map<String, Object?>>();
    final rpc = _SwitchingRpc()..sendReply = reply.future;
    await tester.pumpWidget(
      MaterialApp(
        home: ChatScreen(model: FakeModel(rpc), tab: _antigravityTab),
      ),
    );
    await tester.pump();
    final field = find.byType(TextField);
    await tester.enterText(field, 'Keep this draft');
    await tester.pump();
    await tester.tap(find.byReicon(Reicons.arrowUp));
    await tester.pump();
    expect(rpc.sentSessions, ['s1']);
    reply.completeError(RpcException('method_not_found', 'Unknown method'));
    await tester.pumpAndSettle();
    expect(tester.widget<TextField>(field).controller!.text, 'Keep this draft');
    expect(find.text('请更新 Mac 上的 Posse，或切到终端发送。'), findsOneWidget);
    expect(rpc.calls.where((method) => method.startsWith('terminal.send')), [
      'terminal.sendForSession',
    ]);
  });

  testWidgets('Antigravity 分别粘贴图片和说明，发送失败时恢复草稿', (tester) async {
    final reply = Completer<Map<String, Object?>>();
    final rpc = _ImageSendRpc()..sendReply = reply.future;
    await tester.pumpWidget(
      MaterialApp(
        home: ChatScreen(model: FakeModel(rpc), tab: _antigravityTab),
      ),
    );
    await tester.pump();
    final field = find.byType(TextField);
    final insert = tester
        .widget<TextField>(field)
        .contentInsertionConfiguration!
        .onContentInserted;
    for (final png in [
      'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC',
      'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGNgYPgPAAEDAQAIicLsAAAAAElFTkSuQmCC',
    ]) {
      insert(
        KeyboardInsertedContent(
          mimeType: 'image/png',
          uri: '',
          data: base64Decode(png),
        ),
      );
    }
    const caption = '第一行\n第二行';
    await tester.enterText(field, caption);
    await tester.pump();
    await tester.tap(find.byReicon(Reicons.arrowUp));
    await tester.pump();
    final request = rpc.requests.single;
    expect(rpc.uploads, 2);
    expect(request['terminal'], 't1');
    expect(request['expectedSessionId'], 's1');
    expect(request['enter'], isTrue);
    expect(
      (request['rawKeys'] as List<String>).map(
        (key) => utf8.decode(base64Decode(key)),
      ),
      [
        '\x1b[200~/tmp/test\\ dir/image-1.png\x1b[201~',
        '\x1b[200~/tmp/test\\ dir/image-2.png\x1b[201~',
        '\x1b[200~$caption\x1b[201~',
      ],
    );

    reply.complete({
      'send': {
        'accepted': false,
        'writeSettlement': {'outcome': 'refused'},
      },
    });
    await tester.pumpAndSettle();
    expect(tester.widget<TextField>(field).controller!.text, caption);
    rpc.sendReply = null;
    await tester.tap(find.byReicon(Reicons.arrowUp));
    await tester.pumpAndSettle();
    expect(rpc.uploads, 2);
    expect(rpc.requests.length, 2);
    // 非 unknown（refused）不得缓存旧 requestId：重发载荷一致但应生成新的 requestId（P1-1）
    expect(rpc.requests[1]['requestId'], isNot(request['requestId']));
    expect(
      Map<String, Object?>.of(rpc.requests[1])..remove('requestId'),
      Map<String, Object?>.of(request)..remove('requestId'),
    );
  });

  testWidgets('停在中间发送后贴到底部，之后的回复不把它拉回去', (tester) async {
    final messages = <Map<String, Object?>>[
      for (var i = 0; i < 30; i++)
        i.isEven
            ? text('m$i', 'user', para(i), i * 10)
            : text('m$i', 'assistant', para(i), i * 10),
    ];
    final fake = await pumpChat(tester, messages);
    final position = listPosition(tester);
    expect(position.pixels, 0);

    // 往上翻离开底部，底部来新内容，出现「新消息」
    await tester.drag(find.byType(ListView), const Offset(0, 1500));
    await tester.pumpAndSettle();
    expect(position.pixels, greaterThan(500));
    fake.tabs.add(tabsFrame('working'));
    fake.chat.add({
      'type': 'appended',
      'messages': [tool('t1', 'c1', 400)],
    });
    await tester.pumpAndSettle();
    expect(find.text('新消息'), findsOneWidget);

    await tester.enterText(find.byType(TextField), '只读，回复 收到');
    await tester.pump();
    await tester.tap(find.byTooltip('发送'));
    await tester.pump();
    await tester.pump();
    expect(position.pixels, 0, reason: '发送后马上贴底');

    // 服务端陆续推回：用户消息顶掉回显、状态行、回复
    fake.chat.add({
      'type': 'appended',
      'messages': [text('u2', 'user', '只读，回复 收到', 410)],
    });
    await tester.pump(const Duration(milliseconds: 50));
    fake.chat.add({'type': 'status', 'text': 'Percolating…'});
    await tester.pump(const Duration(milliseconds: 50));
    fake.chat.add({
      'type': 'appended',
      'messages': [text('a2', 'assistant', '收到。\n${para(99)}', 420)],
    });
    await tester.pump(const Duration(milliseconds: 50));
    fake.chat.add({'type': 'status', 'text': ''});
    fake.tabs.add(tabsFrame('idle'));
    await tester.pumpAndSettle();
    expect(position.pixels, 0, reason: '回复到了仍然贴底');
    expect(find.text('新消息'), findsNothing);
  });

  testWidgets('停在底部时草稿跟着长，正式消息到了撤掉', (tester) async {
    final messages = <Map<String, Object?>>[
      for (var i = 0; i < 12; i++)
        text('m$i', i.isEven ? 'user' : 'assistant', para(i), i * 10),
    ];
    final fake = await pumpChat(tester, messages);
    final position = listPosition(tester);
    fake.tabs.add(tabsFrame('working'));
    fake.chat.add({'type': 'draft', 'text': '草稿开头'});
    await tester.pumpAndSettle();
    expect(find.text('正在输出'), findsOneWidget);
    expect(find.text('草稿开头'), findsOneWidget);

    // 越写越长，一直贴着底部，最后一行看得见
    final body = StringBuffer('草稿开头');
    for (var i = 0; i < 6; i++) {
      body.write('\n\n${para(100 + i)}');
      fake.chat.add({'type': 'draft', 'text': body.toString()});
      await tester.pumpAndSettle();
      expect(position.pixels, 0);
    }
    final listBottom = tester.getBottomLeft(find.byType(ListView)).dy;
    final last = find.textContaining('第 105 段的第 5 行');
    expect(last, findsOneWidget);
    expect(tester.getBottomLeft(last).dy, lessThanOrEqualTo(listBottom));
    expect(find.text('新消息'), findsNothing);

    // 代码和框线表格用等宽字体
    fake.chat.add({
      'type': 'draft',
      'text': '${body.toString()}\n\n  if err != nil {\n│ a │ b │',
    });
    await tester.pumpAndSettle();
    final code = tester.widget<Text>(find.textContaining('if err != nil'));
    expect(code.style?.fontFamily, monoFamily);

    // 会话文件里的正式回复到了，草稿撤掉
    fake.chat.add({
      'type': 'appended',
      'messages': [text('a1', 'assistant', '正式的回复。', 500)],
    });
    await tester.pumpAndSettle();
    expect(find.text('正在输出'), findsNothing);
    expect(find.text('正式的回复。'), findsOneWidget);
    expect(position.pixels, 0);

    // 电脑推空串也撤掉
    fake.chat.add({'type': 'draft', 'text': '下一段'});
    await tester.pumpAndSettle();
    expect(find.text('正在输出'), findsOneWidget);
    fake.chat.add({'type': 'draft', 'text': ''});
    await tester.pumpAndSettle();
    expect(find.text('正在输出'), findsNothing);
  });

  testWidgets('草稿按 append 接着长，正式回复到了之后的 append 不再画', (tester) async {
    final messages = <Map<String, Object?>>[
      for (var i = 0; i < 4; i++)
        text('m$i', i.isEven ? 'user' : 'assistant', para(i), i * 10),
    ];
    final fake = await pumpChat(tester, messages);
    fake.tabs.add(tabsFrame('working'));
    fake.chat.add({'type': 'draft', 'text': '第一句'});
    fake.chat.add({'type': 'draft', 'append': '，第二句'});
    fake.chat.add({'type': 'draft', 'append': '，第三句'});
    await tester.pumpAndSettle();
    expect(find.text('第一句，第二句，第三句'), findsOneWidget);

    // 正式回复先到，电脑还在往同一块后面加：草稿不再出现
    fake.chat.add({
      'type': 'appended',
      'messages': [text('a1', 'assistant', '第一句，第二句，第三句。', 500)],
    });
    fake.chat.add({'type': 'draft', 'append': '。'});
    await tester.pumpAndSettle();
    expect(find.text('正在输出'), findsNothing);

    // 下一块整段推来，照常画，后面的 append 接在它后面
    fake.chat.add({'type': 'draft', 'text': '下一块'});
    fake.chat.add({'type': 'draft', 'append': '接着写'});
    await tester.pumpAndSettle();
    expect(find.text('下一块接着写'), findsOneWidget);
  });

  test('草稿按段拆开，代码和框线表格单独成等宽段', () {
    final parts = draftParts('第一段\n接着\n\n第二段\n\n  if x {\n\n  }\n│ a │\n尾巴');
    expect(parts.map((p) => (p.mono, p.text)).toList(), [
      (false, '第一段\n接着'),
      (false, '第二段'),
      (true, '  if x {\n\n  }\n│ a │'),
      (false, '尾巴'),
    ]);
  });

  testWidgets('往上翻着看时草稿变长画面不跳', (tester) async {
    final messages = <Map<String, Object?>>[
      for (var i = 0; i < 30; i++)
        text('m$i', i.isEven ? 'user' : 'assistant', para(i), i * 10),
    ];
    final fake = await pumpChat(tester, messages);
    fake.tabs.add(tabsFrame('working'));
    fake.chat.add({'type': 'draft', 'text': para(200)});
    await tester.pumpAndSettle();
    await tester.drag(find.byType(ListView), const Offset(0, 1500));
    await tester.pumpAndSettle();
    final position = listPosition(tester);
    expect(position.pixels, greaterThan(500));

    // 记下正在看的那一行
    var seen = find.byKey(const Key('none'));
    for (var i = 29; i >= 0; i--) {
      final f = find
          .textContaining('第 $i 段的第 3 行', findRichText: true)
          .hitTestable();
      if (f.evaluate().isNotEmpty) {
        // 之后不再要求点得到：「新消息」浮在列表上，可能盖住它
        seen = find.textContaining('第 $i 段的第 3 行', findRichText: true).first;
        break;
      }
    }
    expect(seen, findsOneWidget);
    final top = tester.getTopLeft(seen).dy;
    final body = StringBuffer(para(200));
    for (var i = 0; i < 4; i++) {
      body.write('\n\n${para(300 + i)}');
      fake.chat.add({'type': 'draft', 'text': body.toString()});
      await tester.pumpAndSettle();
      expect(tester.getTopLeft(seen).dy, closeTo(top, 1));
    }
    expect(find.text('新消息'), findsOneWidget);

    // 正式消息换掉草稿时也不跳
    fake.chat.add({
      'type': 'appended',
      'messages': [text('a1', 'assistant', body.toString(), 500)],
    });
    await tester.pumpAndSettle();
    expect(tester.getTopLeft(seen).dy, closeTo(top, 1));
  });

  testWidgets('一直往上翻能看到最早那条消息的开头', (tester) async {
    final messages = <Map<String, Object?>>[
      text('first', 'user', '最开始的提示。${para(0)}', 0),
      for (var i = 1; i < 40; i++)
        i % 3 == 0
            ? text('m$i', 'assistant', para(i), i * 10)
            : tool('t$i', 'c$i', i * 10),
    ];
    await pumpChat(tester, messages);
    for (var i = 0; i < 12; i++) {
      await tester.fling(find.byType(ListView), const Offset(0, 1200), 3000);
      await tester.pumpAndSettle();
    }
    final position = listPosition(tester);
    expect(position.pixels, position.maxScrollExtent);
    final head = find.textContaining('最开始的提示', findRichText: true);
    expect(head, findsWidgets);
    final listTop = tester.getTopLeft(find.byType(ListView)).dy;
    expect(tester.getTopLeft(head.first).dy, greaterThanOrEqualTo(listTop));
  });

  testWidgets('往上翻读进更早的一页后，最早那条的开头也看得见', (tester) async {
    Map<String, Object?> row(int i) => i == 0
        ? text('first', 'user', '最开始的提示。${para(0)}', 0)
        : i % 3 == 0
        ? text('m$i', 'assistant', para(i), i * 10)
        : tool('t$i', 'c$i', i * 10);
    final fake = await pumpChat(
      tester,
      [for (var i = 20; i < 40; i++) row(i)],
      hasMore: true,
      beforeOffset: 200,
    );
    fake.readSession = (params) => {
      'messages': [for (var i = 0; i < 20; i++) row(i)],
      'hasMore': false,
      'beforeOffset': 0,
    };
    for (var i = 0; i < 16; i++) {
      await tester.fling(find.byType(ListView), const Offset(0, 1200), 3000);
      await tester.pumpAndSettle();
    }
    expect(fake.calls, contains('nativeChat.readSession'));
    final position = listPosition(tester);
    expect(position.pixels, position.maxScrollExtent);
    final head = find.textContaining('最开始的提示', findRichText: true);
    expect(head, findsWidgets);
    final listTop = tester.getTopLeft(find.byType(ListView)).dy;
    expect(tester.getTopLeft(head.first).dy, greaterThanOrEqualTo(listTop));
  });

  testWidgets('响应丢失返回 unknown 后原样重发复用同一 requestId，成功后新发换新 ID', (tester) async {
    final sendParams = <Map<String, Object?>>[];
    var failFirst = true;
    final rpc = _RetrySendRpc(
      onSend: (params) async {
        sendParams.add(Map<String, Object?>.from(params));
        if (failFirst) {
          failFirst = false;
          throw RpcException('timeout', 'lost ack');
        }
        return {
          'send': {
            'accepted': true,
            'writeSettlement': {'outcome': 'accepted'},
          },
        };
      },
    );
    await tester.pumpWidget(
      MaterialApp(
        home: ChatScreen(model: FakeModel(rpc), tab: tab),
      ),
    );
    await tester.pump();

    final field = find.byType(TextField);
    await tester.enterText(field, 'Retry same message');
    await tester.pump();
    await tester.tap(find.byReicon(Reicons.arrowUp));
    await tester.pumpAndSettle();

    // 首次超时返回 unknown，草稿保留在输入框中
    expect(tester.widget<TextField>(field).controller!.text, 'Retry same message');
    expect(sendParams.length, 1);
    final firstReqId = sendParams[0]['requestId'] as String?;
    expect(firstReqId, isNotNull);
    expect(firstReqId, isNotEmpty);

    // 原样重试必须携带同一个 requestId 触发服务端 60s 幂等去重
    await tester.tap(find.byReicon(Reicons.arrowUp));
    await tester.pumpAndSettle();
    expect(sendParams.length, 2);
    expect(sendParams[1]['requestId'], firstReqId);
    expect(tester.widget<TextField>(field).controller!.text, isEmpty);

    // 成功后再次发送相同文案应生成新的 requestId，避免吞掉用户有意的重复发言
    await tester.enterText(field, 'Retry same message');
    await tester.pump();
    await tester.tap(find.byReicon(Reicons.arrowUp));
    await tester.pumpAndSettle();
    expect(sendParams.length, 3);
    expect(sendParams[2]['requestId'], isNot(firstReqId));
  });

  testWidgets('unknown 回填后用户清空再输入同文案或会话流推进时均失效旧 requestId（P1-1）', (tester) async {
    final sendParams = <Map<String, Object?>>[];
    var nextOutcome = 'unknown';
    final rpc = _RetrySendRpc(
      onSend: (params) async {
        sendParams.add(Map<String, Object?>.from(params));
        if (nextOutcome == 'unknown') {
          throw RpcException('timeout', 'lost ack');
        }
        if (nextOutcome == 'refused') {
          return {
            'send': {
              'accepted': false,
              'writeSettlement': {'outcome': 'refused'},
            },
          };
        }
        return {
          'send': {
            'accepted': true,
            'writeSettlement': {'outcome': 'accepted'},
          },
        };
      },
    );
    await tester.pumpWidget(
      MaterialApp(
        home: ChatScreen(model: FakeModel(rpc), tab: tab),
      ),
    );
    await tester.pump();

    final field = find.byType(TextField);
    // 1. 首次发「继续」返回 unknown 并回填输入框
    await tester.enterText(field, '继续');
    await tester.pump();
    await tester.tap(find.byReicon(Reicons.arrowUp));
    await tester.pumpAndSettle();
    expect(tester.widget<TextField>(field).controller!.text, '继续');
    final req1 = sendParams[0]['requestId'] as String;

    // 2. 用户手动清空再重新输入「继续」：不得复用旧 req1，必须生成新 requestId
    await tester.enterText(field, '');
    await tester.pump();
    await tester.enterText(field, '继续');
    await tester.pump();
    nextOutcome = 'unknown';
    await tester.tap(find.byReicon(Reicons.arrowUp));
    await tester.pumpAndSettle();
    final req2 = sendParams[1]['requestId'] as String;
    expect(req2, isNot(req1));

    // 3. 收到 nativeChat 增量用户消息（说明此前发送实际已落盘），旧 req2 立即失效
    rpc.chat.add({
      'type': 'appended',
      'messages': [text('u-arrived', 'user', '继续', 100)],
    });
    await tester.pumpAndSettle();
    nextOutcome = 'refused';
    await tester.tap(find.byReicon(Reicons.arrowUp));
    await tester.pumpAndSettle();
    final req3 = sendParams[2]['requestId'] as String;
    expect(req3, isNot(req2));

    // 4. 非 unknown（refused）不得缓存旧 requestId，直接再次点击重发应生成全新 req4
    nextOutcome = 'accepted';
    await tester.tap(find.byReicon(Reicons.arrowUp));
    await tester.pumpAndSettle();
    final req4 = sendParams[3]['requestId'] as String;
    expect(req4, isNot(req3));
  });

  testWidgets('预算参数透传，加载更早页失败后展示重试且退避期内不死循环', (tester) async {
    tester.view.physicalSize = const Size(1080, 2340);
    tester.view.devicePixelRatio = 3;
    addTearDown(tester.view.reset);

    final subParams = <Map<String, Object?>>[];
    final pageParams = <Map<String, Object?>>[];
    var shouldFail = true;
    final rpc = _BudgetChatRpc(
      onSubscribe: (p) => subParams.add(Map<String, Object?>.from(p)),
      onReadSession: (p) {
        pageParams.add(Map<String, Object?>.from(p));
        if (shouldFail) {
          throw RpcException('internal', 'older page boom');
        }
        return {
          'messages': [text('old-1', 'user', '手动重试后拉回的早期消息。', 0)],
          'hasMore': false,
          'beforeOffset': 0,
        };
      },
    );
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChatScreen(model: FakeModel(rpc), tab: tab),
      ),
    );
    await tester.pump();
    expect(subParams, hasLength(1));
    expect(subParams.first['units'], 80);
    expect(subParams.first['maxRaw'], 800);
    expect(subParams.first['alignTurn'], isTrue);

    rpc.chat.add({
      'type': 'snapshot',
      'messages': [
        for (var i = 1; i <= 18; i++)
          text('m$i', i.isEven ? 'assistant' : 'user', para(i), i * 10),
      ],
      'hasMore': true,
      'beforeOffset': 10,
    });
    await tester.pumpAndSettle();

    // 上滑进入 480px 预加载区即触发并失败；继续滑到视觉顶部露出「重试」按钮，且退避期内不重复发请求
    for (var i = 0; i < 12 && pageParams.isEmpty; i++) {
      await tester.fling(find.byType(ListView), const Offset(0, 1200), 3000);
      await tester.pumpAndSettle();
    }
    expect(pageParams, hasLength(1));
    expect(pageParams.first['units'], 60);
    expect(pageParams.first['maxRaw'], 600);
    expect(pageParams.first['alignTurn'], isTrue);

    for (var i = 0; i < 6 && find.text('重试').evaluate().isEmpty; i++) {
      await tester.fling(find.byType(ListView), const Offset(0, 1200), 3000);
      await tester.pumpAndSettle();
    }
    expect(find.text('重试'), findsOneWidget);
    expect(pageParams, hasLength(1));

    // 手动点击「重试」立刻清退避并拉回更早页
    shouldFail = false;
    await tester.tap(find.text('重试'));
    await tester.pumpAndSettle();
    expect(pageParams, hasLength(2));
    expect(find.textContaining('手动重试后拉回的早期消息', findRichText: true), findsWidgets);
  });

  testWidgets('贴底收到 appended 不把工具密集会话截回 40 条触发裁窗重拉循环', (tester) async {
    tester.view.physicalSize = const Size(1080, 2340);
    tester.view.devicePixelRatio = 3;
    addTearDown(tester.view.reset);

    var readCalls = 0;
    final rpc = _BudgetChatRpc(
      onSubscribe: (_) {},
      onReadSession: (_) {
        readCalls++;
        return {'messages': <Object?>[], 'hasMore': false, 'beforeOffset': 0};
      },
    );
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChatScreen(model: FakeModel(rpc), tab: tab),
      ),
    );
    await tester.pump();

    // 首屏 snapshot 返回 120 条（含大量折叠工具步），hasMore=false
    rpc.chat.add({
      'type': 'snapshot',
      'messages': [
        text('u-0', 'user', '请检查全部模块', 0),
        for (var i = 1; i <= 118; i++) tool('t-$i', 'c-$i', i * 10),
        text('a-0', 'assistant', '正在汇总结果', 1190),
      ],
      'hasMore': false,
      'beforeOffset': 0,
    });
    await tester.pumpAndSettle();
    expect(readCalls, 0);

    // 贴底陆续收到 appended：窗口上限 800 不应裁掉首屏 120 条，更不得触发 readSession 死循环
    rpc.chat.add({
      'type': 'appended',
      'messages': [tool('t-119', 'c-119', 1200)],
    });
    await tester.pumpAndSettle();
    expect(readCalls, 0);
    expect(find.textContaining('请检查全部模块', findRichText: true), findsWidgets);
  });
}

class _BudgetChatRpc extends FakeRpc {
  _BudgetChatRpc({required this.onSubscribe, required this.onReadSession});

  final void Function(Map<String, Object?> params) onSubscribe;
  final Map<String, Object?> Function(Map<String, Object?> params) onReadSession;

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) {
    if (method == 'nativeChat.subscribe') {
      onSubscribe(params);
    }
    return super.subscribe(method, params);
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    if (method == 'nativeChat.readSession') {
      calls.add(method);
      return onReadSession(params);
    }
    return super.call(method, params, timeout: timeout);
  }
}

class _RetrySendRpc extends FakeRpc {
  _RetrySendRpc({required this.onSend});
  final Future<Map<String, Object?>> Function(Map<String, Object?> params) onSend;

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) {
    if (method == 'terminal.send') {
      calls.add(method);
      return onSend(params);
    }
    return super.call(method, params, timeout: timeout);
  }
}
