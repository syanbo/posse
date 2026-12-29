import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
import 'package:posse_mobile/protocol/link.dart';
import 'package:posse_mobile/protocol/pairing.dart';
import 'package:posse_mobile/protocol/race.dart';
import 'package:posse_mobile/protocol/socket.dart';

class _WakeFakeConn {
  _WakeFakeConn(this.keys);

  final KeyPair keys;
  bool answerPing = true;
  bool dropRightAfterPingReply = false;
  bool closed = false;
  ByteSocket? _host;

  Future<void> dropHost() async {
    await _host?.close();
  }

  ByteSocket accept() {
    final (client, host) = pipePair();
    _host = host;
    unawaited(_serve(host));
    return client;
  }

  Future<void> _serve(ByteSocket host) async {
    final reader = SocketReader(host.events);
    try {
      final helloEv = await reader.next(CancelToken());
      final helloJson = jsonDecode(utf8.decode(helloEv.bytes)) as Map;
      final clientPub = Uint8List.fromList(
        base64.decode(helloJson['clientPublicKeyB64'] as String),
      );
      final clientNonce = Uint8List.fromList(
        base64.decode(helloJson['clientNonceB64'] as String),
      );
      const ctx = HelloContext(
        protocol: protocolName,
        initiator: 'mobile',
        responder: 'desktop',
        transport: 'direct',
      );
      final hello = Hello(
        clientPublicKey: clientPub,
        clientNonce: clientNonce,
        context: ctx,
      );
      final deskNonce = randomBytes(32);
      final ready = Ready(
        desktopPublicKey: keys.publicKey,
        clientNonce: clientNonce,
        desktopNonce: deskNonce,
        context: ctx,
      );
      await host.sendText(jsonEncode(ready.toJson()));
      final session = deriveSession(
        shared: beforeNm(clientPub, keys.secretKey),
        transcript: encodeTranscript(hello, ready),
        clientNonce: clientNonce,
        desktopNonce: deskNonce,
      );

      final authEv = await reader.next(CancelToken());
      session.openMessage(
        authEv.bytes,
        binary: authEv.binary,
        direction: dirMobileToDesktop,
      );
      final authed = session.seal(
        Uint8List.fromList(
          utf8.encode(
            jsonEncode({
              'type': 'e2ee_authenticated',
              'v': 2,
              'transcriptHashB64': b64(session.transcriptHash),
            }),
          ),
        ),
        direction: dirDesktopToMobile,
        kind: kindText,
      );
      await host.sendBinary(authed);

      while (true) {
        final ev = await reader.next(CancelToken());
        final (_, plain) = session.openMessage(
          ev.bytes,
          binary: ev.binary,
          direction: dirMobileToDesktop,
        );
        final msg = jsonDecode(utf8.decode(plain)) as Map;
        final id = msg['id'];
        final method = msg['method'];
        if (method == 'runtime.ping' && !answerPing) {
          continue;
        }
        final reply = session.seal(
          Uint8List.fromList(
            utf8.encode(
              jsonEncode({'id': id, 'ok': true, 'result': const {}}),
            ),
          ),
          direction: dirDesktopToMobile,
          kind: kindText,
        );
        await host.sendBinary(reply);
        if (method == 'runtime.ping' && dropRightAfterPingReply) {
          await host.close();
          return;
        }
      }
    } catch (_) {
      closed = true;
    } finally {
      closed = true;
      await reader.cancel();
    }
  }
}

