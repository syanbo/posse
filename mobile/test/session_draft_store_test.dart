import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/chat.dart';
import 'package:posse_mobile/chat/composer_attachments.dart';
import 'package:posse_mobile/l10n/app_localizations.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/terminal/terminal_draft_store.dart';
import 'package:posse_mobile/workspace/models.dart';

class _FakeRpc implements PhoneRpc {
  _FakeRpc({this.acceptSend = true});

  bool acceptSend;
  Completer<void>? sendGate;
  final sentTexts = <String>[];

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async => RpcStream(method, const Stream.empty(), () async {});

  @override
  Future<T> upload<T>(Future<T> Function() body) => body();

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    if (method == 'terminal.send') {
      if (sendGate != null) await sendGate!.future;
      sentTexts.add((params['text'] as String?) ?? '');
      return {
        'send': {
          'accepted': acceptSend,
          'writeSettlement': {'outcome': acceptSend ? 'accepted' : 'failed'},
        },
      };
    }
    return const {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _TestModel extends PosseAppModel {
  _TestModel(this.fake)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  final _FakeRpc fake;

  @override
  PhoneRpc? get rpc => fake;
}

Widget _wrapApp(Widget child) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  locale: const Locale('zh'),
  home: child,
);

void main() {
  group('SessionDraftStore', () {
    test('isolates drafts by host and terminalId and persists across cold start', () async {
      final backing = MemoryDraftPersistence();
      var now = 1000;
      final store = SessionDraftStore(
        persistence: backing,
        debounce: const Duration(milliseconds: 10),
        nowMs: () => now += 10,
      );

      final imgBytes = Uint8List.fromList([1, 2, 3, 4]);
      store.save(
        hostKey: 'host-a',
        terminalId: 'term-1',
        text: 'git status',
        attachments: [
          ComposerAttachment(
            name: 'shot.png',
            bytes: imgBytes,
            remotePath: '/tmp/shot.png',
            sizeBytes: 4,
            isImage: true,
            refNumber: 2,
          ),
          ComposerAttachment(
            name: 'pending.jpg',
            bytes: Uint8List.fromList([9, 8]),
            sizeBytes: 2,
            isImage: true,
            refNumber: 3,
          ),
        ],
        attachmentSeq: 3,
      );
      store.save(
        hostKey: 'host-b',
        terminalId: 'term-1',
        text: 'other host',
      );
      await store.flush();

      // 内存中两台主机互不串台，且对话页未上传图片保留在内存里。
      final inMemA = store.read('host-a', 'term-1')!;
      expect(inMemA.text, 'git status');
      expect(inMemA.attachments.length, 2);
      expect(inMemA.uploadedAttachments.length, 1);
      expect(inMemA.pendingUploadAttachments.length, 1);
      expect(store.read('host-b', 'term-1')?.text, 'other host');

      // 持久化数据不含原始图片字节，且不写入未上传图片。
      expect(backing.value, isNotNull);
      final rawJson = jsonDecode(backing.value!) as Map<String, Object?>;
      expect(rawJson.toString(), isNot(contains('pending.jpg')));
      expect(rawJson.toString(), isNot(contains('bytes')));

      // 模拟杀进程冷启动：新实例加载持久化恢复正文和已上传附件元数据。
      final cold = SessionDraftStore(persistence: backing);
      await cold.load();
      final restored = cold.read('host-a', 'term-1')!;
      expect(restored.text, 'git status');
      expect(restored.attachmentSeq, 3);
      expect(restored.attachments.length, 1);
      expect(restored.attachments.first.name, 'shot.png');
      expect(restored.attachments.first.remotePath, '/tmp/shot.png');
      expect(restored.attachments.first.bytes, isNull);
      expect(restored.attachments.first.isImage, isTrue);
      expect(restored.attachments.first.refNumber, 2);
      expect(cold.read('host-b', 'term-1')?.text, 'other host');

      store.dispose();
      cold.dispose();
    });

    test('preservePendingUploads keeps chat pending images when terminal updates draft', () {
      final backing = MemoryDraftPersistence();
      final store = SessionDraftStore(persistence: backing);
      final pending = ComposerAttachment(
        name: 'local.jpg',
        bytes: Uint8List.fromList([7, 7, 7]),
        sizeBytes: 3,
        isImage: true,
        refNumber: 1,
      );
      final uploaded = ComposerAttachment(
        name: 'log.txt',
        remotePath: '/tmp/log.txt',
        sizeBytes: 120,
        refNumber: 2,
      );

      // 对话页保存了正文 + 待传图 + 已传文件。
      store.save(
        hostKey: 'h1',
        terminalId: 't1',
        text: 'hello',
        attachments: [pending, uploaded],
        attachmentSeq: 2,
      );

      // 终端页只看到已上传附件，修改文字后写回：不丢失对话页待传图。
      store.save(
        hostKey: 'h1',
        terminalId: 't1',
        text: 'hello terminal',
        attachments: [uploaded],
        attachmentSeq: 2,
        preservePendingUploads: true,
      );

      final afterEdit = store.read('h1', 't1')!;
      expect(afterEdit.text, 'hello terminal');
      expect(afterEdit.uploadedAttachments.map((a) => a.remotePath), [
        '/tmp/log.txt',
      ]);
      expect(afterEdit.pendingUploadAttachments.length, 1);
      expect(afterEdit.pendingUploadAttachments.first.name, 'local.jpg');

      // 终端页清空正文和已上传附件后，不误删对话页未上传图，但终端页可见内容为空。
      store.save(
        hostKey: 'h1',
        terminalId: 't1',
        text: '',
        attachments: const [],
        preservePendingUploads: true,
      );
      final afterTermClear = store.read('h1', 't1')!;
      expect(afterTermClear.hasTerminalContent, isFalse);
      expect(afterTermClear.pendingUploadAttachments.length, 1);

      store.dispose();
    });

    test('enforces preview byte budget, memory pressure eviction, LRU, and clearHost', () async {
      final backing = MemoryDraftPersistence();
      var now = 100;
      final store = SessionDraftStore(
        persistence: backing,
        maxEntries: 3,
        maxTotalPreviewBytes: 10,
        nowMs: () => now += 10,
      );

      // 两条各占 6 字节的已上传图，超出 10 字节预算时应剥离最旧会话的缩略图字节。
      store.save(
        hostKey: 'h1',
        terminalId: 't1',
        text: 'first',
        attachments: [
          ComposerAttachment(
            name: 'a.png',
            bytes: Uint8List(6),
            remotePath: '/tmp/a.png',
            isImage: true,
          ),
        ],
      );
      store.save(
        hostKey: 'h1',
        terminalId: 't2',
        text: 'second',
        attachments: [
          ComposerAttachment(
            name: 'b.png',
            bytes: Uint8List(6),
            remotePath: '/tmp/b.png',
            isImage: true,
          ),
        ],
      );

      expect(store.read('h1', 't1')!.attachments.first.bytes, isNull);
      expect(store.read('h1', 't1')!.attachments.first.remotePath, '/tmp/a.png');
      expect(store.read('h1', 't2')!.attachments.first.bytes, isNotNull);

      // 内存告警：剥离所有已上传附件 bytes，但保留对话页未上传图 bytes。
      store.save(
        hostKey: 'h2',
        terminalId: 't3',
        text: 'pending only',
        attachments: [
          ComposerAttachment(
            name: 'c.png',
            bytes: Uint8List(5),
            isImage: true,
          ),
        ],
      );
      store.evictPreviewBytes();
      expect(store.read('h1', 't2')!.attachments.first.bytes, isNull);
      expect(store.read('h2', 't3')!.attachments.first.bytes, isNotNull);

      // 超过 maxEntries=3 时按 LRU 淘汰最旧的 h1/t1。
      store.save(hostKey: 'h1', terminalId: 't4', text: 'fourth');
      expect(store.read('h1', 't1'), isNull);
      expect(store.read('h1', 't2')?.text, 'second');
      expect(store.read('h2', 't3')?.text, 'pending only');
      expect(store.read('h1', 't4')?.text, 'fourth');

      // 清理主机 h1，不影响 h2，且落盘同步移除。
      await store.clearHost('h1');
      expect(store.read('h1', 't2'), isNull);
      expect(store.read('h1', 't4'), isNull);
      expect(store.read('h2', 't3')?.text, 'pending only');

      store.dispose();
    });

    test('load does not overwrite newer in-memory writes or removals', () async {
      final backing = MemoryDraftPersistence();
      final seed = SessionDraftStore(persistence: backing, nowMs: () => 5000);
      seed.save(hostKey: 'h1', terminalId: 't1', text: 'from disk');
      seed.save(hostKey: 'h1', terminalId: 't2', text: 'deleted locally');
      await seed.flush();
      seed.dispose();

      final fresh = SessionDraftStore(persistence: backing, nowMs: () => 100);
      fresh.save(hostKey: 'h1', terminalId: 't1', text: 'newer local');
      fresh.remove('h1', 't2');
      await fresh.load();

      expect(fresh.read('h1', 't1')?.text, 'newer local');
      expect(fresh.read('h1', 't2'), isNull);
      fresh.dispose();
    });
  });

  group('PosseAppModel and ChatScreen draft persistence', () {
    test('PosseAppModel restores drafts on startup and clears host drafts on removeComputer', () async {
      final draftBacking = MemoryDraftPersistence();
      final pre = SessionDraftStore(persistence: draftBacking);
      pre.save(hostKey: 'comp-1', terminalId: 't1', text: 'saved draft');
      pre.save(hostKey: 'comp-2', terminalId: 't2', text: 'keep me');
      await pre.flush();
      pre.dispose();

      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
        sessionDrafts: SessionDraftStore(persistence: draftBacking),
      );
      addTearDown(model.dispose);

      await model.restore();
      expect(model.sessionDrafts.read('comp-1', 't1')?.text, 'saved draft');
      expect(model.sessionDrafts.read('comp-2', 't2')?.text, 'keep me');

      await model.removeComputer('comp-1');
      expect(model.sessionDrafts.read('comp-1', 't1'), isNull);
      expect(model.sessionDrafts.read('comp-2', 't2')?.text, 'keep me');
    });

    testWidgets(
      'ChatScreen keeps unsent draft across pop/reopen, shares with terminal store, and clears on send',
      (tester) async {
        final rpc = _FakeRpc();
        final model = _TestModel(rpc);
        addTearDown(model.dispose);

        const tab = SessionTab(
          worktreeId: 'wt-1',
          title: 'Demo',
          terminalId: 'term-shared',
          agent: 'claude',
          sessionId: 'sess-1',
        );

        Future<void> openChat() async {
          final navKey = GlobalKey<NavigatorState>();
          await tester.pumpWidget(
            MaterialApp(
              navigatorKey: navKey,
              localizationsDelegates: AppLocalizations.localizationsDelegates,
              supportedLocales: AppLocalizations.supportedLocales,
              locale: const Locale('zh'),
              home: const Scaffold(body: Text('HOME')),
            ),
          );
          unawaited(
            navKey.currentState!.push(
              MaterialPageRoute<void>(
                builder: (_) => ChatScreen(model: model, tab: tab),
              ),
            ),
          );
          await tester.pumpAndSettle();
        }

        // 1. 打开对话页输入草稿，返回首页后再进同一会话，未发送内容仍在。
        await openChat();
        await tester.enterText(find.byType(TextField), '未发送的草稿内容');
        await tester.pump();
        Navigator.of(tester.element(find.byType(ChatScreen))).pop();
        await tester.pumpAndSettle();

        expect(
          model.sessionDrafts.read(model.draftHostKey, 'term-shared')?.text,
          '未发送的草稿内容',
        );

        await openChat();
        expect(
          tester.widget<TextField>(find.byType(TextField)).controller?.text,
          '未发送的草稿内容',
        );

        // 2. 发送成功后，草稿被清空，返回首页再进来不再残留。
        await tester.showKeyboard(find.byType(TextField));
        await tester.testTextInput.receiveAction(TextInputAction.send);
        await tester.pumpAndSettle();
        expect(rpc.sentTexts, ['未发送的草稿内容']);
        expect(
          model.sessionDrafts.read(model.draftHostKey, 'term-shared'),
          isNull,
        );

        Navigator.of(tester.element(find.byType(ChatScreen))).pop();
        await tester.pumpAndSettle();
        await openChat();
        expect(
          tester.widget<TextField>(find.byType(TextField)).controller?.text,
          '',
        );

        // 3. 模拟终端底部草稿栏写入同一 terminalId 的草稿，重开对话页可直接接续编辑。
        Navigator.of(tester.element(find.byType(ChatScreen))).pop();
        await tester.pumpAndSettle();
        model.sessionDrafts.save(
          hostKey: model.draftHostKey,
          terminalId: 'term-shared',
          text: '来自终端草稿栏',
          attachments: [
            ComposerAttachment(
              name: 'spec.md',
              remotePath: '/tmp/spec.md',
              sizeBytes: 512,
              refNumber: 1,
            ),
          ],
          attachmentSeq: 1,
          preservePendingUploads: true,
        );
        await openChat();
        expect(
          tester.widget<TextField>(find.byType(TextField)).controller?.text,
          '来自终端草稿栏',
        );
        expect(find.text('spec.md'), findsOneWidget);
      },
    );

    testWidgets(
      'ChatScreen restores failed submission to sessionDrafts even after leaving page',
      (tester) async {
        final gate = Completer<void>();
        final rpc = _FakeRpc(acceptSend: false)..sendGate = gate;
        final model = _TestModel(rpc);
        addTearDown(model.dispose);

        const tab = SessionTab(
          worktreeId: 'wt-1',
          title: 'Demo',
          terminalId: 'term-fail',
          agent: 'claude',
          sessionId: 'sess-fail',
        );

        await tester.pumpWidget(
          _wrapApp(ChatScreen(model: model, tab: tab)),
        );
        await tester.pumpAndSettle();

        await tester.enterText(find.byType(TextField), '断网时发不出去的话');
        await tester.pump();
        await tester.testTextInput.receiveAction(TextInputAction.send);
        await tester.pump();

        // 发送尚未回执就退回首页（卸载 ChatScreen）。
        await tester.pumpWidget(_wrapApp(const Scaffold(body: Text('HOME'))));
        await tester.pumpAndSettle();

        // 随后发送失败：应自动把原正文写回共享草稿。
        gate.complete();
        await tester.pumpAndSettle();
        expect(
          model.sessionDrafts.read(model.draftHostKey, 'term-fail')?.text,
          '断网时发不出去的话',
        );

        // 重新进入对话页，未发出去的话自动回到输入框。
        await tester.pumpWidget(
          _wrapApp(ChatScreen(model: model, tab: tab)),
        );
        await tester.pumpAndSettle();
        expect(
          tester.widget<TextField>(find.byType(TextField)).controller?.text,
          '断网时发不出去的话',
        );
      },
    );
  });
}
