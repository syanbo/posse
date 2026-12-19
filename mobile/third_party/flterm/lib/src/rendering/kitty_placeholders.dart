import 'dart:math' as math;
import 'dart:ui';

import 'package:libghostty/libghostty.dart';
export 'package:libghostty/libghostty.dart'
    show CellColor, DefaultColor, PaletteColor, RgbColor, Style;

/// Posse: Kitty Graphics Unicode Placeholder 字符（U+10EEEE）。
/// Claude Code / Antigravity CLI / Codex 等通过虚拟放置（U=1）配合该占位格排布内联图片：
/// 前景色存 image_id 低 24 位，下划线色（SGR 58）存 placement_id，后续组合变音符存行、列和 image_id 高 8 位。
const int kittyPlaceholderCodepoint = 0x10EEEE;

/// 单个占位格解析后的原始字段；未提供时 row / col / high 为 -1。
final class KittyPlaceholderCell {
  final int imageLow24;
  final int placementId;
  final int row;
  final int col;
  final int high;

  const KittyPlaceholderCell({
    required this.imageLow24,
    required this.placementId,
    required this.row,
    required this.col,
    required this.high,
  });
}

/// 同一行内连续合并的一段占位格：从列 [x] 起宽 [w] 格，对应虚拟放置第 [row] 行、从第 [col] 列起的切片。
final class KittyPlaceholderRun {
  final int x;
  int w;
  final int imageId;
  final int placementId;
  final int row;
  final int col;
  final int high;

  KittyPlaceholderRun({
    required this.x,
    required this.w,
    required this.imageId,
    required this.placementId,
    required this.row,
    required this.col,
    required this.high,
  });

  @override
  bool operator ==(Object other) {
    return other is KittyPlaceholderRun &&
        other.x == x &&
        other.w == w &&
        other.imageId == imageId &&
        other.placementId == placementId &&
        other.row == row &&
        other.col == col &&
        other.high == high;
  }

  @override
  int get hashCode => Object.hash(x, w, imageId, placementId, row, col, high);
}

/// 虚拟放置（placement.isVirtual == true）的渲染元数据。
final class KittyVirtualPlacement {
  final int imageId;
  final int placementId;
  final int imgWidth;
  final int imgHeight;
  final int cols;
  final int rows;
  final int z;
  final int srcX;
  final int srcY;
  final int srcW;
  final int srcH;

  const KittyVirtualPlacement({
    required this.imageId,
    required this.placementId,
    required this.imgWidth,
    required this.imgHeight,
    required this.cols,
    required this.rows,
    required this.z,
    this.srcX = 0,
    this.srcY = 0,
    this.srcW = 0,
    this.srcH = 0,
  });
}

/// 可见区域每一行的占位格合批结果，与 [RowEdgeColors] 一样在帧构建阶段按行更新。
final class RowKittyPlaceholders {
  var _rows = <List<KittyPlaceholderRun>>[];
  var _nonEmptyRows = 0;
  var _version = 0;

  int get rows => _rows.length;
  int get version => _version;
  bool get hasAny => _nonEmptyRows > 0;

  List<KittyPlaceholderRun> rowRuns(int row) =>
      row >= 0 && row < _rows.length ? _rows[row] : const [];

  void resize(int rows) {
    if (rows == _rows.length) return;
    _rows = List<List<KittyPlaceholderRun>>.generate(
      rows,
      (_) => const [],
      growable: false,
    );
    if (_nonEmptyRows > 0) {
      _nonEmptyRows = 0;
      _version++;
    }
  }

  void setRow(int row, List<KittyPlaceholderRun> runs) {
    if (row < 0 || row >= _rows.length) return;
    final prev = _rows[row];
    if (prev.isEmpty && runs.isEmpty) return;
    if (_sameRuns(prev, runs)) return;
    if (prev.isEmpty && runs.isNotEmpty) {
      _nonEmptyRows++;
    } else if (prev.isNotEmpty && runs.isEmpty) {
      _nonEmptyRows--;
    }
    _rows[row] = runs.isEmpty ? const [] : List<KittyPlaceholderRun>.of(runs);
    _version++;
  }

