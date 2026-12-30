import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/reicon.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';
import 'package:posse_mobile/workspace/models.dart';
import 'package:posse_mobile/workspace/workspace.dart';

class _BotHomeRpc implements PhoneRpc {
  _BotHomeRpc(this.handler);

  final Future<Map<String, Object?>> Function(
    String method,
    Map<String, Object?> params,
  )
  handler;
  final calls = <(String, Map<String, Object?>)>[];

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration timeout = const Duration(seconds: 20),
  }) async {
    calls.add((method, Map<String, Object?>.from(params)));
    return handler(method, params);
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _BotHomeModel extends PosseAppModel {
  _BotHomeModel(this._rpc)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore()) {
    saved = SavedComputers(
      computers: [SavedComputer(id: 'mac@ws://127.0.0.1:6788', code: '')],
      active: 'mac@ws://127.0.0.1:6788',
    );
  }

  final PhoneRpc _rpc;

  @override
  PhoneRpc? get rpc => _rpc;

  @override
  String? get activeId => 'mac@ws://127.0.0.1:6788';
}

Widget _wrap(_BotHomeModel model) => ListenableBuilder(
  listenable: model,
  builder: (_, _) => MaterialApp(
    theme: posseTheme(Brightness.dark),
    locale: const Locale('zh'),
    localizationsDelegates: AppLocalizations.localizationsDelegates,
    supportedLocales: AppLocalizations.supportedLocales,
    home: WorkspaceScreen(model: model),
  ),
);

