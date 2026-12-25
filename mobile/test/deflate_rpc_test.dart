import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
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
    await rpc.close();
  });
}
