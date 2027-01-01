import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/chat.dart';
import 'package:posse_mobile/chat/dock_widgets.dart';
import 'package:posse_mobile/chat/markdown_view.dart';
import 'package:posse_mobile/chat/send.dart';
import 'package:posse_mobile/chat/task_jump.dart';
import 'package:posse_mobile/history/history.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/workspace/models.dart';

/// 1x1 合法 PNG 字节，供安全图片缩略图与预览测试使用。
final _png1x1 = base64Decode(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8/5+hHgAHggJ/PchI7wAAAABJRU5ErkJggg==',
);

class _UnifiedChatRpc implements PhoneRpc {
  final chatFrames = StreamController<Map<String, Object?>>.broadcast();
  final tabFrames = StreamController<Map<String, Object?>>.broadcast();
  final calls = <({String method, Map<String, Object?> params})>[];
  Map<String, Object?>? lastSubscribeParams;
  Future<Map<String, Object?>> Function(
    String method,
    Map<String, Object?> params,
  )?
  onCall;

  @override
  final E2eeSession session = E2eeSession(
    id: Uint8List(16),
    sendKey: Uint8List(32),
    recvKey: Uint8List(32),
    transcriptHash: Uint8List(32),
  );

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async {
    if (method == 'nativeChat.subscribe') {
      lastSubscribeParams = Map<String, Object?>.of(params);
      return RpcStream(method, chatFrames.stream, () async {});
    }
    if (method == 'session.tabs.subscribe') {
      return RpcStream(method, tabFrames.stream, () async {});
    }
    return RpcStream(method, const Stream.empty(), () async {});
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    calls.add((method: method, params: Map<String, Object?>.of(params)));
    if (onCall != null) return onCall!(method, params);
    return {};
  }

