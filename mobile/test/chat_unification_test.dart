import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/chat.dart';
import 'package:posse_mobile/chat/chat_image.dart';
import 'package:posse_mobile/chat/composer_attachments.dart';
import 'package:posse_mobile/chat/context_meter.dart';
import 'package:posse_mobile/chat/dock_widgets.dart';
import 'package:posse_mobile/chat/markdown_view.dart';
import 'package:posse_mobile/chat/send.dart';
import 'package:posse_mobile/chat/task_jump.dart';
import 'package:posse_mobile/history/history.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/terminal/terminal_draft_store.dart';
import 'package:posse_mobile/ui/loading.dart';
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

  final _UnifiedChatRpc? _rpc;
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
        'todos': [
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

      // Nit-1：对话页顶栏不重复渲染 ContextMeter，仅保留底栏 ContextGaugeButton
      expect(find.byType(ContextMeter), findsNothing);
      expect(find.byKey(const Key('chat-context-gauge')), findsOneWidget);

      // 验证 Todo（来自 Go 端 'todos' 键）、多级任务缩进、排队托盘暂停提示与 image-ref 安全缩略图均渲染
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

      // 6c. 全部 Todo 完成后 4s 自动退场（使用 Go 真实键名 'todos'）
      rpc.chatFrames.add({
        'type': 'todos',
        'todos': [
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

  testWidgets(
    'MarkdownView renders GFM tables cleanly with k_xxx chips inside table cells and adjacent inline code (P1-5)',
    (t) async {
      final tapped = <String>[];
      await t.pumpWidget(
        _wrapZh(
          Scaffold(
            body: MarkdownView(
              '前缀ID`k_55667788`后缀\n\n'
              '| Task | Status |\n'
              '| --- | --- |\n'
              '| k_1234abcd | done |\n'
              '| k_deadbeef | running |',
              onTapTaskId: tapped.add,
            ),
          ),
        ),
      );
      expect(find.byType(Table), findsOneWidget);
      expect(find.byKey(const Key('task-chip-k_55667788')), findsOneWidget);
      expect(find.byKey(const Key('task-chip-k_1234abcd')), findsOneWidget);
      expect(find.byKey(const Key('task-chip-k_deadbeef')), findsOneWidget);

      await t.tap(find.byKey(const Key('task-chip-k_1234abcd')));
      await t.tap(find.byKey(const Key('task-chip-k_55667788')));
      await t.pump();
      expect(tapped, ['k_1234abcd', 'k_55667788']);
    },
  );

  test(
    'SessionDraft persists queueHandle/queueImageRef/localPath and ChatImageCache enforces byte LRU & bucket normalization (P1-4, P2-1)',
    () async {
      final draft = SessionDraft(
        text: 'recalled draft',
        attachments: [
          ComposerAttachment(
            name: 'shot.png',
            isImage: true,
            queueHandle: 'qatt_h1',
            queueImageRef: 'qimg_r1',
            refNumber: 1,
          ),
          ComposerAttachment(
            name: 'spec.pdf',
            isImage: false,
            localPath: '/tmp/spec.pdf',
            remotePath: '/remote/spec.pdf',
            refNumber: 2,
          ),
        ],
        updatedAt: 1000,
      );
      final json = draft.toPersistJson();
      final restored = SessionDraft.fromPersistJson(json);
      expect(restored, isNotNull);
      expect(restored!.attachments, hasLength(2));
      expect(restored.attachments[0].queueHandle, 'qatt_h1');
      expect(restored.attachments[0].queueImageRef, 'qimg_r1');
      expect(restored.attachments[1].localPath, '/tmp/spec.pdf');

      // ChatImageCache：128 与 256 合并为 256 档（仅触发 1 次 RPC），超字节预算时按 LRU 淘汰最旧条目
      final rpc = _UnifiedChatRpc();
      addTearDown(rpc.disposeStreams);
      rpc.onCall = (method, params) async {
        expect(method, 'session.chat.image');
        return {
          'content': Uint8List(10),
          'mime': 'image/png',
          'width': 10,
          'height': 10,
        };
      };
      final cache = ChatImageCache(() => rpc, maxBytes: 15);
      await cache.load(handle: 'h1', maxPx: 128);
      await cache.load(handle: 'h1', maxPx: 256);
      expect(rpc.calls, hasLength(1));
      expect(rpc.calls.single.params['maxPx'], 256);
      await cache.load(handle: 'h2', maxPx: 256); // 10 + 10 > 15 -> 淘汰 h1
      await cache.load(handle: 'h1', maxPx: 256); // 重新拉取 h1
      expect(rpc.calls, hasLength(3));
    },
  );

  testWidgets(
    'ChatScreen reuses queue requestId on unknown timeout retry, clears terminalId for ended image-ref, and prevents overflow on landscape keyboard (P1-3, P1-4, P2-2)',
    (t) async {
      final rpc = _UnifiedChatRpc();
      addTearDown(rpc.disposeStreams);
      final model = _UnifiedModel(rpc);
      addTearDown(model.dispose);

      var failTimeout = true;
      rpc.onCall = (method, params) async {
        if (method == 'session.chat.queue.enqueue') {
          if (failTimeout) {
            throw RpcException('timeout', 'network timeout');
          }
          return {
            'queue': {
              'paused': false,
              'items': [
                {'id': 'q_ok', 'caption': params['caption'] ?? ''},
              ],
            },
          };
        }
        if (method == 'session.chat.image') {
          return {
            'content': _png1x1,
            'mime': 'image/png',
            'width': 1,
            'height': 1,
          };
        }
        return {};
      };

      const tab = SessionTab(
        worktreeId: 'p1::w1',
        title: 'Retry & Landscape',
        terminalId: 'term_r1',
        agent: 'claude',
        state: 'working',
        sessionId: 'sess_r1',
      );

      // 1. 横屏 844×390 + 200px 软键盘，同时打开四栏停靠栈 + 超长 sourceTag，零 RenderFlex overflow
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.light),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: MediaQuery(
            data: const MediaQueryData(
              size: Size(844, 390),
              viewInsets: EdgeInsets.only(bottom: 200),
            ),
            child: ChatScreen(model: model, tab: tab),
          ),
        ),
      );
      await t.pump();
      await t.pump(const Duration(milliseconds: 500));

      rpc.chatFrames.add({
        'type': 'todos',
        'todos': [
          {'content': '横屏测试', 'status': 'in_progress'},
        ],
      });
      rpc.chatFrames.add({
        'type': 'tasks',
        'runningCount': 1,
        'items': [
          {
            'id': 'worker:k_99887766',
            'kind': 'worker',
            'status': 'running',
            'command': 'bg task',
          },
        ],
      });
      rpc.chatFrames.add({
        'type': 'permission',
        'requestId': 'perm_land_1',
        'tool': 'Bash',
        'fullCommand': 'echo ok',
      });
      rpc.chatFrames.add({
        'type': 'queue',
        'paused': false,
        'items': [
          {'id': 'q_land', 'caption': '横屏排队消息'},
        ],
      });
      await t.pump();
      expect(t.takeException(), isNull);

      // 2. 入队超时返回 unknown 后原样重试复用同一 requestId，改字后换新 requestId
      await t.enterText(find.byType(TextField), '幂等测试消息');
      await t.pump();
      await t.tap(find.byTooltip('发送'));
      await t.pump();
      final firstId = rpc.calls
          .lastWhere((c) => c.method == 'session.chat.queue.enqueue')
          .params['requestId'];
      expect(firstId, isNotNull);

      // 原样重试 -> 复用同一 requestId
      await t.tap(find.byTooltip('发送'));
      await t.pump();
      final retryId = rpc.calls
          .lastWhere((c) => c.method == 'session.chat.queue.enqueue')
          .params['requestId'];
      expect(retryId, firstId);

      // 用户改字 -> 失效旧 requestId，生成新 ID 并成功入队
      failTimeout = false;
      await t.enterText(find.byType(TextField), '改字后的新消息');
      await t.pump();
      await t.tap(find.byTooltip('发送'));
      await t.pump();
      final editedId = rpc.calls
          .lastWhere((c) => c.method == 'session.chat.queue.enqueue')
          .params['requestId'];
      expect(editedId, isNot(firstId));

      // 3. 终端标记 parked/ended 后渲染 image-ref，session.chat.image 不再传旧 terminalId（P2-2）
      rpc.calls.clear();
      rpc.tabFrames.add({
        'type': 'tabs',
        'tabs': [
          {
            'terminalId': 'term_r1',
            'title': 'Retry & Landscape',
            'agent': 'claude',
            'state': 'done',
            'sessionId': 'sess_r1',
            'parked': true,
          },
        ],
      });
      rpc.chatFrames.add({
        'type': 'snapshot',
        'hasMore': false,
        'messages': [
          {
            'id': 'm_end_img',
            'role': 'assistant',
            'blocks': [
              {'type': 'image-ref', 'imageRef': 'ended_img_1', 'text': 'a.png'},
            ],
          },
        ],
      });
      await t.pump();
      await t.pump(const Duration(milliseconds: 100));
      final imgCalls = rpc.calls
          .where((c) => c.method == 'session.chat.image')
          .toList();
      expect(imgCalls, isNotEmpty);
      expect(imgCalls.last.params.containsKey('terminal'), isFalse);
      expect(imgCalls.last.params['sessionId'], 'sess_r1');

      await t.pumpWidget(const SizedBox());
      await t.pump();
    },
  );

  testWidgets(
    'ChatScreen enqueues busy message with attachment and includes rawText alongside text and caption',
    (t) async {
      final rpc = _UnifiedChatRpc();
      addTearDown(rpc.disposeStreams);
      rpc.onCall = (method, params) async {
        switch (method) {
          case 'session.chat.queue.upload':
            return {'staged': 'staged_att_1'};
          case 'session.chat.queue.enqueue':
            return {
              'queue': {
                'paused': false,
                'items': [
                  {
                    'id': 'q_att_1',
                    'caption': params['caption'] ?? params['text'] ?? '',
                    'attachments': [
                      {'id': 'a1', 'name': 'photo.png', 'isImage': true},
                    ],
                  },
                ],
              },
            };
          default:
            return {};
        }
      };

      final model = _UnifiedModel(
        rpc,
        hostStatus: const HostStatusInfo(
          serverCapabilities: {'posse.chatQueue.v1', 'posse.chatExtras.v1'},
        ),
      );
      addTearDown(model.dispose);

      // 预写入一条带本地图片字节的草稿附件（通过召回队列还原到输入卡再入队验证）
      const tab = SessionTab(
        terminalId: 'term_raw_1',
        worktreeId: 'wt_1',
        title: 'RawText Queue',
        agent: 'claude',
        state: 'working',
        sessionId: 'sess_raw_1',
      );

      await t.pumpWidget(_wrapZh(ChatScreen(model: model, tab: tab)));
      await t.pump();
      await t.pump(const Duration(milliseconds: 100));

      // 先经召回给输入卡带上一张图片附件与文字，再重新入队验证 rawText 透传
      rpc.chatFrames.add({
        'type': 'queue',
        'paused': false,
        'items': [
          {
            'id': 'q_seed',
            'caption': '附带文字说明',
            'attachments': [
              {
                'id': 'att_1',
                'name': 'shot.png',
                'isImage': true,
                'handle': 'hmac_handle_1',
              },
            ],
          },
        ],
      });
      await t.pump();
      await t.pump(const Duration(milliseconds: 100));

      // 点击撤回编辑，将附件与文字回填到输入框
      rpc.onCall = (method, params) async {
        if (method == 'session.chat.queue.recall') {
          return {
            'item': {
              'id': 'q_seed',
              'text': '附带文字说明',
              'caption': '附带文字说明',
              'attachments': [
                {
                  'id': 'att_1',
                  'name': 'shot.png',
                  'isImage': true,
                  'handle': 'hmac_handle_1',
                },
              ],
            },
            'queue': {'paused': false, 'items': const <Object?>[]},
          };
        }
        if (method == 'session.chat.queue.enqueue') {
          return {
            'queue': {
              'paused': false,
              'items': [
                {'id': 'q_next', 'caption': params['rawText'] ?? ''},
              ],
            },
          };
        }
        return {};
      };

      await t.tap(find.byKey(const Key('chat-queue-recall-q_seed')));
      await t.pumpAndSettle();

      await t.tap(find.byTooltip('发送'));
      await t.pumpAndSettle();

      final enqueueCall = rpc.calls.lastWhere(
        (c) => c.method == 'session.chat.queue.enqueue',
      );
      expect(enqueueCall.params['rawText'], '附带文字说明');
      expect(enqueueCall.params['text'], '附带文字说明');
      expect(enqueueCall.params['caption'], '附带文字说明');
      expect(enqueueCall.params['attachments'], isA<List>());
      expect((enqueueCall.params['attachments']! as List).length, 1);

      await t.pumpWidget(const SizedBox());
      await t.pump();
    },
  );

  testWidgets(
    'showChatContextBreakdownSheet handles disconnected and legacy host without initState FlutterError',
    (t) async {
      // 1. 断连（rpc == null）打开弹层：0 异常且显示断连错误，不永久转圈
      final offlineModel = _UnifiedModel(null);
      addTearDown(offlineModel.dispose);

      await t.pumpWidget(
        _wrapZh(
          Builder(
            builder: (context) => Scaffold(
              body: TextButton(
                onPressed: () => unawaited(
                  showChatContextBreakdownSheet(
                    context,
                    model: offlineModel,
                    terminalId: 'term_offline',
                  ),
                ),
                child: const Text('open-offline'),
              ),
            ),
          ),
        ),
      );
      await t.tap(find.text('open-offline'));
      await t.pumpAndSettle();
      expect(t.takeException(), isNull);
      expect(find.byKey(const Key('chat-context-breakdown-sheet')), findsOneWidget);
      expect(find.byType(HexSpinner), findsNothing);
      final zh = lookupAppLocalizations(const Locale('zh'));
      expect(find.text(zh.errorNotConnected), findsOneWidget);

      Navigator.of(t.element(find.byKey(const Key('chat-context-breakdown-sheet')))).pop();
      await t.pumpAndSettle();

      // 2. 旧服务端（无 posse.chatExtras.v1）且无 fallback agent/sessionId：0 异常且退出转圈展示错误
      final legacyRpc = _UnifiedChatRpc();
      addTearDown(legacyRpc.disposeStreams);
      final legacyModel = _UnifiedModel(
        legacyRpc,
        hostStatus: const HostStatusInfo(serverCapabilities: {}),
      );
      addTearDown(legacyModel.dispose);

      await t.pumpWidget(
        _wrapZh(
          Builder(
            builder: (context) => Scaffold(
              body: TextButton(
                onPressed: () => unawaited(
                  showChatContextBreakdownSheet(
                    context,
                    model: legacyModel,
                    terminalId: 'term_legacy',
                  ),
                ),
                child: const Text('open-legacy'),
              ),
            ),
          ),
        ),
      );
      await t.tap(find.text('open-legacy'));
      await t.pumpAndSettle();
      expect(t.takeException(), isNull);
      expect(find.byKey(const Key('chat-context-breakdown-sheet')), findsOneWidget);
      expect(find.byType(HexSpinner), findsNothing);
      expect(legacyRpc.calls, isEmpty);
    },
  );

  testWidgets(
    'ChatQueueTray._row does not overflow on 375pt viewport with 4 thumbs, sourceTag, syncToLark, and all 3 actions',
    (t) async {
      t.view.physicalSize = const Size(375, 812);
      t.view.devicePixelRatio = 1.0;
      addTearDown(t.view.reset);

      var sent = 0;
      var recalled = 0;
      var removed = 0;
      await t.pumpWidget(
        _wrapZh(
          Scaffold(
            body: Align(
              alignment: Alignment.bottomCenter,
              child: ChatQueueTray(
                entries: [
                  ChatQueueTrayEntry(
                    id: 'q_375',
                    summary: '这是一条非常长的排队消息摘要用来验证 375pt 屏幕不会横向溢出',
                    sourceTag: '飞书群同步来源很长',
                    syncToLark: true,
                    canSendNow: true,
                    canRecall: true,
                    thumbs: [
                      for (var i = 0; i < 4; i++)
                        ChatQueueTrayThumb(
                          label: 'img_$i.png',
                          thumbKey: 'k_$i',
                          loadThumb: () async => _png1x1,
                        ),
                    ],
                  ),
                ],
                paused: false,
                collapsed: false,
                onToggle: () {},
                onSendNow: (_) => sent++,
                onRecall: (_) => recalled++,
                onRemove: (_) => removed++,
              ),
            ),
          ),
        ),
      );
      await t.pumpAndSettle();
      expect(t.takeException(), isNull);

      await t.tap(find.byKey(const Key('chat-queue-send-q_375')));
      await t.tap(find.byKey(const Key('chat-queue-recall-q_375')));
      await t.tap(find.byKey(const Key('chat-queue-remove-q_375')));
      await t.pump();
      expect(sent, 1);
      expect(recalled, 1);
      expect(removed, 1);
    },
  );

  testWidgets(
    'ChatContextBreakdownSheet localizes all categories and sections in Chinese, uses distinct colors for cached vs new input, and avoids full bar or duplicate 211K when maxTokens == 0',
    (t) async {
      final rpc = _UnifiedChatRpc();
      addTearDown(rpc.disposeStreams);
      rpc.onCall = (method, params) async {
        if (method == 'session.chat.context') {
          return {
            'known': true,
            'model': 'gpt-5.4',
            'maxTokens': 0,
            'totalTokens': 211000,
            'categories': [
              {
                'id': 'cached_input',
                'name': 'Cached input',
                'tokens': 180000,
                'kind': 'used',
              },
              {
                'id': 'new_input',
                'name': 'New input',
                'tokens': 31000,
                'kind': 'used',
              },
            ],
            'sections': [
              {
                'id': 'mcp_servers',
                'name': 'MCP servers',
                'count': 2,
                'items': [
                  {'name': 'lark'},
                  {'name': 'github'},
                ],
              },
              {
                'id': 'memory_files',
                'name': 'Memory files',
                'count': 1,
                'items': [
                  {'name': 'AGENTS.md'},
                ],
              },
              {
                'id': 'skills',
                'name': 'Skills',
                'count': 3,
                'items': [
                  {'name': 'posse-verify'},
                ],
              },
            ],
          };
        }
        return {};
      };
      final model = _UnifiedModel(
        rpc,
        hostStatus: const HostStatusInfo(
          serverCapabilities: {'posse.chatExtras.v1'},
        ),
      );
      addTearDown(model.dispose);

      await t.pumpWidget(
        _wrapZh(
          Builder(
            builder: (context) => Scaffold(
              body: TextButton(
                onPressed: () => unawaited(
                  showChatContextBreakdownSheet(
                    context,
                    model: model,
                    terminalId: 'term_ctx_zh',
                  ),
                ),
                child: const Text('open-ctx'),
              ),
            ),
          ),
        ),
      );
      await t.tap(find.text('open-ctx'));
      await t.pumpAndSettle();

      // 5 处英文硬编码全部本地化
      expect(find.textContaining('Cached input'), findsNothing);
      expect(find.textContaining('New input'), findsNothing);
      expect(find.textContaining('MCP servers'), findsNothing);
      expect(find.textContaining('Memory files'), findsNothing);
      expect(find.textContaining('Skills'), findsNothing);

      expect(find.text('缓存输入'), findsOneWidget);
      expect(find.text('新增输入'), findsOneWidget);
      expect(find.text('MCP 服务 (2)'), findsOneWidget);
      expect(find.text('记忆文件 (1)'), findsOneWidget);
      expect(find.text('技能 (3)'), findsOneWidget);

      // maxTokens == 0：不渲染满格蓝进度条，且顶部不重复显示 211K
      expect(find.byKey(const Key('chat-context-progress-bar')), findsNothing);
      expect(find.text('已用 211K'), findsOneWidget);
      expect(find.text('211K'), findsNothing);

      // cached_input 与 new_input 的图例色点颜色明显区分
      final cachedRow = find.ancestor(
        of: find.text('缓存输入'),
        matching: find.byType(Row),
      );
      final newRow = find.ancestor(
        of: find.text('新增输入'),
        matching: find.byType(Row),
      );
      final cachedDot = t.widget<Container>(
        find.descendant(of: cachedRow.first, matching: find.byType(Container)).first,
      );
      final newDot = t.widget<Container>(
        find.descendant(of: newRow.first, matching: find.byType(Container)).first,
      );
      final cachedColor = (cachedDot.decoration! as BoxDecoration).color;
      final newColor = (newDot.decoration! as BoxDecoration).color;
      expect(cachedColor, isNot(equals(newColor)));
    },
  );
}
