import 'dart:async';
import 'dart:convert';

import 'package:flutter/services.dart';
import 'package:flutter/widgets.dart';
import 'package:posse_quic/posse_quic.dart' show TailscaleUdpBridge;

import '../app_state.dart';
import '../protocol/pairing.dart';
import '../protocol/rpc.dart';
import 'direct.dart';
import 'displays.dart';
import 'events.dart';
import 'frame_rate.dart';
import 'keys.dart';
import 'pip_geometry.dart';
import 'pip_handoff.dart';
import 'plugin.dart';
import 'session_owner.dart';
import 'unlock.dart';
import 'virtual_display.dart';
import 'wire.dart';

/// 小窗锁屏解锁与密码存储状态反馈（由界面层按当前语言转成提示文案）。
enum DeskPipPasswordNotice {
  saved,
  saveFailed,
  forgotten,
  alreadyUnlocked,
  oldDesktop,
}

/// App 全局 2D 画中画桌面悬浮窗控制器（挂载在 [PosseAppModel] 上）。
/// - 跨终端、聊天、文件与首页全程保活不断流，仅在用户主动关闭、断连或切电脑时释放；
/// - 实现 [WidgetsBindingObserver]，App 退后台或锁屏时自动退订并停解码器，回前台恢复；
/// - 与全屏 [DeskPage] 共用 [deskWatchBarrier] 关闭栅栏，并通过 [DeskLiveHandoff] 零重连双向交接；
/// - 贴边收折自动降为 5fps 省电并记住停靠纵坐标，展开或交接全屏时恢复原帧率；
/// - 2D 拖拽缩放松手防抖 280ms 原地重配 Mac 虚拟屏比例。
class DeskPipController extends ChangeNotifier with WidgetsBindingObserver {
  DeskPipController(
    this.model, {
    DeskPasswordStore? passwords,
    DateTime Function()? clock,
  }) : _passwords = passwords ?? const DeskPasswordStore(),
       _clock = clock ?? DateTime.now {
    _link = DeskInputLink(
      onPacket: (packet) {
        _packets.add(packet);
        _kickSend();
      },
    );
    _moveFlusher = DeskMoveFlusher(_link);
    _lastNaturalScroll = model.settings.deskNaturalScroll;
    model.addListener(_onModelChanged);
    model.addBeforeRpcClose(_onBeforeRpcClose);
    WidgetsBinding.instance.addObserver(this);
  }

  final PosseAppModel model;

  DeskReceiver? _receiver;
  PhoneRpc? _rpc;
  RpcStream? _deskSub;
  StreamSubscription<Map<String, Object?>>? _deskFrames;
  Completer<void>? _deskEnded;
  StreamSubscription<DeskStats>? _statsSub;
  TailscaleUdpBridge? _tsBridge;
  DeskTailscaleTarget? _tsBridgeTarget;
  int _tsBridgeSessionGen = -1;
  DeskTrafficKeys? _keys;
  String? _relay;
  Uint8List? _relayToken;
  int? _readyPort;
  String? _lanHost;
  Map<String, Object?>? _lastReadyFrame;

  late final DeskInputLink _link;
  late final DeskMoveFlusher _moveFlusher;
  final _scrollCarry = DeskScrollCarry();
  var _lastNaturalScroll = true;
  final _packets = <Uint8List>[];
  var _sendTail = Future<void>.value();
  Timer? _retryTimer;
  final _virtualDebouncer = DeskVirtualDisplayDebouncer();

  var _visible = false;
  var _connecting = false;
  var _up = false;
  int? _textureId;
  String? _errorCode;
  var _displays = DeskDisplays.none;
  var _stats = const DeskStats();
  var _nack = false;
  var _passwordEvent = false;
  var _fpsChoice = false;
  var _fps120 = false;
  var _resolutionChoice = false;
  var _shieldSupported = false;
  var _shielded = false;
  var _shieldBusy = false;
  var _virtualDisplaySupported = false;
  var _moveActiveWindowSupported = false;
  var _virtualActive = false;
  var _macLocked = false;
  var _noAccess = false;
  var _passwordSaved = false;
  final DeskPasswordStore _passwords;
  final DateTime Function() _clock;
  DateTime? _warmPausedAt;
  final _unlockGate = DeskUnlockGate();
  Timer? _unlockTick;
  ({String key, String password, DateTime at, bool waitTyped})? _pendingSave;
  final _passwordNotices = StreamController<DeskPipPasswordNotice>.broadcast();
  var _disposed = false;
  var _punchAsked = false;
  var _gen = 0;

  var _interactive = true;
  DeskPoint _cursor = const DeskPoint(0.5, 0.5);
  var _cursorSyncEpoch = 0;
  DeskPipDockSide? _dockSide;
  double? _dockTop;
  Rect? _rect;
  int? _fpsBeforeDock;
  List<DeskWindow> _cachedWindows = const [];
  var _sourceCursor = 0;

  var _pausedForBackground = false;
  var _resumeVirtualAfterBackground = false;
  var _resumeInteractiveAfterBackground = true;
  var _waitingForReconnect = false;
  var _reconnectPreferVirtual = false;
  var _reconnectInteractive = true;
  String? _openedComputerKey;
  DeskReceiver? _receiverOverride;
  final DeskWarmState _warm = DeskWarmState();
  var _watchTail = Future<void>.value();

  @visibleForTesting
  DeskWarmState get warmState => _warm;

  bool get visible => _visible;
  bool get connecting => _connecting;
  bool get up => _up;
  bool get resuming => _warm.phase == DeskSessionPhase.resuming;
  bool get resumingSlow => _warm.resumingSlow;
  bool get showingFrozenFrame => _warm.showingFrozenFrame;
  int? get textureId => _textureId;
  String? get errorCode => _errorCode;
  DeskDisplays get displays => _displays;
  DeskStats get stats => _stats;
  bool get interactive => _interactive;
  DeskPoint get cursor => _cursor;
  int get cursorSyncEpoch => _cursorSyncEpoch;
  DeskPipDockSide? get dockSide => _dockSide;
  double? get dockTop => _dockTop;
  bool get docked => _dockSide != null;
  Rect? get rect => _rect;
  bool get virtualDisplaySupported => _virtualDisplaySupported;
  bool get shieldSupported => _shieldSupported;
  bool get shielded => _shielded;
  bool get shieldBusy => _shieldBusy;
  bool get macLocked => _macLocked;
  bool get passwordEvent => _passwordEvent;
  bool get passwordSaved => _passwordSaved;
  bool get canRememberPassword => _computerKey != null;
  int get sessionGen => _gen;
  bool get unlocking => _unlockGate.busy(DateTime.now());
  Stream<DeskPipPasswordNotice> get passwordNotices => _passwordNotices.stream;
  bool get virtualActive =>
      _virtualActive ||
      _displays.watchingVirtual ||
      (_displays.virtualDisplay != null &&
          _displays.window != null &&
          _displays.current == _displays.virtualDisplay!.id);

  bool get canExpandFullscreen =>
      _up &&
      _warm.canHandoff &&
      _rpc != null &&
      _deskSub != null &&
      _deskFrames != null &&
      _receiver != null &&
      _textureId != null &&
      _keys != null;

  String? get _computerKey => model.offer?.publicKeyB64;

  bool get _virtualPrimary =>
      model.settings.deskVirtualPrimary[_computerKey] ?? false;

  void _notify() {
    if (!_disposed) notifyListeners();
  }

  Future<void> _enqueue(Future<void> Function() body) {
    final run = _watchTail.then((_) async {
      if (_disposed) return;
      await body();
    });
    _watchTail = run.then((_) {}, onError: (_) {});
    return run;
  }

