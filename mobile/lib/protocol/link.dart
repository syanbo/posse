import 'dart:async';
import 'dart:convert';

import 'package:connectivity_plus/connectivity_plus.dart';
import 'package:posse_quic/posse_quic.dart';

import 'e2ee.dart';
import 'latency.dart';
import 'pairing.dart';
import 'quic_socket.dart';
import 'race.dart';
import 'rpc.dart';
import 'socket.dart';

typedef SocketConnector = Future<ByteSocket> Function(
  String url,
  CancelToken cancel,
);

/// 打洞：经 [relayUrl] 的中转问出手机这边的公网地址，交给 [exchange]（经现有连接问电脑）换回电脑的
/// 公网地址，向它打洞拨号。返回连上的套接字和电脑的地址。
typedef QuicPuncher = Future<(ByteSocket, String)> Function(
  String relayUrl,
  Future<String> Function(String mine) exchange,
);

/// 和一台桌面握手：hello、ready、auth，然后声明 Posse 能力。
Future<PhoneRpc> handshake({
  required ByteSocket socket,
  required PairingOffer offer,
  required CancelToken cancel,
  Map<String, Object?>? phone,
  bool disableDeflate = false,
  bool? foreground,
}) async {
  final keys = generateKeyPair();
  final clientNonce = randomBytes(32);
  final hello = Hello(
    clientPublicKey: keys.publicKey,
    clientNonce: clientNonce,
    context: const HelloContext(
      protocol: protocolName,
      initiator: 'mobile',
      responder: 'desktop',
      transport: 'direct',
    ),
  );
  // 先开始读，再发 hello，免得 ready 在 listen 之前到达被丢掉。
  final reader = SocketReader(socket.events);
  try {
    await socket.sendText(jsonEncode(hello.toJson()));
    final SocketEvent readyEvent;
    try {
      readyEvent = await reader.next(cancel);
    } on E2eeException {
      if (socket.closeCode == 4001) throw HostTooOld();
      rethrow;
    }
    if (readyEvent.binary) throw E2eeException('ready was binary');
    final ready = parseReady(utf8.decode(readyEvent.bytes), hello);
    if (ready == null) throw E2eeException('bad ready');
    if (b64(ready.desktopPublicKey) != offer.publicKeyB64) {
      throw E2eeException('host key does not match the pairing offer');
    }
    if (cancel.cancelled) throw const RaceCancelled();

    final transcript = encodeTranscript(hello, ready);
    final session = deriveSession(
      shared: beforeNm(ready.desktopPublicKey, keys.secretKey),
      transcript: transcript,
      clientNonce: clientNonce,
      desktopNonce: ready.desktopNonce,
    ).asPhone();
    final rpc = PhoneRpc(
      socket: socket,
      session: session,
      deviceToken: offer.deviceToken,
      reader: reader,
    );
    final auth = jsonEncode({
      'type': 'e2ee_auth',
      'v': 2,
      'transcriptHashB64': b64(session.transcriptHash),
      'deviceToken': offer.deviceToken,
    });
    await rpc.sendPlain(
      utf8.encode(auth),
      direction: dirMobileToDesktop,
      kind: kindText,
    );
    final authEvent = await reader.next(cancel);
    final (kind, plain) = session.openMessage(
      authEvent.bytes,
      binary: authEvent.binary,
      direction: dirDesktopToMobile,
    );
    if (kind != kindText) throw E2eeException('auth reply was not a message');
    final reply = jsonDecode(utf8.decode(plain));
    if (reply is! Map || reply['type'] != 'e2ee_authenticated') {
      throw E2eeException('authentication rejected');
    }
    rpc.start();
    await rpc.declareCapabilities(
      phone: phone,
      disableDeflate: disableDeflate,
      foreground: foreground,
    );
    return rpc;
  } catch (error) {
    await reader.cancel();
    rethrow;
  }
}

/// 多地址并发握手。网络签名变化时关掉当前连接再跑一遍。
class PosseLink {
  PosseLink({
    required this.offer,
    required this.connect,
    Stream<String>? networkSignatures,
    this.attemptTimeout = const Duration(seconds: 10),
    this.phone,
    this.tailscaleRunning,
    this.tailscalePeerRoute,
    this.onTailscaleWake,
  }) : networkSignatures = networkSignatures ?? const Stream.empty();

  final PairingOffer offer;
  final SocketConnector connect;
  final Stream<String> networkSignatures;

  /// 每次尝试（连上加握手）最多等多久。
  final Duration attemptTimeout;

  /// 每次握手时报给电脑的手机身份，见 [PhoneRpc.declareCapabilities]。
  final Map<String, Object?>? Function()? phone;

  /// 内置 Tailscale 是否已处于 Running 状态：仅在 Running 时派生 `tsquic://` 参与竞速。
  final bool Function()? tailscaleRunning;

