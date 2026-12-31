import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:file_selector_platform_interface/file_selector_platform_interface.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:image_picker_platform_interface/image_picker_platform_interface.dart';
import 'package:plugin_platform_interface/plugin_platform_interface.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/session_bar.dart';
import 'package:posse_mobile/discussions/api.dart';
import 'package:posse_mobile/discussions/room.dart';
import 'package:posse_mobile/discussions/models.dart';
import 'package:posse_mobile/discussions/member_form.dart';
import 'package:posse_mobile/workspace/models.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/terminal/frames.dart';
import 'package:posse_mobile/ui/loading.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';

import 'package:posse_mobile/ui/reicon.dart';
import 'reicon_finder.dart';

class DiscRpc implements PhoneRpc {
  final calls = <({String method, DiscJson params})>[];
  bool failPost = false;
  bool old = false;
  bool archived = false;
  int seq = 1;
  Future<DiscJson> Function(String, DiscJson)? handler;
  @override
  Future<DiscJson> call(
    String method,
    DiscJson params, {
    Duration? timeout,
  }) async {
    calls.add((method: method, params: Map.of(params)));
    if (handler != null) return handler!(method, params);
    if (old) throw RpcException('method_not_found', '');
    final disc = {
      'key': 'room',
      'title': 'Design review',
      'status': archived ? 'archived' : 'active',
      'rev': seq,
      'msgSeq': seq,
    };
    if (method == 'discussion.list') {
      return {
        'self': 'self',
        'seq': seq,
        'items': [disc],
      };
    }
    if (method == 'discussion.post') {
      if (failPost) {
        failPost = false;
        throw TimeoutException('post');
      }
      seq++;
      return {};
    }
    if (method == 'discussion.show') {
      return {
        'discussion': disc,
        'members': [
          {
            'id': 'mine',
            'name': 'Reviewer',
            'agent': 'claude',
            'owner': 'self',
          },
          {
            'id': 'other',
            'name': 'Other agent',
            'agent': 'codex',
            'owner': 'other',
          },
        ],
        'messages': [
          {
            'id': 'm1',
            'seq': 1,
            'authorName': 'Reviewer',
            'body': '## Review\nWe can reuse the existing discussion service.\n\n- Keep retries idempotent\n- Preserve your reading position',
            'createdAt': '2026-11-06T10:00:00Z',
          },
        ],
        'executions': <DiscJson>[],
        'more': false,
        'moreAfter': false,
      };
    }
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class DiscModel extends PosseAppModel {
  DiscModel(this.fake)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());
  final DiscRpc fake;
  @override
  PhoneRpc? get rpc => fake;
  @override
  String? get activeId => 'test-computer';
}

Future<void> settle(WidgetTester t) async {
  for (var i = 0; i < 5; i++) {
    await t.pump(const Duration(milliseconds: 200));
  }
}

void main() {
  setUp(() => SharedPreferences.setMockInitialValues({}));
  test(
    'upload corrects JPEG returned with a PNG name without changing bytes',
    () async {
      final dir = await Directory.systemTemp.createTemp('discussion-image-');
      addTearDown(() => dir.delete(recursive: true));
      final file = File('${dir.path}/photo.PNG');
      final rpc = DiscRpc();
      final model = DiscModel(rpc);
      addTearDown(model.dispose);
      for (final bytes in [
        [0xff, 0xd8, 0xff, 0xe1],
        [0x89, 0x50, 0x4e, 0x47],
      ]) {
        await file.writeAsBytes(bytes);
        rpc.calls.clear();
        await DiscussionApi(model).upload(XFile(file.path), (_) {});
        expect(
          rpc.calls.first.params['name'],
          bytes.first == 0xff ? 'photo.jpg' : 'photo.PNG',
        );
        final chunk = rpc.calls.singleWhere(
          (c) => c.method == 'discussion.upload.chunk',
        );
        expect(rpcBytes(chunk.params['content']), bytes);
      }
    },
  );
  testWidgets(
    'send retry keeps its request ID and routes to bound member without @ popup',
    (t) async {
      final rpc = DiscRpc()..failPost = true;
      rpc.handler = (method, params) async {
        if (method == 'discussion.show') {
          return {
            'discussion': {
              'key': 'room',
              'title': 'Design review',
              'status': 'active',
              'botId': 'bot_rev',
              'rev': 1,
              'msgSeq': 1,
            },
            'members': [
              {
                'id': 'mine',
                'name': 'Reviewer',
                'agent': 'claude',
                'botId': 'bot_rev',
                'owner': 'self',
              },
            ],
            'messages': <DiscJson>[],
            'executions': <DiscJson>[],
            'more': false,
            'moreAfter': false,
          };
        }
        if (method == 'discussion.post') {
          if (rpc.failPost) {
            rpc.failPost = false;
            throw TimeoutException('post');
          }
          return {};
        }
        return {};
      };
      final model = DiscModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await t.pumpAndSettle();
      await t.enterText(find.byType(TextField), '@Please review');
      await t.pumpAndSettle();
      expect(find.text('Other agent'), findsNothing);
      await t.tap(find.byTooltip('发送'));
      await t.pumpAndSettle();
      await t.tap(find.byTooltip('重试'));
      await t.pumpAndSettle();
      final posts = rpc.calls
          .where((c) => c.method == 'discussion.post')
          .toList();
      expect(posts.length, 2);
      expect(posts.first.params['clientId'], posts.last.params['clientId']);
      expect(posts.last.params['target'], 'mine');
      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
      model.dispose();
    },
  );
  for (final more in [false, true]) {
    testWidgets('poll keeps bottom stable with earlier row=$more', (t) async {
      t.view.physicalSize = const Size(360, 780);
      t.view.devicePixelRatio = 1;
      addTearDown(t.view.reset);
      final rpc = DiscRpc();
      var count = 4;
      rpc.handler = (_, params) async => {
        'discussion': {
          'key': 'room',
          'title': 'Review',
          'rev': count,
          'msgSeq': count,
        },
        'messages': [
          for (var i = 1; i <= count; i++)
            {
              'id': 'm$i',
              'seq': i,
              'authorName': 'Reviewer',
              'body': List.filled(i * 3, 'Message $i content').join('\n\n'),
            },
        ],
        'more': more,
      };
      final model = DiscModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await t.pumpAndSettle();
      final listView = t.widget<ListView>(find.byType(ListView));
      expect(listView.reverse, isTrue);
      final controller = listView.controller!;
      expect(controller.offset, 0);
      final initialExtent = controller.position.maxScrollExtent;
      final offsets = <double>[];
      void record() => offsets.add(controller.offset);
      controller.addListener(record);
      for (var i = 0; i < 3; i++) {
        await t.pump(const Duration(seconds: 2));
        await t.pumpAndSettle();
      }
      expect(offsets.where((offset) => offset.abs() > 0.01), isEmpty);
      controller.removeListener(record);
      count++;
      await t.pump(const Duration(seconds: 2));
      await t.pumpAndSettle();
      expect(controller.offset, 0);
      expect(controller.position.maxScrollExtent, greaterThan(initialExtent));
      controller.jumpTo(200);
      await t.pumpAndSettle();
      final reading = controller.offset;
      final anchorFinder = find.textContaining('Message 4').first;
      expect(anchorFinder, findsOneWidget);
      final beforeY = t.getTopLeft(anchorFinder).dy;
      count++;
      await t.pump(const Duration(seconds: 2));
      await t.pumpAndSettle();
      // 倒序列表底部插入新消息时，视口锚点补偿应增大 offset，使正在阅读的历史消息纵坐标保持不动
      expect(controller.offset, greaterThan(reading));
      expect(t.getTopLeft(anchorFinder).dy, closeTo(beforeY, 1.5));
      expect(t.takeException(), isNull);
      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
      model.dispose();
    });
  }
  testWidgets(
    'a send the Mac refused unlocks the composer with a new request ID',
    (t) async {
      final rpc = DiscRpc();
      final base = DiscRpc();
      var refuse = true;
      rpc.handler = (method, params) async {
        if (method == 'discussion.post' && refuse) {
          refuse = false;
          throw RpcException(
            'conflict',
            'you can only send requests to your own agents',
          );
        }
        return base.call(method, params);
      };
      final model = DiscModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await t.pumpAndSettle();
      await t.enterText(find.byType(TextField), 'first try');
      await t.pump();
      await t.tap(find.byTooltip('发送'));
      await t.pumpAndSettle();
      expect(t.widget<TextField>(find.byType(TextField)).enabled, isTrue);
      await t.enterText(find.byType(TextField), 'second try');
      await t.pump();
      await t.tap(find.byTooltip('发送'));
      await t.pumpAndSettle();
      final posts = rpc.calls
          .where((c) => c.method == 'discussion.post')
          .toList();
      expect(posts, hasLength(2));
      expect(posts.last.params['body'], 'second try');
      expect(
        posts.last.params['clientId'],
        isNot(posts.first.params['clientId']),
      );
      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
      model.dispose();
    },
  );

  testWidgets('details show their own errors and keep polling', (t) async {
    final rpc = DiscRpc();
    final base = DiscRpc();
    rpc.handler = (method, params) async {
      if (method == 'discussion.archive') {
        throw RpcException('conflict', 'archive refused for the test');
      }
      return base.call(method, params);
    };
    final model = DiscModel(rpc);
    await t.pumpWidget(
      MaterialApp(
        home: DiscussionRoom(
          api: DiscussionApi(model),
          room: 'room',
          self: 'self',
        ),
      ),
    );
    await t.pumpAndSettle();
    await t.tap(find.byTooltip('会话详情'));
    await t.pumpAndSettle();
    // 详情页开着：每 2 秒的轮询照常
    final before = rpc.calls.where((c) => c.method == 'discussion.show').length;
    await t.pump(const Duration(seconds: 5));
    final after = rpc.calls.where((c) => c.method == 'discussion.show').length;
    expect(
      after,
      greaterThan(before),
      reason: 'polling stopped under the details page',
    );
    // 详情抽屉上的操作没成：报错显示在抽屉里
    await t.scrollUntilVisible(
      find.text('归档'),
      200,
      scrollable: find.byType(Scrollable).last,
    );
    await t.tap(find.text('归档'));
    await t.pumpAndSettle();
    await t.tap(find.widgetWithText(FilledButton, '归档').last);
    await t.pumpAndSettle();
    expect(find.textContaining('archive refused for the test'), findsOneWidget);
    // 一次性的提示过一会儿自己消失
    await t.pump(noticeLife + const Duration(seconds: 1));
    await t.pumpWidget(const SizedBox());
    await t.pumpAndSettle();
    model.dispose();
  });

  testWidgets('tapping an attachment twice downloads it once', (t) async {
    final rpc = DiscRpc();
    final pending = Completer<DiscJson>();
    final base = DiscRpc();
    rpc.handler = (method, params) async {
      if (method == 'discussion.attachment.read') return pending.future;
      final out = await base.call(method, params);
      if (method == 'discussion.show') {
        final messages = discList(out['messages']);
        messages.first['attachments'] = [
          {'id': 'a1', 'name': 'notes.txt', 'type': 'text/plain', 'size': 4},
        ];
      }
      return out;
    };
    final model = DiscModel(rpc);
    await t.pumpWidget(
      MaterialApp(
        home: DiscussionRoom(
          api: DiscussionApi(model),
          room: 'room',
          self: 'self',
        ),
      ),
    );
    await t.pumpAndSettle();
    await t.tap(find.text('notes.txt'));
    await t.pump();
    await t.tap(find.text('notes.txt'));
    await t.pump();
    final reads = rpc.calls.where(
      (c) => c.method == 'discussion.attachment.read',
    );
    expect(reads.length, 1);
    pending.completeError(RpcException('closed', ''));
    await t.pumpWidget(const SizedBox());
    await t.pumpAndSettle();
    model.dispose();
  });

  testWidgets('old desktop gives upgrade message', (t) async {
    final model = DiscModel(DiscRpc()..old = true);
    await t.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: DiscussionRoom(
          api: DiscussionApi(model),
          room: 'room',
          self: 'self',
        ),
      ),
    );
    await t.pumpAndSettle();
    expect(
      find.text(lookupAppLocalizations(const Locale('zh')).errorOldDesktop),
      findsOneWidget,
    );
    await t.pumpWidget(const SizedBox());
    await t.pumpAndSettle();
    model.dispose();
  });
  testWidgets('a question choice answers in one tap and keeps the draft', (
    t,
  ) async {
    final fake = DiscRpc();
    var answered = false;
    fake.handler = (method, params) async {
      if (method == 'discussion.answer') answered = true;
      return {
        'discussion': {
          'key': 'room',
          'title': 'Design review',
          'status': 'active',
          'rev': answered ? 2 : 1,
          'msgSeq': answered ? 2 : 1,
        },
        'members': [
          {'id': 'mine', 'name': 'Reviewer', 'agent': 'claude', 'owner': ''},
        ],
        'messages': [
          {
            'id': 'q1',
            'seq': 1,
            'kind': 'question',
            'authorName': 'Reviewer',
            'authorAgent': 'claude',
            'body': 'Which branch?',
            'question': 'm_q',
            'execution': 'x1',
            'choices': ['main', 'a new branch'],
            'createdAt': '2026-11-06T10:00:00Z',
          },
          if (answered)
            {
              'id': 'a1',
              'seq': 2,
              'kind': 'answer',
              'body': 'a new branch',
              'question': 'm_q',
              'execution': 'x1',
              'createdAt': '2026-11-06T10:01:00Z',
            },
        ],
        'executions': [
          {
            'id': 'x1',
            'message': 'm0',
            'member': 'mine',
            'state': answered ? 'running' : 'waiting',
            'owner': '',
          },
        ],
        'more': false,
        'moreAfter': false,
      };
    };
    final model = DiscModel(fake);
    await t.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        home: DiscussionRoom(
          api: DiscussionApi(model),
          room: 'room',
          self: 'self',
        ),
      ),
    );
    // 进行中的执行有一直在动的指示，等不到静止：按时间推进
    await settle(t);
    await t.enterText(find.byType(TextField), 'my draft');
    await t.tap(find.text('a new branch'));
    await settle(t);
    final call = fake.calls.lastWhere((c) => c.method == 'discussion.answer');
    expect(call.params['question'], 'm_q');
    expect(call.params['body'], 'a new branch');
    expect(call.params['clientId'], 'choice-m_q-1');
    expect(find.text('my draft'), findsOneWidget);
    // 答过之后按钮收起，答案作为一条消息留着
    expect(find.text('main'), findsNothing);
    await t.pumpWidget(const SizedBox());
    await settle(t);
    model.dispose();
  });
  testWidgets('active composer fits a narrow screen with the keyboard', (
    t,
  ) async {
    t.view.physicalSize = const Size(360, 780);
    t.view.devicePixelRatio = 1;
    t.view.viewInsets = const FakeViewPadding(bottom: 320);
    addTearDown(t.view.reset);
    final model = DiscModel(DiscRpc());
    await t.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        home: DiscussionRoom(
          api: DiscussionApi(model),
          room: 'room',
          self: 'self',
        ),
      ),
    );
    await t.pumpAndSettle();
    await t.enterText(
      find.byType(TextField),
      'First line\nSecond line\nThird line',
    );
    await t.pumpAndSettle();
    expect(t.takeException(), isNull);
    await t.pumpWidget(const SizedBox());
    await t.pumpAndSettle();
    model.dispose();
  });
  for (final unknown in [false, true]) {
    testWidgets(
      'member form project filter and retry on update unknown=$unknown',
      (t) async {
        final rpc = DiscRpc();
        var attempts = 0;
        rpc.handler = (method, p) async {
          if (method == 'preflight.detectAgents') {
            return {
              'agents': ['claude'],
            };
          }
          if (attempts++ == 0) {
            throw RpcException(
              'conflict',
              'host offline',
              unknown ? {'unknown': true, 'clientId': p['clientId']} : null,
            );
          }
          return {};
        };
        final model = DiscModel(rpc)
          ..agents = ['claude']
          ..worktrees = [
            const WorktreeRow(
              id: 'other::w1',
              repo: 'Other',
              name: 'main',
              path: '/other',
              branch: 'main',
              live: 0,
            ),
            const WorktreeRow(
              id: 'project::w2',
              repo: 'Project',
              name: 'main',
              path: '/project',
              branch: 'main',
              live: 0,
            ),
          ];
        await t.pumpWidget(
          MaterialApp(
            home: Builder(
              builder: (context) => Scaffold(
                body: TextButton(
                  onPressed: () => openMemberPage(
                    context,
                    api: DiscussionApi(model),
                    discussion: 'room',
                    member: const {
                      'id': 'm1',
                      'name': 'Claude',
                      'agent': 'claude',
                    },
                    workspace: '',
                    project: 'project',
                  ),
                  child: const Text('Open'),
                ),
              ),
            ),
          ),
        );
        await t.tap(find.text('Open'));
        await t.pumpAndSettle();
        expect(find.text('Other / main'), findsNothing);
        expect(find.text('Project / main'), findsOneWidget);
        final name = find.byType(TextField).first;
        expect(t.widget<TextField>(name).controller!.text, 'Claude');
        await t.enterText(name, 'Reviewer');
        await t.tap(find.text('保存'));
        await t.pumpAndSettle();
        expect(t.widget<TextField>(name).enabled, !unknown);
        Iterable<({String method, DiscJson params})> updateCalls() =>
            rpc.calls.where((c) => c.method != 'preflight.detectAgents');
        final id = updateCalls().single.params['clientId'];
        expect(updateCalls().single.method, 'discussion.member.update');
        if (!unknown) {
          await t.enterText(name, 'Edited');
        }
        await t.tap(find.text('重试'));
        await t.pumpAndSettle();
        expect(updateCalls().last.params['workspace'], 'project::w2');
        expect(updateCalls().last.params['clientId'] == id, unknown);
        await t.pumpWidget(const SizedBox());
        await t.pumpAndSettle();
        model.dispose();
      },
    );
  }
  for (final language in ['en', 'zh']) {
    testWidgets('room small screen $language', (t) async {
      t.view.physicalSize = const Size(360, 780);
      t.view.devicePixelRatio = 1;
      addTearDown(t.view.reset);
      final model = DiscModel(DiscRpc()..archived = true);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: Locale(language),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await t.pumpAndSettle();
      expect(t.takeException(), isNull);
      final l = lookupAppLocalizations(Locale(language));
      expect(find.text(l.discReadOnly), findsOneWidget);
      expect(find.byType(TextField), findsNothing);
      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
      model.dispose();
    });
  }
  testWidgets(
    'single-bot room quotes and sends directly to bound member without @ picker',
    (t) async {
      final rpc = DiscRpc();
      rpc.handler = (method, params) async {
        if (method == 'discussion.post') return {};
        if (method == 'discussion.show') {
          return {
            'discussion': {
              'key': 'room',
              'title': 'Design review',
              'status': 'active',
              'botId': 'bot_claude',
              'rev': 2,
              'msgSeq': 2,
            },
            'members': [
              {
                'id': 'a1',
                'name': 'Claude',
                'agent': 'claude',
                'botId': 'bot_claude',
                'owner': 'self',
              },
            ],
            'messages': [
              {
                'id': 'm1',
                'seq': 1,
                'kind': 'reply',
                'authorMember': 'a1',
                'authorAgent': 'claude',
                'authorName': 'Claude',
                'body': 'Initial proposal ready.',
                'createdAt': '2026-11-24T08:00:00Z',
              },
            ],
            'executions': <DiscJson>[],
            'more': false,
            'moreAfter': false,
          };
        }
        return {};
      };
      final model = DiscModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.light),
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await t.pumpAndSettle();

      // 长按 Agent 回复点「引用」后显示引用芯片；点 × 清空引用
      await t.longPress(find.text('Initial proposal ready.'));
      await t.pumpAndSettle();
      await t.tap(find.text('引用'));
      await t.pumpAndSettle();
      expect(find.textContaining('引用 · '), findsOneWidget);
      final quoteChip = find.ancestor(
        of: find.textContaining('引用 · '),
        matching: find.byType(Container),
      ).first;
      await t.tap(
        find.descendant(
          of: quoteChip,
          matching: find.byReicon(Reicons.close),
        ),
      );
      await t.pumpAndSettle();
      expect(find.textContaining('引用 · '), findsNothing);

      // 输入含 @ 文本直接发往绑定机器人成员，不弹候选列表、不带多目标 targets
      await t.enterText(find.byType(TextField), 'Review @other cleanly');
      await t.pump();
      await t.tap(find.byTooltip('发送'));
      await t.pumpAndSettle();

      final post = rpc.calls.lastWhere((c) => c.method == 'discussion.post');
      expect(post.params['target'], 'a1');
      expect(post.params.containsKey('targets'), isFalse);
      expect(post.params['body'], 'Review @other cleanly');

      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
      model.dispose();
    },
  );
  testWidgets(
    'execution renders live progress and toggles collapsible activity trace',
    (t) async {
      final rpc = DiscRpc();
      final now = DateTime.now().toUtc();
      rpc.handler = (method, params) async {
        if (method == 'discussion.execution.trace') {
          return {
            'execId': params['execution'],
            'eventCount': 3,
            'finalized': true,
            'summary': {
              'tools': 2,
              'commands': 1,
              'events': [
                {
                  'kind': 'tool',
                  'name': 'Read',
                  'detail': 'lib/discussions/room.dart',
                  'count': 2,
                },
                {
                  'kind': 'cli',
                  'name': 'shell',
                  'detail': 'fvm flutter test',
                },
              ],
            },
          };
        }
        if (method == 'discussion.show') {
          return {
            'discussion': {
              'key': 'room',
              'title': 'Design review',
              'status': 'active',
              'rev': 3,
              'msgSeq': 2,
            },
            'members': [
              {'id': 'a1', 'name': 'Claude', 'agent': 'claude', 'owner': 'self'},
              {'id': 'a2', 'name': 'Codex', 'agent': 'codex', 'owner': 'self'},
              {'id': 'a3', 'name': 'Remote', 'agent': 'grok', 'owner': 'other'},
            ],
            'messages': [
              {
                'id': 'm1',
                'seq': 1,
                'kind': 'user',
                'body': 'Check together',
                'target': 'a1',
                'targetName': 'Claude',
                'targets': [
                  {'id': 'a1', 'name': 'Claude', 'execution': 'x1'},
                  {'id': 'a2', 'name': 'Codex', 'execution': 'x2'},
                  {'id': 'a3', 'name': 'Remote', 'execution': 'x3'},
                ],
                'createdAt': now.subtract(const Duration(minutes: 1)).toIso8601String(),
              },
            ],
            'executions': [
              {
                'id': 'x1',
                'message': 'm1',
                'member': 'a1',
                'state': 'done',
                'owner': 'self',
                'traceCount': 3,
                'startedAt': now.subtract(const Duration(seconds: 50)).toIso8601String(),
                'endedAt': now.subtract(const Duration(seconds: 22)).toIso8601String(),
              },
              {
                'id': 'x2',
                'message': 'm1',
                'member': 'a2',
                'state': 'running',
                'owner': 'self',
                'startedAt': now.subtract(const Duration(seconds: 18)).toIso8601String(),
              },
              {
                'id': 'x3',
                'message': 'm1',
                'member': 'a3',
                'state': 'running',
                'owner': 'other',
                'startedAt': now.subtract(const Duration(seconds: 10)).toIso8601String(),
              },
            ],
            'progress': {
              'x2': {
                'tool': 'shell',
                'toolInput': 'go test ./internal/store',
                'subagents': 1,
              },
            },
            'more': false,
            'moreAfter': false,
          };
        }
        return {};
      };
      final model = DiscModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.light),
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await settle(t);

      // 多 @ 标签和实时进度行（工具名 + 命令 + 子代理角标 + 已完成固定耗时）
      expect(find.text('@Claude'), findsOneWidget);
      expect(find.text('@Codex'), findsOneWidget);
      expect(find.text('@Remote'), findsOneWidget);
      expect(find.text('28s'), findsOneWidget);
      expect(find.text('go test ./internal/store'), findsOneWidget);
      expect(find.text('1 个子代理'), findsOneWidget);

      // 仅本机拥有者显示过程按钮：x1 有「过程 (3)」，x2 有「过程」，他人电脑的 x3 不显示
      expect(find.text('过程 (3)'), findsOneWidget);
      expect(find.text('过程'), findsOneWidget);

      // 点击展开 x1 过程面板：触发 discussion.execution.trace 并渲染事件
      await t.tap(find.text('过程 (3)'));
      await settle(t);
      expect(
        rpc.calls.any(
          (c) =>
              c.method == 'discussion.execution.trace' &&
              c.params['execution'] == 'x1',
        ),
        isTrue,
      );
      expect(find.text('lib/discussions/room.dart'), findsOneWidget);
      expect(find.text('x2'), findsOneWidget);
      expect(find.text('fvm flutter test'), findsOneWidget);

      // 再点收起
      await t.tap(find.text('过程 (3)'));
      await settle(t);
      expect(find.text('lib/discussions/room.dart'), findsNothing);

      await t.pumpWidget(const SizedBox());
      await settle(t);
      model.dispose();
    },
  );

  testWidgets(
    'member edit page and question reply',
    (t) async {
      final rpc = DiscRpc();
      final disc = {
        'key': 'room',
        'title': '重做登录流程',
        'status': 'active',
        'rev': 2,
        'msgSeq': 2,
      };
      rpc.handler = (method, params) async {
        if (method == 'discussion.show') {
          return {
            'discussion': disc,
            'members': [
              {
                'id': 'plan',
                'name': 'Claude 方案',
                'agent': 'claude',
                'owner': 'self',
              },
            ],
            'messages': [
              {
                'id': 'm1',
                'seq': 1,
                'kind': 'question',
                'authorMember': 'plan',
                'authorAgent': 'claude',
                'authorName': 'Claude 方案',
                'body': '钥匙串用主 App 还是共享的？',
                'question': 'q1',
                'execution': 'x1',
                'createdAt': '2026-11-06T10:00:00Z',
              },
            ],
            'executions': [
              {
                'id': 'x1',
                'message': 'm1',
                'member': 'plan',
                'state': 'waiting',
                'owner': 'self',
              },
            ],
            'more': false,
            'moreAfter': false,
          };
        }
        return {};
      };
      final model = DiscModel(rpc);
      Widget app(Widget home) => MaterialApp(
        theme: posseTheme(Brightness.dark),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: home,
      );

      await t.pumpWidget(
        app(DiscussionRoom(api: DiscussionApi(model), room: 'room', self: 'self')),
      );
      await t.pumpAndSettle();

      // 点提问卡的「回答」切入回答模式
      await t.tap(find.text('回答'));
      await t.pumpAndSettle();
      expect(find.text('回答 Claude 方案'), findsOneWidget);

      // 讨论详情点自己的 Agent 进入成员编辑页
      await t.tap(find.byTooltip('会话详情'));
      await t.pumpAndSettle();
      await t.tap(find.text('Claude 方案').last);
      await t.pumpAndSettle();
      expect(find.text('编辑 Agent'), findsOneWidget);

      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
      model.dispose();
    },
  );

  testWidgets('bot room supports /new reset via details panel and composer', (
    t,
  ) async {
    final rpc = DiscRpc();
    String? resetRoom;
    rpc.handler = (method, params) async {
      if (method == 'bot.chat.reset') {
        resetRoom = params['discussion'] as String?;
        return {
          'archived': resetRoom,
          'discussion': {
            'key': 'self/d_dm_2',
            'title': '研发搭档',
            'status': 'active',
            'botId': 'bot_dev',
          },
        };
      }
      if (method == 'discussion.show') {
        final key = params['discussion'] as String;
        return {
          'discussion': {
            'key': key,
            'title': '研发搭档',
            'status': 'active',
            'botId': 'bot_dev',
            'rev': 1,
            'msgSeq': 0,
          },
          'members': [
            {
              'id': 'mb_1',
              'name': '研发搭档',
              'agent': 'claude',
              'botId': 'bot_dev',
            },
          ],
          'messages': [],
          'executions': [],
          'more': false,
          'moreAfter': false,
        };
      }
      return {};
    };
    final model = DiscModel(rpc);
    await t.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: DiscussionRoom(
          api: DiscussionApi(model),
          room: 'self/d_dm',
          self: 'self',
        ),
      ),
    );
    await t.pumpAndSettle();
    // 顶栏不再裸挂 /new 文字按钮，统一收进详情面板（且输入框支持直接发 /new）
    expect(find.text('/new 换新'), findsNothing);
    expect(find.text('重置当前会话'), findsNothing);

    await t.tap(find.byTooltip('会话详情'));
    await t.pumpAndSettle();
    expect(find.byKey(const ValueKey('disc-details-reset')), findsOneWidget);
    await t.tap(find.byKey(const ValueKey('disc-details-reset')));
    await t.pumpAndSettle();
    expect(resetRoom, 'self/d_dm');

    // 验证输入框直接发送 /new 同样触发 bot.chat.reset
    resetRoom = null;
    await t.enterText(find.byType(TextField).last, '/new');
    await t.pump();
    await t.tap(find.byTooltip('发送'));
    await t.pumpAndSettle();
    expect(resetRoom, 'self/d_dm_2');

    await t.pumpWidget(const SizedBox());
    await t.pumpAndSettle();
    model.dispose();
  });

  testWidgets(
    'room renders streaming draft, topbar live worker terminal button, and switches bot workspace',
    (t) async {
      final rpc = DiscRpc();
      String? switchedWs;
      rpc.handler = (method, params) async {
        if (method == 'discussion.show') {
          return {
            'discussion': {
              'key': 'self/d_bot',
              'title': '架构师',
              'status': 'active',
              'botId': 'bot_arch',
              'projectName': 'posse',
              'workspaceId': 'w1',
              'rev': 2,
              'msgSeq': 1,
            },
            'live': {'term_worker_1': 'working'},
            'progress': {
              'ex_1': {
                'stage': 'responding',
                'draft': '这是正在流式输出的回复草稿',
              },
            },
            'members': [
              {
                'id': 'mb_1',
                'name': '架构师',
                'agent': 'claude',
                'botId': 'bot_arch',
                'worker': 'term_worker_1',
                'workspaceId': 'w1',
                'owner': 'self',
              },
            ],
            'messages': [
              {
                'id': 'm1',
                'seq': 1,
                'kind': 'chat',
                'authorName': '我',
                'body': '分析下方案',
                'createdAt': '2026-12-11T08:00:00Z',
              },
            ],
            'executions': [
              {
                'id': 'ex_1',
                'message': 'm1',
                'member': 'mb_1',
                'memberName': '架构师',
                'agent': 'claude',
                'state': 'running',
                'owner': 'self',
              },
            ],
            'more': false,
            'moreAfter': false,
          };
        }
        if (method == 'bot.chat.workspace') {
          switchedWs = params['workspaceId'] as String?;
          return {'pending': false};
        }
        return {};
      };

      final model = DiscModel(rpc)
        ..worktrees = [
          const WorktreeRow(
            id: 'p1::w1',
            repo: 'posse',
            name: 'posse',
            path: '/posse',
            branch: 'main',
            live: 0,
            isMain: true,
          ),
          const WorktreeRow(
            id: 'p2::w2',
            repo: 'backend',
            name: 'backend',
            path: '/backend',
            branch: 'main',
            live: 0,
            isMain: true,
          ),
        ];

      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'self/d_bot',
            self: 'self',
          ),
        ),
      );
      await settle(t);

      // 流式草稿和顶栏 Agent 终端快捷按钮均可见
      expect(find.text('这是正在流式输出的回复草稿'), findsOneWidget);
      expect(find.byKey(const ValueKey('disc-topbar-terminal')), findsOneWidget);

      // 打开详情页点击切换工作项目并选择 backend（应传手机网关要求的 <projectId>::<workspaceId>）
      await t.tap(find.byTooltip('会话详情'));
      await settle(t);
      expect(find.text('切换工作项目'), findsOneWidget);
      await t.tap(find.text('切换工作项目'));
      await settle(t);
      await t.tap(find.text('backend'));
      await settle(t);
      expect(switchedWs, 'p2::w2');

      await t.pumpWidget(const SizedBox());
      await settle(t);
      model.dispose();
    },
  );

  testWidgets(
    'execPermissionCard filters invalid ids, localizes allow_session, and enforces writable & in-flight lock',
    (t) async {
      final decideGate = Completer<void>();
      var archived = false;
      final rpc = DiscRpc();
      rpc.handler = (method, params) async {
        if (method == 'discussion.show') {
          return {
            'discussion': {
              'key': 'room',
              'title': 'Perm room',
              'status': archived ? 'archived' : 'active',
              'rev': 1,
              'msgSeq': 1,
            },
            'members': [
              {
                'id': 'mb_1',
                'name': 'Dev',
                'agent': 'claude',
                'owner': 'self',
              },
            ],
            'messages': [
              {
                'id': 'm1',
                'seq': 1,
                'kind': 'user',
                'authorName': 'Me',
                'body': 'Run tests',
                'createdAt': '2026-12-11T08:00:00Z',
              },
            ],
            'executions': [
              {
                'id': 'ex_1',
                'message': 'm1',
                'member': 'mb_1',
                'agent': 'claude',
                'state': 'waiting',
                'owner': 'self',
              },
            ],
            'permissions': [
              {
                'id': '',
                'execId': 'ex_1',
                'tool': 'EmptyIdTool',
                'summary': 'should be filtered out',
              },
              {
                'id': 'perm_1',
                'execId': 'ex_1',
                'tool': 'Bash',
                'summary': 'go test ./...',
                'workspace': '/repo/posse',
                'ruleLabel': 'Bash(go test)',
              },
            ],
            'more': false,
            'moreAfter': false,
          };
        }
        if (method == 'discussion.permission.decide') {
          await decideGate.future;
          return {};
        }
        return {};
      };

      final model = DiscModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await settle(t);

      // 空 id 的权限项被过滤，仅渲染有效 perm_1；allow_session 带本地化前缀且单行省略
      expect(find.textContaining('EmptyIdTool'), findsNothing);
      final allowSessionText = find.text('本会话允许：Bash(go test)');
      expect(allowSessionText, findsOneWidget);
      expect(find.text('Bash(go test)'), findsNothing);
      final labelWidget = t.widget<Text>(allowSessionText);
      expect(labelWidget.maxLines, 1);
      expect(labelWidget.overflow, TextOverflow.ellipsis);

      final allowBtn = find.widgetWithText(FilledButton, '允许');
      final sessionBtn = find.ancestor(
        of: allowSessionText,
        matching: find.byType(FilledButton),
      );
      final denyBtn = find.widgetWithText(OutlinedButton, '拒绝');
      expect(t.widget<FilledButton>(allowBtn).onPressed, isNotNull);
      expect(t.widget<FilledButton>(sessionBtn).onPressed, isNotNull);
      expect(t.widget<OutlinedButton>(denyBtn).onPressed, isNotNull);

      // 提交中禁用所有按钮，重复点击不会二次发 RPC
      await t.tap(sessionBtn);
      await t.pump();
      expect(t.widget<FilledButton>(allowBtn).onPressed, isNull);
      expect(t.widget<FilledButton>(sessionBtn).onPressed, isNull);
      expect(t.widget<OutlinedButton>(denyBtn).onPressed, isNull);
      await t.tap(sessionBtn, warnIfMissed: false);
      await t.pump();
      final decideCalls = rpc.calls
          .where((c) => c.method == 'discussion.permission.decide')
          .toList();
      expect(decideCalls, hasLength(1));
      expect(decideCalls.single.params['permId'], 'perm_1');
      expect(decideCalls.single.params['behavior'], 'allow_session');

      // 完成后解锁按钮
      decideGate.complete();
      await settle(t);
      expect(t.widget<FilledButton>(allowBtn).onPressed, isNotNull);

      await t.pumpWidget(const SizedBox());
      await settle(t);

      // writable == false（归档态）时禁用所有审批按钮
      archived = true;
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await settle(t);
      expect(t.widget<FilledButton>(allowBtn).onPressed, isNull);
      expect(t.widget<FilledButton>(sessionBtn).onPressed, isNull);
      expect(t.widget<OutlinedButton>(denyBtn).onPressed, isNull);

      await t.pumpWidget(const SizedBox());
      await settle(t);
      model.dispose();
    },
  );

  testWidgets(
    'externalCardView renders safe links, metadata, fallback, filters empty fields, and falls back to message body',
    (t) async {
      final rpc = DiscRpc();
      rpc.handler = (method, params) async {
        if (method == 'discussion.show') {
          return {
            'discussion': {
              'key': 'room',
              'title': 'Cards',
              'status': 'active',
              'rev': 4,
              'msgSeq': 4,
            },
            'members': <DiscJson>[],
            'messages': [
              {
                'id': 'm1',
                'seq': 1,
                'kind': 'chat',
                'authorName': 'OpsBot',
                'body': 'plain summary should stay hidden when card renders',
                'createdAt': '2026-12-11T08:00:00Z',
                'card': {
                  'fields': [
                    {'label': '', 'value': ''},
                    {'label': '   ', 'value': ''},
                    {'label': 'Status', 'value': 'Passing'},
                  ],
                  'links': [
                    {'label': 'Bad JS', 'url': 'javascript:alert(1)'},
                    {'label': 'No Host', 'url': 'https://'},
                    {'label': 'Build Log', 'url': 'https://ci.example.com/1'},
                  ],
                  'messageUrl': 'https://open.feishu.cn/msg/123',
                  'templateId': 'AAq_tpl_1',
                  'cardId': 'card_ent_9',
                  'degradeNote': 'Read-only preview',
                },
              },
              {
                'id': 'm2',
                'seq': 2,
                'kind': 'chat',
                'authorName': 'AlertBot',
                'body': 'unused body',
                'createdAt': '2026-12-11T08:01:00Z',
                'card': {
                  'source': 'AlertBot',
                  'fallback': 'Fallback plain card snapshot',
                  'messageUrl': 'file:///etc/passwd',
                },
              },
              {
                'id': 'm3',
                'seq': 3,
                'kind': 'chat',
                'authorName': 'EmptyCardBot',
                'body': 'Message body preserved when card has no content',
                'createdAt': '2026-12-11T08:02:00Z',
                'card': {
                  'platform': 'lark',
                  'readOnly': true,
                  'fields': [
                    {'label': '', 'value': ''},
                  ],
                  'links': [
                    {'label': 'Unsafe', 'url': 'javascript:void(0)'},
                  ],
                },
              },
            ],
            'executions': <DiscJson>[],
            'more': false,
            'moreAfter': false,
          };
        }
        return {};
      };

      final model = DiscModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await settle(t);

      // m1: 仅展示有效字段与安全 http/https 链接，过滤空字段与非法 scheme，并展示模板/实体元信息
      expect(find.text('Status: Passing'), findsOneWidget);
      expect(find.text('Build Log'), findsOneWidget);
      expect(find.text('查看原消息'), findsOneWidget);
      expect(find.text('Bad JS'), findsNothing);
      expect(find.text('No Host'), findsNothing);
      expect(find.text('模板：AAq_tpl_1'), findsOneWidget);
      expect(find.text('卡片实体：card_ent_9'), findsOneWidget);
      expect(find.text('Read-only preview'), findsOneWidget);
      expect(
        find.text('plain summary should stay hidden when card renders'),
        findsNothing,
      );

      // source 和 title 都为空时，卡片内 Column 首项不应有多余顶部 SizedBox
      final m1CardColumn = t.widget<Column>(
        find
            .ancestor(
              of: find.text('Build Log'),
              matching: find.byType(Column),
            )
            .first,
      );
      expect(m1CardColumn.children.first, isNot(isA<SizedBox>()));

      // m2: body 和 fields 为空时渲染 fallback；非法 messageUrl 不渲染链接按钮（仅 m1 有 1 个查看原消息）
      expect(find.text('Fallback plain card snapshot'), findsOneWidget);
      expect(find.text('查看原消息'), findsOneWidget);

      // m3: 卡片无可渲染内容时不吞掉消息正文
      expect(
        find.text('Message body preserved when card has no content'),
        findsOneWidget,
      );
      expect(find.text('Unsafe'), findsNothing);

      await t.pumpWidget(const SizedBox());
      await settle(t);
      model.dispose();
    },
  );

  testWidgets(
    'attach supports multi-select photos and files, enforces 10-attachment cap, and keeps earlier uploads on failure',
    (t) async {
      final savedPicker = ImagePickerPlatform.instance;
      final savedSelector = FileSelectorPlatform.instance;
      addTearDown(() {
        ImagePickerPlatform.instance = savedPicker;
        FileSelectorPlatform.instance = savedSelector;
      });

      final picker = _DiscImagePicker();
      final selector = _DiscFileSelector();
      ImagePickerPlatform.instance = picker;
      FileSelectorPlatform.instance = selector;

      var nextStaged = 0;
      var failCommitAt = 0;
      final stagedNames = <String, String>{};
      final rpc = DiscRpc();
      final base = DiscRpc();
      rpc.handler = (method, params) async {
        if (method == 'discussion.upload.begin') {
          nextStaged++;
          final id = 'st-$nextStaged';
          stagedNames[id] = params['name'] as String;
          return {'staged': id};
        }
        if (method == 'discussion.upload.chunk') return {};
        if (method == 'discussion.upload.commit') {
          final id = params['staged'] as String;
          final n = int.parse(id.substring(3));
          if (n == failCommitAt) {
            throw RpcException('internal_error', 'upload failed');
          }
          return {
            'staged': id,
            'name': stagedNames[id],
            'type': 'application/octet-stream',
            'size': 3,
          };
        }
        if (method == 'discussion.upload.abort') return {};
        return base.call(method, params);
      };

      final model = DiscModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await settle(t);

      // 1. 「添加图片」多选 7 张，确认传给相册的 limit=10 且在统一附件托盘中以缩略图卡片展示（不带 #编号）
      picker.files = [
        for (var i = 1; i <= 7; i++)
          XFile.fromData(Uint8List.fromList([i, i, i]), path: 'img$i.jpg'),
      ];
      await t.tap(find.byTooltip('添加文件'));
      await settle(t);
      await t.tap(find.text('添加图片'));
      await t.runAsync(() => Future<void>.delayed(Duration.zero));
      await settle(t);
      expect(picker.lastOptions?.allowMultiple, isTrue);
      expect(picker.lastOptions?.limit, 10);
      expect(find.byKey(const Key('composer-attachment-tray')), findsOneWidget);
      expect(
        find.descendant(
          of: find.byKey(const Key('composer-attachment-tray')),
          matching: find.text('#1'),
        ),
        findsNothing,
      );
      for (var i = 0; i < 7; i++) {
        expect(find.byKey(Key('composer-attachment-$i')), findsOneWidget);
      }

      // 2. 已有 7 个附件（剩余 3 个名额），从「文件」多选 4 个：仅上传前 3 个并提示上限
      selector.files = [
        for (var i = 1; i <= 4; i++)
          XFile.fromData(Uint8List.fromList([i, 0, 1]), path: 'doc$i.pdf'),
      ];
      await t.tap(find.byTooltip('添加文件'));
      await settle(t);
      await t.tap(find.text('添加文件'));
      await settle(t);
      await t.tap(find.byKey(const Key('file-ask-files')));
      await t.runAsync(() => Future<void>.delayed(Duration.zero));
      await settle(t);
      final trayList = find.descendant(
        of: find.byKey(const Key('composer-attachment-tray')),
        matching: find.byType(Scrollable),
      );
      await t.scrollUntilVisible(
        find.text('doc3.pdf'),
        120,
        scrollable: trayList,
      );
      await settle(t);
      expect(find.text('doc1.pdf'), findsOneWidget);
      expect(find.text('doc2.pdf'), findsOneWidget);
      expect(find.text('doc3.pdf'), findsOneWidget);
      expect(find.text('doc4.pdf'), findsNothing);
      expect(find.text('每条消息最多 10 个附件'), findsOneWidget);

      // 3. 移除 3 个后（剩余 3 个名额），再选 3 个且第 2 个失败：第 1 个已传附件保留
      for (var i = 0; i < 3; i++) {
        await t.tap(find.byKey(const Key('composer-attachment-remove-7')));
        await settle(t);
      }
      failCommitAt = nextStaged + 2;
      selector.files = [
        XFile.fromData(Uint8List.fromList([1, 2, 3]), path: 'ok1.txt'),
        XFile.fromData(Uint8List.fromList([4, 5, 6]), path: 'fail2.txt'),
        XFile.fromData(Uint8List.fromList([7, 8, 9]), path: 'skip3.txt'),
      ];
      await t.tap(find.byTooltip('添加文件'));
      await settle(t);
      await t.tap(find.text('添加文件'));
      await settle(t);
      await t.tap(find.byKey(const Key('file-ask-files')));
      await t.runAsync(() => Future<void>.delayed(Duration.zero));
      await settle(t);
      await t.scrollUntilVisible(
        find.text('ok1.txt'),
        120,
        scrollable: trayList,
      );
      await settle(t);
      expect(find.text('ok1.txt'), findsOneWidget);
      expect(find.text('fail2.txt'), findsNothing);
      expect(find.text('skip3.txt'), findsNothing);
      expect(find.textContaining('upload failed'), findsOneWidget);

      // 4. 随后重新上传合规文件成功：上一轮残留的错误横幅应自动清除
      failCommitAt = 0;
      selector.files = [
        XFile.fromData(Uint8List.fromList([1, 1, 1]), path: 'recover1.txt'),
        XFile.fromData(Uint8List.fromList([2, 2, 2]), path: 'recover2.txt'),
      ];
      await t.tap(find.byTooltip('添加文件'));
      await settle(t);
      await t.tap(find.text('添加文件'));
      await settle(t);
      await t.tap(find.byKey(const Key('file-ask-files')));
      await t.runAsync(() => Future<void>.delayed(Duration.zero));
      await settle(t);
      await t.scrollUntilVisible(
        find.text('recover2.txt'),
        120,
        scrollable: trayList,
      );
      await settle(t);
      expect(find.text('recover1.txt'), findsOneWidget);
      expect(find.text('recover2.txt'), findsOneWidget);
      expect(find.textContaining('upload failed'), findsNothing);
      expect(find.text('每条消息最多 10 个附件'), findsNothing);

      await t.pumpWidget(const SizedBox());
      await settle(t);
      model.dispose();
    },
  );

  testWidgets(
    'attach blocks re-entrant picker entry during selection and keeps UploadBar intact',
    (t) async {
      final savedPicker = ImagePickerPlatform.instance;
      addTearDown(() => ImagePickerPlatform.instance = savedPicker);

      final pickGate = Completer<List<XFile>>();
      final picker = _DiscImagePicker()..pendingPick = pickGate;
      ImagePickerPlatform.instance = picker;

      var nextStaged = 0;
      final commitGate = Completer<void>();
      final stagedNames = <String, String>{};
      final rpc = DiscRpc();
      final base = DiscRpc();
      rpc.handler = (method, params) async {
        if (method == 'discussion.upload.begin') {
          nextStaged++;
          final id = 'st-$nextStaged';
          stagedNames[id] = params['name'] as String;
          return {'staged': id};
        }
        if (method == 'discussion.upload.chunk') return {};
        if (method == 'discussion.upload.commit') {
          final id = params['staged'] as String;
          await commitGate.future;
          return {
            'staged': id,
            'name': stagedNames[id],
            'type': 'application/octet-stream',
            'size': 3,
          };
        }
        return base.call(method, params);
      };

      final model = DiscModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await settle(t);

      // 第一次进入相册选择并停在系统选择器等待期
      await t.tap(find.byTooltip('添加文件'));
      await settle(t);
      await t.tap(find.text('添加图片'));
      await settle(t);
      expect(picker.getMediaCalls, 1);

      // 选择器等待期输入栏「+」已禁用，重入调用 attach / pickAttachment 均被直接拦截
      await t.tap(find.byTooltip('添加文件'), warnIfMissed: false);
      await settle(t);
      expect(find.text('添加图片'), findsNothing);
      final dynamic roomState = t.state(find.byType(DiscussionRoom));
      final reentrant = roomState.attach(photo: true) as Future<void>;
      await reentrant;
      expect(picker.getMediaCalls, 1);

      // 第一次选完进入上传，进度条必须保持显示、不被之前的重入调用提前清掉
      pickGate.complete([
        XFile.fromData(Uint8List.fromList([1, 2, 3]), path: 'first.jpg'),
        XFile.fromData(Uint8List.fromList([4, 5, 6]), path: 'second.jpg'),
      ]);
      await t.runAsync(() => Future<void>.delayed(Duration.zero));
      await t.pump();
      expect(find.byType(UploadBar), findsOneWidget);

      commitGate.complete();
      await t.runAsync(() => Future<void>.delayed(Duration.zero));
      await settle(t);
      expect(find.byType(UploadBar), findsNothing);
      expect(find.byKey(const Key('composer-attachment-tray')), findsOneWidget);
      expect(find.byKey(const Key('composer-attachment-0')), findsOneWidget);
      expect(find.byKey(const Key('composer-attachment-1')), findsOneWidget);

      // 点击第一张图片缩略图弹出预览面板：展示原文件名且隐藏宿主机路径/插入引用，可从面板移出附件
      await t.tap(find.byKey(const Key('composer-attachment-0')));
      await settle(t);
      expect(find.text('first.jpg'), findsOneWidget);
      expect(find.byKey(const Key('attachment-sheet-insert-ref')), findsNothing);
      expect(find.byKey(const Key('attachment-sheet-insert-path')), findsNothing);
      expect(find.byKey(const Key('attachment-sheet-copy-path')), findsNothing);
      await t.tap(find.byKey(const Key('attachment-sheet-remove')));
      await settle(t);
      expect(find.byKey(const Key('composer-attachment-0')), findsOneWidget);
      expect(find.byKey(const Key('composer-attachment-1')), findsNothing);

      await t.pumpWidget(const SizedBox());
      await settle(t);
      model.dispose();
    },
  );

  testWidgets(
    'discussion details restarts session without archiving (idle direct + busy confirm)',
    (t) async {
      final rpc = DiscRpc();
      var busy = false;
      final restartCalls = <Map<String, dynamic>>[];
      rpc.handler = (method, params) async {
        if (method == 'discussion.show') {
          return {
            'discussion': {
              'key': 'self/d_lark_triage',
              'title': '报障排查',
              'status': 'active',
              'lark': true,
              'larkChatType': 'group',
              'projectName': 'Works',
              'workspaceId': 'w1',
              'rev': 5,
              'msgSeq': 2,
            },
            'members': [
              {
                'id': 'mb_mark',
                'name': '猎荒者 · 马克',
                'agent': 'antigravity',
                'botId': 'role_mark',
                'workspaceId': 'w1',
                'owner': 'self',
              },
            ],
            'messages': [
              {
                'id': 'm1',
                'seq': 1,
                'kind': 'chat',
                'authorName': '我',
                'body': '查一下',
                'createdAt': '2026-12-26T00:49:00Z',
              },
            ],
            'executions': [
              if (busy)
                {
                  'id': 'ex_busy',
                  'member': 'mb_mark',
                  'message': 'm1',
                  'state': 'running',
                },
            ],
          };
        }
        if (method == 'discussion.restart_session') {
          restartCalls.add(Map<String, dynamic>.from(params));
          return {
            'discussion': params['discussion'],
            'restarted': 1,
            'stopped': params['force'] == true ? 1 : 0,
          };
        }
        return {};
      };

      final model = DiscModel(rpc);
      addTearDown(model.dispose);
      await t.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          theme: posseTheme(Brightness.light),
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'self/d_lark_triage',
            self: 'self',
          ),
        ),
      );
      await settle(t);

      // 1. 空闲态点击重启会话：直接以 force=false 调用，不弹确认框
      await t.tap(find.byTooltip('会话详情'));
      await settle(t);
      final restartTile = find.byKey(
        const ValueKey('disc-details-restart-session'),
      );
      expect(restartTile, findsOneWidget);
      await t.tap(restartTile);
      await settle(t);
      expect(restartCalls.length, 1);
      expect(restartCalls.first['discussion'], 'self/d_lark_triage');
      expect(restartCalls.first['force'], false);

      // 2. 忙碌态点击重启会话：先弹二次确认框，确认后以 force=true 调用
      busy = true;
      await t.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          theme: posseTheme(Brightness.light),
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'self/d_lark_triage',
            self: 'self',
          ),
        ),
      );
      await settle(t);
      await t.tap(find.byTooltip('会话详情'));
      await settle(t);
      await t.tap(restartTile);
      await settle(t);
      expect(restartCalls.length, 1); // 未确认前不发 RPC
      expect(find.textContaining('不会归档当前记录'), findsOneWidget);
      await t.tap(find.widgetWithText(FilledButton, '重启会话'));
      await settle(t);
      expect(restartCalls.length, 2);
      expect(restartCalls.last['force'], true);

      await t.pumpWidget(const SizedBox());
      await settle(t);
    },
  );

  testWidgets(
    'bottom() uses projected feed tail index so multi-turn room with tall last reply reaches true bottom',
    (t) async {
      final messages = <Map<String, Object?>>[];
      final executions = <Map<String, Object?>>[];
      var seq = 1;
      for (var turn = 1; turn <= 12; turn++) {
        final reqId = 'm_req_$turn';
        final execId = 'x_$turn';
        messages.add({
          'id': reqId,
          'seq': seq++,
          'kind': 'user',
          'authorId': 'self',
          'authorName': 'Me',
          'body': '第 $turn 轮报障排查请求内容 ${List.filled(12, '细节').join(' ')}',
          'targets': [
            {'id': 'mb1', 'name': '猎荒者'},
          ],
          'createdAt': '2026-12-26T00:${turn.toString().padLeft(2, '0')}:00Z',
        });
        executions.add({
          'id': execId,
          'message': reqId,
          'member': 'mb1',
          'memberName': '猎荒者',
          'state': 'done',
          'createdAt': '2026-12-26T00:${turn.toString().padLeft(2, '0')}:01Z',
          'finishedAt': '2026-12-26T00:${turn.toString().padLeft(2, '0')}:30Z',
        });
        final isLast = turn == 12;
        final replyBody = isLast
            ? '${List.generate(35, (i) => '长报告第 ${i + 1} 段：定位说明与证据核查内容').join('\n\n')}\n\nFINAL_TAIL_MARKER'
            : '第 $turn 轮回复结论 ${List.filled(16, '说明').join(' ')}';
        messages.add({
          'id': 'm_rep_$turn',
          'seq': seq++,
          'kind': 'reply',
          'authorId': 'self',
          'authorMember': 'mb1',
          'authorName': '猎荒者',
          'authorAgent': 'claude',
          'execution': execId,
          'body': replyBody,
          'createdAt': '2026-12-26T00:${turn.toString().padLeft(2, '0')}:30Z',
        });
      }

      final rpc = DiscRpc();
      rpc.handler = (method, params) async {
        if (method == 'discussion.show') {
          return {
            'discussion': {
              'key': 'self/d_tall_tail',
              'title': '报障排查',
              'status': 'active',
              'rev': 1,
              'msgSeq': seq - 1,
            },
            'members': [
              {
                'id': 'mb1',
                'name': '猎荒者',
                'agent': 'claude',
                'status': 'active',
                'owner': 'self',
              },
            ],
            'messages': messages,
            'executions': executions,
            'live': const <String, Object?>{},
          };
        }
        return const {};
      };

      final model = DiscModel(rpc);
      addTearDown(model.dispose);

      await t.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          theme: posseTheme(Brightness.dark),
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'self/d_tall_tail',
            self: 'self',
          ),
        ),
      );
      for (var i = 0; i < 15; i++) {
        await t.pump(const Duration(milliseconds: 50));
      }

      // 首次进入多回合房间后，倒序列表首帧即定在超长尾条真实底部（offset == 0），无顶到底跳动且「跳到最新」不残留
      final dynamic roomState = t.state(find.byType(DiscussionRoom));
      final ctl = roomState.scroll as ScrollController;
      expect(find.textContaining('FINAL_TAIL_MARKER').hitTestable(), findsOneWidget);
      expect(ctl.offset, lessThan(1.0));
      expect(find.byTooltip('跳到最新'), findsNothing);

      // 停在距底部 20px 且无新消息时，空轮询 poll() 不应强制吸底
      const nearBottom = 20.0;
      ctl.jumpTo(nearBottom);
      await t.pump();
      await (roomState.poll() as Future<void>);
      await t.pump(const Duration(milliseconds: 50));
      expect(ctl.offset, closeTo(nearBottom, 1.0));

      // 手动上滑离开底部后出现「跳到最新」；切到空筛选再切回「全部」后倒序列表直接定底，再次上滑「跳到最新」仍正常恢复
      ctl.jumpTo(900.0.clamp(0.0, ctl.position.maxScrollExtent));
      await settle(t);
      expect(find.byTooltip('跳到最新'), findsOneWidget);

      roomState.setState(() => roomState.turnFilter = 'starred');
      await t.pump();
      expect(find.byTooltip('跳到最新'), findsNothing);

      roomState.setState(() => roomState.turnFilter = '');
      await t.pump();
      await t.pump();
      expect(ctl.offset, lessThan(1.0));
      expect(find.byTooltip('跳到最新'), findsNothing);

      ctl.jumpTo(900.0.clamp(0.0, ctl.position.maxScrollExtent));
      await settle(t);
      expect(find.byTooltip('跳到最新'), findsOneWidget);

      await t.tap(find.byTooltip('跳到最新'));
      for (var i = 0; i < 10; i++) {
        await t.pump(const Duration(milliseconds: 50));
      }
      expect(find.textContaining('FINAL_TAIL_MARKER').hitTestable(), findsOneWidget);
      expect(ctl.offset, lessThan(1.0));
      expect(find.byTooltip('跳到最新'), findsNothing);

      // 真实手势拖拽上滑后立即点击「跳到最新」也能一次回到底部（不被残留的 userScrollDirection 拦截）
      await t.drag(find.byType(ListView).first, const Offset(0, 600));
      await t.pump();
      await t.pump(const Duration(milliseconds: 50));
      expect(find.byTooltip('跳到最新'), findsOneWidget);

      await t.tap(find.byTooltip('跳到最新'));
      for (var i = 0; i < 10; i++) {
        await t.pump(const Duration(milliseconds: 50));
      }
      expect(find.textContaining('FINAL_TAIL_MARKER').hitTestable(), findsOneWidget);
      expect(ctl.offset, lessThan(1.0));
      expect(find.byTooltip('跳到最新'), findsNothing);

      await t.pumpWidget(const SizedBox());
      await settle(t);
    },
  );

  testWidgets(
    'resuming a paused discussion member calls discussion.member.restart instead of nonexistent member.resume',
    (t) async {
      final rpc = DiscRpc()
        ..handler = (method, params) async {
          if (method == 'discussion.show') {
            return {
              'discussion': {
                'key': 'room',
                'title': 'Audit room',
                'status': 'active',
                'rev': 1,
                'msgSeq': 0,
              },
              'members': [
                {
                  'id': 'mb_paused',
                  'name': 'PausedBot',
                  'agent': 'claude',
                  'owner': 'self',
                  'paused': 'daemon restarted',
                },
              ],
              'messages': <Object?>[],
              'executions': <Object?>[],
              'questions': <Object?>[],
            };
          }
          if (method == 'discussion.member.resume') {
            throw RpcException('method_not_found', 'Unknown method: $method');
          }
          return {};
        };
      final model = DiscModel(rpc);
      addTearDown(model.dispose);
      final api = DiscussionApi(model);

      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.light),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          locale: const Locale('zh'),
          home: DiscussionRoom(api: api, room: 'room', self: 'self'),
        ),
      );
      await t.pumpAndSettle();

      final l = lookupAppLocalizations(const Locale('zh'));
      await t.tap(find.byTooltip(l.discDetails));
      await t.pumpAndSettle();
      await t.tap(find.text('PausedBot'));
      await t.pumpAndSettle();
      await t.tap(find.text(l.discResume));
      await t.pumpAndSettle();

      expect(
        rpc.calls.where((c) => c.method == 'discussion.member.resume'),
        isEmpty,
      );
      expect(
        rpc.calls.where(
          (c) =>
              c.method == 'discussion.member.restart' &&
              c.params['member'] == 'mb_paused',
        ),
        isNotEmpty,
      );
      await t.pumpWidget(const SizedBox());
      await settle(t);
    },
  );

  testWidgets(
    '打开 worker 终端可反查成员标题并订阅未列入 model.tabs 的后台 worker 终端',
    (t) async {
      final rpc = _WorkerDiscRpc()
        ..handler = (method, params) async {
          if (method == 'discussion.show') {
            return {
              'discussion': {
                'key': 'self/d_lark',
                'title': '报障排查',
                'status': 'active',
                'rev': 1,
                'msgSeq': 1,
                'workspaceId': 'p1::w1',
              },
              'members': [
                {
                  'id': 'm_mark',
                  'name': '猎荒者·马克',
                  'agent': 'antigravity',
                  'owner': 'self',
                  'workspaceId': 'p1::w1',
                  'worker': 't_mark',
                },
              ],
              'messages': [
                {
                  'id': 'msg_1',
                  'seq': 1,
                  'kind': 'request',
                  'author': 'self',
                  'authorName': '邓博',
                  'body': '确认回填',
                  'createdAt': '2026-12-27T02:09:00Z',
                },
              ],
              'executions': [
                {
                  'id': 'x_1',
                  'message': 'msg_1',
                  'member': 'm_mark',
                  'agent': 'antigravity',
                  'owner': 'self',
                  'workspaceId': 'p1::w1',
                  'worker': 't_mark',
                  'state': 'running',
                  'terminal': true,
                  'startedAt': '2026-12-27T02:09:00Z',
                },
              ],
              'live': {'t_mark': 'working'},
            };
          }
          return {};
        };
      final model = DiscModel(rpc)
        ..worktrees = const [
          WorktreeRow(
            id: 'p1::w1',
            repo: 'posse',
            name: 'posse',
            path: '/posse',
            branch: 'main',
            live: 0,
            isMain: true,
          ),
        ];
      addTearDown(model.dispose);
      addTearDown(rpc.dispose);

      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          locale: const Locale('zh'),
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'self/d_lark',
            self: 'self',
          ),
        ),
      );
      await settle(t);

      final l = lookupAppLocalizations(const Locale('zh'));
      await t.tap(find.text(l.discOpenWorker));
      await t.pump();
      await t.pump(const Duration(milliseconds: 200));

      expect(
        find.descendant(
          of: find.byType(SessionTitle),
          matching: find.text('猎荒者·马克'),
        ),
        findsOneWidget,
      );
      expect(find.text(l.chatStateEnded), findsNothing);
      expect(find.byType(PosseLoader), findsNothing);
      expect(
        rpc.terminalSubscriptions.any((p) => p['terminal'] == 't_mark'),
        isTrue,
      );

      await t.pumpWidget(const SizedBox());
      await settle(t);
    },
  );

  testWidgets(
    'execLiveWaitingCard renders waiting feedback and terminal action when worker waits without perm',
    (t) async {
      final rpc = _WorkerDiscRpc()
        ..handler = (method, params) async {
          if (method == 'discussion.show') {
            return {
              'discussion': {
                'key': 'self/d_grok',
                'title': 'Grok 助手',
                'status': 'active',
                'botId': 'bot_grok',
                'rev': 1,
                'msgSeq': 1,
                'workspaceId': 'p1::w1',
                'liveWaiting': 1,
              },
              'members': [
                {
                  'id': 'm_grok',
                  'name': 'Grok 助手',
                  'agent': 'grok',
                  'owner': 'self',
                  'workspaceId': 'p1::w1',
                  'worker': 't_grok',
                },
              ],
              'messages': [
                {
                  'id': 'msg_1',
                  'seq': 1,
                  'kind': 'user',
                  'authorName': 'Me',
                  'target': 'm_grok',
                  'execution': 'x_grok',
                  'body': '帮我核查一下发布配置',
                  'createdAt': '2026-12-30T12:00:00Z',
                },
              ],
              'executions': [
                {
                  'id': 'x_grok',
                  'message': 'msg_1',
                  'member': 'm_grok',
                  'agent': 'grok',
                  'owner': 'self',
                  'workspaceId': 'p1::w1',
                  'worker': 't_grok',
                  'state': 'running',
                  'terminal': true,
                },
              ],
              'live': {'t_grok': 'waiting'},
              'progress': {
                'x_grok': {
                  'waiting': true,
                  'waitingMessage': '请确认是否应用该配置？',
                },
              },
              'more': false,
              'moreAfter': false,
            };
          }
          return {};
        };

      final model = DiscModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          locale: const Locale('zh'),
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'self/d_grok',
            self: 'self',
          ),
        ),
      );
      await settle(t);

      final l = lookupAppLocalizations(const Locale('zh'));
      expect(find.text('请确认是否应用该配置？'), findsOneWidget);
      expect(find.text(l.sessionStateWaiting), findsWidgets);
      expect(find.text(l.discOpenWorker), findsOneWidget);

      await t.pumpWidget(const SizedBox());
      await settle(t);
    },
  );

  testWidgets(
    'scrolling up and down in DiscussionRoom auto-preloads earlier and newer pages',
    (t) async {
      t.view.physicalSize = const Size(390, 844);
      t.view.devicePixelRatio = 1;
      addTearDown(t.view.reset);

      final rpc = DiscRpc();
      final befores = <Object?>[];
      final afters = <Object?>[];
      rpc.handler = (method, params) async {
        if (method != 'discussion.show') return {};
        if (params['before'] != null) {
          befores.add(params['before']);
          return {
            'discussion': {
              'key': 'room',
              'title': 'AutoPage',
              'rev': 1,
              'msgSeq': 140,
            },
            'messages': [
              for (var i = 81; i <= 100; i++)
                {
                  'id': 'm$i',
                  'seq': i,
                  'authorName': 'Reviewer',
                  'body': 'Earlier page message $i\n\nline 2 for height.',
                },
            ],
            'more': false,
            'moreAfter': true,
          };
        }
        if (params['after'] != null) {
          afters.add(params['after']);
          return {
            'discussion': {
              'key': 'room',
              'title': 'AutoPage',
              'rev': 1,
              'msgSeq': 140,
            },
            'messages': [
              for (var i = 121; i <= 140; i++)
                {
                  'id': 'm$i',
                  'seq': i,
                  'authorName': 'Reviewer',
                  'body': 'Newer page message $i\n\nline 2 for height.',
                },
            ],
            'more': false,
            'moreAfter': false,
          };
        }
        return {
          'discussion': {
            'key': 'room',
            'title': 'AutoPage',
            'rev': 1,
            'msgSeq': 140,
          },
          'messages': [
            for (var i = 101; i <= 120; i++)
              {
                'id': 'm$i',
                'seq': i,
                'authorName': 'Reviewer',
                'body': 'Middle page message $i\n\nline 2 for height.',
              },
          ],
          'more': true,
          'moreAfter': true,
        };
      };

      final model = DiscModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          locale: const Locale('zh'),
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await settle(t);

      // 1. 向上拖动逼近顶部自动加载更早页（无需点击按钮）
      for (var i = 0; i < 12 && befores.isEmpty; i++) {
        await t.fling(find.byType(ListView), const Offset(0, 800), 2500);
        await t.pumpAndSettle();
      }
      expect(befores, [101]);

      // 2. 向下拖动逼近窗口底部自动加载更新页
      for (var i = 0; i < 16 && afters.isEmpty; i++) {
        await t.fling(find.byType(ListView), const Offset(0, -800), 2500);
        await t.pumpAndSettle();
      }
      expect(afters, [120]);

      await t.pumpWidget(const SizedBox());
      await settle(t);
      model.dispose();
    },
  );

  testWidgets(
    'short first screen in DiscussionRoom auto-backfills earlier pages up to cap without manual tap',
    (t) async {
      t.view.physicalSize = const Size(390, 844);
      t.view.devicePixelRatio = 1;
      addTearDown(t.view.reset);

      final rpc = DiscRpc();
      final befores = <Object?>[];
      rpc.handler = (method, params) async {
        if (method != 'discussion.show') return {};
        final before = params['before'] as int?;
        if (before == null) {
          // 首屏仅 1 条短消息，maxScrollExtent == 0，无法滚动
          return {
            'discussion': {
              'key': 'room',
              'title': 'ShortBot',
              'rev': 1,
              'msgSeq': 100,
            },
            'messages': [
              {
                'id': 'm100',
                'seq': 100,
                'authorName': 'Bot',
                'body': '最新一条短消息',
              },
            ],
            'more': true,
            'moreAfter': false,
          };
        }
        befores.add(before);
        // 每次只补 1 条短消息，持续未撑满视口，验证封顶 2 页停止自动连补
        final nextSeq = before - 1;
        return {
          'discussion': {
            'key': 'room',
            'title': 'ShortBot',
            'rev': 1,
            'msgSeq': 100,
          },
          'messages': [
            {
              'id': 'm$nextSeq',
              'seq': nextSeq,
              'authorName': 'Bot',
              'body': '更早短消息 $nextSeq',
            },
          ],
          'more': nextSeq > 1,
          'moreAfter': false,
        };
      };

      final model = DiscModel(rpc);
      await t.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          locale: const Locale('zh'),
          home: DiscussionRoom(
            api: DiscussionApi(model),
            room: 'room',
            self: 'self',
          ),
        ),
      );
      await settle(t);

      // 首屏未撑满视口自动补拉 2 页并触发封顶停止，无需手动点按钮
      expect(befores, [100, 99]);
      expect(find.text('最新一条短消息'), findsOneWidget);
      expect(find.text('更早短消息 99'), findsOneWidget);
      expect(find.text('更早短消息 98'), findsOneWidget);

      await t.pumpWidget(const SizedBox());
      await settle(t);
      model.dispose();
    },
  );
}

