import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flterm/flterm.dart' show TerminalView;
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/terminal/frames.dart';
import 'package:posse_mobile/terminal/terminal.dart';
import 'package:posse_mobile/ui/loading.dart';
import 'package:posse_mobile/ui/widgets.dart';
import 'package:posse_mobile/workspace/models.dart';
import 'package:posse_mobile/ui/reicon.dart';
import 'reicon_finder.dart';

/// 订阅被常驻进程拒掉：错误回复在订阅返回之后才到，作为流里的错误送来。
class _RefusingRpc implements PhoneRpc {
  final binaryCtl = StreamController<Uint8List>.broadcast();
  final calls = <String>[];

  @override
  Stream<Uint8List> get binary => binaryCtl.stream;

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async {
    final frames = StreamController<Map<String, Object?>>();
    scheduleMicrotask(() {
      frames.addError(RpcException('not_found', 'terminal t1 not found'));
    });
    return RpcStream('rpc-1', frames.stream, () async {
      await frames.close();
    });
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    calls.add(method);
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _Model extends PosseAppModel {
  _Model(this.fake)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  final PhoneRpc fake;

  @override
  PhoneRpc? get rpc => fake;

  void bind(SessionTab tab) {
    tabs = {
      tab.worktreeId: [tab],
    };
    notifyListeners();
  }
}

class _SwappableTermModel extends PosseAppModel {
  _SwappableTermModel(this._rpc)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  PhoneRpc? _rpc;

  @override
  PhoneRpc? get rpc => _rpc;

  void swapRpc(PhoneRpc? next) {
    _rpc = next;
    notifyListeners();
  }

  void bind(SessionTab tab) {
    tabs = {
      tab.worktreeId: [tab],
    };
    notifyListeners();
  }
}

Uint8List _encodeTermFrame(int op, int sid, Uint8List payload, {int seq = 0}) {
  final out = Uint8List(16 + payload.length);
  out[0] = termFrameMagic;
  out[1] = termFrameVersion;
  out[2] = op;
  final data = ByteData.sublistView(out);
  data.setUint32(4, sid, Endian.little);
  data.setUint32(8, (seq >> 32) & 0xffffffff, Endian.little);
  data.setUint32(12, seq & 0xffffffff, Endian.little);
  out.setRange(16, out.length, payload);
  return out;
}

class _LiveRpc implements PhoneRpc {
  final binaryCtl = StreamController<Uint8List>.broadcast();
  final subscriptions = <Map<String, Object?>>[];
  final unsubscribedIds = <String>[];
  final _streams = <int, StreamController<Map<String, Object?>>>{};
  var _nextSid = 1;
  var _seq = 0;
  bool deferSubscribed = false;
  int epoch = 42;

  int get latestSid => _nextSid - 1;

  @override
  Stream<Uint8List> get binary => binaryCtl.stream;

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async {
    subscriptions.add(Map<String, Object?>.from(params));
    final sid = _nextSid++;
    final frames = StreamController<Map<String, Object?>>();
    _streams[sid] = frames;
    if (!deferSubscribed) {
      scheduleMicrotask(() {
        if (!frames.isClosed) {
          frames.add({
            'type': 'subscribed',
            'streamId': sid,
            'epoch': epoch,
            'seq': _seq,
          });
        }
      });
    }
    return RpcStream('rpc-$sid', frames.stream, () async {
      await frames.close();
    });
  }

  void emitSubscribed(int sid, {bool resumed = false}) {
    final f = _streams[sid];
    if (f != null && !f.isClosed) {
      f.add({
        'type': 'subscribed',
        'streamId': sid,
        'epoch': epoch,
        'seq': _seq,
        if (resumed) 'resumed': true,
      });
    }
  }

  void pushSnapshot(
    int sid, {
    required int cols,
    required int rows,
    String text = 'hello',
  }) {
    final meta = utf8.encode(
      jsonEncode({'cols': cols, 'rows': rows, 'seq': _seq, 'epoch': epoch}),
    );
    binaryCtl.add(
      _encodeTermFrame(
        termOpSnapshotStart,
        sid,
        Uint8List.fromList(meta),
        seq: _seq,
      ),
    );
    binaryCtl.add(
      _encodeTermFrame(
        termOpSnapshotChunk,
        sid,
        Uint8List.fromList(utf8.encode(text)),
        seq: _seq,
      ),
    );
    binaryCtl.add(_encodeTermFrame(termOpSnapshotEnd, sid, Uint8List(0), seq: _seq));
  }

  void pushOutput(int sid, String text, {int? seqOverride}) {
    final bytes = Uint8List.fromList(utf8.encode(text));
    _seq = seqOverride ?? (_seq + bytes.length);
    binaryCtl.add(_encodeTermFrame(termOpOutput, sid, bytes, seq: _seq));
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    if (method == 'terminal.unsubscribe') {
      final id = params['requestId'];
      if (id is String) unsubscribedIds.add(id);
      return {'unsubscribed': true};
    }
    if (method == 'terminal.send') {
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

void main() {
  testWidgets('a terminal can open chat after Antigravity binds a session', (
    tester,
  ) async {
    final model = _Model(_LiveRpc());
    SessionTab? opened;
    const before = SessionTab(
      worktreeId: 'w',
      title: 'Antigravity',
      terminalId: 't1',
      agent: 'antigravity',
    );
    const after = SessionTab(
      worktreeId: 'w',
      title: 'Antigravity',
      terminalId: 't1',
      agent: 'antigravity',
      sessionId: 'current-session',
    );
    await tester.pumpWidget(
      MaterialApp(
        home: TerminalScreen(
          model: model,
          tab: before,
          onOpenChat: (tab) => opened = tab,
        ),
      ),
    );
    for (var i = 0; i < 5; i++) {
      await tester.pump(const Duration(milliseconds: 10));
    }
    model.bind(after);
    await tester.pump();
    tester
        .widget<IconButton>(
          find.widgetWithReicon(IconButton, Reicons.more),
        )
        .onPressed!();
    await tester.pump();
    final switchRow = find.ancestor(
      of: find.byReicon(Reicons.chat),
      matching: find.byType(RowTile),
    );
    tester.widget<RowTile>(switchRow).onTap!();
    await tester.pump();
    expect(opened?.sessionId, 'current-session');
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a refused subscription says so instead of spinning', (
    tester,
  ) async {
    const tab = SessionTab(worktreeId: 'w', title: 'zsh', terminalId: 't1');
    await tester.pumpWidget(
      MaterialApp(
        home: TerminalScreen(model: _Model(_RefusingRpc()), tab: tab),
      ),
    );
    // 错误在第一次订阅时就到；只等几毫秒，不走到尺寸稳定后的重订
    for (var i = 0; i < 5; i++) {
      await tester.pump(const Duration(milliseconds: 10));
    }
    expect(find.byType(NoticeBar), findsOneWidget);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('stays in phone layout with viewport after agent exits', (
    tester,
  ) async {
    final rpc = _LiveRpc();
    final model = _Model(rpc);
    const running = SessionTab(
      worktreeId: 'w',
      title: 'Antigravity',
      terminalId: 't1',
      agent: 'antigravity',
      state: 'idle',
    );
    const exited = SessionTab(
      worktreeId: 'w',
      title: 'Antigravity',
      terminalId: 't1',
    );
    model.bind(running);
    await tester.pumpWidget(
      MaterialApp(
        home: TerminalScreen(model: model, tab: running),
      ),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    expect(rpc.subscriptions, isNotEmpty);
    expect(rpc.subscriptions.last['viewport'], isNotNull);

    rpc.pushSnapshot(rpc.latestSid, cols: 45, rows: 30, text: 'ready');
    await tester.pump();
    expect(find.byType(PosseLoader), findsNothing);

    final countBeforeExit = rpc.subscriptions.length;
    model.bind(exited);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    // agent 退出后不自动切电脑布局，也不发不带 viewport 的订阅
    expect(rpc.subscriptions.length, countBeforeExit);
    expect(model.settings.deskLayout, isFalse);

    tester
        .widget<IconButton>(
          find.widgetWithReicon(IconButton, Reicons.more),
        )
        .onPressed!();
    await tester.pump();
    final deskSwitch = tester.widget<Switch>(find.byType(Switch));
    expect(deskSwitch.value, isFalse);

    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('Grok exit removes horizontal crop for plain shell', (
    tester,
  ) async {
    final rpc = _LiveRpc();
    final model = _Model(rpc);
    const grokTab = SessionTab(
      worktreeId: 'w',
      title: 'Grok',
      terminalId: 't1',
      agent: 'grok',
      state: 'idle',
    );
    const shellTab = SessionTab(
      worktreeId: 'w',
      title: 'Grok',
      terminalId: 't1',
    );
    model.bind(grokTab);
    await tester.pumpWidget(
      MaterialApp(
        home: TerminalScreen(model: model, tab: grokTab),
      ),
    );
    await tester.pump();
    expect(find.byType(OverflowBox), findsOneWidget);

    model.bind(shellTab);
    await tester.pump();
    expect(find.byType(OverflowBox), findsNothing);

    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('desktop layout defers resized snapshot until layout and handles background', (
    tester,
  ) async {
    final rpc = _LiveRpc();
    final model = _Model(rpc);
    model.settings.deskLayout = true;
    const tab = SessionTab(worktreeId: 'w', title: 'zsh', terminalId: 't1');
    model.bind(tab);

    await tester.pumpWidget(
      MaterialApp(
        home: TerminalScreen(model: model, tab: tab),
      ),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    expect(rpc.subscriptions, isNotEmpty);
    expect(rpc.subscriptions.last.containsKey('viewport'), isFalse);

    // 收到电脑尺寸快照及紧随输出：当前帧延后，下一帧 layout 后写入并关闭加载动画
    rpc.pushSnapshot(rpc.latestSid, cols: 140, rows: 45, text: 'desk-1');
    rpc.pushOutput(rpc.latestSid, '\r\nline-2');
    await tester.pump();
    await tester.pump();
    expect(find.byType(PosseLoader), findsNothing);

    // >256 KiB 的含图大快照在首帧前遇到实时输出时不应触发清空丢弃（F-3 回归）
    final largeSnap = 'X' * (300 * 1024);
    rpc.pushSnapshot(rpc.latestSid, cols: 150, rows: 48, text: largeSnap);
    rpc.pushOutput(rpc.latestSid, '\r\nafter-large');
    await tester.pump();
    await tester.pump();
    final tv = tester.widget<TerminalView>(find.byType(TerminalView));
    expect(tv.controller.config.kittyImageStorageLimit, greaterThan(0));

    // inlineImages 推送帧可动态关闭与恢复 flterm 的 Kitty 图片存储上限（方案 B）
    rpc._streams[rpc.latestSid]!.add({
      'type': 'inlineImages',
      'inlineImages': false,
    });
    await tester.pump();
    expect(tv.controller.config.kittyImageStorageLimit, 0);
    rpc._streams[rpc.latestSid]!.add({
      'type': 'inlineImages',
      'inlineImages': true,
    });
    await tester.pump();
    expect(tv.controller.config.kittyImageStorageLimit, greaterThan(0));

    // 切后台后再收到不同尺寸快照不会抛错或卡死，回前台后重新订阅取新快照
    final beforeBgSubs = rpc.subscriptions.length;
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.paused);
    rpc.pushSnapshot(rpc.latestSid, cols: 160, rows: 50, text: 'bg');
    rpc.pushOutput(rpc.latestSid, 'more');
    await tester.pump();

    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
    await tester.pump();
    expect(rpc.subscriptions.length, greaterThan(beforeBgSubs));
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('未丢暂存且连接健康时回前台不重订，换连接等新流 subscribed 再退旧流并携带 resume', (
    tester,
  ) async {
    final rpc1 = _LiveRpc();
    final rpc2 = _LiveRpc()..deferSubscribed = true;
    final model = _SwappableTermModel(rpc1);
    const tab = SessionTab(worktreeId: 'w', title: 'bash', terminalId: 't1');
    model.bind(tab);

    await tester.pumpWidget(
      MaterialApp(home: TerminalScreen(model: model, tab: tab)),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));

    expect(rpc1.subscriptions, hasLength(1));
    rpc1.pushSnapshot(rpc1.latestSid, cols: 80, rows: 24, text: 'line1\r\n');
    rpc1.pushOutput(rpc1.latestSid, 'line2\r\n');
    await tester.pump();

    // 1) 未丢暂存、无序号缺口、同连接存活：前后台切换不触发多余重订
    final subsBeforeBg = rpc1.subscriptions.length;
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.paused);
    await tester.pump();
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
    await tester.pump();
    expect(rpc1.subscriptions.length, subsBeforeBg);

    // 2) 切换新 RPC：携带 resume(epoch, seq)，且在新流 subscribed 到达前不得退订旧流
    model.swapRpc(rpc2);
    await tester.pump();
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
    expect(rpc2.subscriptions, hasLength(1));
    final resumeArg = rpc2.subscriptions.first['resume'] as Map<String, Object?>?;
    expect(resumeArg, isNotNull);
    expect(resumeArg!['epoch'], 42);
    expect(resumeArg['seq'], 7);
    expect(rpc1.unsubscribedIds, isEmpty);

    // 新流发出 subscribed(resumed: true) 后，才在旧连接退订旧流
    rpc2.emitSubscribed(rpc2.latestSid, resumed: true);
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
    await tester.pump();
    expect(rpc1.unsubscribedIds, ['rpc-1']);

    await tester.pumpWidget(const SizedBox());
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
  });

  testWidgets('草稿框获焦且键盘弹起时点击终端顺滑切焦点且不收起键盘', (tester) async {
    final rpc = _LiveRpc();
    final model = _Model(rpc);
    const tab = SessionTab(worktreeId: 'w', title: 'codex', terminalId: 't1');
    model.bind(tab);

    final textInputCalls = <String>[];
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.textInput,
      (call) async {
        textInputCalls.add(call.method);
        return null;
      },
    );
    addTearDown(() {
      tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.textInput,
        null,
      );
    });

    final keyboardInset = ValueNotifier<double>(0);
    addTearDown(keyboardInset.dispose);

    await tester.pumpWidget(
      MaterialApp(
        home: ValueListenableBuilder<double>(
          valueListenable: keyboardInset,
          builder: (context, inset, child) => MediaQuery(
            data: MediaQuery.of(
              context,
            ).copyWith(viewInsets: EdgeInsets.only(bottom: inset)),
            child: child!,
          ),
          child: TerminalScreen(model: model, tab: tab),
        ),
      ),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));

    final draftFinder = find.byKey(const Key('terminal-draft-field'));
    final termFinder = find.byType(TerminalView);
    expect(draftFinder, findsOneWidget);
    expect(termFinder, findsOneWidget);

    FocusNode draftNode() => tester.widget<TextField>(draftFinder).focusNode!;
    FocusNode termNode() => tester.widget<TerminalView>(termFinder).focusNode!;

    // 1. 聚焦底部草稿框并模拟系统键盘已弹起
    await tester.tap(draftFinder);
    await tester.pump();
    keyboardInset.value = 300;
    await tester.pump();
    expect(draftNode().hasFocus, isTrue);
    expect(termNode().hasFocus, isFalse);

    Offset visibleTerminalPoint() =>
        tester.getTopLeft(termFinder) + const Offset(40, 40);

    // 2. 键盘弹起状态下点击终端画面：焦点应直接顺滑切给终端，方案 2 切到伴生快捷键栏，且全程不触发 TextInput.hide
    textInputCalls.clear();
    await tester.tapAt(visibleTerminalPoint());
    await tester.pump();
    expect(termNode().hasFocus, isTrue);
    expect(draftFinder, findsNothing);
    expect(find.byKey(const Key('terminal-switch-to-draft')), findsOneWidget);
    expect(textInputCalls, isNot(contains('TextInput.hide')));
    expect(textInputCalls, contains('TextInput.setClient'));
    expect(textInputCalls, contains('TextInput.show'));

    // 3. 点伴生快捷键栏「✎」切回草稿框：焦点顺滑切回草稿框，同样不触发 TextInput.hide
    textInputCalls.clear();
    await tester.tap(find.byKey(const Key('terminal-switch-to-draft')));
    await tester.pump();
    await tester.pump();
    expect(draftFinder, findsOneWidget);
    expect(draftNode().hasFocus, isTrue);
    expect(termNode().hasFocus, isFalse);
    expect(textInputCalls, isNot(contains('TextInput.hide')));
    expect(textInputCalls, contains('TextInput.setClient'));
    expect(textInputCalls, contains('TextInput.show'));

    // 4. 切去终端后点键盘键收起回到草稿栏；再经「⌘」拉出快捷键栏时因上方有草稿框，不显示键盘键
    await tester.tapAt(visibleTerminalPoint());
    await tester.pump();
    expect(termNode().hasFocus, isTrue);

    final kbDown = find.byReicon(Reicons.keyboardHide);
    expect(kbDown, findsOneWidget);
    await tester.tap(kbDown);
    await tester.pump();
    keyboardInset.value = 0;
    await tester.pump();
    expect(termNode().hasFocus, isFalse);
    expect(draftNode().hasFocus, isFalse);

    await tester.tap(find.byKey(const Key('terminal-toggle-keybar')));
    await tester.pump();
    expect(find.byType(TerminalKeyBar), findsOneWidget);
    expect(find.byReicon(Reicons.keyboard), findsNothing);
    expect(find.byReicon(Reicons.keyboardHide), findsNothing);

    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('电脑布局下草稿框与终端顺滑切焦点且不收起键盘', (tester) async {
    final rpc = _LiveRpc();
    final model = _Model(rpc);
    model.settings.deskLayout = true;
    const tab = SessionTab(worktreeId: 'w', title: 'codex', terminalId: 't1');
    model.bind(tab);

    final textInputCalls = <String>[];
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.textInput,
      (call) async {
        textInputCalls.add(call.method);
        return null;
      },
    );
    addTearDown(() {
      tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.textInput,
        null,
      );
    });

    final keyboardInset = ValueNotifier<double>(0);
    addTearDown(keyboardInset.dispose);

    await tester.pumpWidget(
      MaterialApp(
        home: ValueListenableBuilder<double>(
          valueListenable: keyboardInset,
          builder: (context, inset, child) => MediaQuery(
            data: MediaQuery.of(
              context,
            ).copyWith(viewInsets: EdgeInsets.only(bottom: inset)),
            child: child!,
          ),
          child: TerminalScreen(model: model, tab: tab),
        ),
      ),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    rpc.pushSnapshot(rpc.latestSid, cols: 140, rows: 45, text: 'desk-focus');
    await tester.pump();
    await tester.pump();

    final draftFinder = find.byKey(const Key('terminal-draft-field'));
    final termFinder = find.byType(TerminalView);
    expect(draftFinder, findsOneWidget);
    expect(termFinder, findsOneWidget);

    FocusNode draftNode() => tester.widget<TextField>(draftFinder).focusNode!;
    FocusNode termNode() => tester.widget<TerminalView>(termFinder).focusNode!;

    await tester.tap(draftFinder);
    await tester.pump();
    keyboardInset.value = 300;
    await tester.pump();
    expect(draftNode().hasFocus, isTrue);
    expect(termNode().hasFocus, isFalse);

    // 电脑布局点击终端区域：焦点直接切给终端，方案 2 切到伴生快捷键栏，全程不触发 TextInput.hide
    textInputCalls.clear();
    await tester.tapAt(tester.getTopLeft(termFinder) + const Offset(40, 40));
    await tester.pump();
    expect(termNode().hasFocus, isTrue);
    expect(draftFinder, findsNothing);
    expect(find.byKey(const Key('terminal-switch-to-draft')), findsOneWidget);
    expect(textInputCalls, isNot(contains('TextInput.hide')));
    expect(textInputCalls, contains('TextInput.setClient'));
    expect(textInputCalls, contains('TextInput.show'));

    // 反向经伴生快捷键栏「✎」切回草稿框：焦点切回草稿框且不触发 TextInput.hide
    textInputCalls.clear();
    await tester.tap(find.byKey(const Key('terminal-switch-to-draft')));
    await tester.pump();
    await tester.pump();
    expect(draftFinder, findsOneWidget);
    expect(draftNode().hasFocus, isTrue);
    expect(termNode().hasFocus, isFalse);
    expect(textInputCalls, isNot(contains('TextInput.hide')));
    expect(textInputCalls, contains('TextInput.setClient'));
    expect(textInputCalls, contains('TextInput.show'));

    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('终端获焦时开启常驻草稿栏不劫持下次键盘恢复目标', (tester) async {
    final rpc = _LiveRpc();
    final model = _Model(rpc);
    model.settings.terminalDraftOpenByDefault = false;
    const tab = SessionTab(worktreeId: 'w', title: 'codex', terminalId: 't1');
    model.bind(tab);

    final keyboardInset = ValueNotifier<double>(0);
    addTearDown(keyboardInset.dispose);

    await tester.pumpWidget(
      MaterialApp(
        home: ValueListenableBuilder<double>(
          valueListenable: keyboardInset,
          builder: (context, inset, child) => MediaQuery(
            data: MediaQuery.of(
              context,
            ).copyWith(viewInsets: EdgeInsets.only(bottom: inset)),
            child: child!,
          ),
          child: TerminalScreen(model: model, tab: tab),
        ),
      ),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));

    final termFinder = find.byType(TerminalView);
    FocusNode termNode() => tester.widget<TerminalView>(termFinder).focusNode!;
    await tester.tapAt(tester.getTopLeft(termFinder) + const Offset(40, 40));
    await tester.pump();
    keyboardInset.value = 300;
    await tester.pump();
    expect(termNode().hasFocus, isTrue);

    // 终端活跃输入期间在设置里打开常驻草稿栏：因键盘在终端内，方案 2 保持伴生快捷键栏不抢焦点
    model.settings.terminalDraftOpenByDefault = true;
    model.bind(tab);
    await tester.pump();
    final draftFinder = find.byKey(const Key('terminal-draft-field'));
    expect(draftFinder, findsNothing);
    expect(find.byKey(const Key('terminal-switch-to-draft')), findsOneWidget);
    expect(termNode().hasFocus, isTrue);

    // 收起键盘后切回单行草稿栏；再展开快捷键栏时因上方存在草稿输入框，不再显示键盘键
    await tester.tap(find.byReicon(Reicons.keyboardHide));
    await tester.pump();
    keyboardInset.value = 0;
    await tester.pump();
    expect(termNode().hasFocus, isFalse);
    expect(draftFinder, findsOneWidget);

    await tester.tap(find.byKey(const Key('terminal-toggle-keybar')));
    await tester.pump();
    expect(find.byType(TerminalKeyBar), findsOneWidget);
    expect(find.byReicon(Reicons.keyboard), findsNothing);
    expect(find.byReicon(Reicons.keyboardHide), findsNothing);

    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('草稿发送后与弹出浮动提示条时均不重建输入框也不中断键盘连接', (tester) async {
    final rpc = _LiveRpc();
    final model = _Model(rpc);
    model.settings.terminalDraftOpenByDefault = true;
    const tab = SessionTab(
      worktreeId: 'w',
      title: 'Antigravity',
      terminalId: 't1',
      agent: 'antigravity',
      state: 'idle',
    );
    model.bind(tab);

    final keyboardInset = ValueNotifier<double>(0);
    addTearDown(keyboardInset.dispose);

    final textInputCalls = <String>[];
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.textInput,
      (call) async {
        textInputCalls.add(call.method);
        return null;
      },
    );
    addTearDown(
      () => tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.textInput,
        null,
      ),
    );

    await tester.pumpWidget(
      MaterialApp(
        home: ValueListenableBuilder<double>(
          valueListenable: keyboardInset,
          builder: (context, inset, child) => MediaQuery(
            data: MediaQuery.of(
              context,
            ).copyWith(viewInsets: EdgeInsets.only(bottom: inset)),
            child: child!,
          ),
          child: TerminalScreen(model: model, tab: tab),
        ),
      ),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));

    // 在首帧快照到达前先聚焦草稿框（此时 terminal-slot-loader 仍在树上）
    final draftFinder = find.byKey(const Key('terminal-draft-field'));
    await tester.tap(draftFinder);
    await tester.pump();
    keyboardInset.value = 300;
    await tester.pump();

    final editableBefore = tester.state<EditableTextState>(
      find.descendant(of: draftFinder, matching: find.byType(EditableText)),
    );
    final draftField = tester.widget<TextField>(draftFinder);
    final draftController = draftField.controller!;
    final draftNode = draftField.focusNode!;
    expect(draftNode.hasFocus, isTrue);

    // 1. 首帧快照到达使 terminal-slot-loader 退场时，不得重建草稿框或杀掉键盘
    textInputCalls.clear();
    rpc.pushSnapshot(rpc.latestSid, cols: 45, rows: 30, text: 'ready');
    await tester.pump();
    expect(find.byType(PosseLoader), findsNothing);
    expect(draftNode.hasFocus, isTrue);
    expect(textInputCalls, isNot(contains('TextInput.hide')));
    expect(textInputCalls, isNot(contains('TextInput.clearClient')));
    expect(
      identical(
        editableBefore,
        tester.state<EditableTextState>(
          find.descendant(of: draftFinder, matching: find.byType(EditableText)),
        ),
      ),
      isTrue,
    );

    // 2. 草稿发送后保持焦点，不重建输入框也不发 TextInput.hide/clearClient
    draftController.text = '提交';
    await tester.pump();
    textInputCalls.clear();
    await tester.tap(find.byKey(const Key('terminal-draft-send')));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));

    expect(draftController.text, isEmpty);
    expect(draftNode.hasFocus, isTrue);
    expect(textInputCalls, isNot(contains('TextInput.hide')));
    expect(textInputCalls, isNot(contains('TextInput.clearClient')));
    expect(
      identical(
        editableBefore,
        tester.state<EditableTextState>(
          find.descendant(of: draftFinder, matching: find.byType(EditableText)),
        ),
      ),
      isTrue,
    );

    // 3. 触发浮动 NoticeBar 显隐（点「仅填入」提交含换行草稿）：
    //    前面条件 Positioned 增删不得错位销毁草稿框或杀掉键盘
    draftController.text = 'line1\nline2';
    await tester.pump();
    textInputCalls.clear();
    await tester.tap(find.byKey(const Key('terminal-draft-paste')));
    await tester.pump();
    expect(find.byType(NoticeBar), findsOneWidget);
    expect(draftNode.hasFocus, isTrue);
    expect(textInputCalls, isNot(contains('TextInput.hide')));
    expect(textInputCalls, isNot(contains('TextInput.clearClient')));
    expect(
      identical(
        editableBefore,
        tester.state<EditableTextState>(
          find.descendant(of: draftFinder, matching: find.byType(EditableText)),
        ),
      ),
      isTrue,
    );

    // 关闭 NoticeBar 后仍为同一个 EditableTextState
    await tester.tap(find.byType(NoticeBar));
    await tester.pump();
    expect(find.byType(NoticeBar), findsNothing);
    expect(draftNode.hasFocus, isTrue);
    expect(textInputCalls, isNot(contains('TextInput.hide')));
    expect(textInputCalls, isNot(contains('TextInput.clearClient')));
    expect(
      identical(
        editableBefore,
        tester.state<EditableTextState>(
          find.descendant(of: draftFinder, matching: find.byType(EditableText)),
        ),
      ),
      isTrue,
    );

    // 4. 展开与收起底部快捷键栏（terminal-slot-keybar）也不得销毁草稿框或中断键盘
    textInputCalls.clear();
    await tester.tap(find.byKey(const Key('terminal-toggle-keybar')));
    await tester.pump();
    expect(find.byType(TerminalKeyBar), findsOneWidget);
    expect(draftNode.hasFocus, isTrue);
    expect(textInputCalls, isNot(contains('TextInput.hide')));
    expect(textInputCalls, isNot(contains('TextInput.clearClient')));
    expect(
      identical(
        editableBefore,
        tester.state<EditableTextState>(
          find.descendant(of: draftFinder, matching: find.byType(EditableText)),
        ),
      ),
      isTrue,
    );

    await tester.tap(find.byKey(const Key('terminal-toggle-keybar')));
    await tester.pump();
    expect(find.byType(TerminalKeyBar), findsNothing);
    expect(draftNode.hasFocus, isTrue);
    expect(textInputCalls, isNot(contains('TextInput.hide')));
    expect(textInputCalls, isNot(contains('TextInput.clearClient')));
    expect(
      identical(
        editableBefore,
        tester.state<EditableTextState>(
          find.descendant(of: draftFinder, matching: find.byType(EditableText)),
        ),
      ),
      isTrue,
    );

    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('默认展开快捷按键栏配置与键盘开关按草稿框显隐联动', (tester) async {
    final rpc = _LiveRpc();
    final model = _Model(rpc);
    model.settings.terminalDraftOpenByDefault = true;
    model.settings.terminalKeyBarOpenByDefault = true;
    const tab = SessionTab(
      worktreeId: 'w',
      title: 'Antigravity',
      terminalId: 't1',
      agent: 'antigravity',
      state: 'idle',
    );
    model.bind(tab);

    final keyboardInset = ValueNotifier<double>(0);
    addTearDown(keyboardInset.dispose);

    await tester.pumpWidget(
      MaterialApp(
        home: ValueListenableBuilder<double>(
          valueListenable: keyboardInset,
          builder: (context, inset, child) => MediaQuery(
            data: MediaQuery.of(
              context,
            ).copyWith(viewInsets: EdgeInsets.only(bottom: inset)),
            child: child!,
          ),
          child: TerminalScreen(model: model, tab: tab),
        ),
      ),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));

    // 1. 开启「默认展开快捷按键栏」后首帧即展开快捷键栏，⌘ 键始终保留且快捷键栏无键盘开关
    expect(find.byKey(const Key('terminal-draft-field')), findsOneWidget);
    expect(find.byKey(const Key('terminal-toggle-keybar')), findsOneWidget);
    expect(find.byType(TerminalKeyBar), findsOneWidget);
    expect(find.byReicon(Reicons.keyboard), findsNothing);
    expect(find.byReicon(Reicons.keyboardHide), findsNothing);

    // 2. 点 ⌘ 可手动收起与重新展开快捷键栏
    await tester.tap(find.byKey(const Key('terminal-toggle-keybar')));
    await tester.pump();
    expect(find.byType(TerminalKeyBar), findsNothing);
    await tester.tap(find.byKey(const Key('terminal-toggle-keybar')));
    await tester.pump();
    expect(find.byType(TerminalKeyBar), findsOneWidget);

    // 3. 切入 PTY 直输（上方草稿框隐藏）时显示 ✎ 与键盘收起键；收起键盘回到草稿栏后快捷键栏仍保持展开且隐藏键盘键
    final termFinder = find.byType(TerminalView);
    await tester.tapAt(tester.getTopLeft(termFinder) + const Offset(40, 40));
    await tester.pump();
    keyboardInset.value = 300;
    await tester.pump();
    expect(find.byKey(const Key('terminal-draft-field')), findsNothing);
    expect(find.byKey(const Key('terminal-switch-to-draft')), findsOneWidget);
    expect(find.byReicon(Reicons.keyboardHide), findsOneWidget);

    await tester.tap(find.byReicon(Reicons.keyboardHide));
    await tester.pump();
    keyboardInset.value = 0;
    await tester.pump();
    expect(find.byKey(const Key('terminal-draft-field')), findsOneWidget);
    expect(find.byType(TerminalKeyBar), findsOneWidget);
    expect(find.byReicon(Reicons.keyboard), findsNothing);
    expect(find.byReicon(Reicons.keyboardHide), findsNothing);

    // 4. 关闭「常驻语音与草稿输入栏」后无草稿框，快捷键栏显示键盘键；点麦克风展开临时草稿框后自动隐藏键盘键
    model.settings.terminalDraftOpenByDefault = false;
    model.bind(tab);
    await tester.pump();
    expect(find.byKey(const Key('terminal-draft-field')), findsNothing);
    expect(find.byType(TerminalKeyBar), findsOneWidget);
    expect(find.byReicon(Reicons.keyboard), findsOneWidget);

    await tester.tap(find.byKey(const Key('terminal-key-voice')));
    await tester.pump();
    expect(find.byKey(const Key('terminal-draft-field')), findsOneWidget);
    expect(find.byReicon(Reicons.keyboard), findsNothing);
    expect(find.byReicon(Reicons.keyboardHide), findsNothing);

    await tester.tap(find.byKey(const Key('terminal-draft-collapse')));
    await tester.pump();
    expect(find.byKey(const Key('terminal-draft-field')), findsNothing);
    expect(find.byReicon(Reicons.keyboard), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('unlisted discussion worker subscribes without false ended state and ends on stream end', (
    tester,
  ) async {
    final rpc = _LiveRpc();
    final model = _Model(rpc)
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
    const tab = SessionTab(
      worktreeId: 'p1::w1',
      title: '猎荒者·马克',
      terminalId: 't_worker',
      agent: 'antigravity',
      unlisted: true,
    );

    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TerminalScreen(model: model, tab: tab),
      ),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));

    // 未在 model.tabs 中露出的讨论后台 worker 不应误判为已结束，且必须正常订阅终端流
    expect(find.text('会话已经结束'), findsNothing);
    expect(rpc.subscriptions, isNotEmpty);
    expect(rpc.subscriptions.last['terminal'], 't_worker');

    rpc.pushSnapshot(rpc.latestSid, cols: 45, rows: 30, text: 'working...');
    await tester.pump();
    expect(find.byType(PosseLoader), findsNothing);
    expect(find.text('会话已经结束'), findsNothing);

    // 固定后出现在 model.tabs，再取消固定移出 model.tabs 时仍保持运行态
    model.bind(
      const SessionTab(
        worktreeId: 'p1::w1',
        title: '猎荒者·马克',
        terminalId: 't_worker',
        agent: 'antigravity',
        pinned: true,
        unlisted: true,
      ),
    );
    await tester.pump();
    expect(find.text('会话已经结束'), findsNothing);

    model.tabs = const {};
    model.notifyListeners();
    await tester.pump();
    expect(find.text('会话已经结束'), findsNothing);

    // 收到流结束帧后转为已结束并提示终端已退出
    rpc._streams[rpc.latestSid]!.add({'type': 'end'});
    await tester.pump();
    await tester.pump();
    expect(find.text('会话已经结束'), findsOneWidget);
    expect(find.byType(NoticeBar), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('unlisted discussion worker transitions to ended when subscribe fails with not_found', (
    tester,
  ) async {
    final model = _Model(_RefusingRpc())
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
    const tab = SessionTab(
      worktreeId: 'p1::w1',
      title: '猎荒者·马克',
      terminalId: 't1',
      agent: 'antigravity',
      unlisted: true,
    );

    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TerminalScreen(model: model, tab: tab),
      ),
    );
    for (var i = 0; i < 5; i++) {
      await tester.pump(const Duration(milliseconds: 10));
    }

    expect(find.text('会话已经结束'), findsOneWidget);
    expect(find.byType(NoticeBar), findsOneWidget);
    expect(find.byType(PosseLoader), findsNothing);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('unlisted worker keeps unlisted flag when pinned and re-probes on new RPC after end', (
    tester,
  ) async {
    final rpc1 = _LiveRpc();
    final rpc2 = _LiveRpc();
    final model = _SwitchableModel(rpc1)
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
    SessionTab? switchedToChat;
    const tab = SessionTab(
      worktreeId: 'p1::w1',
      title: '猎荒者·马克',
      terminalId: 't_worker',
      agent: 'antigravity',
      unlisted: true,
    );

    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TerminalScreen(
          model: model,
          tab: tab,
          onOpenChat: (t) => switchedToChat = t,
        ),
      ),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    rpc1.pushSnapshot(rpc1.latestSid, cols: 45, rows: 30, text: 'live-1');
    await tester.pump();

    // 1. 固定后出现在 model.tabs（带 sessionId），切到对话页时必须保留 unlisted=true
    model.bind(
      const SessionTab(
        worktreeId: 'p1::w1',
        title: '猎荒者·马克',
        terminalId: 't_worker',
        agent: 'antigravity',
        sessionId: 'sid-1',
        pinned: true,
      ),
    );
    await tester.pump();
    tester
        .widget<IconButton>(find.widgetWithReicon(IconButton, Reicons.more))
        .onPressed!();
    await tester.pump();
    final switchRow = find.ancestor(
      of: find.byReicon(Reicons.chat),
      matching: find.byType(RowTile),
    );
    tester.widget<RowTile>(switchRow).onTap!();
    await tester.pump();
    expect(switchedToChat?.unlisted, isTrue);

    // 2. 取消固定移出 model.tabs，在旧 RPC 收到 end 标记已结束后，切到新 RPC 应放行重新订阅恢复
    model.tabs = const {};
    model.notifyListeners();
    await tester.pump();
    rpc1._streams[rpc1.latestSid]!.add({'type': 'end'});
    await tester.pump();
    await tester.pump();
    expect(find.text('会话已经结束'), findsOneWidget);

    model.switchRpc(rpc2);
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
    await tester.pump();
    expect(rpc2.subscriptions, isNotEmpty);
    expect(rpc2.subscriptions.last['terminal'], 't_worker');
    expect(find.text('会话已经结束'), findsNothing);

    await tester.pumpWidget(const SizedBox());
  });

  testWidgets(
    'newly created regular terminal subscribes even before model.tabs includes it, ends on stream end, and reattaches on desktop restart',
    (tester) async {
      final rpc = _LiveRpc();
      final model = _Model(rpc)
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
      // 模拟刚启动 opencode：worktrees 非空，但 model.tabs 尚未刷新到 t_new。
      const tab = SessionTab(
        worktreeId: 'p1::w1',
        title: 'opencode',
        terminalId: 't_new',
        agent: 'opencode',
        sessionId: 'ses_new123',
      );

      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: TerminalScreen(model: model, tab: tab),
        ),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 200));

      // 不得因 model.tabs 缓存缺失误判「会话已经结束」，且必须立刻发起 terminal.subscribe
      expect(find.text('会话已经结束'), findsNothing);
      expect(find.byType(PosseLoader), findsOneWidget);
      expect(rpc.subscriptions, isNotEmpty);
      expect(rpc.subscriptions.last['terminal'], 't_new');

      rpc.pushSnapshot(rpc.latestSid, cols: 45, rows: 30, text: 'opencode ready');
      await tester.pump();
      expect(find.byType(PosseLoader), findsNothing);
      expect(find.text('会话已经结束'), findsNothing);

      // 服务端流推 end 后立即转为已结束，不再等待 15 秒轮询
      rpc._streams[rpc.latestSid]!.add({'type': 'end'});
      await tester.pump();
      await tester.pump();
      expect(find.text('会话已经结束'), findsOneWidget);
      expect(find.byType(NoticeBar), findsOneWidget);

      // 电脑端快速重启同一终端：end 之后新一轮全量刷新确认该终端仍在运行，自动重订一次并恢复
      final subsBeforeRestart = rpc.subscriptions.length;
      model.lastWorktreesRefreshedAt = DateTime.now().add(
        const Duration(seconds: 1),
      );
      model.bind(
        const SessionTab(
          worktreeId: 'p1::w1',
          title: 'opencode',
          terminalId: 't_new',
          agent: 'opencode',
          sessionId: 'ses_new123',
          state: 'idle',
          posse: 'idle',
        ),
      );
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(rpc.subscriptions.length, greaterThan(subsBeforeRestart));
      expect(find.text('会话已经结束'), findsNothing);

      // 本地观测到已休眠（parked）时立刻判已结束并退订
      model.bind(
        const SessionTab(
          worktreeId: 'p1::w1',
          title: 'opencode',
          terminalId: 't_new',
          agent: 'opencode',
          sessionId: 'ses_new123',
          pinned: true,
          parked: true,
          posse: 'parked',
        ),
      );
      await tester.pump();
      expect(find.text('会话已经结束'), findsOneWidget);

      await tester.pumpWidget(const SizedBox());
    },
  );

  testWidgets(
    'regular terminal transitions to ended when subscribe fails with not_found and re-probes on new RPC',
    (tester) async {
      final rpc1 = _RefusingRpc();
      final rpc2 = _LiveRpc();
      final model = _SwitchableModel(rpc1)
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
      const tab = SessionTab(
        worktreeId: 'p1::w1',
        title: 'opencode',
        terminalId: 't1',
        agent: 'opencode',
      );

      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: TerminalScreen(model: model, tab: tab),
        ),
      );
      for (var i = 0; i < 5; i++) {
        await tester.pump(const Duration(milliseconds: 10));
      }

      expect(find.text('会话已经结束'), findsOneWidget);
      expect(find.byType(NoticeBar), findsOneWidget);
      expect(find.byType(PosseLoader), findsNothing);

      model.switchRpc(rpc2);
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(rpc2.subscriptions, isNotEmpty);
      expect(rpc2.subscriptions.last['terminal'], 't1');
      expect(find.text('会话已经结束'), findsNothing);

      await tester.pumpWidget(const SizedBox());
    },
  );
}

class _SwitchableModel extends PosseAppModel {
  _SwitchableModel(this._rpc)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  PhoneRpc? _rpc;

  @override
  PhoneRpc? get rpc => _rpc;

  void bind(SessionTab tab) {
    tabs = {
      tab.worktreeId: [tab],
    };
    notifyListeners();
  }

  void switchRpc(PhoneRpc? next) {
    _rpc = next;
    notifyListeners();
  }
}
