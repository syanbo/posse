import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/protocol/e2ee.dart';

Uint8List _hex(String text) {
  if (text.isEmpty) return Uint8List(0);
  final out = Uint8List(text.length ~/ 2);
  for (var i = 0; i < out.length; i++) {
    out[i] = int.parse(text.substring(i * 2, i * 2 + 2), radix: 16);
  }
  return out;
}

void main() {
  test('transcript vector matches the Go fixture', () {
    final context = HelloContext(
      protocol: protocolName,
      initiator: 'mobile',
      responder: 'desktop',
      transport: 'relay',
      relayHostId: 'AbCdEf0123_-xyZ9',
    );
    // 固定向量来自 Orca 的 fixture，握手记录里写的是它的分帧 2；帧本身按分帧 3 封
    final hello = Hello(
      clientPublicKey: repeated(1, 32),
      clientNonce: repeated(2, 32),
      context: context,
      framing: 2,
    );
    final ready = Ready(
      desktopPublicKey: repeated(3, 32),
      clientNonce: repeated(2, 32),
      desktopNonce: repeated(4, 32),
      context: context,
      framing: 2,
    );
    final transcript = encodeTranscript(hello, ready);
    expect(transcript.length, 1347);
    final session = deriveSession(
      shared: repeated(5, 32),
      transcript: transcript,
      clientNonce: repeated(2, 32),
      desktopNonce: repeated(4, 32),
    );
    expect(
      hexOf(session.transcriptHash),
      'ca6385f8bbf64a223fdd59587bfb67e2373891ce9e6d85ab41df8b7a20a168e3',
    );
    expect(
      hexOf(session.recvKey),
      'df17ff534df77fd3a30999f4e6200c8fcedefbb15d369301ca62c3cdfea9559a',
    );
    expect(
      hexOf(session.sendKey),
      '71365fcf8212a6d63caf909ee28de3c8f689682ef298a374136055e0ab1cde4a',
    );
    expect(
      hexOf(session.id),
      '339ae1f2bdff63481857d2813c2f19dd1f5aa4824705d5e5daeb25dae7b9196e',
    );

    final frame = session.seal(
      Uint8List.fromList(utf8.encode('hi')),
      direction: dirDesktopToMobile,
      kind: kindText,
    );
    expect(hexOf(frame), '00869982af5c7f1b336995806e50addaf9e497');
    final phone = session.asPhone();
    // 主机已经把发送计数加到 1。手机是另一套计数，从 0 解开这一帧。
    expect(
      utf8.decode(
        phone.open(frame, direction: dirDesktopToMobile, kind: kindText),
      ),
      'hi',
    );
    expect(
      () => phone.open(frame, direction: dirDesktopToMobile, kind: kindText),
      throwsA(isA<E2eeException>()),
    );
  });

  test('phone and host round-trip text and binary', () {
    final hostKeys = generateKeyPair();
    final clientKeys = generateKeyPair();
    final clientNonce = repeated(7, 32);
    final desktopNonce = repeated(8, 32);
    const context = HelloContext(
      protocol: protocolName,
      initiator: 'mobile',
      responder: 'desktop',
      transport: 'direct',
    );
    final hello = Hello(
      clientPublicKey: clientKeys.publicKey,
      clientNonce: clientNonce,
      context: context,
    );
    final ready = Ready(
      desktopPublicKey: hostKeys.publicKey,
      clientNonce: clientNonce,
      desktopNonce: desktopNonce,
      context: context,
    );
    final transcript = encodeTranscript(hello, ready);
    final host = deriveSession(
      shared: beforeNm(clientKeys.publicKey, hostKeys.secretKey),
      transcript: transcript,
      clientNonce: clientNonce,
      desktopNonce: desktopNonce,
    );
    final phone = deriveSession(
      shared: beforeNm(hostKeys.publicKey, clientKeys.secretKey),
      transcript: transcript,
      clientNonce: clientNonce,
      desktopNonce: desktopNonce,
    ).asPhone();
    expect(hexOf(host.recvKey), hexOf(phone.sendKey));

    final frames = <Uint8List>[];
    for (var i = 0; i < 3; i++) {
      final payload = Uint8List.fromList(utf8.encode('{"n":$i}'));
      final frame = phone.seal(
        payload,
        direction: dirMobileToDesktop,
        kind: kindText,
      );
      frames.add(frame);
      expect(
        utf8.decode(
          host.open(frame, direction: dirMobileToDesktop, kind: kindText),
        ),
        '{"n":$i}',
      );
    }
    // 重放旧帧要被拒绝
    expect(
      () => host.open(frames[0], direction: dirMobileToDesktop, kind: kindText),
      throwsA(isA<E2eeException>()),
    );

    for (final kind in [kindText, kindBinary, kindText]) {
      final frame = host.seal(
        Uint8List.fromList(utf8.encode('hi')),
        direction: dirDesktopToMobile,
        kind: kind,
      );
      final plain = phone.open(
        frame,
        direction: dirDesktopToMobile,
        kind: kind,
      );
      expect(utf8.decode(plain), 'hi');
    }
  });

  test('ready rejects extra keys and relay', () {
    final hello = Hello(
      clientPublicKey: repeated(1, 32),
      clientNonce: repeated(2, 32),
      context: const HelloContext(
        protocol: protocolName,
        initiator: 'mobile',
        responder: 'desktop',
        transport: 'direct',
      ),
    );
    final good = Ready(
      desktopPublicKey: repeated(3, 32),
      clientNonce: hello.clientNonce,
      desktopNonce: repeated(4, 32),
      context: hello.context,
    );
    expect(parseReady(jsonEncode(good.toJson()), hello), isNotNull);
    final extra = good.toJson()..['x'] = 1;
    expect(parseReady(jsonEncode(extra), hello), isNull);
    final relay = Hello(
      clientPublicKey: hello.clientPublicKey,
      clientNonce: hello.clientNonce,
      context: const HelloContext(
        protocol: protocolName,
        initiator: 'mobile',
        responder: 'desktop',
        transport: 'relay',
        relayHostId: 'AbCdEf0123_-xyZ9',
      ),
    );
    final relayReady = Ready(
      desktopPublicKey: repeated(3, 32),
      clientNonce: relay.clientNonce,
      desktopNonce: repeated(4, 32),
      context: relay.context,
    );
    expect(parseReady(jsonEncode(relayReady.toJson()), relay), isNull);
  });

  test('ready must select the framing the hello offered', () {
    final hello = Hello(
      clientPublicKey: repeated(1, 32),
      clientNonce: repeated(2, 32),
      context: const HelloContext(
        protocol: protocolName,
        initiator: 'mobile',
        responder: 'desktop',
        transport: 'direct',
      ),
    );
    expect(hello.toJson()['capabilities'], containsPair('framing', [3]));
    Ready ready(int framing) => Ready(
      desktopPublicKey: repeated(3, 32),
      clientNonce: hello.clientNonce,
      desktopNonce: repeated(4, 32),
      context: hello.context,
      framing: framing,
    );
    expect(
      parseReady(jsonEncode(ready(framingBinary).toJson()), hello)?.framing,
      framingBinary,
    );
    expect(parseReady(jsonEncode(ready(2).toJson()), hello), isNull);
  });

  test('a frame adds 17 bytes', () {
    final s = E2eeSession(
      recvKey: repeated(1, 32),
      sendKey: repeated(2, 32),
      id: repeated(9, 32),
      transcriptHash: Uint8List(32),
    );
    final frame = s.seal(
      Uint8List(10),
      direction: dirDesktopToMobile,
      kind: kindBinary,
    );
    expect(frame.length - 10, 17);
  });

  test(
    'binary framing rejects replays, gaps and short frames without moving on',
    () {
      E2eeSession make() => E2eeSession(
        recvKey: repeated(1, 32),
        sendKey: repeated(2, 32),
        id: repeated(9, 32),
        transcriptHash: Uint8List(32),
      );
      final host = make();
      final phone = host.asPhone();
      Uint8List next(String text) => host.seal(
        Uint8List.fromList(utf8.encode(text)),
        direction: dirDesktopToMobile,
        kind: kindText,
      );
      String open(Uint8List frame) => utf8.decode(
        phone
            .openMessage(frame, binary: true, direction: dirDesktopToMobile)
            .$2,
      );
      final first = next('a');
      final second = next('b');
      final bad = [
        second, // 跳号
        Uint8List.fromList([kindText, ...List.filled(16, 0)]), // 恰好只有标签
        Uint8List.fromList([kindText, 1, 2, 3]), // 不足标签长度
        Uint8List.fromList([kindText]),
        Uint8List(0),
      ];
      for (final frame in bad) {
        expect(() => open(frame), throwsA(isA<E2eeException>()));
      }
      expect(phone.recvN, 0);
      expect(open(first), 'a');
      expect(() => open(first), throwsA(isA<E2eeException>())); // 重放
      expect(open(second), 'b');
    },
  );

  test('binary framing tells messages from binary frames by the kind byte', () {
    E2eeSession make() => E2eeSession(
      recvKey: repeated(1, 32),
      sendKey: repeated(2, 32),
      id: repeated(9, 32),
      transcriptHash: Uint8List(32),
    );
    final host = make();
    final phone = host.asPhone();
    for (final kind in [kindText, kindBinary, kindBinary, kindText]) {
      final frame = host.seal(
        Uint8List.fromList(utf8.encode('k$kind')),
        direction: dirDesktopToMobile,
        kind: kind,
      );
      final (got, plain) = phone.openMessage(
        frame,
        binary: true,
        direction: dirDesktopToMobile,
      );
      expect(got, kind);
      expect(utf8.decode(plain), 'k$kind');
    }
    // 改了 nonce 里的 kind：nonce 对不上，解不开
    final frame = host.seal(
      Uint8List.fromList([1]),
      direction: dirDesktopToMobile,
      kind: kindText,
    );
    frame[0] = kindBinary;
    expect(
      () =>
          phone.openMessage(frame, binary: true, direction: dirDesktopToMobile),
      throwsA(isA<E2eeException>()),
    );
    // 不收文本帧
    final next = host.seal(
      Uint8List.fromList([2]),
      direction: dirDesktopToMobile,
      kind: kindText,
    );
    expect(
      () =>
          phone.openMessage(next, binary: false, direction: dirDesktopToMobile),
      throwsA(isA<E2eeException>()),
    );
  });

  test('shared deflate golden vectors match Go byte-for-byte', () {
    final file = File('../testdata/mobile/deflate_vectors.json');
    expect(file.existsSync(), isTrue, reason: '缺少共享黄金向量 ${file.path}');
    final doc = jsonDecode(file.readAsStringSync()) as Map<String, dynamic>;
    expect(doc['capability'], 'posse.deflate.v1');

    final sessMap = doc['session'] as Map<String, dynamic>;
    final recvKey = _hex(sessMap['recv_key_hex'] as String);
    final sendKey = _hex(sessMap['send_key_hex'] as String);
    final sessionId = _hex(sessMap['id_hex'] as String);

    E2eeSession makeDesk(int counter) => E2eeSession(
      recvKey: recvKey,
      sendKey: sendKey,
      id: sessionId,
      transcriptHash: Uint8List(32),
    )
      ..sendN = counter
      ..recvN = counter;

    final validCases = doc['valid'] as List<dynamic>;
    expect(validCases, isNotEmpty);
    for (final raw in validCases) {
      final tc = raw as Map<String, dynamic>;
      final name = tc['name'] as String;
      final counter = tc['counter'] as int;
      final baseKind = tc['base_kind'] as int;
      final wireKind = tc['wire_kind'] as int;
      final plain = Uint8List.fromList(base64Decode(tc['plain_b64'] as String));
      final wirePayload = Uint8List.fromList(
        base64Decode(tc['wire_payload_b64'] as String),
      );
      final wantFrame = Uint8List.fromList(
        base64Decode(tc['frame_b64'] as String),
      );

      final desk = makeDesk(counter);
      final gotFrame = desk.seal(
        wirePayload,
        direction: dirDesktopToMobile,
        kind: wireKind,
      );
      expect(gotFrame, equals(wantFrame), reason: 'seal mismatch: $name');

      final phone = makeDesk(counter).asPhone()..recvN = counter;
      final (gotKind, gotPlain) = phone.openMessage(
        wantFrame,
        binary: true,
        direction: dirDesktopToMobile,
      );
      expect(gotKind, baseKind, reason: 'logical kind mismatch: $name');
      expect(gotPlain, equals(plain), reason: 'plain mismatch: $name');
      expect(phone.recvN, counter + 1, reason: 'recvN mismatch: $name');
    }

    final rejectCases = doc['reject'] as List<dynamic>;
    expect(rejectCases, isNotEmpty);
    for (final raw in rejectCases) {
      final tc = raw as Map<String, dynamic>;
      final name = tc['name'] as String;
      final dir = tc['dir'] as int;
      final counter = tc['counter'] as int;
      final frame = Uint8List.fromList(base64Decode(tc['frame_b64'] as String));
      final reason = tc['reason'] as String;
      final advances = tc['advances_recv_n'] as bool;

      if (dir == dirDesktopToMobile) {
        final phone = makeDesk(counter).asPhone()..recvN = counter;
        if (reason == 'aead_failed') {
          expect(
            () => phone.openMessage(
              frame,
              binary: true,
              direction: dirDesktopToMobile,
            ),
            throwsA(
              isA<E2eeException>().having(
                (e) => e is E2eeInflateException,
                'isInflate',
                isFalse,
              ),
            ),
            reason: name,
          );
        } else {
          expect(
            () => phone.openMessage(
              frame,
              binary: true,
              direction: dirDesktopToMobile,
            ),
            throwsA(isA<E2eeInflateException>()),
            reason: name,
          );
        }
        expect(
          phone.recvN,
          advances ? counter + 1 : counter,
          reason: 'recvN after $name',
        );
      } else {
        final desk = makeDesk(counter);
        expect(
          () => desk.openMessage(
            frame,
            binary: true,
            direction: dirMobileToDesktop,
          ),
          throwsA(
            isA<E2eeException>().having(
              (e) => e is E2eeInflateException,
              'isInflate',
              isFalse,
            ),
          ),
          reason: name,
        );
        expect(desk.recvN, counter, reason: 'recvN after $name');
      }
    }
  });

  test('inflateRawBounded enforces exact byte cap and rejects empty/bad input', () {
    final exact = Uint8List(4096);
    final exactComp = Uint8List.fromList(ZLibEncoder(raw: true).convert(exact));
    expect(
      inflateRawBounded(exactComp, maxBytes: 4096),
      equals(exact),
    );
    expect(
      () => inflateRawBounded(exactComp, maxBytes: 4095),
      throwsA(isA<E2eeInflateException>()),
    );
    expect(
      () => inflateRawBounded(Uint8List(0)),
      throwsA(isA<E2eeInflateException>()),
    );

    // 默认 maxInflatedBytes（8 MiB = 8,388,608 B）精确边界：恰好 8 MiB 放行，8 MiB + 1 B 拒绝。
    final maxExactComp = Uint8List.fromList(
      ZLibEncoder(raw: true).convert(Uint8List(maxInflatedBytes)),
    );
    final maxExactOut = inflateRawBounded(maxExactComp);
    expect(maxExactOut.length, maxInflatedBytes);

    final maxOverComp = Uint8List.fromList(
      ZLibEncoder(raw: true).convert(Uint8List(maxInflatedBytes + 1)),
    );
    expect(
      () => inflateRawBounded(maxOverComp),
      throwsA(isA<E2eeInflateException>()),
    );

    // 非法 wireKind（非 0x00/0x01/0x80/0x81）在验签前即拒绝，不推进计数器。
    final host = E2eeSession(
      recvKey: repeated(1, 32),
      sendKey: repeated(2, 32),
      id: repeated(9, 32),
      transcriptHash: Uint8List(32),
    );
    final phone = host.asPhone();
    for (final badKind in [0x02, 0x40, 0x82, 0xc0]) {
      final frame = host.seal(
        Uint8List.fromList([0x03, 0x00]),
        direction: dirDesktopToMobile,
        kind: badKind,
      );
      expect(
        () => phone.openMessage(
          frame,
          binary: true,
          direction: dirDesktopToMobile,
        ),
        throwsA(isA<E2eeException>()),
      );
      expect(phone.recvN, 0);
    }
  });
}
