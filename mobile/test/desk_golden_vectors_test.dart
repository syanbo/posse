import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/desk/keys.dart';
import 'package:posse_mobile/desk/wire.dart';

Uint8List _hex(String text) {
  if (text.isEmpty) return Uint8List(0);
  final out = Uint8List(text.length ~/ 2);
  for (var i = 0; i < out.length; i++) {
    out[i] = int.parse(text.substring(i * 2, i * 2 + 2), radix: 16);
  }
  return out;
}

String _toHex(Uint8List bytes) {
  final sb = StringBuffer();
  for (final b in bytes) {
    sb.write(b.toRadixString(16).padLeft(2, '0'));
  }
  return sb.toString();
}

void main() {
  final file = File('../testdata/desk/golden_vectors.json');
  late Map<String, dynamic> vectors;

  setUpAll(() {
    expect(file.existsSync(), isTrue, reason: '缺少共享黄金样本 ${file.path}');
    vectors = jsonDecode(file.readAsStringSync()) as Map<String, dynamic>;
  });

  test('hkdf_keys 与 Go 64B IKM 派生方向逐字节一致', () {
    final hkdf = vectors['hkdf_keys'] as Map<String, dynamic>;
    final macSendKey = _hex(hkdf['mac_send_key'] as String);
    final macRecvKey = _hex(hkdf['mac_recv_key'] as String);
    final nonce = _hex(hkdf['nonce'] as String);
    // Mac 侧 sendKey||recvKey == 手机侧 recvKey||sendKey
    final derived = deriveDeskKeys(
      recvKey: macSendKey,
      sendKey: macRecvKey,
      nonce: nonce,
    );
    expect(_toHex(derived.toPhone), hkdf['to_mobile']);
    expect(_toHex(derived.toMac), hkdf['to_mac']);
  });

  test('input_wire 8 类事件编码/解码与 Go 逐字节一致', () {
    final inputWire = vectors['input_wire'] as Map<String, dynamic>;
    final validCases = inputWire['valid'] as List<dynamic>;
    expect(validCases, isNotEmpty);
    for (final raw in validCases) {
      final tc = raw as Map<String, dynamic>;
      final name = tc['name'] as String;
      final wantHex = tc['wire'] as String;
      final events = <DeskWireEvent>[];
      for (final rawEv in tc['events'] as List<dynamic>) {
        final ev = rawEv as Map<String, dynamic>;
        final kind = ev['kind'] as int;
        final seq = (ev['seq'] as int?) ?? 0;
        final item = switch (kind) {
          deskEventMove => DeskWireEvent.move(
            (ev['x'] as int?) ?? 0,
            (ev['y'] as int?) ?? 0,
          ),
          deskEventDown => DeskWireEvent.down(
            button: (ev['button'] as int?) ?? 0,
            clicks: (ev['clicks'] as int?) ?? 0,
            x: (ev['x'] as int?) ?? 0,
            y: (ev['y'] as int?) ?? 0,
          )..seq = seq,
          deskEventUp => DeskWireEvent.up(
            button: (ev['button'] as int?) ?? 0,
            clicks: (ev['clicks'] as int?) ?? 0,
            x: (ev['x'] as int?) ?? 0,
            y: (ev['y'] as int?) ?? 0,
          )..seq = seq,
          deskEventScroll => DeskWireEvent.scroll(
            dx: (ev['dx'] as int?) ?? 0,
            dy: (ev['dy'] as int?) ?? 0,
          )..seq = seq,
          deskEventKeyDown => DeskWireEvent.keyDown(
            hid: (ev['hid'] as int?) ?? 0,
            mods: (ev['mods'] as int?) ?? 0,
          )..seq = seq,
          deskEventKeyUp => DeskWireEvent.keyUp(
            hid: (ev['hid'] as int?) ?? 0,
            mods: (ev['mods'] as int?) ?? 0,
          )..seq = seq,
          deskEventText => DeskWireEvent.text(
            (ev['text'] as String?) ?? '',
            (ev['mods'] as int?) ?? 0,
          )..seq = seq,
          deskEventPassword => DeskWireEvent.password(
            (ev['text'] as String?) ?? '',
          )..seq = seq,
          _ => throw StateError('unsupported input kind $kind'),
        };
        events.add(item);
      }

      final encoded = encodeDeskInput(events);
      expect(_toHex(encoded), wantHex, reason: 'encode mismatch for $name');

      final decoded = decodeDeskInput(_hex(wantHex));
      expect(decoded, isNotNull, reason: 'decode failed for $name');
      expect(
        _toHex(encodeDeskInput(decoded!)),
        wantHex,
        reason: 'roundtrip mismatch for $name',
      );
    }

    final invalidCases = inputWire['invalid'] as List<dynamic>;
    expect(invalidCases, isNotEmpty);
    for (final raw in invalidCases) {
      final tc = raw as Map<String, dynamic>;
      final name = tc['name'] as String;
      final wire = _hex(tc['wire'] as String);
      expect(
        decodeDeskInput(wire),
        isNull,
        reason: 'invalid input $name should be rejected',
      );
    }
  });
}
