import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
import 'package:posse_mobile/protocol/link.dart';
import 'package:posse_mobile/protocol/pairing.dart';
import 'package:posse_mobile/protocol/race.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/protocol/socket.dart';

class _PipeSocket implements ByteSocket {
  final incoming = StreamController<SocketEvent>();
  final sent = StreamController<SocketEvent>();
  var closed = false;

  @override
  Stream<SocketEvent> get events => incoming.stream;

  @override
  Future<void> sendText(String text) async =>
      sent.add(SocketEvent.text(utf8.encode(text)));

  @override
  Future<void> sendBinary(Uint8List bytes) async =>
      sent.add(SocketEvent.binary(bytes));

  @override
  Future<void> close() async {
    closed = true;
    if (!incoming.isClosed) await incoming.close();
  }

  @override
  int? get closeCode => null;

  @override
  Duration? get transportRtt => null;
}

E2eeSession _makeDesktopSession() => E2eeSession(
  recvKey: repeated(1, 32),
  sendKey: repeated(2, 32),
  id: repeated(3, 32),
  transcriptHash: Uint8List(32),
);

void main() {
  test('declareCapabilities advertises posse.deflate.v1', () async {
    expect(posseCapabilities, contains('posse.deflate.v1'));

    final desk = _makeDesktopSession();
    final socket = _PipeSocket();
    final rpc = PhoneRpc(
      socket: socket,
      session: desk.asPhone(),
      deviceToken: 'tok',
      reader: SocketReader(socket.events),
    )..start();
    final sent = StreamIterator(socket.sent.stream);

    final declare = rpc.declareCapabilities();
    await sent.moveNext();
    final (kind, reqBytes) = desk.openMessage(
      sent.current.bytes,
      binary: sent.current.binary,
      direction: dirMobileToDesktop,
    );
    expect(kind, kindText);
    final req = jsonDecode(utf8.decode(reqBytes)) as Map<String, dynamic>;
    expect(req['method'], 'runtime.clientCapabilities.update');
    final caps = (req['params'] as Map<String, dynamic>)['capabilities'] as List;
    expect(caps, contains('posse.deflate.v1'));

    final replyBytes = Uint8List.fromList(
      utf8.encode(jsonEncode({'id': req['id'], 'ok': true, 'result': {}})),
    );
    socket.incoming.add(
      SocketEvent.binary(
        desk.seal(
          replyBytes,
          direction: dirDesktopToMobile,
          kind: kindText,
        ),
      ),
    );
    await declare;
    await rpc.close();
  });

  test('new phone works with old desktop sending only uncompressed frames', () async {
    final desk = _makeDesktopSession();
    final socket = _PipeSocket();
    final rpc = PhoneRpc(
      socket: socket,
      session: desk.asPhone(),
      deviceToken: 'tok',
      reader: SocketReader(socket.events),
    )..start();
    final sent = StreamIterator(socket.sent.stream);

    final largeText = List.filled(200, 'old-desktop-plain-json-line').join('\n');
    final binaryFuture = rpc.binary.first;
    final replyFuture = rpc.call('files.read', const {'relativePath': 'a.txt'});
    await sent.moveNext();
    final (_, reqBytes) = desk.openMessage(
      sent.current.bytes,
      binary: sent.current.binary,
      direction: dirMobileToDesktop,
    );
    final req = jsonDecode(utf8.decode(reqBytes)) as Map<String, dynamic>;

    // 旧电脑不认 posse.deflate.v1：大终端帧与大 JSON 均走未压缩 0x01 / 0x00。
    final termPlain = Uint8List.fromList([
      0x74,
      1,
      3,
      0,
      ...List.filled(12, 0),
      ...utf8.encode(List.filled(400, 'ansi-plain-snapshot-line\n').join()),
    ]);
    socket.incoming.add(
      SocketEvent.binary(
        desk.seal(termPlain, direction: dirDesktopToMobile, kind: kindBinary),
      ),
    );
    final jsonPlain = Uint8List.fromList(
      utf8.encode(
        jsonEncode({
          'id': req['id'],
          'ok': true,
          'result': {'content': largeText},
        }),
      ),
    );
    socket.incoming.add(
      SocketEvent.binary(
        desk.seal(jsonPlain, direction: dirDesktopToMobile, kind: kindText),
      ),
    );

    expect(await binaryFuture, equals(termPlain));
    expect((await replyFuture)['content'], largeText);
    await rpc.close();
  });

  test('PhoneRpc decodes compressed JSON (0x80) and binary (0x81) frames', () async {
    final desk = _makeDesktopSession();
    final socket = _PipeSocket();
    final rpc = PhoneRpc(
      socket: socket,
      session: desk.asPhone(),
      deviceToken: 'tok',
      reader: SocketReader(socket.events),
    )..start();
    final sent = StreamIterator(socket.sent.stream);

    final binaryFuture = rpc.binary.first;
    final replyFuture = rpc.call('files.read', const {'relativePath': 'zh.md'});
    await sent.moveNext();
    final (_, reqBytes) = desk.openMessage(
      sent.current.bytes,
      binary: sent.current.binary,
      direction: dirMobileToDesktop,
    );
    final req = jsonDecode(utf8.decode(reqBytes)) as Map<String, dynamic>;

    final termPlain = Uint8List.fromList([
      0x74,
      1,
      3,
      0,
      ...List.filled(12, 0),
      ...utf8.encode(List.filled(600, '\x1b[32m+ terminal snapshot\x1b[0m\n').join()),
    ]);
    final termComp = Uint8List.fromList(
      ZLibEncoder(raw: true).convert(termPlain),
    );
    socket.incoming.add(
      SocketEvent.binary(
        desk.seal(
          termComp,
          direction: dirDesktopToMobile,
          kind: kindBinary | kindFlagDeflate,
        ),
      ),
    );

    final body = List.filled(80, '中文压缩响应 🚀 `code` "quote"\n').join();
    final jsonPlain = Uint8List.fromList(
      utf8.encode(
        jsonEncode({
          'id': req['id'],
          'ok': true,
          'result': {'content': body},
        }),
      ),
    );
    final jsonComp = Uint8List.fromList(
      ZLibEncoder(raw: true).convert(jsonPlain),
    );
    socket.incoming.add(
      SocketEvent.binary(
        desk.seal(
          jsonComp,
          direction: dirDesktopToMobile,
          kind: kindText | kindFlagDeflate,
        ),
      ),
    );

    expect(await binaryFuture, equals(termPlain));
    expect((await replyFuture)['content'], body);
    await rpc.close();
  });

  test('inflate bomb over 8 MiB immediately disconnects PhoneRpc', () async {
    final desk = _makeDesktopSession();
    final socket = _PipeSocket();
    final rpc = PhoneRpc(
      socket: socket,
      session: desk.asPhone(),
      deviceToken: 'tok',
      reader: SocketReader(socket.events),
    );
    final closedCompleter = Completer<void>();
    rpc.watchClose(() {
      if (!closedCompleter.isCompleted) closedCompleter.complete();
    });
    rpc.start();

    final sent = StreamIterator(socket.sent.stream);
    final pendingCall = rpc.call('runtime.ping', const {});
    final pendingExpect = expectLater(
      pendingCall,
      throwsA(isA<RpcException>().having((e) => e.code, 'code', 'closed')),
    );
    await sent.moveNext();
    final (_, reqBytes) = desk.openMessage(
      sent.current.bytes,
      binary: sent.current.binary,
      direction: dirMobileToDesktop,
    );
    final req = jsonDecode(utf8.decode(reqBytes)) as Map<String, dynamic>;

    // 10 MiB 全零压成 ~10 KiB raw deflate（合法 AEAD 封装）
    final bombComp = Uint8List.fromList(
      ZLibEncoder(raw: true).convert(Uint8List(10 * 1024 * 1024)),
    );
    expect(bombComp.length, lessThan(20 * 1024));
    socket.incoming.add(
      SocketEvent.binary(
        desk.seal(
          bombComp,
          direction: dirDesktopToMobile,
          kind: kindText | kindFlagDeflate,
        ),
      ),
    );
    // 紧随其后的合法回复绝不能被消费
    socket.incoming.add(
      SocketEvent.binary(
        desk.seal(
          Uint8List.fromList(
            utf8.encode(jsonEncode({'id': req['id'], 'ok': true, 'result': {}})),
          ),
          direction: dirDesktopToMobile,
          kind: kindText,
        ),
      ),
    );

    await closedCompleter.future.timeout(const Duration(seconds: 3));
    expect(socket.closed, isTrue);
    expect(rpc.inflateFailed, isTrue);
    await pendingExpect;
  });

  test('corrupt deflate stream immediately disconnects PhoneRpc', () async {
    final desk = _makeDesktopSession();
    final socket = _PipeSocket();
    final rpc = PhoneRpc(
      socket: socket,
      session: desk.asPhone(),
      deviceToken: 'tok',
      reader: SocketReader(socket.events),
    );
    final closedCompleter = Completer<void>();
    rpc.watchClose(() {
      if (!closedCompleter.isCompleted) closedCompleter.complete();
    });
    rpc.start();

    final pendingCall = rpc.call('runtime.ping', const {});
    final pendingExpect = expectLater(
      pendingCall,
      throwsA(isA<RpcException>().having((e) => e.code, 'code', 'closed')),
    );
    // 合法 AEAD 0x80 帧，内部为非法 RFC 1951 保留块类型 BTYPE=11
    final corrupt = Uint8List.fromList([0x07, 0x00, 0x00, 0x00]);
    socket.incoming.add(
      SocketEvent.binary(
        desk.seal(
          corrupt,
          direction: dirDesktopToMobile,
          kind: kindText | kindFlagDeflate,
        ),
      ),
    );

    await closedCompleter.future.timeout(const Duration(seconds: 3));
    expect(socket.closed, isTrue);
    expect(rpc.inflateFailed, isTrue);
    await pendingExpect;
  });

  test('tampered deflate flag fails AEAD without advancing recvN or dropping link', () async {
    final desk = _makeDesktopSession();
    final socket = _PipeSocket();
    var lost = false;
    final rpc = PhoneRpc(
      socket: socket,
      session: desk.asPhone(),
      deviceToken: 'tok',
      reader: SocketReader(socket.events),
    )..watchClose(() => lost = true)
     ..start();
    final sent = StreamIterator(socket.sent.stream);

    final replyFuture = rpc.call('runtime.ping', const {});
    await sent.moveNext();
    final (_, reqBytes) = desk.openMessage(
      sent.current.bytes,
      binary: sent.current.binary,
      direction: dirMobileToDesktop,
    );
    final req = jsonDecode(utf8.decode(reqBytes)) as Map<String, dynamic>;

    final goodFrame = desk.seal(
      Uint8List.fromList(
        utf8.encode(
          jsonEncode({
            'id': req['id'],
            'ok': true,
            'result': {'pong': true},
          }),
        ),
      ),
      direction: dirDesktopToMobile,
      kind: kindText,
    );
    // 先发篡改首字节的副本（0x00 → 0x80），AEAD 拒绝且计数器不前进；
    final tampered = Uint8List.fromList(goodFrame)..[0] = kindText | kindFlagDeflate;
    socket.incoming.add(SocketEvent.binary(tampered));
    // 再发真正合法帧，同一计数器仍能顺利解开。
    socket.incoming.add(SocketEvent.binary(goodFrame));

    final reply = await replyFuture;
    expect(reply['pong'], isTrue);
    expect(lost, isFalse);
    expect(rpc.inflateFailed, isFalse);
    await rpc.close();
  });

  test(
    'PosseLink drops posse.deflate.v1 on reconnect after E2eeInflateException',
    () async {
      final hostKeys = generateKeyPair();
      final offer = PairingOffer(
        endpoint: 'ws://host',
        endpoints: const ['ws://host'],
        deviceToken: 'tok',
        publicKeyB64: b64(hostKeys.publicKey),
      );
      final declaredPerConn = <List<String>>[];
      var connIndex = 0;

      final link = PosseLink(
        offer: offer,
        connect: (url, cancel) async {
          final idx = ++connIndex;
          final (client, host) = pipePair();
          unawaited(
            _serveMockHost(
              host,
              hostKeys,
              'tok',
              onCaps: (caps) => declaredPerConn.add(caps),
              // 第 1 条连接收到首个普通请求后下发损坏压缩帧触发 E2eeInflateException；
              // 第 2 条连接自动降级不再声明 posse.deflate.v1，正常回包自愈。
              corruptOnFirstCall: idx == 1,
            ),
          );
          return client;
        },
      )
        ..reopenInitialDelay = const Duration(milliseconds: 20)
        ..reopenMaxDelay = const Duration(milliseconds: 100)
        ..latencyInterval = const Duration(seconds: 30);

      final first = await link.start();
      expect(declaredPerConn, hasLength(1));
      expect(declaredPerConn[0], contains(deflateCapability));
      expect(link.deflateDisabled, isFalse);

      final reconnected = link.connections.first;
      final firstCall = first.call('status.get', const {});
      await expectLater(
        firstCall,
        throwsA(isA<RpcException>().having((e) => e.code, 'code', 'closed')),
      );
      expect(first.inflateFailed, isTrue);

      final second = await reconnected.timeout(const Duration(seconds: 3));
      expect(identical(second, first), isFalse);
      expect(link.deflateDisabled, isTrue);
      expect(declaredPerConn, hasLength(2));
      expect(declaredPerConn[1], isNot(contains(deflateCapability)));

      final status = await second.call('status.get', const {});
      expect(status['ok'], isTrue);
      await link.close();
    },
  );

  test(
    'PosseLink keeps exponential backoff across short-lived drops and resets after stable connection',
    () async {
      final hostKeys = generateKeyPair();
      final offer = PairingOffer(
        endpoint: 'ws://host',
        endpoints: const ['ws://host'],
        deviceToken: 'tok',
        publicKeyB64: b64(hostKeys.publicKey),
      );
      final connectTimes = <DateTime>[];
      var connIndex = 0;

      final link = PosseLink(
        offer: offer,
        connect: (url, cancel) async {
          final idx = ++connIndex;
          connectTimes.add(DateTime.now());
          final (client, host) = pipePair();
          unawaited(
            _serveMockHost(
              host,
              hostKeys,
              'tok',
              // 前 4 条连接在握手完成后立刻下发损坏压缩帧（短命连接 < 5s）；
              // 第 5 条保持存活，供后续验证稳定存活后重置退避。
              corruptImmediately: idx <= 4,
            ),
          );
          return client;
        },
      )
        ..reopenInitialDelay = const Duration(milliseconds: 40)
        ..reopenMaxDelay = const Duration(milliseconds: 160)
        ..stableConnectionDuration = const Duration(seconds: 5)
        ..latencyInterval = const Duration(seconds: 30);

      final reopens = <PhoneRpc>[];
      final sub = link.connections.listen(reopens.add);
      await link.start();

      // 等待第 5 条稳定连接建立（总共 1 次 start + 4 次短命重连）
      final deadline = DateTime.now().add(const Duration(seconds: 5));
      while (connectTimes.length < 5 && DateTime.now().isBefore(deadline)) {
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
      expect(connectTimes.length, 5);

      // 4 次重连间隔对应 40ms -> 80ms -> 160ms -> 160ms（短命连接不重置退避）
      final gaps = [
        for (var i = 1; i < connectTimes.length; i++)
          connectTimes[i].difference(connectTimes[i - 1]).inMilliseconds,
      ];
      expect(gaps[0], greaterThanOrEqualTo(30), reason: 'gaps=$gaps');
      expect(gaps[1], greaterThanOrEqualTo(65), reason: 'gaps=$gaps');
      expect(gaps[2], greaterThanOrEqualTo(135), reason: 'gaps=$gaps');
      expect(gaps[3], greaterThanOrEqualTo(135), reason: 'gaps=$gaps');
      expect(gaps[2], greaterThan(gaps[0] * 2), reason: 'backoff did not grow: $gaps');

      // 调小稳定阈值，让第 5 条连接稳定存活超过阈值后再断开，验证下次重连重置回初始退避（40ms）
      link.stableConnectionDuration = const Duration(milliseconds: 80);
      await Future<void>.delayed(const Duration(milliseconds: 110));
      final beforeStableDrop = DateTime.now();
      final nextAfterStable = link.connections.first;
      link.rpc!.drop();
      await nextAfterStable.timeout(const Duration(seconds: 3));
      final resetGap = connectTimes.last
          .difference(beforeStableDrop)
          .inMilliseconds;
      expect(
        resetGap,
        lessThan(130),
        reason: 'expected reset to initial 40ms backoff after stable connection, got ${resetGap}ms',
      );

      await sub.cancel();
      await link.close();
    },
  );

  test('localeChanged preserves disableDeflate when link disabled deflate', () {
    final fakeRpc = _DeflateCapRpc();
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    addTearDown(model.dispose);
    model.offer = const PairingOffer(
      endpoint: 'ws://127.0.0.1:6790',
      endpoints: ['ws://127.0.0.1:6790'],
      deviceToken: 'tok',
      publicKeyB64: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=',
    );
    model.link = _DeflateDisabledLink(fakeRpc);

    model.localeChanged();

    expect(fakeRpc.disableDeflateCalls, [true]);
  });
}

class _DeflateCapRpc implements PhoneRpc {
  final disableDeflateCalls = <bool>[];

  @override
  Future<void> declareCapabilities({
    Map<String, Object?>? phone,
    bool disableDeflate = false,
    bool? foreground,
  }) async {
    disableDeflateCalls.add(disableDeflate);
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _DeflateDisabledLink implements PosseLink {
  _DeflateDisabledLink(this.rpc);
  @override
  final PhoneRpc? rpc;
  @override
  bool get deflateDisabled => true;
  @override
  Future<void> close() async {}
  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

Future<void> _serveMockHost(
  ByteSocket host,
  KeyPair hostKeys,
  String token, {
  void Function(List<String> caps)? onCaps,
  bool corruptOnFirstCall = false,
  bool corruptImmediately = false,
}) async {
  final reader = SocketReader(host.events);
  try {
    final helloEvent = await reader.next(CancelToken());
    final helloMap =
        jsonDecode(utf8.decode(helloEvent.bytes)) as Map<String, dynamic>;
    final hello = Hello(
      clientPublicKey: decode32(helloMap['clientPublicKeyB64'])!,
      clientNonce: decode32(helloMap['clientNonceB64'])!,
      context: const HelloContext(
        protocol: protocolName,
        initiator: 'mobile',
        responder: 'desktop',
        transport: 'direct',
      ),
    );
    final desktopNonce = randomBytes(32);
    final ready = Ready(
      desktopPublicKey: hostKeys.publicKey,
      clientNonce: hello.clientNonce,
      desktopNonce: desktopNonce,
      context: hello.context,
    );
    await host.sendText(jsonEncode(ready.toJson()));

    final session = deriveSession(
      shared: beforeNm(hello.clientPublicKey, hostKeys.secretKey),
      transcript: encodeTranscript(hello, ready),
      clientNonce: hello.clientNonce,
      desktopNonce: desktopNonce,
    );
    final authEvent = await reader.next(CancelToken());
    final (_, authPlain) = session.openMessage(
      authEvent.bytes,
      binary: authEvent.binary,
      direction: dirMobileToDesktop,
    );
    final auth = jsonDecode(utf8.decode(authPlain)) as Map<String, dynamic>;
    if (auth['deviceToken'] != token) {
      await host.close();
      return;
    }
    Future<void> sendJson(Map<String, Object?> payload) => host.sendBinary(
      session.seal(
        Uint8List.fromList(utf8.encode(jsonEncode(payload))),
        direction: dirDesktopToMobile,
        kind: kindText,
      ),
    );
    await sendJson({
      'type': 'e2ee_authenticated',
      'v': 2,
      'transcriptHashB64': b64(session.transcriptHash),
    });

    var sentCorrupt = false;
    while (true) {
      final event = await reader.next(CancelToken());
      final (kind, plain) = session.openMessage(
        event.bytes,
        binary: event.binary,
        direction: dirMobileToDesktop,
      );
      if (kind != kindText) continue;
      final req = jsonDecode(utf8.decode(plain)) as Map<String, dynamic>;
      final method = req['method'] as String?;
      if (method == 'runtime.clientCapabilities.update') {
        final params = req['params'] as Map<String, dynamic>;
        final caps = [
          for (final c in params['capabilities'] as List<dynamic>) c as String,
        ];
        onCaps?.call(caps);
        await sendJson({'id': req['id'], 'ok': true, 'result': {}});
        if (corruptImmediately) {
          await host.sendBinary(
            session.seal(
              Uint8List.fromList([0x07, 0x00, 0x00, 0x00]),
              direction: dirDesktopToMobile,
              kind: kindText | kindFlagDeflate,
            ),
          );
          return;
        }
        continue;
      }
      if (corruptOnFirstCall && !sentCorrupt) {
        sentCorrupt = true;
        await host.sendBinary(
          session.seal(
            Uint8List.fromList([0x07, 0x00, 0x00, 0x00]),
            direction: dirDesktopToMobile,
            kind: kindText | kindFlagDeflate,
          ),
        );
        return;
      }
      await sendJson({
        'id': req['id'],
        'ok': true,
        'result': {'ok': true},
      });
    }
  } catch (_) {
  } finally {
    await reader.cancel();
    await host.close();
  }
}