  /// 查询到指定 100.x 对端的实际路径（直连 / PeerRelay / DERP）。
  final Future<TailscalePeerRoute> Function(String ip)? tailscalePeerRoute;

  /// 回到前台或物理网络变化时通知内置 Tailscale 加速漫游重探。
  final void Function()? onTailscaleWake;

  /// 当前连接走 `tsquic://` 时的对端路径（直连 vs DERP）；其余传输为空。
  TailscalePeerRoute? peerRoute;
  void Function()? onPeerRoute;
  int _peerRouteSeq = 0;
  Timer? _peerRouteTimer;
  static const _peerRoutePollInterval = Duration(seconds: 10);
  void Function()? _cancelActiveOpen;
  void Function()? _cancelActiveWake;

  PhoneRpc? rpc;

  /// 当前连接的延迟，见 [LatencyMeter]；没连上时为空。
  LatencyMeter? meter;

  /// [meter] 的读数变了。
  void Function()? onLatency;

  /// 测延迟的间隔和每次等多久，测试里改小。
  Duration latencyInterval = const Duration(seconds: 5);
  Duration latencyBackgroundInterval = const Duration(seconds: 8);
  Duration latencyTimeout = const Duration(seconds: 3);
  var _foreground = true;
  DateTime? _awayAt;

  /// App 前后台切换：同步调整延迟探测节拍（后台拉长 ping 间隔，省电并避免频繁唤醒基带），
  /// 并记录离场时刻供 [wake] 决定是否立即并行预拨新连接。
  void setForeground(bool foreground) {
    if (_foreground == foreground) return;
    _foreground = foreground;
    if (!foreground) {
      _awayAt = DateTime.now();
    } else {
      // 保留 _awayAt 供紧随其后的 wake() 读取离场时长，wake 收尾再清零
    }
    meter?.setForeground(foreground);
  }

  /// 当前是否正处于回前台单飞唤醒/先建后断收敛期。
  bool get resuming => _wakeInFlight != null;

  /// 这次连上的是配对码里的哪个地址（几个地址同时试，先握手成功的那个）。
  String? url;
  Object? lastError;
  void Function()? onActivity;
  var _epoch = 0;
  StreamSubscription<String>? _network;
  final _gate = NetworkGate();
  final _ready = StreamController<PhoneRpc>.broadcast();

  Stream<PhoneRpc> get connections => _ready.stream;

  Future<PhoneRpc> start() async {
    final rpc = await open();
    // 第一次握手完成再听网络。听得太早时，签名一变就会另开一轮，
    // 把这次握手的 epoch 顶掉，调用方只看到 RaceCancelled。
    _network ??= networkSignatures.listen((signature) {
      if (_gate.shouldReconnect(signature)) unawaited(_onNetworkChange());
    });
    return rpc;
  }

  /// 电脑经 posse.quic 给的 QUIC 地址，重连先试它们。调用方可以先填上次存的，冷启动不用先连 WebSocket。
  List<String> quicUrls = const [];

  /// 电脑给了新的 QUIC 地址（每次连上都问一次），调用方存下来。
  void Function(List<String> urls)? onQuicUrls;

  /// 经中转连上之后打洞直连，见 [QuicPuncher]。为空时不打洞（测试、没有原生库的平台）。
  QuicPuncher? punch;

  /// 知道 QUIC 地址时 WebSocket 晚这么久才开始连：两条都通时留下 QUIC，QUIC 不通时最多慢这么多。
  Duration quicHeadStart = const Duration(seconds: 2);

  /// 同时配了自建中转且已知对端走 Tailscale DERP 时，给自建中转让出这么久先连，DERP 留作兜底。
  Duration tsDerpDelay = const Duration(milliseconds: 800);

  /// 取消当前尚未完成的首轮/重连拨号（如冷启动期间内置 Tailscale 刚变为 Running，立刻中断慢超时重跑竞速）。
  void cancelPendingOpen() {
    _epoch++;
    _cancelActiveOpen?.call();
  }

  Future<Set<String>> _derpDelayedTsUrls(
    List<String> tsUrls,
    bool hasRelay,
  ) async {
    final derpDelayed = <String>{};
    final routeQuery = tailscalePeerRoute;
    if (!hasRelay || tsUrls.isEmpty || routeQuery == null) return derpDelayed;
    for (final tsUrl in tsUrls) {
      final host = Uri.tryParse(tsUrl)?.host ?? '';
      if (host.isEmpty) continue;
      try {
        final r = await routeQuery(host)
            .timeout(const Duration(milliseconds: 150));
        if (r.isDerp) derpDelayed.add(tsUrl);
      } catch (_) {}
    }
    return derpDelayed;
  }