  static bool _sameRuns(
    List<KittyPlaceholderRun> a,
    List<KittyPlaceholderRun> b,
  ) {
    if (a.length != b.length) return false;
    for (var i = 0; i < a.length; i++) {
      if (a[i] != b[i]) return false;
    }
    return true;
  }
}

/// 从单元格样式与字素内容解析一个 U+10EEEE 占位格。
KittyPlaceholderCell readKittyPlaceholder(Style style, String content) {
  final imageLow24 = kittyColorId(style.foreground);
  final placementId = style.underlineColor == null
      ? 0
      : kittyColorId(style.underlineColor!);

  var row = -1;
  var col = -1;
  var high = -1;
  var markIndex = 0;
  var skippedBase = false;
  for (final cp in content.runes) {
    if (!skippedBase) {
      skippedBase = true;
      continue;
    }
    if (markIndex == 0) {
      row = kittyDiacriticIndex(cp);
    } else if (markIndex == 1) {
      col = kittyDiacriticIndex(cp);
    } else if (markIndex == 2) {
      final d = kittyDiacriticIndex(cp);
      if (d >= 0 && d < 256) high = d;
      break;
    }
    markIndex++;
  }
  return KittyPlaceholderCell(
    imageLow24: imageLow24,
    placementId: placementId,
    row: row,
    col: col,
    high: high,
  );
}

/// 按 Kitty 协议从前景色 / 下划线色解码整数 ID：调色板号或 24 位 RGB。
int kittyColorId(CellColor color) {
  return switch (color) {
    DefaultColor() => 0,
    PaletteColor(:final index) => index,
    RgbColor(:final r, :final g, :final b) => (r << 16) | (g << 8) | b,
  };
}

/// 将列 [x] 处的占位格并入同行运行段（参考 Ghostty / MyGo placeholders.go）。
void addKittyPlaceholderRun(
  List<KittyPlaceholderRun> runs,
  int x,
  KittyPlaceholderCell h,
) {
  if (runs.isNotEmpty) {
    final last = runs.last;
    if (last.x + last.w == x &&
        (last.imageId & 0xFFFFFF) == h.imageLow24 &&
        last.placementId == h.placementId &&
        (h.row < 0 || h.row == last.row) &&
        (h.col < 0 || h.col == last.col + last.w) &&
        (h.high < 0 || h.high == last.high)) {
      last.w++;
      return;
    }
  }
  var imageId = h.imageLow24;
  if (h.high >= 0) {
    imageId |= h.high << 24;
  }
  runs.add(
    KittyPlaceholderRun(
      x: x,
      w: 1,
      imageId: imageId,
      placementId: h.placementId,
      row: h.row < 0 ? 0 : h.row,
      col: h.col < 0 ? 0 : h.col,
      high: h.high,
    ),
  );
}

/// 查找占位格对应的虚拟放置：placementId 非 0 时精确匹配，为 0 时取该图片 ID 最小的虚拟放置。
KittyVirtualPlacement? lookupVirtualPlacement(
  Map<int, List<KittyVirtualPlacement>> virtuals,
  int imageId,
  int placementId,
) {
  final list = virtuals[imageId];
  if (list == null || list.isEmpty) return null;
  if (placementId != 0) {
    for (final vp in list) {
      if (vp.placementId == placementId) return vp;
    }
    return null;
  }
  var best = list.first;
  for (var i = 1; i < list.length; i++) {
    if (list[i].placementId < best.placementId) {
      best = list[i];
    }
  }
  return best;
}