  void disposeStreams() {
    unawaited(chatFrames.close());
    unawaited(tabFrames.close());
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _UnifiedModel extends PosseAppModel {
  _UnifiedModel(this._rpc, {HostStatusInfo? hostStatus})
    : _host = hostStatus,
      super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  final _UnifiedChatRpc _rpc;
  final HostStatusInfo? _host;

  @override
  PhoneRpc? get rpc => _rpc;

  @override
  HostStatusInfo? get hostStatus => _host;

  @override
  String? get activeId => 'mac-unified';
}

Widget _wrapZh(Widget home) => MaterialApp(
  theme: posseTheme(Brightness.light),
  locale: const Locale('zh'),
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: home,
);

void main() {
  setUp(() => SharedPreferences.setMockInitialValues({}));

  test(
    'protocol declares chatQueue & chatExtras capabilities and HostStatusInfo detects both forms',
    () {
      expect(posseCapabilities, contains(chatQueueCapability));
      expect(posseCapabilities, contains(chatExtrasCapability));

      final fromServerCaps = HostStatusInfo(
        serverCapabilities: {'posse.chatQueue.v1', 'posse.chatExtras.v1'},
      );
      expect(fromServerCaps.chatQueueSupported, isTrue);
      expect(fromServerCaps.chatExtrasSupported, isTrue);

      final fromHostCaps = HostStatusInfo(
        capabilities: {'chatQueue', 'chatExtras'},
      );
      expect(fromHostCaps.chatQueueSupported, isTrue);
      expect(fromHostCaps.chatExtrasSupported, isTrue);

      final legacy = HostStatusInfo(
        serverCapabilities: {'posse.discussions.v1'},
      );
      expect(legacy.chatQueueSupported, isFalse);
      expect(legacy.chatExtrasSupported, isFalse);
    },
  );

  test(
    'k_[0-9a-f]{8} strict word boundary excludes URLs, paths, extensions, prefixes, and 9-hex',
    () {
      // 合法独立词边界（含中文邻接、括号、句末句点）
      expect(
        findTaskIdMatches('请查看 k_1234abcd 和 (k_deadbeef)，末尾 k_00ffaa11.').map(
          (m) => m.id,
        ),
        ['k_1234abcd', 'k_deadbeef', 'k_00ffaa11'],
      );
      // 排除 URL、路径、扩展名、前缀与超长 hex
      const excluded = [
        'https://example.com/tasks/k_1234abcd',
        'www.example.com/k_1234abcd',
        '.posse/tasks/k_1234abcd/report.md',
        'docs\\k_1234abcd\\summary.md',
        'k_1234abcd.md',
        'foo.k_1234abcd',
        'pk_1234abcd',
        'k_1234abcde',
        'k_1234ABCD',
      ];
      for (final sample in excluded) {
        expect(findTaskIdMatches(sample), isEmpty, reason: '应排除: $sample');
      }
      // 软停按键字节：grok 为 Ctrl-C，其余为 Escape
      expect(softStopKeyBytes('grok'), [0x03]);
      expect(softStopKeyBytes('claude'), [0x1b]);
      expect(softStopKeyBytes('codex'), [0x1b]);
    },
  );

  testWidgets(
    'MarkdownView skips k_xxx inside explicit Markdown links and fires callback on standalone chips',
    (t) async {
      final tapped = <String>[];
      await t.pumpWidget(
        _wrapZh(
          Scaffold(
            body: MarkdownView(
              '请查 k_11223344，忽略 [k_aabbccdd](https://example.com/k_aabbccdd) 与 .posse/tasks/k_99887766/report.md',
              onTapTaskId: tapped.add,
            ),
          ),
        ),
      );
      expect(find.byKey(const Key('task-chip-k_11223344')), findsOneWidget);
      expect(find.byKey(const Key('task-chip-k_aabbccdd')), findsNothing);
      expect(find.byKey(const Key('task-chip-k_99887766')), findsNothing);

      await t.tap(find.byKey(const Key('task-chip-k_11223344')));
      await t.pump();
      expect(tapped, ['k_11223344']);
    },
  );

  testWidgets(
    'ChatScreen subscribes with terminal, renders todos/tasks/permission/queue dock stack, recalls image+file without re-upload, and soft-stops without dialog',
    (t) async {
      final rpc = _UnifiedChatRpc();
      addTearDown(rpc.disposeStreams);
      final model = _UnifiedModel(rpc);
      addTearDown(model.dispose);

      Map<String, Object?>? lastEnqueueParams;
      rpc.onCall = (method, params) async {
        switch (method) {
          case 'session.chat.image':
            return {
              'content': _png1x1,
              'mime': 'image/png',
              'width': 1,
              'height': 1,
            };
          case 'session.chat.context':
            return {
              'known': true,
              'detailed': true,
              'totalTokens': 32000,
              'maxTokens': 200000,
              'percent': 16,
              'categories': [
                {
                  'id': 'messages',
                  'name': 'Messages',
                  'tokens': 20000,
                  'kind': 'used',
                },
              ],
            };
          case 'session.chat.queue.sendNow':
            return {
              'queue': {'paused': false, 'items': <Object?>[]},
            };
          case 'session.chat.queue.resume':
            return {
              'queue': {'paused': false, 'items': <Object?>[]},
            };
          case 'session.chat.queue.remove':
            if (params['skipCleanup'] == true) {
              return {
                'removed': {
                  'id': 'q1',
                  'caption': '请一起看图和日志',
                  'attachments': [
                    {
                      'name': 'shot.png',
                      'isImage': true,
                      'handle': 'qatt_img_1',
                      'imageRef': 'img_ref_1',
                    },
                    {
                      'name': 'trace.log',
                      'isImage': false,
                      'handle': 'qatt_file_2',
                    },
                  ],
                },
                'queue': {'paused': true, 'items': <Object?>[]},
              };
            }
            return {
              'queue': {'paused': false, 'items': <Object?>[]},
            };
          case 'session.chat.queue.enqueue':
            lastEnqueueParams = Map<String, Object?>.of(params);
            return {
              'queue': {
                'paused': true,
                'items': [
                  {
                    'id': 'q2',
                    'caption': params['caption'] ?? '',
                    'attachments': params['attachments'] ?? const <Object?>[],
                  },
                ],
              },
            };
          case 'task.show':
            return {
              'id': 'k_11223344',
              'title': '回归报告',
              'status': 'done',
              'hasReport': true,
            };
          case 'task.report.read':
            return {
              'taskId': 'k_11223344',
              'name': 'report.md',
              'content': '# 验收通过\n\n全部绿灯。',
              'size': 24,
            };
          default:
            return {'accepted': true};
        }
      };

      const tab = SessionTab(
        worktreeId: 'p1::w1',
        title: 'Dev',
        terminalId: 'term_1',
        agent: 'claude',
        state: 'working',
        sessionId: 'sess_1',
      );

      await t.pumpWidget(
        _wrapZh(ChatScreen(model: model, tab: tab)),
      );
      await t.pump();
      await t.pump(const Duration(milliseconds: 500));

      // 1. 订阅携带 terminal + (agent, sessionId)
      expect(rpc.lastSubscribeParams?['terminal'], 'term_1');
      expect(rpc.lastSubscribeParams?['agent'], 'claude');
      expect(rpc.lastSubscribeParams?['sessionId'], 'sess_1');

      // 2. 推送消息（含 k_xxx 芯片与 image-ref 块）、todos、多级 tasks、paused queue
      rpc.chatFrames.add({
        'type': 'snapshot',
        'hasMore': false,
        'messages': [
          {
            'id': 'm1',
            'role': 'assistant',
            'blocks': [
              {'type': 'text', 'text': '已完成子任务 k_11223344 并截图：'},
              {
                'type': 'image-ref',
                'imageRef': 'msg_img_1',
                'text': 'screenshot.png',
              },
            ],
          },
        ],
      });
      rpc.chatFrames.add({
        'type': 'todos',
        'items': [
          {'content': '编写单测', 'status': 'in_progress'},
          {'content': '提交代码', 'status': 'pending'},
        ],
      });
      rpc.chatFrames.add({
        'type': 'tasks',
        'runningCount': 2,
        'items': [
          {
            'id': 'worker:k_11223344',
            'kind': 'worker',
            'status': 'running',
            'command': '一级派发',
            'depth': 0,
            'terminalId': 'term_w1',
          },
          {
            'id': 'sub_2',
            'kind': 'subagent',
            'status': 'running',
            'command': '二级子代理',
            'depth': 1,
          },
        ],
      });
      rpc.chatFrames.add({
        'type': 'queue',
        'paused': true,
        'pauseReason': 'stopped',
        'pauseErrorText': '发送中断，已暂停',
        'items': [
          {
            'id': 'q1',
            'caption': '请一起看图和日志',
            'attachments': [
              {
                'name': 'shot.png',
                'isImage': true,
                'handle': 'qatt_img_1',
                'imageRef': 'img_ref_1',
              },
              {
                'name': 'trace.log',
                'isImage': false,
                'handle': 'qatt_file_2',
              },
            ],
          },
        ],
      });
      await t.pump();
      await t.pump(const Duration(milliseconds: 100));

      // 验证 Todo、多级任务缩进、排队托盘暂停提示与 image-ref 安全缩略图均渲染
      expect(find.byType(ChatTodoBar), findsOneWidget);
      expect(find.byType(ChatTasksBar), findsOneWidget);
      expect(find.byType(ChatQueueTray), findsOneWidget);
      expect(find.text('编写单测'), findsAtLeastNWidgets(1));
      expect(find.text('一级派发'), findsAtLeastNWidgets(1));
      expect(find.text('二级子代理'), findsOneWidget);
      expect(find.text('发送中断，已暂停'), findsOneWidget);
      expect(find.byKey(const Key('chat-image-ref-msg_img_1')), findsOneWidget);
      expect(find.byType(WorkingRow), findsOneWidget);

      // 3. 挂起审批卡（含 blockedSegments + allowRoundEligible）时自动隐藏行内 WorkingRow
      rpc.chatFrames.add({
        'type': 'permission',
        'requestId': 'perm_live_1',
        'tool': 'Bash',
        'fullCommand': 'rm -rf /tmp/demo && echo ok',
        'blockedSegments': ['rm -rf'],
        'ruleLabel': 'Bash(echo)',
        'allowRoundEligible': true,
      });
      await t.pump();
      expect(find.byType(ChatPermissionDock), findsOneWidget);
      expect(find.byType(WorkingRow), findsNothing);
      expect(
        find.byKey(const Key('chat-perm-allow_round-perm_live_1')),
        findsOneWidget,
      );

      // 点击「本轮允许」发送 agent.permission.decide(allow_round)
      final roundBtn = find.byKey(
        const Key('chat-perm-allow_round-perm_live_1'),
      );
      await t.ensureVisible(roundBtn);
      await t.pump();
      await t.tap(roundBtn);
      await t.pump();
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'agent.permission.decide' &&
              c.params['requestId'] == 'perm_live_1' &&
              c.params['behavior'] == 'allow_round',
        ),
        isTrue,
      );

      // 4. 红方块软停：直接发送 Escape（0x1b），零确认弹框
      await t.tap(find.byKey(const Key('chat-stop-button')));
      await t.pump();
      expect(find.byType(AlertDialog), findsNothing);
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'terminal.send' &&
              c.params['terminal'] == 'term_1' &&
              c.params['enter'] == false,
        ),
        isTrue,
      );