  Future<void> _onBeforeRpcClose(PhoneRpc closingRpc) async {
    if (!identical(closingRpc, _rpc)) return;
    if (_deskSub == null && _warm.phase == DeskSessionPhase.idle) return;
    try {
      await closingRpc.call(
        'desk.unsubscribe',
        const {},
        timeout: const Duration(milliseconds: 500),
      );
    } on Object {
      // 忽略关闭前退订失败
    }
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    switch (state) {
      case AppLifecycleState.inactive:
        // 退后台前先松开可能按住的键鼠，防止小窗切后台卡住 Mac 修饰键或左键。
        _moveFlusher.cancel();
        if (_up) _link.release();
        break;
      case AppLifecycleState.paused:
      case AppLifecycleState.hidden:
        if (_visible && !_pausedForBackground) {
          _pausedForBackground = true;
          _resumeVirtualAfterBackground = _displays.watchingVirtual;
          _resumeInteractiveAfterBackground = _interactive;
          _moveFlusher.cancel();
          if (_up) _link.release();
          unawaited(_enqueue(_pauseForBackgroundBody));
        }
        break;
      case AppLifecycleState.resumed:
        _warm.cancelFallback();
        if (_pausedForBackground) {
          _pausedForBackground = false;
          final restoreVirtual = _resumeVirtualAfterBackground;
          final restoreInteractive = _resumeInteractiveAfterBackground;
          _resumeVirtualAfterBackground = false;
          _resumeInteractiveAfterBackground = true;
          if (!model.settings.deskWatch ||
              model.disconnected ||
              model.offer == null ||
              (_openedComputerKey != null &&
                  _computerKey != _openedComputerKey)) {
            _openedComputerKey = null;
            _waitingForReconnect = false;
            unawaited(_enqueue(() => _teardownStream(keepVisibleFlag: false)));
            return;
          }
          unawaited(
            _enqueue(
              () => _resumeFromBackgroundBody(
                restoreVirtual: restoreVirtual,
                restoreInteractive: restoreInteractive,
              ),
            ),
          );
        }
        break;
      case AppLifecycleState.detached:
        break;
    }
  }

  Future<void> _pauseForBackgroundBody() async {
    if (_disposed || !_pausedForBackground) return;
    if (_warm.canWarmPause && _up && _textureId != null && _rpc != null) {
      _virtualDebouncer.reset();
      _moveFlusher.cancel();
      _link.release();
      _warmPausedAt = _clock();
      _warm.enterPaused(
        onFallbackExpire: (epoch) {
          unawaited(_enqueue(() => _expireWarmPauseBody(epoch)));
        },
      );
      final rpc = _rpc;
      if (rpc != null) {
        try {
          await rpc.call(
            'desk.pause',
            const {'paused': true},
            timeout: const Duration(milliseconds: 1500),
          );
        } on Object {
          // 断链时 Mac 侧进入 Detached 宽限
        }
      }
      final receiver = _receiver;
      if (receiver != null) {
        try {
          await receiver.pause();
        } on Object {
          // 忽略测试替身或旧平台异常
        }
      }
      _notify();
      return;
    }
    final savedRect = _rect;
    final savedDock = _dockSide;
    final savedDockTop = _dockTop;
    await _teardownStream(keepVisibleFlag: false);
    _rect = savedRect;
    _dockSide = savedDock;
    _dockTop = savedDockTop;
  }

  Future<void> _expireWarmPauseBody(int epoch) async {
    if (_disposed ||
        !_pausedForBackground ||
        _warm.phase != DeskSessionPhase.paused ||
        _warm.pauseEpoch != epoch) {
      return;
    }
    final savedRect = _rect;
    final savedDock = _dockSide;
    final savedDockTop = _dockTop;
    await _teardownStream(keepVisibleFlag: false);
    _rect = savedRect;
    _dockSide = savedDock;
    _dockTop = savedDockTop;
  }

  Future<void> _resumeFromBackgroundBody({
    required bool restoreVirtual,
    required bool restoreInteractive,
  }) async {
    _warm.cancelFallback();
    final pausedAt = _warmPausedAt;
    _warmPausedAt = null;
    if (_disposed || _pausedForBackground) return;
    if (_warm.phase != DeskSessionPhase.paused &&
        _warm.phase != DeskSessionPhase.resuming) {
      if (model.rpc == null && !model.disconnected && model.offer != null) {
        _waitingForReconnect = true;
        _reconnectPreferVirtual = restoreVirtual;
        _reconnectInteractive = restoreInteractive;
        _visible = true;
        _connecting = true;
        _up = false;
        _interactive = restoreInteractive;
        _errorCode = null;
        _notify();
        return;
      }
      if (_visible) {
        await _rebindOnCurrentRpc(
          preferVirtual: restoreVirtual,
          interactive: restoreInteractive,
        );
      } else {
        await open(
          receiverOverride: _receiverOverride,
          preferVirtual: restoreVirtual,
          interactive: restoreInteractive,
        );
      }
      return;
    }

    final pauseTimedOut =
        pausedAt != null && _clock().difference(pausedAt) >= _warm.fallbackDuration;
    _warm.enterResuming(onSlow: _notify);
    _notify();

    final activeLink = model.link;
    if (activeLink != null) {
      try {
        await activeLink.wake().timeout(const Duration(milliseconds: 2500));
      } on Object {
        // 探活超时时按当前 rpc 状态继续
      }
    }
    if (_disposed || _pausedForBackground) return;

    final currentRpc = model.rpc;
    if (currentRpc == null) {
      _waitingForReconnect = true;
      _reconnectPreferVirtual = pauseTimedOut ? restoreVirtual : false;
      _reconnectInteractive = restoreInteractive;
      _notify();
      return;
    }

    // 后台停留已超宽限期（如 iOS 挂起冻结 Timer 导致兜底未触发）：直接走重连拉流，避免卡死在过期暂停态。
    if (pauseTimedOut) {
      if (!identical(currentRpc, _rpc) && _warm.resumeToken != null) {
        await _resumeCrossConnBody(currentRpc);
        return;
      }
      await _coldFallbackKeepFrame(
        preferVirtual: restoreVirtual,
        interactive: restoreInteractive,
      );
      return;
    }

    if (identical(currentRpc, _rpc) && _deskSub != null) {
      try {
        await currentRpc.call(
          'desk.pause',
          const {'paused': false},
          timeout: const Duration(seconds: 2),
        );
        if (_disposed || _pausedForBackground) return;
        try {
          await _receiver?.resume();
        } on Object {
          // 忽略测试替身或旧平台异常
        }
        _warm.watchLinkAlive(
          onStalled: () {
            if (_disposed || _pausedForBackground) return;
            unawaited(
              _enqueue(
                () => _retargetWarmBody(
                  restoreVirtual: restoreVirtual,
                  restoreInteractive: restoreInteractive,
                ),
              ),
            );
          },
        );
        return;
      } on Object {
        if (_disposed || _pausedForBackground) return;
        final latestRpc = model.rpc;
        if (latestRpc == null) {
          _waitingForReconnect = true;
          _reconnectPreferVirtual = false;
          _reconnectInteractive = restoreInteractive;
          _notify();
          return;
        }
        if (!identical(latestRpc, _rpc) && _warm.resumeToken != null) {
          await _resumeCrossConnBody(latestRpc);
          return;
        }
        await _coldFallbackKeepFrame(
          preferVirtual: restoreVirtual,
          interactive: restoreInteractive,
        );
        return;
      }
    }

    if (_warm.resumeToken != null) {
      await _resumeCrossConnBody(currentRpc);
      return;
    }
    await _coldFallbackKeepFrame(
      preferVirtual: restoreVirtual,
      interactive: restoreInteractive,
    );
  }

  Future<int> _rekeyOrStartReceiver(
    DeskReceiver receiver, {
    required bool reuseTexture,
    String? host,
    int? port,
    String? tsHost,
    int? tsPort,
    String? relay,
    Uint8List? relayToken,
    required Uint8List keyToPhone,
    required Uint8List keyToMac,
    bool nack = false,
  }) async {
    if (reuseTexture && _textureId != null) {
      try {
        return await receiver.rekey(
          host: host,
          port: port,
          tsHost: tsHost,
          tsPort: tsPort,
          relay: relay,
          relayToken: relayToken,
          keyToPhone: keyToPhone,
          keyToMac: keyToMac,
          codec: DeskCodec.hevc,
          nack: nack,
        );
      } on MissingPluginException {
        // 降级到 start
      }
    }
    return receiver.start(
      host: host,
      port: port,
      tsHost: tsHost,
      tsPort: tsPort,
      relay: relay,
      relayToken: relayToken,
      keyToPhone: keyToPhone,
      keyToMac: keyToMac,
      codec: DeskCodec.hevc,
      nack: nack,
    );
  }

