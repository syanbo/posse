import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';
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

      // 展开态可见机器人、飞书群及待处理提示
      expect(find.text('代码审查官'), findsOneWidget);
      expect(find.text('研发群'), findsOneWidget);
      expect(find.text('发布管家'), findsOneWidget);
      expect(find.text('自动打包发布'), findsOneWidget);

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
    'home bots card partitions >3 bots into active + collapsible drawer, lists parallel chats and creates new chat',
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

      // 超过 3 个机器人：活跃区仅展示活跃的架构师及其两条并行会话，其余 3 个折叠进底部抽屉
      expect(find.text('重构认证'), findsOneWidget);
      expect(find.text('数据库索引'), findsOneWidget);
      expect(find.byKey(const ValueKey('home-bots-drawer')), findsOneWidget);
      expect(find.text('其他 3 个机器人'), findsOneWidget);
      expect(find.text('测试官'), findsNothing);

      // 展开抽屉看到其余 3 个机器人卡片
      await tester.tap(find.byKey(const ValueKey('home-bots-drawer')));
      await tester.pumpAndSettle();
      expect(find.text('前端'), findsOneWidget);
      expect(find.text('后端'), findsOneWidget);
      expect(find.text('测试官'), findsOneWidget);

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
              c.$2['workspaceId'] == 'w2',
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

      // 主行显示机器人名一次，子行中「主聊天」置顶在最上方，其余并行会话紧随其后
      expect(find.text('Architect'), findsOneWidget);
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
}
