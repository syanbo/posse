import 'dart:async';
import 'dart:io';
import 'dart:typed_data';

import 'package:crypto/crypto.dart';
import 'package:file_selector_platform_interface/file_selector_platform_interface.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:plugin_platform_interface/plugin_platform_interface.dart';
import 'package:shared_preferences/shared_preferences.dart';

import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/discussions/api.dart';
import 'package:posse_mobile/discussions/models.dart';
import 'package:posse_mobile/discussions/room.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';

class _StageEntry {
  _StageEntry(this.name, this.size);
  final String name;
  final int size;
  final bytes = <int>[];
  bool ready = false;
}

/// 模拟服务端磁盘暂存与讨论发帖幂等行为，用于端到端验证断点续传与重放。
class _FakeUploadRpc implements PhoneRpc {
  final calls = <({String method, DiscJson params})>[];
  final stages = <String, _StageEntry>{};
  int _nextId = 0;

  Future<DiscJson> Function(String method, DiscJson params)? intercept;

  @override
  Future<DiscJson> call(
    String method,
    DiscJson params, {
    Duration? timeout,
  }) async {
    calls.add((method: method, params: Map.of(params)));
    if (intercept != null) {
      return intercept!(method, params);
    }
    return defaultHandle(method, params);
  }

  Future<DiscJson> defaultHandle(String method, DiscJson params) async {
    switch (method) {
      case 'discussion.upload.begin':
        _nextId++;
        final id = 'u_${_nextId.toString().padLeft(32, '0')}';
        stages[id] = _StageEntry(
          discText(params, 'name'),
          discInt(params, 'size'),
        );
        return {'staged': id};
      case 'discussion.upload.status':
        final id = discText(params, 'staged');
        final st = stages[id];
        if (st == null) throw RpcException('upload_expired', 'expired');
        return {
          'staged': id,
          'name': st.name,
          'size': st.size,
          'offset': st.bytes.length,
          'ready': st.ready,
        };
      case 'discussion.upload.chunk':
        final id = discText(params, 'staged');
        final st = stages[id];
        if (st == null) throw RpcException('upload_expired', 'expired');
        final offset = discInt(params, 'offset');
        final data = rpcBytes(params['content']);
        if (offset + data.length <= st.bytes.length) {
          return {'received': offset + data.length};
        }
        if (offset != st.bytes.length) {
          throw RpcException('conflict', 'offset mismatch');
        }
        st.bytes.addAll(data);
        return {'received': st.bytes.length};
      case 'discussion.upload.commit':
        final id = discText(params, 'staged');
        final st = stages[id];
        if (st == null) throw RpcException('upload_expired', 'expired');
        if (st.bytes.length != st.size) {
          throw RpcException('bad_request', 'incomplete');
        }
        st.ready = true;
        return {'staged': id, 'name': st.name, 'size': st.size};
      case 'discussion.upload.abort':
        stages.remove(discText(params, 'staged'));
        return {'aborted': true};
      default:
        return {};
    }
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _FakeModel extends PosseAppModel {
  _FakeModel(this._rpc)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  PhoneRpc? _rpc;

  @override
  PhoneRpc? get rpc => _rpc;

  set rpc(PhoneRpc? value) => _rpc = value;

  @override
  String? get activeId => 'comp-1';
}

class _SingleFileSelector extends FileSelectorPlatform
    with MockPlatformInterfaceMixin {
  List<XFile> files = const [];

  @override
  Future<List<XFile>> openFiles({
    List<XTypeGroup>? acceptedTypeGroups,
    String? initialDirectory,
    String? confirmButtonText,
  }) async => files;
}

void main() {
  setUp(() => SharedPreferences.setMockInitialValues({}));

  test(
    'disconnect/timeout keeps server stage without abort and resumes from server offset with matching SHA-256',
    () async {
      final dir = await Directory.systemTemp.createTemp('disc-resume-');
      addTearDown(() => dir.delete(recursive: true));
      final raw = Uint8List.fromList(
        List<int>.generate(600 * 1024, (i) => (i * 31 + 7) & 0xff),
      );
      final wantSha = sha256.convert(raw).toString();
      final file = File('${dir.path}/archive.bin');
      await file.writeAsBytes(raw);

      final rpc = _FakeUploadRpc();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      final api = DiscussionApi(model);

      // 第 1 片写盘成功，第 2 片模拟连接断开
      var chunkCount = 0;
      rpc.intercept = (method, params) async {
        if (method == 'discussion.upload.chunk') {
          chunkCount++;
          if (chunkCount == 2) {
            throw RpcException('closed', 'connection closed');
          }
        }
        return rpc.defaultHandle(method, params);
      };

      await expectLater(
        api.upload(XFile(file.path), (_) {}),
        throwsA(
          isA<RpcException>().having((e) => e.code, 'code', 'closed'),
        ),
      );

      // 断连后绝不调用 upload.abort，服务端暂存保持在第 1 片落盘位置
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.abort'),
        isEmpty,
      );
      expect(rpc.stages.length, 1);
      final stagedId = rpc.stages.keys.single;
      final savedOffset = rpc.stages[stagedId]!.bytes.length;
      expect(savedOffset, greaterThan(0));
      expect(savedOffset, lessThan(raw.length));

      // 恢复网络后重试上传同一文件：不重新 begin，先查 status 再从断点续发
      rpc.calls.clear();
      rpc.intercept = null;
      final progressValues = <double>[];
      final res = await api.upload(XFile(file.path), progressValues.add);

      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.begin'),
        isEmpty,
      );
      final statusCall = rpc.calls.singleWhere(
        (c) => c.method == 'discussion.upload.status',
      );
      expect(statusCall.params['staged'], stagedId);
      final resumedChunks = rpc.calls
          .where((c) => c.method == 'discussion.upload.chunk')
          .toList();
      expect(resumedChunks, isNotEmpty);
      expect(resumedChunks.first.params['offset'], savedOffset);

      expect(res['staged'], stagedId);
      expect(res['sha'], wantSha);
      expect(progressValues.last, 1.0);
      expect(sha256.convert(rpc.stages[stagedId]!.bytes).toString(), wantSha);
    },
  );

