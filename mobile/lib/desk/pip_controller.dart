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
import 'frame_rate.dart';
import 'keys.dart';
import 'pip_geometry.dart';
import 'pip_handoff.dart';
import 'plugin.dart';
import 'virtual_display.dart';
import 'wire.dart';

/// 终端内 2D 画中画桌面悬浮窗的会话级控制器（挂载在 [PosseAppModel] 上）。
/// - 通过终端挂载计数在切会话期间保活不断流，全部终端页退出返回首页时自动释放；
/// - 实现 [WidgetsBindingObserver]，App 退后台或锁屏时自动退订并停解码器，回前台恢复；
/// - 与全屏 [DeskPage] 共用 [deskWatchBarrier] 关闭栅栏，并通过 [DeskLiveHandoff] 零重连双向交接；
/// - 贴边收折自动降为 5fps 省电，展开或交接全屏时恢复原帧率；
/// - 2D 拖拽缩放松手防抖 280ms 原地重配 Mac 虚拟屏比例。
class DeskPipController extends ChangeNotifier with WidgetsBindingObserver {
  DeskPipController(this.model) {
    _link = DeskInputLink(
      onPacket: (packet) {
        _packets.add(packet);
        _kickSend();
      },
    );
    model.addListener(_onModelChanged);
    WidgetsBinding.instance.addObserver(this);
  }

  final PosseAppModel model;

  DeskReceiver? _receiver;
  PhoneRpc? _rpc;
  RpcStream? _deskSub;
  StreamSubscription<Map<String, Object?>>? _deskFrames;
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
  final _scrollCarry = DeskScrollCarry();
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
  var _virtualDisplaySupported = false;
  var _moveActiveWindowSupported = false;
  var _virtualActive = false;
  var _punchAsked = false;
  var _gen = 0;

  var _interactive = false;
  DeskPipDockSide? _dockSide;
  Rect? _rect;
  int? _fpsBeforeDock;
  List<DeskWindow> _cachedWindows = const [];
  var _sourceCursor = 0;

  var _terminalMounts = 0;
  var _pausedForBackground = false;
  var _resumeVirtualAfterBackground = false;
  DeskReceiver? _receiverOverride;

  bool get visible => _visible;
  bool get connecting => _connecting;
  bool get up => _up;
  int? get textureId => _textureId;
  String? get errorCode => _errorCode;
  DeskDisplays get displays => _displays;
  DeskStats get stats => _stats;
  bool get interactive => _interactive;
  DeskPipDockSide? get dockSide => _dockSide;
  bool get docked => _dockSide != null;
  Rect? get rect => _rect;
  bool get virtualDisplaySupported => _virtualDisplaySupported;
  bool get virtualActive =>
      _virtualActive ||
      _displays.watchingVirtual ||
      (_displays.virtualDisplay != null &&
          _displays.window != null &&
          _displays.current == _displays.virtualDisplay!.id);

  bool get canExpandFullscreen =>
      _up &&
      _rpc != null &&
      _deskSub != null &&
      _deskFrames != null &&
      _receiver != null &&
      _textureId != null &&
      _keys != null;

  String? get _computerKey => model.offer?.publicKeyB64;

  DeskVirtualDensity get _virtualDensity =>
      parseDeskVirtualDensity(model.settings.deskVirtualDensity[_computerKey]);

  bool get _virtualPrimary =>
      model.settings.deskVirtualPrimary[_computerKey] ?? false;

  /// 记录活跃终端页挂载数：切终端会话期间保持 PiP，全部终端页退出返回首页时自动关闭，避免不可见后台推流。
  void attachTerminal() {
    _terminalMounts++;
  }

  void detachTerminal() {
    if (_terminalMounts > 0) _terminalMounts--;
    if (_terminalMounts == 0 && (_visible || _pausedForBackground)) {
      unawaited(close());
    }
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    switch (state) {
      case AppLifecycleState.paused:
      case AppLifecycleState.hidden:
        if (_visible && !_pausedForBackground) {
          _pausedForBackground = true;
          _resumeVirtualAfterBackground = virtualActive;
          unawaited(_pauseForBackground());
        }
        break;
      case AppLifecycleState.resumed:
        if (_pausedForBackground && _terminalMounts > 0) {
          _pausedForBackground = false;
          final restoreVirtual = _resumeVirtualAfterBackground;
          _resumeVirtualAfterBackground = false;
          unawaited(
            open(
              receiverOverride: _receiverOverride,
              preferVirtual: restoreVirtual,
            ),
          );
        }
        break;
      case AppLifecycleState.inactive:
      case AppLifecycleState.detached:
        break;
    }
  }