  Future<PhoneRpc> open() async {
    final epoch = ++_epoch;
    // 先取消上一轮仍在进行的竞速拨号，避免多轮并发叠加产生多余短命连接。
    final prevCancel = _cancelActiveOpen;
    _cancelActiveOpen = null;
    prevCancel?.call();
    // 过滤外部配对码可能夹带的 tsquic://，确保 tsquic:// 仅在内置 Tailscale Running 时由本端派生
    final quic = [
      for (final u in quicUrls)
        if (!isTsQuicUrl(u)) u,
    ];
    final dialUrls = [
      for (final u in offer.dialUrls)
        if (!isTsQuicUrl(u) && !isRelayPlaceholderEndpoint(u)) u,
    ];
    final baseUrls = [...quic, ...dialUrls];
    final tsUrls = (tailscaleRunning?.call() ?? false)
        ? deriveTsQuicUrls(baseUrls)
        : const <String>[];

    // 同时存在自建中转且已知对端当前走 Tailscale DERP 时，延迟 tsquic:// 让自建中转优先胜出
    final hasRelay = quic.any(isRelayQuicUrl);
    final derpDelayed = await _derpDelayedTsUrls(tsUrls, hasRelay);
    if (epoch != _epoch) throw const RaceCancelled();

    final hasQuic = quic.isNotEmpty || tsUrls.isNotEmpty;
    final candidates = <String>[
      ...quic,
      for (final u in tsUrls)
        if (!derpDelayed.contains(u)) u,
      ...dialUrls,
      for (final u in tsUrls)
        if (derpDelayed.contains(u)) u,
    ];
    if (candidates.isEmpty) {
      throw StateError('no reachable endpoint');
    }

    final activeTokens = <CancelToken>[];
    final abortCompleter = Completer<RaceResult<PhoneRpc>>();
    void cancelThisOpen() {
      for (final t in activeTokens) {
        t.cancel();
      }
      if (!abortCompleter.isCompleted) {
        abortCompleter.completeError(const RaceCancelled());
      }
    }

    _cancelActiveOpen = cancelThisOpen;
    try {
      final raceFuture = raceEndpoints<PhoneRpc>(
        urls: candidates,
        attempt: (url, cancel) async {
          activeTokens.add(cancel);
          if (epoch != _epoch) {
            cancel.cancel();
            throw const RaceCancelled();
          }
          if (derpDelayed.contains(url)) {
            await Future<void>.delayed(tsDerpDelay);
            if (cancel.cancelled) throw const RaceCancelled();
          } else if (hasQuic && !isAnyQuicUrl(url)) {
            await Future<void>.delayed(quicHeadStart);
            if (cancel.cancelled) throw const RaceCancelled();
          }
          return _timedAttempt(url, cancel);
        },
        abandon: (value) => value.close(),
        // 同一台电脑确认后的明确协议/鉴权拒绝（版本过旧、令牌被拒、RPC 错）立刻终止其余慢地址；
        // 其他 E2EE 错误（例如失效局域网 IP 撞到别的机器公钥）仍让其余地址继续竞速，但全部失败时保留它避免被网络错误覆盖。
        decisive: (error) =>
            error is HostTooOld ||
            error is RpcException ||
            (error is E2eeException &&
                error.message == 'authentication rejected'),
        preserveError: (error) =>
            error is HostTooOld ||
            error is E2eeException ||
            error is RpcException,
      );
      raceFuture.ignore();
      final won = await Future.any([raceFuture, abortCompleter.future]);
      if (epoch != _epoch) {
        await won.value.close();
        throw const RaceCancelled();
      }
      await _adopt(won, epoch);
      unawaited(_learnQuic(won.value, epoch, upgrade: !isAnyQuicUrl(won.url)));
      return won.value;
    } catch (error) {
      if (epoch == _epoch) {
        lastError = error;
        onActivity?.call();
      }
      rethrow;
    } finally {
      if (identical(_cancelActiveOpen, cancelThisOpen)) {
        _cancelActiveOpen = null;
      }
    }
  }

  // 每次尝试有时限，超时就算失败；不然某个地址一直挂着，断线重连会停在这一轮
  Future<PhoneRpc> _timedAttempt(String url, CancelToken cancel) =>
      _attempt(url, cancel).timeout(
        attemptTimeout,
        onTimeout: () {
          cancel.cancel();
          // 不带整个地址：中转的地址里有令牌，报错可能显示出来
          throw TimeoutException('connect ${Uri.tryParse(url)?.host ?? url}');
        },
      );

