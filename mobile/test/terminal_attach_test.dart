import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:file_selector_platform_interface/file_selector_platform_interface.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:image_picker_platform_interface/image_picker_platform_interface.dart';
import 'package:plugin_platform_interface/plugin_platform_interface.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/terminal/frames.dart';
import 'package:posse_mobile/terminal/terminal.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';
import 'package:posse_mobile/workspace/models.dart';

class _Picker extends ImagePickerPlatform with MockPlatformInterfaceMixin {
  _Picker(this.files);
  final List<XFile> files;
  MediaOptions? lastOptions;

  @override
  Future<List<XFile>> getMedia({required MediaOptions options}) async {
    lastOptions = options;
    return files;
  }
}

class _FileSelector extends FileSelectorPlatform
    with MockPlatformInterfaceMixin {
  _FileSelector(this.files);
  final List<XFile> files;

  @override
  Future<List<XFile>> openFiles({
    List<XTypeGroup>? acceptedTypeGroups,
    String? initialDirectory,
    String? confirmButtonText,
  }) async => files;
}

Uint8List _encodeTermFrame(int op, int sid, Uint8List payload) {
  final out = Uint8List(16 + payload.length);
  out[0] = termFrameMagic;
  out[1] = termFrameVersion;
  out[2] = op;
  ByteData.sublistView(out).setUint32(4, sid, Endian.little);
  out.setRange(16, out.length, payload);
  return out;
}

class _TermRpc implements PhoneRpc {
  _TermRpc({this.failAt = 0});
  final int failAt;
  final binaryCtl = StreamController<Uint8List>.broadcast();
  final commitGate = <int, Completer<void>>{};
  var _nextSid = 1;
  var started = 0;
  var terminalSends = 0;
  final sentPayloads = <({String text, bool enter})>[];

  int get latestSid => _nextSid - 1;

  @override
  Stream<Uint8List> get binary => binaryCtl.stream;

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async {
    final sid = _nextSid++;
    final frames = StreamController<Map<String, Object?>>();
    scheduleMicrotask(() {
      if (!frames.isClosed) {
        frames.add({'type': 'subscribed', 'streamId': sid});
      }
    });
    return RpcStream('rpc-$sid', frames.stream, () async {
      await frames.close();
    });
  }

  void pushSnapshot(int sid) {
    final meta = utf8.encode(jsonEncode({'cols': 45, 'rows': 30}));
    binaryCtl.add(
      _encodeTermFrame(termOpSnapshotStart, sid, Uint8List.fromList(meta)),
    );
    binaryCtl.add(
      _encodeTermFrame(
        termOpSnapshotChunk,
        sid,
        Uint8List.fromList(utf8.encode('\$ ')),
      ),
    );
    binaryCtl.add(_encodeTermFrame(termOpSnapshotEnd, sid, Uint8List(0)));
  }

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
        started++;
        return {'uploadId': 'u$started'};
      case 'clipboard.commitImageUpload':
        final n = int.parse((params['uploadId'] as String).substring(1));
        await commitGate[n]?.future;
        if (n == failAt) throw RpcException('internal_error', 'disk full');
        return {'value': '/tmp/file $n.txt'};
      case 'terminal.send':
        terminalSends++;
        sentPayloads.add((
          text: (params['text'] as String?) ?? '',
          enter: params['enter'] == true,
        ));
        return {
          'send': {
            'accepted': true,
            'writeSettlement': {'outcome': 'accepted'},
          },
        };
    }
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _Model extends PosseAppModel {
  _Model(this.fake)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());
  final _TermRpc fake;

  @override
  PhoneRpc? get rpc => fake;
}

const _tab = SessionTab(
  worktreeId: 'w1',
  title: 'zsh',
  terminalId: 't1',
  state: 'idle',
);

Future<void> _openAttachSheet(WidgetTester tester) async {
  await tester.tap(find.byKey(const Key('terminal-ghost-handle')));
  await tester.pump();
  await tester.tap(find.byKey(const Key('terminal-ghost-attach')));
  await tester.pump();
}

