import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/desk/desk_page.dart';
import 'package:posse_mobile/desk/keys.dart';
import 'package:posse_mobile/desk/pip_controller.dart';
import 'package:posse_mobile/desk/pip_geometry.dart';
import 'package:posse_mobile/desk/plugin.dart';
import 'package:posse_mobile/desk/session_owner.dart';
import 'package:posse_mobile/desk/wire.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
import 'package:posse_mobile/protocol/pairing.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';

class _WarmFakeReceiver extends DeskReceiver {
  final frames = StreamController<DeskStats>.broadcast();
  final calls = <String>[];
  final inputs = <DeskWireEvent>[];
  var _nextTexId = 10;
  int? currentTexId;

  @override
  Stream<DeskStats> stats() => frames.stream;

  @override
  Future<int> start({
    String? host,
    int? port,
    String? tsHost,
    int? tsPort,
    String? relay,
    Uint8List? relayToken,
    required Uint8List keyToPhone,
    required Uint8List keyToMac,
    DeskCodec codec = DeskCodec.hevc,
    bool nack = false,
  }) async {
    calls.add('start');
    currentTexId = _nextTexId++;
    return currentTexId!;
  }

  @override
  Future<int> rekey({
    String? host,
    int? port,
    String? tsHost,
    int? tsPort,
    String? relay,
    Uint8List? relayToken,
    required Uint8List keyToPhone,
    required Uint8List keyToMac,
    DeskCodec codec = DeskCodec.hevc,
    bool nack = false,
  }) async {
    calls.add('rekey');
    currentTexId ??= _nextTexId++;
    return currentTexId!;
  }

  @override
  Future<void> pause() async {
    calls.add('pause');
  }

  @override
  Future<void> resume() async {
    calls.add('resume');
  }

  @override
  Future<void> stop() async {
    calls.add('stop');
    currentTexId = null;
  }

  @override
  Future<void> sendInput(Uint8List plain) async {
    final decoded = decodeDeskInput(plain);
    if (decoded != null) inputs.addAll(decoded);
  }
}

class _WarmFakeRpc implements PhoneRpc {
  _WarmFakeRpc({this.id = 'rpc-1', this.failResumeWithSessionEnded = false});

  final String id;
  final bool failResumeWithSessionEnded;
  final frames = StreamController<Map<String, Object?>>.broadcast();
  final calls = <(String, Map<String, Object?>)>[];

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
    calls.add((method, Map<String, Object?>.of(params)));
    if (method == 'desk.resume' && failResumeWithSessionEnded) {
      throw RpcException('session_ended', 'desktop session ended');
    }
    return RpcStream(method, frames.stream, () async {});
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    calls.add((method, Map<String, Object?>.of(params)));
    if (method == 'desk.pause') {
      return {'paused': params['paused'] == true, 'graceSec': 60};
    }
    if (method == 'desk.unsubscribe') {
      frames.add({'type': 'end', 'reason': 'unsubscribed'});
    }
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _SwappableDeskModel extends PosseAppModel {
  _SwappableDeskModel(this._rpc)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  PhoneRpc? _rpc;

  @override
  PhoneRpc? get rpc => _rpc;

  void swapRpc(PhoneRpc? next) {
    _rpc = next;
    notifyListeners();
  }

  @override
  PairingOffer? get offer => PairingOffer(
    endpoint: 'ws://127.0.0.1:6789',
    endpoints: const ['ws://127.0.0.1:6789'],
    publicKeyB64: 'warm-host-key',
    deviceToken: 'dev-tok',
  );

  @override
  String get connectedUrl => 'ws://127.0.0.1:6789';
}

Map<String, Object?> _readyFrame({
  String token = 'tok-1',
  bool resumed = false,
  bool virtualDisplay = true,
}) => {
  'type': 'ready',
  'port': 9001,
  'codec': 'hevc',
  'nonceB64': base64.encode(Uint8List(16)),
  'pause': true,
  'resumed': resumed,
  'virtualDisplay': virtualDisplay,
  'resume': {'token': token, 'graceSec': 60, 'detachGraceSec': 20},
};

Future<void> _pumpMicrotasks(WidgetTester tester, [int rounds = 6]) async {
  for (var i = 0; i < rounds; i++) {
    await tester.pump();
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
  }
}

Future<void> _flushDeskCleanup(WidgetTester tester) async {
  for (var i = 0; i < 6; i++) {
    await tester.pump(const Duration(milliseconds: 500));
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
  }
}

void _goBackground(WidgetTester tester) {
  tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
  tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
  tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.paused);
}

void _goForeground(WidgetTester tester) {
  tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
  tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
  tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
}