  /// 换上新连接，关掉原来的。[drain] 时原来的连接还好好的，等它上面的请求回完再关。
  Future<void> _adopt(
    RaceResult<PhoneRpc> won,
    int epoch, {
    bool drain = false,
  }) async {
    // link 已关闭或已被更新的拨号代次替代时立即释放胜出连接，杜绝孤儿连接残留。
    if (_closed || epoch != _epoch) {
      await won.value.close();
      return;
    }
    final previous = rpc;
    final previousUrl = url;
    rpc = won.value;
    url = won.url;
    _adoptedAt = DateTime.now();
    _peerRouteSeq++;
    _peerRouteTimer?.cancel();
    _peerRouteTimer = null;
    if ((!isTsQuicUrl(won.url) || previousUrl != won.url) &&
        peerRoute != null) {
      peerRoute = null;
      onPeerRoute?.call();
    }
    meter?.stop();
    meter = null;
    lastError = null;
    // 先登记 rpc 再挂 watchClose：若连接在 declareCapabilities 与 _adopt 之间的微任务窗口内已断，
    // watchClose 的同步回调能命中 identical(rpc, won.value)，不会漏掉断线重连。
    won.value.watchClose(() {
      if (_closed || !identical(rpc, won.value)) return;
      if (won.value.inflateFailed) {
        // 本连接因压缩流异常断开：该实例后续重连自动摘除 posse.deflate.v1 回退未压缩通道自愈。
        _deflateDisabled = true;
      }
      final adoptedAt = _adoptedAt;
      if (adoptedAt != null &&
          DateTime.now().difference(adoptedAt) >= stableConnectionDuration) {
        _reopenDelay = null;
      }
      rpc = null;
      _peerRouteSeq++;
      _peerRouteTimer?.cancel();
      _peerRouteTimer = null;
      if (peerRoute != null) {
        peerRoute = null;
        onPeerRoute?.call();
      }
      meter?.stop();
      meter = null;
      onActivity?.call();
      unawaited(_reopen());
    });
    if (!_closed && identical(rpc, won.value)) {
      final latest = LatencyMeter(
        won.value,
        interval: latencyInterval,
        backgroundInterval: latencyBackgroundInterval,
        timeout: latencyTimeout,
        onChange: () {
          if (identical(rpc, won.value)) {
            onLatency?.call();
          }
        },
      );
      latest.setForeground(_foreground);
      won.value.onCallLag = () {
        if (identical(rpc, won.value)) latest.nudge();
      };
      meter = latest..start();
      if (!_ready.isClosed) _ready.add(won.value);
      onActivity?.call();
      if (isTsQuicUrl(won.url)) {
        unawaited(_refreshPeerRoute(won.value, won.url));
        _peerRouteTimer = Timer.periodic(_peerRoutePollInterval, (_) {
          if (_closed || !identical(rpc, won.value) || url != won.url) return;
          unawaited(_refreshPeerRoute(won.value, won.url));
        });
      }
      if (isRelayQuicUrl(won.url)) unawaited(_punch(won.value, won.url, epoch));
    }
    if (drain) {
      unawaited(previous?.closeWhenIdle());
    } else {
      await previous?.close();
    }
  }

  Future<void> _refreshPeerRoute(PhoneRpc via, String viaUrl) async {
    final query = tailscalePeerRoute;
    if (query == null || !isTsQuicUrl(viaUrl)) return;
    final host = Uri.tryParse(viaUrl)?.host ?? '';
    if (host.isEmpty) return;
    final seq = ++_peerRouteSeq;
    try {
      final next = await query(host);
      if (_closed ||
          seq != _peerRouteSeq ||
          !identical(rpc, via) ||
          url != viaUrl) {
        return;
      }
      final prev = peerRoute;
      if (prev?.kind != next.kind ||
          prev?.relay != next.relay ||
          prev?.addr != next.addr ||
          prev?.peerRelay != next.peerRelay) {
        final modeChanged =
            prev != null &&
            (prev.isDerp != next.isDerp || prev.isDirect != next.isDirect);
        peerRoute = next;
        onPeerRoute?.call();
        if (modeChanged) meter?.resetSamples();
      }
    } catch (_) {}
  }

  /// 经中转连着时打洞：手机新开一个 socket 问出公网地址，经 posse.punch 交给电脑、换回电脑的地址，
  /// 两边同时打洞后直接拨 QUIC。打通就换过去，旧的中转连接等订阅迁走再关；打不通什么都不变。
  Future<void> _punch(PhoneRpc via, String relayUrl, int epoch) async {
    final puncher = punch;
    if (puncher == null) return;
    final ByteSocket socket;
    final String peer;
    try {
      (socket, peer) = await puncher(relayUrl, (mine) async {
        final result = await via.call('posse.punch', {
          'addr': mine,
        }, timeout: const Duration(seconds: 5));
        final addr = result['addr'];
        if (addr is! String || addr.isEmpty) throw StateError('no address');
        return addr;
      });
    } catch (_) {
      return;
    }
    if (_closed || epoch != _epoch || !identical(rpc, via)) {
      unawaited(socket.close());
      return;
    }
    final PhoneRpc direct;
    try {
      direct = await handshake(
        socket: socket,
        offer: offer,
        cancel: CancelToken(),
        phone: phone?.call(),
        disableDeflate: _deflateDisabled,
        foreground: _foreground,
      ).timeout(attemptTimeout);
    } catch (_) {
      unawaited(socket.close().catchError((Object _) {}));
      return;
    }
    if (_closed || epoch != _epoch || !identical(rpc, via)) {
      await direct.close();
      return;
    }
    await _adopt(RaceResult(punchedUrl(peer), direct), ++_epoch, drain: true);
  }