      // 5. 召回排队消息（✎ -> remove(skipCleanup: true)），保留图片与非图片 handle 免重传再入队
      final recallBtn = find.byKey(const Key('chat-queue-recall-q1'));
      await t.ensureVisible(recallBtn);
      await t.pump();
      await t.tap(recallBtn);
      await t.pump();
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'session.chat.queue.remove' &&
              c.params['itemId'] == 'q1' &&
              c.params['skipCleanup'] == true,
        ),
        isTrue,
      );
      expect(find.text('trace.log'), findsOneWidget);

      // 再次点击发送：走 session.chat.queue.enqueue，透传原 handle/imageRef，不触发 upload，绝不传 path
      final uploadsBefore = rpc.calls
          .where((c) => c.method.startsWith('session.chat.upload.'))
          .length;
      await t.tap(find.byTooltip('发送'));
      await t.pump();
      final uploadsAfter = rpc.calls
          .where((c) => c.method.startsWith('session.chat.upload.'))
          .length;
      expect(uploadsAfter, uploadsBefore);
      expect(lastEnqueueParams, isNotNull);
      final sentAtts =
          (lastEnqueueParams!['attachments']! as List).cast<Map<String, Object?>>();
      expect(sentAtts, hasLength(2));
      expect(sentAtts[0]['handle'], 'qatt_img_1');
      expect(sentAtts[0]['imageRef'], 'img_ref_1');
      expect(sentAtts[0].containsKey('path'), isFalse);
      expect(sentAtts[1]['handle'], 'qatt_file_2');
      expect(sentAtts[1]['isImage'], isFalse);
      expect(sentAtts[1].containsKey('path'), isFalse);

      // 6. 点击暂停胶囊「继续发送」触发 session.chat.queue.resume
      final resumeBtn = find.byKey(const Key('chat-queue-resume'));
      await t.ensureVisible(resumeBtn);
      await t.pump();
      await t.tap(resumeBtn);
      await t.pump();
      expect(
        rpc.calls.any((c) => c.method == 'session.chat.queue.resume'),
        isTrue,
      );

      // 6b. 测试 sendNow 与 delete(skipCleanup: false)
      rpc.chatFrames.add({
        'type': 'queue',
        'paused': false,
        'items': [
          {'id': 'q3', 'caption': '立即发这条'},
          {'id': 'q4', 'caption': '删掉这条'},
        ],
      });
      await t.pump();
      final sendNowBtn = find.byKey(const Key('chat-queue-send-q3'));
      await t.ensureVisible(sendNowBtn);
      await t.pump();
      await t.tap(sendNowBtn);
      await t.pump();
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'session.chat.queue.sendNow' &&
              c.params['itemId'] == 'q3',
        ),
        isTrue,
      );

      rpc.chatFrames.add({
        'type': 'queue',
        'paused': false,
        'items': [
          {'id': 'q4', 'caption': '删掉这条'},
        ],
      });
      await t.pump();
      final removeBtn = find.byKey(const Key('chat-queue-remove-q4'));
      await t.ensureVisible(removeBtn);
      await t.pump();
      await t.tap(removeBtn);
      await t.pump();
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'session.chat.queue.remove' &&
              c.params['itemId'] == 'q4' &&
              c.params['skipCleanup'] == false,
        ),
        isTrue,
      );

      // 6c. 全部 Todo 完成后 4s 自动退场
      rpc.chatFrames.add({
        'type': 'todos',
        'items': [
          {'content': '编写单测', 'status': 'completed'},
          {'content': '提交代码', 'status': 'completed'},
        ],
      });
      await t.pump();
      expect(find.byType(ChatTodoBar), findsOneWidget);
      await t.pump(const Duration(seconds: 4));
      await t.pump();
      expect(find.byType(ChatTodoBar), findsNothing);

      // 7. 点击正文 k_11223344 芯片 -> task.show -> hasReport 打开只读报告页（task.report.read）
      final chip = find.byKey(const Key('task-chip-k_11223344'));
      await t.ensureVisible(chip);
      await t.pump();
      await t.tap(chip);
      await t.pumpAndSettle();
      expect(find.byType(TaskReportScreen), findsOneWidget);
      expect(find.text('验收通过'), findsOneWidget);

      await t.pumpWidget(const SizedBox());
      await t.pump();
    },
  );

  testWidgets(
    'ChatScreen degrades session.chat.queue.enqueue & session.chat.context gracefully on old daemon method_not_found',
    (t) async {
      final rpc = _UnifiedChatRpc();
      addTearDown(rpc.disposeStreams);
      final model = _UnifiedModel(rpc);
      addTearDown(model.dispose);

      rpc.onCall = (method, params) async {
        if (method == 'session.chat.queue.enqueue' ||
            method == 'session.chat.context') {
          throw RpcException('method_not_found', 'Unknown method: $method');
        }
        if (method == 'session.context') {
          return {'known': true, 'percent': 35, 'used': 70000, 'window': 200000};
        }
        if (method == 'terminal.send') {
          return {'accepted': true};
        }
        return {};
      };

      const tab = SessionTab(
        worktreeId: 'p1::w1',
        title: 'Legacy',
        terminalId: 'term_legacy',
        agent: 'claude',
        state: 'working',
        sessionId: 'sess_legacy',
      );

      await t.pumpWidget(_wrapZh(ChatScreen(model: model, tab: tab)));
      await t.pump();
      await t.pump(const Duration(milliseconds: 500));

      // session.chat.context 遇 method_not_found 自动回退到 session.context
      expect(
        rpc.calls.any((c) => c.method == 'session.context'),
        isTrue,
      );

      // 忙碌发送时 session.chat.queue.enqueue 返回 method_not_found -> 自动降级回 terminal.send
      await t.enterText(find.byType(TextField), '老版本测试消息');
      await t.pump();
      await t.tap(find.byTooltip('发送'));
      await t.pump();
      await t.pump();
      expect(
        rpc.calls.any((c) => c.method == 'session.chat.queue.enqueue'),
        isTrue,
      );
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'terminal.send' &&
              c.params['text'] == '老版本测试消息',
        ),
        isTrue,
      );

      await t.pumpWidget(const SizedBox());
      await t.pump();
    },
  );

  testWidgets(
    'openTaskById jumps to HistorySessionScreen when report is absent and nativeSessionId exists',
    (t) async {
      final rpc = _UnifiedChatRpc();
      addTearDown(rpc.disposeStreams);
      final model = _UnifiedModel(rpc);
      addTearDown(model.dispose);

      rpc.onCall = (method, params) async {
        if (method == 'task.show') {
          return {
            'id': 'k_22334455',
            'title': '历史任务',
            'status': 'done',
            'agent': 'codex',
            'nativeSessionId': 'hist_sess_9',
            'hasReport': false,
            'workerRunning': false,
          };
        }
        if (method == 'nativeChat.readSession') {
          return {'hasMore': false, 'messages': <Object?>[]};
        }
        return {};
      };

      await t.pumpWidget(
        _wrapZh(
          Builder(
            builder: (context) => Scaffold(
              body: ElevatedButton(
                onPressed: () => unawaited(
                  openTaskById(context, model, 'k_22334455'),
                ),
                child: const Text('Go'),
              ),
            ),
          ),
        ),
      );
      await t.tap(find.text('Go'));
      await t.pumpAndSettle();
      expect(find.byType(HistorySessionScreen), findsOneWidget);
      await t.pumpWidget(const SizedBox());
      await t.pump();
    },
  );
}