  Future<void> _resumeCrossConnBody(PhoneRpc nextRpc) async {
    if (_disposed || _pausedForBackground) return;
    final token = _warm.resumeToken;
    if (token == null || token.isEmpty) {
      await _coldFallbackKeepFrame(
        preferVirtual: _displays.watchingVirtual,
        interactive: _interactive,
      );
      return;
    }
    _warm.enterResuming(onSlow: _notify);
    _waitingForReconnect = false;
    _notify();

    final savedInput = _link.exportState();
    final gen = ++_gen;
    _rpc = nextRpc;
    final oldFrames = _deskFrames;
    final oldSub = _deskSub;
    _deskFrames = null;
    _deskSub = null;
    _deskEnded = null;
    await oldFrames?.cancel();
    await oldSub?.cancel();
    if (_disposed || gen != _gen) return;

    final hostUrls = _sameComputerUrls();
    final hosts = [for (final u in hostUrls) ?deskHostOf(u)];
    final direct = await deskDirectHostForUrl(model.connectedUrl, hosts);
    if (_disposed || gen != _gen || !identical(nextRpc, model.rpc)) return;
    _lanHost = direct;

    final RpcStream stream;
    try {
      stream = await nextRpc.subscribe('desk.resume', {
        'token': token,
        'codecs': const ['hevc'],
        'width': 1280,
        'height': 1280,
      });
    } on Object {
      if (_disposed || gen != _gen) return;
      _warm.resumeToken = null;
      await _coldFallbackKeepFrame(
        preferVirtual: _displays.watchingVirtual,
        interactive: _interactive,
      );
      return;
    }
    if (_disposed || gen != _gen) {
      await stream.cancel();
      return;
    }
    _deskSub = stream;
    final ended = _deskEnded = Completer<void>();
    void signalEnd() {
      if (!ended.isCompleted) ended.complete();
    }

    _deskFrames = stream.frames.listen(
      (frame) {
        if (frame['type'] == 'end') signalEnd();
        unawaited(
          _onFrame(
            frame,
            gen,
            nextRpc,
            preferVirtual: false,
            preservedInput: savedInput,
          ),
        );
      },
      onError: (Object error) {
        signalEnd();
        _handleStreamError(error, gen, allowSessionEndedFallback: true);
      },
      onDone: () {
        signalEnd();
        if (_disposed || gen != _gen) return;
        _moveFlusher.cancel();
        _connecting = false;
        _up = false;
        _notify();
      },
    );
  }

  /// 统一处理订阅流错误：瞬时 `closed` 在持有 `resumeToken` 与末帧时保留凭证与冻结帧等待原地续接，
  /// 不误清 `resumeToken`/`hasFrame` 造成无谓黑屏与冷重连。
  void _handleStreamError(
    Object error,
    int gen, {
    bool allowSessionEndedFallback = false,
  }) {
    if (_disposed || gen != _gen) return;
    if (allowSessionEndedFallback &&
        error is RpcException &&
        error.code == 'session_ended') {
      _warm.resumeToken = null;
      unawaited(
        _enqueue(
          () => _coldFallbackKeepFrame(
            preferVirtual: _displays.watchingVirtual,
            interactive: _interactive,
          ),
        ),
      );
      return;
    }
    if (error is RpcException && error.code == 'closed') {
      final canAwaitResume =
          !model.disconnected &&
          model.offer != null &&
          model.settings.deskWatch &&
          _textureId != null &&
          _warm.hasFrame &&
          _warm.resumeToken != null &&
          (_openedComputerKey == null || _computerKey == _openedComputerKey);
      if (canAwaitResume) {
        _moveFlusher.cancel();
        final oldFrames = _deskFrames;
        final oldSub = _deskSub;
        _deskFrames = null;
        _deskSub = null;
        _deskEnded = null;
        unawaited(oldFrames?.cancel());
        unawaited(oldSub?.cancel());
        if (_pausedForBackground) {
          // 后台期间断链：保留 resumeToken、hasFrame 与冻结帧，回前台由 _resumeFromBackgroundBody 续接。
          return;
        }
        _connecting = false;
        _errorCode = null;
        final nextRpc = model.rpc;
        if (nextRpc != null && !identical(nextRpc, _rpc)) {
          _waitingForReconnect = false;
          _warm.enterResuming(onSlow: _notify);
          _notify();
          unawaited(_enqueue(() => _resumeCrossConnBody(nextRpc)));
          return;
        }
        _waitingForReconnect = true;
        _reconnectPreferVirtual = false;
        _reconnectInteractive = _interactive;
        _warm.enterResuming(onSlow: _notify);
        _notify();
        return;
      }
    }
    _moveFlusher.cancel();
    _connecting = false;
    _up = false;
    _warm.enterFailed();
    _errorCode = 'disconnected';
    _notify();
  }

  /// 同 RPC 恢复后 UDP 未及时恢复（如切 Wi-Fi/5G）：复用现有密钥与纹理原地重选路；
  /// 若重选路后仍超时未通则自动回退重新拉流，防止永久冻结。
  Future<void> _retargetWarmBody({
    bool? restoreVirtual,
    bool? restoreInteractive,
  }) async {
    final keys = _keys;
    final port = _readyPort;
    final receiver = _receiver;
    if (_disposed ||
        _pausedForBackground ||
        !_up ||
        keys == null ||
        port == null ||
        receiver == null) {
      return;
    }
    final gen = _gen;
    final hostUrls = _sameComputerUrls();
    final hosts = [for (final u in hostUrls) ?deskHostOf(u)];
    final direct = await deskDirectHostForUrl(model.connectedUrl, hosts);
    if (_disposed || gen != _gen) return;
    _lanHost = direct;
    _punchAsked = false;
    final host = _lanHost ?? deskHostOf(model.connectedUrl);
    final tsLocalPort = _tsBridge?.localPort;
    if ((host == null || host.isEmpty) &&
        _relay == null &&
        tsLocalPort == null) {
      return;
    }
    try {
      final id = await _rekeyOrStartReceiver(
        receiver,
        reuseTexture: _textureId != null && _warm.hasFrame,
        host: host,
        port: host == null ? null : port,
        tsHost: tsLocalPort == null ? null : '127.0.0.1',
        tsPort: tsLocalPort,
        relay: _relay,
        relayToken: _relayToken,
        keyToPhone: keys.toPhone,
        keyToMac: keys.toMac,
        nack: _nack,
      );
      if (_disposed || gen != _gen) return;
      _textureId = id;
      _notify();
      _warm.watchLinkAlive(
        onStalled: () {
          if (_disposed || _pausedForBackground || gen != _gen) return;
          unawaited(
            _enqueue(
              () => _coldFallbackKeepFrame(
                preferVirtual: restoreVirtual ?? _displays.watchingVirtual,
                interactive: restoreInteractive ?? _interactive,
              ),
            ),
          );
        },
      );
    } on Object {
      // 重选路失败时回退重新拉流，避免冻结
      if (_disposed || _pausedForBackground || gen != _gen) return;
      await _coldFallbackKeepFrame(
        preferVirtual: restoreVirtual ?? _displays.watchingVirtual,
        interactive: restoreInteractive ?? _interactive,
      );
    }
  }

  /// `desk.resume` 返回 `session_ended` 后静默回退冷订阅，期间保留冻结末帧直到新首帧出图或明确失败。
  Future<void> _coldFallbackKeepFrame({
    required bool preferVirtual,
    required bool interactive,
  }) async {
    final rpc = model.rpc;
    if (_disposed || _pausedForBackground) return;
    if (rpc == null) {
      if (!model.disconnected && model.offer != null) {
        _waitingForReconnect = true;
        _reconnectPreferVirtual = preferVirtual;
        _reconnectInteractive = interactive;
        _notify();
      }
      return;
    }
    if (!_warm.hasFrame || _textureId == null) {
      await _rebindOnCurrentRpc(
        preferVirtual: preferVirtual,
        interactive: interactive,
      );
      return;
    }
    final gen = ++_gen;
    _rpc = rpc;
    _interactive = interactive;
    _warm.enterResuming(onSlow: _notify);
    final oldFrames = _deskFrames;
    final oldSub = _deskSub;
    _deskFrames = null;
    _deskSub = null;
    _deskEnded = null;
    await oldFrames?.cancel();
    await oldSub?.cancel();
    if (_disposed || gen != _gen) return;

    final hostUrls = _sameComputerUrls();
    final hosts = [for (final u in hostUrls) ?deskHostOf(u)];
    final direct = await deskDirectHostForUrl(model.connectedUrl, hosts);
    if (_disposed || gen != _gen || !identical(rpc, model.rpc)) return;
    _lanHost = direct;

    final params = deskSubscribeParams(
      model.settings,
      _computerKey,
      width: 1280,
      height: 1280,
    );
    final RpcStream stream;
    try {
      stream = await rpc.subscribe('desk.subscribe', params);
    } on Object {
      if (_disposed || gen != _gen) return;
      _warm.enterFailed();
      _connecting = false;
      _up = false;
      _errorCode = 'rpc';
      _notify();
      return;
    }
    if (_disposed || gen != _gen) {
      await stream.cancel();
      return;
    }
    _deskSub = stream;
    final ended = _deskEnded = Completer<void>();
    void signalEnd() {
      if (!ended.isCompleted) ended.complete();
    }

    _deskFrames = stream.frames.listen(
      (frame) {
        if (frame['type'] == 'end') signalEnd();
        unawaited(_onFrame(frame, gen, rpc, preferVirtual: preferVirtual));
      },
      onError: (Object error) {
        signalEnd();
        _handleStreamError(error, gen);
      },
      onDone: () {
        signalEnd();
        if (_disposed || gen != _gen) return;
        _moveFlusher.cancel();
        _connecting = false;
        _up = false;
        _notify();
      },
    );
  }