class _WorkerDiscRpc extends DiscRpc {
  final binaryCtl = StreamController<Uint8List>.broadcast();
  final terminalSubscriptions = <Map<String, Object?>>[];
  final _streams = <StreamController<Map<String, Object?>>>[];

  @override
  Stream<Uint8List> get binary => binaryCtl.stream;

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async {
    if (method == 'terminal.subscribe') {
      terminalSubscriptions.add(Map<String, Object?>.from(params));
    }
    late final StreamController<Map<String, Object?>> ctl;
    final sid = _streams.length + 1;
    ctl = StreamController<Map<String, Object?>>.broadcast(
      onListen: () {
        scheduleMicrotask(() {
          if (!ctl.isClosed) {
            ctl.add({'type': 'subscribed', 'streamId': sid});
            _pushSnapshot(sid);
          }
        });
      },
    );
    _streams.add(ctl);
    return RpcStream('sub-$sid', ctl.stream, () async {
      if (!ctl.isClosed) await ctl.close();
    });
  }

  void _pushSnapshot(int sid) {
    if (binaryCtl.isClosed) return;
    Uint8List frame(int op, List<int> payload) {
      final out = Uint8List(16 + payload.length);
      out[0] = termFrameMagic;
      out[1] = termFrameVersion;
      out[2] = op;
      ByteData.sublistView(out).setUint32(4, sid, Endian.little);
      out.setRange(16, out.length, payload);
      return out;
    }

    binaryCtl.add(
      frame(
        termOpSnapshotStart,
        utf8.encode(jsonEncode({'cols': 45, 'rows': 30})),
      ),
    );
    binaryCtl.add(frame(termOpSnapshotChunk, utf8.encode('worker live')));
    binaryCtl.add(frame(termOpSnapshotEnd, const []));
  }

  void dispose() {
    for (final s in _streams) {
      unawaited(s.close());
    }
    unawaited(binaryCtl.close());
  }
}

class _DiscImagePicker extends ImagePickerPlatform
    with MockPlatformInterfaceMixin {
  List<XFile> files = const [];
  Completer<List<XFile>>? pendingPick;
  MediaOptions? lastOptions;
  var getMediaCalls = 0;

  @override
  Future<List<XFile>> getMedia({required MediaOptions options}) async {
    getMediaCalls++;
    lastOptions = options;
    if (pendingPick != null) return pendingPick!.future;
    return files;
  }
}

class _DiscFileSelector extends FileSelectorPlatform
    with MockPlatformInterfaceMixin {
  List<XFile> files = const [];

  @override
  Future<List<XFile>> openFiles({
    List<XTypeGroup>? acceptedTypeGroups,
    String? initialDirectory,
    String? confirmButtonText,
  }) async => files;
}
