import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/dock_widgets.dart';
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

  testWidgets(
    'ChatQueueTray renders only queuedDrafts without duplicating ExecQueued, removes promoted draft on sendNow while keeping paused drafts, and hides when empty',
    (t) async {
      // 1. 校验 discIsFirstPendingForMember 优先按 queueOrder 判定队首
      final orderExecs = <DiscJson>[
        {
          'id': 'x_mid',
          'member': 'mb1',
          'state': 'queued',
          'createdAt': '2026-12-25T10:00:15Z',
        },
        {
          'id': 'x_top',
          'member': 'mb1',
          'state': 'queued',
          'createdAt': '2026-12-25T10:00:30Z',
          'queueOrder': DateTime.utc(2026, 12, 25, 10, 0, 10)
              .millisecondsSinceEpoch,
        },
      ];
      expect(discIsFirstPendingForMember(orderExecs, 'mb1', 'x_top'), isTrue);
      expect(discIsFirstPendingForMember(orderExecs, 'mb1', 'x_mid'), isFalse);

      // 2. 端到端渲染：托盘仅渲染 queuedDrafts、不重复显示外部 ExecQueued；
      // sendNow 推进首条后即使仍处于 ExecQueued 也只出现在正文区而不滞留托盘首行，剩余暂停草稿仍留托盘；
      // 正文区 ExecQueued 保留「排队中 / 中止前序并执行 / 取消」，清空草稿后托盘完全隐藏。
      final rpc = _FakeDiscRpc();
      final model = _FakeDiscModel(rpc);
      addTearDown(model.dispose);

      var drafts = <DiscJson>[
        {
          'id': 'dq_1',
          'body': '首条待推草稿',
          'createdAt': '2026-12-25T10:00:05Z',
        },
        {
          'id': 'dq_2',
          'body': '剩余暂停草稿',
          'createdAt': '2026-12-25T10:00:10Z',
        },
      ];
      var queuePaused = true;
      final msgs = <DiscJson>[
        {
          'id': 'm1',
          'seq': 1,
          'kind': 'user',
          'body': '运行中的任务',
          'target': 'mb1',
          'execution': 'x_run',
          'createdAt': '2026-12-25T10:00:00Z',
        },
        {
          'id': 'm_ext',
          'seq': 2,
          'kind': 'user',
          'authorId': 'lark:ou_peer',
          'authorName': '飞书同事',
          'body': '外部飞书排队项',
          'target': 'mb1',
          'execution': 'x_ext',
          'createdAt': '2026-12-25T10:00:03Z',
        },
      ];
      final execs = <DiscJson>[
        {
          'id': 'x_run',
          'message': 'm1',
          'member': 'mb1',
          'agent': 'claude',
          'state': 'running',
          'owner': 'self',
          'createdAt': '2026-12-25T10:00:00Z',
        },
        {
          'id': 'x_ext',
          'message': 'm_ext',
          'member': 'mb1',
          'agent': 'claude',
          'state': 'queued',
          'owner': 'self',
          'createdAt': '2026-12-25T10:00:03Z',
        },
      ];
      var rev = 2;

      rpc.handler = (method, params) async {
        switch (method) {
          case 'discussion.show':
            return {
              'discussion': {
                'key': 'room_dedup',
                'title': '研发群',
                'status': 'active',
                'botId': 'bot_1',
                'lark': true,
                'larkChatType': 'group',
                'rev': rev,
                'msgSeq': msgs.length,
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
              'messages': List<DiscJson>.of(msgs),
              'executions': List<DiscJson>.of(execs),
              'queuedDrafts': List<DiscJson>.of(drafts),
              'queuePaused': queuePaused,
              'queuePauseReason': 'user_stop',
              'more': false,
              'moreAfter': false,
            };
          case 'discussion.queue.sendNow':
            expect(params['id'], 'dq_1');
            drafts = [drafts.last];
            rev++;
            msgs.add({
              'id': 'm_promoted',
              'seq': 3,
              'kind': 'user',
              'body': '首条待推草稿',
              'target': 'mb1',
              'execution': 'x_promoted',
              'createdAt': '2026-12-25T10:00:12Z',
            });
            execs.add({
              'id': 'x_promoted',
              'message': 'm_promoted',
              'member': 'mb1',
              'agent': 'claude',
              'state': 'queued',
              'owner': 'self',
              'createdAt': '2026-12-25T10:00:12Z',
              'queueOrder': DateTime.utc(2026, 12, 25, 10, 0, 1)
                  .millisecondsSinceEpoch,
            });
            return {
              'discussion': 'room_dedup',
              'queuedDrafts': List<DiscJson>.of(drafts),
              'queuePaused': queuePaused,
              'queuePauseReason': 'user_stop',
            };
          case 'discussion.queue.remove':
            expect(params['id'], 'dq_2');
            drafts = [];
            // 故意保留 queuePaused=true 验证 queuedDrafts 清空后托盘仍隐藏
            return {
              'discussion': 'room_dedup',
              'queuedDrafts': const <Object?>[],
              'queuePaused': true,
            };
          case 'discussion.interrupt_prev':
          case 'discussion.cancel':
            return {'ok': true};
          default:
            return {};
        }
      };

      await t.pumpWidget(
        _wrapZh(
          DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room_dedup',
            self: 'self',
          ),
        ),
      );
      await t.pump();
      await t.pump(const Duration(milliseconds: 200));

      // 初始态：托盘仅含 2 条本地草稿，不重复显示外部飞书 ExecQueued（x_ext）
      expect(find.byType(ChatQueueTray), findsOneWidget);
      expect(find.byKey(const Key('chat-queue-item-dq_1')), findsOneWidget);
      expect(find.byKey(const Key('chat-queue-item-dq_2')), findsOneWidget);
      expect(find.byKey(const Key('chat-queue-item-x_ext')), findsNothing);
      expect(find.text('外部飞书排队项'), findsOneWidget);
      expect(find.text('中止前序并执行'), findsOneWidget);

      // 点击 dq_1 的 → 立即发送：dq_1 移出托盘进入正文区处于 ExecQueued，托盘只剩暂停中的 dq_2
      await t.tap(find.byKey(const Key('chat-queue-send-dq_1')));
      await t.pump();
      await t.pump(const Duration(milliseconds: 200));

      expect(find.byKey(const Key('chat-queue-item-dq_1')), findsNothing);
      expect(
        find.byKey(const Key('chat-queue-item-x_promoted')),
        findsNothing,
      );
      expect(find.byKey(const Key('chat-queue-item-dq_2')), findsOneWidget);
      // 「首条待推草稿」仅在正文区出现一次，不与托盘重复
      expect(find.text('首条待推草稿'), findsOneWidget);
      // x_promoted 的 queueOrder 更早，正文区仅它显示「中止前序并执行」
      expect(find.text('中止前序并执行'), findsOneWidget);

      // 点击正文区的「中止前序并执行」与「取消」分别调用 discussion.interrupt_prev / discussion.cancel
      await t.tap(find.text('中止前序并执行'));
      await t.pump();
      await t.pump(const Duration(milliseconds: 100));
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'discussion.interrupt_prev' &&
              c.params['execution'] == 'x_promoted' &&
              c.params['prevExec'] == 'x_run',
        ),
        isTrue,
      );

      await t.tap(find.text('取消').first);
      await t.pump();
      await t.pump(const Duration(milliseconds: 100));
      expect(
        rpc.calls.any((c) => c.method == 'discussion.cancel'),
        isTrue,
      );

      // 移除最后一条草稿 dq_2 后：即使仍存在 ExecQueued（且 queuePaused 为真），底部托盘必须彻底隐藏
      await t.tap(find.byKey(const Key('chat-queue-remove-dq_2')));
      await t.pump();
      await t.pump(const Duration(milliseconds: 200));
      expect(find.byType(ChatQueueTray), findsNothing);
      expect(find.text('首条待推草稿'), findsOneWidget);

      await t.pumpWidget(const SizedBox());
      await t.pump();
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

  testWidgets(
    'Idle DiscussionRoom with recalledAttachments blocks old daemon and never silently drops images via discussion.post (P0-2)',
    (t) async {
      // 1. 已知老常驻进程（hostStatus 声明不含 chatQueue）+ 空闲 + 队列已空 + 持久化恢复召回附件
      SharedPreferences.setMockInitialValues({
        DiscussionStorage('mac-disc', 'room_idle_old').key: jsonEncode({
          'body': '空闲带召回图',
          'recalledAttachments': [
            {
              'token': 'rtok_idle',
              'attachmentId': 'att_idle_1',
              'name': 'shot.png',
              'type': 'image/png',
              'size': 68,
            },
          ],
        }),
      });
      final rpc1 = _FakeDiscRpc()
        ..handler = (method, params) async {
          if (method == 'discussion.show') {
            return {
              'discussion': {
                'key': 'room_idle_old',
                'title': 'Keke',
                'status': 'active',
                'botId': 'bot_1',
                'rev': 1,
                'msgSeq': 0,
              },
              'members': [
                {'id': 'mb1', 'name': 'Keke', 'agent': 'claude', 'botId': 'bot_1'},
              ],
              'messages': const <Object?>[],
              'executions': const <Object?>[],
            };
          }
          return {};
        };
      final legacyHost = HostStatusInfo(
        serverCapabilities: {'posse.discussions.v1'},
      );
      final model1 = _FakeDiscModel(rpc1, hostStatus: legacyHost);
      addTearDown(model1.dispose);
      await t.pumpWidget(
        _wrapZh(
          DiscussionRoom(
            api: DiscussionApi(model1),
            room: 'room_idle_old',
            self: 'self',
          ),
        ),
      );
      await t.pumpAndSettle();

      await t.tap(find.byTooltip('发送'));
      await t.pumpAndSettle();
      expect(rpc1.calls.where((c) => c.method == 'discussion.post'), isEmpty);
      expect(
        rpc1.calls.where((c) => c.method == 'discussion.queue.enqueue'),
        isEmpty,
      );
      expect(find.textContaining('不支持召回附件'), findsOneWidget);

      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();

      // 2. hostStatus 尚未返回（null）+ 空闲 + 召回附件：强制走 queue.enqueue 探测，遇 method_not_found 绝不降级 post
      SharedPreferences.setMockInitialValues({
        DiscussionStorage('mac-disc', 'room_idle_probe').key: jsonEncode({
          'body': '待探测老端',
          'recalledAttachments': [
            {
              'token': 'rtok_probe',
              'attachmentId': 'att_probe_1',
              'name': 'shot.png',
              'type': 'image/png',
              'size': 68,
            },
          ],
        }),
      });
      final rpc2 = _FakeDiscRpc()
        ..handler = (method, params) async {
          if (method == 'discussion.show') {
            return {
              'discussion': {
                'key': 'room_idle_probe',
                'title': 'Keke',
                'status': 'active',
                'botId': 'bot_1',
                'rev': 1,
                'msgSeq': 0,
              },
              'members': [
                {'id': 'mb1', 'name': 'Keke', 'agent': 'claude', 'botId': 'bot_1'},
              ],
              'messages': const <Object?>[],
              'executions': const <Object?>[],
            };
          }
          if (method == 'discussion.queue.enqueue') {
            throw RpcException('method_not_found', 'Unknown method');
          }
          return {};
        };
      final model2 = _FakeDiscModel(rpc2);
      addTearDown(model2.dispose);
      await t.pumpWidget(
        _wrapZh(
          DiscussionRoom(
            api: DiscussionApi(model2),
            room: 'room_idle_probe',
            self: 'self',
          ),
        ),
      );
      await t.pumpAndSettle();

      await t.tap(find.byTooltip('发送'));
      await t.pumpAndSettle();
      expect(
        rpc2.calls.any((c) => c.method == 'discussion.queue.enqueue'),
        isTrue,
      );
      expect(rpc2.calls.where((c) => c.method == 'discussion.post'), isEmpty);
      expect(find.textContaining('不支持召回附件'), findsOneWidget);

      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
    },
  );

  testWidgets(
    'Pure owner Feishu p2p keeps 1:1 direct layout and recognizes owner even when Mac profile name differs from Feishu real name (P1-1)',
    (t) async {
      final rpc = _FakeDiscRpc()
        ..handler = (method, params) async {
          if (method == 'discussion.profile.get') {
            return {'id': 'host_self', 'name': 'dengbo'};
          }
          if (method == 'discussion.show') {
            return {
              'discussion': {
                'key': 'p2p_owner',
                'title': 'Keke',
                'host': 'host_self',
                'status': 'active',
                'botId': 'bot_1',
                'lark': true,
                'larkChatType': 'p2p',
                'rev': 2,
                'msgSeq': 2,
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
                  'authorId': 'host_self',
                  'authorName': '邓博',
                  'body':
                      '[Feishu chat_id=oc_p2p chat_type=p2p message_id=om_1 sender=邓博]\n\n纯主人飞书单聊测试',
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
                  'body': '直聊无框回复。',
                  'createdAt': '2026-12-25T10:00:05Z',
                },
              ],
              'executions': [
                {
                  'id': 'x1',
                  'message': 'm1',
                  'member': 'mb1',
                  'reply': 'm2',
                  'state': 'done',
                },
              ],
            };
          }
          return {};
        };
      final model = _FakeDiscModel(rpc);
      addTearDown(model.dispose);
      await t.pumpWidget(
        _wrapZh(
          DiscussionRoom(
            api: DiscussionApi(model),
            room: 'p2p_owner',
            self: 'host_self',
          ),
        ),
      );
      await t.pumpAndSettle();

      // 纯主人飞书 p2p 应判定为 1:1 直聊：不画普通完成的 #1 分隔条，不把主人判成同事（无同事左对齐头行「·」）
      expect(find.text('#1'), findsNothing);
      expect(find.text('纯主人飞书单聊测试'), findsOneWidget);
      expect(find.text('直聊无框回复。'), findsOneWidget);
      final roomState = t.state(find.byType(DiscussionRoom)) as dynamic;
      expect(roomState.isDirectBotChat, isTrue);

      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();

      // 个人飞书分身/外部白名单单聊（lark: true, p2p, discussion.botId 为空但成员绑 botId）在空态也必须返回 false
      final rpcPersona = _FakeDiscRpc()
        ..handler = (method, params) async {
          if (method == 'discussion.show') {
            return {
              'discussion': {
                'key': 'p2p_persona',
                'title': '外部同事单聊',
                'status': 'active',
                'lark': true,
                'larkChatType': 'p2p',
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
      final modelPersona = _FakeDiscModel(rpcPersona);
      addTearDown(modelPersona.dispose);
      await t.pumpWidget(
        _wrapZh(
          DiscussionRoom(
            api: DiscussionApi(modelPersona),
            room: 'p2p_persona',
            self: 'host_self',
          ),
        ),
      );
      await t.pumpAndSettle();
      final personaState = t.state(find.byType(DiscussionRoom)) as dynamic;
      expect(personaState.isDirectBotChat, isFalse);

      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
    },
  );

  testWidgets(
    'DiscussionRoom 2s polling does not starve 4s completed Todo auto-dismiss, clears clientId on draft edit, and avoids overflow on narrow keyboard viewport (P1-2, P1-3, P1-4, P1-5)',
    (t) async {
      var failQueue = true;
      final rpc = _FakeDiscRpc()
        ..handler = (method, params) async {
          if (method == 'discussion.show') {
            return {
              'discussion': {
                'key': 'room_poll_todo',
                'title': '研发群',
                'status': 'active',
                'botId': 'bot_1',
                'lark': true,
                'larkChatType': 'group',
                'rev': 3,
                'msgSeq': 2,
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
                  'authorId': 'lark:ou_long',
                  'authorName': '超级无敌长的飞书外部同事名字测试水平溢出保护',
                  'body': '外部排队消息',
                  'createdAt': '2026-12-25T10:00:00Z',
                },
                {
                  'id': 'm_card_t',
                  'seq': 2,
                  'kind': 'user',
                  'authorId': 'lark:cli_bot',
                  'authorName': 'OpsBot',
                  'createdAt': '2026-12-25T10:00:10Z',
                  'card': {
                    'source': 'OpsBot',
                    'title': '任务清单',
                    'tables': [
                      {
                        'columns': ['任务', '状态'],
                        'rows': [
                          ['k_aabb1122', 'done'],
                        ],
                      },
                    ],
                  },
                },
              ],
              'executions': [
                {
                  'id': 'ex_run',
                  'message': 'm1',
                  'member': 'mb1',
                  'state': 'running',
                  'owner': 'self',
                },
                {
                  'id': 'ex_ext_q',
                  'message': 'm1',
                  'member': 'mb1',
                  'state': 'queued',
                  'owner': 'self',
                },
              ],
              'memberTodos': {
                'mb1': [
                  {'content': '已完成子项', 'status': 'completed'},
                ],
              },
            };
          }
          if (method == 'discussion.queue.enqueue') {
            if (failQueue) {
              throw RpcException('timeout', 'network timeout');
            }
            return {
              'discussion': 'room_poll_todo',
              'queuedDrafts': [
                {'id': 'dq_new', 'body': params['body']},
              ],
            };
          }
          return {};
        };
      final model = _FakeDiscModel(rpc);
      addTearDown(model.dispose);

      // 小屏 375×667 + 300px 软键盘 + 超长同事姓名与正文排队状态，验证零 RenderFlex 溢出且无草稿时不显示托盘
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.light),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: MediaQuery(
            data: const MediaQueryData(
              size: Size(375, 667),
              viewInsets: EdgeInsets.only(bottom: 300),
            ),
            child: DiscussionRoom(
              api: DiscussionApi(model),
              room: 'room_poll_todo',
              self: 'self',
            ),
          ),
        ),
      );
      await t.pump();
      await t.pump(const Duration(milliseconds: 200));
      expect(t.takeException(), isNull);

      // 1. 卡片 2.0 表格单元格中的 k_aabb1122 渲染为可点击任务芯片（P1-5）
      expect(find.byKey(const Key('task-chip-k_aabb1122')), findsOneWidget);

      // 2. 全部完成的 Todo 栏在经历 t=2s 轮询后仍能于 4s 自动退场，不被 2s 轮询饿死（P1-2）
      expect(find.byType(ChatTodoBar), findsOneWidget);
      await t.pump(const Duration(seconds: 2));
      await t.pump(const Duration(milliseconds: 100));
      expect(find.byType(ChatTodoBar), findsOneWidget);
      await t.pump(const Duration(seconds: 2));
      await t.pump(const Duration(milliseconds: 200));
      expect(find.byType(ChatTodoBar), findsNothing);

      // 3. queue.enqueue 超时失败后修改输入正文，新提交必须换新 clientId（P1-4）
      await t.enterText(find.byType(TextField), '初稿内容');
      await t.pump();
      await t.tap(find.byTooltip('发送'));
      await t.pump();
      await t.pump(const Duration(milliseconds: 100));
      final firstClientId = rpc.calls
          .lastWhere((c) => c.method == 'discussion.queue.enqueue')
          .params['clientId'];
      expect(firstClientId, isNotEmpty);

      failQueue = false;
      await t.enterText(find.byType(TextField), '改稿后的新内容');
      await t.pump();
      await t.tap(find.byTooltip('发送'));
      await t.pump();
      await t.pump(const Duration(milliseconds: 100));
      final editedClientId = rpc.calls
          .lastWhere((c) => c.method == 'discussion.queue.enqueue')
          .params['clientId'];
      expect(editedClientId, isNot(firstClientId));

      await t.pumpWidget(const SizedBox());
      await t.pump();
    },
  );

  test(
    'DiscussionState.page and dismissError safely no-op after dispose (P2-3)',
    () async {
      final state = DiscussionState((method, params) async => {}, 'r_disp');
      state.dispose();
      await state.page();
      state.dismissError();
    },
  );

  testWidgets(
    'DiscussionRoom passes member agent and sessionId when opening context sheet on legacy host',
    (t) async {
      final rpc = _FakeDiscRpc();
      rpc.handler = (method, params) async {
        switch (method) {
          case 'discussion.show':
            return {
              'discussion': {
                'key': 'room_ctx_legacy',
                'title': 'LegacyCtx',
                'status': 'active',
                'botId': 'bot_1',
                'rev': 1,
                'msgSeq': 1,
              },
              'members': [
                {
                  'id': 'mb1',
                  'name': 'PosseBot',
                  'agent': 'codex',
                  'nativeSessionId': 'sess_legacy_42',
                  'nativeTranscriptPath': '/tmp/sess_legacy_42.jsonl',
                  'botId': 'bot_1',
                  'owner': 'self',
                },
              ],
              'messages': [
                {
                  'id': 'm1',
                  'seq': 1,
                  'kind': 'user',
                  'body': 'hello',
                  'createdAt': '2026-12-25T10:00:00Z',
                },
              ],
              'executions': const <Object?>[],
            };
          case 'session.context':
            return {
              'known': true,
              'model': 'gpt-5.4',
              'maxTokens': 200000,
              'totalTokens': 40000,
              'percent': 20,
            };
          default:
            return {};
        }
      };
      // 旧服务端无 posse.chatExtras.v1 能力：打开弹层须透传 agent/sessionId 自动降级调 session.context
      final model = _FakeDiscModel(
        rpc,
        hostStatus: const HostStatusInfo(serverCapabilities: {}),
      );
      addTearDown(model.dispose);

      await t.pumpWidget(
        _wrapZh(
          DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room_ctx_legacy',
            self: 'self',
          ),
        ),
      );
      await t.pumpAndSettle();

      await t.tap(find.byKey(const Key('chat-context-gauge')));
      await t.pumpAndSettle();
      expect(t.takeException(), isNull);

      final ctxCalls = rpc.calls
          .where((c) => c.method == 'session.context')
          .toList();
      expect(ctxCalls, hasLength(1));
      expect(ctxCalls.single.params['agent'], 'codex');
      expect(ctxCalls.single.params['sessionId'], 'sess_legacy_42');
      expect(
        ctxCalls.single.params['transcriptPath'],
        '/tmp/sess_legacy_42.jsonl',
      );
      expect(find.text('已用 20%'), findsOneWidget);

      await t.pumpWidget(const SizedBox());
      await t.pump();
    },
  );

  testWidgets(
    'Feishu Card 2.0 skips empty-column DataTable, avoids duplicating header row when columns is empty, and shows reply duration once without overflow on long MCP names',
    (t) async {
      t.view.physicalSize = const Size(375, 812);
      t.view.devicePixelRatio = 1.0;
      addTearDown(t.view.reset);

      final rpc = _FakeDiscRpc();
      rpc.handler = (method, params) async {
        switch (method) {
          case 'discussion.show':
            return {
              'discussion': {
                'key': 'room_card_edge',
                'title': 'Card & Duration',
                'status': 'active',
                'lark': true,
                'larkChatType': 'group',
                'rev': 3,
                'msgSeq': 3,
              },
              'members': [
                {
                  'id': 'mb1',
                  'name': 'Posse 迭代机器人超长名称验证三七五小屏不溢出',
                  'agent': 'claude',
                  'owner': 'self',
                },
              ],
              'messages': [
                {
                  'id': 'm_user',
                  'seq': 1,
                  'kind': 'user',
                  'body': '查看状态',
                  'authorId': 'self',
                  'createdAt': '2026-12-25T10:00:00Z',
                },
                {
                  'id': 'm_reply',
                  'seq': 2,
                  'kind': 'reply',
                  'body': '已完成排查。',
                  'authorId': 'mb1',
                  'authorName': 'Posse 迭代',
                  'authorAgent': 'claude',
                  'execution': 'ex_long',
                  'createdAt': '2026-12-25T10:03:53Z',
                },
                {
                  'id': 'm_card',
                  'seq': 3,
                  'kind': 'user',
                  'body': '',
                  'authorId': 'lark:ops',
                  'authorName': 'OpsBot',
                  'createdAt': '2026-12-25T10:04:00Z',
                  'card': {
                    'source': 'OpsBot',
                    'title': '边界表格验证',
                    'tables': [
                      // 空列空行：必须跳过不崩
                      {'columns': const <String>[], 'rows': [const <String>[]]},
                      // 无列头：首行作为表头且数据行不再重复渲染首行
                      {
                        'columns': const <String>[],
                        'rows': [
                          ['ColA', 'ColB'],
                          ['Val1', 'Val2'],
                        ],
                      },
                    ],
                  },
                },
              ],
              'executions': [
                {
                  'id': 'ex_long',
                  'message': 'm_user',
                  'member': 'mb1',
                  'reply': 'm_reply',
                  'owner': 'self',
                  'state': 'done',
                  'traceCount': 1,
                  'startedAt': '2026-12-25T10:00:00Z',
                  'endedAt': '2026-12-25T10:03:53Z',
                },
              ],
            };
          case 'discussion.execution.trace':
            return {
              'eventCount': 1,
              'summary': {
                'events': [
                  {
                    'kind': 'mcp',
                    'name':
                        'mcp__lark_calendar__list_primary_calendar_events_with_very_long_tool_name',
                    'detail': 'calendar_id=primary&start=2026-12-25',
                    'count': 2,
                  },
                ],
              },
            };
          default:
            return {};
        }
      };
      final model = _FakeDiscModel(rpc);
      addTearDown(model.dispose);

      await t.pumpWidget(
        _wrapZh(
          DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room_card_edge',
            self: 'self',
          ),
        ),
      );
      await t.pumpAndSettle();
      expect(t.takeException(), isNull);

      // 1. 仅有效表格被渲染，空列空行表被跳过；无列头表首行 ColA 只渲染 1 次
      expect(find.byType(DataTable), findsOneWidget);
      expect(find.text('ColA'), findsOneWidget);
      expect(find.text('ColB'), findsOneWidget);
      expect(find.text('Val1'), findsOneWidget);
      expect(find.text('Val2'), findsOneWidget);

      // 点放大表格进入预览页：ColA 同样仅渲染 1 次
      await t.tap(find.byKey(const Key('disc-card-zoom-table-m_card-1')));
      await t.pumpAndSettle();
      expect(t.takeException(), isNull);
      expect(find.text('ColA'), findsOneWidget);
      expect(find.text('Val1'), findsOneWidget);
      Navigator.of(t.element(find.byType(Scaffold).last)).pop();
      await t.pumpAndSettle();

      // 2. 回合耗时仅在分割线显示一次「用时 3m 53s」，下方已完成执行状态行不再重复显示「3m 53s」
      expect(find.text('用时 3m 53s'), findsOneWidget);
      expect(find.text('3m 53s'), findsNothing);

      // 3. 展开长 MCP 工具名过程摘要在 375pt 下 0 RenderFlex 溢出
      await t.tap(find.textContaining('过程'));
      await t.pumpAndSettle();
      expect(t.takeException(), isNull);
      expect(
        find.textContaining('mcp__lark_calendar__list_primary'),
        findsOneWidget,
      );

      await t.pumpWidget(const SizedBox());
      await t.pump();
    },
  );
}
