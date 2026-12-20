import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flterm/flterm.dart' hide Key, TerminalScreen;
import 'package:flterm/flterm.dart' as flterm show TerminalScreen;
// ignore: implementation_imports
import 'package:flterm/src/rendering.dart'
    // ignore: invalid_use_of_internal_member
    show TerminalRenderBox, measureCellMetrics;
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/terminal/frames.dart';
import 'package:posse_mobile/terminal/terminal.dart';
import 'package:posse_mobile/workspace/models.dart';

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

class _MockRpc implements PhoneRpc {
  final binaryCtl = StreamController<Uint8List>.broadcast();
  final subscriptions = <Map<String, Object?>>[];
  final sendCalls = <Map<String, Object?>>[];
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
    scheduleMicrotask(() {
      if (!frames.isClosed) {
        frames.add({'type': 'subscribed', 'streamId': sid});
      }
    });
    return RpcStream('rpc-$sid', frames.stream, () async {
      unawaited(frames.close());
    });
  }

  void pushSnapshot(
    int sid, {
    required int cols,
    required int rows,
    required String text,
  }) {
    final meta = utf8.encode(jsonEncode({'cols': cols, 'rows': rows}));
    binaryCtl.add(
      _encodeTermFrame(termOpSnapshotStart, sid, Uint8List.fromList(meta)),
    );
    binaryCtl.add(
      _encodeTermFrame(
        termOpSnapshotChunk,
        sid,
        Uint8List.fromList(utf8.encode(text)),
      ),
    );
    binaryCtl.add(_encodeTermFrame(termOpSnapshotEnd, sid, Uint8List(0)));
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    if (method == 'terminal.send') {
      sendCalls.add(Map<String, Object?>.from(params));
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

class _TestModel extends PosseAppModel {
  _TestModel(this.fake)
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

void main() {
  group('pure helpers', () {
    test('shouldDeferFreshSnapshot 在滑动中或主屏翻看历史时推迟刷新', () {
      expect(
        shouldDeferFreshSnapshot(
          scrolling: true,
          atBottom: true,
          isAlternate: false,
          hasScrollback: false,
        ),
        isTrue,
      );
      expect(
        shouldDeferFreshSnapshot(
          scrolling: false,
          atBottom: false,
          isAlternate: false,
          hasScrollback: true,
        ),
        isTrue,
      );
      expect(
        shouldDeferFreshSnapshot(
          scrolling: false,
          atBottom: true,
          isAlternate: false,
          hasScrollback: true,
        ),
        isFalse,
      );
      expect(
        shouldDeferFreshSnapshot(
          scrolling: false,
          atBottom: false,
          isAlternate: true,
          hasScrollback: false,
        ),
        isFalse,
      );
    });
  });

  group('alternate screen scroll batching & pipeline dispatch', () {
    testWidgets('备用屏同批多行合并成单次写入、走 onScrollOutput 且流水线直发不阻塞', (tester) async {
      final controller = TerminalController();
      final scroll = TerminalScrollController();
      addTearDown(controller.dispose);
      addTearDown(scroll.dispose);

      final normalOutputs = <String>[];
      final scrollOutputs = <String>[];
      controller.onOutput = (b) => normalOutputs.add(utf8.decode(b));
      controller.onScrollOutput = (b) => scrollOutputs.add(utf8.decode(b));

      final theme = TerminalTheme.dark();
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: SizedBox(
              width: 360,
              height: 400,
              child: TerminalView(
                padding: EdgeInsets.zero,
                controller: controller,
                scrollController: scroll,
                theme: theme,
              ),
            ),
          ),
        ),
      );
      await tester.pump();

      // 切进备用屏并开启 SGR 鼠标跟踪（OpenCode / Codex 场景）
      controller.write(utf8.encode('\x1b[?1049h\x1b[?1000h\x1b[?1006h'));
      await tester.pump();
      expect(controller.activeScreen, flterm.TerminalScreen.alternate);

      final metrics = measureCellMetrics(
        fontSize: theme.fontSize,
        fontFamily: theme.fontFamily,
        fontFamilyFallback: theme.fontFamilyFallback,
        devicePixelRatio: tester.view.devicePixelRatio,
      );
      final ch = metrics.cellHeight;
      final start = scroll.position.pixels;

      // 1. 一次性跨 3 格行高：合并为单次回调且仅走 onScrollOutput
      scroll.jumpTo(start + ch * 3.0);
      await tester.pump();
      expect(normalOutputs, isEmpty);
      expect(scrollOutputs.length, 1);
      expect(
        RegExp(r'\x1b\[<65;\d+;\d+M').allMatches(scrollOutputs.single).length,
        3,
      );

      // 2. 紧接着继续滑 1 格：流水线立即直发，不停等远端回帧
      scroll.jumpTo(start + ch * 4.0);
      await tester.pump();
      expect(scrollOutputs.length, 2);
      expect(
        RegExp(r'\x1b\[<65;\d+;\d+M').allMatches(scrollOutputs.last).length,
        1,
      );

      // 3. 反向滑 2 格：立刻发向上滚轮（button 64）
      scroll.jumpTo(start + ch * 2.0);
      await tester.pump();
      expect(scrollOutputs.length, 3);
      expect(
        RegExp(r'\x1b\[<64;\d+;\d+M').allMatches(scrollOutputs.last).length,
        2,
      );
    });

    testWidgets('Android ClampingScrollPhysics 备用屏拖动手势与猛甩均正常产生滚轮事件', (
      tester,
    ) async {
      final controller = TerminalController();
      final scroll = TerminalScrollController();
      addTearDown(controller.dispose);
      addTearDown(scroll.dispose);

      final scrollOutputs = <String>[];
      controller.onScrollOutput = (b) => scrollOutputs.add(utf8.decode(b));

      await tester.pumpWidget(
        MaterialApp(
          theme: ThemeData(platform: TargetPlatform.android),
          home: Scaffold(
            body: SizedBox(
              width: 360,
              height: 600,
              child: TerminalView(
                padding: EdgeInsets.zero,
                controller: controller,
                scrollController: scroll,
                scrollPhysics: const AlwaysScrollableScrollPhysics(),
              ),
            ),
          ),
        ),
      );
      await tester.pump();

      controller.write(utf8.encode('\x1b[?1049h\x1b[?1000h\x1b[?1006h'));
      await tester.pump();
      expect(controller.activeScreen, flterm.TerminalScreen.alternate);

      await tester.drag(find.byType(TerminalView), const Offset(0, -120));
      await tester.pump(const Duration(milliseconds: 65));
      final totalEvents = scrollOutputs.fold<int>(
        0,
        (sum, s) =>
            sum + RegExp(r'\x1b\[<(64|65);\d+;\d+M').allMatches(s).length,
      );
      expect(totalEvents, greaterThan(0));

      scrollOutputs.clear();
      await tester.fling(find.byType(TerminalView), const Offset(0, -250), 2500);
      await tester.pump(const Duration(milliseconds: 65));
      final flingEvents = scrollOutputs.fold<int>(
        0,
        (sum, s) =>
            sum + RegExp(r'\x1b\[<(64|65);\d+;\d+M').allMatches(s).length,
      );
      expect(flingEvents, greaterThan(0));
    });
  });

  group('primary screen sub-cell smooth scroll & operator atlas path', () {
    testWidgets('主屏亚行滚动平滑平移画布、支持越界回弹、且点击链接坐标精准对齐', (tester) async {
      final controller = TerminalController();
      final scroll = TerminalScrollController();
      addTearDown(controller.dispose);
      addTearDown(scroll.dispose);

      final opened = <String>[];
      final theme = TerminalTheme.dark();
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: SizedBox(
              width: 800,
              height: 220,
              child: TerminalView(
                padding: EdgeInsets.zero,
                controller: controller,
                scrollController: scroll,
                theme: theme,
                scrollPhysics: const BouncingScrollPhysics(
                  parent: AlwaysScrollableScrollPhysics(),
                ),
                linkSettings: LinkSettings(
                  onActivate: (link) => opened.add(link.text),
                ),
              ),
            ),
          ),
        ),
      );
      await tester.pump();

      // 写入足够多的行产生回滚，并混入连续 ASCII 运算符（验证移除 ShapedRun 后正常渲染）
      final lines = [
        for (var i = 0; i < 60; i++)
          i == 6
              ? 'https://example.com/row6 --- === -> :: //'
              : 'row $i --- === ... -> != <= >=',
      ];
      controller.write(utf8.encode(lines.join('\r\n')));
      await tester.pump();

      final metrics = measureCellMetrics(
        fontSize: theme.fontSize,
        fontFamily: theme.fontFamily,
        fontFamilyFallback: theme.fontFamilyFallback,
        devicePixelRatio: tester.view.devicePixelRatio,
      );
      final ch = metrics.cellHeight;
      final renderBox =
          tester.renderObject(
                find.byWidgetPredicate(
                  (w) => w.runtimeType.toString() == 'TerminalRenderer',
                ),
              )
              // ignore: invalid_use_of_internal_member
              as TerminalRenderBox;

      // 1. 滚到第 5.5 行：targetRow == 5，画布向上平移 0.5 格
      scroll.jumpTo(ch * 5.5);
      await tester.pump();
      expect(controller.scrollbar.offset, 5);
      expect(renderBox.scrollPaintOffsetY, closeTo(-ch * 0.5, 0.05));

      // 2. 格内继续滑到第 5.75 行：不改 targetRow，仅亚像素平移
      scroll.jumpTo(ch * 5.75);
      await tester.pump();
      expect(controller.scrollbar.offset, 5);
      expect(renderBox.scrollPaintOffsetY, closeTo(-ch * 0.75, 0.05));

      // 3. 此时第 6 行（链接所在行）画在屏幕 y = (1 - 0.75) * ch .. (2 - 0.75) * ch = 0.25ch .. 1.25ch
      // 点击 y = 0.6 * ch（如果没做亚行坐标换算会落到第 0 行而非第 1 行！）
      await tester.tapAt(Offset(metrics.cellWidth * 4, ch * 0.6));
      await tester.pump();
      expect(opened, ['https://example.com/row6']);

      // 4. 顶边越界回弹：pixels = -18 → 画布向下平移 +18
      scroll.jumpTo(-18.0);
      await tester.pump();
      expect(renderBox.scrollPaintOffsetY, closeTo(18.0, 0.05));

      // 5. 亚行状态下跨补画行选中宽字符不崩溃且正常保留偏移
      controller.selectRange(
        start: const Position(row: 5, col: 0),
        end: const Position(row: 20, col: 10),
        pointTag: .screen,
      );
      scroll.jumpTo(ch * 5.5);
      await tester.pump();
      expect(renderBox.scrollPaintOffsetY, closeTo(-ch * 0.5, 0.05));

      // 6. 底部越界回弹期间来新输出，保持 overscroll 位移不归零抖动
      controller.clearSelection();
      final maxBefore = scroll.position.maxScrollExtent;
      scroll.jumpTo(maxBefore + 24.0);
      await tester.pump();
      expect(renderBox.scrollPaintOffsetY, closeTo(-24.0, 0.5));
      controller.write(utf8.encode('\r\nnew line while overscrolled'));
      await tester.pump();
      expect(renderBox.scrollPaintOffsetY, closeTo(-24.0, 0.5));
    });
  });

  group('deferred fresh snapshot on working -> idle', () {
    testWidgets('主屏翻看历史时 working -> idle 推迟重订快照，重新 working 时取消，再次 idle 回底停稳后补刷', (
      tester,
    ) async {
      final rpc = _MockRpc();
      final model = _TestModel(rpc);
      const workingTab = SessionTab(
        worktreeId: 'w',
        title: 'Claude',
        terminalId: 't1',
        agent: 'claude',
        state: 'working',
      );
      const idleTab = SessionTab(
        worktreeId: 'w',
        title: 'Claude',
        terminalId: 't1',
        agent: 'claude',
        state: 'idle',
      );
      model.bind(workingTab);

      await tester.pumpWidget(
        MaterialApp(
          home: Builder(
            builder: (context) => MediaQuery(
              data: MediaQuery.of(context).copyWith(disableAnimations: true),
              child: TerminalScreen(model: model, tab: workingTab),
            ),
          ),
        ),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 200));
      expect(rpc.subscriptions, isNotEmpty);

      // 推送带足够回滚的初始快照（CSI 3J 会挂起 60ms 防闪，需推进时钟放行布局）
      final longText = List.generate(120, (i) => 'line $i').join('\r\n');
      rpc.pushSnapshot(rpc.latestSid, cols: 45, rows: 30, text: longText);
      await tester.pump(const Duration(milliseconds: 150));
      await tester.pump();

      final view = tester.widget<TerminalView>(find.byType(TerminalView));
      final scroll = view.scrollController!;
      expect(scroll.hasClients, isTrue);
      expect(scroll.position.maxScrollExtent, greaterThan(50));

      // 向上滚离底部翻看历史
      scroll.jumpTo(0);
      await tester.pump();
      final subsBeforeIdle = rpc.subscriptions.length;

      // 1. agent 停下：因为用户正在看历史，不立即重订阅打断
      model.bind(idleTab);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 200));
      expect(rpc.subscriptions.length, subsBeforeIdle);

      // 2. 推迟期间 agent 重新开始工作：应取消待补刷，随后滚回底部也不应多发重订
      model.bind(workingTab);
      await tester.pump();
      scroll.jumpTo(scroll.position.maxScrollExtent);
      await tester.pump();
      for (var i = 1; i <= 4; i++) {
        await tester.pump(const Duration(milliseconds: 220));
      }
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(rpc.subscriptions.length, subsBeforeIdle);

      // 3. 再次翻看历史后停稳：推迟，回到底部并停稳（>800ms）后补发一次 fresh 重订阅
      scroll.jumpTo(0);
      await tester.pump();
      model.bind(idleTab);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 200));
      expect(rpc.subscriptions.length, subsBeforeIdle);

      scroll.jumpTo(scroll.position.maxScrollExtent);
      await tester.pump();
      for (var i = 1; i <= 4; i++) {
        await tester.pump(const Duration(milliseconds: 220));
      }
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(rpc.subscriptions.length, greaterThan(subsBeforeIdle));

      await tester.pumpWidget(const SizedBox());
    });
  });
}