  void _onModelChanged() {
    if (!_visible && !_pausedForBackground && !_waitingForReconnect) return;
    final switchedOrOff =
        !model.settings.deskWatch ||
        model.disconnected ||
        model.offer == null ||
        (_openedComputerKey != null && _computerKey != _openedComputerKey);
    if (switchedOrOff) {
      _pausedForBackground = false;
      _waitingForReconnect = false;
      unawaited(close());
      return;
    }
    if (_pausedForBackground) return;
    final currentRpc = model.rpc;
    if (currentRpc == null) {
      // 同台电脑断链重连中：若已有冻结末帧与 resumeToken 则保住纹理进入 resuming，否则退流等重订。
      if (_visible && _rpc != null) {
        if (_warm.hasFrame && _textureId != null && _warm.resumeToken != null) {
          _waitingForReconnect = true;
          _reconnectPreferVirtual = false;
          _reconnectInteractive = _interactive;
          _warm.enterResuming(onSlow: _notify);
          _notify();
          return;
        }
        if (model.link != null) {
          _waitingForReconnect = true;
          _reconnectPreferVirtual = _displays.watchingVirtual;
          _reconnectInteractive = _interactive;
          unawaited(_pauseForReconnect());
        }
      }
      return;
    }
    // 同台电脑重连成功或 WS -> QUIC / Tailscale 热升级替换了 rpc：有 resumeToken 时原地 desk.resume + rekey。
    if (_waitingForReconnect || (_visible && _rpc != null && !identical(currentRpc, _rpc))) {
      final preferVirtual = _waitingForReconnect
          ? _reconnectPreferVirtual
          : _displays.watchingVirtual;
      final restoreInteractive = _waitingForReconnect
          ? _reconnectInteractive
          : _interactive;
      _waitingForReconnect = false;
      _reconnectPreferVirtual = false;
      _reconnectInteractive = true;
      if (_warm.hasFrame && _textureId != null && _warm.resumeToken != null) {
        unawaited(_enqueue(() => _resumeCrossConnBody(currentRpc)));
        return;
      }
      unawaited(
        _rebindOnCurrentRpc(
          preferVirtual: preferVirtual,
          interactive: restoreInteractive,
        ),
      );
    }
  }

  Future<void> _pauseForReconnect() async {
    final savedRect = _rect;
    final savedDock = _dockSide;
    final savedDockTop = _dockTop;
    final savedInteractive = _reconnectInteractive;
    await _teardownStream(keepVisibleFlag: true);
    if (!_waitingForReconnect || _disposed) return;
    _rect = savedRect;
    _dockSide = savedDock;
    _dockTop = savedDockTop;
    _interactive = savedInteractive;
    _connecting = true;
    _errorCode = null;
    _notify();
  }

  Future<void> _rebindOnCurrentRpc({
    required bool preferVirtual,
    required bool interactive,
  }) async {
    final savedRect = _rect;
    final savedDock = _dockSide;
    final savedDockTop = _dockTop;
    await _teardownStream(keepVisibleFlag: false);
    if (_disposed ||
        _pausedForBackground ||
        !model.settings.deskWatch ||
        model.disconnected ||
        model.offer == null ||
        (_openedComputerKey != null && _computerKey != _openedComputerKey)) {
      return;
    }
    _rect = savedRect;
    _dockSide = savedDock;
    _dockTop = savedDockTop;
    await open(
      receiverOverride: _receiverOverride,
      preferVirtual: preferVirtual,
      interactive: interactive,
    );
  }

  /// 更新小窗用户期望的位置/尺寸（仅手势结束时调用，避免软键盘临时避让污染持久化位置）。
  void updateRect(Rect next) {
    _rect = next;
  }

  /// 2D 拖拽缩放松手后，若当前在看虚拟屏则经 280ms 防抖原地重配 Mac 虚拟屏比例。
  void notifyResized(Rect next) {
    _rect = next;
    _schedulePipVirtualSync(next.size);
  }

  void _schedulePipVirtualSync(Size pipSize) {
    if (!_displays.watchingVirtual || !_virtualDisplaySupported || !_up) return;
    final sz = computePipVirtualDisplaySize(pipSize, hiDPI: true);
    final spec = DeskVirtualDisplaySpec(
      width: sz.width,
      height: sz.height,
      hiDPI: true,
      refreshRate: 60,
      primary: _virtualPrimary,
    );
    _virtualDebouncer.schedule(spec, (s) => unawaited(_sendVirtualDisplay(s)));
  }

  /// 同步更新触控板指针归一化坐标（高频指针滑动直接写回，不触发整树重建）。
  void setCursor(DeskPoint next) {
    _cursor = next;
  }

  void setInteractive(bool on) {
    if (_interactive == on) return;
    if (!on) {
      _moveFlusher.cancel();
      if (_up) _link.release();
    }
    _interactive = on;
    notifyListeners();
  }

  void toggleInteractive() => setInteractive(!_interactive);

  /// 贴边收折并自动切 5fps 省电保活；展开时恢复原帧率上限。
  void dockToEdge(DeskPipDockSide side, {double? top}) {
    final nextTop = top ?? _rect?.top ?? _dockTop;
    if (_dockSide == side && _dockTop == nextTop) return;
    _moveFlusher.cancel();
    if (_up) _link.release();
    _dockSide = side;
    if (nextTop != null) _dockTop = nextTop;
    if (_fpsChoice && _rpc != null && _up) {
      _applyDockedFps();
    }
    notifyListeners();
  }

  /// 更新贴边小耳朵的纵向停靠位置（仅手势结束时写回，并同步到小窗展开纵坐标）。
  void updateDockTop(double top) {
    _dockTop = top;
    final r = _rect;
    if (r != null) {
      _rect = Rect.fromLTWH(r.left, top, r.width, r.height);
    }
  }

  void _applyDockedFps() {
    final rpc = _rpc;
    if (rpc == null || !_fpsChoice || !_up) return;
    _fpsBeforeDock ??= model.settings.deskFps[_computerKey] ?? 0;
    unawaited(
      rpc
          .call('desk.fps', {'fps': 5})
          .catchError((Object _) => const <String, Object?>{}),
    );
  }

  void undock() {
    if (_dockSide == null) return;
    _dockSide = null;
    final r = _rect;
    final top = _dockTop;
    if (r != null && top != null) {
      _rect = Rect.fromLTWH(r.left, top, r.width, r.height);
    }
    if (_fpsChoice && _rpc != null && _up && _fpsBeforeDock != null) {
      final restore = _fpsBeforeDock!;
      _fpsBeforeDock = null;
      unawaited(
        _rpc!
            .call('desk.fps', {'fps': restore})
            .catchError((Object _) => const <String, Object?>{}),
      );
    }
    notifyListeners();
  }