/// 计算一段占位格在图片源像素空间与视口逻辑像素空间中的绘制矩形；不相交时返回 null。
({Rect src, Rect dst})? resolveKittyPlaceholderRegion(
  KittyPlaceholderRun run,
  KittyVirtualPlacement vp, {
  required double cellWidth,
  required double cellHeight,
  required double devicePixelRatio,
  required int viewportRow,
}) {
  if (vp.imgWidth <= 0 ||
      vp.imgHeight <= 0 ||
      cellWidth <= 0 ||
      cellHeight <= 0 ||
      devicePixelRatio <= 0) {
    return null;
  }
  final srcX = vp.srcX.clamp(0, vp.imgWidth);
  final srcY = vp.srcY.clamp(0, vp.imgHeight);
  final maxW = vp.imgWidth - srcX;
  final maxH = vp.imgHeight - srcY;
  final srcW = vp.srcW > 0 ? math.min(vp.srcW, maxW) : maxW;
  final srcH = vp.srcH > 0 ? math.min(vp.srcH, maxH) : maxH;
  if (srcW <= 0 || srcH <= 0) return null;

  final cw = cellWidth * devicePixelRatio;
  final ch = cellHeight * devicePixelRatio;
  final cols = vp.cols > 0 ? vp.cols : (srcW / cw).ceil();
  final rows = vp.rows > 0 ? vp.rows : (srcH / ch).ceil();
  if (cols <= 0 || rows <= 0) return null;

  final iw = srcW.toDouble();
  final ih = srcH.toDouble();
  final pw = cols * cw;
  final ph = rows * ch;
  final scale = math.min(pw / iw, ph / ih);
  if (scale <= 0) return null;

  final imgLeft = (pw - iw * scale) / 2;
  final imgTop = (ph - ih * scale) / 2;
  final imgRight = imgLeft + iw * scale;
  final imgBottom = imgTop + ih * scale;

  final runLeft = run.col * cw;
  final runTop = run.row * ch;
  final runRight = runLeft + run.w * cw;
  final runBottom = runTop + ch;

  final x0 = math.max(imgLeft, runLeft);
  final y0 = math.max(imgTop, runTop);
  final x1 = math.min(imgRight, runRight);
  final y1 = math.min(imgBottom, runBottom);
  if (x1 <= x0 || y1 <= y0) return null;

  final src = Rect.fromLTWH(
    srcX + (x0 - imgLeft) / scale,
    srcY + (y0 - imgTop) / scale,
    (x1 - x0) / scale,
    (y1 - y0) / scale,
  );
  final dst = Rect.fromLTWH(
    run.x * cellWidth + (x0 - runLeft) / devicePixelRatio,
    viewportRow * cellHeight + (y0 - runTop) / devicePixelRatio,
    (x1 - x0) / devicePixelRatio,
    (y1 - y0) / devicePixelRatio,
  );
  return (src: src, dst: dst);
}

/// 二分查找 Kitty rowcolumn-diacritics.txt 组合变音符对应的数字，未命中返回 -1。
int kittyDiacriticIndex(int codepoint) {
  var lo = 0;
  var hi = _kittyDiacritics.length - 1;
  while (lo <= hi) {
    final mid = (lo + hi) >>> 1;
    final v = _kittyDiacritics[mid];
    if (v == codepoint) return mid;
    if (v < codepoint) {
      lo = mid + 1;
    } else {
      hi = mid - 1;
    }
  }
  return -1;
}

