import 'dart:async';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter/scheduler.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/chat/chat.dart';
import 'package:posse_mobile/chat/context_meter.dart';
import 'package:posse_mobile/main.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
import 'package:posse_mobile/protocol/pairing.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';
import 'package:posse_mobile/workspace/models.dart';

class _StubRpc implements PhoneRpc {
  final chatFrames = StreamController<Map<String, Object?>>.broadcast();
  final tabFrames = StreamController<Map<String, Object?>>.broadcast();

  @override
  final E2eeSession session = E2eeSession(
    id: Uint8List(16),
    sendKey: Uint8List(32),
    recvKey: Uint8List(32),
    transcriptHash: Uint8List(32),
  );

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async {
    if (method == 'nativeChat.subscribe') {
      return RpcStream(method, chatFrames.stream, () async {});
    }
    if (method == 'session.tabs.subscribe') {
      return RpcStream(method, tabFrames.stream, () async {});
    }
    return RpcStream(method, const Stream.empty(), () async {});
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    if (method == 'session.context') {
      return {'known': true, 'percent': 42};
    }
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _StubModel extends PosseAppModel {
  _StubModel(this._rpc)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore()) {
    updateSettings((s) => s.openMode = 'chat');
    worktrees = const [
      WorktreeRow(
        id: 'p1::w1',
        repo: 'posse',
        name: 'main',
        path: '/tmp/posse',
        branch: 'main',
        live: 1,
        terminals: 2,
      ),
    ];
  }

  final _StubRpc _rpc;
  Duration? _lat = const Duration(milliseconds: 12);
  bool _unresponsive = false;
  bool _paired = true;
  int pollRefreshCalls = 0;

  @override
  PhoneRpc? get rpc => _paired ? _rpc : null;

  @override
  Duration? get latency => _lat;

  @override
  bool get unresponsive => _unresponsive;

  @override
  PairingOffer? get offer => _paired
      ? const PairingOffer(
          endpoint: 'ws://127.0.0.1:6790',
          endpoints: ['ws://127.0.0.1:6790'],
          publicKeyB64: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=',
          deviceToken: 'tok',
        )
      : null;

  @override
  String get connectedUrl => 'ws://127.0.0.1:6790';

  void setLatency(int ms, {bool unresponsive = false}) {
    _lat = Duration(milliseconds: ms);
    _unresponsive = unresponsive;
    latencyNotifier.value++;
  }

  void setPaired(bool paired) {
    _paired = paired;
    notifyListeners();
  }

  @override
  Future<void> refreshWorktrees({bool poll = false}) async {
    if (poll) pollRefreshCalls++;
  }

  @override
  Future<void> refreshBotChats() async {}

  @override
  Future<void> restore() async {
    restored = true;
    notifyListeners();
  }
}

void main() {
  testWidgets(
    'StatusHex and WorkingStar stop global clocks when TickerMode is disabled, backgrounded, or resting',
    (tester) async {
      addTearDown(() => setStatusClocksActive(true));
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: const TickerMode(
            enabled: true,
            child: Row(
              children: [
                StatusHex(state: AgentState.working),
                StatusHex(state: AgentState.tasks),
                StatusHex(state: AgentState.unread),
              ],
            ),
          ),
        ),
      );
      expect(statusClocksRunning, isTrue);

      // 铃铛活动窗 800ms 内持续步进，进入 1600ms 静息窗后应完全休眠不再 50ms 空跑
      final startBell = bellClockTicks;
      await tester.pump(const Duration(milliseconds: 800));
      final restStartBell = bellClockTicks;
      expect(restStartBell, greaterThan(startBell));
      await tester.pump(const Duration(milliseconds: 1500));
      expect(bellClockTicks, restStartBell);
      // 跨过 2400ms 周期起点后恢复响铃
      await tester.pump(const Duration(milliseconds: 200));
      expect(bellClockTicks, greaterThan(restStartBell));

      // 退到后台时全局时钟应立即停表，避免静音保活期间后台空转
      setStatusClocksActive(false);
      expect(statusClocksRunning, isFalse);
      setStatusClocksActive(true);
      expect(statusClocksRunning, isTrue);

      // 路由被压在底层（TickerMode=false）时不再订阅任何全局时钟
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: const TickerMode(
            enabled: false,
            child: Row(
              children: [
                StatusHex(state: AgentState.working),
                StatusHex(state: AgentState.tasks),
                StatusHex(state: AgentState.unread),
              ],
            ),
          ),
        ),
      );
      expect(statusClocksRunning, isFalse);

      await tester.pumpWidget(const SizedBox.shrink());
    },
  );

  testWidgets(
    'PosseApp root and hidden WorkspaceScreen skip rebuilds while hidden, refresh on pop, and survive PairScreen remount',
    (tester) async {
      final rpc = _StubRpc();
      final model = _StubModel(rpc);
      addTearDown(() {
        rpc.chatFrames.close();
        rpc.tabFrames.close();
      });

      final tab = const SessionTab(
        worktreeId: 'p1::w1',
        title: 'Main Chat',
        terminalId: 't1',
        agent: 'claude',
        state: 'done',
        sessionId: 's1',
        transcriptPath: '/tmp/s1.jsonl',
        posse: 'idle',
      );
      model.tabs = {
        'p1::w1': [
          tab,
          const SessionTab(
            worktreeId: 'p1::w1',
            title: 'Unread Bg',
            terminalId: 't2',
            agent: 'claude',
            state: 'done',
            sessionId: 's2',
            posse: 'unread',
          ),
        ],
      };

      await tester.pumpWidget(PosseApp(model: model));
      // 首页存在常驻未读铃铛，按定长 pump 等闪屏退场而非无界 pumpAndSettle
      await tester.pump(const Duration(seconds: 2));
      await tester.pump(const Duration(milliseconds: 500));
      expect(model.homeVisible, isTrue);

      model.onOpenSession?.call(tab);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 600));

      // 进入对话页后，被遮挡的首页未读铃铛不应启动全局时钟，且首页可见性切为 false
      expect(statusClocksRunning, isFalse);
      expect(model.homeVisible, isFalse);

      final rebuilds = <String, int>{};
      debugOnRebuildDirtyWidget = (Element e, bool builtOnce) {
        final name = e.widget.runtimeType.toString();
        rebuilds[name] = (rebuilds[name] ?? 0) + 1;
      };
      addTearDown(() => debugOnRebuildDirtyWidget = null);

      // 模拟延迟从 12ms 变为 47ms，验证局部更新真实生效且不重建根部与隐藏首页
      model.setLatency(47);
      await tester.pump();
      expect(rebuilds['PosseApp'] ?? 0, 0);
      expect(rebuilds['WorkspaceScreen'] ?? 0, 0);
      expect(rebuilds['ChatScreen'] ?? 0, 0);
      expect(find.text('47ms'), findsOneWidget);
      expect(find.text('12ms'), findsNothing);

      // 模拟无响应告警切换同样由 latencyNotifier 局部刷新
      model.setLatency(47, unresponsive: true);
      await tester.pump();
      expect(find.text('47ms'), findsNothing);
      model.setLatency(29, unresponsive: false);
      await tester.pump();
      expect(find.text('29ms'), findsOneWidget);

      // 遮挡期间后台轮询写入新会话，隐藏的首页应暂缓重建
      rebuilds.clear();
      model.tabs = {
        'p1::w1': [
          ...model.tabs['p1::w1']!,
          const SessionTab(
            worktreeId: 'p1::w1',
            title: 'Added While Hidden',
            terminalId: 't3',
            agent: 'codex',
            state: 'done',
            sessionId: 's3',
            posse: 'idle',
          ),
        ],
      };
      model.notifyListeners();
      await tester.pump();
      expect(rebuilds['PosseApp'] ?? 0, 0);
      expect(rebuilds['WorkspaceScreen'] ?? 0, 0);

      // 返回首页后立刻恢复可见、补刷遮挡期间的新会话并主动触发一次轮询刷新
      final pollsBeforePop = model.pollRefreshCalls;
      await tester.tap(find.byType(BackButton));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 600));
      expect(model.homeVisible, isTrue);
      expect(model.pollRefreshCalls, greaterThan(pollsBeforePop));
      expect(find.text('Added While Hidden'), findsOneWidget);

      // 忘掉唯一电脑回到配对页再重新配对回到新 WorkspaceScreen，homeVisible 必须恢复为 true
      model.setPaired(false);
      await tester.pump();
      expect(model.homeVisible, isFalse);
      model.setPaired(true);
      await tester.pump();
      expect(model.homeVisible, isTrue);

      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pump();
    },
  );

  testWidgets(
    'ChatScreen localizes status and streaming draft updates and preserves scroll anchor when status clears',
    (tester) async {
      final rpc = _StubRpc();
      final model = _StubModel(rpc);
      addTearDown(() {
        rpc.chatFrames.close();
        rpc.tabFrames.close();
        model.dispose();
      });

      final tab = const SessionTab(
        worktreeId: 'p1::w1',
        title: 'Work Chat',
        terminalId: 't1',
        agent: 'claude',
        state: 'working',
        sessionId: 's1',
        transcriptPath: '/tmp/s1.jsonl',
        posse: 'working',
      );

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: ChatScreen(model: model, tab: tab),
        ),
      );
      for (var i = 0; i < 10 && !rpc.chatFrames.hasListener; i++) {
        await tester.pump();
      }
      expect(rpc.chatFrames.hasListener, isTrue);

      final msgs = <Map<String, Object?>>[];
      for (var i = 0; i < 20; i++) {
        msgs.add({
          'id': 'u$i',
          'role': 'user',
          'timestamp': 1700000000000 + i * 2000,
          'source': 'claude',
          'blocks': [
            {'type': 'text', 'text': 'Question line $i\nwith extra height'},
          ],
        });
        msgs.add({
          'id': 'a$i',
          'role': 'assistant',
          'timestamp': 1700000001000 + i * 2000,
          'source': 'claude',
          'blocks': [
            {'type': 'text', 'text': 'Answer line $i\nwith extra height'},
          ],
        });
      }
      rpc.chatFrames.add({
        'type': 'snapshot',
        'hasMore': false,
        'messages': msgs,
      });
      rpc.chatFrames.add({'type': 'draft', 'text': 'chunk 0'});
      await tester.pump();
      await tester.pump();
      expect(find.text('chunk 0'), findsOneWidget);

      final rebuilds = <String, int>{};
      debugOnRebuildDirtyWidget = (Element e, bool builtOnce) {
        final name = e.widget.runtimeType.toString();
        rebuilds[name] = (rebuilds[name] ?? 0) + 1;
      };
      addTearDown(() => debugOnRebuildDirtyWidget = null);

      // 连续更新状态行与流式草稿，不应触发 ChatScreen 或历史 MessageBubble 重建
      for (var i = 1; i <= 5; i++) {
        rpc.chatFrames.add({'type': 'status', 'text': 'Thinking… (${i}s)'});
        rpc.chatFrames.add({'type': 'draft', 'append': ' chunk $i'});
        await tester.pump();
      }
      await tester.pump();

      expect(find.text('Thinking… (5s)'), findsOneWidget);
      expect(find.textContaining('chunk 5'), findsOneWidget);
      expect(rebuilds['ChatScreen'] ?? 0, 0);
      expect(rebuilds['MessageBubble'] ?? 0, 0);

      // 切为 done 后（底部仍靠 _status 展示 WorkingRow），上滑翻阅历史再清空 status，视口不应跳行
      rpc.tabFrames.add({
        'type': 'tabs',
        'tabs': [
          {
            'terminalId': 't1',
            'title': 'Work Chat',
            'agent': 'claude',
            'state': 'done',
            'sessionId': 's1',
            'transcriptPath': '/tmp/s1.jsonl',
            'posse': 'idle',
          },
        ],
      });
      rpc.chatFrames.add({'type': 'end'});
      await tester.pump();
      await tester.pump();

      await tester.drag(find.byType(ListView), const Offset(0, 360));
      await tester.pump();
      final visible = find.text('Answer line 16\nwith extra height');
      expect(visible, findsOneWidget);
      final topBefore = tester.getTopLeft(visible).dy;

      rpc.chatFrames.add({'type': 'status', 'text': ''});
      await tester.pump();
      await tester.pump();
      expect(find.byType(WorkingRow), findsNothing);
      final topAfter = tester.getTopLeft(visible).dy;
      expect((topAfter - topBefore).abs(), lessThan(2.0));

      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pump();
    },
  );

  testWidgets(
    'ContextMeter >= 90% pulses 3 cycles, settles to static ring, and re-pulses after dropping below 90%',
    (tester) async {
      final rpc = _StubRpc();
      final model = _StubModel(rpc);
      addTearDown(() {
        rpc.chatFrames.close();
        rpc.tabFrames.close();
        model.dispose();
      });

      var percent = 92;
      Future<void> mount(String state) async {
        await tester.pumpWidget(
          MaterialApp(
            theme: posseTheme(Brightness.dark),
            home: Scaffold(
              body: ContextMeter(
                tab: SessionTab(
                  worktreeId: 'p1::w1',
                  title: 'High Context',
                  terminalId: 't1',
                  agent: 'claude',
                  state: state,
                  sessionId: 's1',
                ),
                model: model,
                read: (_) async => percent,
              ),
            ),
          ),
        );
        await tester.pump();
      }

      await mount('idle');
      expect(find.text('92%'), findsOneWidget);

      // 半周期（1.6s）处应处于淡出最低点 0.55，证明确实播出了呼吸动画
      await tester.pump(const Duration(milliseconds: 1600));
      final midOpacity = tester.widget<Opacity>(find.byType(Opacity));
      expect(midOpacity.opacity, closeTo(0.55, 0.02));

      // 播完 3 个完整周期后应主动释放动画控制器与 Opacity 包装层，不再调度帧
      await tester.pumpAndSettle(const Duration(milliseconds: 400));
      expect(SchedulerBinding.instance.hasScheduledFrame, isFalse);
      expect(find.byType(Opacity), findsNothing);

      // 降到 70% 再回到 95% 时重新呼吸提醒
      percent = 70;
      await mount('working');
      expect(find.text('70%'), findsOneWidget);
      percent = 95;
      await mount('idle');
      expect(find.text('95%'), findsOneWidget);
      await tester.pump(const Duration(milliseconds: 1600));
      expect(
        tester.widget<Opacity>(find.byType(Opacity)).opacity,
        closeTo(0.55, 0.02),
      );
      await tester.pumpAndSettle(const Duration(milliseconds: 400));
      expect(SchedulerBinding.instance.hasScheduledFrame, isFalse);

      await tester.pumpWidget(const SizedBox.shrink());
    },
  );
}