  /// 直接启动全局 2D PiP 桌面流；若已打开则展开（从贴边恢复）。
  /// [preferVirtual] 为 true 时在连上后恢复虚拟屏（如从后台恢复），默认沿用用户当前屏幕不强切空白虚拟屏。
  Future<void> open({
    Size? initialSize,
    EdgeInsets? initialPadding,
    DeskReceiver? receiverOverride,
    bool preferVirtual = false,
    bool interactive = true,
  }) async {
    _pausedForBackground = false;
    _waitingForReconnect = false;
    if (_visible) {
      if (_dockSide != null) undock();
      return;
    }
    _openedComputerKey = _computerKey;
    final rpc = model.rpc;
    if (rpc == null) {
      _visible = true;
      _interactive = interactive;
      _errorCode = 'disconnected';
      notifyListeners();
      return;
    }
    final gen = ++_gen;
    _receiverOverride = receiverOverride;
    _visible = true;
    _connecting = true;
    _up = false;
    _errorCode = null;
    _interactive = interactive;
    _cursor = const DeskPoint(0.5, 0.5);
    _cursorSyncEpoch++;
    _displays = DeskDisplays.none;
    _stats = const DeskStats();
    _macLocked = false;
    _noAccess = false;
    _resetUnlockState();
    _shieldSupported = false;
    _shielded = false;
    _shieldBusy = false;
    _cachedWindows = const [];
    _sourceCursor = 0;
    _virtualDebouncer.reset();
    _rpc = rpc;
    _receiver = receiverOverride ?? DeskReceiver();
    _punchAsked = false;
    _fpsBeforeDock = null;
    if (initialSize != null && _rect == null) {
      _rect = defaultPipRect(
        initialSize,
        topSafe: (initialPadding?.top ?? 44) + 48,
        bottomInset: (initialPadding?.bottom ?? 0) + 64,
        leftSafe: initialPadding?.left ?? 0,
        rightSafe: initialPadding?.right ?? 0,
      );
    }
    _notify();

    // 等待上一轮全屏或小窗的退订与原生解码器停止完成，杜绝双流互踩
    await deskWatchBarrier.waitPrevious();
    if (gen != _gen || !identical(rpc, model.rpc)) return;

    if (receiverOverride == null && !deskSupported) {
      _connecting = false;
      _errorCode = 'no_plugin';
      notifyListeners();
      return;
    }

    final hostUrls = _sameComputerUrls();
    final hosts = [for (final u in hostUrls) ?deskHostOf(u)];
    final direct = await deskDirectHostForUrl(model.connectedUrl, hosts);
    if (gen != _gen || !identical(rpc, model.rpc)) return;
    _lanHost = direct;

    final params = deskSubscribeParams(
      model.settings,
      _computerKey,
      width: 1280,
      height: 1280,
    );
    final RpcStream stream;
    try {
      stream = await rpc.subscribe('desk.subscribe', params);
    } on Object {
      if (gen != _gen) return;
      _connecting = false;
      _errorCode = 'rpc';
      notifyListeners();
      return;
    }
    if (gen != _gen) {
      await stream.cancel();
      return;
    }
    _deskSub = stream;
    final ended = _deskEnded = Completer<void>();
    void signalEnd() {
      if (!ended.isCompleted) ended.complete();
    }

    _deskFrames = stream.frames.listen(
      (frame) {
        if (frame['type'] == 'end') signalEnd();
        unawaited(_onFrame(frame, gen, rpc, preferVirtual: preferVirtual));
      },
      onError: (Object error) {
        signalEnd();
        _handleStreamError(error, gen);
      },
      onDone: () {
        signalEnd();
        if (_disposed || gen != _gen) return;
        _moveFlusher.cancel();
        _connecting = false;
        _up = false;
        _notify();
      },
    );
  }

  /// 从全屏 [DeskPage] 零重连接管已运行中的桌面流。
  void adoptHandoff(
    DeskLiveHandoff handoff, {
    Size? initialSize,
    EdgeInsets? initialPadding,
  }) {
    if (!handoff.consume()) return;
    _pausedForBackground = false;
    _waitingForReconnect = false;
    _openedComputerKey = _computerKey;
    _punchAsked = false;
    final gen = ++_gen;
    _virtualDebouncer.reset();
    _retryTimer?.cancel();
    _retryTimer = null;
    _moveFlusher.cancel();
    _packets.clear();
    _cachedWindows = const [];
    _sourceCursor = 0;
    if (handoff.inputState case final inputState?) {
      _link.restoreState(inputState);
    } else {
      _link.reset();
    }

    _rpc = handoff.rpc;
    _deskSub = handoff.deskSub;
    _deskFrames = handoff.deskFrames;
    _receiver = handoff.receiver;
    _textureId = handoff.textureId;
    _keys = handoff.keys;
    _displays = handoff.displays;
    _stats = handoff.stats;
    _tsBridge = handoff.tsBridge;
    _tsBridgeTarget = handoff.tsBridgeTarget;
    _tsBridgeSessionGen = handoff.tsBridgeSessionGen;
    _relay = handoff.relay;
    _relayToken = handoff.relayToken;
    _readyPort = handoff.readyPort;
    _lanHost = handoff.lanHost;
    _lastReadyFrame = handoff.lastReadyFrame;
    _nack = handoff.nack;
    _passwordEvent = handoff.passwordEvent;
    _fpsChoice = handoff.fpsChoice;
    _fps120 = handoff.fps120;
    _resolutionChoice = handoff.resolutionChoice;
    _shieldSupported = handoff.shieldSupported;
    _shielded = handoff.shielded;
    _shieldBusy = false;
    _virtualDisplaySupported = handoff.virtualDisplaySupported;
    _moveActiveWindowSupported = handoff.moveActiveWindowSupported;
    _virtualActive =
        handoff.virtualActive ||
        handoff.displays.watchingVirtual ||
        handoff.displays.virtualDisplay != null;
    _macLocked = handoff.macLocked;
    _noAccess = handoff.noAccess;
    _resetUnlockState();
    _warm
      ..pauseSupported = handoff.pauseSupported
      ..resumeToken = handoff.resumeToken
      ..pauseGraceSec = handoff.pauseGraceSec
      ..detachGraceSec = handoff.detachGraceSec
      ..hasFrame = handoff.hasFrame || handoff.stats.hasFrame || handoff.stats.video
      ..linkAlive = handoff.linkAlive || handoff.stats.linkAlive || handoff.stats.video
      ..openedComputerKey = handoff.openedComputerKey ?? _computerKey
      ..enterLive();

    _visible = true;
    _connecting = false;
    _up = true;
    _errorCode = null;
    _dockSide = null;
    _interactive = true;
    _cursor = handoff.cursor ?? const DeskPoint(0.5, 0.5);
    _cursorSyncEpoch++;
    _fpsBeforeDock = null;
    if (initialSize != null && _rect == null) {
      _rect = defaultPipRect(
        initialSize,
        topSafe: (initialPadding?.top ?? 44) + 48,
        bottomInset: (initialPadding?.bottom ?? 0) + 64,
        leftSafe: initialPadding?.left ?? 0,
        rightSafe: initialPadding?.right ?? 0,
      );
    }

    final ended = _deskEnded = Completer<void>();
    void signalEnd() {
      if (!ended.isCompleted) ended.complete();
    }

    if (handoff.deskEnded != null) {
      unawaited(
        handoff.deskEnded!.then(
          (_) => signalEnd(),
          onError: (_) => signalEnd(),
        ),
      );
    }

    final rpc = handoff.rpc;
    _deskFrames!.onData((frame) {
      if (frame['type'] == 'end') signalEnd();
      unawaited(_onFrame(frame, gen, rpc));
    });
    _deskFrames!.onError((Object error) {
      signalEnd();
      _handleStreamError(error, gen);
    });
    _deskFrames!.onDone(() {
      signalEnd();
      if (_disposed || gen != _gen) return;
      _moveFlusher.cancel();
      _up = false;
      _notify();
    });
    unawaited(_statsSub?.cancel());
    _statsSub = _receiver!.stats().listen(_onStats);
    if (_link.needsRetry) {
      _link.retransmit();
    }
    if (_macLocked) {
      unawaited(_checkSaved(gen));
    }
    _notify();

    // 仅在当前正观看虚拟屏时按小窗 2D 比例重配，避免用户切看物理屏/单窗口后缩为小窗被强行劫持回虚拟屏。
    if (_displays.watchingVirtual &&
        _virtualDisplaySupported &&
        _rect != null) {
      _schedulePipVirtualSync(_rect!.size);
    }
  }