/// Kitty rowcolumn-diacritics.txt（升序，供二分查找）。
const List<int> _kittyDiacritics = [
  0x0305, 0x030d, 0x030e, 0x0310, 0x0312, 0x033d, 0x033e, 0x033f, 0x0346, 0x034a,
  0x034b, 0x034c, 0x0350, 0x0351, 0x0352, 0x0357, 0x035b, 0x0363, 0x0364, 0x0365,
  0x0366, 0x0367, 0x0368, 0x0369, 0x036a, 0x036b, 0x036c, 0x036d, 0x036e, 0x036f,
  0x0483, 0x0484, 0x0485, 0x0486, 0x0487, 0x0592, 0x0593, 0x0594, 0x0595, 0x0597,
  0x0598, 0x0599, 0x059c, 0x059d, 0x059e, 0x059f, 0x05a0, 0x05a1, 0x05a8, 0x05a9,
  0x05ab, 0x05ac, 0x05af, 0x05c4, 0x0610, 0x0611, 0x0612, 0x0613, 0x0614, 0x0615,
  0x0616, 0x0617, 0x0657, 0x0658, 0x0659, 0x065a, 0x065b, 0x065d, 0x065e, 0x06d6,
  0x06d7, 0x06d8, 0x06d9, 0x06da, 0x06db, 0x06dc, 0x06df, 0x06e0, 0x06e1, 0x06e2,
  0x06e4, 0x06e7, 0x06e8, 0x06eb, 0x06ec, 0x0730, 0x0732, 0x0733, 0x0735, 0x0736,
  0x073a, 0x073d, 0x073f, 0x0740, 0x0741, 0x0743, 0x0745, 0x0747, 0x0749, 0x074a,
  0x07eb, 0x07ec, 0x07ed, 0x07ee, 0x07ef, 0x07f0, 0x07f1, 0x07f3, 0x0816, 0x0817,
  0x0818, 0x0819, 0x081b, 0x081c, 0x081d, 0x081e, 0x081f, 0x0820, 0x0821, 0x0822,
  0x0823, 0x0825, 0x0826, 0x0827, 0x0829, 0x082a, 0x082b, 0x082c, 0x082d, 0x0951,
  0x0953, 0x0954, 0x0f82, 0x0f83, 0x0f86, 0x0f87, 0x135d, 0x135e, 0x135f, 0x17dd,
  0x193a, 0x1a17, 0x1a75, 0x1a76, 0x1a77, 0x1a78, 0x1a79, 0x1a7a, 0x1a7b, 0x1a7c,
  0x1b6b, 0x1b6d, 0x1b6e, 0x1b6f, 0x1b70, 0x1b71, 0x1b72, 0x1b73, 0x1cd0, 0x1cd1,
  0x1cd2, 0x1cda, 0x1cdb, 0x1ce0, 0x1dc0, 0x1dc1, 0x1dc3, 0x1dc4, 0x1dc5, 0x1dc6,
  0x1dc7, 0x1dc8, 0x1dc9, 0x1dcb, 0x1dcc, 0x1dd1, 0x1dd2, 0x1dd3, 0x1dd4, 0x1dd5,
  0x1dd6, 0x1dd7, 0x1dd8, 0x1dd9, 0x1dda, 0x1ddb, 0x1ddc, 0x1ddd, 0x1dde, 0x1ddf,
  0x1de0, 0x1de1, 0x1de2, 0x1de3, 0x1de4, 0x1de5, 0x1de6, 0x1dfe, 0x20d0, 0x20d1,
  0x20d4, 0x20d5, 0x20d6, 0x20d7, 0x20db, 0x20dc, 0x20e1, 0x20e7, 0x20e9, 0x20f0,
  0x2cef, 0x2cf0, 0x2cf1, 0x2de0, 0x2de1, 0x2de2, 0x2de3, 0x2de4, 0x2de5, 0x2de6,
  0x2de7, 0x2de8, 0x2de9, 0x2dea, 0x2deb, 0x2dec, 0x2ded, 0x2dee, 0x2def, 0x2df0,
  0x2df1, 0x2df2, 0x2df3, 0x2df4, 0x2df5, 0x2df6, 0x2df7, 0x2df8, 0x2df9, 0x2dfa,
  0x2dfb, 0x2dfc, 0x2dfd, 0x2dfe, 0x2dff, 0xa66f, 0xa67c, 0xa67d, 0xa6f0, 0xa6f1,
  0xa8e0, 0xa8e1, 0xa8e2, 0xa8e3, 0xa8e4, 0xa8e5, 0xa8e6, 0xa8e7, 0xa8e8, 0xa8e9,
  0xa8ea, 0xa8eb, 0xa8ec, 0xa8ed, 0xa8ee, 0xa8ef, 0xa8f0, 0xa8f1, 0xaab0, 0xaab2,
  0xaab3, 0xaab7, 0xaab8, 0xaabe, 0xaabf, 0xaac1, 0xfe20, 0xfe21, 0xfe22, 0xfe23,
  0xfe24, 0xfe25, 0xfe26, 0x10a0f, 0x10a38, 0x1d185, 0x1d186, 0x1d187, 0x1d188, 0x1d189,
  0x1d1aa, 0x1d1ab, 0x1d1ac, 0x1d1ad, 0x1d242, 0x1d243, 0x1d244,
];