void main() {
  setUp(() => SharedPreferences.setMockInitialValues({}));

  testWidgets(
    'home projects list shows pinned Bots card between Drafts and projects, supports fold and direct open',
    (tester) async {
      final rpc = _BotHomeRpc((method, params) async {
        if (method == 'bot.chat.list') {
          return {
            'self': 'me',
            'seq': 3,
            'items': [
              {
                'bot': {
                  'id': 'b1',
                  'name': '代码审查官',
                  'description': '负责 PR 审查',
                  'agent': 'claude',
                },
                'larkDmAppName': '审查助手',
                'directChat': {
                  'key': 'dm_b1',
                  'title': '代码审查官',
                  'msgSeq': 4,
                  'questions': 1,
                  'last': {'body': '需要确认是否合并'},
                },
                'larkGroups': [
                  {
                    'chatName': '研发群',
                    'discussion': {
                      'key': 'grp_1',
                      'title': '研发群',
                      'msgSeq': 2,
                      'last': {'body': '已检查今日提交'},
                    },
                  },
                ],
              },
              {
                'bot': {
                  'id': 'b2',
                  'name': '发布管家',
                  'description': '自动打包发布',
                  'agent': 'codex',
                },
              },
            ],
            'unassignedLark': const <Object>[],
          };
        }
        if (method == 'bot.chat.open') {
          return {
            'discussion': {'key': 'dm_b2', 'title': '发布管家'},
          };
        }
        if (method == 'discussion.show') {
          final key = params['discussion'] as String? ?? 'dm_b2';
          return {
            'discussion': {'key': key, 'title': '发布管家', 'status': 'active'},
            'messages': const <Object>[],
            'members': const <Object>[],
            'executions': const <Object>[],
            'rev': 1,
          };
        }
        return const {};
      });

      final model = _BotHomeModel(rpc)
        ..worktrees = parseWorktrees([
          {
            'worktreeId': 'p-chat::w0',
            'repo': '草稿',
            'displayName': '草稿',
            'path': '/Users/x/Posse',
            'isMainWorktree': true,
            'isChat': true,
          },
          {
            'worktreeId': 'p1::w1',
            'repo': 'posse',
            'displayName': 'posse',
            'path': '/Users/x/posse',
            'isMainWorktree': true,
          },
        ]);

      await tester.pumpWidget(_wrap(model));
      await tester.pumpAndSettle();

      // 机器人卡片位于「草稿」下方、「posse」项目上方
      expect(find.byKey(const ValueKey('home-bots-section')), findsOneWidget);
      final draftY = tester.getTopLeft(find.text('草稿')).dy;
      final botsY = tester.getTopLeft(find.text('机器人')).dy;
      final posseY = tester.getTopLeft(find.text('posse')).dy;
      expect(draftY, lessThan(botsY));
      expect(botsY, lessThan(posseY));

      // 展开态可见所有机器人父行（子树默认收起，不展示子行与旧副标题）
      expect(find.text('代码审查官'), findsOneWidget);
      expect(find.text('发布管家'), findsOneWidget);
      expect(find.text('研发群').hitTestable(), findsNothing);

      // 点有子项的机器人行原地展开子树，可见主聊天与归属飞书群
      await tester.tap(find.byKey(const ValueKey('home-bot-row-b1')));
      await tester.pumpAndSettle();
      expect(find.text('主聊天').hitTestable(), findsOneWidget);
      expect(find.text('研发群').hitTestable(), findsOneWidget);

      // 再次点击可折叠子树
      await tester.tap(find.byKey(const ValueKey('home-bot-row-b1')));
      await tester.pumpAndSettle();
      expect(find.text('研发群').hitTestable(), findsNothing);

      // 点「机器人」标题行折叠卡片并记住折叠态
      await tester.tap(find.text('机器人'));
      await tester.pumpAndSettle();
      expect(model.isCollapsed('__posse_bots__'), isTrue);
      expect(find.text('代码审查官').hitTestable(), findsNothing);

      // 再点展开
      await tester.tap(find.text('机器人'));
      await tester.pumpAndSettle();
      expect(find.text('发布管家').hitTestable(), findsOneWidget);

      // 点未建立直聊的机器人触发 bot.chat.open 并推入聊天页
      await tester.tap(find.text('发布管家'));
      await tester.pumpAndSettle();
      expect(
        rpc.calls.any(
          (c) => c.$1 == 'bot.chat.open' && c.$2['id'] == 'b2',
        ),
        isTrue,
      );
      expect(
        rpc.calls.any(
          (c) => c.$1 == 'discussion.show' && c.$2['discussion'] == 'dm_b2',
        ),
        isTrue,
      );
      await tester.pumpWidget(const SizedBox());
      await tester.pumpAndSettle();
    },
  );

  testWidgets('falls back to discussion.list when bot.chat.list is missing', (
    tester,
  ) async {
    final rpc = _BotHomeRpc((method, params) async {
      if (method == 'bot.chat.list') {
        throw RpcException('method_not_found', 'missing');
      }
      if (method == 'discussion.list') {
        return {
          'self': 'me',
          'seq': 1,
          'items': [
            {
              'key': 'd1',
              'title': '旧版讨论',
              'status': 'active',
              'msgSeq': 1,
              'last': {'authorName': 'Claude', 'body': '已完成分析'},
            },
            {
              'key': 'd2',
              'title': '已归档讨论',
              'status': 'archived',
              'msgSeq': 1,
            },
          ],
        };
      }
      return const {};
    });

    final model = _BotHomeModel(rpc)
      ..worktrees = parseWorktrees([
        {
          'worktreeId': 'p1::w1',
          'repo': 'posse',
          'displayName': 'posse',
          'path': '/Users/x/posse',
          'isMainWorktree': true,
        },
      ]);

    await tester.pumpWidget(_wrap(model));
    await tester.pumpAndSettle();

    expect(find.text('机器人'), findsOneWidget);
    expect(find.text('旧版讨论'), findsOneWidget);
    expect(find.text('Claude: 已完成分析'), findsOneWidget);
    expect(find.text('已归档讨论'), findsNothing);
  });

  testWidgets(
    'home bots card flattens >3 bots without standby drawer, toggles per-bot tree, and creates parallel chat',
    (tester) async {
      final rpc = _BotHomeRpc((method, params) async {
        if (method == 'bot.chat.list') {
          return {
            'self': 'me',
            'seq': 5,
            'items': [
              {
                'bot': {
                  'id': 'b1',
                  'name': '架构师',
                  'description': '方案评审',
                  'agent': 'claude',
                  'defaultWorkspaceId': 'w1',
                },
                'chats': [
                  {
                    'key': 'dm_b1_1',
                    'title': '重构认证',
                    'projectName': 'posse',
                    'workspaceId': 'w1',
                    'createdAt': '2026-12-12T11:00:00Z',
                    'msgSeq': 3,
                    'active': 1,
                    'last': {'body': '正在梳理鉴权流'},
                  },
                  {
                    'key': 'dm_b1_2',
                    'title': '数据库索引',
                    'projectName': 'backend',
                    'workspaceId': 'w2',
                    'createdAt': '2026-12-12T10:30:00Z',
                    'msgSeq': 1,
                    'last': {'body': '建议加联合索引'},
                  },
                  {
                    'key': 'dm_b1_main',
                    'title': '架构师',
                    'projectName': 'posse',
                    'workspaceId': 'w1',
                    'createdAt': '2026-12-12T10:00:00Z',
                    'msgSeq': 1,
                    'last': {'body': '主聊天准备就绪'},
                  },
                ],
              },
              {
                'bot': {'id': 'b2', 'name': '前端', 'agent': 'codex'},
              },
              {
                'bot': {'id': 'b3', 'name': '后端', 'agent': 'codex'},
              },
              {
                'bot': {'id': 'b4', 'name': '测试官', 'agent': 'claude'},
              },
            ],
            'unassignedLark': const <Object>[],
          };
        }
        if (method == 'bot.chat.create') {
          return {
            'discussion': {
              'key': 'dm_b1_new',
              'title': '新并行会话',
              'workspaceId': params['workspaceId'] ?? 'w1',
            },
          };
        }
        if (method == 'discussion.show') {
          final key = params['discussion'] as String? ?? 'dm_b1_new';
          return {
            'discussion': {'key': key, 'title': '新并行会话', 'status': 'active'},
            'messages': const <Object>[],
            'members': const <Object>[],
            'executions': const <Object>[],
            'rev': 1,
          };
        }
        return const {};
      });

      final model = _BotHomeModel(rpc)
        ..worktrees = parseWorktrees([
          {
            'worktreeId': 'p1::w1',
            'repo': 'posse',
            'displayName': 'posse',
            'path': '/Users/x/posse',
            'isMainWorktree': true,
          },
          {
            'worktreeId': 'p2::w2',
            'repo': 'backend',
            'displayName': 'backend',
            'path': '/Users/x/backend',
            'isMainWorktree': true,
          },
        ]);

      await tester.pumpWidget(_wrap(model));
      await tester.pumpAndSettle();

      // 超过 3 个机器人：不再折叠进「其他机器人」抽屉，全部 4 个机器人直接平铺展示
      expect(find.byKey(const ValueKey('home-bots-drawer')), findsNothing);
      expect(find.text('架构师'), findsOneWidget);
      expect(find.text('前端'), findsOneWidget);
      expect(find.text('后端'), findsOneWidget);
      expect(find.text('测试官'), findsOneWidget);

      // 默认子树收起，点击架构师行展开全部并行会话
      expect(find.text('重构认证').hitTestable(), findsNothing);
      await tester.tap(find.byKey(const ValueKey('home-bot-row-b1')));
      await tester.pumpAndSettle();
      expect(find.text('主聊天').hitTestable(), findsOneWidget);
      expect(find.text('重构认证').hitTestable(), findsOneWidget);
      expect(find.text('数据库索引').hitTestable(), findsOneWidget);

      // 点架构师的 + 新建并行会话，选择 backend 工作项目调用 bot.chat.create
      await tester.tap(find.byKey(const ValueKey('home-bot-new-b1')));
      await tester.pumpAndSettle();
      expect(find.text('新建并行会话'), findsOneWidget);
      await tester.tap(find.text('backend').last);
      await tester.pumpAndSettle();
      expect(
        rpc.calls.any(
          (c) =>
              c.$1 == 'bot.chat.create' &&
              c.$2['id'] == 'b1' &&
              c.$2['workspaceId'] == 'p2::w2',
        ),
        isTrue,
      );

      await tester.pumpWidget(const SizedBox());
      await tester.pumpAndSettle();
    },
  );

  testWidgets(
    'bot first default chat displays as 主聊天 and secondary untitled chat as 新会话',
    (tester) async {
      final rpc = _BotHomeRpc((method, params) async {
        if (method == 'bot.chat.list') {
          return {
            'self': 'me',
            'seq': 1,
            'items': [
              {
                'bot': {
                  'id': 'b_arch',
                  'name': 'Architect',
                  'description': 'Clarify requirements',
                  'agent': 'antigravity',
                },
                'chats': [
                  {
                    'key': 'dm_new',
                    'title': 'Architect',
                    'createdAt': '2026-12-12T12:00:00Z',
                    'msgSeq': 0,
                  },
                  {
                    'key': 'dm_named',
                    'title': '你好',
                    'createdAt': '2026-12-12T11:00:00Z',
                    'msgSeq': 2,
                    'last': {'body': '你好！'},
                  },
                  {
                    'key': 'dm_main',
                    'title': 'Architect',
                    'createdAt': '2026-12-12T10:00:00Z',
                    'msgSeq': 5,
                    'last': {'body': '主聊天最新回复'},
                  },
                ],
              },
            ],
            'unassignedLark': const <Object>[],
          };
        }
        return const {};
      });

      final model = _BotHomeModel(rpc);
      await tester.pumpWidget(_wrap(model));
      await tester.pumpAndSettle();

      // 主行显示机器人名一次；展开子树后「主聊天」置顶在最上方，其余并行会话紧随其后
      expect(find.text('Architect'), findsOneWidget);
      await tester.tap(find.byKey(const ValueKey('home-bot-row-b_arch')));
      await tester.pumpAndSettle();
      expect(find.text('主聊天'), findsOneWidget);
      expect(find.text('你好'), findsOneWidget);
      expect(find.text('新会话'), findsOneWidget);
      expect(
        tester.getTopLeft(find.text('主聊天')).dy,
        lessThan(tester.getTopLeft(find.text('新会话')).dy),
      );
      expect(
        tester.getTopLeft(find.text('主聊天')).dy,
        lessThan(tester.getTopLeft(find.text('你好')).dy),
      );

      await tester.pumpWidget(const SizedBox());
      await tester.pumpAndSettle();
    },
  );

  testWidgets(
    'home bots tree aggregates running bot tasks, hides [Schedule] prefix, excludes them from workspace, and keeps pinned tasks',
    (tester) async {
      final rpc = _BotHomeRpc((method, params) async {
        if (method == 'bot.chat.list') {
          return {
            'self': 'me',
            'seq': 2,
            'items': [
              {
                'bot': {
                  'id': 'b1',
                  'name': '荷光者',
                  'agent': 'claude',
                },
                'chats': [
                  {
                    'key': 'dm_b1',
                    'title': '荷光者',
                    'createdAt': '2026-12-25T10:00:00Z',
                    'msgSeq': 1,
                  },
                ],
                'tasks': [
                  {
                    'terminalId': 'term_sched',
                    'workspaceId': 'w1',
                    'worktreeId': 'p1::w1',
                    'title': '[Schedule] 晚间巡检',
                    'taskId': 'k_sched',
                    'scheduleId': 'sc_1',
                    'agent': 'claude',
                    'state': 'working',
                    'posseStatus': 'working',
                    'createdAt': '2026-12-25T19:30:00Z',
                  },
                  {
                    'terminalId': 'term_norm',
                    'workspaceId': 'w1',
                    'worktreeId': 'p1::w1',
                    'title': '核查列表回归',
                    'taskId': 'k_norm',
                    'agent': 'claude',
                    'state': 'done',
                    'posseStatus': 'idle',
                    'createdAt': '2026-12-25T19:10:00Z',
                  },
                ],
              },
            ],
            'unassignedLark': [
              {
                'key': 'orphan_1',
                'title': '旧飞书群',
                'lark': true,
                'larkChatName': '内测反馈群',
                'msgSeq': 2,
              },
            ],
          };
        }
        return const {};
      });

      final model = _BotHomeModel(rpc)
        ..worktrees = parseWorktrees([
          {
            'worktreeId': 'p1::w1',
            'repo': 'posse',
            'displayName': 'posse',
            'path': '/Users/x/posse',
            'isMainWorktree': true,
            'liveTerminalCount': 4,
            'posseTerminalCount': 4,
          },
        ])
        ..tabs = {
          'p1::w1': parseTabs('p1::w1', [
            {
              'type': 'terminal',
              'terminal': 'term_sched',
              'title': '[Schedule] 晚间巡检',
              'launchAgent': 'claude',
              'taskId': 'k_sched',
              'botId': 'b1',
              'scheduleId': 'sc_1',
              'posseStatus': 'working',
            },
            {
              'type': 'terminal',
              'terminal': 'term_norm',
              'title': '核查列表回归',
              'launchAgent': 'claude',
              'taskId': 'k_norm',
              'botId': 'b1',
              'posseStatus': 'idle',
            },
            {
              'type': 'terminal',
              'terminal': 'term_pinned',
              'title': '手动固定任务',
              'launchAgent': 'claude',
              'taskId': 'k_pin',
              'botId': 'b1',
              'pinned': true,
              'posseStatus': 'idle',
            },
            {
              'type': 'terminal',
              'terminal': 'term_regular',
              'title': '常规开发终端',
              'launchAgent': 'codex',
              'posseStatus': 'idle',
            },
          ]),
        };

      await tester.pumpWidget(_wrap(model));
      await tester.pumpAndSettle();

      // 独立飞书群优先展示飞书群名
      expect(find.text('内测反馈群'), findsOneWidget);

      // 项目卡片不再重复展示已聚合到机器人名下的 2 条任务终端，仅保留手动固定与常规终端
      expect(find.text('手动固定任务'), findsOneWidget);
      expect(find.text('常规开发终端'), findsOneWidget);
      expect(find.text('[Schedule] 晚间巡检'), findsNothing);
      expect(find.text('核查列表回归').hitTestable(), findsNothing);

      // 展开机器人子树：定时任务去掉 [Schedule] 前缀，普通任务正常展示，子行统一使用满幅实心图标
      await tester.tap(find.byKey(const ValueKey('home-bot-row-b1')));
      await tester.pumpAndSettle();
      expect(find.byKey(const ValueKey('home-bot-task-term_sched')), findsOneWidget);
      expect(find.byKey(const ValueKey('home-bot-task-term_norm')), findsOneWidget);
      expect(find.text('晚间巡检'), findsOneWidget);
      expect(find.text('[Schedule] 晚间巡检'), findsNothing);
      expect(find.text('核查列表回归'), findsOneWidget);
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bot-chat-dm_b1')),
          matching: find.byWidgetPredicate(
            (w) => w is ReiconView && w.icon == Reicons.chatSolid,
          ),
        ),
        findsOneWidget,
      );
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bot-task-term_sched')),
          matching: find.byWidgetPredicate(
            (w) => w is ReiconView && w.icon == Reicons.scheduleSolid,
          ),
        ),
        findsOneWidget,
      );
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bot-task-term_norm')),
          matching: find.byWidgetPredicate(
            (w) => w is ReiconView && w.icon == Reicons.terminalSolid,
          ),
        ),
        findsOneWidget,
      );

      await tester.pumpWidget(const SizedBox());
      await tester.pumpAndSettle();
    },
  );

  testWidgets(
    'running tab keeps aggregated waiting bot tasks visible, cleans status prefix, and drops closed ghost tasks without over-deducting workspace count',
    (tester) async {
      final rpc = _BotHomeRpc((method, params) async {
        if (method == 'bot.chat.list') {
          return {
            'self': 'me',
            'seq': 3,
            'items': [
              {
                'bot': {'id': 'b1', 'name': '荷光者', 'agent': 'claude'},
                'tasks': [
                  {
                    'terminalId': 'term_wait',
                    'workspaceId': 'w1',
                    'worktreeId': 'p1::w1',
                    'title': '✳ [Schedule] 定时等待审批',
                    'taskId': 'k_wait',
                    'agent': 'claude',
                    'state': 'waiting',
                    'posseStatus': 'waiting',
                    'createdAt': '2026-12-25T19:35:00Z',
                  },
                  {
                    'terminalId': 'term_only_prefix',
                    'workspaceId': 'w1',
                    'worktreeId': 'p1::w1',
                    'title': '[Schedule]',
                    'taskId': 'k_pref',
                    'agent': 'claude',
                    'state': 'done',
                    'posseStatus': 'idle',
                    'createdAt': '2026-12-25T19:30:00Z',
                  },
                  {
                    'terminalId': 'term_task_title',
                    'workspaceId': 'w1',
                    'worktreeId': 'p1::w1',
                    'title': '✳ Agent 覆盖标题',
                    'taskTitle': '任务原名优先',
                    'taskId': 'k_tt',
                    'agent': 'claude',
                    'state': 'done',
                    'posseStatus': 'idle',
                    'createdAt': '2026-12-25T19:25:00Z',
                  },
                  {
                    'terminalId': 'term_ghost_closed',
                    'workspaceId': 'w1',
                    'worktreeId': 'p1::w1',
                    'title': '已关闭幽灵任务',
                    'taskId': 'k_ghost',
                    'agent': 'claude',
                    'state': 'working',
                    'posseStatus': 'working',
                    'createdAt': '2026-12-25T19:20:00Z',
                  },
                ],
              },
            ],
            'unassignedLark': const <Object>[],
          };
        }
        return const {};
      });

      final now = DateTime.now();
      final model = _BotHomeModel(rpc)
        ..worktrees = parseWorktrees([
          {
            'worktreeId': 'p1::w1',
            'repo': 'posse',
            'displayName': 'posse',
            'path': '/Users/x/posse',
            'isMainWorktree': true,
            'liveTerminalCount': 4,
            'posseTerminalCount': 4,
          },
        ])
        ..tabs = {
          'p1::w1': parseTabs('p1::w1', [
            {
              'type': 'terminal',
              'terminal': 'term_wait',
              'title': '✳ [Schedule] 定时等待审批',
              'launchAgent': 'claude',
              'taskId': 'k_wait',
              'botId': 'b1',
              'posseStatus': 'waiting',
            },
            {
              'type': 'terminal',
              'terminal': 'term_only_prefix',
              'title': '[Schedule]',
              'launchAgent': 'claude',
              'taskId': 'k_pref',
              'botId': 'b1',
              'posseStatus': 'idle',
            },
            {
              'type': 'terminal',
              'terminal': 'term_task_title',
              'title': '✳ Agent 覆盖标题',
              'taskTitle': '任务原名优先',
              'launchAgent': 'claude',
              'taskId': 'k_tt',
              'botId': 'b1',
              'posseStatus': 'idle',
            },
            {
              'type': 'terminal',
              'terminal': 'term_regular',
              'title': '常规终端',
              'launchAgent': 'codex',
              'posseStatus': 'idle',
            },
          ]),
        };

      await tester.pumpWidget(_wrap(model));
      await tester.pumpAndSettle();
      // 模拟随后完成了一次比 bot.chat.list 更新的工作区刷新（已确认 term_ghost_closed 退出）
      model.lastWorktreesRefreshedAt = now.add(const Duration(seconds: 5));
      model.notifyListeners();
      await tester.pumpAndSettle();

      // 展开机器人子树验证：
      // 1) 清洗 ✳ 前缀后正确剥离 [Schedule] -> "定时等待审批"
      // 2) 标题仅 "[Schedule]" 原样保留
      // 3) taskTitle 优先于终端 OSC 标题 -> "任务原名优先"
      // 4) 已关闭的 term_ghost_closed 不再残留幽灵行
      await tester.tap(find.byKey(const ValueKey('home-bot-row-b1')));
      await tester.pumpAndSettle();
      expect(find.text('定时等待审批'), findsOneWidget);
      expect(find.text('[Schedule]'), findsOneWidget);
      expect(find.text('任务原名优先'), findsOneWidget);
      expect(find.text('已关闭幽灵任务'), findsNothing);

      // 切到「运行中」页签：机器人任务终端（含 waiting 态）完整可见，不因项目页过滤而消失
      await tester.tap(find.text('运行中'));
      await tester.pumpAndSettle();
      expect(find.text('[Schedule] 定时等待审批'), findsOneWidget);
      expect(find.text('常规终端'), findsOneWidget);

      await tester.pumpWidget(const SizedBox());
      await tester.pumpAndSettle();
    },
  );

  testWidgets(
    'collapsed bots header does not show unread bell for chat/lark unreads, and preserves unread bell across all levels for unread bot task',
    (tester) async {
      final rpc = _BotHomeRpc((method, params) async {
        if (method == 'bot.chat.list') {
          return {
            'self': 'me',
            'seq': 1,
            'items': [
              {
                'bot': {'id': 'b1', 'name': 'Keke', 'agent': 'claude'},
                'chats': [
                  {
                    'key': 'dm_b1',
                    'title': 'Keke',
                    'msgSeq': 43,
                  },
                ],
                'larkGroups': [
                  {
                    'chatName': '研发群',
                    'discussion': {
                      'key': 'grp_1',
                      'title': '研发群',
                      'msgSeq': 4,
                    },
                  },
                ],
              },
              {
                'bot': {'id': 'b2', 'name': '荷光者', 'agent': 'claude'},
              },
            ],
            'unassignedLark': [
              {
                'key': 'orphan_coffee',
                'title': '☕ 咖啡',
                'lark': true,
                'larkChatName': '☕ 咖啡',
                'msgSeq': 250,
              },
            ],
          };
        }
        return const {};
      });

      final unreadBellFinder = find.byWidgetPredicate(
        (w) => w is StatusHex && w.state == AgentState.unread,
      );

      // 场景 1：仅机器人聊天/飞书群/独立飞书群有未读，无未读任务终端
      final model = _BotHomeModel(rpc)
        ..worktrees = parseWorktrees([
          {
            'worktreeId': 'p1::w1',
            'repo': 'posse',
            'displayName': 'posse',
            'path': '/Users/x/posse',
            'isMainWorktree': true,
          },
        ]);

      await tester.pumpWidget(_wrap(model));
      await tester.pumpAndSettle();

      // 收起「机器人」卡片：标题栏不应出现橙色未读铃铛
      await tester.tap(find.text('机器人'));
      await tester.pumpAndSettle();
      expect(model.isCollapsed('__posse_bots__'), isTrue);
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bots-section')),
          matching: unreadBellFinder,
        ),
        findsNothing,
      );

      // 场景 2：注入一条未读机器人任务终端，三级折叠/展开链路上铃铛均连贯可见
      model.tabs = {
        'p1::w1': parseTabs('p1::w1', [
          {
            'type': 'terminal',
            'terminal': 'term_unread_task',
            'title': '巡检已完成',
            'launchAgent': 'claude',
            'taskId': 'k_u1',
            'botId': 'b2',
            'posseStatus': 'unread',
          },
        ]),
      };
      model.notifyListeners();
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));

      // 1) 「机器人」收起态：头部出现未读铃铛
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bots-section')),
          matching: unreadBellFinder,
        ),
        findsOneWidget,
      );

      // 2) 点开「机器人」卡片（荷光者子树仍收起）：铃铛落在荷光者父行上，不会消失
      await tester.tap(find.text('机器人'));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 300));
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bot-row-b2')),
          matching: unreadBellFinder,
        ),
        findsOneWidget,
      );
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bot-row-b1')),
          matching: unreadBellFinder,
        ),
        findsNothing,
      );

      // 3) 点开荷光者子树：父行收起信号隐藏，铃铛落在具体未读任务终端子行上
      await tester.tap(find.byKey(const ValueKey('home-bot-row-b2')));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 300));
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bot-row-b2')),
          matching: unreadBellFinder,
        ),
        findsNothing,
      );
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bot-task-term_unread_task')),
          matching: unreadBellFinder,
        ),
        findsOneWidget,
      );

      // 4) 反向折叠：收起荷光者子树后铃铛回到父行，再收起「机器人」卡片后铃铛回到顶层头部
      await tester.tap(find.byKey(const ValueKey('home-bot-row-b2')));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 300));
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bot-row-b2')),
          matching: unreadBellFinder,
        ),
        findsOneWidget,
      );
      await tester.tap(find.text('机器人'));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 300));
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bots-section')),
          matching: unreadBellFinder,
        ),
        findsOneWidget,
      );

      // 5) 信号优先级：同机器人下同时有 working 任务时，头部与父行优先展示 working 而非铃铛
      model.tabs = {
        'p1::w1': parseTabs('p1::w1', [
          {
            'type': 'terminal',
            'terminal': 'term_unread_task',
            'title': '巡检已完成',
            'launchAgent': 'claude',
            'taskId': 'k_u1',
            'botId': 'b2',
            'posseStatus': 'unread',
          },
          {
            'type': 'terminal',
            'terminal': 'term_working_task',
            'title': '正在执行',
            'launchAgent': 'claude',
            'taskId': 'k_w1',
            'botId': 'b2',
            'posseStatus': 'working',
          },
        ]),
      };
      model.notifyListeners();
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bots-section')),
          matching: unreadBellFinder,
        ),
        findsNothing,
      );
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bots-section')),
          matching: find.byWidgetPredicate(
            (w) => w is StatusHex && w.state == AgentState.working,
          ),
        ),
        findsOneWidget,
      );

      await tester.pumpWidget(const SizedBox());
      await tester.pump();
    },
  );

  testWidgets(
    'BotPolicyBadge distinguishes skip+workspace from skip+host and home bot rows show policy badges',
    (tester) async {
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: const Scaffold(
            body: Column(
              children: [
                BotPolicyBadge(permission: 'readonly'),
                BotPolicyBadge(permission: 'ask'),
                BotPolicyBadge(permission: 'skip', sandbox: 'workspace'),
                BotPolicyBadge(permission: 'skip', sandbox: 'host'),
                BotPolicyBadge(permission: ''),
              ],
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.text('只读'), findsOneWidget);
      expect(find.text('需审批'), findsOneWidget);
      expect(find.text('工作区'), findsOneWidget);
      expect(find.text('自动'), findsOneWidget);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('en'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: const Scaffold(
            body: Column(
              children: [
                BotPolicyBadge(permission: 'readonly'),
                BotPolicyBadge(permission: 'ask'),
                BotPolicyBadge(permission: 'skip', sandbox: 'workspace'),
                BotPolicyBadge(permission: 'skip', sandbox: 'host'),
              ],
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.text('Read-only'), findsOneWidget);
      expect(find.text('Confirm'), findsOneWidget);
      expect(find.text('Workspace'), findsOneWidget);
      expect(find.text('Auto'), findsOneWidget);

      final rpc = _BotHomeRpc((method, params) async {
        if (method == 'bot.chat.list') {
          return {
            'self': 'me',
            'seq': 1,
            'items': [
              {
                'bot': {
                  'id': 'b_ws',
                  'name': '工作区助手',
                  'agent': 'claude',
                  'permission': 'skip',
                  'sandbox': 'workspace',
                },
              },
              {
                'bot': {
                  'id': 'b_host',
                  'name': '全自动助手',
                  'agent': 'codex',
                  'permission': 'skip',
                  'sandbox': 'host',
                },
              },
              {
                'bot': {
                  'id': 'b_ro',
                  'name': '只读排查官',
                  'agent': 'antigravity',
                  'permission': 'readonly',
                },
              },
              {
                'bot': {
                  'id': 'b_legacy',
                  'name': '旧版机器人',
                  'agent': 'claude',
                },
              },
            ],
            'unassignedLark': const <Object>[],
          };
        }
        return const {};
      });

      final model = _BotHomeModel(rpc);
      await tester.pumpWidget(_wrap(model));
      await tester.pumpAndSettle();

      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bot-policy-b_ws')),
          matching: find.text('工作区'),
        ),
        findsOneWidget,
      );
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bot-policy-b_host')),
          matching: find.text('自动'),
        ),
        findsOneWidget,
      );
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('home-bot-policy-b_ro')),
          matching: find.text('只读'),
        ),
        findsOneWidget,
      );
      expect(
        find.byKey(const ValueKey('home-bot-policy-b_legacy')),
        findsNothing,
      );

      await tester.pumpWidget(const SizedBox());
      await tester.pump();
    },
  );

  testWidgets(
    'pendingPerms surfaces waiting status on collapsed bots header, bot row, and chat row and clears when resolved',
    (tester) async {
      var pendingPerms = 1;
      final rpc = _BotHomeRpc((method, params) async {
        if (method == 'bot.chat.list') {
          return {
            'self': 'me',
            'seq': pendingPerms == 1 ? 2 : 3,
            'items': [
              {
                'bot': {'id': 'b_coffee', 'name': '咖啡', 'agent': 'antigravity'},
                'chats': [
                  {
                    'key': 'dm_coffee',
                    'title': '咖啡',
                    'active': 1,
                    'pendingPerms': pendingPerms,
                  },
                ],
              },
            ],
            'unassignedLark': const <Object>[],
          };
        }
        return const {};
      });

      final waitingFinder = find.byWidgetPredicate(
        (w) => w is StatusHex && w.state == AgentState.waiting,
      );

      final model = _BotHomeModel(rpc);
      await tester.pumpWidget(_wrap(model));
      await tester.pumpAndSettle();

      // 折叠态机器人行应冒泡显示黄色等待图标
      expect(waitingFinder, findsWidgets);

      // 收起「机器人」卡片：头部也应亮黄色等待图标
      await tester.tap(find.text('机器人'));
      await tester.pumpAndSettle();
      expect(waitingFinder, findsOneWidget);

      // 审批清零后，刷新应消除等待图标
      pendingPerms = 0;
      await model.refreshBotChats();
      await tester.pumpAndSettle();
      expect(waitingFinder, findsNothing);

      await tester.pumpWidget(const SizedBox());
      await tester.pump();
    },
  );
}
