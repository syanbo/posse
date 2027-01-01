import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/task_jump.dart';
import 'package:posse_mobile/discussions/api.dart';
import 'package:posse_mobile/discussions/models.dart';
import 'package:posse_mobile/discussions/room.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';

final _png1x1 = base64Decode(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8/5+hHgAHggJ/PchI7wAAAABJRU5ErkJggg==',
);

class _FakeDiscRpc implements PhoneRpc {
  final calls = <({String method, DiscJson params})>[];
  Future<DiscJson> Function(String method, DiscJson params)? handler;

  @override
  Future<DiscJson> call(
    String method,
    DiscJson params, {
    Duration? timeout,
  }) async {
    calls.add((method: method, params: Map<String, Object?>.of(params)));
    if (handler != null) return handler!(method, params);
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _FakeDiscModel extends PosseAppModel {
  _FakeDiscModel(this._rpc, {HostStatusInfo? hostStatus})
    : _host = hostStatus,
      super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  final _FakeDiscRpc _rpc;
  final HostStatusInfo? _host;

  @override
  PhoneRpc? get rpc => _rpc;

  @override
  HostStatusInfo? get hostStatus => _host;

  @override
  String? get activeId => 'mac-disc';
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
    'DiscussionState clears queuedDrafts on omitempty poll and never wipes top-level live dock on history paging (Stage 5A Nit-2)',
    () async {
      var mode = 'initial';
      final state = DiscussionState((method, params) async {
        expect(method, 'show');
        if (mode == 'initial') {
          return {
            'discussion': {'key': 'r1', 'rev': 10, 'msgSeq': 20},
            'messages': [
              {'id': 'm20', 'seq': 20, 'kind': 'user', 'body': 'latest'},
            ],
            'members': [
              {'id': 'mb1', 'name': 'Keke', 'agent': 'claude'},
            ],
            'queuedDrafts': [
              {
                'id': 'dq1',
                'body': 'queued local',
                'createdAt': '2026-12-25T10:00:00Z',
              },
            ],
            'queuePaused': true,
            'queuePauseReason': 'stopped',
            'queuePauseErrorText': '已暂停',
            'memberTasks': {
              'mb1': {
                'runningCount': 1,
                'items': [
                  {
                    'id': 'worker:k_11223344',
                    'kind': 'worker',
                    'status': 'running',
                    'command': 'run tests',
                  },
                ],
              },
            },
            'memberTodos': {
              'mb1': [
                {'content': 'step 1', 'status': 'in_progress'},
              ],
            },
            'memberContext': {
              'mb1': {'known': true, 'percent': 42, 'used': 84000, 'window': 200000},
            },
            'more': true,
            'moreAfter': false,
          };
        }
        if (mode == 'history') {
          // 历史翻页响应不含顶层实时停靠字段
          return {
            'discussion': {'key': 'r1', 'rev': 10, 'msgSeq': 20},
            'messages': [
              {'id': 'm10', 'seq': 10, 'kind': 'user', 'body': 'older'},
            ],
            'more': false,
          };
        }
        // since>0 增量轮询：队列排空，Go omitempty 省略 queuedDrafts / memberTasks / memberTodos
        return {
          'discussion': {'key': 'r1', 'rev': 11, 'msgSeq': 20},
          'messages': <Object?>[],
        };
      }, 'r1');
      addTearDown(state.dispose);

      // 1. 首屏加载
      await state.page();
      expect(state.queuedDrafts, hasLength(1));
      expect(state.queuePaused, isTrue);
      expect(state.memberTasks['mb1']?.runningCount, 1);
      expect(state.memberTodos['mb1'], hasLength(1));
      expect(state.memberContext['mb1']?.percent, 42);

      // 2. before>0 历史翻页：严禁覆盖清空顶层实时停靠字段
      mode = 'history';
      await state.page(before: 20);
      expect(state.messages.map((m) => m['id']), ['m10', 'm20']);
      expect(state.queuedDrafts, hasLength(1));
      expect(state.queuePaused, isTrue);
      expect(state.memberTasks['mb1']?.runningCount, 1);
      expect(state.memberTodos['mb1'], hasLength(1));
      expect(state.memberContext['mb1']?.percent, 42);

      // 3. since>0 增量轮询队列排空（omitempty 省略键）：必须固定清零
      mode = 'drained';
      await state.poll();
      expect(state.queuedDrafts, isEmpty);
      expect(state.queuePaused, isFalse);
      expect(state.memberTasks, isEmpty);
      expect(state.memberTodos, isEmpty);
      expect(state.memberContext, isEmpty);
    },
  );

  test(
    'mergeDiscQueueEntries orders paused external-first and unpaused by timestamp/queueOrder stably',
    () {
      final drafts = <DiscJson>[
        {
          'id': 'd1',
          'target': 'mb1',
          'body': 'local early',
          'createdAt': '2026-12-25T10:00:01Z',
        },
        {
          'id': 'd2',
          'target': 'mb1',
          'body': 'local late',
          'createdAt': '2026-12-25T10:00:05Z',
        },
      ];
      final execs = <DiscJson>[
        {
          'id': 'x_run',
          'member': 'mb1',
          'state': 'running',
          'owner': 'self',
          'createdAt': '2026-12-25T09:59:50Z',
        },
        {
          'id': 'x_ext',
          'member': 'mb1',
          'state': 'queued',
          'owner': 'self',
          'createdAt': '2026-12-25T10:00:03Z',
        },
      ];

      // 暂停态：外部飞书 ExecQueued 排在前面（且可抢占），暂停中的本地草稿排在后面
      final paused = mergeDiscQueueEntries(
        queuedDrafts: drafts,
        executions: execs,
        queuePaused: true,
        self: 'self',
      );
      expect(paused.map((e) => e.id), ['x_ext', 'd1', 'd2']);
      expect(paused.first.canPreempt, isTrue);

      // 非暂停态：按真实时间戳归并 d1(01s) -> x_ext(03s) -> d2(05s)，且排在 d1 后的外部项不可绕过抢占
      final active = mergeDiscQueueEntries(
        queuedDrafts: drafts,
        executions: execs,
        queuePaused: false,
        self: 'self',
      );
      expect(active.map((e) => e.id), ['d1', 'x_ext', 'd2']);
      expect(active[1].canPreempt, isFalse);
    },
  );

  testWidgets(
    'DiscussionRoom soft-stops without confirmation dialog, recalls attachments without re-upload, and guards old daemon against losing recalled images',
    (t) async {
      final rpc = _FakeDiscRpc();
      final model = _FakeDiscModel(rpc);
      addTearDown(model.dispose);

      var queueEnqueued = false;
      var oldDaemonMode = false;
      DiscJson? lastEnqueueParams;

      rpc.handler = (method, params) async {
        switch (method) {
          case 'discussion.show':
            return {
              'discussion': {
                'key': 'room_q',
                'title': 'Keke',
                'status': 'active',
                'botId': 'bot_1',
                'rev': 5,
                'msgSeq': 1,
              },
              'members': [
                {
                  'id': 'mb1',
                  'name': 'Keke',
                  'agent': 'claude',
                  'botId': 'bot_1',
                  'owner': 'self',
                },
              ],
              'messages': [
                {
                  'id': 'm1',
                  'seq': 1,
                  'kind': 'user',
                  'body': '跑一下检查',
                  'target': 'mb1',
                  'execution': 'ex1',
                  'createdAt': '2026-12-25T10:00:00Z',
                },
              ],
              'executions': [
                {
                  'id': 'ex1',
                  'message': 'm1',
                  'member': 'mb1',
                  'agent': 'claude',
                  'state': 'running',
                  'owner': 'self',
                },
              ],
              'queuedDrafts': queueEnqueued
                  ? const <Object?>[]
                  : [
                      {
                        'id': 'dq_1',
                        'body': '补充看这张图',
                        'createdAt': '2026-12-25T10:00:05Z',
                        'attachments': [
                          {
                            'id': 'att_1',
                            'name': 'ui.png',
                            'type': 'image/png',
                            'size': 68,
                          },
                        ],
                      },
                    ],
              'memberContext': {
                'mb1': {
                  'known': true,
                  'percent': 28,
                  'used': 56000,
                  'window': 200000,
                },
              },
              'more': false,
              'moreAfter': false,
            };
          case 'discussion.attachment.thumb':
            return {'content': _png1x1, 'width': 1, 'height': 1};
          case 'discussion.stop':
            return {'stopped': true};
          case 'discussion.queue.recall':
            queueEnqueued = true;
            return {
              'discussion': 'room_q',
              'recalledToken': 'rtok_abc',
              'item': {
                'id': 'dq_1',
                'body': '补充看这张图',
                'attachments': [
                  {
                    'id': 'att_1',
                    'name': 'ui.png',
                    'type': 'image/png',
                    'size': 68,
                  },
                ],
              },
              'queuedDrafts': const <Object?>[],
            };
          case 'discussion.queue.enqueue':
            if (oldDaemonMode) {
              throw RpcException('method_not_found', 'Unknown method');
            }
            lastEnqueueParams = Map<String, Object?>.of(params);
            return {
              'discussion': 'room_q',
              'queuedDrafts': [
                {'id': 'dq_2', 'body': params['body']},
              ],
            };
          default:
            return {};
        }
      };

      await t.pumpWidget(
        _wrapZh(
          DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room_q',
            self: 'self',
          ),
        ),
      );
      await t.pump();
      await t.pump(const Duration(milliseconds: 200));

      // 1. 点击输入卡红方块 ■ 直接调用 discussion.stop，零确认弹框
      expect(find.byKey(const Key('chat-stop-button')), findsOneWidget);
      await t.tap(find.byKey(const Key('chat-stop-button')));
      await t.pump();
      await t.pump(const Duration(milliseconds: 100));
      expect(find.byType(AlertDialog), findsNothing);
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'discussion.stop' && c.params['execution'] == 'ex1',
        ),
        isTrue,
      );

