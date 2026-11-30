import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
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

Uint8List _encodeTermFrame(int op, int sid, Uint8List payload) {
  final out = Uint8List(16 + payload.length);
  out[0] = termFrameMagic;
  out[1] = termFrameVersion;
  out[2] = op;
  final data = ByteData.sublistView(out);
  data.setUint32(4, sid, Endian.little);
  out.setRange(16, out.length, payload);
  return out;
}

class _LiveRpc implements PhoneRpc {
  final binaryCtl = StreamController<Uint8List>.broadcast();
  final subscriptions = <Map<String, Object?>>[];
  final _streams = <int, StreamController<Map<String, Object?>>>{};
  var _nextSid = 1;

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
    scheduleMicrotask(() {
      if (!frames.isClosed) {
        frames.add({'type': 'subscribed', 'streamId': sid});
      }
    });
    return RpcStream('rpc-$sid', frames.stream, () async {
      await frames.close();
    });
  }

  void pushSnapshot(int sid, {required int cols, required int rows, String text = 'hello'}) {
    final meta = utf8.encode(jsonEncode({'cols': cols, 'rows': rows}));
    binaryCtl.add(_encodeTermFrame(termOpSnapshotStart, sid, Uint8List.fromList(meta)));
    binaryCtl.add(_encodeTermFrame(termOpSnapshotChunk, sid, Uint8List.fromList(utf8.encode(text))));
    binaryCtl.add(_encodeTermFrame(termOpSnapshotEnd, sid, Uint8List(0)));
  }

  void pushOutput(int sid, String text) {
    binaryCtl.add(_encodeTermFrame(termOpOutput, sid, Uint8List.fromList(utf8.encode(text))));
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async => {};

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

void main() {
  testWidgets('a terminal can open chat after Antigravity binds a session', (
    tester,
  ) async {
    final model = _Model(_RefusingRpc());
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
}