  /// 连上之后问电脑要 QUIC 地址，记下来（[onQuicUrls] 存盘，冷启动直接拨）。[upgrade]（这次走的是
  /// WebSocket）时连得上 QUIC 就换过去，连不上什么都不变。
  Future<void> _learnQuic(
    PhoneRpc via,
    int epoch, {
    required bool upgrade,
  }) async {
    final List<String> urls;
    try {
      urls = quicUrlsOf(
        await via.call(
          'posse.quic',
          const {},
          timeout: const Duration(seconds: 5),
        ),
      );
    } catch (_) {
      // Orca 和旧版 Posse 没有这个方法
      return;
    }
    if (_closed || epoch != _epoch) return;
    var nextUrls = urls;
    if (offer.dialUrls.isEmpty) {
      // 纯中转占位节点没有其他普通地址：
      // 若本次 posse.quic 偶发返回空列表，或只给了非中转地址（如手机未启用的 Tailscale IP），
      // 保留当前已验证可用的中转出口作为保底，防止覆盖后下次冷启动无路可拨。
      if (nextUrls.isEmpty && quicUrls.isNotEmpty) return;
      if (!nextUrls.any(isRelayQuicUrl)) {
        final verifiedRelay = (url != null && isRelayQuicUrl(url!))
            ? url!
            : quicUrls.where(isRelayQuicUrl).firstOrNull;
        if (verifiedRelay != null) {
          nextUrls = [...nextUrls, verifiedRelay];
        }
      }
    }
    quicUrls = nextUrls;
    onQuicUrls?.call(nextUrls);
    if (!upgrade) return;
    final tsUrls = (tailscaleRunning?.call() ?? false)
        ? deriveTsQuicUrls(urls)
        : const <String>[];
    final derpDelayed = await _derpDelayedTsUrls(
      tsUrls,
      urls.any(isRelayQuicUrl),
    );
    if (_closed || epoch != _epoch || !identical(rpc, via)) return;
    final upgradeCandidates = <String>[
      ...urls,
      for (final u in tsUrls)
        if (!derpDelayed.contains(u)) u,
      for (final u in tsUrls)
        if (derpDelayed.contains(u)) u,
    ];
    if (upgradeCandidates.isEmpty) return;
    final RaceResult<PhoneRpc> won;
    try {
      won = await raceEndpoints<PhoneRpc>(
        urls: upgradeCandidates,
        attempt: (url, cancel) async {
          if (derpDelayed.contains(url)) {
            await Future<void>.delayed(tsDerpDelay);
            if (cancel.cancelled) throw const RaceCancelled();
          }
          return _timedAttempt(url, cancel);
        },
        abandon: (value) => value.close(),
      );
    } catch (_) {
      return;
    }
    if (_closed || epoch != _epoch || !identical(rpc, via)) {
      await won.value.close();
      return;
    }
    await _adopt(won, ++_epoch, drain: true);
  }

  Future<PhoneRpc> _attempt(String url, CancelToken cancel) async {
    final socket = await connect(url, cancel);
    if (cancel.cancelled) {
      unawaited(socket.close().catchError((Object _) {}));
      throw const RaceCancelled();
    }
    try {
      return await handshake(
        socket: socket,
        offer: offer,
        cancel: cancel,
        phone: phone?.call(),
        disableDeflate: _deflateDisabled,
        foreground: _foreground,
      );
    } catch (error) {
      unawaited(socket.close().catchError((Object _) {}));
      rethrow;
    }
  }

  /// 回到前台时等电脑回话最多这么久。往返平时几十到几百毫秒，经中转也不过半秒。
  Duration wakeProbe = const Duration(seconds: 2);

  /// 退后台超过此时长时，[wake] 立即并行启动 preDial（无需先等 [wakePreDialProbeDelay]）。
  Duration wakePreDialAway = const Duration(seconds: 20);

  /// 短暂退后台时，旧连接探活超过此时长未回即并行启动 preDial，实现先建后断。
  Duration wakePreDialProbeDelay = const Duration(milliseconds: 350);

  Future<PhoneRpc?>? _wakeInFlight;

