import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:fake_async/fake_async.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
import 'package:posse_mobile/protocol/latency.dart';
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
  recvKey: repeated(11, 32),
  sendKey: repeated(22, 32),
  id: repeated(33, 32),
  transcriptHash: Uint8List(32),
);

Uint8List _makeChunkFrame({
  required int flags,
  required int msgId,
  required int totalLen,
  required List<int> body,
}) {
  final out = Uint8List(frameChunkHeader + body.length);
  out[0] = bulkMagic;
  out[1] = 1;
  out[2] = opFrameChunk;
  out[3] = flags;
  final view = ByteData.sublistView(out);
  view.setUint32(4, msgId, Endian.little);
  view.setUint32(8, totalLen, Endian.little);
  out.setRange(frameChunkHeader, out.length, body);
  return out;
}

void _sendDesktopBinary(
  _PipeSocket socket,
  E2eeSession desk,
  Uint8List plain,
) {
  socket.incoming.add(
    SocketEvent.binary(
      desk.seal(plain, direction: dirDesktopToMobile, kind: kindBinary),
    ),
  );
}

class _FakePingRpc extends PhoneRpc {
  _FakePingRpc(this._handler)
    : super(
        socket: _PipeSocket(),
        session: _makeDesktopSession().asPhone(),
        deviceToken: 'tok',
        reader: SocketReader(const Stream<SocketEvent>.empty()),
      );

  final Future<void> Function(_FakePingRpc rpc, String method, Duration timeout)
  _handler;
  var dropped = false;
  var pingCount = 0;

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration timeout = const Duration(seconds: 20),
  }) async {
    pingCount++;
    await _handler(this, method, timeout);
    return const {};
  }

  @override
  void drop() {
    dropped = true;
  }
}