  Future<void> _pauseForBackground() async {
    final savedRect = _rect;
    final savedDock = _dockSide;
    await _teardownStream(keepVisibleFlag: false);
    _rect = savedRect;
    _dockSide = savedDock;
  }

  void _onModelChanged() {
    if (!_visible && !_pausedForBackground) return;
    if (_rpc != null && !identical(model.rpc, _rpc)) {
      _pausedForBackground = false;
      unawaited(close());
    }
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
    if (!virtualActive || !_virtualDisplaySupported || !_up) return;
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

  void setInteractive(bool on) {
    if (_interactive == on) return;
    _interactive = on;
    notifyListeners();
  }

  void toggleInteractive() => setInteractive(!_interactive);

  /// 贴边收折并自动切 5fps 省电保活；展开时恢复原帧率上限。
  void dockToEdge(DeskPipDockSide side) {
    if (_dockSide == side) return;
    _dockSide = side;
    if (_fpsChoice && _rpc != null && _up) {
      _applyDockedFps();
    }
    notifyListeners();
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

  /// 在终端页内直接启动 2D PiP 桌面流；若已打开则展开（从贴边恢复）。
  /// [preferVirtual] 为 true 时在连上后恢复虚拟屏（如从后台恢复），默认沿用用户当前屏幕不强切空白虚拟屏。
  Future<void> open({
    Size? initialSize,
    DeskReceiver? receiverOverride,
    bool preferVirtual = false,
  }) async {
    _pausedForBackground = false;
    if (_visible) {
      if (_dockSide != null) undock();
      return;
    }
    final rpc = model.rpc;
    if (rpc == null) {
      _visible = true;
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
    _interactive = false;
    _displays = DeskDisplays.none;
    _stats = const DeskStats();
    _rpc = rpc;
    _receiver = receiverOverride ?? DeskReceiver();
    _punchAsked = false;
    _fpsBeforeDock = null;
    if (initialSize != null && _rect == null) {
      _rect = defaultPipRect(initialSize);
    }
    notifyListeners();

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
    _deskFrames = stream.frames.listen(
      (frame) =>
          unawaited(_onFrame(frame, gen, rpc, preferVirtual: preferVirtual)),
      onError: (_) {
        if (gen != _gen) return;
        _connecting = false;
        _up = false;
        _errorCode = 'disconnected';
        notifyListeners();
      },
      onDone: () {
        if (gen != _gen) return;
        _connecting = false;
        _up = false;
        notifyListeners();
      },
    );
  }

  /// 从全屏 [DeskPage] 零重连接管已运行中的桌面流。
  void adoptHandoff(DeskLiveHandoff handoff, {Size? initialSize}) {
    if (!handoff.consume()) return;
    _pausedForBackground = false;
    final gen = ++_gen;
    _virtualDebouncer.cancel();
    _retryTimer?.cancel();
    _retryTimer = null;
    _packets.clear();
    _link.reset();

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
    _virtualDisplaySupported = handoff.virtualDisplaySupported;
    _moveActiveWindowSupported = handoff.moveActiveWindowSupported;
    _virtualActive = handoff.virtualActive || handoff.displays.watchingVirtual;

    _visible = true;
    _connecting = false;
    _up = true;
    _errorCode = null;
    _dockSide = null;
    _interactive = false;
    _fpsBeforeDock = null;
    if (initialSize != null && _rect == null) {
      _rect = defaultPipRect(initialSize);
    }

    _deskFrames!.onData((frame) => unawaited(_onFrame(frame, gen, _rpc!)));
    _deskFrames!.onError((Object _) {
      if (gen != _gen) return;
      _up = false;
      _errorCode = 'disconnected';
      notifyListeners();
    });
    _deskFrames!.onDone(() {
      if (gen != _gen) return;
      _up = false;
      notifyListeners();
    });
    unawaited(_statsSub?.cancel());
    _statsSub = _receiver!.stats().listen(_onStats);
    notifyListeners();

    // 从全屏缩为小窗时，若虚拟屏激活则自动按小窗当前 2D 比例重配，消除狭长留白黑边
    if (_virtualActive && _virtualDisplaySupported && _rect != null) {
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
    _virtualDebouncer.cancel();
    _retryTimer?.cancel();
    _retryTimer = null;
    _packets.clear();
    _link.reset();
    unawaited(_statsSub?.cancel());
    _statsSub = null;

    final handoff = DeskLiveHandoff(
      rpc: _rpc!,
      deskSub: _deskSub!,
      deskFrames: _deskFrames!,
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
      virtualDensity: _virtualDensity,
      virtualPrimary: _virtualPrimary,
      tsBridge: _tsBridge,
      tsBridgeTarget: _tsBridgeTarget,
      tsBridgeSessionGen: _tsBridgeSessionGen,
      relay: _relay,
      relayToken: _relayToken,
      readyPort: _readyPort,
      lanHost: _lanHost,
      lastReadyFrame: _lastReadyFrame,
    );

    _rpc = null;
    _deskSub = null;
    _deskFrames = null;
    _receiver = null;
    _textureId = null;
    _keys = null;
    _tsBridge = null;
    _tsBridgeTarget = null;
    _tsBridgeSessionGen = -1;
    _visible = false;
    _connecting = false;
    _up = false;
    _dockSide = null;
    _interactive = false;
    notifyListeners();
    return handoff;
  }

  /// 关闭小窗并完整清理订阅、虚拟屏与原生解码器，写入共享关闭栅栏保证后续流不互踩。
  Future<void> close() async {
    _pausedForBackground = false;
    _resumeVirtualAfterBackground = false;
    await _teardownStream(keepVisibleFlag: false);
  }

  Future<void> _teardownStream({required bool keepVisibleFlag}) async {
    _gen++;
    _virtualDebouncer.cancel();
    _retryTimer?.cancel();
    _retryTimer = null;
    _packets.clear();
    _link.reset();

    final frames = _deskFrames;
    final sub = _deskSub;
    final rpc = _rpc;
    final receiver = _receiver;
    final statsSub = _statsSub;
    final bridge = _tsBridge;
    final hadStream =
        frames != null || sub != null || receiver != null || bridge != null;

    _deskFrames = null;
    _deskSub = null;
    _rpc = null;
    _receiver = null;
    _statsSub = null;
    _tsBridge = null;
    _tsBridgeTarget = null;
    _tsBridgeSessionGen = -1;
    _keys = null;
    _textureId = null;
    if (!keepVisibleFlag) _visible = false;
    _connecting = false;
    _up = false;
    _errorCode = null;
    _dockSide = null;
    _interactive = false;
    _virtualActive = false;
    _fpsBeforeDock = null;
    notifyListeners();

    if (!hadStream) return;
    final done = Completer<void>();
    final prev = deskWatchBarrier.register(done.future);
    try {
      await prev.catchError((Object _) {});
      await statsSub?.cancel();
      await frames?.cancel();
      await sub?.cancel();
      if (rpc != null) {
        try {
          await rpc.call('desk.unsubscribe', const {});
        } on Object {
          // 忽略断连时的退订错误
        }
      }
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

  /// 在「虚拟屏 ↔ 物理屏 ↔ 前台可见窗口」之间快速切换小窗画面源。
  Future<void> cycleSource() async {
    final rpc = _rpc;
    if (rpc == null || !_up) return;
    if (_cachedWindows.isEmpty && _displays.list.isNotEmpty) {
      try {
        final raw = await rpc.call('desk.windows', const {});
        _cachedWindows = DeskWindow.parseList(raw);
      } on Object {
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

  /// 直控态下在小窗内点击穿透至远程 Mac 画面（[normalized] 需已扣除留白黑边）。
  void sendTap(Offset normalized) {
    if (!_interactive || !_up) return;
    final x = deskAxis(normalized.dx.clamp(0.0, 1.0));
    final y = deskAxis(normalized.dy.clamp(0.0, 1.0));
    _link.batch(() {
      _link.buttonDown(deskButtonLeft, 1, x, y);
      _link.buttonUp(deskButtonLeft, 1, x, y);
    });
  }

  /// 直控态下在小窗内滚动穿透至远程 Mac 画面（[fitHeight] 为扣除黑边后的实际视频高度）。
  void sendScroll(Offset normalized, Offset delta, double fitHeight) {
    if (!_interactive || !_up || fitHeight <= 0) return;
    _link.move(
      deskAxis(normalized.dx.clamp(0.0, 1.0)),
      deskAxis(normalized.dy.clamp(0.0, 1.0)),
    );
    final (ux, uy) = deskScrollUnits(
      delta.dx,
      delta.dy,
      fitHeight,
      natural: model.settings.deskNaturalScroll,
    );
    final (sx, sy) = _scrollCarry.take(ux, uy);
    if (sx != 0 || sy != 0) _link.scroll(sx, sy);
  }

  Future<void> _sendVirtualDisplay(DeskVirtualDisplaySpec spec) async {
    final rpc = _rpc;
    if (rpc == null || !_up || !_virtualDisplaySupported) return;
    try {
      await rpc.call('desk.virtualDisplay', spec.toJson());
      _virtualDebouncer.markApplied(spec);
      _virtualActive = !spec.isDestroy;
      notifyListeners();
    } on Object {
      // 忽略弱网或旧主机报错
    }
  }

  Future<void> _onFrame(
    Map<String, Object?> frame,
    int gen,
    PhoneRpc rpc, {
    bool preferVirtual = false,
  }) async {
    if (gen != _gen) return;
    switch (frame['type']) {
      case 'ready':
        await _onReady(frame, gen, rpc, preferVirtual: preferVirtual);
      case 'state':
        switch (frame['state']) {
          case 'shielded':
            _shielded = true;
            notifyListeners();
          case 'unshielded':
            _shielded = false;
            notifyListeners();
        }
      case 'displays':
        _displays = DeskDisplays.parse(frame);
        _virtualActive =
            _displays.watchingVirtual ||
            (_displays.virtualDisplay != null &&
                _displays.window != null &&
                _displays.current == _displays.virtualDisplay!.id);
        notifyListeners();
      case 'end':
        _connecting = false;
        _up = false;
        _errorCode = frame['reason'] is String
            ? frame['reason']! as String
            : 'ended';
        notifyListeners();
    }
  }

  Future<void> _onReady(
    Map<String, Object?> frame,
    int gen,
    PhoneRpc rpc, {
    bool preferVirtual = false,
  }) async {
    final port = frame['port'] is num ? (frame['port']! as num).toInt() : null;
    final codec = frame['codec'];
    final nonceB64 = frame['nonceB64'];
    if (port == null ||
        port < 1 ||
        port > 65535 ||
        codec != 'hevc' ||
        nonceB64 is! String) {
      _connecting = false;
      _errorCode = 'capture_failed';
      notifyListeners();
      return;
    }
    final Uint8List nonce;
    try {
      nonce = base64.decode(nonceB64);
    } on Object {
      _connecting = false;
      _errorCode = 'capture_failed';
      notifyListeners();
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
          if (gen != _gen) return;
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
          if (gen != _gen) {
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
      _connecting = false;
      _errorCode = 'no_route';
      notifyListeners();
      return;
    }

    try {
      final receiver = _receiver!;
      final id = await receiver.start(
        host: host,
        port: host == null ? null : port,
        tsHost: tsLocalPort == null ? null : '127.0.0.1',
        tsPort: tsLocalPort,
        relay: _relay,
        relayToken: _relayToken,
        keyToPhone: keys.toPhone,
        keyToMac: keys.toMac,
        codec: DeskCodec.hevc,
        nack: _nack,
      );
      if (gen != _gen) {
        await receiver.stop();
        return;
      }
      _textureId = id;
      _connecting = false;
      _up = true;
      _errorCode = null;
      _link.reset();
      unawaited(_statsSub?.cancel());
      _statsSub = receiver.stats().listen(_onStats);
      notifyListeners();

      // 若连接期间已被用户拖去贴边收折，建联后立刻切 5fps 省电
      if (_dockSide != null) {
        _applyDockedFps();
      }
      // 仅在从后台恢复虚拟屏会话时重新创建虚拟屏，默认新开小窗沿用当前屏幕不强切空白虚拟屏
      if (preferVirtual && _virtualDisplaySupported) {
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
      if (gen != _gen) return;
      _connecting = false;
      _up = false;
      _errorCode = 'capture_failed';
      notifyListeners();
    }
  }

  void _onStats(DeskStats next) {
    _link.noteAck(next.ack);
    final videoChanged =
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
    WidgetsBinding.instance.removeObserver(this);
    model.removeListener(_onModelChanged);
    unawaited(close());
    _virtualDebouncer.dispose();
    super.dispose();
  }
}