  /// 构造当前候选地址列表与需延迟的 Tailscale DERP 集合（供 open 与 wake preDial 复用）。
  Future<(List<String>, Set<String>, bool)> _buildCandidates() async {
    final quic = [
      for (final u in quicUrls)
        if (!isTsQuicUrl(u)) u,
    ];
    final dialUrls = [
      for (final u in offer.dialUrls)
        if (!isTsQuicUrl(u) && !isRelayPlaceholderEndpoint(u)) u,
    ];
    final baseUrls = [...quic, ...dialUrls];
    final tsUrls = (tailscaleRunning?.call() ?? false)
        ? deriveTsQuicUrls(baseUrls)
        : const <String>[];
    final hasRelay = quic.any(isRelayQuicUrl);
    final derpDelayed = await _derpDelayedTsUrls(tsUrls, hasRelay);
    final hasQuic = quic.isNotEmpty || tsUrls.isNotEmpty;
    final candidates = <String>[
      ...quic,
      for (final u in tsUrls)
        if (!derpDelayed.contains(u)) u,
      ...dialUrls,
      for (final u in tsUrls)
        if (derpDelayed.contains(u)) u,
    ];
    return (candidates, derpDelayed, hasQuic);
  }

  /// 使用独立 CancelToken 竞速预拨一条新连接，**不递增 `_epoch`**（避免误杀旧连接上进行中的打洞/QUIC 升级）。
  Future<RaceResult<PhoneRpc>> _preDial(CancelToken outerCancel) async {
    final (candidates, derpDelayed, hasQuic) = await _buildCandidates();
    if (_closed || outerCancel.cancelled) throw const RaceCancelled();
    if (candidates.isEmpty) throw StateError('no reachable endpoint');
    final activeTokens = <CancelToken>[];
    final abort = Completer<RaceResult<PhoneRpc>>();
    void onOuterCancel() {
      for (final t in activeTokens) {
        t.cancel();
      }
      if (!abort.isCompleted) abort.completeError(const RaceCancelled());
    }

    outerCancel.onCancel(onOuterCancel);
    try {
      final raceFuture = raceEndpoints<PhoneRpc>(
        urls: candidates,
        attempt: (url, cancel) async {
          activeTokens.add(cancel);
          if (_closed || outerCancel.cancelled) {
            cancel.cancel();
            throw const RaceCancelled();
          }
          if (derpDelayed.contains(url)) {
            await Future<void>.delayed(tsDerpDelay);
            if (cancel.cancelled || outerCancel.cancelled) {
              throw const RaceCancelled();
            }
          } else if (hasQuic && !isAnyQuicUrl(url)) {
            await Future<void>.delayed(quicHeadStart);
            if (cancel.cancelled || outerCancel.cancelled) {
              throw const RaceCancelled();
            }
          }
          return _timedAttempt(url, cancel);
        },
        abandon: (value) => value.close(),
        decisive: (error) =>
            error is HostTooOld ||
            error is RpcException ||
            (error is E2eeException &&
                error.message == 'authentication rejected'),
        preserveError: (error) =>
            error is HostTooOld ||
            error is E2eeException ||
            error is RpcException,
      );
      raceFuture.ignore();
      final won = await Future.any([raceFuture, abort.future]);
      if (_closed || outerCancel.cancelled) {
        await won.value.close();
        throw const RaceCancelled();
      }
      return won;
    } finally {
      outerCancel.removeListener(onOuterCancel);
    }
  }

  /// 从后台回到前台（单飞并发控制）：
  /// - 若当前无连接：零退避立刻拨号并等待收敛；
  /// - 若当前有连接：暂停旧 LatencyMeter 的 drop 权限，发起探活并在离场 >= 20s 或探活超 350ms 未回时
  ///   使用独立 CancelToken 并行预拨新连接（先建后断，期间不把 rpc 置空）；
  ///   探活先成功则取消预拨，预拨先成功则精确按旧连接存活态决定 drain 后原子替换，两者皆败才 drop 旧连接。
  Future<PhoneRpc?> wake() {
    if (_closed) return Future<PhoneRpc?>.value(null);
    final existing = _wakeInFlight;
    if (existing != null) return existing;
    final run = _runWake();
    _wakeInFlight = run;
    onActivity?.call();
    return run.whenComplete(() {
      if (identical(_wakeInFlight, run)) {
        _wakeInFlight = null;
        _awayAt = null;
        if (!_closed) onActivity?.call();
      }
    });
  }