void main() {
  test('posseCapabilities advertises posse.chunk.v1 and keeps upload bulkChunk 64KB', () {
    expect(posseCapabilities, contains(chunkCapability));
    expect(bulkChunk, 64 * 1024);
  });

  test('reassembles plain, deflated JSON and binary opFrameChunk frames', () async {
    final desk = _makeDesktopSession();
    final socket = _PipeSocket();
    final rpc = PhoneRpc(
      socket: socket,
      session: desk.asPhone(),
      deviceToken: 'tok',
      reader: SocketReader(socket.events),
    )..start();
    final sent = StreamIterator(socket.sent.stream);

    // 1) 压缩 JSON 分片重组
    final callFuture = rpc.call('history.list', const {'limit': 60});
    await sent.moveNext();
    final (_, reqBytes) = desk.openMessage(
      sent.current.bytes,
      binary: sent.current.binary,
      direction: dirMobileToDesktop,
    );
    final reqId = (jsonDecode(utf8.decode(reqBytes)) as Map)['id'] as String;

    final jsonBytes = Uint8List.fromList(
      utf8.encode(
        jsonEncode({
          'id': reqId,
          'ok': true,
          'result': {'text': 'hello ' * 4000},
        }),
      ),
    );
    final compressed = Uint8List.fromList(ZLibEncoder(raw: true).convert(jsonBytes));
    final mid = compressed.length ~/ 2;
    _sendDesktopBinary(
      socket,
      desk,
      _makeChunkFrame(
        flags: chunkFlagDeflate,
        msgId: 1,
        totalLen: compressed.length,
        body: compressed.sublist(0, mid),
      ),
    );
    _sendDesktopBinary(
      socket,
      desk,
      _makeChunkFrame(
        flags: chunkFlagDeflate | chunkFlagFinal,
        msgId: 1,
        totalLen: compressed.length,
        body: compressed.sublist(mid),
      ),
    );

    final res = await callFuture;
    expect(res['text'], 'hello ' * 4000);
    expect(rpc.dataProgress, 2);

    // 2) 二进制流大帧分片重组（模拟不可压缩终端快照）
    final receivedBin = <Uint8List>[];
    final sub = rpc.binary.listen(receivedBin.add);
    final binPayload = Uint8List.fromList(
      List<int>.generate(1024, (i) => (i * 31 + 7) & 0xff),
    );
    _sendDesktopBinary(
      socket,
      desk,
      _makeChunkFrame(
        flags: chunkFlagBinary,
        msgId: 2,
        totalLen: binPayload.length,
        body: binPayload.sublist(0, 400),
      ),
    );
    _sendDesktopBinary(
      socket,
      desk,
      _makeChunkFrame(
        flags: chunkFlagBinary | chunkFlagFinal,
        msgId: 2,
        totalLen: binPayload.length,
        body: binPayload.sublist(400),
      ),
    );
    await Future<void>.delayed(const Duration(milliseconds: 20));
    expect(receivedBin, hasLength(1));
    expect(receivedBin.single, orderedEquals(binPayload));
    expect(rpc.dataProgress, 4);

    await sub.cancel();
    await rpc.close();
  });

  group('fatal opFrameChunk violations disconnect immediately without setting inflateFailed', () {
    Future<void> expectImmediateDrop(
      void Function(_PipeSocket socket, E2eeSession desk) sendBad,
    ) async {
      final desk = _makeDesktopSession();
      final socket = _PipeSocket();
      final rpc = PhoneRpc(
        socket: socket,
        session: desk.asPhone(),
        deviceToken: 'tok',
        reader: SocketReader(socket.events),
      );
      final lost = Completer<void>();
      rpc.watchClose(() {
        if (!lost.isCompleted) lost.complete();
      });
      rpc.start();

      sendBad(socket, desk);
      await lost.future.timeout(const Duration(seconds: 2));
      expect(rpc.inflateFailed, isFalse);
      expect(socket.closed, isTrue);
    }

    test('empty chunk payload', () async {
      await expectImmediateDrop((s, d) {
        _sendDesktopBinary(
          s,
          d,
          _makeChunkFrame(flags: chunkFlagFinal, msgId: 1, totalLen: 10, body: const []),
        );
      });
    });

    test('unknown flags bits set', () async {
      await expectImmediateDrop((s, d) {
        _sendDesktopBinary(
          s,
          d,
          _makeChunkFrame(flags: 0x08 | chunkFlagFinal, msgId: 1, totalLen: 4, body: [1, 2, 3, 4]),
        );
      });
    });

    test('totalLen exceeds 8 MiB', () async {
      await expectImmediateDrop((s, d) {
        _sendDesktopBinary(
          s,
          d,
          _makeChunkFrame(
            flags: 0,
            msgId: 1,
            totalLen: maxInflatedBytes + 1,
            body: [1, 2, 3, 4],
          ),
        );
      });
    });

    test('interleaved new msgId before final chunk', () async {
      await expectImmediateDrop((s, d) {
        _sendDesktopBinary(
          s,
          d,
          _makeChunkFrame(flags: 0, msgId: 1, totalLen: 10, body: [1, 2, 3, 4]),
        );
        _sendDesktopBinary(
          s,
          d,
          _makeChunkFrame(flags: chunkFlagFinal, msgId: 2, totalLen: 4, body: [5, 6, 7, 8]),
        );
      });
    });

    test('mismatched flags on continuation chunk', () async {
      await expectImmediateDrop((s, d) {
        _sendDesktopBinary(
          s,
          d,
          _makeChunkFrame(flags: 0, msgId: 1, totalLen: 8, body: [1, 2, 3, 4]),
        );
        _sendDesktopBinary(
          s,
          d,
          _makeChunkFrame(
            flags: chunkFlagDeflate | chunkFlagFinal,
            msgId: 1,
            totalLen: 8,
            body: [5, 6, 7, 8],
          ),
        );
      });
    });

    test('final chunk length mismatch', () async {
      await expectImmediateDrop((s, d) {
        _sendDesktopBinary(
          s,
          d,
          _makeChunkFrame(flags: chunkFlagFinal, msgId: 1, totalLen: 10, body: [1, 2, 3, 4]),
        );
      });
    });

    test('nested opFrameChunk inside binary payload', () async {
      final inner = _makeChunkFrame(
        flags: chunkFlagFinal,
        msgId: 99,
        totalLen: 2,
        body: [1, 2],
      );
      await expectImmediateDrop((s, d) {
        _sendDesktopBinary(
          s,
          d,
          _makeChunkFrame(
            flags: chunkFlagBinary | chunkFlagFinal,
            msgId: 1,
            totalLen: inner.length,
            body: inner,
          ),
        );
      });
    });
  });

  test('corrupt deflated opFrameChunk disconnects and sets inflateFailed=true', () async {
    final desk = _makeDesktopSession();
    final socket = _PipeSocket();
    final rpc = PhoneRpc(
      socket: socket,
      session: desk.asPhone(),
      deviceToken: 'tok',
      reader: SocketReader(socket.events),
    );
    final lost = Completer<void>();
    rpc.watchClose(() {
      if (!lost.isCompleted) lost.complete();
    });
    rpc.start();

    _sendDesktopBinary(
      socket,
      desk,
      _makeChunkFrame(
        flags: chunkFlagDeflate | chunkFlagFinal,
        msgId: 1,
        totalLen: 4,
        body: const [0xff, 0xff, 0xff, 0xff],
      ),
    );
    await lost.future.timeout(const Duration(seconds: 2));
    expect(rpc.inflateFailed, isTrue);
  });

  test('LatencyMeter grants progress grace for tick and probe, then drops after 30s without ping', () {
    fakeAsync((async) {
      var clock = DateTime(2026, 12, 31, 12, 0, 0);
      final rpc = _FakePingRpc((r, method, _) async {
        // 持续收到下行分片但 ping 一直超时（模拟极端单向推送/半开连接）
        r.dataProgress++;
        throw TimeoutException(method);
      });
      final meter = LatencyMeter(
        rpc,
        onChange: () {},
        now: () => clock,
        maxProgressGrace: const Duration(seconds: 30),
      );

      // 宽限期内：tick 不闪红 unresponsive，不 drop，probe 返回 true
      unawaited(meter.tick());
      async.flushMicrotasks();
      expect(meter.unresponsive, isFalse);
      expect(rpc.dropped, isFalse);

      var probeAlive = false;
      unawaited(meter.probe(const Duration(seconds: 2)).then((v) => probeAlive = v));
      async.flushMicrotasks();
      expect(probeAlive, isTrue);

      // 20 秒内依旧处于宽限期
      clock = clock.add(const Duration(seconds: 20));
      unawaited(meter.tick());
      async.flushMicrotasks();
      expect(meter.unresponsive, isFalse);
      expect(rpc.dropped, isFalse);

      // 满 30 秒后停止豁免，连续 3 次超时触发 drop
      clock = clock.add(const Duration(seconds: 11));
      unawaited(meter.tick());
      async.flushMicrotasks();
      expect(rpc.dropped, isTrue);
    });
  });

  test('LatencyMeter resets stale progress grace after background sleep gap', () {
    fakeAsync((async) {
      var clock = DateTime(2026, 12, 31, 12, 0, 0);
      final rpc = _FakePingRpc((r, method, _) async {
        r.dataProgress++;
        throw TimeoutException(method);
      });
      final meter = LatencyMeter(
        rpc,
        onChange: () {},
        now: () => clock,
        backgroundInterval: const Duration(seconds: 30),
        maxProgressGrace: const Duration(seconds: 30),
      );

      // 首次分片超时记录 _progressGraceSince
      unawaited(meter.tick());
      async.flushMicrotasks();
      expect(rpc.dropped, isFalse);

      // 模拟后台休眠 5 分钟（超过 2 * backgroundInterval）后唤醒探活
      clock = clock.add(const Duration(minutes: 5));
      var probeAlive = false;
      unawaited(
        meter.probe(const Duration(seconds: 2)).then((v) => probeAlive = v),
      );
      async.flushMicrotasks();
      expect(probeAlive, isTrue);
    });
  });

  test('PhoneRpc lagTimer suppresses onCallLag while chunks arrive', () {
    fakeAsync((async) {
      final desk = _makeDesktopSession();
      final socket = _PipeSocket();
      final rpc = PhoneRpc(
        socket: socket,
        session: desk.asPhone(),
        deviceToken: 'tok',
        reader: SocketReader(socket.events),
      )..start();
      var lags = 0;
      rpc.onCallLag = () => lags++;

      final pending = rpc.call('history.list', const {}, timeout: const Duration(seconds: 10));
      pending.ignore();
      async.elapse(const Duration(seconds: 1));
      // 1 秒时到达首片分片，推进 dataProgress
      _sendDesktopBinary(
        socket,
        desk,
        _makeChunkFrame(flags: 0, msgId: 1, totalLen: 100, body: List.filled(20, 65)),
      );
      async.elapse(const Duration(seconds: 2));
      expect(lags, 0);
      unawaited(rpc.close());
    });
  });
}
