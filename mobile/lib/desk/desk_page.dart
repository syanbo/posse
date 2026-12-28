import 'dart:async';
import 'dart:convert';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter/scheduler.dart';
import 'package:flutter/services.dart';
import 'package:posse_quic/posse_quic.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../protocol/pairing.dart';
import '../protocol/rpc.dart';
import '../ui/loading.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart' show ConfirmTone, showPosseConfirm;
import 'chrome.dart';
import 'display_picker.dart';
import 'displays.dart';
import 'direct.dart';
import 'events.dart';
import 'frame_rate.dart';
import 'hardware_keys.dart';
import 'resolution.dart';
import 'gestures.dart';
import 'hint.dart';
import 'key_bar.dart';
import 'keys.dart';
import 'laptop_deck.dart';
import 'mods.dart';
import 'pip_handoff.dart';
import 'plugin.dart';
import 'posture.dart';
import 'session_owner.dart';
import 'status.dart';
import 'toolbar.dart';
import 'settings_sheet.dart';
import 'unlock.dart';
import 'viewport.dart';
import 'virtual_display.dart';
import 'typing.dart';
import 'wire.dart';
import '../ui/reicon.dart';

const _markSize = 22.0;
const _markFade = Duration(milliseconds: 280);
const _cursorRingSize = 16.0;
const _viewportHudHold = Duration(milliseconds: 1200);
const _viewportHudWidth = 56.0;
const _chromeHideHintHold = Duration(seconds: 5);
const _restoreHandleWidth = 44.0;
const _restoreHandleHeight = 56.0;
const _restoreTabWidth = 28.0;
const _restoreTabHeight = 44.0;

/// 左缘拖动是画面平移，Listener 不参与手势竞争，和页面返回会一起发生。
/// 返回用画面上方的独立按钮。
class DeskRoute extends MaterialPageRoute<void> {
  DeskRoute({required super.builder});

  @override
  bool get popGestureEnabled => false;
}

var _openingDeskFullscreen = false;

/// 统一进入全屏远程桌面：若全局小窗正在运行则零重连接管流；
/// 默认开启 [shrinkToPipOnBack]，轻点「放下」或系统返回时零重连缩回全局小窗。
Future<void> openDeskFullscreen(
  NavigatorState nav,
  PosseAppModel model, {
  bool shrinkToPipOnBack = true,
}) async {
  if (_openingDeskFullscreen) return;
  _openingDeskFullscreen = true;
  try {
    FocusManager.instance.primaryFocus?.unfocus();
    unawaited(SystemChannels.textInput.invokeMethod<void>('TextInput.hide'));
    final pip = model.deskPip;
    final handoff = pip.takeHandoff();
    if (handoff == null && pip.visible) {
      // 小窗正处于连接中或报错态：先完整释放旧订阅，避免与全屏桌面流争抢单例解码器。
      await pip.close();
    }
    if (!nav.mounted) {
      await handoff?.disposeIfUnused();
      return;
    }
    var alreadyOnDesk = false;
    nav.popUntil((route) {
      alreadyOnDesk = route is DeskRoute;
      return true;
    });
    if (alreadyOnDesk) {
      await handoff?.disposeIfUnused();
      return;
    }
    final screenSize = MediaQuery.sizeOf(nav.context);
    final padding = MediaQuery.viewPaddingOf(nav.context);
    unawaited(
      nav.push(
        DeskRoute(
          builder: (_) => DeskPage(
            model: model,
            handoff: handoff,
            shrinkToPipOnBack: shrinkToPipOnBack,
            onShrinkToPip: (h) => pip.adoptHandoff(
              h,
              initialSize: screenSize,
              initialPadding: padding,
            ),
          ),
        ),
      ),
    );
    if (handoff != null) {
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (!handoff.consumed) unawaited(handoff.disposeIfUnused());
      });
    }
  } finally {
    _openingDeskFullscreen = false;
  }
}

/// 看 Mac 桌面。进页面订阅，UDP 用这条连接派生的密钥。
class DeskPage extends StatefulWidget {
  const DeskPage({
    super.key,
    required this.model,
    this.receiver,
    this.postureChannel,
    this.handoff,
    this.onShrinkToPip,
    this.shrinkToPipOnBack = false,
  });

  final PosseAppModel model;
  final DeskReceiver? receiver;
  final DeskPostureChannel? postureChannel;

  /// 从全局 2D PiP 无缝展开时传入的已连接桌面流；接管后零重连直接出画面。
  final DeskLiveHandoff? handoff;

  /// 缩为小窗时回调，交接当前流后自动返回上层页面并保持全局小窗常驻。
  final void Function(DeskLiveHandoff handoff)? onShrinkToPip;

  /// 为 true 时，点击左上角「放下」按钮或触发系统返回优先零重连缩回小窗；长按可彻底关闭退出。
  final bool shrinkToPipOnBack;

  @override
  State<DeskPage> createState() => _DeskPageState();
}

class _Mark {
  _Mark(this.pointer, this.at);

  final int pointer;
  Offset at;
  Duration? fadeAt;
  var solid = false;
}