      // 2. 点击排队托盘 ✎ 召回（discussion.queue.recall），通过 recalledToken 拉缩略图并保留草稿
      await t.tap(find.byKey(const Key('chat-queue-recall-dq_1')));
      await t.pump();
      await t.pump(const Duration(milliseconds: 200));
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'discussion.queue.recall' &&
              c.params['id'] == 'dq_1',
        ),
        isTrue,
      );
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'discussion.attachment.thumb' &&
              c.params['recalledToken'] == 'rtok_abc' &&
              c.params['attachment'] == 'att_1',
        ),
        isTrue,
      );

      // 3. 遇到老版本 daemon 返回 method_not_found 且携带召回附件：保留草稿提示错误，绝不丢图也不降级调 post
      oldDaemonMode = true;
      await t.tap(find.byTooltip('发送'));
      await t.pump();
      await t.pump(const Duration(milliseconds: 100));
      expect(
        rpc.calls.where((c) => c.method == 'discussion.post'),
        isEmpty,
      );
      expect(find.textContaining('不支持召回附件'), findsOneWidget);

      // 4. 新版本 daemon 恢复后重新提交：透传 recalledAttachments，零重新上传
      oldDaemonMode = false;
      final state = t.state(find.byType(DiscussionRoom)) as dynamic;
      state.discQueueUnsupported = false;
      await t.tap(find.byTooltip('发送'));
      await t.pump();
      await t.pump(const Duration(milliseconds: 100));
      expect(
        rpc.calls.where((c) => c.method.startsWith('discussion.upload.')),
        isEmpty,
      );
      expect(lastEnqueueParams?['recalledAttachments'], [
        {'token': 'rtok_abc', 'attachmentId': 'att_1'},
      ]);

      await t.pumpWidget(const SizedBox());
      await t.pump();
    },
  );

  testWidgets(
    'Scheme A renders 1:1 direct bot minimalist empty state & duration divider vs Feishu group layout + Card 2.0 zoom table & task chip',
    (t) async {
      // 场景 A：1:1 机器人直聊极简空态（仅图标 + 机器人名）
      final rpc1 = _FakeDiscRpc()
        ..handler = (method, params) async {
          if (method == 'discussion.show') {
            return {
              'discussion': {
                'key': 'dm_empty',
                'title': 'Keke',
                'status': 'active',
                'botId': 'bot_1',
                'rev': 1,
                'msgSeq': 0,
              },
              'members': [
                {
                  'id': 'mb1',
                  'name': 'Keke',
                  'agent': 'claude',
                  'botId': 'bot_1',
                  'owner': 'self',
                },
              ],
              'messages': const <Object?>[],
              'executions': const <Object?>[],
            };
          }
          return {};
        };
      final model1 = _FakeDiscModel(rpc1);
      addTearDown(model1.dispose);
      await t.pumpWidget(
        _wrapZh(
          DiscussionRoom(
            api: DiscussionApi(model1),
            room: 'dm_empty',
            self: 'self',
          ),
        ),
      );
      await t.pumpAndSettle();
      expect(find.text('还没有消息'), findsNothing);
      expect(find.text('Keke'), findsAtLeastNWidgets(2)); // AppBar + 极简空态

      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();

      // 场景 B：飞书群方案 A（同事左对齐无冗余「飞书群」标签 + Card 2.0 宽表放大预览 + k_xxx 芯片跳转）
      final rpc2 = _FakeDiscRpc()
        ..handler = (method, params) async {
          switch (method) {
            case 'discussion.show':
              return {
                'discussion': {
                  'key': 'group_a',
                  'title': '线上排查群',
                  'status': 'active',
                  'botId': 'bot_1',
                  'lark': true,
                  'larkChatType': 'group',
                  'rev': 3,
                  'msgSeq': 3,
                },
                'members': [
                  {
                    'id': 'mb1',
                    'name': 'Keke',
                    'agent': 'claude',
                    'botId': 'bot_1',
                    'owner': 'self',
                  },
                ],
                'messages': [
                  {
                    'id': 'm1',
                    'seq': 1,
                    'kind': 'user',
                    'authorId': 'lark:ou_peer1',
                    'authorName': '陈默',
                    'body': '请看下 k_deadbeef',
                    'target': 'mb1',
                    'execution': 'x1',
                    'createdAt': '2026-12-25T10:00:00Z',
                  },
                  {
                    'id': 'm2',
                    'seq': 2,
                    'kind': 'reply',
                    'authorMember': 'mb1',
                    'authorName': 'Keke',
                    'authorAgent': 'claude',
                    'execution': 'x1',
                    'body': '已定位根因，详见 k_deadbeef',
                    'createdAt': '2026-12-25T10:00:25Z',
                  },
                  {
                    'id': 'm_card',
                    'seq': 3,
                    'kind': 'user',
                    'authorId': 'lark:cli_ops',
                    'authorName': 'OpsBot',
                    'createdAt': '2026-12-25T10:01:00Z',
                    'card': {
                      'source': 'OpsBot',
                      'title': '发布状态总览',
                      'headerColor': 'purple',
                      'headerTags': ['灰度中'],
                      'tables': [
                        {
                          'columns': ['集群', '实例', 'QPS', '错误率'],
                          'rows': [
                            ['cn-sh-1', 'web-01', '1280', '0.01%'],
                          ],
                        },
                      ],
                      'fallback': '原始兜底文本内容',
                    },
                  },
                ],
                'executions': [
                  {
                    'id': 'x1',
                    'message': 'm1',
                    'member': 'mb1',
                    'reply': 'm2',
                    'state': 'done',
                    'startedAt': '2026-12-25T10:00:00Z',
                    'endedAt': '2026-12-25T10:00:25Z',
                  },
                ],
              };
            case 'task.show':
              return {
                'id': 'k_deadbeef',
                'title': '排查报告',
                'status': 'done',
                'hasReport': true,
              };
            case 'task.report.read':
              return {
                'taskId': 'k_deadbeef',
                'name': 'report.md',
                'content': '根因已修复。',
                'size': 15,
              };
            default:
              return {};
          }
        };
      final model2 = _FakeDiscModel(rpc2);
      addTearDown(model2.dispose);
      await t.pumpWidget(
        _wrapZh(
          DiscussionRoom(
            api: DiscussionApi(model2),
            room: 'group_a',
            self: 'self',
          ),
        ),
      );
      await t.pumpAndSettle();

      // 耗时 >= 10s 展示居中轻分割线「用时 25s」
      expect(find.text('用时 25s'), findsOneWidget);
      // 卡片 2.0 原始文本折叠与展开
      expect(find.text('查看原始文本'), findsOneWidget);
      await t.tap(find.text('查看原始文本'));
      await t.pumpAndSettle();
      expect(find.text('原始兜底文本内容'), findsOneWidget);

      // 点击宽表「放大表格」进入全屏表格预览页
      await t.tap(find.byKey(const Key('disc-card-zoom-table-m_card-0')));
      await t.pumpAndSettle();
      expect(find.text('cn-sh-1'), findsOneWidget);
      expect(find.text('1280'), findsOneWidget);
      Navigator.of(t.element(find.byType(Scaffold).last)).pop();
      await t.pumpAndSettle();

      // 点击消息中的 k_deadbeef 芯片打开只读报告页
      await t.tap(find.byKey(const Key('task-chip-k_deadbeef')).first);
      await t.pumpAndSettle();
      expect(find.byType(TaskReportScreen), findsOneWidget);
      expect(find.text('根因已修复。'), findsOneWidget);

      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
    },
  );

  testWidgets(
    'DiscussionRoom degrades discussion.queue.enqueue to discussion.post on old daemon method_not_found when no recalled attachments exist',
    (t) async {
      final rpc = _FakeDiscRpc();
      final model = _FakeDiscModel(rpc);
      addTearDown(model.dispose);

      rpc.handler = (method, params) async {
        if (method == 'discussion.show') {
          return {
            'discussion': {
              'key': 'room_old',
              'title': 'LegacyBot',
              'status': 'active',
              'botId': 'bot_1',
              'rev': 2,
              'msgSeq': 1,
            },
            'members': [
              {
                'id': 'mb1',
                'name': 'LegacyBot',
                'agent': 'claude',
                'botId': 'bot_1',
                'owner': 'self',
              },
            ],
            'messages': [
              {
                'id': 'm1',
                'seq': 1,
                'kind': 'user',
                'body': '任务中',
                'target': 'mb1',
                'execution': 'ex1',
                'createdAt': '2026-12-25T10:00:00Z',
              },
            ],
            'executions': [
              {
                'id': 'ex1',
                'message': 'm1',
                'member': 'mb1',
                'agent': 'claude',
                'state': 'running',
                'owner': 'self',
              },
            ],
          };
        }
        if (method == 'discussion.queue.enqueue') {
          throw RpcException('method_not_found', 'Unknown method');
        }
        if (method == 'discussion.post') {
          return {'message': {'id': 'm2'}};
        }
        return {};
      };

      await t.pumpWidget(
        _wrapZh(
          DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room_old',
            self: 'self',
          ),
        ),
      );
      await t.pump();
      await t.pump(const Duration(milliseconds: 200));

      await t.enterText(find.byType(TextField), '老常驻进程降级直发');
      await t.pump();
      await t.tap(find.byTooltip('发送'));
      await t.pump();
      await t.pump(const Duration(milliseconds: 200));

      expect(
        rpc.calls.any((c) => c.method == 'discussion.queue.enqueue'),
        isTrue,
      );
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'discussion.post' &&
              c.params['body'] == '老常驻进程降级直发',
        ),
        isTrue,
      );

      await t.pumpWidget(const SizedBox());
      await t.pump();
    },
  );
}