  test(
    'lost commit response reuses committed stage without abort or duplicate upload',
    () async {
      final dir = await Directory.systemTemp.createTemp('disc-commit-lost-');
      addTearDown(() => dir.delete(recursive: true));
      final raw = Uint8List.fromList([10, 20, 30, 40, 50]);
      final wantSha = sha256.convert(raw).toString();
      final file = File('${dir.path}/small.bin');
      await file.writeAsBytes(raw);

      final rpc = _FakeUploadRpc();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      final api = DiscussionApi(model);

      // 服务端 commit 已落盘，但响应返回前断连
      rpc.intercept = (method, params) async {
        final out = await rpc.defaultHandle(method, params);
        if (method == 'discussion.upload.commit') {
          throw RpcException('closed', 'connection lost after commit');
        }
        return out;
      };

      await expectLater(
        api.upload(XFile(file.path), (_) {}),
        throwsA(isA<RpcException>()),
      );
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.abort'),
        isEmpty,
      );
      final stagedId = rpc.stages.keys.single;
      expect(rpc.stages[stagedId]!.ready, isTrue);

      // 重试同一文件时，通过 upload.status 识别 ready=true，不重发 chunk 也不重新 begin
      rpc.calls.clear();
      rpc.intercept = null;
      final res = await api.upload(XFile(file.path), (_) {});
      expect(res['staged'], stagedId);
      expect(res['sha'], wantSha);
      expect(
        rpc.calls.map((c) => c.method).toList(),
        ['discussion.upload.status'],
      );
    },
  );

  test(
    'user cancellation and non-recoverable business error call upload.abort',
    () async {
      final dir = await Directory.systemTemp.createTemp('disc-abort-');
      addTearDown(() => dir.delete(recursive: true));
      final raw = Uint8List.fromList(List<int>.filled(300 * 1024, 42));
      final file = File('${dir.path}/cancel.bin');
      await file.writeAsBytes(raw);

      final rpc = _FakeUploadRpc();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      final api = DiscussionApi(model);

      // 1. 用户主动取消触发 abort
      var cancelNow = false;
      await expectLater(
        api.upload(
          XFile(file.path),
          (_) => cancelNow = true,
          isCancelled: () => cancelNow,
        ),
        throwsA(isA<DiscussionUploadCancelled>()),
      );
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.abort').length,
        1,
      );
      expect(rpc.stages, isEmpty);

      // 2. 不可恢复业务错误触发 abort，下次重试重新 begin
      rpc.calls.clear();
      rpc.intercept = (method, params) async {
        if (method == 'discussion.upload.chunk') {
          throw RpcException('bad_request', 'invalid upload');
        }
        return rpc.defaultHandle(method, params);
      };
      await expectLater(
        api.upload(XFile(file.path), (_) {}),
        throwsA(
          isA<RpcException>().having((e) => e.code, 'code', 'bad_request'),
        ),
      );
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.abort').length,
        1,
      );
      expect(rpc.stages, isEmpty);

      rpc.calls.clear();
      rpc.intercept = null;
      final recovered = await api.upload(XFile(file.path), (_) {});
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.begin').length,
        1,
      );
      expect(recovered['size'], raw.length);
    },
  );

  test(
    'falls back to fresh begin when server lacks upload.status or stage expired',
    () async {
      final dir = await Directory.systemTemp.createTemp('disc-fallback-');
      addTearDown(() => dir.delete(recursive: true));
      final file = File('${dir.path}/legacy.txt');
      await file.writeAsBytes([1, 2, 3, 4]);

      final rpc = _FakeUploadRpc();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      final api = DiscussionApi(model);

      rpc.intercept = (method, params) async {
        if (method == 'discussion.upload.status') {
          throw RpcException('method_not_found', 'old daemon');
        }
        return rpc.defaultHandle(method, params);
      };

      final res = await api.upload(
        XFile(file.path),
        (_) {},
        staged: 'u_00000000000000000000000000000099',
      );
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.begin').length,
        1,
      );
      expect(res['size'], 4);
    },
  );

  testWidgets(
    'discussion post retry after lost response reuses original clientId and staged attachment',
    (t) async {
      final savedSelector = FileSelectorPlatform.instance;
      addTearDown(() => FileSelectorPlatform.instance = savedSelector);
      final selector = _SingleFileSelector()
        ..files = [
          XFile.fromData(Uint8List.fromList([7, 8, 9]), path: 'spec.txt'),
        ];
      FileSelectorPlatform.instance = selector;

      final rpc = _FakeUploadRpc();
      var seq = 1;
      var failFirstPost = true;
      final postedByClientId = <String, DiscJson>{};
      rpc.intercept = (method, params) async {
        if (method == 'discussion.show') {
          return {
            'discussion': {
              'key': 'room',
              'title': 'Upload Room',
              'status': 'active',
              'rev': seq,
              'msgSeq': seq,
            },
            'members': <DiscJson>[],
            'messages': <DiscJson>[],
            'executions': <DiscJson>[],
            'more': false,
            'moreAfter': false,
          };
        }
        if (method == 'discussion.post') {
          final cid = discText(params, 'clientId');
          postedByClientId.putIfAbsent(cid, () => Map.of(params));
          if (failFirstPost) {
            failFirstPost = false;
            // 模拟服务端已收到并落库，但响应超时丢失
            throw TimeoutException('post response lost');
          }
          seq++;
          return {'duplicate': true};
        }
        return rpc.defaultHandle(method, params);
      };

      final model = _FakeModel(rpc);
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
      for (var i = 0; i < 4; i++) {
        await t.pump(const Duration(milliseconds: 100));
      }

      // 1. 选择并上传附件
      await t.tap(find.byTooltip('添加文件'));
      await t.pumpAndSettle();
      await t.tap(find.text('添加文件'));
      await t.pumpAndSettle();
      await t.tap(find.byKey(const Key('file-ask-files')));
      await t.runAsync(() => Future<void>.delayed(Duration.zero));
      await t.pumpAndSettle();
      expect(find.text('spec.txt'), findsOneWidget);

      // 2. 首次发送因响应丢失超时，随后点击重试
      await t.tap(find.byTooltip('发送'));
      await t.pumpAndSettle();
      await t.tap(find.byTooltip('重试'));
      await t.pumpAndSettle();

      final posts = rpc.calls
          .where((c) => c.method == 'discussion.post')
          .toList();
      expect(posts.length, 2);
      expect(posts.first.params['clientId'], posts.last.params['clientId']);
      expect(posts.first.params['attachments'], posts.last.params['attachments']);
      // 附件仅上传一次，重试发帖不重复上传也不产生第二条 clientId
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.begin').length,
        1,
      );
      expect(postedByClientId.length, 1);

      await t.pumpWidget(const SizedBox());
      await t.pumpAndSettle();
      model.dispose();
    },
  );

  test(
    'busy and restarting during chunk, status, or commit keep stage without abort and resume cleanly',
    () async {
      expect(
        discUploadShouldAbort(RpcException('busy', 'handoff in progress')),
        isFalse,
      );
      expect(
        discUploadShouldAbort(RpcException('restarting', 'daemon restarting')),
        isFalse,
      );

      final dir = await Directory.systemTemp.createTemp('disc-handoff-');
      addTearDown(() => dir.delete(recursive: true));
      final raw = Uint8List.fromList(
        List<int>.generate(600 * 1024, (i) => (i * 17 + 3) & 0xff),
      );
      final wantSha = sha256.convert(raw).toString();
      final file = File('${dir.path}/handoff.bin');
      await file.writeAsBytes(raw);

      final rpc = _FakeUploadRpc();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      final api = DiscussionApi(model);

      // 1. 第 2 片遇到交接 busy：不调 upload.abort，保留 _resumable 与服务端已传偏移
      var chunkCount = 0;
      rpc.intercept = (method, params) async {
        if (method == 'discussion.upload.chunk') {
          chunkCount++;
          if (chunkCount == 2) {
            throw RpcException('busy', 'workspace writes are blocked');
          }
        }
        return rpc.defaultHandle(method, params);
      };

      await expectLater(
        api.upload(XFile(file.path), (_) {}),
        throwsA(isA<RpcException>().having((e) => e.code, 'code', 'busy')),
      );
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.abort'),
        isEmpty,
      );
      final stagedId = rpc.stages.keys.single;
      final savedOffset = rpc.stages[stagedId]!.bytes.length;
      expect(savedOffset, greaterThan(0));

      // 2. 重试时 upload.status 遇到 restarting：直接抛出，不删 _resumable，不回退重新 begin
      rpc.calls.clear();
      rpc.intercept = (method, params) async {
        if (method == 'discussion.upload.status') {
          throw RpcException('restarting', 'daemon restarting');
        }
        return rpc.defaultHandle(method, params);
      };
      await expectLater(
        api.upload(XFile(file.path), (_) {}),
        throwsA(
          isA<RpcException>().having((e) => e.code, 'code', 'restarting'),
        ),
      );
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.begin'),
        isEmpty,
      );
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.abort'),
        isEmpty,
      );

      // 3. upload.commit 遇到 restarting：同样不调 upload.abort
      rpc.calls.clear();
      rpc.intercept = (method, params) async {
        if (method == 'discussion.upload.commit') {
          throw RpcException('restarting', 'daemon restarting');
        }
        return rpc.defaultHandle(method, params);
      };
      await expectLater(
        api.upload(XFile(file.path), (_) {}),
        throwsA(
          isA<RpcException>().having((e) => e.code, 'code', 'restarting'),
        ),
      );
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.begin'),
        isEmpty,
      );
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.abort'),
        isEmpty,
      );

      // 4. 恢复正常后，沿用同一个 staged 完成 commit 且 SHA-256 一致
      rpc.calls.clear();
      rpc.intercept = null;
      final res = await api.upload(XFile(file.path), (_) {});
      expect(
        rpc.calls.where((c) => c.method == 'discussion.upload.begin'),
        isEmpty,
      );
      expect(res['staged'], stagedId);
      expect(res['sha'], wantSha);
      expect(sha256.convert(rpc.stages[stagedId]!.bytes).toString(), wantSha);
    },
  );

  test(
    'keepResumable retains committed stage when caller unmounts before upload returns',
    () async {
      final dir = await Directory.systemTemp.createTemp('disc-unmount-');
      addTearDown(() => dir.delete(recursive: true));
      final raw = Uint8List.fromList([1, 2, 3, 4, 5, 6]);
      final wantSha = sha256.convert(raw).toString();
      final file = File('${dir.path}/doc.bin');
      await file.writeAsBytes(raw);

      final rpc = _FakeUploadRpc();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      final api = DiscussionApi(model);

      // 模拟房间在 upload 返回时已 !mounted：保留 _resumable 索引，不留下孤儿暂存
      final first = await api.upload(
        XFile(file.path),
        (_) {},
        keepResumable: () => true,
      );
      final stagedId = first['staged'];

      // 再次上传同一文件时，直接经 upload.status 复用已提交暂存，不重新 begin / chunk
      rpc.calls.clear();
      final reused = await api.upload(
        XFile(file.path),
        (_) {},
        keepResumable: () => false,
      );
      expect(reused['staged'], stagedId);
      expect(reused['sha'], wantSha);
      expect(
        rpc.calls.map((c) => c.method).toList(),
        ['discussion.upload.status'],
      );
    },
  );
}
