import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:file_selector_platform_interface/file_selector_platform_interface.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:image_picker_platform_interface/image_picker_platform_interface.dart';
import 'package:plugin_platform_interface/plugin_platform_interface.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/main.dart';
import 'package:posse_mobile/ui/splash.dart';
import 'package:posse_mobile/workspace/workspace.dart';
import 'package:posse_mobile/chat/chat.dart';
import 'package:posse_mobile/discussions/api.dart';
import 'package:posse_mobile/discussions/room.dart';
import 'package:posse_mobile/files/files.dart';
import 'package:posse_mobile/history/history.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/link.dart';
import 'package:posse_mobile/protocol/pairing.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/workspace/models.dart';

class _Picker extends ImagePickerPlatform with MockPlatformInterfaceMixin {
  _Picker(this.files);
  final List<XFile> files;
  @override
  Future<List<XFile>> getMedia({required MediaOptions options}) async => files;
}

class _UploadRpc implements PhoneRpc {
  var _seq = 0;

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
    switch (method) {
      case 'clipboard.startImageUpload':
        _seq++;
        return {'uploadId': 'u$_seq'};
      case 'clipboard.commitImageUpload':
        return {'value': '/tmp/${params['uploadId']}.mov'};
    }
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _ChatModel extends PosseAppModel {
  _ChatModel(this.fake)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());
  final PhoneRpc? fake;
  @override
  PhoneRpc? get rpc => fake;
}

class _DiscResumeRpc implements PhoneRpc {
  final calls = <({String method, Map<String, Object?> params})>[];

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    calls.add((method: method, params: Map.of(params)));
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
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _DeflateAwareRpc implements PhoneRpc {
  final disableDeflateCalls = <bool>[];

  @override
  Future<void> declareCapabilities({
    Map<String, Object?>? phone,
    bool disableDeflate = false,
  }) async {
    disableDeflateCalls.add(disableDeflate);
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _FakeDeflateDisabledLink implements PosseLink {
  _FakeDeflateDisabledLink(this.rpc);
  @override
  final PhoneRpc? rpc;
  @override
  bool get deflateDisabled => true;
  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

Widget _app(Widget child) => MaterialApp(
  theme: posseTheme(Brightness.light),
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  locale: const Locale('zh'),
  home: child,
);

void main() {
  testWidgets(
    'disconnected HistoryScreen and FileViewer do not throw context.l10n initState FlutterError',
    (tester) async {
      final model = _ChatModel(null);

      await tester.pumpWidget(_app(HistoryScreen(model: model)));
      await tester.pump();
      expect(tester.takeException(), isNull);
      expect(find.text('还没连上电脑'), findsOneWidget);

      await tester.pumpWidget(
        _app(FileViewer(model: model, worktree: 'w', path: '/a.txt')),
      );
      await tester.pump();
      expect(tester.takeException(), isNull);
      expect(find.text('还没连上电脑'), findsOneWidget);

      await tester.pumpWidget(
        _app(FileViewer(model: model, worktree: 'w', path: '/')),
      );
      await tester.pump();
      expect(tester.takeException(), isNull);
      expect(find.text('还没连上电脑'), findsOneWidget);
    },
  );

  testWidgets(
    'multi-selecting attachments from empty tray numbers refs sequentially (#1, #2)',
    (tester) async {
      final savedPicker = ImagePickerPlatform.instance;
      final savedSelector = FileSelectorPlatform.instance;
      addTearDown(() {
        ImagePickerPlatform.instance = savedPicker;
        FileSelectorPlatform.instance = savedSelector;
      });
      ImagePickerPlatform.instance = _Picker([
        XFile.fromData(Uint8List.fromList([1, 2, 3]), path: 'clip1.mov'),
        XFile.fromData(Uint8List.fromList([4, 5, 6]), path: 'clip2.mov'),
      ]);
      const tab = SessionTab(
        worktreeId: 'w',
        title: 'claude',
        terminalId: 't1',
        agent: 'claude',
        state: 'idle',
        sessionId: 's1',
      );
      await tester.pumpWidget(
        _app(ChatScreen(model: _ChatModel(_UploadRpc()), tab: tab)),
      );
      await tester.pump();

      await tester.tap(find.byTooltip('发送图片'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('从相册选择照片或视频'));
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pumpAndSettle();

      expect(find.text('#1'), findsOneWidget);
      expect(find.text('#2'), findsOneWidget);
    },
  );

  testWidgets(
    'resuming a paused discussion member calls discussion.member.restart instead of nonexistent member.resume',
    (tester) async {
      SharedPreferences.setMockInitialValues({});
      final rpc = _DiscResumeRpc();
      final model = _ChatModel(rpc)
        ..offer = const PairingOffer(
          endpoint: 'ws://127.0.0.1:6790',
          endpoints: ['ws://127.0.0.1:6790'],
          deviceToken: 'tok',
          publicKeyB64: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=',
        );
      final api = DiscussionApi(model);

      await tester.pumpWidget(
        _app(DiscussionRoom(api: api, room: 'room', self: 'self')),
      );
      await tester.pumpAndSettle();

      // 点顶栏「详情」打开成员列表 -> 点开已暂停成员 -> 触发「继续」按钮
      final l = lookupAppLocalizations(const Locale('zh'));
      await tester.tap(find.byTooltip(l.discDetails));
      await tester.pumpAndSettle();
      await tester.tap(find.text('PausedBot'));
      await tester.pumpAndSettle();
      await tester.tap(find.text(l.discResume));
      await tester.pumpAndSettle();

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
    },
  );

  test('localeChanged preserves disableDeflate when link disabled deflate', () {
    final fakeRpc = _DeflateAwareRpc();
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    model.offer = const PairingOffer(
      endpoint: 'ws://127.0.0.1:6790',
      endpoints: ['ws://127.0.0.1:6790'],
      deviceToken: 'tok',
      publicKeyB64: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=',
    );
    model.link = _FakeDeflateDisabledLink(fakeRpc);

    model.localeChanged();

    expect(fakeRpc.disableDeflateCalls, [true]);
  });

  testWidgets(
    'PosseApp cold start eagerly captures initial root state so restore() dismisses splash and shows WorkspaceScreen',
    (tester) async {
      final store = MemoryPairingStore();
      const offer = PairingOffer(
        endpoint: 'ws://127.0.0.1:6790',
        endpoints: ['ws://127.0.0.1:6790'],
        deviceToken: 'tok',
        publicKeyB64: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=',
      );
      final offerJson = jsonEncode({
        'endpoint': offer.endpoint,
        'endpoints': offer.endpoints,
        'deviceToken': offer.deviceToken,
        'publicKeyB64': offer.publicKeyB64,
      });
      final saved = SavedComputers(
        computers: [
          SavedComputer(id: computerId(offer), name: 'DevMac', code: offerJson),
        ],
        active: computerId(offer),
      );
      await store.write(saved.encode());

      final model = PosseAppModel(
        store: store,
        settingsStore: MemorySettingsStore(),
        connect: (_, _) => Completer<dynamic>().future.then((v) => throw v),
      );

      await tester.pumpWidget(PosseApp(model: model));
      // 推进超过 PosseSplash 最小展示时长 + 淡出动画
      await tester.pump(const Duration(milliseconds: 50));
      await tester.pump(const Duration(milliseconds: 800));
      await tester.pump(const Duration(milliseconds: 400));

      expect(model.restored, isTrue);
      expect(find.byType(PosseSplash), findsNothing);
      expect(find.byType(WorkspaceScreen), findsOneWidget);
    },
  );
}