  Future<PhoneRpc?> _runWake() async {
    if (_closed) return null;
    onTailscaleWake?.call();
    final current = rpc;
    if (current == null) {
      final wakeResult = Completer<PhoneRpc?>();
      void cancelNullWake() {
        if (!wakeResult.isCompleted) wakeResult.complete(null);
      }
      _cancelActiveWake = cancelNullWake;
      try {
        if (!_reopening || _waiting) {
          final w = _wakeOpen ??= _openOnWake();
          unawaited(
            w.whenComplete(() {
              if (!wakeResult.isCompleted) {
                wakeResult.complete(_closed ? null : rpc);
              }
            }),
          );
          return await wakeResult.future;
        }
        return _closed ? null : rpc;
      } finally {
        if (identical(_cancelActiveWake, cancelNullWake)) {
          _cancelActiveWake = null;
        }
      }
    }
    final currentUrl = url;
    final currentMeter = meter;
    final awayDuration = _awayAt == null
        ? Duration.zero
        : DateTime.now().difference(_awayAt!);
    currentMeter?.suppressDrop = true;
    final preDialCancel = CancelToken();
    Timer? preDialTimer;
    Completer<void>? wakeOpenCompleter;
    var preDialStarted = false;
    var probeDone = false;
    var probeAlive = false;
    var settled = false;
    final resultCompleter = Completer<PhoneRpc?>();

    void clearWakeOpen() {
      final pending = wakeOpenCompleter;
      if (pending != null && !pending.isCompleted) {
        pending.complete();
      }
      if (pending != null && identical(_wakeOpen, pending.future)) {
        _wakeOpen = null;
      }
    }

    void finishWake(PhoneRpc? out) {
      if (settled) return;
      settled = true;
      preDialTimer?.cancel();
      preDialCancel.cancel();
      clearWakeOpen();
      if (!resultCompleter.isCompleted) resultCompleter.complete(out);
    }

    void cancelThisWake() {
      settled = true;
      preDialTimer?.cancel();
      preDialCancel.cancel();
      clearWakeOpen();
      if (!resultCompleter.isCompleted) resultCompleter.complete(null);
    }

    _cancelActiveWake = cancelThisWake;

    void startPreDial() {
      if (preDialStarted || settled || _closed) return;
      preDialStarted = true;
      wakeOpenCompleter = Completer<void>();
      _wakeOpen ??= wakeOpenCompleter!.future;
      unawaited(
        _preDial(preDialCancel).then(
          (won) async {
            try {
              if (settled || _closed) {
                if (_closed) finishWake(null);
                try {
                  await won.value.close();
                } catch (_) {}
                return;
              }
              if (rpc != null && !identical(rpc, current)) {
                // 另一路径（如 _reopen/_learnQuic/_punch）已切到更新连接，先结束 wake 再关闭多余预拨。
                finishWake(rpc);
                try {
                  await won.value.close();
                } catch (_) {}
                return;
              }
              settled = true;
              preDialTimer?.cancel();
              try {
                // 仅旧连接仍在且已明确探活成功时才 drain: true；死/已断开连接立刻 drain: false 避免空等 20s。
                final oldAlive =
                    identical(rpc, current) && probeDone && probeAlive;
                final nextEpoch = ++_epoch;
                await _adopt(won, nextEpoch, drain: oldAlive);
                if (!_closed) {
                  unawaited(
                    _learnQuic(
                      won.value,
                      nextEpoch,
                      upgrade: !isAnyQuicUrl(won.url),
                    ),
                  );
                }
              } finally {
                if (!resultCompleter.isCompleted) {
                  resultCompleter.complete(_closed ? null : rpc);
                }
              }
            } catch (_) {
              if (!resultCompleter.isCompleted) {
                resultCompleter.complete(_closed ? null : rpc);
              }
            } finally {
              clearWakeOpen();
            }
          },
          onError: (_) {
            clearWakeOpen();
            if (settled) return;
            if (_closed) {
              finishWake(null);
              return;
            }
            if (rpc != null && !identical(rpc, current)) {
              finishWake(rpc);
              return;
            }
            if (probeDone) {
              if (identical(rpc, current)) {
                current.drop();
              }
              finishWake(rpc);
            }
          },
        ),
      );
    }

    void handleProbeResult(bool alive) {
      probeDone = true;
      probeAlive = alive;
      if (settled) return;
      if (_closed) {
        finishWake(null);
        return;
      }
      if (rpc != null && !identical(rpc, current)) {
        finishWake(rpc);
        return;
      }
      if (alive && identical(rpc, current)) {
        if (currentUrl != null && isTsQuicUrl(currentUrl)) {
          unawaited(_refreshPeerRoute(current, currentUrl));
        }
        finishWake(current);
        return;
      }
      // 旧连接探活明确失败或已断开：若尚未启动 preDial 则立刻启动，否则等进行中的 preDial 收敛。
      if (!preDialStarted) {
        preDialTimer?.cancel();
        startPreDial();
      } else if (wakeOpenCompleter?.isCompleted ?? false) {
        if (identical(rpc, current)) {
          current.drop();
        }
        finishWake(rpc);
      }
    }

    try {
      if (awayDuration >= wakePreDialAway) {
        startPreDial();
      } else {
        preDialTimer = Timer(wakePreDialProbeDelay, startPreDial);
      }

      unawaited(
        (currentMeter?.probe(wakeProbe) ?? Future<bool>.value(true)).then(
          handleProbeResult,
          onError: (_) => handleProbeResult(false),
        ),
      );

      return await resultCompleter.future;
    } finally {
      if (identical(_cancelActiveWake, cancelThisWake)) {
        _cancelActiveWake = null;
      }
      preDialTimer?.cancel();
      preDialCancel.cancel();
      if (identical(meter, currentMeter)) {
        currentMeter?.suppressDrop = false;
      }
    }
  }