void main() {
  late ImagePickerPlatform savedPicker;
  late FileSelectorPlatform savedSelector;
  setUp(() {
    savedPicker = ImagePickerPlatform.instance;
    savedSelector = FileSelectorPlatform.instance;
  });
  tearDown(() {
    ImagePickerPlatform.instance = savedPicker;
    FileSelectorPlatform.instance = savedSelector;
  });

  testWidgets(
    'terminal sends multiple selected files into attachment tray and composes escaped paths on send',
    (tester) async {
      FileSelectorPlatform.instance = _FileSelector([
        XFile.fromData(Uint8List.fromList([1, 2]), path: 'a.txt'),
        XFile.fromData(Uint8List.fromList([3, 4]), path: 'b.txt'),
      ]);
      final rpc = _TermRpc()..commitGate[2] = Completer<void>();
      final model = _Model(rpc);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: TerminalScreen(model: model, tab: _tab),
        ),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 200));
      rpc.pushSnapshot(rpc.latestSid);
      await tester.pump();

      await _openAttachSheet(tester);
      tester.widget<RowTile>(find.byKey(const Key('file-ask-files'))).onTap!();
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      // 第 2 份正在上传时，进度条应显示 2/2
      final bar = tester.widget<UploadBar>(find.byType(UploadBar));
      expect(bar.count, 2);
      expect(bar.index, 1);

      rpc.commitGate[2]!.complete();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      final field = tester.widget<TextField>(
        find.byKey(const Key('terminal-draft-field')),
      );
      expect(field.controller!.text, isEmpty);
      expect(find.byKey(const Key('composer-attachment-0')), findsOneWidget);
      expect(find.byKey(const Key('composer-attachment-1')), findsOneWidget);
      expect(find.text('a.txt'), findsOneWidget);
      expect(find.text('b.txt'), findsOneWidget);

      // 「仅填入（不回车）」应把托盘附件拼成单行转义路径
      await tester.tap(find.byKey(const Key('terminal-draft-paste')));
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(rpc.sentPayloads.length, 1);
      expect(rpc.sentPayloads.last.enter, isFalse);
      expect(rpc.sentPayloads.last.text, r'/tmp/file\ 1.txt /tmp/file\ 2.txt');
      expect(find.byKey(const Key('composer-attachment-tray')), findsNothing);

      await tester.pumpWidget(const SizedBox());
      await tester.pump();
      model.dispose();
      unawaited(rpc.binaryCtl.close());
    },
  );

  testWidgets(
    'terminal multi-select from gallery preserves already uploaded files in tray when a later file fails',
    (tester) async {
      final picker = _Picker([
        XFile.fromData(Uint8List.fromList([1]), path: '1.mov'),
        XFile.fromData(Uint8List.fromList([2]), path: '2.mov'),
        XFile.fromData(Uint8List.fromList([3]), path: '3.mov'),
      ]);
      ImagePickerPlatform.instance = picker;
      final rpc = _TermRpc(failAt: 3);
      final model = _Model(rpc);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: TerminalScreen(model: model, tab: _tab),
        ),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 200));
      rpc.pushSnapshot(rpc.latestSid);
      await tester.pump();

      await _openAttachSheet(tester);
      tester
          .widget<RowTile>(find.byKey(const Key('file-ask-gallery')))
          .onTap!();
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      expect(picker.lastOptions?.allowMultiple, isTrue);
      final field = tester.widget<TextField>(
        find.byKey(const Key('terminal-draft-field')),
      );
      expect(field.controller!.text, isEmpty);
      expect(find.text('1.mov'), findsOneWidget);
      expect(find.text('2.mov'), findsOneWidget);
      expect(find.byKey(const Key('composer-attachment-2')), findsNothing);

      await tester.tap(find.byKey(const Key('terminal-draft-send')));
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(rpc.sentPayloads.last.enter, isTrue);
      expect(rpc.sentPayloads.last.text, r'/tmp/file\ 1.txt /tmp/file\ 2.txt');

      await tester.pumpWidget(const SizedBox());
      await tester.pump();
      model.dispose();
      unawaited(rpc.binaryCtl.close());
    },
  );

  testWidgets(
    'collapsing temporary draft bar mid-upload re-expands it so uploaded attachments stay visible in tray',
    (tester) async {
      FileSelectorPlatform.instance = _FileSelector([
        XFile.fromData(Uint8List.fromList([1, 2]), path: 'a.txt'),
        XFile.fromData(Uint8List.fromList([3, 4]), path: 'b.txt'),
      ]);
      final rpc = _TermRpc()..commitGate[2] = Completer<void>();
      final model = _Model(rpc)
        ..updateSettings((s) => s.terminalDraftOpenByDefault = false);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: TerminalScreen(model: model, tab: _tab),
        ),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 200));
      rpc.pushSnapshot(rpc.latestSid);
      await tester.pump();

      // 先临时展开草稿栏，再发起多文件上传
      tester
          .widget<InkWell>(find.byKey(const Key('terminal-key-voice')))
          .onTap!();
      await tester.pump();
      expect(find.byKey(const Key('terminal-draft-field')), findsOneWidget);

      await _openAttachSheet(tester);
      tester.widget<RowTile>(find.byKey(const Key('file-ask-files'))).onTap!();
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(find.byType(UploadBar), findsOneWidget);

      // 上传途中收起草稿栏
      await tester.tap(find.byKey(const Key('terminal-draft-collapse')));
      await tester.pump();
      expect(find.byKey(const Key('terminal-draft-field')), findsNothing);

      // 上传完成后应重新展开草稿栏并在托盘展示附件，不落入隐藏输入框也不直灌 PTY
      rpc.commitGate[2]!.complete();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      expect(rpc.terminalSends, 0);
      final field = tester.widget<TextField>(
        find.byKey(const Key('terminal-draft-field')),
      );
      expect(field.controller!.text, isEmpty);
      expect(find.text('a.txt'), findsOneWidget);
      expect(find.text('b.txt'), findsOneWidget);

      await tester.pumpWidget(const SizedBox());
      await tester.pump();
      model.dispose();
      unawaited(rpc.binaryCtl.close());
    },
  );

  testWidgets(
    'opening draft bar mid-upload delivers attachments into tray and keeps prefix command clean',
    (tester) async {
      FileSelectorPlatform.instance = _FileSelector([
        XFile.fromData(Uint8List.fromList([1, 2]), path: 'a.txt'),
        XFile.fromData(Uint8List.fromList([3, 4]), path: 'b.txt'),
      ]);
      final rpc = _TermRpc()..commitGate[2] = Completer<void>();
      final model = _Model(rpc)
        ..updateSettings((s) => s.terminalDraftOpenByDefault = false);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: TerminalScreen(model: model, tab: _tab),
        ),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 200));
      rpc.pushSnapshot(rpc.latestSid);
      await tester.pump();
      expect(find.byKey(const Key('terminal-draft-field')), findsNothing);

      await _openAttachSheet(tester);
      tester.widget<RowTile>(find.byKey(const Key('file-ask-files'))).onTap!();
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(find.byType(UploadBar), findsOneWidget);

      // 上传途中打开草稿栏并输入前缀命令
      tester
          .widget<InkWell>(find.byKey(const Key('terminal-key-voice')))
          .onTap!();
      await tester.pump();
      await tester.enterText(
        find.byKey(const Key('terminal-draft-field')),
        'cat',
      );
      await tester.pump();

      rpc.commitGate[2]!.complete();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      expect(rpc.terminalSends, 0);
      final field = tester.widget<TextField>(
        find.byKey(const Key('terminal-draft-field')),
      );
      expect(field.controller!.text, 'cat');
      expect(find.text('a.txt'), findsOneWidget);
      expect(find.text('b.txt'), findsOneWidget);

      // 点第一个附件，测试「插入路径到正文」可将单项转为正文路径
      await tester.tap(find.byKey(const Key('composer-attachment-0')));
      await tester.pump();
      tester
          .widget<RowTile>(find.byKey(const Key('attachment-sheet-insert-path')))
          .onTap!();
      await tester.pump();
      expect(field.controller!.text, r'cat /tmp/file\ 1.txt');
      expect(find.byKey(const Key('composer-attachment-0')), findsOneWidget);
      expect(find.byKey(const Key('composer-attachment-1')), findsNothing);

      // 发送时剩余托盘附件自动接在后面
      await tester.tap(find.byKey(const Key('terminal-draft-send')));
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(rpc.sentPayloads.last.enter, isTrue);
      expect(
        rpc.sentPayloads.last.text,
        r'cat /tmp/file\ 1.txt /tmp/file\ 2.txt',
      );

      await tester.pumpWidget(const SizedBox());
      await tester.pump();
      model.dispose();
      unawaited(rpc.binaryCtl.close());
    },
  );
}