void main() {
  test('DeskWarmState 55s fallback timer vs resumed race', () async {
    final warm = DeskWarmState()
      ..pauseSupported = true
      ..hasFrame = true
      ..fallbackGraceOverride = const Duration(milliseconds: 40);
    addTearDown(warm.dispose);
    warm.enterLive();

    var expiredCount = 0;
    warm.enterPaused(onFallbackExpire: (_) => expiredCount++);
    expect(warm.phase, DeskSessionPhase.paused);

    // 在兜底定时器触发前回到前台：必须立刻取消，永不触发过期回调
    await Future<void>.delayed(const Duration(milliseconds: 15));
    warm.cancelFallback();
    warm.enterResuming(onSlow: () {});
    await Future<void>.delayed(const Duration(milliseconds: 60));
    expect(expiredCount, 0);
    expect(warm.phase, DeskSessionPhase.resuming);

    // 收到首个 linkAlive 认证包后即退出 resuming（即使静止画面 video=false）
    final changed = warm.noteStats(
      const DeskStats(hasFrame: true, linkAlive: true, video: false),
    );
    expect(changed, isTrue);
    expect(warm.phase, DeskSessionPhase.live);
    expect(warm.canHandoff, isTrue);

    // 若后台一直未回来，到期后触发一次兜底过期
    warm.enterPaused(onFallbackExpire: (_) => expiredCount++);
    await Future<void>.delayed(const Duration(milliseconds: 70));
    expect(expiredCount, 1);
  });

  testWidgets(
    'DeskPage warm pause/resume keeps texture and skips unsubscribe on same RPC',
    (tester) async {
      final rpc = _WarmFakeRpc();
      final receiver = _WarmFakeReceiver();
      final model = _SwappableDeskModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await _pumpMicrotasks(tester);

      rpc.frames.add(_readyFrame(token: 'tok-1'));
      await _pumpMicrotasks(tester);
      receiver.frames.add(
        const DeskStats(
          video: true,
          hasFrame: true,
          linkAlive: true,
          width: 1920,
          height: 1080,
        ),
      );
      await _pumpMicrotasks(tester);

      final initialTex = receiver.currentTexId;
      expect(initialTex, isNotNull);
      expect(find.byType(Texture), findsOneWidget);
      expect(find.text('正在连接'), findsNothing);
      receiver.calls.clear();

      // 退后台：发 desk.pause(true) + receiver.pause()，绝不发 desk.unsubscribe，保留 Texture
      _goBackground(tester);
      await _pumpMicrotasks(tester);

      expect(
        rpc.calls.any((c) => c.$1 == 'desk.pause' && c.$2['paused'] == true),
        isTrue,
      );
      expect(rpc.calls.any((c) => c.$1 == 'desk.unsubscribe'), isFalse);
      expect(receiver.calls, ['pause']);
      expect(find.byType(Texture), findsOneWidget);

      // 回前台（同 RPC）：发 desk.pause(false) + receiver.resume()，不显示连接中转圈
      _goForeground(tester);
      await _pumpMicrotasks(tester);

      expect(
        rpc.calls.any((c) => c.$1 == 'desk.pause' && c.$2['paused'] == false),
        isTrue,
      );
      expect(receiver.calls, ['pause', 'resume']);
      expect(find.byType(Texture), findsOneWidget);
      expect(find.text('正在连接'), findsNothing);

      // 仅凭首个认证包 linkAlive=true（即使静态屏幕 video=false）即可回到 live
      receiver.frames.add(
        const DeskStats(
          video: false,
          hasFrame: true,
          linkAlive: true,
          width: 1920,
          height: 1080,
        ),
      );
      await _pumpMicrotasks(tester);
      expect(find.text('正在等待画面'), findsNothing);
      expect(receiver.currentTexId, initialTex);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flushDeskCleanup(tester);
    },
  );

  testWidgets(
    'DeskPage swaps RPC via desk.resume + rekey preserving texture and falls back on session_ended',
    (tester) async {
      final rpc1 = _WarmFakeRpc(id: 'rpc-1');
      final rpc2 = _WarmFakeRpc(id: 'rpc-2');
      final rpc3 = _WarmFakeRpc(id: 'rpc-3', failResumeWithSessionEnded: true);
      final receiver = _WarmFakeReceiver();
      final model = _SwappableDeskModel(rpc1);
      addTearDown(model.dispose);
      addTearDown(rpc1.frames.close);
      addTearDown(rpc2.frames.close);
      addTearDown(rpc3.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await _pumpMicrotasks(tester);

      rpc1.frames.add(_readyFrame(token: 'tok-1'));
      await _pumpMicrotasks(tester);
      receiver.frames.add(
        const DeskStats(
          video: true,
          hasFrame: true,
          linkAlive: true,
          width: 1920,
          height: 1080,
        ),
      );
      await _pumpMicrotasks(tester);
      final initialTex = receiver.currentTexId!;
      receiver.calls.clear();

      // 后台期间切换为新 RPC（同台电脑重连或 WS→QUIC 热升级）
      _goBackground(tester);
      await _pumpMicrotasks(tester);
      model.swapRpc(rpc2);
      _goForeground(tester);
      await _pumpMicrotasks(tester);

      expect(
        rpc2.calls.any((c) => c.$1 == 'desk.resume' && c.$2['token'] == 'tok-1'),
        isTrue,
      );
      expect(rpc2.calls.any((c) => c.$1 == 'desk.subscribe'), isFalse);

      // Mac 返回 resumed=true 新 ready 帧并轮换 token -> 调用 rekey 复用纹理，不冷启也不重建虚拟屏
      rpc2.frames.add(_readyFrame(token: 'tok-2', resumed: true));
      await _pumpMicrotasks(tester);
      expect(receiver.calls.contains('rekey'), isTrue);
      expect(receiver.calls.contains('stop'), isFalse);
      expect(receiver.currentTexId, initialTex);
      expect(rpc2.calls.any((c) => c.$1 == 'desk.virtualDisplay'), isFalse);

      receiver.frames.add(
        const DeskStats(
          video: true,
          hasFrame: true,
          linkAlive: true,
          width: 1920,
          height: 1080,
        ),
      );
      await _pumpMicrotasks(tester);

      // 再次热换 RPC 且 desk.resume 返回 session_ended -> 保留冻结帧静默回退冷 desk.subscribe
      model.swapRpc(rpc3);
      await _pumpMicrotasks(tester);

      expect(
        rpc3.calls.any((c) => c.$1 == 'desk.resume' && c.$2['token'] == 'tok-2'),
        isTrue,
      );
      expect(rpc3.calls.any((c) => c.$1 == 'desk.subscribe'), isTrue);
      expect(find.byType(Texture), findsOneWidget);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flushDeskCleanup(tester);
    },
  );

  testWidgets(
    'DeskPipController warm pause/resume keeps layout/texture, releases input on inactive, and unsubscribes via pre-close hook',
    (tester) async {
      final rpc1 = _WarmFakeRpc(id: 'pip-rpc-1');
      final rpc2 = _WarmFakeRpc(id: 'pip-rpc-2');
      final receiver = _WarmFakeReceiver();
      final model = _SwappableDeskModel(rpc1);
      addTearDown(model.dispose);
      addTearDown(rpc1.frames.close);
      addTearDown(rpc2.frames.close);
      addTearDown(receiver.frames.close);

      final ctrl = DeskPipController(model);
      addTearDown(ctrl.dispose);

      unawaited(
        ctrl.open(
          initialSize: const Size(390, 844),
          receiverOverride: receiver,
        ),
      );
      await _pumpMicrotasks(tester);
      rpc1.frames.add(_readyFrame(token: 'pip-tok-1'));
      await _pumpMicrotasks(tester);
      receiver.frames.add(
        const DeskStats(
          video: true,
          hasFrame: true,
          linkAlive: true,
          width: 1600,
          height: 900,
        ),
      );
      await _pumpMicrotasks(tester);

      final texId = ctrl.textureId;
      expect(ctrl.visible, isTrue);
      expect(ctrl.up, isTrue);
      expect(texId, isNotNull);

      // 模拟贴边位置记忆
      ctrl.dockToEdge(DeskPipDockSide.right, top: 210);
      expect(ctrl.docked, isTrue);
      receiver.calls.clear();

      // inactive 必须先松开输入（发 release 包或清状态），paused 保留可见态与纹理不退订
      _goBackground(tester);
      await _pumpMicrotasks(tester);

      expect(ctrl.visible, isTrue);
      expect(ctrl.textureId, texId);
      expect(ctrl.docked, isTrue);
      expect(ctrl.dockTop, 210);
      expect(
        rpc1.calls.any((c) => c.$1 == 'desk.pause' && c.$2['paused'] == true),
        isTrue,
      );
      expect(rpc1.calls.any((c) => c.$1 == 'desk.unsubscribe'), isFalse);
      expect(receiver.calls, ['pause']);

      // 回前台（同 RPC）：发 desk.pause(false) + receiver.resume()
      _goForeground(tester);
      await _pumpMicrotasks(tester);
      expect(
        rpc1.calls.any((c) => c.$1 == 'desk.pause' && c.$2['paused'] == false),
        isTrue,
      );
      expect(receiver.calls, ['pause', 'resume']);

      receiver.frames.add(
        const DeskStats(
          video: false,
          hasFrame: true,
          linkAlive: true,
          width: 1600,
          height: 900,
        ),
      );
      await _pumpMicrotasks(tester);
      expect(ctrl.resuming, isFalse);

      // 同电脑换 RPC：走 desk.resume + rekey 保留同一 textureId 与布局
      model.swapRpc(rpc2);
      await _pumpMicrotasks(tester);
      expect(
        rpc2.calls.any(
          (c) => c.$1 == 'desk.resume' && c.$2['token'] == 'pip-tok-1',
        ),
        isTrue,
      );
      rpc2.frames.add(_readyFrame(token: 'pip-tok-2', resumed: true));
      await _pumpMicrotasks(tester);
      expect(ctrl.textureId, texId);
      expect(receiver.calls.contains('rekey'), isTrue);
      expect(receiver.calls.contains('stop'), isFalse);

      unawaited(ctrl.close());
      await _flushDeskCleanup(tester);
    },
  );
}
