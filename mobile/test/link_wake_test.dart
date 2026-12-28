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
  bool closed = false;

  ByteSocket accept() {
    final (client, host) = pipePair();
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
}