  /// 零重连交接给全屏 [DeskPage]；交接后 PiP 自动隐藏且不释放底层采集流。
  DeskLiveHandoff? takeHandoff() {
    if (!canExpandFullscreen) return null;
    if (_dockSide != null) {
      undock();
    }
    _pausedForBackground = false;
    _gen++;
    _virtualDebouncer.reset();
    _retryTimer?.cancel();
    _retryTimer = null;
    _moveFlusher.cancel();
    // 交接前松开可能按住的键鼠并导出输入序号状态，确保同一条订阅流交接后 Mac InputOrder 不丢必达事件。
    _link.release();
    final inputState = _link.exportState();
    _packets.clear();
    _link.reset();
    unawaited(_statsSub?.cancel());
    _statsSub = null;

    final handoff = DeskLiveHandoff(
      rpc: _rpc!,
      deskSub: _deskSub!,
      deskFrames: _deskFrames!,
      deskEnded: _deskEnded?.future,
      receiver: _receiver!,
      textureId: _textureId!,
      keys: _keys!,
      displays: _displays,
      stats: _stats,
      nack: _nack,
      passwordEvent: _passwordEvent,
      fpsChoice: _fpsChoice,
      fps120: _fps120,
      resolutionChoice: _resolutionChoice,
      shieldSupported: _shieldSupported,
      shielded: _shielded,
      virtualDisplaySupported: _virtualDisplaySupported,
      moveActiveWindowSupported: _moveActiveWindowSupported,
      virtualActive: _virtualActive,
      macLocked: _macLocked,
      noAccess: _noAccess,
      cursor: _cursor,
      inputState: inputState,
      tsBridge: _tsBridge,
      tsBridgeTarget: _tsBridgeTarget,
      tsBridgeSessionGen: _tsBridgeSessionGen,
      relay: _relay,
      relayToken: _relayToken,
      readyPort: _readyPort,
      lanHost: _lanHost,
      lastReadyFrame: _lastReadyFrame,
      pauseSupported: _warm.pauseSupported,
      resumeToken: _warm.resumeToken,
      pauseGraceSec: _warm.pauseGraceSec,
      detachGraceSec: _warm.detachGraceSec,
      hasFrame: _warm.hasFrame,
      linkAlive: _warm.linkAlive,
      openedComputerKey: _warm.openedComputerKey ?? _openedComputerKey ?? _computerKey,
    );
    _warm.cancelTimers();

    _rpc = null;
    _deskSub = null;
    _deskFrames = null;
    _deskEnded = null;
    _receiver = null;
    _textureId = null;
    _keys = null;
    _tsBridge = null;
    _tsBridgeTarget = null;
    _tsBridgeSessionGen = -1;
    _cachedWindows = const [];
    _sourceCursor = 0;
    _macLocked = false;
    _noAccess = false;
    _resetUnlockState();
    _shieldSupported = false;
    _shielded = false;
    _shieldBusy = false;
    _visible = false;
    _connecting = false;
    _up = false;
    _dockSide = null;
    _interactive = true;
    _notify();
    return handoff;
  }

  /// 关闭小窗并完整清理订阅、虚拟屏与原生解码器，写入共享关闭栅栏保证后续流不互踩。
  Future<void> close() async {
    _pausedForBackground = false;
    _resumeVirtualAfterBackground = false;
    _waitingForReconnect = false;
    _reconnectPreferVirtual = false;
    _openedComputerKey = null;
    await _teardownStream(keepVisibleFlag: false);
  }

  Future<void> _teardownStream({
    required bool keepVisibleFlag,
    String? errorCode,
  }) async {
    _gen++;
    _warmPausedAt = null;
    _warm.reset();
    _virtualDebouncer.reset();
    _retryTimer?.cancel();
    _retryTimer = null;
    _moveFlusher.cancel();
    _packets.clear();
    _link.reset();

    final frames = _deskFrames;
    final sub = _deskSub;
    final ended = _deskEnded;
    final rpc = _rpc;
    final receiver = _receiver;
    final statsSub = _statsSub;
    final bridge = _tsBridge;
    final hadStream =
        frames != null || sub != null || receiver != null || bridge != null;

    _deskFrames = null;
    _deskSub = null;
    _deskEnded = null;
    _rpc = null;
    _receiver = null;
    _statsSub = null;
    _tsBridge = null;
    _tsBridgeTarget = null;
    _tsBridgeSessionGen = -1;
    _keys = null;
    _textureId = null;
    _cachedWindows = const [];
    _sourceCursor = 0;
    _macLocked = false;
    _noAccess = false;
    _resetUnlockState();
    _shieldSupported = false;
    _shielded = false;
    _shieldBusy = false;
    if (!keepVisibleFlag) _visible = false;
    _connecting = false;
    _up = false;
    _errorCode = errorCode;
    _dockSide = null;
    _dockTop = null;
    _interactive = true;
    _cursor = const DeskPoint(0.5, 0.5);
    _cursorSyncEpoch++;
    _virtualActive = false;
    _fpsBeforeDock = null;
    _punchAsked = false;
    _notify();

    if (!hadStream) return;
    final done = Completer<void>();
    final prev = deskWatchBarrier.register(done.future);
    try {
      await prev.catchError((Object _) {});
      await statsSub?.cancel();
      if (rpc != null) {
        try {
          await rpc.call(
            'desk.unsubscribe',
            const {},
            timeout: const Duration(seconds: 2),
          );
          // 等 Mac 采集子进程释放 viewer 并回发 end，避免紧随其后的新 subscribe 报 busy。
          if (ended != null) {
            await ended.future.timeout(const Duration(seconds: 2));
          }
        } on Object {
          // 忽略断连或对端超时时的退订错误
        }
      }
      await frames?.cancel();
      await sub?.cancel();
      if (receiver != null) {
        try {
          await receiver.stop();
        } on Object {
          // 忽略停止异常
        }
      }
      bridge?.close();
    } finally {
      deskWatchBarrier.clear(done.future);
      if (!done.isCompleted) done.complete();
    }
  }

  void _resetUnlockState() {
    _passwordSaved = false;
    _unlockGate.clear();
    _unlockTick?.cancel();
    _unlockTick = null;
    _pendingSave = null;
  }

  void _emitPasswordNotice(DeskPipPasswordNotice notice) {
    if (!_disposed && !_passwordNotices.isClosed) {
      _passwordNotices.add(notice);
    }
  }

  Future<void> _checkSaved(int gen) async {
    final key = _computerKey;
    final saved = key != null && await _passwords.has(key);
    if (_disposed || gen != _gen) return;
    if (saved != _passwordSaved) {
      _passwordSaved = saved;
      _notify();
    }
  }

  /// 旧电脑不认密码事件时不发，避免解锁瞬间把明文打进最前面的 App。
  bool canSendPassword() {
    if (!_up || _disposed) return false;
    if (_unlockGate.busy(DateTime.now())) return false;
    if (_passwordEvent) return true;
    _emitPasswordNotice(DeskPipPasswordNotice.oldDesktop);
    return false;
  }

  /// 向锁屏中的远程 Mac 发送登录密码（带防连点冷却）。
  bool sendPassword(String password) {
    if (!_up || _disposed || !_passwordEvent) return false;
    if (!_macLocked) {
      _emitPasswordNotice(DeskPipPasswordNotice.alreadyUnlocked);
      return false;
    }
    if (_unlockGate.busy(DateTime.now())) return false;
    if (!_link.password(password)) return false;
    _unlockGate.sent(DateTime.now());
    _unlockTick?.cancel();
    _unlockTick = Timer(DeskUnlockGate.wait, () {
      _unlockTick = null;
      _notify();
    });
    _notify();
    return true;
  }

  /// 用本机钥匙串里记住的登录密码一键解锁电脑。
  Future<bool> unlockWithSavedPassword() async {
    if (!canSendPassword()) return false;
    final key = _computerKey;
    if (key == null) return false;
    final gen = _gen;
    final password = await _passwords.read(key);
    if (_disposed || gen != _gen || !_up) return false;
    if (password == null) {
      await _checkSaved(gen);
      return false;
    }
    return sendPassword(password);
  }

  /// 处理密码输入底栏返回的结果（忘掉已存密码，或发送密码并按选择记住/清除）。
  /// [sessionGen] 用于丢弃弹窗期间已关窗、重连或切电脑后迟到的旧结果。
  Future<void> submitPasswordAnswer(
    MacPasswordAnswer answer, {
    int? sessionGen,
  }) async {
    if (_disposed || (sessionGen != null && sessionGen != _gen)) return;
    final key = _computerKey;
    final gen = _gen;
    final password = answer.password;
    if (password == null) {
      if (key == null) return;
      await _passwords.forget(key);
      if (_disposed || gen != _gen) return;
      _passwordSaved = false;
      _notify();
      _emitPasswordNotice(DeskPipPasswordNotice.forgotten);
      return;
    }
    final sent = sendPassword(password);
    if (key == null) return;
    if (answer.remember) {
      if (!sent) return;
      _pendingSave = (
        key: key,
        password: password,
        at: DateTime.now(),
        waitTyped: true,
      );
    } else if (_passwordSaved) {
      await _passwords.forget(key);
      if (_disposed || gen != _gen) return;
      _passwordSaved = false;
      _notify();
    }
  }