  /// 物理网络签名变化：
  /// 若当前走 `tsquic://`，先通知 tsnet 漫游并探测原连接是否仍然存活（保留 Tailscale 漫游不断链），
  /// 只有探测失败才断开重连；其余传输立即重开竞速。
  Future<void> _onNetworkChange() async {
    if (_closed) return;
    final current = rpc;
    final currentUrl = url;
    if (current != null && currentUrl != null && isTsQuicUrl(currentUrl)) {
      onTailscaleWake?.call();
      final alive = await (meter?.probe(wakeProbe) ?? Future.value(false));
      if (!alive && !_closed && identical(rpc, current)) {
        current.drop();
      } else if (alive && !_closed && identical(rpc, current)) {
        unawaited(_refreshPeerRoute(current, currentUrl));
      }
      return;
    }
    await _reopenNow();
  }

  /// [wake] 发起、还没结束的那次连接。[_reopen] 等完它再决定要不要自己连，不另开一轮把它顶掉。
  Future<void>? _wakeOpen;

  Future<void> _openOnWake() async {
    try {
      await open();
    } catch (_) {
    } finally {
      _wakeOpen = null;
    }
  }

  Future<void> _reopenNow() async {
    try {
      await open();
    } catch (_) {}
  }

  var _closed = false;
  var _reopening = false;
  var _deflateDisabled = false;
  DateTime? _adoptedAt;
  Duration? _reopenDelay;

  /// 当前连接实例是否已因压缩异常触发降级熔断（重连不再申报 posse.deflate.v1）。
  bool get deflateDisabled => _deflateDisabled;

  /// 断线重连退避的起始/封顶间隔及稳定连接判定阈值（测试可调小）。
  Duration reopenInitialDelay = const Duration(milliseconds: 300);
  Duration reopenMaxDelay = const Duration(seconds: 5);
  Duration stableConnectionDuration = const Duration(seconds: 5);

  /// [_reopen] 正在两次重试之间等。
  var _waiting = false;

  Duration _nextReopenDelay(Duration current) {
    final doubled = current * 2;
    return doubled > reopenMaxDelay ? reopenMaxDelay : doubled;
  }

  /// 断线后一直重连，间隔从 [reopenInitialDelay] 翻倍到 [reopenMaxDelay]，连上或者 [close] 为止。
  /// 短命连接（存活不足 [stableConnectionDuration] 即断线）保留退避不重置，防止首屏异常触发高频重连死循环。
  Future<void> _reopen() async {
    if (_reopening) return;
    _reopening = true;
    var delay = _reopenDelay ?? reopenInitialDelay;
    try {
      while (!_closed && rpc == null) {
        _waiting = true;
        await Future<void>.delayed(delay);
        _waiting = false;
        final woken = _wakeOpen;
        if (woken != null) await woken;
        if (_closed || rpc != null) return;
        try {
          await open();
          // 建连成功先推进下一档退避，仅当连接稳定存活满 [stableConnectionDuration] 才在下次断线时清零。
          delay = _nextReopenDelay(delay);
          _reopenDelay = delay;
          if (rpc != null) return;
          // 极短命连接在 _adopt 期间即已同步断开时直接继续带退避重连，避免漏掉下一轮。
          continue;
        } catch (_) {}
        // 局域网里电脑重启常驻进程只要几秒，间隔封顶 5 秒，回来得快
        delay = _nextReopenDelay(delay);
        _reopenDelay = delay;
      }
    } finally {
      _reopening = false;
    }
  }

  Future<void> close() async {
    _closed = true;
    _epoch++;
    _cancelActiveOpen?.call();
    _cancelActiveOpen = null;
    _cancelActiveWake?.call();
    _cancelActiveWake = null;
    _peerRouteSeq++;
    _peerRouteTimer?.cancel();
    _peerRouteTimer = null;
    peerRoute = null;
    meter?.stop();
    meter = null;
    await _network?.cancel();
    _network = null;
    await rpc?.close();
    rpc = null;
    await _ready.close();
  }
}

Stream<String> connectivitySignatures() {
  return Connectivity().onConnectivityChanged.map(
    (results) => results.map((item) => item.name).join(','),
  );
}