void main() {
  test(
    'PosseLink.wake single-flight preDial swaps dead connection via make-before-break without rpc ever becoming null',
    () async {
      final hostKeys = generateKeyPair();
      const token = 'dev-tok-wake';
      final offer = PairingOffer(
        endpoint: 'ws://127.0.0.1:6789',
        endpoints: const ['ws://127.0.0.1:6789'],
        publicKeyB64: b64(hostKeys.publicKey),
        deviceToken: token,
      );

      final hosts = <_WakeFakeConn>[];
      final link = PosseLink(
        offer: offer,
        connect: (url, cancel) async {
          final h = _WakeFakeConn(hostKeys);
          hosts.add(h);
          return h.accept();
        },
      )
        ..wakeProbe = const Duration(milliseconds: 400)
        ..wakePreDialProbeDelay = const Duration(milliseconds: 40)
        ..latencyInterval = const Duration(seconds: 30);
      addTearDown(link.close);

      final observedNullRpc = <bool>[];
      link.onActivity = () {
        observedNullRpc.add(link.rpc == null);
      };

      final firstRpc = await link.start();
      expect(hosts, hasLength(1));
      observedNullRpc.clear();

      // 模拟旧连接被后台冻结，不再回复 runtime.ping
      hosts.first.answerPing = false;

      // 并发发起两次 wake()：单飞复用同一 Future，并行 preDial 抢先建连并原子替换 rpc
      final w1 = link.wake();
      final w2 = link.wake();
      expect(link.resuming, isTrue);
      final (r1, r2) = await (w1, w2).wait;

      expect(r1, isNotNull);
      expect(identical(r1, r2), isTrue);
      expect(identical(r1, firstRpc), isFalse);
      expect(identical(link.rpc, r1), isTrue);
      expect(link.resuming, isFalse);
      expect(hosts, hasLength(2));
      // 先建后断切换期间 rpc 从未出现 null，杜绝重连黄条闪烁
      expect(observedNullRpc.contains(true), isFalse);
      // 旧死连接应立刻以 drain: false 关闭，不空等 20s
      await Future<void>.delayed(const Duration(milliseconds: 20));
      expect(hosts.first.closed, isTrue);
    },
  );

  test(
    'PosseLink.wake keeps surviving connection and cancels preDial when probe succeeds first',
    () async {
      final hostKeys = generateKeyPair();
      const token = 'dev-tok-alive';
      final offer = PairingOffer(
        endpoint: 'ws://127.0.0.1:6789',
        endpoints: const ['ws://127.0.0.1:6789'],
        publicKeyB64: b64(hostKeys.publicKey),
        deviceToken: token,
      );

      var dials = 0;
      final link = PosseLink(
        offer: offer,
        connect: (url, cancel) async {
          dials++;
          if (dials > 1) {
            await Future<void>.delayed(const Duration(milliseconds: 500));
            if (cancel.cancelled) throw const RaceCancelled();
          }
          return _WakeFakeConn(hostKeys).accept();
        },
      )
        ..wakeProbe = const Duration(milliseconds: 400)
        ..wakePreDialProbeDelay = const Duration(milliseconds: 120)
        ..latencyInterval = const Duration(seconds: 30);
      addTearDown(link.close);

      final firstRpc = await link.start();
      expect(dials, 1);

      final after = await link.wake();
      expect(identical(after, firstRpc), isTrue);
      expect(identical(link.rpc, firstRpc), isTrue);
      expect(dials, 1);
    },
  );

  test(
    'PosseLink.wake adopts preDial connection and clears resuming when old socket closes mid-wake',
    () async {
      final hostKeys = generateKeyPair();
      const token = 'dev-tok-drop-mid-wake';
      final offer = PairingOffer(
        endpoint: 'ws://127.0.0.1:6789',
        endpoints: const ['ws://127.0.0.1:6789'],
        publicKeyB64: b64(hostKeys.publicKey),
        deviceToken: token,
      );

      final hosts = <_WakeFakeConn>[];
      final link = PosseLink(
        offer: offer,
        connect: (url, cancel) async {
          if (hosts.isNotEmpty) {
            await Future<void>.delayed(const Duration(milliseconds: 25));
            if (cancel.cancelled) throw const RaceCancelled();
          }
          final h = _WakeFakeConn(hostKeys);
          hosts.add(h);
          return h.accept();
        },
      )
        ..wakeProbe = const Duration(milliseconds: 400)
        ..wakePreDialProbeDelay = const Duration(milliseconds: 40)
        ..reopenInitialDelay = const Duration(seconds: 5)
        ..latencyInterval = const Duration(seconds: 30);
      addTearDown(link.close);

      final firstRpc = await link.start();
      expect(hosts, hasLength(1));

      // 旧连接不答 ping，并在 wake() 启动后立即被系统断开（触发 watchClose -> rpc = null）
      hosts.first.answerPing = false;
      final wakeFuture = link.wake();
      await hosts.first.dropHost();

      final result = await wakeFuture.timeout(
        const Duration(seconds: 2),
        onTimeout: () => throw TimeoutException('PosseLink.wake hung forever after old socket closed'),
      );
      expect(result, isNotNull);
      expect(identical(result, firstRpc), isFalse);
      expect(identical(link.rpc, result), isTrue);
      expect(link.resuming, isFalse);
      expect(hosts, hasLength(2));
      expect(hosts[1].closed, isFalse);
    },
  );

  test(
    'PosseLink.wake settles promptly with null when link.close() is called mid-wake',
    () async {
      final hostKeys = generateKeyPair();
      const token = 'dev-tok-close-mid-wake';
      final offer = PairingOffer(
        endpoint: 'ws://127.0.0.1:6789',
        endpoints: const ['ws://127.0.0.1:6789'],
        publicKeyB64: b64(hostKeys.publicKey),
        deviceToken: token,
      );

      final hosts = <_WakeFakeConn>[];
      final link = PosseLink(
        offer: offer,
        connect: (url, cancel) async {
          if (hosts.isNotEmpty) {
            await Future<void>.delayed(const Duration(seconds: 2));
            if (cancel.cancelled) throw const RaceCancelled();
          }
          final h = _WakeFakeConn(hostKeys);
          hosts.add(h);
          return h.accept();
        },
      )
        ..wakeProbe = const Duration(seconds: 2)
        ..wakePreDialProbeDelay = const Duration(milliseconds: 20)
        ..latencyInterval = const Duration(seconds: 30);

      await link.start();
      // 等 start() 发起的后台 _learnQuic 回包结束，避免其回复被 LatencyMeter.probe 误判为新回包
      await Future<void>.delayed(const Duration(milliseconds: 20));
      hosts.first.answerPing = false;

      final wakeFuture = link.wake();
      await Future<void>.delayed(const Duration(milliseconds: 40));
      await link.close();

      final result = await wakeFuture.timeout(
        const Duration(seconds: 1),
        onTimeout: () => throw TimeoutException('PosseLink.wake hung forever after link.close()'),
      );
      expect(result, isNull);
      expect(link.resuming, isFalse);
    },
  );

  test(
    'PosseLink.wake settles with null when ping reply precedes immediate disconnect and preDial fails',
    () async {
      final hostKeys = generateKeyPair();
      const token = 'dev-tok-ping-then-drop';
      final offer = PairingOffer(
        endpoint: 'ws://127.0.0.1:6789',
        endpoints: const ['ws://127.0.0.1:6789'],
        publicKeyB64: b64(hostKeys.publicKey),
        deviceToken: token,
      );

      final hosts = <_WakeFakeConn>[];
      var preDialCalls = 0;
      final link = PosseLink(
        offer: offer,
        connect: (url, cancel) async {
          if (hosts.isNotEmpty) {
            preDialCalls++;
            throw StateError('preDial failed');
          }
          final h = _WakeFakeConn(hostKeys);
          hosts.add(h);
          return h.accept();
        },
      )
        ..wakeProbe = const Duration(milliseconds: 400)
        ..wakePreDialProbeDelay = const Duration(seconds: 5)
        ..reopenInitialDelay = const Duration(seconds: 5)
        ..latencyInterval = const Duration(seconds: 30);
      addTearDown(link.close);

      await link.start();
      hosts.first.dropRightAfterPingReply = true;

      final result = await link.wake().timeout(
        const Duration(seconds: 2),
        onTimeout: () => throw TimeoutException(
          'PosseLink.wake hung when probe=true raced with disconnect and preDial failed',
        ),
      );
      expect(preDialCalls, 1);
      expect(result, isNull);
      expect(link.resuming, isFalse);
    },
  );

  test(
    'PosseLink.wake returns replacement rpc and closes redundant preDial when rpc is replaced mid-wake',
    () async {
      final hostKeys = generateKeyPair();
      const token = 'dev-tok-rpc-replaced';
      final offer = PairingOffer(
        endpoint: 'ws://127.0.0.1:6789',
        endpoints: const ['ws://127.0.0.1:6789'],
        publicKeyB64: b64(hostKeys.publicKey),
        deviceToken: token,
      );

      final hosts = <_WakeFakeConn>[];
      final preDialEntered = Completer<void>();
      final releasePreDial = Completer<void>();
      _WakeFakeConn? redundantHost;
      var dials = 0;
      final link = PosseLink(
        offer: offer,
        connect: (url, cancel) async {
          final attempt = ++dials;
          if (attempt == 2) {
            if (!preDialEntered.isCompleted) preDialEntered.complete();
            await releasePreDial.future;
            final h = _WakeFakeConn(hostKeys);
            redundantHost = h;
            hosts.add(h);
            return _CloseHookSocket(h.accept(), throwOnClose: true);
          }
          final h = _WakeFakeConn(hostKeys);
          hosts.add(h);
          return h.accept();
        },
      )
        ..wakeProbe = const Duration(milliseconds: 20)
        ..wakePreDialProbeDelay = const Duration(seconds: 5)
        ..latencyInterval = const Duration(seconds: 30);
      addTearDown(link.close);

      await link.start();
      // 等 start() 发起的后台 _learnQuic 回包结束，避免其回复被 LatencyMeter.probe 误判为新回包
      await Future<void>.delayed(const Duration(milliseconds: 20));
      hosts.first.answerPing = false;

      // 让 probe 先超时并触发 startPreDial，再由并发 open() 抢先换上新 rpc，
      // 这样 preDial 握手完成后必然命中 (won) async 的 rpc != current 分支并触发 throwOnClose。
      final wakeFuture = link.wake();
      await preDialEntered.future;

      final replacedRpc = await link.open();
      final replacedHost = hosts.last;
      releasePreDial.complete();

      final result = await wakeFuture.timeout(
        const Duration(seconds: 2),
        onTimeout: () => throw TimeoutException(
          'PosseLink.wake hung when rpc was replaced mid-wake',
        ),
      );
      expect(identical(result, replacedRpc), isTrue);
      expect(identical(link.rpc, replacedRpc), isTrue);
      expect(link.resuming, isFalse);
      await Future<void>.delayed(const Duration(milliseconds: 30));
      expect(replacedHost.closed, isFalse);
      expect(redundantHost, isNotNull);
      expect(redundantHost!.closed, isTrue);
    },
  );

  test(
    'PosseLink.wake settles immediately on link.close() before preDial timer fires and during _adopt close',
    () async {
      final hostKeys = generateKeyPair();
      const token = 'dev-tok-close-edge';
      final offer = PairingOffer(
        endpoint: 'ws://127.0.0.1:6789',
        endpoints: const ['ws://127.0.0.1:6789'],
        publicKeyB64: b64(hostKeys.publicKey),
        deviceToken: token,
      );

      // 1) startPreDial 定时器触发前调用 close()
      var earlyDials = 0;
      final earlyHosts = <_WakeFakeConn>[];
      final earlyLink = PosseLink(
        offer: offer,
        connect: (url, cancel) async {
          earlyDials++;
          final h = _WakeFakeConn(hostKeys);
          earlyHosts.add(h);
          return h.accept();
        },
      )
        ..wakeProbe = const Duration(seconds: 5)
        ..wakePreDialProbeDelay = const Duration(seconds: 5)
        ..latencyInterval = const Duration(seconds: 30);

      await earlyLink.start();
      earlyHosts.first.answerPing = false;
      final earlyWake = earlyLink.wake();
      // 让 probe 发出请求后再关闭，此时远早于 5s 的 wakePreDialProbeDelay
      await Future<void>.delayed(const Duration(milliseconds: 10));
      await earlyLink.close();
      final earlyResult = await earlyWake.timeout(
        const Duration(seconds: 1),
        onTimeout: () => throw TimeoutException(
          'PosseLink.wake hung when closed before preDial timer fired',
        ),
      );
      expect(earlyResult, isNull);
      expect(earlyLink.resuming, isFalse);
      expect(earlyDials, 1);

      // 2) _adopt 正在 await previous.close() 阻塞时调用 close()
      final previousCloseEntered = Completer<void>();
      final unblockPreviousClose = Completer<void>();
      final adoptHosts = <_WakeFakeConn>[];
      final adoptLink = PosseLink(
        offer: offer,
        connect: (url, cancel) async {
          final h = _WakeFakeConn(hostKeys);
          adoptHosts.add(h);
          final sock = h.accept();
          if (adoptHosts.length == 1) {
            return _CloseHookSocket(
              sock,
              onClose: () async {
                if (!previousCloseEntered.isCompleted) {
                  previousCloseEntered.complete();
                }
                await unblockPreviousClose.future;
              },
            );
          }
          return sock;
        },
      )
        ..wakeProbe = const Duration(seconds: 5)
        ..wakePreDialProbeDelay = const Duration(milliseconds: 10)
        ..latencyInterval = const Duration(seconds: 30);

      await adoptLink.start();
      adoptHosts.first.answerPing = false;
      final adoptWake = adoptLink.wake();
      await previousCloseEntered.future;

      await adoptLink.close();
      final adoptResult = await adoptWake.timeout(
        const Duration(seconds: 1),
        onTimeout: () => throw TimeoutException(
          'PosseLink.wake hung when closed during _adopt previous.close()',
        ),
      );
      expect(adoptResult, isNull);
      expect(adoptLink.resuming, isFalse);
      await Future<void>.delayed(const Duration(milliseconds: 20));
      expect(adoptHosts[1].closed, isTrue);

      unblockPreviousClose.complete();
    },
  );
}

class _CloseHookSocket implements ByteSocket {
  _CloseHookSocket(
    this._inner, {
    this.onClose,
    this.throwOnClose = false,
  });

  final ByteSocket _inner;
  final Future<void> Function()? onClose;
  final bool throwOnClose;

  @override
  Stream<SocketEvent> get events => _inner.events;

  @override
  int? get closeCode => _inner.closeCode;

  @override
  Duration? get transportRtt => _inner.transportRtt;

  @override
  Future<void> sendText(String text) => _inner.sendText(text);

  @override
  Future<void> sendBinary(Uint8List bytes) => _inner.sendBinary(bytes);

  @override
  Future<void> close() async {
    if (onClose != null) {
      await onClose!();
    }
    await _inner.close();
    if (throwOnClose) {
      throw StateError('simulated close error');
    }
  }
}