  Future<void> _savePending(int gen) async {
    final pending = _pendingSave;
    _pendingSave = null;
    if (pending == null ||
        !deskSaveOnUnlock(
          sentAt: pending.at,
          now: DateTime.now(),
          waitTyped: pending.waitTyped,
        )) {
      return;
    }
    final ok = await _passwords.save(pending.key, pending.password);
    if (_disposed || gen != _gen) return;
    _passwordSaved = ok;
    _notify();
    _emitPasswordNotice(
      ok ? DeskPipPasswordNotice.saved : DeskPipPasswordNotice.saveFailed,
    );
  }

  /// 开启或关闭远程电脑的实体屏隐私保护，返回电脑端确认后的实际保护状态。
  Future<bool> setShield(bool on) async {
    final rpc = _rpc;
    if (rpc == null || !_up || !_shieldSupported) {
      throw const PhoneError(PhoneError.notConnected);
    }
    if (_shieldBusy) return _shielded;
    final gen = _gen;
    _shieldBusy = true;
    _notify();
    try {
      final result = await rpc.call('desk.shield', {'on': on});
      final actual = result['shielded'] == true;
      if (!_disposed && gen == _gen) {
        _shielded = actual;
      }
      return actual;
    } finally {
      _shieldBusy = false;
      _notify();
    }
  }

  /// 在「虚拟屏 ↔ 物理屏 ↔ 前台可见窗口」之间快速切换小窗画面源。
  Future<void> cycleSource() async {
    final rpc = _rpc;
    final gen = _gen;
    if (_disposed || rpc == null || !_up) return;
    if (_cachedWindows.isEmpty && _displays.list.isNotEmpty) {
      try {
        final raw = await rpc.call('desk.windows', const {});
        if (_disposed || gen != _gen || !identical(rpc, _rpc) || !_up) return;
        _cachedWindows = DeskWindow.parseList(raw);
      } on Object {
        if (_disposed || gen != _gen || !identical(rpc, _rpc) || !_up) return;
        _cachedWindows = const [];
      }
    }
    final candidates = <({String kind, int id})>[
      if (_virtualDisplaySupported) (kind: 'virtual', id: 0),
      for (final d in _displays.list)
        if (!d.isVirtual) (kind: 'display', id: d.id),
      for (final w in _cachedWindows.take(3)) (kind: 'window', id: w.id),
    ];
    if (candidates.isEmpty) return;
    _sourceCursor = (_sourceCursor + 1) % candidates.length;
    final next = candidates[_sourceCursor];
    try {
      if (next.kind == 'virtual') {
        final existingVirt = _displays.virtualDisplay;
        if (existingVirt != null) {
          await rpc.call('desk.display', {'id': existingVirt.id});
        } else {
          final size = _rect?.size ?? const Size(200, 240);
          final sz = computePipVirtualDisplaySize(size, hiDPI: true);
          await _sendVirtualDisplay(
            DeskVirtualDisplaySpec(
              width: sz.width,
              height: sz.height,
              hiDPI: true,
              refreshRate: 60,
              primary: _virtualPrimary,
            ),
          );
        }
      } else if (next.kind == 'display') {
        await rpc.call('desk.display', {'id': next.id});
      } else {
        await rpc.call('desk.window', {'id': next.id});
      }
    } on Object {
      // 忽略单次切源失败
    }
  }

  /// 触控板态下将 [DeskGestures] 产出的手势事件编成 UDP 输入包发往远程 Mac。
  void sendDeskEvent(DeskEvent event, double fitHeight) {
    if (!_interactive || !_up) return;
    switch (event) {
      case DeskTapEvent(:final at, :final clicks):
        final x = deskAxis(at.x.clamp(0.0, 1.0));
        final y = deskAxis(at.y.clamp(0.0, 1.0));
        _link.batch(() {
          _link.buttonDown(deskButtonLeft, clicks, x, y);
          _link.buttonUp(deskButtonLeft, clicks, x, y);
        });
      case DeskRightClickEvent(:final at):
        final x = deskAxis(at.x.clamp(0.0, 1.0));
        final y = deskAxis(at.y.clamp(0.0, 1.0));
        _link.batch(() {
          _link.buttonDown(deskButtonRight, 1, x, y);
          _link.buttonUp(deskButtonRight, 1, x, y);
        });
      case DeskDragEvent(:final phase, :final at):
        final x = deskAxis(at.x.clamp(0.0, 1.0));
        final y = deskAxis(at.y.clamp(0.0, 1.0));
        switch (phase) {
          case DeskDragPhase.down:
            _link.buttonDown(deskButtonLeft, 1, x, y);
          case DeskDragPhase.move:
            _link.move(x, y);
            _moveFlusher.schedule();
          case DeskDragPhase.up:
            _link.buttonUp(deskButtonLeft, 1, x, y);
        }
      case DeskPointEvent(:final at):
        _link.move(
          deskAxis(at.x.clamp(0.0, 1.0)),
          deskAxis(at.y.clamp(0.0, 1.0)),
        );
        _moveFlusher.schedule();
      case DeskScrollEvent(:final dx, :final dy):
        if (fitHeight <= 0) return;
        final natural = model.settings.deskNaturalScroll;
        if (natural != _lastNaturalScroll) {
          _lastNaturalScroll = natural;
          _scrollCarry.reset();
        }
        final (ux, uy) = deskScrollUnits(dx, dy, fitHeight, natural: natural);
        final (sx, sy) = _scrollCarry.take(ux, uy);
        if (sx != 0 || sy != 0) _link.scroll(sx, sy);
      case DeskKeyEvent():
      case DeskTextEvent():
        break;
    }
  }

  Future<void> _sendVirtualDisplay(DeskVirtualDisplaySpec spec) async {
    final rpc = _rpc;
    final gen = _gen;
    if (_disposed || rpc == null || !_up || !_virtualDisplaySupported) return;
    try {
      await rpc.call('desk.virtualDisplay', spec.toJson());
      if (_disposed || gen != _gen || !identical(rpc, _rpc)) return;
      _virtualDebouncer.markApplied(spec);
      _virtualActive = !spec.isDestroy;
      _notify();
    } on Object {
      // 忽略弱网或旧主机报错
    }
  }

  Future<void> _onFrame(
    Map<String, Object?> frame,
    int gen,
    PhoneRpc rpc, {
    bool preferVirtual = false,
    DeskInputLinkState? preservedInput,
  }) async {
    if (_disposed || gen != _gen) return;
    switch (frame['type']) {
      case 'ready':
        await _onReady(
          frame,
          gen,
          rpc,
          preferVirtual: preferVirtual,
          preservedInput: preservedInput,
        );
      case 'state':
        switch (frame['state']) {
          case 'shielded':
            _shielded = true;
            _notify();
          case 'unshielded':
            _shielded = false;
            _notify();
          case 'locked':
            _macLocked = true;
            _notify();
            unawaited(_checkSaved(gen));
          case 'unlocked':
            _unlockGate.clear();
            _unlockTick?.cancel();
            _unlockTick = null;
            _macLocked = false;
            _notify();
            unawaited(_savePending(gen));
          case 'password_typed':
            final pending = _pendingSave;
            if (pending != null) {
              _pendingSave = (
                key: pending.key,
                password: pending.password,
                at: pending.at,
                waitTyped: false,
              );
            }
          case 'no_accessibility':
            _noAccess = true;
            _notify();
          case 'accessibility':
            _noAccess = false;
            _notify();
        }
      case 'displays':
        _displays = DeskDisplays.parse(frame);
        if (_displays.gone) {
          _cachedWindows = const [];
          _sourceCursor = 0;
        }
        _virtualActive = _displays.virtualDisplay != null;
        _notify();
      case 'end':
        final reason = frame['reason'] is String
            ? frame['reason']! as String
            : 'ended';
        if (reason == 'migrated') return;
        _moveFlusher.cancel();
        _warm.reset();
        _connecting = false;
        _up = false;
        _errorCode = reason;
        _notify();
    }
  }

