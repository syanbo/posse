import 'dart:async';
import 'dart:typed_data';

import 'package:fake_async/fake_async.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_quic/posse_quic.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/chat/latency_label.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
import 'package:posse_mobile/protocol/latency.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/protocol/socket.dart';
import 'package:posse_mobile/ui/reicon.dart';

/// 只认 ping 的连接：[reply] 决定每次怎么回。
class _PingRpc implements PhoneRpc {
  _PingRpc(this.reply, {this.rttProvider});

  Future<void> Function(_PingRpc rpc, String method, Duration? timeout) reply;
  Duration? Function()? rttProvider;
  final methods = <String>[];
  final timeouts = <Duration?>[];
  var dropped = false;

  @override
  var receivedBytes = 0;
  @override
  var sentBytes = 0;
  @override
  var repliesReceived = 0;

  @override
  Duration? get transportRtt => rttProvider?.call();

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    methods.add(method);
    timeouts.add(timeout);
    await reply(this, method, timeout);
    return {};
  }

  @override
  void drop() => dropped = true;

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

LatencyMeter _meter(_PingRpc rpc) => LatencyMeter(rpc, onChange: () {});

void main() {
  test('shows the median of the last three round trips', () async {
    final delays = [0, 60, 300, 40];
    var i = 0;
    final rpc = _PingRpc(
      (_, _, _) => Future.delayed(Duration(milliseconds: delays[i++])),
    );
    final meter = _meter(rpc);
    for (var n = 0; n < delays.length; n++) {
      await meter.tick();
    }
    // 最近三次是 60、300、40：中位数 60，一次 300 的抖动不算
    final ms = meter.latency!.inMilliseconds;
    expect(ms, inInclusiveRange(55, 200));
    expect(rpc.methods.toSet(), {'runtime.ping'});
  });

  test('a ping stuck behind a large reply is not a sample', () async {
    final rpc = _PingRpc((rpc, _, _) async => rpc.receivedBytes += 1 << 20);
    final meter = _meter(rpc);
    await meter.tick();
    expect(meter.latency, isNull);
    expect(meter.unresponsive, isFalse);
  });

  test(
    'an old desktop without runtime.ping is timed with status.get',
    () async {
      final rpc = _PingRpc((_, method, _) async {
        if (method == 'runtime.ping') {
          throw RpcException('method_not_found', method);
        }
      });
      final meter = _meter(rpc);
      await meter.tick();
      await meter.tick();
      expect(rpc.methods, ['runtime.ping', 'status.get']);
      expect(meter.latency, isNotNull);
    },
  );

  test('three silent timeouts drop the connection', () async {
    final rpc = _PingRpc((_, method, _) async => throw TimeoutException(method));
    final meter = _meter(rpc);
    await meter.tick();
    expect(meter.unresponsive, isTrue);
    expect(rpc.dropped, isFalse);
    await meter.tick();
    await meter.tick();
    expect(rpc.dropped, isTrue);
  });

  test('a silent desktop is dropped after initial timeout and fast retries', () {
    fakeAsync((async) {
      // 像真的连接一样：按本次调用传入的 timeout 等满超时才抛
      final rpc = _PingRpc((_, method, timeout) async {
        await Future<void>.delayed(timeout ?? const Duration(seconds: 3));
        throw TimeoutException(method);
      });
      LatencyMeter(rpc, onChange: () {}).start();
      // 首次 3s、两次补测各 2s，共 7s 断开重连，且不空等额外间隔
      async.elapse(const Duration(seconds: 6));
      expect(rpc.dropped, isFalse);
      async.elapse(const Duration(seconds: 2));
      expect(rpc.dropped, isTrue);
      expect(rpc.methods.length, 3);
      expect(rpc.timeouts, const [
        Duration(seconds: 3),
        Duration(seconds: 2),
        Duration(seconds: 2),
      ]);
    });
  });

  test('a send that fails at once after a timeout waits for the next tick', () {
    fakeAsync((async) {
      // 后台久了回来：ping 先超时一次，之后连接已断、发送立即失败，断线通知还在事件队列里
      var first = true;
      final rpc = _PingRpc((_, method, timeout) async {
        if (first) {
          first = false;
          await Future<void>.delayed(timeout ?? const Duration(seconds: 3));
          throw TimeoutException(method);
        }
        throw StateError('closed');
      });
      LatencyMeter(rpc, onChange: () {}).start();
      async.elapse(const Duration(seconds: 3));
      // 3 秒时超时补测一次，立即失败后不再接着补测（避免微任务死循环）
      expect(rpc.methods.length, 2);
      async.elapse(const Duration(seconds: 2));
      // 5 秒定时器到点再测一次
      expect(rpc.methods.length, 3);
    });
  });

  test(
    'timeouts while other replies keep arriving are not a dead link',
    () async {
      // 慢线路上分段下大文件：ping 排在后面超时了，但视频分段的回复一直在回来
      final rpc = _PingRpc((rpc, method, _) async {
        rpc.receivedBytes += 1 << 20;
        rpc.repliesReceived++;
        throw TimeoutException(method);
      });
      final meter = _meter(rpc);
      for (var n = 0; n < 5; n++) {
        await meter.tick();
      }
      expect(meter.unresponsive, isFalse);
      expect(rpc.dropped, isFalse);
    },
  );

  test(
    'pushes alone do not keep a connection that stopped answering',
    () async {
      // 电脑那边处理请求卡住了，终端输出、标签推送照样在来：所有请求超时，要重连
      final rpc = _PingRpc((rpc, method, _) async {
        rpc.receivedBytes += 4 << 10;
        throw TimeoutException(method);
      });
      final meter = _meter(rpc);
      for (var n = 0; n < 3; n++) {
        await meter.tick();
      }
      expect(rpc.dropped, isTrue);
    },
  );

  test(
    'transport RTT takes precedence over ping samples and survives heavy traffic',
    () {
      fakeAsync((async) {
        var rtt = const Duration(milliseconds: 18);
        var changes = 0;
        final rpc = _PingRpc(
          (rpc, _, _) async => rpc.receivedBytes += 1 << 20,
          rttProvider: () => rtt,
        );
        final meter = LatencyMeter(rpc, onChange: () => changes++)..start();
        expect(meter.latency, const Duration(milliseconds: 18));
        final before = changes;
        // 微秒级波动不改变显示毫秒数时，不重复触发 UI 通知
        rtt = const Duration(milliseconds: 18, microseconds: 400);
        async.elapse(const Duration(seconds: 1));
        expect(changes, before);
        // 毫秒数变化后在 1 秒轮询内反映，且大流量期间不冻结
        rtt = const Duration(milliseconds: 46);
        async.elapse(const Duration(seconds: 1));
        expect(meter.latency, const Duration(milliseconds: 46));
        expect(changes, before + 1);
        meter.stop();
      });
    },
  );

  test('background mode slows ping cadence and pauses transport polling', () {
    fakeAsync((async) {
      var rtt = const Duration(milliseconds: 22);
      final rpc = _PingRpc((_, _, _) async {}, rttProvider: () => rtt);
      final meter = LatencyMeter(rpc, onChange: () {})..start();
      async.flushMicrotasks();
      expect(rpc.methods.length, 1);
      expect(meter.latency, const Duration(milliseconds: 22));

      meter.setForeground(false);
      rtt = const Duration(milliseconds: 90);
      // 后台 5 秒时不发 ping，也不做 1 秒传输层轮询
      async.elapse(const Duration(seconds: 5));
      expect(rpc.methods.length, 1);
      expect(meter.latency, const Duration(milliseconds: 22));
      // 满后台间隔 8 秒时发一次保活 ping，并同步读到最新传输 RTT
      async.elapse(const Duration(seconds: 3));
      expect(rpc.methods.length, 2);
      expect(meter.latency, const Duration(milliseconds: 90));

      // 切回前台立即恢复 1 秒传输层读取与 5 秒 ping
      rtt = const Duration(milliseconds: 14);
      meter.setForeground(true);
      expect(meter.latency, const Duration(milliseconds: 14));
      async.elapse(const Duration(seconds: 5));
      expect(rpc.methods.length, 3);
      meter.stop();
    });
  });

  test('resetSamples clears stale ping samples and re-measures at once', () async {
    var delayMs = 80;
    final rpc = _PingRpc(
      (_, _, _) => Future<void>.delayed(Duration(milliseconds: delayMs)),
    );
    final meter = LatencyMeter(
      rpc,
      onChange: () {},
      interval: const Duration(seconds: 30),
    )..start();
    // 攒满 3 个较慢样本
    await Future<void>.delayed(const Duration(milliseconds: 110));
    await meter.tick();
    await meter.tick();
    expect(meter.latency!.inMilliseconds, greaterThanOrEqualTo(60));

    // 切换线路后重置旧样本并立刻重测，读数立即收敛到新路径
    delayMs = 5;
    meter.resetSamples();
    expect(meter.latency, isNull);
    await Future<void>.delayed(const Duration(milliseconds: 40));
    expect(meter.latency, isNotNull);
    expect(meter.latency!.inMilliseconds, lessThan(40));
    meter.stop();
  });

  test('nudge probes early with cooldown and PhoneRpc fires onCallLag', () {
    fakeAsync((async) {
      var clock = DateTime(2026);
      final rpc = _PingRpc((_, _, _) async {});
      final meter = LatencyMeter(rpc, onChange: () {}, now: () => clock)
        ..start();
      async.flushMicrotasks();
      expect(rpc.methods.length, 1);
      meter.nudge();
      async.flushMicrotasks();
      expect(rpc.methods.length, 2);
      // 冷却期（2s）内重复 nudge 被防抖忽略
      clock = clock.add(const Duration(seconds: 1));
      meter.nudge();
      async.flushMicrotasks();
      expect(rpc.methods.length, 2);
      clock = clock.add(const Duration(seconds: 2));
      meter.nudge();
      async.flushMicrotasks();
      expect(rpc.methods.length, 3);
      meter.stop();
    });

    fakeAsync((async) {
      final (clientSock, _) = pipePair();
      final session = E2eeSession(
        recvKey: Uint8List(32),
        sendKey: Uint8List(32),
        id: Uint8List(32),
        transcriptHash: Uint8List(32),
      );
      final rpc = PhoneRpc(
        socket: clientSock,
        session: session,
        deviceToken: 'tok',
        reader: SocketReader(clientSock.events),
      );
      var lags = 0;
      rpc.onCallLag = () => lags++;
      final pending = rpc.call('repo.list', const {}, timeout: const Duration(seconds: 10));
      pending.ignore();
      async.elapse(const Duration(milliseconds: 1900));
      expect(lags, 0);
      async.elapse(const Duration(milliseconds: 200));
      expect(lags, 1);
      unawaited(rpc.close());
    });
  });

  test('stale application ping sample expires under sustained congestion', () async {
    var clock = DateTime(2026);
    var crowded = false;
    final rpc = _PingRpc((rpc, _, _) async {
      if (crowded) rpc.receivedBytes += 1 << 20;
    });
    final meter = LatencyMeter(
      rpc,
      onChange: () {},
      sampleMaxAge: const Duration(seconds: 30),
      now: () => clock,
    );
    await meter.tick();
    expect(meter.latency, isNotNull);
    crowded = true;
    clock = clock.add(const Duration(seconds: 20));
    await meter.tick();
    expect(meter.latency, isNotNull);
    clock = clock.add(const Duration(seconds: 15));
    await meter.tick();
    expect(meter.latency, isNull);
  });

  testWidgets(
    'latency label: bars and bare number, green when fast, red when silent',
    (tester) async {
      Future<ReiconView> show(
        Duration? latency, {
        bool unresponsive = false,
      }) async {
        await tester.pumpWidget(
          MaterialApp(
            theme: posseTheme(Brightness.dark),
            home: Scaffold(
              appBar: AppBar(
                title: LatencyLabel(
                  latency: latency,
                  unresponsive: unresponsive,
                ),
              ),
            ),
          ),
        );
        return tester.widget<ReiconView>(find.byType(ReiconView).last);
      }

      // 还没测到：不占位置
      await tester.pumpWidget(
        const MaterialApp(home: Scaffold(body: LatencyLabel())),
      );
      expect(find.byType(ReiconView), findsNothing);
      final fast = await show(const Duration(milliseconds: 42));
      // 带紧凑 ms 单位，读屏念全
      expect(find.text('42ms'), findsOneWidget);
      expect(find.bySemanticsLabel('和电脑的延迟 42 毫秒'), findsOneWidget);
      final c = PosseColors.of(tester.element(find.byType(LatencyLabel)));
      expect(fast.color, c.sage);
      final mid = await show(const Duration(milliseconds: 200));
      expect(mid.color, c.muted);
      final slow = await show(const Duration(milliseconds: 420));
      expect(slow.color, c.honey);
      final silent = await show(null, unresponsive: true);
      expect(silent.color, c.danger);
      final text = tester.widget<Text>(find.byType(Text).last);
      expect(text.data, '无响应');
      // 在顶栏里也不跟着标题变粗
      expect(text.style!.fontWeight, FontWeight.w400);
    },
  );

  test('signal bars drop as latency grows', () {
    ReiconData at(int ms) => latencyIcon(Duration(milliseconds: ms));
    expect(at(40), Reicons.signalFull);
    expect(at(149), Reicons.signalFull);
    expect(at(150), Reicons.signalMedium);
    expect(at(299), Reicons.signalMedium);
    expect(at(300), Reicons.signalWeak);
    expect(
      latencyIcon(null, unresponsive: true),
      Reicons.signalNone,
    );
  });

  test('shortRouteLabel condenses direct and relay cleanly', () {
    final zh = lookupAppLocalizations(const Locale('zh'));
    final en = lookupAppLocalizations(const Locale('en'));
    const direct = TailscalePeerRoute(kind: 'direct');
    const derp = TailscalePeerRoute(kind: 'derp', relay: 'tok');
    const unknown = TailscalePeerRoute();

    expect(shortRouteLabel(zh, null), isNull);
    expect(shortRouteLabel(zh, 'hquic://192.168.1.2:6789'), '直连');
    expect(shortRouteLabel(zh, 'hquic://relay.example:443?relay=abc'), '中转');
    expect(
      shortRouteLabel(zh, 'tsquic://100.64.0.2:6789', peerRoute: direct),
      '直连',
    );
    expect(
      shortRouteLabel(zh, 'tsquic://100.64.0.2:6789', peerRoute: derp),
      '中转',
    );
    expect(
      shortRouteLabel(zh, 'tsquic://100.64.0.2:6789', peerRoute: unknown),
      'Tailscale',
    );
    expect(shortRouteLabel(en, 'hquic://192.168.1.2:6789'), 'Direct');
    expect(shortRouteLabel(en, 'hquic://relay.example:443?relay=abc'), 'Relay');
  });

  testWidgets(
    'tapping LatencyLabel toggles route text in place without changing size',
    (tester) async {
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          locale: const Locale('zh'),
          home: const Scaffold(
            body: Center(
              child: LatencyLabel(
                latency: Duration(milliseconds: 18),
                route: '直连',
                gap: 0,
              ),
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();

      final sizeBefore = tester.getSize(find.byType(LatencyLabel));
      final opacitiesBefore = tester
          .widgetList<AnimatedOpacity>(find.byType(AnimatedOpacity))
          .map((w) => w.opacity)
          .toList();
      expect(opacitiesBefore, [1.0, 0.0]);

      await tester.tap(find.byType(LatencyLabel));
      await tester.pumpAndSettle();

      final sizeAfter = tester.getSize(find.byType(LatencyLabel));
      final opacitiesAfter = tester
          .widgetList<AnimatedOpacity>(find.byType(AnimatedOpacity))
          .map((w) => w.opacity)
          .toList();
      expect(opacitiesAfter, [0.0, 1.0]);
      expect(sizeAfter, sizeBefore);

      // 再次点击可提前切回延迟
      await tester.tap(find.byType(LatencyLabel));
      await tester.pumpAndSettle();
      final opacitiesBack = tester
          .widgetList<AnimatedOpacity>(find.byType(AnimatedOpacity))
          .map((w) => w.opacity)
          .toList();
      expect(opacitiesBack, [1.0, 0.0]);
      expect(tester.getSize(find.byType(LatencyLabel)), sizeBefore);

      // 再次点开线路后，等待 3 秒自动恢复回延迟数值且尺寸不变
      await tester.tap(find.byType(LatencyLabel));
      await tester.pumpAndSettle();
      expect(
        tester
            .widgetList<AnimatedOpacity>(find.byType(AnimatedOpacity))
            .map((w) => w.opacity)
            .toList(),
        [0.0, 1.0],
      );
      await tester.pump(const Duration(seconds: 3));
      await tester.pumpAndSettle();
      expect(
        tester
            .widgetList<AnimatedOpacity>(find.byType(AnimatedOpacity))
            .map((w) => w.opacity)
            .toList(),
        [1.0, 0.0],
      );
      expect(tester.getSize(find.byType(LatencyLabel)), sizeBefore);
    },
  );
}