class _DeskPageState extends State<DeskPage>
    with WidgetsBindingObserver, SingleTickerProviderStateMixin {
  late final DeskReceiver _receiver =
      widget.handoff?.receiver ?? widget.receiver ?? DeskReceiver();
  late final DeskPostureChannel _postureChannel =
      widget.postureChannel ?? DeskPostureChannel();
  late final DeskGestures _gestures;
  late final DeskGestures _padGestures;
  final _postureTracker = DeskPostureTracker();
  DeskNativePosture? _nativePosture;
  StreamSubscription<DeskNativePosture>? _postureSub;
  var _padOnly = false;
  final _log = DeskEventLog();
  final _mods = DeskMods();
  final _watch = Stopwatch();
  final _marks = <_Mark>[];
  final _keyboard = FocusNode();
  final _stageFocus = FocusNode(debugLabel: 'desk-stage');
  final _hardwareKeys = DeskHardwareKeys();
  final _consumedHardwareEvents = Set<KeyEvent>.identity();
  final _typing = DeskTyping();
  late final _input = TextEditingController.fromValue(_typing.padded);
  final _chrome = DeskChrome();
  final _edges = DeskEdges();
  final _lease = Object();
  late final _anchorTop = ValueNotifier<Offset?>(
    widget.model.settings.deskToolbarPortrait,
  );
  late final _anchorSide = ValueNotifier<Offset?>(
    widget.model.settings.deskToolbarLandscape,
  );
  late final _backTop = ValueNotifier<Offset?>(
    widget.model.settings.deskBackPortrait,
  );
  late final _backSide = ValueNotifier<Offset?>(
    widget.model.settings.deskBackLandscape,
  );
  late final _statusTop = ValueNotifier<Offset?>(
    widget.model.settings.deskStatusPortrait,
  );
  late final _statusSide = ValueNotifier<Offset?>(
    widget.model.settings.deskStatusLandscape,
  );

  // 记桌面坐标，键盘打开前后缩放和转屏都能定位到同一处。
  DeskPoint? _lastDirectTap;
  var _keyboardVisible = false;
  var _hadSystemKeyboard = false;
  var _unfocusingDismissedKeyboard = false;
  Timer? _spotlightTimer;
  var _inactive = false;

  StreamSubscription<DeskStats>? _statsSub;
  StreamSubscription<Map<String, Object?>>? _deskFrames;
  RpcStream? _deskSub;
  Future<void>? _deskEnded;
  PhoneRpc? _rpcNow;
  Timer? _retry;
  Timer? _lockRetry;
  late final DeskInputLink _link;
  final _scrollCarry = DeskScrollCarry();
  late bool _lastNaturalScroll = widget.model.settings.deskNaturalScroll;
  final _packets = <Uint8List>[];
  var _sendTail = Future<void>.value();
  final _inputLine = ValueNotifier<(int, int)>((0, 0));
  final _logTick = ValueNotifier<int>(0);
  List<int> _dragExtraMods = const [];
  late final DeskMoveFlusher _moveFlusher;
  late final Ticker _ticker;
  final _frame = ValueNotifier<int>(0);
  final _statsTick = ValueNotifier<DeskStats>(const DeskStats());
  DeskStats _stats = const DeskStats();

  /// 视频流自身测得的延迟（经 1 秒节流，避免 200 ms 统计频次下数字跳动）；空时回退主控延迟。
  Duration? _deskLatency;
  DateTime? _deskLatencyAt;
  static const _deskLatencyRefresh = Duration(seconds: 1);

  /// 这次接收已经请 Mac 打过洞了：每次开接收只打一次，打不通就一直走中转。
  bool _punchAsked = false;

  /// Mac 上的屏和正在看的那块，订阅流里的 displays 事件给。旧电脑不给，一直是空的。
  final _displayState = ValueNotifier<DeskDisplays>(DeskDisplays.none);
  DeskDisplays get _displays => _displayState.value;
  int? _texture;
  // 失败的代号、结束的 reason（文字见 status.dart），显示时才按界面语言取
  String? _fail;
  String? _endNote;
  // Mac 没给 Posse 辅助功能：能看不能操作
  var _noAccess = false;
  // Mac 锁着屏：画面照常，上方给一个输密码解锁的入口。旧电脑锁屏时结束观看，不报这个
  var _macLocked = false;
  // 这台电脑在手机钥匙串里记着登录密码：锁屏时一点就解
  var _passwordSaved = false;
  final _passwords = const DeskPasswordStore();
  // 勾了记住、刚发出去的密码：Mac 随后解开了才存，输错的不记。
  // waitTyped 是还没收到 Mac 报整串打完（password_typed）：Mac 丢掉密码时
  // 也可能随后解锁（本机 Touch ID 解开的），这时不存
  ({String key, String password, DateTime at, bool waitTyped})? _pendingSave;
  // 切画面的结果（窗口没了回到整块屏），几秒后消失
  String? _viewNote;
  Timer? _noteTimer;
  var _indirect = false;
  String? _customHost;
  int? _customPort;
  int? _readyPort;

  /// 当前连接走隧道、画面改走同一台电脑的局域网地址时是那个地址。
  String? _lanHost;
  Timer? _lanCheck;

  /// 当前连接走隧道，同一台电脑也没存局域网地址。Mac 配了中转还能看。
  var _noDirect = false;

  /// Mac 给的 UDP 中转（host:port）和这次观看的令牌。
  String? _relay;
  Uint8List? _relayToken;
  // 内置 Tailscale 回环 UDP 桥：跨暂停/恢复尽量复用，换目标、节点重启、失败、换电脑或退出页面时关闭。
  TailscaleUdpBridge? _tsBridge;
  DeskTailscaleTarget? _tsBridgeTarget;
  int _tsBridgeSessionGen = -1;
  TailscalePeerRoute? _tsPeerRoute;
  int _tsPeerRouteEpoch = 0;
  bool _preparingTsBridge = false;
  DateTime _tsPeerRouteCheckedAt = DateTime.fromMillisecondsSinceEpoch(0);
  static const _tsPeerRouteRefreshInterval = Duration(seconds: 5);
  Map<String, Object?>? _lastReadyFrame;
  // 电脑认缺包点名补发（ready 里带 nack）
  bool _nack = false;
  // 电脑认密码事件（ready 里带 password）：锁屏判断和只投给锁屏都在 Mac 上做
  bool _passwordEvent = false;
  // 电脑认手选帧率（ready 里带 fps）：画面面板里才有帧率一行
  bool _fpsChoice = false;
  bool _fps120 = false;
  bool _resolutionChoice = false;
  // 电脑支持手机比例虚拟屏（ready 里带 virtualDisplay）与移入活跃窗口（moveActiveWindow）
  bool _virtualDisplaySupported = false;
  bool _moveActiveWindowSupported = false;
  bool _virtualActive = false;
  bool _restoreVirtualOnResume = false;
  bool _virtualActionsDismissed = false;
  bool _handedOff = false;
  final _virtualDebouncer = DeskVirtualDisplayDebouncer();
  Size? _lastVirtualViewport;
  Size? _lastStageSize;
  // 电脑支持远程开关屏幕保护（ready 里带 shield）：设置面板里才展示屏幕保护开关
  bool _shieldSupported = false;
  bool _shieldBusy = false;
  final _shieldState = ValueNotifier<bool>(false);
  final _resolution = DeskResolutionChoice();
  final _unlockGate = DeskUnlockGate();
  // 等待结束时重画胶囊，按钮从「正在解锁」变回来
  Timer? _unlockTick;
  DeskTrafficKeys? _keys;
  String? _hostNow;
  var _watchTail = Future<void>.value();
  Completer<void>? _watchClosed;
  var _up = false;
  var _background = false;
  final _warm = DeskWarmState();
  var _toolbarOpen = false;
  // 展开时选定按钮在工具条的哪一端，免得拖过屏幕中线时换边。
  var _toolbarToggleAlignment = Alignment.topLeft;
  var _debugOpen = false;
  var _chromeHidden = false;
  var _chromeHideHint = false;
  Timer? _chromeHideHintTimer;
  var _restoreHandleY = 0.5;
  var _observeOnly = false;
  var _consecutiveFails = 0;
  var _viewportHudVisible = false;
  Timer? _viewportHudTimer;

  /// 悬浮工具条里点「手势」重新打开的提示，和第一次进页面的是同一层。
  var _hintOpen = false;
  var _keyboardUp = false;
  var _stopped = false;
  var _leaving = false;
  final _watchGeneration = ValueNotifier<int>(0);
  int get _gen => _watchGeneration.value;
  set _gen(int value) {
    _resolution.cancelPending();
    _watchGeneration.value = value;
  }

  SystemUiMode? _ui;

  bool get _receiverAvailable => widget.receiver != null || deskSupported;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    HardwareKeyboard.instance.addHandler(_onHardwareKey);
    widget.model.addListener(_followComputer);
    widget.model.addBeforeRpcClose(_onBeforeRpcClose);
    _gestures = DeskGestures(
      width: 1,
      height: 1,
      aspect: 16 / 9,
      onEvent: _onGesture,
      onArm: _holdFeedback,
      onThreeFingerTap: _restoreChrome,
    );
    _padGestures = DeskGestures(
      width: 1,
      height: 1,
      aspect: 16 / 9,
      onEvent: (event) => _onGesture(event, fromPad: true),
      onArm: _holdFeedback,
      onThreeFingerTap: _restoreChrome,
      zoomAtCursor: true,
    )..trackpad = true;
    _postureSub = _postureChannel.snapshots().listen(_onNativePosture);
    _watch.start();
    // 跟指针事件共用这块表。Ticker 自己的时间在停掉再开时会从零开始。
    _ticker = createTicker((_) {
      if (!mounted) return;
      _gestures.advance(_now);
      _advancePad();
      _marks.removeWhere((mark) {
        final at = mark.fadeAt;
        return at != null && _now - at > _markFade;
      });
      _frame.value++;
      _syncTicker();
    });
    _link = DeskInputLink(
      onPacket: (packet) {
        _packets.add(packet);
        _kickSend();
        _syncInputLine();
      },
    );
    _moveFlusher = DeskMoveFlusher(_link);
    _keyboard.addListener(_keyboardChanged);
    _input.addListener(_onTyped);
    final adopted = _adoptHandoffIfAny();
    if (_receiverAvailable && !adopted) {
      final closed = _watchClosed = Completer<void>();
      _watchTail = deskWatchBarrier.register(closed.future);
    } else if (_receiverAvailable && adopted) {
      final closed = _watchClosed = Completer<void>();
      deskWatchBarrier.register(closed.future);
    }
    deskChromeLease.acquire(_lease);
    unawaited(lockDeskOrientation(widget.model.settings.deskLandscape));
    unawaited(_edges.set(true));
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      if (adopted) {
        // 仅在当前正观看虚拟屏时按全屏尺寸原地重配，避免用户从物理屏/窗口展开全屏被强切回虚拟屏。
        if (_displays.watchingVirtual && _virtualDisplaySupported) {
          _scheduleVirtualSync(
            _lastStageSize ?? MediaQuery.sizeOf(context),
            immediate: true,
          );
        }
      } else {
        unawaited(_ensure());
      }
    });
  }

  bool _adoptHandoffIfAny() {
    final handoff = widget.handoff;
    if (handoff == null || !handoff.consume()) return false;
    final rpc = handoff.rpc;
    final gen = ++_gen;
    _rpcNow = rpc;
    _hostNow = _autoHost;
    _deskSub = handoff.deskSub;
    _deskFrames = handoff.deskFrames;
    _texture = handoff.textureId;
    _keys = handoff.keys;
    _displayState.value = handoff.displays;
    _stats = handoff.stats;
    _statsTick.value = handoff.stats;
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
    _shieldState.value = handoff.shielded;
    _virtualDisplaySupported = handoff.virtualDisplaySupported;
    _moveActiveWindowSupported = handoff.moveActiveWindowSupported;
    _virtualActive =
        handoff.virtualActive ||
        handoff.displays.watchingVirtual ||
        handoff.displays.virtualDisplay != null;
    _macLocked = handoff.macLocked;
    _noAccess = handoff.noAccess;
    if (handoff.cursor case final cursor?) {
      _gestures.cursor = cursor;
      _padGestures.cursor = cursor;
    }
    if (handoff.inputState case final inputState?) {
      _link.restoreState(inputState);
    }
    _warm
      ..pauseSupported = handoff.pauseSupported
      ..resumeToken = handoff.resumeToken
      ..pauseGraceSec = handoff.pauseGraceSec
      ..detachGraceSec = handoff.detachGraceSec
      ..hasFrame = handoff.hasFrame || handoff.stats.hasFrame || handoff.stats.video
      ..linkAlive = handoff.linkAlive || handoff.stats.linkAlive || handoff.stats.video
      ..openedComputerKey = handoff.openedComputerKey ?? _computerKey
      ..enterLive();
    _up = true;

    final ended = Completer<void>();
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

    _deskEnded = ended.future;
    _deskFrames!.onData((frame) {
      if (frame['type'] == 'end') signalEnd();
      if (mounted && gen == _gen) {
        unawaited(_enqueue(() => _onDeskFrame(frame, gen, rpc)));
      }
    });
    _deskFrames!.onError((Object error) {
      signalEnd();
      if (mounted && gen == _gen) {
        unawaited(_enqueue(() => _onDeskError(error, gen)));
      }
    });
    _deskFrames!.onDone(signalEnd);
    _statsSub = _receiver.stats().listen(_onStats);
    if (_link.needsRetry) {
      _link.retransmit();
    }
    if (_macLocked) {
      unawaited(_checkSaved());
    }
    return true;
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    HardwareKeyboard.instance.removeHandler(_onHardwareKey);
    widget.model.removeListener(_followComputer);
    widget.model.removeBeforeRpcClose(_onBeforeRpcClose);
    _warm.dispose();
    unawaited(_postureSub?.cancel());
    _noteTimer?.cancel();
    _spotlightTimer?.cancel();
    _virtualDebouncer.dispose();
    _chromeHideHintTimer?.cancel();
    _chromeHideHintTimer = null;
    _viewportHudTimer?.cancel();
    _viewportHudTimer = null;
    _ticker.dispose();
    _frame.dispose();
    _statsTick.dispose();
    _anchorTop.dispose();
    _anchorSide.dispose();
    _backTop.dispose();
    _backSide.dispose();
    _statusTop.dispose();
    _statusSide.dispose();
    _retry?.cancel();
    _lockRetry?.cancel();
    _lanCheck?.cancel();
    _unlockTick?.cancel();
    _moveFlusher.dispose();
    // 让还在跑的订阅停在下一次检查，松开先于退订发出。
    _gen++;
    _hardwareKeys.releaseAll(_link);
    _hardwareKeys.dispose();
    _link.release();
    _retry?.cancel();
    if (_handedOff) {
      unawaited(_statsSub?.cancel());
      _statsSub = null;
      final closed = _watchClosed;
      if (closed != null) {
        deskWatchBarrier.clear(closed.future);
        if (!closed.isCompleted) closed.complete();
      }
    } else {
      if (_watchClosed case final closed?) unawaited(_closeWatch(closed));
      _closeTsBridge();
    }
    _inputLine.dispose();
    _logTick.dispose();
    _shieldState.dispose();
    _keyboard.removeListener(_keyboardChanged);
    _input.removeListener(_onTyped);
    _keyboard.dispose();
    _stageFocus.dispose();
    _input.dispose();
    if (_ui != null && _ui != SystemUiMode.edgeToEdge) {
      _ui = SystemUiMode.edgeToEdge;
      SystemChrome.setEnabledSystemUIMode(SystemUiMode.edgeToEdge);
    }
    if (deskChromeLease.release(_lease)) {
      unawaited(restoreDeskOrientation());
      unawaited(_edges.set(false));
    }
    _resolution.dispose();
    _watchGeneration.dispose();
    _displayState.dispose();
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    switch (state) {
      case AppLifecycleState.paused:
      case AppLifecycleState.hidden:
        _inactive = true;
        _setBackground(true);
        break;
      case AppLifecycleState.resumed:
        _inactive = false;
        _warm.cancelFallback();
        _setBackground(false);
        break;
      case AppLifecycleState.inactive:
        _inactive = true;
        _releaseHardwareKeys();
        _link.release();
        break;
      case AppLifecycleState.detached:
        break;
    }
  }

  String? get _autoHost => deskHostOf(widget.model.connectedUrl);

  bool get _reconnecting =>
      widget.model.link != null && widget.model.rpc == null;

  /// 直连发到哪。经隧道连着又没有同一台电脑的局域网地址时为空，只能靠中转。
  String? get _udpHost {
    final custom = _customHost;
    if (custom != null && custom.isNotEmpty) return custom;
    if (_noDirect) return null;
    return _lanHost ?? _autoHost;
  }

  /// 同一台电脑（主机公钥相同）存着的所有 URL（含 quicUrls 与配对码），当前连接的排前面。
  List<String> _sameComputerUrls() {
    final offer = widget.model.offer;
    if (offer == null) return const [];
    final urls = <String>[
      if (widget.model.link != null) ...widget.model.link!.quicUrls,
      ...offer.dialUrls,
    ];
    for (final c in widget.model.computers) {
      try {
        final other = PairingOffer.parse(c.code);
        if (other.publicKeyB64 == offer.publicKeyB64) {
          urls.addAll(other.dialUrls);
        }
      } on Object {
        // 存坏的配对码跳过。
      }
    }
    return urls;
  }

  /// 同一台电脑（主机公钥相同）存着的所有地址的主机名，当前连接的排前面。
  List<String> _sameComputerHosts() => [
    for (final url in _sameComputerUrls()) ?deskHostOf(url),
  ];

  void _closeTsBridge() {
    _tsBridge?.close();
    _tsBridge = null;
    _tsBridgeTarget = null;
    _tsBridgeSessionGen = -1;
    _tsPeerRoute = null;
    _tsPeerRouteEpoch++;
    _tsPeerRouteCheckedAt = DateTime.fromMillisecondsSinceEpoch(0);
  }

  void _applyTsPeerRoute(TailscalePeerRoute next) {
    final prev = _tsPeerRoute;
    _tsPeerRouteCheckedAt = DateTime.now();
    if (prev?.kind != next.kind ||
        prev?.relay != next.relay ||
        prev?.addr != next.addr ||
        prev?.peerRelay != next.peerRelay) {
      setState(() => _tsPeerRoute = next);
    }
  }

  Future<void> _refreshTsPeerRoute(
    String host, {
    required int deskGen,
    required int tsSessionGen,
  }) async {
    final epoch = ++_tsPeerRouteEpoch;
    _tsPeerRouteCheckedAt = DateTime.now();
    final next = await widget.model.tailscale.peerRoute(host);
    if (!mounted ||
        _background ||
        epoch != _tsPeerRouteEpoch ||
        deskGen != _gen ||
        tsSessionGen != widget.model.tailscale.sessionGen ||
        _tsBridgeTarget?.host != host) {
      return;
    }
    _applyTsPeerRoute(next);
  }

  Future<int?> _openOrReuseTsBridge(
    DeskTailscaleTarget target,
    int gen, {
    TailscalePeerRoute? knownRoute,
    int? knownRouteEpoch,
  }) async {
    final sessionGen = widget.model.tailscale.sessionGen;
    final existing = _tsBridge;
    if (existing != null &&
        !existing.isClosed &&
        _tsBridgeTarget == target &&
        _tsBridgeSessionGen == sessionGen) {
      if (knownRoute != null) {
        if (knownRouteEpoch == null || knownRouteEpoch == _tsPeerRouteEpoch) {
          _tsPeerRouteEpoch++;
          _applyTsPeerRoute(knownRoute);
        }
      } else {
        unawaited(
          _refreshTsPeerRoute(
            target.host,
            deskGen: gen,
            tsSessionGen: sessionGen,
          ),
        );
      }
      return existing.localPort;
    }
    _closeTsBridge();
    try {
      final opened = await widget.model.tailscale.openUdpBridge(
        target.host,
        target.port,
      );
      if (!mounted ||
          _background ||
          gen != _gen ||
          widget.model.tailscale.sessionGen != sessionGen) {
        opened.close();
        return null;
      }
      _tsBridge = opened;
      _tsBridgeTarget = target;
      _tsBridgeSessionGen = sessionGen;
      if (knownRoute != null) {
        _tsPeerRouteEpoch++;
        _applyTsPeerRoute(knownRoute);
      } else {
        unawaited(
          _refreshTsPeerRoute(
            target.host,
            deskGen: gen,
            tsSessionGen: sessionGen,
          ),
        );
      }
      return opened.localPort;
    } on Object {
      return null;
    }
  }

  /// 按 ready 帧与当前节点状态解析并打开/复用内置 Tailscale 回环桥；
  /// 同时配了有效自建中转且对端明确走 DERP 时跳过 TS 桥。
  Future<int?> _prepareTsBridgeForFrame(
    Map<String, Object?> frame,
    int gen,
  ) async {
    if (_customHost != null) {
      _closeTsBridge();
      return null;
    }
    final tsTarget = resolveDeskTailscaleTarget(
      readyFrame: frame,
      connectedUrl: widget.model.connectedUrl,
      otherUrls: _sameComputerUrls(),
      tailscaleRunning: widget.model.tailscale.isRunning,
    );
    if (tsTarget == null) {
      _closeTsBridge();
      return null;
    }
    TailscalePeerRoute? knownRoute;
    int? routeEpoch;
    if (_relay != null && _relayToken != null && _relayToken!.length == 16) {
      final sessionGen = widget.model.tailscale.sessionGen;
      routeEpoch = ++_tsPeerRouteEpoch;
      _preparingTsBridge = true;
      final TailscalePeerRoute route;
      try {
        route = await widget.model.tailscale.peerRoute(tsTarget.host);
      } finally {
        _preparingTsBridge = false;
      }
      if (!mounted ||
          _background ||
          gen != _gen ||
          routeEpoch != _tsPeerRouteEpoch ||
          sessionGen != widget.model.tailscale.sessionGen) {
        return null;
      }
      if (route.isDerp) {
        _closeTsBridge();
        return null;
      }
      knownRoute = route;
    }
    return _openOrReuseTsBridge(
      tsTarget,
      gen,
      knownRoute: knownRoute,
      knownRouteEpoch: routeEpoch,
    );
  }

  bool get _custom => _customHost != null || _customPort != null;

  bool get _immersive => !_leaving && !_background;

  void _onGesture(DeskEvent event, {bool fromPad = false}) {
    if (_observeOnly) return;
    if (deskHapticFor(event)) unawaited(HapticFeedback.lightImpact());
    _log.add(event);
    switch (event) {
      case DeskTapEvent(:final at, :final clicks):
        _click(at, deskButtonLeft, clicks);
        if (!fromPad && !_gestures.trackpad) _lastDirectTap = at;
      case DeskRightClickEvent(:final at):
        _click(at, deskButtonRight, 1);
      case DeskDragEvent(:final phase, :final at):
        _drag(phase, at);
      case DeskPointEvent(:final at):
        // 不单独成包：紧接着的滚动和它进同一个包，Mac 先移指针再滚
        _link.move(deskAxis(at.x), deskAxis(at.y));
        _scheduleMove();
      case DeskScrollEvent(:final dx, :final dy):
        final natural = widget.model.settings.deskNaturalScroll;
        if (natural != _lastNaturalScroll) {
          _lastNaturalScroll = natural;
          _scrollCarry.reset();
        }
        final (ux, uy) = deskScrollUnits(
          dx,
          dy,
          _gestures.fit.height * _gestures.viewport.zoom,
          natural: natural,
        );
        final (sx, sy) = _scrollCarry.take(ux, uy);
        if (sx != 0 || sy != 0) _link.scroll(sx, sy);
      case DeskKeyEvent():
      case DeskTextEvent():
        break;
    }
    _noteInput();
  }

  Set<DeskMod> _lockedMods() => {
    for (final mod in DeskMod.values)
      if (_mods.mode(mod) == DeskModMode.locked) mod,
  };

  void _click(DeskPoint at, int button, int clicks) {
    final x = deskAxis(at.x);
    final y = deskAxis(at.y);
    final locked = _lockedMods();
    _link.batch(() {
      final added = _modsDownExtra(locked);
      _link.buttonDown(button, clicks, x, y);
      _link.buttonUp(button, clicks, x, y);
      _modsUpExtra(added);
    });
  }

  void _drag(DeskDragPhase phase, DeskPoint at) {
    final x = deskAxis(at.x);
    final y = deskAxis(at.y);
    switch (phase) {
      case DeskDragPhase.down:
        final locked = _lockedMods();
        _link.batch(() {
          _dragExtraMods = _modsDownExtra(locked);
          _link.buttonDown(deskButtonLeft, 1, x, y);
        });
      case DeskDragPhase.move:
        _link.move(x, y);
        _scheduleMove();
      case DeskDragPhase.up:
        final added = _dragExtraMods;
        _dragExtraMods = const [];
        _link.batch(() {
          _link.buttonUp(deskButtonLeft, 1, x, y);
          _modsUpExtra(added);
        });
    }
  }

  /// 仅为硬件键盘当前尚未按住的修饰键补发 keyDown，返回本次新增按下的修饰键 HID 列表，
  /// 避免触摸点击/拖动/屏幕快捷键结束时误释放实体键盘仍在按住的修饰键。
  List<int> _modsDownExtra(Set<DeskMod> mods) {
    if (mods.isEmpty) return const [];
    final added = <int>[];
    var heldBits = _hardwareKeys.activeModBits;
    for (final mod in deskModPressOrder) {
      if (!mods.contains(mod)) continue;
      final hid = deskModHid(mod);
      if (_hardwareKeys.isModHeld(hid)) continue;
      heldBits |= deskModBit(mod);
      _link.keyDown(hid, heldBits);
      added.add(hid);
    }
    return added;
  }

  void _modsUpExtra(List<int> added) {
    if (added.isEmpty) return;
    var heldBits = _hardwareKeys.activeModBits;
    for (final hid in added) {
      heldBits |= deskHardwareModBit[hid] ?? 0;
    }
    for (final hid in added.reversed) {
      heldBits &= ~(deskHardwareModBit[hid] ?? 0);
      _link.keyUp(hid, heldBits);
    }
  }

  void _scheduleMove() {
    _moveFlusher.schedule();
  }

  void _syncInputLine() {
    _inputLine.value = (_link.sent, _link.confirmed);
  }

  void _noteInput() {
    _syncInputLine();
    // 仅局部刷新调试面板的事件列表，避免打开连接状态后每次滑动/触控触发整页 setState 掉帧。
    if (_debugOpen) _logTick.value++;
  }

  void _kickSend() {
    _sendTail = _sendTail.then((_) => _drainPackets());
    // 测试里没有确认号，周期重发会让 pumpAndSettle 停不下来。
    // 接收停了（断开、锁屏、切后台）就不会再有确认号，不重发；再开始时 _link.reset() 清掉没确认的
    if (_link.needsRetry && _receiverAvailable && _up) _armRetry();
  }

  void _armRetry() {
    if (_retry != null) return;
    _retry = Timer(const Duration(milliseconds: 100), () {
      _retry = null;
      if (!mounted || !_up) return;
      if (!_link.needsRetry && !_link.hasFreshMove) return;
      _link.retransmit();
    });
  }

  Future<void> _drainPackets() async {
    while (_packets.isNotEmpty) {
      final packet = _packets.removeAt(0);
      if (_statsSub == null) continue;
      try {
        await _receiver.sendInput(packet);
      } on PlatformException {
        // 接收还没起来。必达事件留在未确认列表里，下一次重发。
      }
    }
  }

  void _holdFeedback() {
    if (_observeOnly) return;
    unawaited(HapticFeedback.lightImpact());
  }

  void _saveBarPosition(bool landscape) {
    widget.model.updateSettings((s) {
      if (landscape) {
        s.deskToolbarLandscape = _anchorSide.value;
      } else {
        s.deskToolbarPortrait = _anchorTop.value;
      }
    });
  }

  void _saveBackPosition(bool landscape) {
    widget.model.updateSettings((s) {
      if (landscape) {
        s.deskBackLandscape = _backSide.value;
      } else {
        s.deskBackPortrait = _backTop.value;
      }
    });
  }

  void _saveStatusPosition(bool landscape) {
    widget.model.updateSettings((s) {
      if (landscape) {
        s.deskStatusLandscape = _statusSide.value;
      } else {
        s.deskStatusPortrait = _statusTop.value;
      }
    });
  }

  void _toggleOrientation() {
    final landscape =
        MediaQuery.orientationOf(context) == Orientation.landscape;
    final next = !landscape;
    widget.model.updateSettings((s) => s.deskLandscape = next);
    unawaited(lockDeskOrientation(next));
    setState(() {});
  }

  void _toggleShortcuts() {
    setState(() => _chrome.toggleShortcuts());
  }

  void _resetZoom() {
    _pointer(() {
      _gestures.viewport.zoom = deskMinZoom;
      _gestures.viewport.panX = 0;
      _gestures.viewport.panY = 0;
      _hideViewportHud();
    });
  }

  void _hideViewportHud() {
    _viewportHudTimer?.cancel();
    _viewportHudTimer = null;
    _viewportHudVisible = false;
  }

  void _pingViewportHud() {
    if (_gestures.viewport.zoom <= 1.01) {
      _hideViewportHud();
      return;
    }
    _viewportHudVisible = true;
    _viewportHudTimer?.cancel();
    _viewportHudTimer = Timer(_viewportHudHold, () {
      _viewportHudTimer = null;
      if (!mounted) return;
      _viewportHudVisible = false;
      _frame.value++;
    });
  }

  void _hideChrome() {
    _chromeHideHintTimer?.cancel();
    setState(() {
      _chromeHidden = true;
      _chromeHideHint = true;
      _toolbarOpen = false;
      _debugOpen = false;
    });
    _chromeHideHintTimer = Timer(_chromeHideHintHold, () {
      _chromeHideHintTimer = null;
      if (!mounted) return;
      setState(() => _chromeHideHint = false);
    });
  }

  void _restoreChrome() {
    if (!_chromeHidden) return;
    _chromeHideHintTimer?.cancel();
    _chromeHideHintTimer = null;
    setState(() {
      _chromeHidden = false;
      _chromeHideHint = false;
    });
  }

  bool get _canForwardHardwareKeysBase {
    if (!mounted || _stopped || _background || _inactive) return false;
    if (_observeOnly || _debugOpen || _macLocked) return false;
    if (_hintOpen || !widget.model.settings.deskGesturesSeen) return false;
    if (!_stats.video) return false;
    if (ModalRoute.of(context)?.isCurrent == false) return false;
    return true;
  }

  bool get _canForwardHardwareKeys =>
      _canForwardHardwareKeysBase && !_keyboard.hasFocus;

  /// 外接物理键盘在隐藏 TextField 占焦点期间（如点虚拟屏「聚焦」后）按下 Esc、方向键、功能键或带修饰键组合键时，
  /// 这些按键不会经 IME 生成文本，主动交还焦点并走原生 HID 直通以免锁死物理键盘操控。
  bool _shouldBypassImeForHardwareKey(KeyEvent event) {
    final hw = HardwareKeyboard.instance;
    if (hw.isControlPressed || hw.isAltPressed || hw.isMetaPressed) {
      return true;
    }
    final key = event.logicalKey;
    return key == LogicalKeyboardKey.escape ||
        key == LogicalKeyboardKey.arrowUp ||
        key == LogicalKeyboardKey.arrowDown ||
        key == LogicalKeyboardKey.arrowLeft ||
        key == LogicalKeyboardKey.arrowRight ||
        key == LogicalKeyboardKey.home ||
        key == LogicalKeyboardKey.end ||
        key == LogicalKeyboardKey.pageUp ||
        key == LogicalKeyboardKey.pageDown ||
        (key.keyId >= LogicalKeyboardKey.f1.keyId &&
            key.keyId <= LogicalKeyboardKey.f12.keyId);
  }

  void _focusStageIfIdle() {
    if (!mounted || _keyboard.hasFocus) return;
    if (ModalRoute.of(context)?.isCurrent == false) return;
    if (!_stageFocus.hasFocus) {
      _stageFocus.requestFocus();
    }
  }

  void _releaseHardwareKeys() {
    if (!_hardwareKeys.hasPressed) return;
    _hardwareKeys.releaseAll(_link);
    _noteInput();
  }

  ({Set<DeskMod> once, Set<DeskMod> locked}) _consumeSoftModsSplit() {
    final once = <DeskMod>{};
    final locked = <DeskMod>{};
    for (final mod in DeskMod.values) {
      switch (_mods.mode(mod)) {
        case DeskModMode.once:
          once.add(mod);
        case DeskModMode.locked:
          locked.add(mod);
        case DeskModMode.off:
          break;
      }
    }
    _mods.consume();
    return (once: once, locked: locked);
  }

  void _markHardwareEventConsumed(KeyEvent event) {
    if (_consumedHardwareEvents.length >= 16) {
      _consumedHardwareEvents.clear();
    }
    _consumedHardwareEvents.add(event);
  }

  bool _onHardwareKey(KeyEvent event) {
    if (!mounted) return false;
    if (ModalRoute.of(context)?.isCurrent == false) return false;
    if (event is KeyDownEvent && event.logicalKey == LogicalKeyboardKey.keyT) {
      final hw = HardwareKeyboard.instance;
      if (hw.isControlPressed && hw.isAltPressed && hw.isMetaPressed) {
        _hardwareKeys.swallowLocalShortcut(event.physicalKey, _link);
        if (_chromeHidden) {
          _restoreChrome();
        } else {
          _hideChrome();
        }
        _noteInput();
        _markHardwareEventConsumed(event);
        return true;
      }
    }
    if (!_canForwardHardwareKeys) {
      if (_keyboard.hasFocus &&
          _canForwardHardwareKeysBase &&
          _shouldBypassImeForHardwareKey(event)) {
        _keyboard.unfocus();
      } else {
        return false;
      }
    }
    final hadOnceMods = DeskMod.values.any(
      (mod) => _mods.mode(mod) == DeskModMode.once,
    );
    final handled = _hardwareKeys.handle(
      event,
      link: _link,
      physicalKeysPressed: HardwareKeyboard.instance.physicalKeysPressed,
      consumeSoftMods: _mods.any ? _consumeSoftModsSplit : null,
      onLog: (label) => _log.add(DeskKeyEvent(label)),
      onRepeatEmitted: _noteInput,
    );
    if (!handled) return false;
    _markHardwareEventConsumed(event);
    _noteInput();
    if (hadOnceMods &&
        !DeskMod.values.any((mod) => _mods.mode(mod) == DeskModMode.once) &&
        mounted) {
      setState(() {});
    }
    return true;
  }

  KeyEventResult _onStageKeyEvent(FocusNode node, KeyEvent event) {
    if (_consumedHardwareEvents.remove(event)) {
      return KeyEventResult.handled;
    }
    return KeyEventResult.ignored;
  }

  void _setObserveOnly(bool on) {
    if (_observeOnly == on) return;
    setState(() {
      _observeOnly = on;
      if (on) _marks.clear();
    });
    if (on) {
      _keyboard.unfocus();
      unawaited(_releaseHeld());
    } else {
      _focusStageIfIdle();
    }
  }

  void _setTrackpadFromHint(bool trackpad) {
    widget.model.updateSettings((s) => s.deskTrackpad = trackpad);
    setState(() {
      if (!_observeOnly) _gestures.trackpad = trackpad;
    });
  }

  void _toggleDebug() {
    setState(() {
      _debugOpen = !_debugOpen;
      _toolbarOpen = false;
    });
    if (_debugOpen) {
      _releaseHardwareKeys();
      if (_keyboard.hasFocus) _keyboard.unfocus();
    } else {
      _focusStageIfIdle();
    }
  }

  void _toggleToolbar(bool landscape) {
    setState(() {
      _toolbarOpen = !_toolbarOpen;
      if (!_toolbarOpen) return;
      final anchor =
          (landscape ? _anchorSide : _anchorTop).value ?? const Offset(1, 0);
      _toolbarToggleAlignment = Alignment(
        anchor.dx > 0.5 ? 1 : -1,
        anchor.dy > 0.5 ? 1 : -1,
      );
      _debugOpen = false;
    });
  }

  VoidCallback _toolbarAction(VoidCallback action) => () {
    setState(() => _toolbarOpen = false);
    action();
  };

  Future<void> _showSettings() async {
    _releaseHardwareKeys();
    _keyboard.unfocus();
    final help = await showDeskSettings(
      context,
      widget.model,
      observeOnly: _observeOnly,
      onObserveOnlyChanged: _setObserveOnly,
      shielded: _shieldState,
      onShieldChanged: _shieldSupported ? _setShield : null,
      onHideChrome: _hideChrome,
      forgetPasswords: () async {
        _pendingSave = null;
        await _passwords.forgetAll();
        await _checkSaved();
      },
    );
    if (!mounted) return;
    setState(() {
      _gestures.trackpad = !_observeOnly && widget.model.settings.deskTrackpad;
      if (help == true) _hintOpen = true;
    });
    if (help != true) _focusStageIfIdle();
  }

  Future<bool> _setShield(bool on) async {
    final rpc = _rpcNow;
    if (rpc == null || !_up || !_shieldSupported) {
      throw const PhoneError(PhoneError.notConnected);
    }
    if (_shieldBusy) return _shieldState.value;
    final gen = _gen;
    if (mounted) {
      setState(() => _shieldBusy = true);
    } else {
      _shieldBusy = true;
    }
    try {
      final result = await rpc.call('desk.shield', {'on': on});
      final actual = result['shielded'] == true;
      if (mounted && gen == _gen) {
        _shieldState.value = actual;
        setState(() {});
      }
      return actual;
    } finally {
      if (mounted) {
        setState(() => _shieldBusy = false);
      } else {
        _shieldBusy = false;
      }
    }
  }

  /// 右上角胶囊快捷开关屏幕保护：未开启时一键立即开启，已开启时先二次确认防止误触暴露实体屏。
  Future<void> _onPillShieldTap() async {
    if (_shieldBusy || !_up || !_shieldSupported) return;
    final gen = _gen;
    final turningOff = _shieldState.value;
    if (turningOff) {
      _releaseHardwareKeys();
      _keyboard.unfocus();
      final l = context.l10n;
      final confirmed = await showPosseConfirm(
        context,
        title: l.deskShieldOffConfirmTitle,
        body: l.deskShieldOffConfirmBody,
        confirm: l.deskShieldOffConfirmAction,
        tone: ConfirmTone.warning,
      );
      if (!mounted) return;
      _focusStageIfIdle();
      if (!confirmed ||
          gen != _gen ||
          !_up ||
          !_shieldSupported ||
          !_shieldState.value) {
        return;
      }
    }
    try {
      final actual = await _setShield(!turningOff);
      if (!mounted || gen != _gen) return;
      final l = context.l10n;
      _note(actual ? l.deskShieldEnabledNote : l.deskShieldDisabledNote);
    } on Object catch (error) {
      if (!mounted || gen != _gen) return;
      _note(friendlyError(error, context.l10n));
    }
  }

  void _dismissHint() {
    if (!widget.model.settings.deskGesturesSeen) {
      widget.model.updateSettings((s) => s.deskGesturesSeen = true);
    }
    setState(() => _hintOpen = false);
    _focusStageIfIdle();
  }

  Future<void> _onBeforeRpcClose(PhoneRpc closingRpc) async {
    if (_handedOff || !identical(closingRpc, _rpcNow)) return;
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

  void _followComputer() {
    if (!mounted || _handedOff || _stopped || _background) return;
    final rpc = widget.model.rpc;
    final host = _autoHost;
    final sameComputer =
        _warm.openedComputerKey == null ||
        _computerKey == _warm.openedComputerKey;
    // 同台电脑断链重连期间且已有冻结末帧与 resumeToken：保持冻结画面进入 resuming，不清空纹理。
    if (rpc == null &&
        sameComputer &&
        widget.model.link != null &&
        !widget.model.disconnected &&
        widget.model.settings.deskWatch &&
        _texture != null &&
        _warm.hasFrame &&
        _warm.resumeToken != null) {
      if (_warm.phase != DeskSessionPhase.resuming) {
        _warm.enterResuming(onSlow: () {
          if (mounted) setState(() {});
        });
        setState(() {});
      }
      return;
    }
    // 同台电脑换上新 RPC（重连或 WS→QUIC 热升级）且持有 resumeToken：原地 desk.resume + rekey。
    if (rpc != null &&
        !identical(rpc, _rpcNow) &&
        sameComputer &&
        _texture != null &&
        _warm.resumeToken != null &&
        (_warm.phase == DeskSessionPhase.live ||
            _warm.phase == DeskSessionPhase.resuming)) {
      unawaited(_enqueue(() => _resumeCrossConnBody(rpc)));
      return;
    }
    if (identical(rpc, _rpcNow) && host == _hostNow) return;
    if (rpc == null && _rpcNow == null) return;
    unawaited(_enqueue(() => _ensureBody(force: false)));
  }

  void _keyboardChanged() {
    final up = _keyboard.hasFocus;
    if (up) {
      _releaseHardwareKeys();
      if (_typing.reopened(_input.text) case final pad?) _input.value = pad;
    } else {
      _hadSystemKeyboard = false;
      _focusStageIfIdle();
    }
    if (!mounted || up == _keyboardUp) return;
    setState(() {
      _keyboardUp = up;
      if (up) _toolbarOpen = false;
    });
  }

  void _setBackground(bool background) {
    if (_handedOff || _background == background) return;
    _background = background;
    if (background) {
      _lockRetry?.cancel();
      _lockRetry = null;
      _spotlightTimer?.cancel();
      _spotlightTimer = null;
      _lanCheck?.cancel();
      _lanCheck = null;
      unawaited(_enqueue(_pauseBody));
    } else {
      _warm.cancelFallback();
      if (!_stopped) {
        unawaited(_enqueue(_resumeFromBackgroundBody));
      }
    }
    if (mounted) setState(() {});
  }

  Future<void> _pauseReceiver() async {
    if (!_receiverAvailable) return;
    try {
      await _receiver.pause();
    } on Object {
      // 旧平台或测试替身未实现 pause 时忽略
    }
  }

  Future<void> _resumeReceiver() async {
    if (!_receiverAvailable) return;
    try {
      await _receiver.resume();
    } on Object {
      // 旧平台或测试替身未实现 resume 时忽略
    }
  }

  Future<int> _rekeyOrStartReceiver({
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
    if (reuseTexture && _texture != null) {
      try {
        return await _receiver.rekey(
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
        // 降级到 stop + start
      }
    }
    await _stopReceiver(clearWarm: false);
    return _receiver.start(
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

  Future<void> _pauseBody() async {
    if (_handedOff) return;
    if (_warm.canWarmPause && _up && _texture != null && _rpcNow != null) {
      _virtualDebouncer.reset();
      await _releaseHeld();
      if (!mounted || _handedOff || !_background) return;
      _warm.enterPaused(
        onFallbackExpire: (epoch) {
          unawaited(_enqueue(() => _expireWarmPauseBody(epoch)));
        },
      );
      final rpc = _rpcNow;
      if (rpc != null) {
        try {
          await rpc.call(
            'desk.pause',
            const {'paused': true},
            timeout: const Duration(milliseconds: 1500),
          );
        } on Object {
          // 网络已断时 Mac 自动转入 Detached 宽限，无需报错
        }
      }
      await _pauseReceiver();
      if (mounted) setState(() {});
      return;
    }
    _restoreVirtualOnResume = _displays.watchingVirtual;
    _virtualDebouncer.reset();
    _lastVirtualViewport = null;
    _gen++;
    _tsPeerRouteEpoch++;
    _warm.reset();
    await _releaseHeld();
    await _dropDesk(unsubscribe: true);
    await _stopReceiver();
    _keys = null;
    if (!mounted) return;
    setState(() {
      _up = false;
      _texture = null;
    });
  }

  Future<void> _expireWarmPauseBody(int epoch) async {
    if (!mounted ||
        _handedOff ||
        !_background ||
        _warm.phase != DeskSessionPhase.paused ||
        _warm.pauseEpoch != epoch) {
      return;
    }
    _restoreVirtualOnResume = _displays.watchingVirtual;
    _virtualDebouncer.reset();
    _lastVirtualViewport = null;
    _gen++;
    _tsPeerRouteEpoch++;
    _warm.reset();
    await _dropDesk(unsubscribe: true);
    await _stopReceiver();
    _closeTsBridge();
    _keys = null;
    if (!mounted) return;
    setState(() {
      _up = false;
      _texture = null;
    });
  }

  Future<void> _resumeFromBackgroundBody() async {
    _warm.cancelFallback();
    if (!mounted || _handedOff || _stopped || _background) return;
    if (_warm.phase != DeskSessionPhase.paused &&
        _warm.phase != DeskSessionPhase.resuming) {
      await _ensureBody(force: true);
      return;
    }
    final switchedOrOff =
        widget.model.disconnected ||
        !widget.model.settings.deskWatch ||
        (_warm.openedComputerKey != null &&
            _computerKey != _warm.openedComputerKey);
    if (switchedOrOff) {
      _warm.reset();
      await _ensureBody(force: true);
      return;
    }
    _warm.enterResuming(onSlow: () {
      if (mounted) setState(() {});
    });
    if (mounted) setState(() {});

    // 等待主控链路完成前后台探活或重连收敛，判断走同 RPC 解除暂停还是跨连接 desk.resume。
    final activeLink = widget.model.link;
    if (activeLink != null) {
      try {
        await activeLink.wake().timeout(const Duration(milliseconds: 2500));
      } on Object {
        // 探活超时时直接以当前 rpc 状态继续处理
      }
    }
    if (!mounted || _handedOff || _stopped || _background) return;

    final currentRpc = widget.model.rpc;
    if (currentRpc == null) {
      // 主连接仍在重连中：保持冻结末帧，待 _followComputer 收到新 rpc 后执行 desk.resume。
      return;
    }
    if (identical(currentRpc, _rpcNow) && _deskSub != null) {
      try {
        await currentRpc.call(
          'desk.pause',
          const {'paused': false},
          timeout: const Duration(seconds: 2),
        );
        if (!mounted || _handedOff || _background) return;
        await _resumeReceiver();
        _warm.watchLinkAlive(
          onStalled: () {
            if (!mounted || _handedOff || _background) return;
            unawaited(_enqueue(_retargetWarmBody));
          },
        );
        return;
      } on Object {
        if (!mounted || _handedOff || _background) return;
        final latestRpc = widget.model.rpc;
        if (latestRpc == null) return;
        if (!identical(latestRpc, _rpcNow) && _warm.resumeToken != null) {
          await _resumeCrossConnBody(latestRpc);
          return;
        }
        await _ensureBody(
          force: true,
          keepFrozenFrame: _warm.hasFrame && _texture != null,
        );
        return;
      }
    }
    if (_warm.resumeToken != null) {
      await _resumeCrossConnBody(currentRpc);
      return;
    }
    await _ensureBody(
      force: true,
      keepFrozenFrame: _warm.hasFrame && _texture != null,
    );
  }

  Future<void> _resumeCrossConnBody(PhoneRpc nextRpc) async {
    if (!mounted || _handedOff || _stopped || _background) return;
    if (_warm.openedComputerKey != null &&
        _computerKey != _warm.openedComputerKey) {
      _warm.reset();
      await _ensureBody(force: true);
      return;
    }
    final token = _warm.resumeToken;
    if (token == null || token.isEmpty) {
      await _ensureBody(
        force: true,
        keepFrozenFrame: _warm.hasFrame && _texture != null,
      );
      return;
    }
    _warm.enterResuming(onSlow: () {
      if (mounted) setState(() {});
    });
    if (mounted) setState(() {});

    final savedInput = _link.exportState();
    final gen = ++_gen;
    _rpcNow = nextRpc;
    _hostNow = _autoHost;
    // 跨连接续接不发 desk.unsubscribe，旧挂接由 Mac 侧推 migrated 自然收尾。
    await _dropDesk(unsubscribe: false);
    if (!mounted || gen != _gen) return;

    final udp = await deskDirectHostForUrl(
      widget.model.connectedUrl,
      _sameComputerHosts(),
    );
    if (!mounted || gen != _gen) return;
    _noDirect = udp == null;
    _lanHost = udp == null || udp == _hostNow ? null : udp;
    final pixels = _screenPixels();
    final RpcStream stream;
    try {
      stream = await nextRpc.subscribe('desk.resume', {
        'token': token,
        'codecs': const ['hevc'],
        'width': pixels.$1,
        'height': pixels.$2,
      });
    } on Object {
      if (!mounted || gen != _gen) return;
      // token 过期或会话已结束（session_ended）：保留冻结末帧静默回退冷订阅。
      _warm.resumeToken = null;
      await _ensureBody(
        force: true,
        keepFrozenFrame: _warm.hasFrame && _texture != null,
      );
      return;
    }
    final ended = Completer<void>();
    void signalEnd() {
      if (!ended.isCompleted) ended.complete();
    }

    _deskEnded = ended.future;
    _deskSub = stream;
    _deskFrames = stream.frames.listen(
      (frame) {
        if (frame['type'] == 'end') signalEnd();
        if (mounted && gen == _gen) {
          unawaited(
            _enqueue(
              () => _onDeskFrame(
                frame,
                gen,
                nextRpc,
                preservedInput: savedInput,
              ),
            ),
          );
        }
      },
      onError: (Object error) {
        signalEnd();
        if (mounted && gen == _gen) {
          if (error is RpcException && error.code == 'session_ended') {
            _warm.resumeToken = null;
            unawaited(
              _enqueue(
                () => _ensureBody(
                  force: true,
                  keepFrozenFrame: _warm.hasFrame && _texture != null,
                ),
              ),
            );
            return;
          }
          unawaited(_enqueue(() => _onDeskError(error, gen)));
        }
      },
      onDone: signalEnd,
    );
  }

  /// 同 RPC 恢复后短时未收到 UDP 包（如后台切了 Wi-Fi/5G）：复用现有密钥与纹理原地重选路。
  Future<void> _retargetWarmBody() async {
    if (!mounted || _handedOff || _background || !_up) return;
    final gen = _gen;
    final udp = await deskDirectHostForUrl(
      widget.model.connectedUrl,
      _sameComputerHosts(),
    );
    if (!mounted || gen != _gen) return;
    _noDirect = udp == null;
    _lanHost = udp == null || udp == _hostNow ? null : udp;
    _punchAsked = false;
    await _retargetBody();
  }

  /// 帧率和码率只刷新胶囊。出画面、画面尺寸变了才重建整页（顶栏和比例）。
  void _onStats(DeskStats stats) {
    if (!mounted) return;
    if (_link.noteAck(stats.ack)) _syncInputLine();
    final warmChanged = _warm.noteStats(stats);
    final relayout =
        warmChanged ||
        stats.video != _stats.video ||
        stats.width != _stats.width ||
        stats.height != _stats.height ||
        stats.view != _stats.view;
    _stats = stats;
    final streamRtt = stats.rtt;
    if (streamRtt == null) {
      _deskLatency = null;
      _deskLatencyAt = null;
    } else {
      final now = DateTime.now();
      if (_deskLatency == null ||
          _deskLatencyAt == null ||
          now.difference(_deskLatencyAt!) >= _deskLatencyRefresh) {
        _deskLatency = streamRtt;
        _deskLatencyAt = now;
      }
    }
    _statsTick.value = stats;
    if (stats.video) _consecutiveFails = 0;
    if (relayout) setState(() {});
    if (!_background &&
        !_preparingTsBridge &&
        stats.path == 'tailscale' &&
        _tsBridgeTarget != null &&
        DateTime.now().difference(_tsPeerRouteCheckedAt) >=
            _tsPeerRouteRefreshInterval) {
      unawaited(
        _refreshTsPeerRoute(
          _tsBridgeTarget!.host,
          deskGen: _gen,
          tsSessionGen: _tsBridgeSessionGen,
        ),
      );
    }
    final public = stats.public;
    if (public != null && _relay != null && !_punchAsked) {
      _punchAsked = true;
      unawaited(_punch(public));
    }
  }

  /// 画面经中转到了之后打洞：把手机接收 socket 的公网地址经 desk.punch 交给 Mac，换回 Mac 出口的公网地址，
  /// 两边互发打洞包。打通了 Mac 改发直连，打不通照旧走中转。
  Future<void> _punch(String phone) async {
    final rpc = _rpcNow;
    final gen = _gen;
    if (rpc == null) return;
    try {
      final result = await rpc.call('desk.punch', {'addr': phone});
      final mac = result['addr'];
      if (!mounted || gen != _gen || mac is! String) return;
      await _receiver.punch(mac);
    } on Object {
      // 旧版电脑没有 desk.punch、中转没回探测，都照旧走中转。
    }
  }

  /// 订阅、退订和改 UDP 地址串行，避免停接收和开接收叠在一起。
  Future<void> _enqueue(Future<void> Function() body) {
    final run = _watchTail.then((_) async {
      if (!mounted) return;
      await body();
    });
    _watchTail = run.then((_) {}, onError: (_) {});
    return run;
  }

  Future<void> _closeWatch(Completer<void> closed) async {
    final watch = _watchTail;
    final sends = _sendTail;
    try {
      await watch;
      final stats = _statsSub;
      if (stats == null) return;
      await sends;
      await _drainPackets();
      await _dropDesk(unsubscribe: true, waitForEnd: true);
      await stats.cancel();
      await _stopReceiver();
      _closeTsBridge();
    } finally {
      deskWatchBarrier.clear(closed.future);
      if (!closed.isCompleted) closed.complete();
    }
  }

  Future<void> _ensure({bool force = false}) {
    return _enqueue(() => _ensureBody(force: force));
  }

  Future<void> _ensureBody({
    required bool force,
    bool keepFrozenFrame = false,
  }) async {
    if (_handedOff) return;
    if (_stopped && !force) return;
    if (force) {
      _stopped = false;
      _lockRetry?.cancel();
      _lockRetry = null;
    }
    _virtualDebouncer.reset();
    _lastVirtualViewport = null;
    // 没有桌面插件（测试）时先返回，不会去解析域名。
    if (!_receiverAvailable) {
      setState(() => _fail = 'no_plugin');
      return;
    }
    _statsSub ??= _receiver.stats().listen(_onStats);
    final rpc = widget.model.rpc;
    final host = _autoHost;
    if (rpc == null || host == null || host.isEmpty) {
      _gen++;
      _warm.reset();
      await _releaseHeld();
      await _dropDesk(unsubscribe: false);
      await _stopReceiver();
      _closeTsBridge();
      _keys = null;
      _readyPort = null;
      _rpcNow = null;
      _hostNow = null;
      if (!mounted) return;
      setState(() {
        _fail = null;
        _endNote = null;
        _noAccess = false;
        _macLocked = false;
        _shieldSupported = false;
        _shieldState.value = false;
        _indirect = false;
        _up = false;
        _texture = null;
      });
      return;
    }
    if (!force &&
        identical(rpc, _rpcNow) &&
        host == _hostNow &&
        _deskSub != null &&
        _fail == null &&
        _endNote == null &&
        !_indirect) {
      return;
    }
    final gen = ++_gen;
    final switchedComputer = !identical(rpc, _rpcNow) || host != _hostNow;
    if (switchedComputer) _consecutiveFails = 0;
    final preserveTexture = keepFrozenFrame && _texture != null && _warm.hasFrame;
    if (!preserveTexture) {
      _warm.enterConnecting(keepFrozenFrame: false);
    } else {
      _warm.enterResuming(onSlow: () {
        if (mounted) setState(() {});
      });
    }
    _rpcNow = rpc;
    _hostNow = host;
    if (!preserveTexture) {
      _stats = const DeskStats();
      _deskLatency = null;
      _deskLatencyAt = null;
      _statsTick.value = const DeskStats();
    }
    setState(() {
      if (!preserveTexture) {
        // 可能换了一台电脑，等这次订阅报来的屏
        _displayState.value = DeskDisplays.none;
        _lastDirectTap = null;
        _noAccess = false;
        _macLocked = false;
        _shieldSupported = false;
        _shieldState.value = false;
        _up = false;
        _texture = null;
      }
      _fail = null;
      _endNote = null;
      _indirect = false;
    });
    await _releaseHeld();
    if (!mounted || gen != _gen) return;
    await _dropDesk(unsubscribe: false);
    if (!preserveTexture) {
      await _stopReceiver(clearWarm: false);
    }
    if (switchedComputer && !preserveTexture) _closeTsBridge();
    _lastReadyFrame = null;
    _keys = null;
    _readyPort = null;
    if (!mounted || gen != _gen) return;
    final udp = await deskDirectHostForUrl(
      widget.model.connectedUrl,
      _sameComputerHosts(),
    );
    if (!mounted || gen != _gen) return;
    // 没有直连地址也先订阅：Mac 配了中转或内置 Tailscale 时 ready 里会带上，没有再提示
    _noDirect = udp == null;
    _lanHost = udp == null || udp == host ? null : udp;
    final pixels = _screenPixels();
    final RpcStream stream;
    try {
      stream = await rpc.subscribe(
        'desk.subscribe',
        deskSubscribeParams(
          widget.model.settings,
          _computerKey,
          width: pixels.$1,
          height: pixels.$2,
        ),
      );
    } on Object {
      if (!mounted || gen != _gen) return;
      _consecutiveFails++;
      setState(() => _fail = 'rpc');
      return;
    }
    // 请求在关闭页面时也可能已经发出，交给退出清理统一退订。
    final ended = Completer<void>();
    void signalEnd() {
      if (!ended.isCompleted) ended.complete();
    }

    _deskEnded = ended.future;
    _deskSub = stream;
    _deskFrames = stream.frames.listen(
      (frame) {
        if (frame['type'] == 'end') signalEnd();
        if (mounted && gen == _gen) {
          unawaited(_enqueue(() => _onDeskFrame(frame, gen, rpc)));
        }
      },
      onError: (Object error) {
        signalEnd();
        if (mounted && gen == _gen) {
          unawaited(_enqueue(() => _onDeskError(error, gen)));
        }
      },
      onDone: signalEnd,
    );
  }

  Future<void> _onDeskFrame(
    Map<String, Object?> frame,
    int gen,
    PhoneRpc rpc, {
    DeskInputLinkState? preservedInput,
  }) async {
    if (!mounted || gen != _gen) return;
    switch (frame['type']) {
      case 'ready':
        await _onReady(frame, gen, rpc, preservedInput: preservedInput);
      case 'state':
        if (!mounted) return;
        switch (frame['state']) {
          case 'no_accessibility':
            setState(() => _noAccess = true);
          case 'accessibility':
            setState(() => _noAccess = false);
          case 'locked':
            _releaseHardwareKeys();
            setState(() => _macLocked = true);
            unawaited(_checkSaved());
          case 'unlocked':
            _unlockGate.clear();
            _unlockTick?.cancel();
            setState(() => _macLocked = false);
            unawaited(_savePending());
          case 'shielded':
            _shieldState.value = true;
            setState(() {});
          case 'unshielded':
            _shieldState.value = false;
            setState(() {});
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
        }
      case 'displays':
        if (!mounted) return;
        final displays = DeskDisplays.parse(frame);
        // 换了在看的屏或窗口（手动切、窗口没了退回整块屏、锁屏改看主屏），
        // 原来的指针位置在新画面里没有意义
        if (displays.current != _displays.current ||
            displays.window?.id != _displays.window?.id) {
          _gestures.cursor = const DeskPoint(0.5, 0.5);
          _lastDirectTap = null;
        }
        setState(() {
          _displayState.value = displays;
          // 只要 Mac 侧虚拟屏仍存在就保持开关为开启态，避免切看物理屏时开关误显示为已关闭。
          _virtualActive = displays.virtualDisplay != null;
        });
        if (displays.gone) _note(context.l10n.deskWindowGone);
      case 'end':
        final reason = frame['reason'];
        await _finishWatch(gen, reason is String ? reason : '');
    }
  }

  /// 这台电脑的公钥：按它记上次看的屏，换地址、重新扫码都不变。
  String? get _computerKey => widget.model.offer?.publicKeyB64;

  bool get _canFitScreen =>
      _stats.video && _gestures.viewport.zoom > deskMinZoom;

  bool get _canPickView =>
      _displays.list.isNotEmpty || _canFitScreen || _virtualDisplaySupported;

  DeskVirtualDensity get _virtualDensity => parseDeskVirtualDensity(
    widget.model.settings.deskVirtualDensity[_computerKey],
  );

  bool get _virtualPrimary =>
      widget.model.settings.deskVirtualPrimary[_computerKey] ?? false;

  int get _effectiveVirtualFps {
    final saved = widget.model.settings.deskFps[_computerKey] ?? 0;
    if (saved > 0) return saved;
    return _fps120 ? 120 : 60;
  }

  ({int width, int height}) _virtualSizeForViewport(Size viewport) =>
      computePhoneVirtualDisplaySize(
        viewport,
        density: _virtualDensity,
        hiDPI: true,
      );

  DeskVirtualDisplaySpec _buildVirtualSpec(Size viewport) {
    final sz = _virtualSizeForViewport(viewport);
    return DeskVirtualDisplaySpec(
      width: sz.width,
      height: sz.height,
      hiDPI: true,
      refreshRate: _effectiveVirtualFps.toDouble(),
      primary: _virtualPrimary,
    );
  }

  void _scheduleVirtualSync(Size viewport, {bool immediate = false}) {
    if (!_virtualDisplaySupported || !_virtualActive || !_up || _background) {
      return;
    }
    if (viewport.width < 100 || viewport.height < 100) return;
    _lastVirtualViewport = viewport;
    final spec = _buildVirtualSpec(viewport);
    _virtualDebouncer.schedule(
      spec,
      (next) => unawaited(_applyVirtualSpec(next)),
      immediate: immediate,
    );
  }

  Future<void> _applyVirtualSpec(DeskVirtualDisplaySpec spec) async {
    final rpc = _rpcNow;
    final gen = _gen;
    if (rpc == null || !_up || !_virtualDisplaySupported) return;
    try {
      await rpc.call('desk.virtualDisplay', spec.toJson());
      if (!mounted || gen != _gen) return;
      _virtualDebouncer.markApplied(spec);
      if (spec.isDestroy) {
        setState(() => _virtualActive = false);
      } else {
        setState(() => _virtualActive = true);
      }
    } on Object catch (error) {
      if (!mounted || gen != _gen) return;
      _note(friendlyError(error, context.l10n));
      rethrow;
    }
  }

  Future<void> _setVirtualEnabled(bool enabled) async {
    if (!enabled) {
      _virtualDebouncer.cancel();
      _lastVirtualViewport = null;
      await _applyVirtualSpec(const DeskVirtualDisplaySpec.destroy());
      return;
    }
    final viewport = _lastStageSize ?? MediaQuery.sizeOf(context);
    _lastVirtualViewport = viewport;
    _virtualActionsDismissed = false;
    _resetZoom();
    await _applyVirtualSpec(_buildVirtualSpec(viewport));
  }

  Future<void> _setVirtualDensity(DeskVirtualDensity density) async {
    final key = _computerKey;
    if (key != null) {
      widget.model.updateSettings(
        (s) => s.deskVirtualDensity[key] = density.id,
      );
    }
    if (_virtualActive) {
      await _applyVirtualSpec(
        _buildVirtualSpec(_lastStageSize ?? MediaQuery.sizeOf(context)),
      );
    }
  }

  Future<void> _setVirtualPrimary(bool primary) async {
    final key = _computerKey;
    if (key != null) {
      widget.model.updateSettings((s) => s.deskVirtualPrimary[key] = primary);
    }
    if (_virtualActive) {
      await _applyVirtualSpec(
        _buildVirtualSpec(_lastStageSize ?? MediaQuery.sizeOf(context)),
      );
    }
  }

  Future<void> _moveActiveWindowToVirtual({
    int? windowId,
    String? label,
  }) async {
    final rpc = _rpcNow;
    final gen = _gen;
    if (rpc == null || !_up || !_moveActiveWindowSupported) {
      throw const PhoneError(PhoneError.notConnected);
    }
    if (_noAccess) {
      _note(context.l10n.deskNoAccessibility);
      throw StateError('no_accessibility');
    }
    await rpc.call(
      'desk.moveActiveWindow',
      windowId != null && windowId > 0 ? {'id': windowId} : const {},
    );
    if (mounted && gen == _gen) {
      _note(
        label != null && label.isNotEmpty
            ? context.l10n.deskVirtualMovedNamed(label)
            : context.l10n.deskVirtualMoved,
      );
    }
  }

  Future<void> _pickWindowToVirtual() async {
    final rpc = _rpcNow;
    final gen = _gen;
    if (rpc == null || !_up || !_moveActiveWindowSupported) return;
    if (_noAccess) {
      _note(context.l10n.deskNoAccessibility);
      return;
    }
    _releaseHardwareKeys();
    _keyboard.unfocus();
    final picked = await pickWindowToMoveToVirtual(
      context,
      windows: rpc.call('desk.windows', const {}).then(DeskWindow.parseList),
      generation: _watchGeneration,
    );
    if (!mounted || picked == null || gen != _gen || !identical(rpc, _rpcNow)) {
      _focusStageIfIdle();
      return;
    }
    _focusStageIfIdle();
    try {
      await _moveActiveWindowToVirtual(
        windowId: picked.id,
        label: picked.label,
      );
    } on Object catch (error) {
      if (mounted && gen == _gen) {
        _note(friendlyError(error, context.l10n));
      }
    }
  }

  /// 在虚拟屏内快捷呼出 Mac 聚焦搜索（⌘Space）并拉起手机键盘，空屏时可直接搜并启动 App。
  void _triggerSpotlight() {
    if (!_up || _observeOnly) return;
    if (_noAccess) {
      _note(context.l10n.deskNoAccessibility);
      return;
    }
    final hid = deskKeyHid['Space'];
    if (hid == null) return;
    // 先把鼠标移到虚拟屏中央以指向当前屏，再拉起手机输入法，最后延迟一帧发 ⌘Space，
    // 避免 _keyboardChanged 里的硬件键释放和系统聚焦快捷键相撞。
    _link.move(deskAxis(0.5), deskAxis(0.5));
    if (!_systemKeyboardActive) {
      _toggleKeyboard();
    }
    final gen = _gen;
    _spotlightTimer?.cancel();
    _spotlightTimer = Timer(const Duration(milliseconds: 80), () {
      if (!mounted ||
          !_up ||
          _observeOnly ||
          _background ||
          _macLocked ||
          _handedOff ||
          gen != _gen) {
        return;
      }
      _sendChordKey(hid, const {DeskMod.command});
      _noteInput();
    });
  }

  bool get _canShrinkToPip =>
      widget.onShrinkToPip != null &&
      _up &&
      _warm.canHandoff &&
      _rpcNow != null &&
      _deskSub != null &&
      _deskFrames != null &&
      _texture != null &&
      _keys != null;

  void _shrinkToPip() {
    if (_leaving || !_canShrinkToPip) return;
    final route = ModalRoute.of(context);
    if (route == null || !route.isCurrent) return;
    _releaseHardwareKeys();
    _keyboard.unfocus();
    _virtualDebouncer.reset();
    _lastVirtualViewport = null;
    _retry?.cancel();
    _retry = null;
    _lockRetry?.cancel();
    _lockRetry = null;
    _lanCheck?.cancel();
    _lanCheck = null;
    _spotlightTimer?.cancel();
    _spotlightTimer = null;
    _moveFlusher.cancel();
    // 交接前松开可能按住的键鼠并导出序号状态，保证接收方续接同一条订阅流的 InputOrder 序号。
    _link.release();
    final inputState = _link.exportState();
    _packets.clear();
    _link.reset();
    unawaited(_statsSub?.cancel());
    _statsSub = null;

    final handoff = DeskLiveHandoff(
      rpc: _rpcNow!,
      deskSub: _deskSub!,
      deskFrames: _deskFrames!,
      deskEnded: _deskEnded,
      receiver: _receiver,
      textureId: _texture!,
      keys: _keys!,
      displays: _displays,
      stats: _stats,
      nack: _nack,
      passwordEvent: _passwordEvent,
      fpsChoice: _fpsChoice,
      fps120: _fps120,
      resolutionChoice: _resolutionChoice,
      shieldSupported: _shieldSupported,
      shielded: _shieldState.value,
      virtualDisplaySupported: _virtualDisplaySupported,
      moveActiveWindowSupported: _moveActiveWindowSupported,
      virtualActive: _virtualActive,
      macLocked: _macLocked,
      noAccess: _noAccess,
      cursor: _gestures.cursor,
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
      openedComputerKey: _warm.openedComputerKey ?? _computerKey,
    );
    _warm.cancelTimers();
    _handedOff = true;
    _gen++;
    _up = false;
    _texture = null;
    _deskSub = null;
    _deskFrames = null;
    _deskEnded = null;
    _tsBridge = null;
    _tsBridgeTarget = null;
    _tsBridgeSessionGen = -1;
    // 立刻释放关闭栅栏，防止退栈动画期间切后台/锁屏导致 PiP._teardownStream 永久卡在 prev 上。
    final closed = _watchClosed;
    _watchClosed = null;
    if (closed != null) {
      deskWatchBarrier.clear(closed.future);
      if (!closed.isCompleted) closed.complete();
    }
    _beginExitSystemUi();
    widget.onShrinkToPip!(handoff);
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!handoff.consumed) unawaited(handoff.disposeIfUnused());
    });
    if (!route.isFirst) {
      Navigator.of(context).pop();
    } else {
      Navigator.maybePop(context);
    }
  }

  /// 悬浮工具条的「画面」：选一块屏或一个窗口。选的屏记下来，窗口不记（关掉就没了）。让 Mac 切过去，
  /// 切好了 Mac 推新的 displays，画面也换过来；新画面的大小、比例和原来的不一样，缩放回到 1 倍。
  Future<void> _pickView() async {
    final rpc = _rpcNow;
    if (rpc == null) return;
    _releaseHardwareKeys();
    _keyboard.unfocus();
    final key = _computerKey;
    final gen = _gen;
    final viewport = _lastStageSize ?? MediaQuery.sizeOf(context);
    final reportedVirt = _displays.virtualDisplay;
    final displayedVirtSize =
        reportedVirt != null &&
            reportedVirt.rect.width > 0 &&
            reportedVirt.rect.height > 0
        ? (
            width: reportedVirt.rect.width.round(),
            height: reportedVirt.rect.height.round(),
          )
        : _virtualSizeForViewport(viewport);
    final displayedVirtFps =
        reportedVirt != null && reportedVirt.refreshRate > 0
        ? reportedVirt.refreshRate.round()
        : _effectiveVirtualFps;
    final pick = await pickDeskView(
      context,
      _displays,
      windows: _displays.list.isNotEmpty
          ? rpc.call('desk.windows', const {}).then(DeskWindow.parseList)
          : null,
      generation: _watchGeneration,
      target: _displayState,
      onFitScreen: _canFitScreen ? _resetZoom : null,
      resolution: deskResolutionOffer(
        _resolutionChoice,
        widget.model.settings,
        key,
      ),
      onResolution: (value) => _resolution.choose(
        widget.model,
        key,
        value,
        call: (method, params) {
          if (!identical(rpc, _rpcNow) || gen != _gen) {
            throw const PhoneError(PhoneError.notConnected);
          }
          return rpc.call(method, params);
        },
      ),
      fps: deskFpsOffer(_fpsChoice, widget.model.settings, key),
      fpsChoices: _fps120 ? deskFpsChoices : const [60, 30, 15],
      onFps: (fps) => unawaited(
        chooseDeskFps(
          widget.model,
          key,
          fps,
          call: identical(rpc, _rpcNow) && gen == _gen ? rpc.call : null,
        ),
      ),
      virtualSupported: _virtualDisplaySupported,
      virtualActive: _virtualActive || _displays.virtualDisplay != null,
      virtualDensity: _virtualDensity,
      virtualPrimary: _virtualPrimary,
      virtualSize: displayedVirtSize,
      virtualFps: displayedVirtFps,
      onToggleVirtual: _virtualDisplaySupported ? _setVirtualEnabled : null,
      onVirtualDensity: _virtualDisplaySupported ? _setVirtualDensity : null,
      onVirtualPrimary: _virtualDisplaySupported ? _setVirtualPrimary : null,
      onMoveActiveWindow: _moveActiveWindowSupported
          ? _moveActiveWindowToVirtual
          : null,
    );
    if (!mounted || pick == null || gen != _gen || !identical(rpc, _rpcNow)) {
      _focusStageIfIdle();
      return;
    }
    _focusStageIfIdle();
    if (pick.window) {
      if (pick.id == _displays.window?.id) return;
    } else {
      if (pick.id == _displays.current && _displays.window == null) return;
      final pickedVirtual =
          _displays.virtualDisplay != null &&
          pick.id == _displays.virtualDisplay!.id;
      // 切到物理屏时保留已开启的虚拟屏，便于在多块物理屏与手机虚拟屏间自由往返；
      // 仅在显式关闭虚拟屏开关或退出远程桌面时才销毁虚拟屏。
      if (!pickedVirtual && key != null) {
        widget.model.updateSettings((s) => s.deskDisplays[key] = pick.id);
      }
      if (pickedVirtual && _lastStageSize != null) {
        _scheduleVirtualSync(_lastStageSize!, immediate: true);
      }
    }
    _resetZoom();
    try {
      await rpc.call(pick.window ? 'desk.window' : 'desk.display', {
        'id': pick.id,
      });
    } on Object {
      // 没在看了、连接断了：下次订阅照记下的屏开始
    }
  }

  /// 一键按从左到右顺序轮切下一块显示器（支持多物理屏与已开启的虚拟屏之间无缝往返）。
  Future<void> _cycleDisplay() async {
    final rpc = _rpcNow;
    final gen = _gen;
    if (rpc == null || !_up || !_displays.several) return;
    final ordered = [..._displays.list]
      ..sort((a, b) {
        final cmp = a.rect.left.compareTo(b.rect.left);
        return cmp != 0 ? cmp : a.id.compareTo(b.id);
      });
    if (ordered.length < 2) return;
    final currentIdx = ordered.indexWhere((d) => d.id == _displays.current);
    final next = ordered[(currentIdx + 1) % ordered.length];
    final key = _computerKey;
    if (!next.isVirtual && key != null) {
      widget.model.updateSettings((s) => s.deskDisplays[key] = next.id);
    }
    _resetZoom();
    try {
      await rpc.call('desk.display', {'id': next.id});
      if (!mounted || gen != _gen) return;
      _note(deskDisplayName(context.l10n, _displays, next));
      if (next.isVirtual &&
          _lastStageSize != null &&
          _lastVirtualViewport != _lastStageSize) {
        _scheduleVirtualSync(_lastStageSize!, immediate: true);
      }
    } on Object {
      // 忽略单次切屏失败
    }
  }

  /// 画面上方一句几秒后自己消失的提示。
  void _note(String text) {
    _noteTimer?.cancel();
    setState(() => _viewNote = text);
    _noteTimer = Timer(const Duration(seconds: 4), () {
      if (mounted) setState(() => _viewNote = null);
    });
  }

  Future<void> _onReady(
    Map<String, Object?> frame,
    int gen,
    PhoneRpc rpc, {
    DeskInputLinkState? preservedInput,
  }) async {
    final port = _jsonInt(frame['port']);
    final codec = frame['codec'];
    final nonceB64 = frame['nonceB64'];
    if (port == null || port < 1 || port > 65535 || nonceB64 is! String) {
      await _applyFail('capture_failed', gen);
      return;
    }
    if (codec != 'hevc') {
      await _applyFail('unsupported_codec', gen);
      return;
    }
    final Uint8List nonce;
    try {
      nonce = base64.decode(nonceB64);
    } on Object {
      await _applyFail('capture_failed', gen);
      return;
    }
    final DeskTrafficKeys keys;
    try {
      keys = deriveDeskKeys(
        recvKey: rpc.session.recvKey,
        sendKey: rpc.session.sendKey,
        nonce: nonce,
      );
    } on Object {
      await _applyFail('capture_failed', gen);
      return;
    }
    final host = _udpHost;
    final udpPort = _customPort ?? port;
    final relay = frame['relay'];
    final relayTokenB64 = frame['relayTokenB64'];
    _relay = relay is String && relay.isNotEmpty ? relay : null;
    _nack = frame['nack'] == true;
    _passwordEvent = frame['password'] == true;
    _fpsChoice = frame['fps'] == true;
    _fps120 = frame['fps120'] == true;
    _resolutionChoice = frame['resolution'] == true;
    _virtualDisplaySupported = frame['virtualDisplay'] == true;
    _moveActiveWindowSupported = frame['moveActiveWindow'] == true;
    final shieldSupported = frame['shield'] == true;
    final shielded = frame['shielded'] == true;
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
    _lastReadyFrame = Map<String, Object?>.of(frame);
    final tsLocalPort = await _prepareTsBridgeForFrame(frame, gen);
    if (!mounted || gen != _gen) return;
    if ((host == null || host.isEmpty) &&
        _relay == null &&
        tsLocalPort == null) {
      await _dropDesk(unsubscribe: true);
      if (mounted && gen == _gen) {
        setState(() {
          _shieldSupported = false;
          _shieldState.value = false;
          _indirect = true;
        });
      }
      return;
    }
    _shieldSupported = shieldSupported;
    _shieldState.value = shielded;
    _warm.applyReadyFrame(frame, computerKey: _computerKey);
    final isResumed = frame['resumed'] == true;
    final reuseTexture = _texture != null && (_warm.hasFrame || isResumed);
    _keys = keys;
    _readyPort = port;
    try {
      final id = await _rekeyOrStartReceiver(
        reuseTexture: reuseTexture,
        host: host,
        port: host == null ? null : udpPort,
        tsHost: tsLocalPort == null ? null : '127.0.0.1',
        tsPort: tsLocalPort,
        relay: _relay,
        relayToken: _relayToken,
        keyToPhone: keys.toPhone,
        keyToMac: keys.toMac,
        nack: _nack,
      );
      if (!mounted || gen != _gen) {
        await _stopReceiver();
        return;
      }
      _moveFlusher.cancel();
      if (isResumed && preservedInput != null) {
        _link.restoreState(preservedInput);
        if (_link.needsRetry) _link.retransmit();
      } else {
        _link.reset();
      }
      _syncInputLine();
      if (reuseTexture) {
        _warm.watchLinkAlive(
          onStalled: () {
            if (!mounted || _handedOff || _background) return;
            unawaited(_enqueue(_retargetWarmBody));
          },
        );
      } else {
        _warm.enterLive();
      }
      setState(() {
        _texture = id;
        _up = true;
        _fail = null;
        _endNote = null;
      });
      if (!isResumed && _restoreVirtualOnResume && _virtualDisplaySupported) {
        _restoreVirtualOnResume = false;
        _virtualActive = true;
        _scheduleVirtualSync(
          _lastStageSize ?? MediaQuery.sizeOf(context),
          immediate: true,
        );
      } else {
        _restoreVirtualOnResume = false;
      }
      // 局域网地址是猜的、中转或 Tailscale 也可能不通：hello 到不了时 Mac 要等 60 秒才放弃，这里早点说
      _lanCheck?.cancel();
      final guessed = _lanHost != null && _customHost == null;
      if (guessed || _relay != null || tsLocalPort != null) {
        final hasRemote = _relay != null || tsLocalPort != null;
        _lanCheck = Timer(Duration(seconds: hasRemote ? 10 : 5), () {
          if (!mounted || gen != _gen || _stats.video) return;
          final code = hasRemote ? 'route_unreachable' : 'lan_unreachable';
          unawaited(_enqueue(() => _applyFail(code, gen)));
        });
      }
    } on PlatformException catch (error) {
      if (!mounted || gen != _gen) return;
      await _applyFail(
        error.code == 'unsupported_codec'
            ? 'unsupported_codec'
            : 'capture_failed',
        gen,
      );
    }
  }

  Future<void> _onDeskError(Object error, int gen) async {
    if (!mounted || gen != _gen) return;
    final code = error is RpcException ? error.code : 'rpc';
    if (code == 'closed') {
      // 同台电脑持有 resumeToken 且已出帧时，不立即清空纹理报错，交给 _followComputer 走 desk.resume 原地续接。
      final canAwaitResume =
          widget.model.link != null &&
          !widget.model.disconnected &&
          widget.model.settings.deskWatch &&
          _texture != null &&
          _warm.hasFrame &&
          _warm.resumeToken != null &&
          (_warm.openedComputerKey == null ||
              _computerKey == _warm.openedComputerKey);
      if (canAwaitResume) {
        await _dropDesk(unsubscribe: false);
        _warm.enterResuming(onSlow: () {
          if (mounted) setState(() {});
        });
        if (mounted) setState(() {});
        return;
      }
      _gen++;
      _warm.enterFailed();
      await _releaseHeld();
      await _dropDesk(unsubscribe: false);
      await _stopReceiver();
      _closeTsBridge();
      _lastReadyFrame = null;
      _keys = null;
      if (!mounted) return;
      setState(() {
        _up = false;
        _texture = null;
        _shieldSupported = false;
        _shieldState.value = false;
        _fail = 'disconnected';
      });
      return;
    }
    await _releaseHeld();
    await _applyFail(code, gen);
  }

  Future<void> _finishWatch(int gen, String reason) async {
    if (!mounted || gen != _gen) return;
    if (reason == 'migrated') return;
    _gen++;
    _warm.reset();
    _virtualDebouncer.reset();
    _lastVirtualViewport = null;
    _lockRetry?.cancel();
    _lockRetry = null;
    await _releaseHeld();
    await _dropDesk(unsubscribe: false);
    await _stopReceiver();
    _closeTsBridge();
    _lastReadyFrame = null;
    _keys = null;
    _readyPort = null;
    if (!mounted) return;
    setState(() {
      _up = false;
      _texture = null;
      _fail = null;
      _macLocked = false;
      _shieldSupported = false;
      _shieldState.value = false;
      _endNote = reason;
      if (reason == 'stopped') _stopped = true;
    });
    if (reason == 'locked' && !_stopped && !_background) _armLockRetry();
  }

  Future<void> _applyFail(String code, int gen) async {
    if (!mounted || gen != _gen) return;
    _gen++;
    _warm.enterFailed();
    _virtualDebouncer.reset();
    _lastVirtualViewport = null;
    _lockRetry?.cancel();
    _lockRetry = null;
    // ready 之后失败时采集已经在跑，要退订才会停。
    await _dropDesk(unsubscribe: true);
    await _stopReceiver();
    _closeTsBridge();
    _lastReadyFrame = null;
    _keys = null;
    if (!mounted) return;
    if (code != 'permission_screen' &&
        code != 'locked' &&
        code != 'no_plugin') {
      _consecutiveFails++;
    }
    setState(() {
      _fail = code;
      _endNote = null;
      _shieldSupported = false;
      _shieldState.value = false;
      _up = false;
      _texture = null;
    });
    if (code == 'locked' && !_stopped && !_background) _armLockRetry();
  }

  bool get _hasManualOverrides {
    if (_custom) return true;
    final key = _computerKey;
    if (key == null) return false;
    final s = widget.model.settings;
    return (s.deskResolution[key] ?? 0) != 0 || (s.deskFps[key] ?? 0) != 0;
  }

  void _fallbackAndRetry() {
    _customHost = null;
    _customPort = null;
    final key = _computerKey;
    if (key != null) {
      widget.model.updateSettings((s) {
        s.deskResolution.remove(key);
        s.deskFps.remove(key);
      });
    }
    _consecutiveFails = 0;
    unawaited(_ensure(force: true));
  }

  void _armLockRetry() {
    if (_lockRetry != null) return;
    _lockRetry = Timer(const Duration(seconds: 2), () {
      _lockRetry = null;
      if (!mounted || _stopped || _background) return;
      unawaited(_ensure(force: true));
    });
  }

  Future<void> _releaseHeld() async {
    _gestures.releaseGrace();
    _padGestures.releaseGrace();
    _hardwareKeys.releaseAll(_link);
    _link.release();
    await _sendTail;
    await _drainPackets();
  }

  Future<void> _dropDesk({
    required bool unsubscribe,
    bool waitForEnd = false,
  }) async {
    final frames = _deskFrames;
    final sub = _deskSub;
    final ended = _deskEnded;
    _deskFrames = null;
    _deskSub = null;
    _deskEnded = null;
    if (unsubscribe && waitForEnd) await _unsubscribe(ended);
    await frames?.cancel();
    await sub?.cancel();
    if (unsubscribe && !waitForEnd) await _unsubscribe();
  }

  Future<void> _unsubscribe([Future<void>? ended]) async {
    final rpc = _rpcNow;
    if (rpc == null) return;
    try {
      await rpc.call(
        'desk.unsubscribe',
        const {},
        timeout: ended == null
            ? const Duration(seconds: 20)
            : const Duration(seconds: 2),
      );
      // 退订回执只确认发出了停止信号，Mac 释放采集后才推 end。
      if (ended != null) await ended.timeout(const Duration(seconds: 2));
    } on Object {
      // 连接可能已经没了，或旧电脑没来得及发结束通知。
    }
  }

  Future<void> _stopReceiver({bool clearWarm = true}) async {
    _punchAsked = false;
    if (clearWarm) {
      _warm.hasFrame = false;
      _warm.linkAlive = false;
    }
    // 接收停了不会再来统计：留着最后一份 video 为真，页面会以为还在播，黑屏不出提示
    if (mounted) {
      _stats = const DeskStats();
      _statsTick.value = const DeskStats();
    }
    if (!_receiverAvailable) return;
    try {
      await _receiver.stop();
    } on PlatformException {
      // 已经停过。
    }
  }

  (int, int) _screenPixels() {
    final size = MediaQuery.sizeOf(context);
    final ratio = MediaQuery.devicePixelRatioOf(context);
    var width = (size.width * ratio).round();
    var height = (size.height * ratio).round();
    if (width < 1) width = 1;
    if (height < 1) height = 1;
    return (width, height);
  }

  void _useAddress(String host, int? port) {
    final auto = _autoHost;
    final sameHost = auto != null && host == auto;
    if (sameHost && port == null) {
      _customHost = null;
      _customPort = null;
    } else {
      _customHost = sameHost ? null : host;
      _customPort = port;
    }
    unawaited(_enqueue(_retargetBody));
  }

  Future<void> _retargetBody() async {
    final keys = _keys;
    final host = _udpHost;
    final port = _customPort ?? _readyPort;
    if (!_up || keys == null || port == null) return;
    final gen = _gen;
    int? tsLocalPort;
    if (_customHost != null) {
      _closeTsBridge();
    } else if (_lastReadyFrame case final ready?) {
      tsLocalPort = await _prepareTsBridgeForFrame(ready, gen);
      if (!mounted || gen != _gen) return;
    }
    if ((host == null || host.isEmpty) &&
        _relay == null &&
        tsLocalPort == null) {
      return;
    }
    try {
      final id = await _rekeyOrStartReceiver(
        reuseTexture: _texture != null && _warm.hasFrame,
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
      if (!mounted || gen != _gen) {
        await _stopReceiver();
        return;
      }
      if (mounted) setState(() => _texture = id);
    } on PlatformException catch (error) {
      if (!mounted || gen != _gen) return;
      await _applyFail(
        error.code == 'unsupported_codec'
            ? 'unsupported_codec'
            : 'capture_failed',
        gen,
      );
    }
  }

  final _pointerClock = DeskPointerClock();

  Duration get _now => _watch.elapsed;

  Duration _pointerTime(PointerEvent event) =>
      _pointerClock.sample(event.timeStamp, _now);

  double get _aspect {
    if (_stats.width > 0 && _stats.height > 0) {
      return _stats.width / _stats.height;
    }
    return 16 / 9;
  }

  void _fitStage(double width, double height) {
    final aspect = _aspect;
    final prevW = _gestures.width;
    final prevH = _gestures.height;
    final prevAspect = _gestures.aspect;
    if (prevW == width && prevH == height && prevAspect == aspect) return;
    final from = fitContain(prevW, prevH, prevAspect);
    _gestures.resize(width, height, aspect);
    if (prevW > 1 && prevH > 1) {
      keepDesktopCenter(
        viewport: _gestures.viewport,
        from: from,
        to: _gestures.fit,
        fromView: Size(prevW, prevH),
        toView: Size(width, height),
      );
    }
  }

  void _onNativePosture(DeskNativePosture next) {
    if (!mounted || next == _nativePosture) return;
    setState(() => _nativePosture = next);
  }

  void _syncPadFromStage() {
    _padGestures.resize(_gestures.width, _gestures.height, _gestures.aspect);
    _padGestures.cursor = _gestures.cursor;
    _padGestures.viewport
      ..zoom = _gestures.viewport.zoom
      ..panX = _gestures.viewport.panX
      ..panY = _gestures.viewport.panY;
  }

  void _syncStageFromPad() {
    if (!_observeOnly) _gestures.cursor = _padGestures.cursor;
    _gestures.viewport
      ..zoom = _padGestures.viewport.zoom
      ..panX = _padGestures.viewport.panX
      ..panY = _padGestures.viewport.panY;
  }

  void _advancePad() {
    if (!_padGestures.needsTick) return;
    _syncPadFromStage();
    _padGestures.advance(_now);
    _syncStageFromPad();
  }

  void _syncTicker() {
    final need =
        _gestures.needsTick || _padGestures.needsTick || _marks.isNotEmpty;
    if (need) {
      if (!_ticker.isActive) _ticker.start();
    } else if (_ticker.isActive) {
      _ticker.stop();
    }
  }

  void _pointer(void Function() body) {
    final hadView = _canPickView;
    final prevZoom = _gestures.viewport.zoom;
    final prevPanX = _gestures.viewport.panX;
    final prevPanY = _gestures.viewport.panY;
    final prevCursor = _gestures.cursor;
    body();
    final viewChanged =
        _gestures.viewport.zoom != prevZoom ||
        _gestures.viewport.panX != prevPanX ||
        _gestures.viewport.panY != prevPanY ||
        _gestures.cursor.x != prevCursor.x ||
        _gestures.cursor.y != prevCursor.y;
    if (_gestures.viewport.zoom <= 1.01) {
      _hideViewportHud();
    } else if (viewChanged) {
      _pingViewportHud();
    }
    _frame.value++;
    _syncTicker();
    if (_toolbarOpen && hadView != _canPickView) setState(() {});
  }

  _Mark? _mark(int pointer) {
    for (final mark in _marks) {
      if (mark.pointer == pointer) return mark;
    }
    return null;
  }

  void _down(PointerDownEvent event) {
    _focusStageIfIdle();
    _pointer(() {
      _padGestures.releaseGrace();
      final local = event.localPosition;
      // 观察模式下统一按直接模式允许本地双指缩放和放大后单指平移视口，同时拦截所有远端事件。
      _gestures.trackpad = !_observeOnly && widget.model.settings.deskTrackpad;
      // 触控板模式或观察模式下不在手指下面画点
      final onPicture =
          !_observeOnly &&
          !_gestures.trackpad &&
          _gestures.map(local.dx, local.dy) != null;
      _gestures.down(event.pointer, local.dx, local.dy, _pointerTime(event));
      if (onPicture) _marks.add(_Mark(event.pointer, local));
    });
  }

  void _move(PointerMoveEvent event) {
    _pointer(() {
      final local = event.localPosition;
      _gestures.move(event.pointer, local.dx, local.dy, _pointerTime(event));
      final mark = _mark(event.pointer);
      if (mark == null || mark.fadeAt != null) return;
      mark.at = local;
      if (_gestures.dragging && _gestures.dragPointer == event.pointer) {
        mark.solid = true;
      }
    });
  }

  void _pointerUp(PointerUpEvent event) {
    _pointer(() {
      _gestures.up(
        event.pointer,
        event.localPosition.dx,
        event.localPosition.dy,
        _pointerTime(event),
      );
      final mark = _mark(event.pointer);
      if (mark == null || mark.fadeAt != null) return;
      mark.solid = false;
      mark.fadeAt = _now;
    });
    if (_keyboardVisible) setState(() {});
  }

  void _cancel(PointerCancelEvent event) {
    _pointer(() {
      _gestures.cancel(event.pointer, _pointerTime(event));
      final mark = _mark(event.pointer);
      if (mark == null || mark.fadeAt != null) return;
      mark.solid = false;
      mark.fadeAt = _now;
    });
  }

  void _padDown(PointerDownEvent event) {
    if (_observeOnly && !_chromeHidden) return;
    _focusStageIfIdle();
    _pointer(() {
      _gestures.releaseGrace();
      _syncPadFromStage();
      _padGestures.trackpad = true;
      _padGestures.down(
        event.pointer,
        event.localPosition.dx,
        event.localPosition.dy,
        _pointerTime(event),
      );
      _syncStageFromPad();
    });
  }

  void _padMove(PointerMoveEvent event) {
    if (_observeOnly && !_chromeHidden && !_padGestures.needsTick) return;
    _pointer(() {
      _syncPadFromStage();
      _padGestures.move(
        event.pointer,
        event.localPosition.dx,
        event.localPosition.dy,
        _pointerTime(event),
      );
      _syncStageFromPad();
    });
  }

  void _padUp(PointerUpEvent event) {
    if (_observeOnly && !_chromeHidden && !_padGestures.needsTick) return;
    _pointer(() {
      _syncPadFromStage();
      _padGestures.up(
        event.pointer,
        event.localPosition.dx,
        event.localPosition.dy,
        _pointerTime(event),
      );
      if (_observeOnly) _padGestures.releaseGrace();
      _syncStageFromPad();
    });
  }

  void _padCancel(PointerCancelEvent event) {
    if (_observeOnly && !_chromeHidden && !_padGestures.needsTick) return;
    _pointer(() {
      _syncPadFromStage();
      _padGestures.cancel(event.pointer, _pointerTime(event));
      _syncStageFromPad();
    });
  }

  void _togglePadOnly() {
    setState(() => _padOnly = !_padOnly);
  }

  /// 按完整修饰键按下 -> 主键按下/松开 -> 修饰键松开批次发送组合键，
  /// 确保依赖修饰键抬起确认的系统快捷键（如 ⌘Tab、⌘Space、⌃↓）在 macOS 稳定生效。
  void _sendChordKey(int hid, Set<DeskMod> mods) {
    final bits = deskModBits(mods) | _hardwareKeys.activeModBits;
    _link.batch(() {
      final added = _modsDownExtra(mods);
      _link.keyDown(hid, bits);
      _link.keyUp(hid, bits);
      _modsUpExtra(added);
    });
  }

  void _pressBackspace() {
    if (_observeOnly) return;
    final mods = _mods.consume();
    _sendChordKey(deskBackspaceHid, mods);
    setState(() => _log.add(DeskKeyEvent(deskChord(mods, '⌫'))));
    _noteInput();
  }

  void _typeDeckChar(String base, String shifted) {
    if (_observeOnly) return;
    final mods = _mods.consume();
    final hid = deskCharHid[base];
    if (hid != null) {
      // 发送原生 USB HID 键码（不走 CGEventKeyboardSetUnicodeString），让 Mac 端中英文输入法正常接管。
      _sendChordKey(hid, mods);
      _log.add(
        DeskKeyEvent(
          deskChord(mods, mods.contains(DeskMod.shift) ? shifted : base),
        ),
      );
      _noteInput();
      if (mounted) setState(() {});
      return;
    }
    final hasCommandLike = mods.any((mod) => mod != DeskMod.shift);
    if (hasCommandLike) {
      _link.text(base, deskModBits(mods));
      _log.add(DeskKeyEvent(deskChord(mods, base)));
    } else {
      final out = mods.contains(DeskMod.shift) ? shifted : base;
      _link.text(out, 0);
      _log.add(DeskTextEvent(out));
    }
    _noteInput();
    if (mounted) setState(() {});
  }

  /// ⌃ 加一个键，切空间、开调度中心用。只带 ⌃，不动快捷键栏上点过、锁着的修饰键。
  void _control(String key) {
    if (_observeOnly) return;
    final hid = deskKeyHid[key];
    if (hid == null) return;
    const mods = {DeskMod.control};
    _sendChordKey(hid, mods);
    _log.add(DeskKeyEvent(deskChord(mods, key)));
    _noteInput();
  }

  void _press(String key) {
    if (_observeOnly) return;
    if (deskSpaceKeys[key] case final arrow?) return _control(arrow);
    if (deskSystemShortcuts[key] case final combo?) {
      final hid = deskKeyHid[combo.key];
      if (hid == null) return;
      _sendChordKey(hid, combo.mods);
      _log.add(DeskKeyEvent(deskChord(combo.mods, combo.key)));
      _noteInput();
      return;
    }
    final hid = deskKeyHid[key];
    if (hid == null) return;
    final mods = _mods.consume();
    _sendChordKey(hid, mods);
    setState(() => _log.add(DeskKeyEvent(deskChord(mods, key))));
    _noteInput();
  }

  void _onTyped() {
    final (:deleted, added: text, :reset) = _typing.take(_input.value);
    // 给 _input 赋值会当场再进一次这个回调，DeskTyping 认得这一次
    if (reset != null) _input.value = reset;
    if (_observeOnly) return;
    if (deleted == 0 && text.isEmpty) return;
    if (deleted > 0) {
      _link.batch(() {
        for (var i = 0; i < deleted; i++) {
          _link.keyDown(deskBackspaceHid, 0);
          _link.keyUp(deskBackspaceHid, 0);
        }
      });
      _log.add(DeskKeyEvent(deleted == 1 ? '⌫' : '⌫×$deleted'));
    }
    if (text.isNotEmpty && _mods.any) {
      for (final rune in text.runes) {
        final mods = _mods.consume();
        final piece = String.fromCharCodes([rune]);
        _link.text(piece, deskModBits(mods));
        _log.add(DeskKeyEvent(deskChord(mods, piece)));
      }
    } else if (text.isNotEmpty) {
      _link.text(text, 0);
      _log.add(DeskTextEvent(text));
    }
    _noteInput();
    if (mounted) setState(() {});
  }

  /// 这台电脑有没有在钥匙串里记着密码，决定胶囊上是「解锁」还是「输入密码」。
  Future<void> _checkSaved() async {
    final key = _computerKey;
    final saved = key != null && await _passwords.has(key);
    if (mounted && saved != _passwordSaved) {
      setState(() => _passwordSaved = saved);
    }
  }

  /// 锁屏时输密码：弹层里输入，可以记住或忘掉。
  Future<void> _unlock() async {
    if (!_canSendPassword()) return;
    _releaseHardwareKeys();
    final key = _computerKey;
    final answer = await askMacPassword(
      context,
      canRemember: key != null,
      saved: _passwordSaved,
    );
    if (!mounted) return;
    _focusStageIfIdle();
    if (answer == null) return;
    final password = answer.password;
    if (password == null) {
      // 只有记着密码时才有「忘掉」，这时 key 一定有
      await _passwords.forget(key!);
      if (!mounted) return;
      setState(() => _passwordSaved = false);
      _note(context.l10n.deskPasswordForgotten);
      return;
    }
    final sent = _sendPassword(password);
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
      if (mounted) setState(() => _passwordSaved = false);
    }
  }

  Future<void> _savePending() async {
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
    if (!mounted) return;
    setState(() => _passwordSaved = ok);
    _note(
      ok ? context.l10n.deskPasswordSaved : context.l10n.deskPasswordSaveFailed,
    );
  }

  /// 用记住的密码解锁。
  Future<void> _unlockSaved() async {
    if (!_canSendPassword()) return;
    final key = _computerKey;
    if (key == null) return;
    final password = await _passwords.read(key);
    if (!mounted) return;
    if (password == null) {
      await _checkSaved();
      return;
    }
    _sendPassword(password);
  }

  /// 旧电脑不认密码事件：不发。旧的发法（文字加回车）在解锁的那一刻会把密码打进最前面的 App。
  bool _canSendPassword() {
    if (_unlockGate.busy(DateTime.now())) return false;
    if (_passwordEvent) return true;
    _note(context.l10n.errorOldDesktop);
    return false;
  }

  /// 返回是否发了出去。密码不进事件记录（调试面板会显示）。
  bool _sendPassword(String password) {
    if (_observeOnly) return false;
    if (!_passwordEvent) return false;
    // 输密码的工夫 Mac 在本地解开了：发了 Mac 也会丢掉，这里先说
    if (!_macLocked) {
      _note(context.l10n.deskAlreadyUnlocked);
      return false;
    }
    if (_unlockGate.busy(DateTime.now())) return false;
    if (!_link.password(password)) return false;
    _unlockGate.sent(DateTime.now());
    _unlockTick?.cancel();
    _unlockTick = Timer(DeskUnlockGate.wait, () {
      if (mounted) setState(() {});
    });
    setState(() {});
    _noteInput();
    return true;
  }

  /// 锁屏胶囊：和悬浮工具条一样的圆角和底色，按钮压到胶囊里面。
  Widget _lockPill(PosseColors colors) {
    final unlocking = _unlockGate.busy(DateTime.now());
    final button = FilledButton.styleFrom(
      minimumSize: const Size(0, 36),
      padding: const EdgeInsets.symmetric(horizontal: 16),
      tapTargetSize: MaterialTapTargetSize.shrinkWrap,
      shape: const StadiumBorder(),
    );
    return Material(
      key: const Key('desk-locked'),
      color: colors.glass,
      borderRadius: BorderRadius.circular(Rd.pill),
      child: Padding(
        padding: const EdgeInsets.fromLTRB(14, 4, 4, 4),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            ReiconView(Reicons.lock, size: Ic.small, color: colors.muted),
            const SizedBox(width: 6),
            Text(
              context.l10n.deskMacLocked,
              style: TextStyle(fontSize: Fs.small, color: colors.text),
            ),
            const SizedBox(width: 8),
            if (_passwordSaved) ...[
              IconButton(
                key: const Key('desk-unlock-edit'),
                tooltip: context.l10n.deskChangePasswordTip,
                visualDensity: VisualDensity.compact,
                constraints: const BoxConstraints.tightFor(
                  width: 36,
                  height: 36,
                ),
                padding: EdgeInsets.zero,
                onPressed: unlocking ? null : () => unawaited(_unlock()),
                icon: ReiconView(
                  Reicons.key,
                  size: Ic.medium,
                  color: colors.muted,
                ),
              ),
              const SizedBox(width: 2),
              FilledButton(
                key: const Key('desk-unlock'),
                style: button,
                onPressed: unlocking ? null : () => unawaited(_unlockSaved()),
                child: Text(
                  unlocking
                      ? context.l10n.deskUnlocking
                      : context.l10n.deskUnlock,
                ),
              ),
            ] else
              FilledButton(
                key: const Key('desk-unlock'),
                style: button,
                onPressed: unlocking ? null : () => unawaited(_unlock()),
                child: Text(
                  unlocking
                      ? context.l10n.deskUnlocking
                      : context.l10n.deskEnterPassword,
                ),
              ),
          ],
        ),
      ),
    );
  }

  bool get _systemKeyboardActive =>
      _keyboardVisible || (_keyboardUp && !_hadSystemKeyboard);

  void _toggleKeyboard() {
    if (_systemKeyboardActive) {
      _hadSystemKeyboard = false;
      _keyboard.unfocus();
      FocusManager.instance.primaryFocus?.unfocus();
      unawaited(SystemChannels.textInput.invokeMethod<void>('TextInput.hide'));
    } else {
      _hadSystemKeyboard = false;
      final hadFocus = _keyboard.hasFocus;
      _keyboard.requestFocus();
      // 焦点仍在或 Android 沉浸式下首次 requestFocus 未主动弹起时，在帧后显式请求拉起输入法。
      if (hadFocus) {
        unawaited(
          SystemChannels.textInput.invokeMethod<void>('TextInput.show'),
        );
      } else {
        WidgetsBinding.instance.addPostFrameCallback((_) {
          if (!mounted || !_keyboard.hasFocus || _keyboardVisible) return;
          unawaited(
            SystemChannels.textInput.invokeMethod<void>('TextInput.show'),
          );
        });
      }
    }
  }

  void _syncSystemUi() {
    final wanted = _immersive
        ? SystemUiMode.immersiveSticky
        : SystemUiMode.edgeToEdge;
    if (wanted == _ui) return;
    _ui = wanted;
    SystemChrome.setEnabledSystemUIMode(wanted);
  }

  /// 在退栈动画开始前立刻恢复边到边系统栏，并在安卓 SurfaceView 模式下立即卸载平台视图，
  /// 避免等到 dispose() 才恢复/拆解导致下层主页跳动或闪出残留桌面帧。
  void _beginExitSystemUi() {
    if (_leaving) return;
    _leaving = true;
    if (_ui != SystemUiMode.edgeToEdge) {
      _ui = SystemUiMode.edgeToEdge;
      SystemChrome.setEnabledSystemUIMode(SystemUiMode.edgeToEdge);
    }
    if (_stats.view && mounted) {
      setState(() {});
    }
  }

  bool get _shouldShrinkOnBack =>
      !_leaving && widget.shrinkToPipOnBack && _canShrinkToPip && !_handedOff;

  void _leavePage({bool forceClose = false}) {
    if (_leaving) return;
    final route = ModalRoute.of(context);
    if (route == null || !route.isCurrent) return;
    if (!forceClose && _shouldShrinkOnBack) {
      _shrinkToPip();
      return;
    }
    _beginExitSystemUi();
    if (forceClose && !route.isFirst) {
      Navigator.of(context).pop();
    } else {
      Navigator.maybePop(context);
    }
  }

  void _forceExitPage() {
    if (_leaving) return;
    HapticFeedback.mediumImpact();
    _leavePage(forceClose: true);
  }

  @override
  Widget build(BuildContext context) {
    final colors = PosseColors.of(context);
    if (_ui !=
        (_immersive ? SystemUiMode.immersiveSticky : SystemUiMode.edgeToEdge)) {
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted) _syncSystemUi();
      });
    }
    final screenSize = MediaQuery.sizeOf(context);
    final displayFeatures = MediaQuery.displayFeaturesOf(context);
    final posture = _postureTracker.resolve(
      size: screenSize,
      native: _nativePosture,
      displayFeatures: displayFeatures,
    );
    final landscape =
        MediaQuery.orientationOf(context) == Orientation.landscape;
    final keys = _chrome.keysVisible(_keyboardUp);
    // 键盘和快捷键栏盖在画面上，画面不跟着缩：缩了整张桌面变小，字更难看清
    final keyboard = MediaQuery.viewInsetsOf(context).bottom;
    // Android 12+ 沉浸式拉起输入法期间，导航栏/insets 动画会先闪出约 40dp 再回 0，
    // 只有达到软键盘高度（>= 100dp）才记为已弹起，避免动画中途误判收起把刚拉起的输入法杀掉。
    const minImeHeight = 100.0;
    _keyboardVisible = keyboard > 0;
    if (keyboard >= minImeHeight) {
      _hadSystemKeyboard = true;
    } else if (_hadSystemKeyboard &&
        keyboard == 0 &&
        _keyboard.hasFocus &&
        !_unfocusingDismissedKeyboard) {
      // 软键盘曾弹出、被系统返回键等外部收起但焦点残留时，退回舞台焦点恢复硬件键盘直通。
      _unfocusingDismissedKeyboard = true;
      WidgetsBinding.instance.addPostFrameCallback((_) {
        _unfocusingDismissedKeyboard = false;
        if (!mounted || _keyboardVisible || !_keyboard.hasFocus) return;
        _keyboard.unfocus();
      });
    }
    final systemKeyboardActive = _systemKeyboardActive;
    final isLaptop = posture.isLaptop && posture.topBounds != null;
    final topBounds = posture.topBounds;
    final bottomBounds = posture.bottomBounds;
    final stageHeight = isLaptop ? topBounds!.height : screenSize.height;
    final stageBottomOffset = isLaptop
        ? math.max(0.0, screenSize.height - topBounds!.height)
        : 0.0;
    final covered = isLaptop
        ? 0.0
        : keyboard +
              (keys
                  ? (landscape ? deskKeyBarDense : deskKeyBarBody) +
                        1 +
                        MediaQuery.paddingOf(context).bottom
                  : 0);
    final shrinkOnPop = _shouldShrinkOnBack;
    return PopScope(
      canPop: !shrinkOnPop,
      onPopInvokedWithResult: (didPop, _) {
        if (didPop) {
          _beginExitSystemUi();
          return;
        }
        if (_shouldShrinkOnBack) {
          _shrinkToPip();
        }
      },
      child: AnnotatedRegion<SystemUiOverlayStyle>(
        value: posseSystemOverlayStyle(Brightness.dark),
        child: Focus(
          focusNode: _stageFocus,
          autofocus: true,
          onKeyEvent: _onStageKeyEvent,
          child: Scaffold(
            backgroundColor: DeskColors.letterbox,
            resizeToAvoidBottomInset: false,
            body: Stack(
              children: [
                Positioned(
                  left: 0,
                  top: 0,
                  right: 0,
                  bottom: stageBottomOffset,
                  child: _stage(
                    colors,
                    landscape,
                    covered,
                    posture: posture,
                    stageSize: Size(screenSize.width, stageHeight),
                  ),
                ),
                if (!isLaptop)
                  Positioned(
                    left: 0,
                    right: 0,
                    bottom: keyboard,
                    child: AnimatedSize(
                      duration: const Duration(milliseconds: 160),
                      curve: Curves.easeOutCubic,
                      alignment: Alignment.bottomCenter,
                      child: keys
                          ? DeskKeyBar(
                              mods: _mods,
                              keyboardUp: systemKeyboardActive,
                              dense: landscape,
                              onKeyboard: _toggleKeyboard,
                              onKey: _press,
                              onModTap: (mod) => setState(() => _mods.tap(mod)),
                              onModLock: (mod) =>
                                  setState(() => _mods.lock(mod)),
                            )
                          : const SizedBox.shrink(),
                    ),
                  ),
                if (isLaptop && bottomBounds != null)
                  Positioned(
                    left: 0,
                    right: 0,
                    top: bottomBounds.top,
                    bottom: keyboard > 0
                        ? math.min(
                            keyboard,
                            math.max(
                              0.0,
                              screenSize.height - bottomBounds.top - 44,
                            ),
                          )
                        : 0,
                    child: DeskLaptopDeck(
                      mods: _mods,
                      systemKeyboardUp: systemKeyboardActive,
                      systemKeyboardVisible: _keyboardVisible,
                      padOnly: _padOnly,
                      bottomSafePadding: keyboard > 0
                          ? 0
                          : MediaQuery.paddingOf(context).bottom,
                      onToggleSystemKeyboard: _toggleKeyboard,
                      onTogglePadOnly: _togglePadOnly,
                      onKey: _press,
                      onBackspace: _pressBackspace,
                      onChar: _typeDeckChar,
                      onModTap: (mod) => setState(() => _mods.tap(mod)),
                      onModLock: (mod) => setState(() => _mods.lock(mod)),
                      onPadDown: _padDown,
                      onPadMove: _padMove,
                      onPadUp: _padUp,
                      onPadCancel: _padCancel,
                    ),
                  ),
              ],
            ),
          ),
        ),
      ),
    );
  }

  Widget _stage(
    PosseColors colors,
    bool landscape,
    double covered, {
    required DeskPosture posture,
    required Size stageSize,
  }) {
    _lastStageSize = stageSize;
    if (_virtualActive &&
        _displays.watchingVirtual &&
        _virtualDisplaySupported &&
        _up &&
        !_background &&
        _lastVirtualViewport != stageSize) {
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted) _scheduleVirtualSync(stageSize);
      });
    }
    final showVirtualQuickActions =
        _displays.watchingVirtual &&
        !_virtualActionsDismissed &&
        _moveActiveWindowSupported &&
        _up &&
        _stats.video &&
        !_chromeHidden &&
        !_keyboardUp &&
        !_background &&
        !_observeOnly;
    final banner = _banner();
    // 状态栏藏起来之后 padding 会变 0，刘海还在，用 viewPadding 把胶囊让开。
    final pad = MediaQuery.viewPaddingOf(context);
    final picturePad = deskPicturePadding(
      landscape: landscape,
      viewPadding: pad,
    );
    final top = pad.top < 8 ? 8.0 : pad.top;
    final controlsTop = top + deskControlExtent + 8;
    final bottom = posture.isLaptop ? 8.0 : math.max(8.0, pad.bottom);
    final toolbarRoom =
        stageSize.height - controlsTop - math.max(bottom, covered + 8);
    final compactToolbar = toolbarRoom < deskControlExtent + 8;
    final locked = _macLocked && _stats.video && !_background;
    final showObservePill = _observeOnly && !_background;
    final showChromeHiddenPill =
        _chromeHidden && _chromeHideHint && !_background;
    final showNoAccessPill = _noAccess && _stats.video && !_background;
    final showTopStack =
        locked ||
        showObservePill ||
        showChromeHiddenPill ||
        showNoAccessPill ||
        _debugOpen;
    final panelTop = _chromeHidden
        ? top
        : controlsTop + (compactToolbar ? 0 : deskControlExtent + 16);
    final stageRect = Offset.zero & stageSize;
    final stageAvoidBounds = [
      for (final rect in posture.avoidBounds)
        if (!rect.intersect(stageRect).isEmpty) rect.intersect(stageRect),
    ];
    final bookLeft = posture.isBook ? posture.leftBounds : null;
    final showLaptopCursor = posture.isLaptop;
    return ClipRect(
      child: Stack(
        fit: StackFit.expand,
        children: [
          const ColoredBox(color: DeskColors.letterbox),
          Padding(
            padding: picturePad,
            child: LayoutBuilder(
              builder: (context, constraints) {
                _fitStage(constraints.maxWidth, constraints.maxHeight);
                final focus = !_keyboardVisible || posture.isLaptop
                    ? null
                    : widget.model.settings.deskTrackpad
                    ? _gestures.cursor
                    : _lastDirectTap;
                final point = focus == null
                    ? null
                    : deskViewPoint(focus, _gestures.fit, _gestures.viewport);
                final lift = deskLift(
                  targetY:
                      point != null &&
                          point.dx >= 0 &&
                          point.dx <= constraints.maxWidth
                      ? point.dy
                      : null,
                  screenHeight: constraints.maxHeight,
                  covered: covered,
                );
                return TweenAnimationBuilder<double>(
                  tween: Tween(end: lift),
                  duration: const Duration(milliseconds: 220),
                  curve: Curves.easeOutCubic,
                  builder: (context, dy, child) =>
                      Transform.translate(offset: Offset(0, -dy), child: child),
                  child: Stack(
                    fit: StackFit.expand,
                    children: [
                      RepaintBoundary(
                        child: AnimatedBuilder(
                          animation: _frame,
                          builder: (context, _) => _pictureLayer(
                            colors,
                            constraints.biggest,
                            showLaptopCursor: showLaptopCursor,
                          ),
                        ),
                      ),
                      Listener(
                        behavior: HitTestBehavior.opaque,
                        onPointerDown: _down,
                        onPointerMove: _move,
                        onPointerUp: _pointerUp,
                        onPointerCancel: _cancel,
                        child: const SizedBox.expand(),
                      ),
                      // 只有卡片本身接点击，旁边的手势照常到画面；竖向半折时在左半屏居中避免压折痕。
                      if (banner != null)
                        if (bookLeft != null)
                          Positioned(
                            left: 0,
                            top: 0,
                            bottom: 0,
                            width: math.max(
                              0.0,
                              bookLeft.width - picturePad.left,
                            ),
                            child: Center(
                              child: Padding(
                                padding: const EdgeInsets.symmetric(
                                  horizontal: 12,
                                ),
                                child: _bannerView(colors, banner),
                              ),
                            ),
                          )
                        else
                          Center(child: _bannerView(colors, banner)),
                    ],
                  ),
                );
              },
            ),
          ),
          // 放大视口定位框放在舞台层：软键盘或快捷键栏弹出时避开底部遮挡，竖向半折时留在左半屏左下角。
          Positioned(
            left: pad.left + 12,
            bottom: math.max(bottom, covered + 12),
            child: AnimatedBuilder(
              animation: _frame,
              builder: (context, _) {
                if (!_viewportHudVisible || _gestures.viewport.zoom <= 1.01) {
                  return const SizedBox.shrink();
                }
                return _viewportHud(colors);
              },
            ),
          ),
          // 临时面板与顶部非阻塞状态胶囊避开默认工具条；竖向半折时限制在左半屏内避免压折痕。
          if (showTopStack)
            Positioned(
              key: const ValueKey('desk-top-stack'),
              top: panelTop,
              left: bookLeft != null
                  ? math.max(16.0, pad.left + 16)
                  : 64 + pad.left,
              right: bookLeft != null
                  ? math.max(0.0, stageSize.width - bookLeft.right) + 16
                  : 64 + pad.right,
              child: Align(
                alignment: Alignment.topCenter,
                child: ConstrainedBox(
                  constraints: BoxConstraints(
                    maxHeight: math.max(
                      0,
                      stageSize.height -
                          panelTop -
                          math.max(bottom, covered + 8),
                    ),
                  ),
                  child: SingleChildScrollView(
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        if (showChromeHiddenPill) _chromeHiddenPill(colors),
                        if (showChromeHiddenPill &&
                            (showObservePill ||
                                showNoAccessPill ||
                                locked ||
                                _debugOpen))
                          const SizedBox(height: 8),
                        if (showObservePill) _observePill(colors),
                        if (showObservePill &&
                            (showNoAccessPill || locked || _debugOpen))
                          const SizedBox(height: 8),
                        if (showNoAccessPill) _noAccessPill(colors),
                        if (showNoAccessPill && (locked || _debugOpen))
                          const SizedBox(height: 8),
                        if (locked) _lockPill(colors),
                        if (locked && _debugOpen) const SizedBox(height: 8),
                        if (_debugOpen)
                          RepaintBoundary(
                            child: ListenableBuilder(
                              listenable: Listenable.merge([
                                widget.model,
                                widget.model.latencyNotifier,
                              ]),
                              builder: (context, _) =>
                                  ValueListenableBuilder<DeskStats>(
                                    valueListenable: _statsTick,
                                    builder: (context, stats, _) =>
                                        _debugPanel(colors, stats),
                                  ),
                            ),
                          ),
                      ],
                    ),
                  ),
                ),
              ),
            ),
          if (showVirtualQuickActions)
            Positioned(
              key: const ValueKey('desk-virtual-quick-actions-slot'),
              left: pad.left + 16,
              right: pad.right + 16,
              bottom: math.max(bottom, covered) + 16,
              child: Center(child: _virtualQuickActionsPill(colors)),
            ),
          if (_chromeHidden)
            Positioned(
              key: const ValueKey('desk-chrome-restore-slot'),
              right: pad.right,
              top: top,
              bottom: math.max(bottom, covered + 8),
              child: LayoutBuilder(
                builder: (context, constraints) => Align(
                  alignment: Alignment(1, _restoreHandleY * 2 - 1),
                  child: _restoreHandle(colors, constraints.maxHeight),
                ),
              ),
            )
          else if (compactToolbar)
            Positioned(
              key: const ValueKey('desk-chrome-compact'),
              top: top,
              left: pad.left + 8,
              right: pad.right + 8,
              child: Row(
                children: [
                  DeskBackButton(
                    onBack: _leavePage,
                    onLongPress: widget.shrinkToPipOnBack
                        ? _forceExitPage
                        : null,
                    shrinkToPip: _shouldShrinkOnBack,
                  ),
                  Expanded(
                    child: Padding(
                      padding: const EdgeInsets.symmetric(horizontal: 8),
                      child: Align(child: _toolbar(landscape, compact: true)),
                    ),
                  ),
                  _statusPill(),
                ],
              ),
            )
          else
            Positioned.fill(
              key: const ValueKey('desk-chrome-floating'),
              child: DeskFloatingLayer(
                key: ValueKey(landscape),
                bottomInset: covered > 0 ? covered + 8 : 0,
                avoidBounds: stageAvoidBounds,
                layoutKey: (pad, top, controlsTop),
                items: [
                  DeskFloatingItem(
                    id: 'back',
                    anchor: landscape ? _backSide : _backTop,
                    defaultPosition: (_, _) => Offset(pad.left + 8, top),
                    onDragEnd: () => _saveBackPosition(landscape),
                    child: DeskBackButton(
                      onBack: _leavePage,
                      onLongPress: widget.shrinkToPipOnBack
                          ? _forceExitPage
                          : null,
                      shrinkToPip: _shouldShrinkOnBack,
                    ),
                  ),
                  DeskFloatingItem(
                    id: 'status',
                    anchor: landscape ? _statusSide : _statusTop,
                    defaultPosition: (size, child) =>
                        Offset(size.width - pad.right - 8 - child.width, top),
                    onDragEnd: () => _saveStatusPosition(landscape),
                    child: _statusPill(),
                  ),
                  DeskFloatingItem(
                    id: 'toolbar',
                    anchor: landscape ? _anchorSide : _anchorTop,
                    defaultPosition: (size, child) => Offset(
                      size.width - pad.right - 8 - child.width,
                      controlsTop,
                    ),
                    toggleAlignment: _toolbarOpen
                        ? _toolbarToggleAlignment
                        : null,
                    onDragEnd: () => _saveBarPosition(landscape),
                    child: _toolbar(landscape),
                  ),
                ],
              ),
            ),
          // 固定 key：防止上方条件 Positioned（如顶部提示、虚拟屏快捷胶囊）显隐导致
          // 隐藏输入框被误拆重建，进而触发 EditableTextState.dispose 把刚拉起的软键盘杀掉。
          Positioned(
            key: const ValueKey('desk-keyboard-input'),
            left: -200,
            top: 0,
            width: 80,
            height: 32,
            child: TextField(
              focusNode: _keyboard,
              controller: _input,
              // 不禁 autocorrect / enableSuggestions：iOS 微信输入法等第三方键盘见 UITextAutocorrectionTypeNo 会灰掉「中/英」锁死英文。
              decoration: const InputDecoration(border: InputBorder.none),
              onSubmitted: (_) {
                _press('Enter');
                _keyboard.requestFocus();
              },
            ),
          ),
          if (_hintOpen || !widget.model.settings.deskGesturesSeen)
            if (bookLeft != null) ...[
              Positioned(
                left: 0,
                top: 0,
                bottom: 0,
                width: bookLeft.width,
                child: DeskGestureHint(
                  onDismiss: _dismissHint,
                  trackpad: widget.model.settings.deskTrackpad,
                  onTrackpadChanged: _setTrackpadFromHint,
                ),
              ),
              Positioned(
                left: bookLeft.width,
                top: 0,
                right: 0,
                bottom: 0,
                child: GestureDetector(
                  behavior: HitTestBehavior.opaque,
                  onTap: _dismissHint,
                  child: const ColoredBox(color: PosseColors.scrim),
                ),
              ),
            ] else
              Positioned.fill(
                child: DeskGestureHint(
                  onDismiss: _dismissHint,
                  trackpad: widget.model.settings.deskTrackpad,
                  onTrackpadChanged: _setTrackpadFromHint,
                ),
              ),
        ],
      ),
    );
  }

  Widget _statusPill() => ListenableBuilder(
    listenable: Listenable.merge([
      widget.model,
      widget.model.latencyNotifier,
      _shieldState,
    ]),
    builder: (context, _) => ValueListenableBuilder<DeskStats>(
      valueListenable: _statsTick,
      builder: (context, stats, _) => DeskStatusPill(
        latency: _deskLatency ?? widget.model.latency,
        unresponsive: widget.model.unresponsive,
        reconnecting: _reconnecting,
        detailsOpen: _debugOpen,
        fps: stats.fps,
        video: stats.video,
        still: stats.still,
        path: stats.path,
        peerRoute: _tsPeerRoute,
        shielded: _shieldState.value,
        shieldSupported: _up && _shieldSupported,
        shieldBusy: _shieldBusy,
        onShieldTap: _up && _shieldSupported
            ? () => unawaited(_onPillShieldTap())
            : null,
        onTap: _toggleDebug,
      ),
    ),
  );

  Widget _toolbar(bool landscape, {bool compact = false}) => DeskToolbar(
    landscape: landscape,
    compact: compact,
    expanded: _toolbarOpen,
    toggleAlignment: _toolbarToggleAlignment,
    keyboardUp: _systemKeyboardActive,
    shortcuts: _chrome.shortcuts,
    onToggle: () => _toggleToolbar(landscape),
    onOrientation: _toolbarAction(_toggleOrientation),
    onKeyboard: _toolbarAction(_toggleKeyboard),
    onShortcuts: _toolbarAction(_toggleShortcuts),
    onSettings: _toolbarAction(() => unawaited(_showSettings())),
    onView: _canPickView ? _toolbarAction(() => unawaited(_pickView())) : null,
    // 多屏轮切不自动收起工具条，便于连按切过 3 块以上显示器（如双物理屏 + 手机虚拟屏）。
    onCycleDisplay: _up && _displays.several
        ? () => unawaited(_cycleDisplay())
        : null,
  );

  /// 虚拟屏底部轻量快捷操作胶囊：不抢主屏/Dock 时提供移入当前窗口、挑任意窗口移入、呼出聚焦搜索。
  Widget _virtualQuickActionsPill(PosseColors colors) {
    final l = context.l10n;
    Widget divider() => SizedBox(
      height: 16,
      child: VerticalDivider(width: 1, thickness: 1, color: colors.line),
    );
    Widget action({
      required Key key,
      required ReiconData icon,
      required String label,
      required VoidCallback onTap,
      bool accent = false,
    }) {
      return InkWell(
        key: key,
        onTap: onTap,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 8),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              ReiconView(
                icon,
                size: Ic.small,
                color: accent ? colors.accent : colors.muted,
              ),
              const SizedBox(width: 6),
              Text(
                label,
                style: TextStyle(
                  fontSize: Fs.small,
                  fontWeight: Fw.medium,
                  color: colors.text,
                ),
              ),
            ],
          ),
        ),
      );
    }

    return Material(
      key: const Key('desk-virtual-quick-actions'),
      color: colors.glass,
      shape: RoundedRectangleBorder(
        borderRadius: BorderRadius.circular(Rd.pill),
        side: BorderSide(color: colors.line),
      ),
      clipBehavior: Clip.antiAlias,
      child: SingleChildScrollView(
        scrollDirection: Axis.horizontal,
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            action(
              key: const Key('desk-virtual-pill-move-active'),
              icon: Reicons.sparkle,
              label: l.deskVirtualQuickMoveActive,
              accent: true,
              onTap: () => unawaited(
                _moveActiveWindowToVirtual().catchError((Object _) {}),
              ),
            ),
            divider(),
            action(
              key: const Key('desk-virtual-pill-pick-window'),
              icon: Reicons.window,
              label: l.deskVirtualQuickPickWindow,
              onTap: () => unawaited(_pickWindowToVirtual()),
            ),
            divider(),
            action(
              key: const Key('desk-virtual-pill-spotlight'),
              icon: Reicons.search,
              label: l.deskVirtualQuickSpotlight,
              onTap: _triggerSpotlight,
            ),
            divider(),
            Tooltip(
              message: MaterialLocalizations.of(context).closeButtonTooltip,
              child: Semantics(
                button: true,
                label: MaterialLocalizations.of(context).closeButtonTooltip,
                child: InkWell(
                  key: const Key('desk-virtual-pill-dismiss'),
                  onTap: () => setState(() => _virtualActionsDismissed = true),
                  child: Padding(
                    padding: const EdgeInsets.fromLTRB(8, 8, 10, 8),
                    child: ReiconView(
                      Reicons.close,
                      size: Ic.small,
                      color: colors.muted,
                    ),
                  ),
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }

  /// 隐藏控件后短暂显示的毛玻璃提示胶囊：在浅色/深色桌面上均清晰可读，并附带一键「恢复」防误触。
  Widget _chromeHiddenPill(PosseColors colors) {
    final l = context.l10n;
    return Material(
      key: const Key('desk-chrome-hidden-pill'),
      color: colors.glass,
      shape: RoundedRectangleBorder(
        borderRadius: BorderRadius.circular(Rd.pill),
        side: BorderSide(color: colors.line),
      ),
      child: Padding(
        padding: const EdgeInsets.fromLTRB(12, 4, 4, 4),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            ReiconView(Reicons.eyeOff, size: Ic.small, color: colors.muted),
            const SizedBox(width: 6),
            Flexible(
              child: Text(
                l.deskToolbarHiddenHint,
                style: TextStyle(
                  fontSize: Fs.small,
                  fontWeight: Fw.medium,
                  color: colors.text,
                ),
              ),
            ),
            const SizedBox(width: 8),
            FilledButton(
              key: const Key('desk-chrome-restore-undo'),
              style: FilledButton.styleFrom(
                minimumSize: const Size(0, 32),
                padding: const EdgeInsets.symmetric(horizontal: 12),
                tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                shape: const StadiumBorder(),
              ),
              onPressed: _restoreChrome,
              child: Text(
                l.deskToolbarRestoreAction,
                style: const TextStyle(
                  fontSize: Fs.small,
                  fontWeight: Fw.medium,
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }

  /// 观察模式顶部胶囊：提示当前只看不控，提供一键切回控制。
  Widget _observePill(PosseColors colors) {
    final l = context.l10n;
    return Material(
      key: const Key('desk-observe-pill'),
      color: colors.glass,
      borderRadius: BorderRadius.circular(Rd.pill),
      child: Padding(
        padding: const EdgeInsets.fromLTRB(12, 4, 4, 4),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            ReiconView(Reicons.eye, size: Ic.small, color: colors.muted),
            const SizedBox(width: 6),
            Text(
              l.deskObserveBadge,
              style: TextStyle(
                fontSize: Fs.small,
                fontWeight: Fw.medium,
                color: colors.text,
              ),
            ),
            const SizedBox(width: 8),
            FilledButton(
              key: const Key('desk-observe-exit'),
              style: FilledButton.styleFrom(
                minimumSize: const Size(0, 32),
                padding: const EdgeInsets.symmetric(horizontal: 12),
                tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                shape: const StadiumBorder(),
              ),
              onPressed: () => _setObserveOnly(false),
              child: Text(
                l.deskObserveExit,
                style: const TextStyle(
                  fontSize: Fs.small,
                  fontWeight: Fw.medium,
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }

  /// 缺少 Mac 辅助功能权限时的顶部非阻塞提示胶囊。
  Widget _noAccessPill(PosseColors colors) {
    return IgnorePointer(
      child: Material(
        key: const Key('desk-no-access-pill'),
        color: colors.glass,
        borderRadius: BorderRadius.circular(Rd.pill),
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 6),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              ReiconView(Reicons.warning, size: Ic.small, color: colors.honey),
              const SizedBox(width: 6),
              Flexible(
                child: Text(
                  context.l10n.deskNoAccessibility,
                  style: TextStyle(fontSize: Fs.small, color: colors.text),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }

  /// 隐藏浮动控件后的右侧边缘恢复钮：带明确眼睛图标与描边，浅深桌面均易辨认，支持沿右边上下拖动避让。
  Widget _restoreHandle(PosseColors colors, double availableHeight) {
    final track = math.max(1.0, availableHeight - _restoreHandleHeight);
    return Tooltip(
      message: context.l10n.deskToolbarRestore,
      child: Semantics(
        button: true,
        label: context.l10n.deskToolbarRestore,
        child: GestureDetector(
          key: const Key('desk-chrome-restore'),
          behavior: HitTestBehavior.opaque,
          onTap: _restoreChrome,
          onVerticalDragUpdate: (details) {
            setState(() {
              _restoreHandleY = (_restoreHandleY + details.delta.dy / track)
                  .clamp(0.0, 1.0);
            });
          },
          child: SizedBox(
            width: _restoreHandleWidth,
            height: _restoreHandleHeight,
            child: Align(
              alignment: Alignment.centerRight,
              child: DecoratedBox(
                decoration: BoxDecoration(
                  color: colors.glass,
                  borderRadius: const BorderRadius.horizontal(
                    left: Radius.circular(Rd.pill),
                  ),
                  border: Border(
                    left: BorderSide(color: colors.line),
                    top: BorderSide(color: colors.line),
                    bottom: BorderSide(color: colors.line),
                  ),
                ),
                child: SizedBox(
                  width: _restoreTabWidth,
                  height: _restoreTabHeight,
                  child: Center(
                    child: ReiconView(
                      Reicons.eye,
                      size: Ic.small,
                      color: colors.text,
                    ),
                  ),
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }

  /// 放大后的紧凑视口定位框：展示当前可见子矩形在整屏中的位置与倍率。
  Widget _viewportHud(PosseColors colors) {
    final view = _gestures.viewport;
    final zoom = view.zoom;
    final boxW = _viewportHudWidth;
    final boxH = (boxW / _aspect).clamp(28.0, 44.0);
    final subW = (boxW / zoom).clamp(4.0, boxW).toDouble();
    final subH = (boxH / zoom).clamp(4.0, boxH).toDouble();
    final subLeft = (view.panX * boxW)
        .clamp(0.0, math.max(0.0, boxW - subW))
        .toDouble();
    final subTop = (view.panY * boxH)
        .clamp(0.0, math.max(0.0, boxH - subH))
        .toDouble();

    return IgnorePointer(
      child: DecoratedBox(
        key: const Key('desk-viewport-hud'),
        decoration: BoxDecoration(
          color: colors.glass,
          borderRadius: BorderRadius.circular(Rd.button),
          border: Border.all(color: colors.line),
        ),
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 6),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              DecoratedBox(
                decoration: BoxDecoration(
                  color: colors.fill,
                  borderRadius: BorderRadius.circular(Rd.small),
                  border: Border.all(color: colors.line),
                ),
                child: SizedBox(
                  width: boxW,
                  height: boxH,
                  child: Stack(
                    children: [
                      Positioned(
                        left: subLeft,
                        top: subTop,
                        width: subW,
                        height: subH,
                        child: DecoratedBox(
                          decoration: BoxDecoration(
                            color: colors.tint,
                            borderRadius: BorderRadius.circular(Rd.small),
                            border: Border.all(
                              color: colors.accent,
                              width: 1.5,
                            ),
                          ),
                        ),
                      ),
                    ],
                  ),
                ),
              ),
              const SizedBox(width: 6),
              Text(
                '${zoom.toStringAsFixed(1)}×',
                style: TextStyle(
                  fontSize: Fs.tiny,
                  fontWeight: Fw.medium,
                  color: colors.text,
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }

  /// 手指移动和惯性只重建这一层。顶栏、快捷键栏、调试浮层不在这里。
  Widget _pictureLayer(
    PosseColors colors,
    Size size, {
    bool showLaptopCursor = false,
  }) {
    final frame = fitContain(size.width, size.height, _aspect);
    final image = deskImageRect(frame, _gestures.viewport);
    final showCursor =
        !_observeOnly &&
        ((widget.model.settings.deskTrackpad && _texture != null) ||
            (showLaptopCursor && (_texture != null || _stats.video)));
    return Stack(
      fit: StackFit.expand,
      children: [
        const ColoredBox(color: DeskColors.letterbox),
        Positioned(
          left: image.left,
          top: image.top,
          width: image.width,
          height: image.height,
          child: const ColoredBox(
            key: Key('desk-picture'),
            color: DeskColors.picture,
          ),
        ),
        if (_texture != null && !(_leaving && _stats.view))
          Positioned(
            left: image.left,
            top: image.top,
            width: image.width,
            height: image.height,
            child: _stats.view
                ? const DeskSurfaceView()
                : Texture(textureId: _texture!),
          ),
        if (!_observeOnly)
          for (final mark in _marks) _dot(colors, mark),
        if (showCursor) _cursorRing(colors),
      ],
    );
  }

  /// 画面上的提示：waiting 是在等（转圈），failed 是连不上（红色图标）。
  _Banner? _banner() {
    if (_leaving) return null;
    final l = context.l10n;
    if (_background) {
      return _warm.showingFrozenFrame ? null : _Banner(l.deskPaused);
    }
    if (_viewNote != null) return _Banner(_viewNote!);
    if (_warm.phase == DeskSessionPhase.resuming &&
        _warm.hasFrame &&
        _texture != null) {
      return _warm.resumingSlow ? _Banner(l.deskReconnecting) : null;
    }
    if (_stats.video || (_warm.phase == DeskSessionPhase.live && _warm.linkAlive)) {
      return null;
    }
    if (_noAccess && _up) {
      return _Banner(l.deskNoAccessibility);
    }
    if (_indirect) return _Banner(l.deskIndirect, failed: true);
    if (_fail case final code?) {
      return _Banner(deskFailText(l, code), failed: true);
    }
    if (_endNote case final reason?) return _Banner(deskEndText(l, reason));
    if (_stopped) return _Banner(l.deskDisconnected);
    final host = _autoHost;
    if (host == null || host.isEmpty) {
      return _Banner(l.deskNoComputer, failed: true);
    }
    if (!_up) return _Banner(l.deskConnecting, waiting: true);
    return _Banner(l.deskWaitingPicture, waiting: true);
  }

  Widget _connectSteps(PosseColors colors) {
    final l = context.l10n;
    final activeStep = _up
        ? 2
        : _deskSub != null
        ? 1
        : 0;
    final labels = [l.deskStepConnect, l.deskStepChannel, l.deskStepPicture];
    return Wrap(
      key: const Key('desk-connect-steps'),
      alignment: WrapAlignment.center,
      crossAxisAlignment: WrapCrossAlignment.center,
      spacing: 4,
      runSpacing: 4,
      children: [
        for (var i = 0; i < labels.length; i++) ...[
          if (i > 0)
            ReiconView(
              Reicons.chevronRight,
              size: Ic.glyph,
              color: colors.faint,
            ),
          Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              ReiconView(
                i < activeStep ? Reicons.checkCircle : Reicons.pending,
                size: Ic.glyph,
                color: i < activeStep
                    ? colors.sage
                    : i == activeStep
                    ? colors.accent
                    : colors.faint,
              ),
              const SizedBox(width: 4),
              Text(
                labels[i],
                style: TextStyle(
                  fontSize: Fs.tiny,
                  fontWeight: i == activeStep ? Fw.medium : Fw.body,
                  color: i <= activeStep ? DeskColors.onPicture : colors.faint,
                ),
              ),
            ],
          ),
        ],
      ],
    );
  }

  Widget _bannerView(PosseColors colors, _Banner banner) {
    final _Banner(:waiting, :failed, :text) = banner;
    if (waiting) {
      return IgnorePointer(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            PosseLoader(size: Ic.hero, color: colors.accent),
            const SizedBox(height: 14),
            Text(
              text,
              textAlign: TextAlign.center,
              style: const TextStyle(
                fontSize: Fs.body,
                color: DeskColors.onPicture,
              ),
            ),
            const SizedBox(height: 8),
            _connectSteps(colors),
          ],
        ),
      );
    }
    // 有画面或冻结末帧时的短暂提示包毛玻璃胶囊，浅色桌面上也清晰可读，不挡操作
    if (_stats.video || _warm.showingFrozenFrame) {
      return IgnorePointer(
        child: Material(
          color: colors.glass,
          shape: RoundedRectangleBorder(
            borderRadius: BorderRadius.circular(Rd.pill),
            side: BorderSide(color: colors.line),
          ),
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 8),
            child: Text(
              text,
              textAlign: TextAlign.center,
              style: TextStyle(fontSize: Fs.small, color: colors.text),
            ),
          ),
        ),
      );
    }
    final retry =
        !_background && (_fail != null || _endNote != null || _stopped);
    final showFallback = retry && _consecutiveFails >= 2 && _hasManualOverrides;
    final hint = _fail == 'permission_screen'
        ? context.l10n.deskScreenPermissionHint
        : null;
    return ConstrainedBox(
      constraints: const BoxConstraints(maxWidth: 340),
      child: Material(
        key: const Key('desk-banner'),
        color: colors.glass,
        borderRadius: BorderRadius.circular(Rd.card),
        child: Padding(
          padding: const EdgeInsets.fromLTRB(20, 16, 20, 16),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              ReiconView(
                failed ? Reicons.error : Reicons.desktopOff,
                size: Ic.large,
                color: failed ? colors.danger : colors.muted,
              ),
              const SizedBox(height: 10),
              Text(
                text,
                textAlign: TextAlign.center,
                style: TextStyle(
                  fontSize: Fs.body,
                  fontWeight: Fw.medium,
                  color: colors.text,
                ),
              ),
              if (hint != null) ...[
                const SizedBox(height: 6),
                Text(
                  hint,
                  textAlign: TextAlign.center,
                  style: TextStyle(fontSize: Fs.small, color: colors.muted),
                ),
              ],
              if (retry) ...[
                const SizedBox(height: 14),
                FilledButton.icon(
                  key: const Key('desk-retry'),
                  onPressed: () {
                    unawaited(_ensure(force: true));
                  },
                  icon: const ReiconView(Reicons.refresh, size: Ic.medium),
                  label: Text(
                    _stopped
                        ? context.l10n.deskReconnect
                        : context.l10n.commonRetry,
                  ),
                ),
                if (showFallback) ...[
                  const SizedBox(height: 8),
                  TextButton(
                    key: const Key('desk-fallback-retry'),
                    onPressed: _fallbackAndRetry,
                    child: Text(context.l10n.deskFallbackAutoRetry),
                  ),
                ],
              ],
            ],
          ),
        ),
      ),
    );
  }

  /// 触控板模式下手机认为的指针位置，套在画面里 Mac 指针的尖上。
  /// 画面里的指针要等一个来回才动，这个圈跟手。
  Widget _cursorRing(PosseColors colors) {
    final at = _gestures.cursorView;
    final color = colors.accent.withValues(alpha: 0.85);
    // 实心是左键按着，空心是只移指针；松手等续拖时实心慢慢变淡，淡完松开
    final held = _gestures.buttonHeld || _padGestures.buttonHeld;
    final left = _padGestures.graceLeft(_now) ?? _gestures.graceLeft(_now);
    return Positioned(
      left: at.dx - _cursorRingSize / 2,
      top: at.dy - _cursorRingSize / 2,
      child: IgnorePointer(
        child: Container(
          key: const Key('desk-cursor-ring'),
          width: _cursorRingSize,
          height: _cursorRingSize,
          decoration: BoxDecoration(
            shape: BoxShape.circle,
            color: !held
                ? null
                : left == null
                ? color
                : color.withValues(alpha: 0.85 * left),
            border: Border.all(color: color, width: 1.5),
          ),
        ),
      ),
    );
  }

  Widget _dot(PosseColors colors, _Mark mark) {
    final age = mark.fadeAt == null ? Duration.zero : _now - mark.fadeAt!;
    final opacity = mark.fadeAt == null
        ? 1.0
        : (1 - age.inMilliseconds / _markFade.inMilliseconds).clamp(0.0, 1.0);
    final color = colors.accent;
    return Positioned(
      left: mark.at.dx - _markSize / 2,
      top: mark.at.dy - _markSize / 2,
      child: IgnorePointer(
        child: Opacity(
          opacity: opacity,
          child: Container(
            width: _markSize,
            height: _markSize,
            decoration: BoxDecoration(
              shape: BoxShape.circle,
              color: mark.solid ? color : color.withValues(alpha: 0.28),
              border: Border.all(color: color, width: mark.solid ? 0 : 1.5),
            ),
          ),
        ),
      ),
    );
  }

  Widget _debugPanel(PosseColors colors, DeskStats stats) {
    final view = _gestures.viewport;
    final l = context.l10n;
    final streamDelay = _deskLatency;
    final controlDelay = widget.model.latency;
    final latencyLines = <String>[];
    if (_reconnecting) {
      latencyLines.add(l.deskReconnecting);
    } else if (widget.model.unresponsive) {
      latencyLines.add(l.chatLatencyUnresponsiveLabel);
    } else if (streamDelay != null) {
      latencyLines.add(l.deskDebugStreamLatency(streamDelay.inMilliseconds));
      if (controlDelay != null) {
        latencyLines.add(
          l.deskDebugControlLatency(controlDelay.inMilliseconds),
        );
      }
    } else if (controlDelay != null) {
      latencyLines.add(l.chatLatencyLabel(controlDelay.inMilliseconds));
    }
    final headline = l.deskDebugHeadline(
      deskFpsLabel(l, stats.fps, video: stats.video, still: stats.still),
      stats.received.toStringAsFixed(0),
    );
    final rate = l.deskDebugRate(
      deskBitrate(stats.bitrate),
      deskByteRate(stats.bitrate),
      deskBitrate(stats.peak),
    );
    final cap = MediaQuery.sizeOf(context).height * 0.45;
    return ConstrainedBox(
      constraints: BoxConstraints(maxWidth: 260, maxHeight: cap),
      child: Material(
        key: const Key('desk-debug-panel'),
        color: colors.glass,
        borderRadius: BorderRadius.circular(Rd.card),
        clipBehavior: Clip.antiAlias,
        child: SingleChildScrollView(
          padding: const EdgeInsets.fromLTRB(12, 8, 12, 4),
          child: DefaultTextStyle(
            style: statusLineStyle(colors.text),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              mainAxisSize: MainAxisSize.min,
              children: [
                for (final line in latencyLines) Text(line),
                Text(headline),
                Text(rate),
                Text(l.deskDebugLoss('${stats.loss}')),
                Text(
                  l.deskDebugPath(
                    deskPathLabel(l, stats.path, peerRoute: _tsPeerRoute),
                  ),
                ),
                if (_shieldSupported || _shieldState.value)
                  ValueListenableBuilder<bool>(
                    valueListenable: _shieldState,
                    builder: (context, shielded, _) => Text(
                      shielded ? l.deskDebugShieldOn : l.deskDebugShieldOff,
                    ),
                  ),
                ValueListenableBuilder<(int, int)>(
                  valueListenable: _inputLine,
                  builder: (context, line, _) =>
                      Text(l.deskDebugInput('${line.$1}', '${line.$2}')),
                ),
                Text(l.deskDebugDecode(stats.decodeMs.toStringAsFixed(1))),
                Text(l.deskDebugKeyframes('${stats.recoveries}')),
                Text(
                  l.deskDebugView(
                    view.zoom.toStringAsFixed(2),
                    view.panX.toStringAsFixed(2),
                    view.panY.toStringAsFixed(2),
                  ),
                ),
                ValueListenableBuilder<int>(
                  valueListenable: _logTick,
                  builder: (context, _, _) => Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      for (final event in _log.events)
                        Text(
                          deskEventLine(l, event),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                        ),
                    ],
                  ),
                ),
                Align(
                  alignment: Alignment.centerLeft,
                  child: TextButton.icon(
                    style: TextButton.styleFrom(
                      foregroundColor: colors.accent,
                      backgroundColor: Colors.transparent,
                      minimumSize: const Size(0, 32),
                      padding: const EdgeInsets.symmetric(horizontal: 4),
                      textStyle: statusLineStyle(colors.accent),
                    ),
                    onPressed: () => unawaited(_connectSheet()),
                    icon: const ReiconView(Reicons.tune, size: Ic.small),
                    label: Text(l.deskUdpAddress),
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }

  Future<void> _connectSheet() async {
    _releaseHardwareKeys();
    final host = TextEditingController(text: _udpHost ?? '');
    final port = TextEditingController(
      text: _customPort == null ? '' : '$_customPort',
    );
    final auto = _autoHost;
    var error = '';
    try {
      await showModalBottomSheet<void>(
        context: context,
        showDragHandle: true,
        isScrollControlled: true,
        useSafeArea: true,
        builder: (sheet) {
          final c = PosseColors.of(sheet);
          final keyboard = MediaQuery.viewInsetsOf(sheet).bottom;
          final safeBottom = keyboard > 0
              ? 0.0
              : MediaQuery.paddingOf(sheet).bottom;
          return StatefulBuilder(
            builder: (context, setSheet) {
              void apply() {
                final nextHost = host.text.trim();
                final portText = port.text.trim();
                if (nextHost.isEmpty) {
                  setSheet(() => error = context.l10n.deskAddressRequired);
                  return;
                }
                int? nextPort;
                if (portText.isNotEmpty) {
                  nextPort = parseDeskPort(portText);
                  if (nextPort == null) {
                    setSheet(() => error = context.l10n.deskPortRange);
                    return;
                  }
                }
                Navigator.of(sheet).pop();
                _useAddress(nextHost, nextPort);
              }

              return Padding(
                padding: EdgeInsets.only(bottom: keyboard),
                child: SingleChildScrollView(
                  padding: EdgeInsets.fromLTRB(16, 0, 16, 16 + safeBottom),
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      Text(
                        context.l10n.deskConnectionSettings,
                        style: TextStyle(
                          fontSize: Fs.title,
                          fontWeight: Fw.bold,
                          color: c.text,
                        ),
                      ),
                      if (auto == null || auto.isEmpty) ...[
                        const SizedBox(height: 6),
                        Text(
                          context.l10n.deskNoComputer,
                          style: TextStyle(fontSize: Fs.small, color: c.muted),
                        ),
                      ],
                      const SizedBox(height: 14),
                      Row(
                        children: [
                          Expanded(
                            flex: 3,
                            child: _field(
                              c,
                              host,
                              context.l10n.deskHost,
                              apply,
                            ),
                          ),
                          const SizedBox(width: 8),
                          Expanded(
                            child: _field(
                              c,
                              port,
                              context.l10n.deskPort,
                              apply,
                              keyboardType: TextInputType.number,
                            ),
                          ),
                        ],
                      ),
                      if (error.isNotEmpty) ...[
                        const SizedBox(height: 8),
                        Text(
                          error,
                          style: TextStyle(fontSize: Fs.small, color: c.danger),
                        ),
                      ],
                      const SizedBox(height: 12),
                      Align(
                        alignment: Alignment.centerRight,
                        child: TextButton(
                          onPressed: apply,
                          child: Text(context.l10n.deskUse),
                        ),
                      ),
                      if (_custom)
                        Align(
                          alignment: Alignment.centerLeft,
                          child: TextButton(
                            onPressed: () {
                              Navigator.of(sheet).pop();
                              _customHost = null;
                              _customPort = null;
                              unawaited(_enqueue(_retargetBody));
                              setState(() {});
                            },
                            child: Text(context.l10n.commonResetToDefault),
                          ),
                        ),
                    ],
                  ),
                ),
              );
            },
          );
        },
      );
    } finally {
      _focusStageIfIdle();
      // 弹层关掉的这一帧还在用控制器，等画完再释放。
      WidgetsBinding.instance.addPostFrameCallback((_) {
        host.dispose();
        port.dispose();
      });
    }
  }

  Widget _field(
    PosseColors colors,
    TextEditingController controller,
    String hint,
    VoidCallback onSubmitted, {
    TextInputType keyboardType = TextInputType.url,
  }) {
    return TextField(
      controller: controller,
      keyboardType: keyboardType,
      textInputAction: TextInputAction.done,
      style: mono(Fs.small, color: colors.text),
      cursorColor: colors.accent,
      decoration: InputDecoration(
        isDense: true,
        hintText: hint,
        hintStyle: TextStyle(color: colors.faint, fontSize: Fs.small),
        filled: true,
        fillColor: colors.fill,
        contentPadding: const EdgeInsets.symmetric(horizontal: 10, vertical: 8),
        border: OutlineInputBorder(
          borderRadius: BorderRadius.circular(Rd.button),
          borderSide: BorderSide.none,
        ),
      ),
      onSubmitted: (_) => onSubmitted(),
    );
  }
}

int? _jsonInt(Object? value) {
  if (value is int) return value;
  if (value is num) return value.toInt();
  return null;
}

extension on DeskGestures {
  DeskPoint? map(double x, double y) =>
      mapDesktop(x: x, y: y, fit: fit, viewport: viewport);
}

/// 安卓的平台视图画面（[DeskStats.view]）。只显示，手势照旧由外层收。
class DeskSurfaceView extends StatelessWidget {
  const DeskSurfaceView({super.key});

  @override
  Widget build(BuildContext context) {
    return IgnorePointer(
      child: PlatformViewLink(
        viewType: 'posse/desk/view',
        surfaceFactory: (context, controller) => AndroidViewSurface(
          controller: controller as AndroidViewController,
          gestureRecognizers: const {},
          hitTestBehavior: PlatformViewHitTestBehavior.transparent,
        ),
        onCreatePlatformView: (params) {
          // SurfaceView 要混合合成，initSurfaceAndroidView 会在需要时退到它
          return PlatformViewsService.initSurfaceAndroidView(
              id: params.id,
              viewType: 'posse/desk/view',
              layoutDirection: TextDirection.ltr,
              creationParamsCodec: const StandardMessageCodec(),
            )
            ..addOnPlatformViewCreatedListener(params.onPlatformViewCreated)
            ..create();
        },
      ),
    );
  }
}

/// 看桌面画面上的提示，见 [_DeskPageState._banner]。
class _Banner {
  const _Banner(this.text, {this.waiting = false, this.failed = false});

  final String text;
  final bool waiting;
  final bool failed;
}