  Future<void> _onReady(
    Map<String, Object?> frame,
    int gen,
    PhoneRpc rpc, {
    bool preferVirtual = false,
    DeskInputLinkState? preservedInput,
  }) async {
    final port = frame['port'] is num ? (frame['port']! as num).toInt() : null;
    final codec = frame['codec'];
    final nonceB64 = frame['nonceB64'];
    if (port == null ||
        port < 1 ||
        port > 65535 ||
        codec != 'hevc' ||
        nonceB64 is! String) {
      await _teardownStream(keepVisibleFlag: true, errorCode: 'capture_failed');
      return;
    }
    final Uint8List nonce;
    try {
      nonce = base64.decode(nonceB64);
    } on Object {
      await _teardownStream(keepVisibleFlag: true, errorCode: 'capture_failed');
      return;
    }
    final keys = deriveDeskKeys(
      recvKey: rpc.session.recvKey,
      sendKey: rpc.session.sendKey,
      nonce: nonce,
    );
    _keys = keys;
    _readyPort = port;
    _lastReadyFrame = Map<String, Object?>.of(frame);
    _nack = frame['nack'] == true;
    _passwordEvent = frame['password'] == true;
    _fpsChoice = frame['fps'] == true;
    _fps120 = frame['fps120'] == true;
    _resolutionChoice = frame['resolution'] == true;
    _shieldSupported = frame['shield'] == true;
    _shielded = frame['shielded'] == true;
    _virtualDisplaySupported = frame['virtualDisplay'] == true;
    _moveActiveWindowSupported = frame['moveActiveWindow'] == true;
    _warm.applyReadyFrame(frame, computerKey: _computerKey);
    final isResumed = frame['resumed'] == true;
    final reuseTexture = _textureId != null && (_warm.hasFrame || isResumed);

    final relay = frame['relay'];
    final relayTokenB64 = frame['relayTokenB64'];
    _relay = relay is String && relay.isNotEmpty ? relay : null;
    _relayToken = null;
    if (_relay != null && relayTokenB64 is String) {
      try {
        final decoded = base64.decode(relayTokenB64);
        if (decoded.length == 16) {
          _relayToken = decoded;
        } else {
          _relay = null;
        }
      } on Object {
        _relay = null;
      }
    } else {
      _relay = null;
    }

    int? tsLocalPort;
    final tsTarget = resolveDeskTailscaleTarget(
      readyFrame: frame,
      connectedUrl: model.connectedUrl,
      otherUrls: _sameComputerUrls(),
      tailscaleRunning: model.tailscale.isRunning,
    );
    if (tsTarget != null) {
      var skipDerp = false;
      if (_relay != null && _relayToken != null) {
        try {
          final route = await model.tailscale.peerRoute(tsTarget.host);
          if (_disposed || gen != _gen) return;
          if (route.isDerp) skipDerp = true;
        } on Object {
          // 探测失败继续尝试直连桥
        }
      }
      if (!skipDerp) {
        try {
          final tsGen = model.tailscale.sessionGen;
          final bridge = await model.tailscale.openUdpBridge(
            tsTarget.host,
            tsTarget.port,
          );
          if (_disposed || gen != _gen) {
            bridge.close();
            return;
          }
          _tsBridge = bridge;
          _tsBridgeTarget = tsTarget;
          _tsBridgeSessionGen = tsGen;
          tsLocalPort = bridge.localPort;
        } on Object {
          // 无法建 Tailscale 桥时回退直连或中转
        }
      }
    }

    final host = _lanHost ?? deskHostOf(model.connectedUrl);
    if ((host == null || host.isEmpty) &&
        _relay == null &&
        tsLocalPort == null) {
      await _teardownStream(keepVisibleFlag: true, errorCode: 'no_route');
      return;
    }

    try {
      final receiver = _receiver!;
      final id = await _rekeyOrStartReceiver(
        receiver,
        reuseTexture: reuseTexture,
        host: host,
        port: host == null ? null : port,
        tsHost: tsLocalPort == null ? null : '127.0.0.1',
        tsPort: tsLocalPort,
        relay: _relay,
        relayToken: _relayToken,
        keyToPhone: keys.toPhone,
        keyToMac: keys.toMac,
        nack: _nack,
      );
      if (_disposed || gen != _gen) {
        await receiver.stop();
        return;
      }
      _textureId = id;
      _connecting = false;
      _up = true;
      _errorCode = null;
      if (isResumed && preservedInput != null) {
        _link.restoreState(preservedInput);
        if (_link.needsRetry) _link.retransmit();
      } else {
        _link.reset();
      }
      if (reuseTexture) {
        _warm.watchLinkAlive(
          onStalled: () {
            if (_disposed || _pausedForBackground) return;
            unawaited(_enqueue(_retargetWarmBody));
          },
        );
      } else {
        _warm.enterLive();
      }
      unawaited(_statsSub?.cancel());
      _statsSub = receiver.stats().listen(_onStats);
      _notify();

      // 若连接期间已被用户拖去贴边收折，建联后立刻切 5fps 省电
      if (_dockSide != null) {
        _applyDockedFps();
      }
      // 仅在冷恢复虚拟屏会话时重新创建虚拟屏；跨连接 desk.resume 已保留 Mac 虚拟屏，不重复重建。
      if (!isResumed && preferVirtual && _virtualDisplaySupported) {
        final sz = computePipVirtualDisplaySize(
          _rect?.size ?? const Size(200, 240),
          hiDPI: true,
        );
        unawaited(
          _sendVirtualDisplay(
            DeskVirtualDisplaySpec(
              width: sz.width,
              height: sz.height,
              hiDPI: true,
              refreshRate: 60,
              primary: _virtualPrimary,
            ),
          ),
        );
      }
    } on Object {
      if (_disposed || gen != _gen) return;
      await _teardownStream(keepVisibleFlag: true, errorCode: 'capture_failed');
    }
  }

  void _onStats(DeskStats next) {
    _link.noteAck(next.ack);
    final warmChanged = _warm.noteStats(next);
    final videoChanged =
        warmChanged ||
        next.video != _stats.video ||
        next.width != _stats.width ||
        next.height != _stats.height ||
        next.view != _stats.view;
    _stats = next;
    final pub = next.public;
    if (pub != null && _relay != null && !_punchAsked && _rpc != null) {
      _punchAsked = true;
      unawaited(_punch(pub));
    }
    if (videoChanged) notifyListeners();
  }

  Future<void> _punch(String phone) async {
    final rpc = _rpc;
    final receiver = _receiver;
    if (rpc == null || receiver == null) return;
    try {
      final result = await rpc.call('desk.punch', {'addr': phone});
      final mac = result['addr'];
      if (mac is String && mac.isNotEmpty) {
        await receiver.punch(mac);
      }
    } on Object {
      // 打洞失败继续走中转
    }
  }

  void _kickSend() {
    _sendTail = _sendTail.then((_) async {
      while (_packets.isNotEmpty) {
        final pkt = _packets.removeAt(0);
        final receiver = _receiver;
        if (receiver == null || !_up) continue;
        try {
          await receiver.sendInput(pkt);
        } on PlatformException {
          // 未就绪时等待下次重发
        }
      }
    });
    if (_link.needsRetry && _up && _retryTimer == null) {
      _retryTimer = Timer(const Duration(milliseconds: 100), () {
        _retryTimer = null;
        if (_up && (_link.needsRetry || _link.hasFreshMove)) {
          _link.retransmit();
        }
      });
    }
  }

  List<String> _sameComputerUrls() {
    final offer = model.offer;
    if (offer == null) return const [];
    final urls = <String>[
      if (model.link != null) ...model.link!.quicUrls,
      ...offer.dialUrls,
    ];
    for (final c in model.computers) {
      try {
        final other = PairingOffer.parse(c.code);
        if (other.publicKeyB64 == offer.publicKeyB64) {
          urls.addAll(other.dialUrls);
        }
      } on Object {
        // 跳过损坏配对码
      }
    }
    return urls;
  }

  @override
  void dispose() {
    _disposed = true;
    WidgetsBinding.instance.removeObserver(this);
    model.removeListener(_onModelChanged);
    model.removeBeforeRpcClose(_onBeforeRpcClose);
    _warm.dispose();
    unawaited(close());
    _unlockTick?.cancel();
    _unlockTick = null;
    unawaited(_passwordNotices.close());
    _moveFlusher.dispose();
    _virtualDebouncer.dispose();
    super.dispose();
  }
}
