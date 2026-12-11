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
}
