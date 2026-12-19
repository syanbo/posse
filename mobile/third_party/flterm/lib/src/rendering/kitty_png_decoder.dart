import 'dart:typed_data';

import 'package:image/image.dart' as img;
import 'package:libghostty/libghostty.dart';

var _installed = false;

/// Installs flterm's default PNG decoder for Kitty graphics on first
/// call. Idempotent so every [TerminalController] can call it on
/// construction regardless of how many others already exist.
void installDefaultKittyPngDecoder() {
  if (_installed) return;
  _installed = true;
  LibGhostty.setPngDecoder(_decodePng);
}

// Posse: 移动端解码前按 PNG IHDR 预检宽高与 RGBA 字节上限，防止高压缩比超大 PNG 阻塞 UI 线程或触发 OOM。
const _maxPngSide = 10000;
const _maxPngRgbaBytes = 64 * 1024 * 1024;

bool _pngHeaderFits(Uint8List bytes) {
  if (bytes.length < 24) return false;
  if (bytes[0] != 0x89 ||
      bytes[1] != 0x50 ||
      bytes[2] != 0x4E ||
      bytes[3] != 0x47 ||
      bytes[4] != 0x0D ||
      bytes[5] != 0x0A ||
      bytes[6] != 0x1A ||
      bytes[7] != 0x0A) {
    return false;
  }
  if (bytes[12] != 0x49 ||
      bytes[13] != 0x48 ||
      bytes[14] != 0x44 ||
      bytes[15] != 0x52) {
    return false;
  }
  final width =
      (bytes[16] << 24) | (bytes[17] << 16) | (bytes[18] << 8) | bytes[19];
  final height =
      (bytes[20] << 24) | (bytes[21] << 16) | (bytes[22] << 8) | bytes[23];
  return width > 0 &&
      height > 0 &&
      width <= _maxPngSide &&
      height <= _maxPngSide &&
      4 * width * height <= _maxPngRgbaBytes;
}

DecodedImage? _decodePng(Uint8List bytes) {
  if (!_pngHeaderFits(bytes)) return null;
  final decoded = img.decodePng(bytes);
  if (decoded == null) return null;
  final rgba = decoded.convert(format: img.Format.uint8, numChannels: 4);
  return (
    width: rgba.width,
    height: rgba.height,
    rgba: Uint8List.fromList(rgba.toUint8List()),
  );
}
