import 'dart:math' as math;

import 'package:libghostty/libghostty.dart';

// Posse: 终端选区公共左侧缩进剥离、行尾空白清理与视觉高亮边界收紧，与桌面端保持同一套语义。

/// 当前选区在整屏坐标系下规范化后的几何信息。
final class PosseSelectionBounds {
  final bool rectangle;
  final int startRow;
  final int startCol;
  final int endRow;
  final int endCol;
  final bool marginEligible;

  const PosseSelectionBounds({
    required this.rectangle,
    required this.startRow,
    required this.startCol,
    required this.endRow,
    required this.endCol,
    required this.marginEligible,
  });

  bool get multiLine => startRow < endRow;
}

/// 绘制帧里缓存的选区视觉收紧参数；值变化时触发整屏行缓存重算。
final class PosseSelectionVisual {
  final bool rectangle;
  final bool multiLine;
  final int margin;
  final int startRow;
  final int endRow;
  final int topRow;

  const PosseSelectionVisual({
    required this.rectangle,
    required this.multiLine,
    required this.margin,
    required this.startRow,
    required this.endRow,
    required this.topRow,
  });

  @override
  bool operator ==(Object other) =>
      other is PosseSelectionVisual &&
      other.rectangle == rectangle &&
      other.multiLine == multiLine &&
      other.margin == margin &&
      other.startRow == startRow &&
      other.endRow == endRow &&
      other.topRow == topRow;

  @override
  int get hashCode =>
      Object.hash(rectangle, multiLine, margin, startRow, endRow, topRow);
}

GridRef? _screenRef(Terminal terminal, int row, int col) {
  if (row < 0 || col < 0) return null;
  try {
    return GridRef.at(
      terminal,
      Position(row: row, col: col),
      pointTag: .screen,
    );
  } on InvalidValueException {
    return null;
  }
}

bool _screenRowWrapped(Terminal terminal, int row) {
  if (row < 0) return false;
  return _screenRef(terminal, row, 0)?.rowWrap ?? false;
}

/// 报告整屏第 [row] 行 `[0, endCol)` 列是否全为空白（空单元格、空格或制表符）。
bool screenPrefixBlank(Terminal terminal, int row, int endCol) {
  if (row < 0 || endCol <= 0) return true;
  for (var col = 0; col < endCol; col++) {
    final ref = _screenRef(terminal, row, col);
    if (ref == null) return false;
    final wide = ref.wide;
    if (wide == CellWidth.spacerTail || wide == CellWidth.spacerHead) continue;
    final content = ref.content;
    for (var i = 0; i < content.length; i++) {
      final u = content.codeUnitAt(i);
      if (u != 0x20 && u != 0x09) return false;
    }
  }
  return true;
}

/// 解析当前选区的规范化整屏坐标及是否满足计算公共左边距的前置几何条件。
PosseSelectionBounds? resolveSelectionBounds(Terminal terminal) {
  final selection = terminal.selection;
  if (selection == null) return null;
  final a = selection.start.positionIn(.screen);
  final b = selection.end.positionIn(.screen);
  if (a == null || b == null) return null;
  final aFirst = a.row < b.row || (a.row == b.row && a.col <= b.col);
  final start = aFirst ? a : b;
  final end = aFirst ? b : a;
  final rectangle = selection.rectangle;
  final eligible =
      !rectangle &&
      start.row < end.row &&
      !_screenRowWrapped(terminal, start.row - 1) &&
      screenPrefixBlank(terminal, start.row, start.col);
  return PosseSelectionBounds(
    rectangle: rectangle,
    startRow: start.row,
    startCol: start.col,
    endRow: end.row,
    endCol: end.col,
    marginEligible: eligible,
  );
}

int _leadingSpaces(String s, [int start = 0, int? end]) {
  final limit = end ?? s.length;
  var n = 0;
  while (start + n < limit && s.codeUnitAt(start + n) == 0x20) {
    n++;
  }
  return n;
}

bool _isSliceBlank(String s, int start, int end) {
  for (var i = start; i < end; i++) {
    final u = s.codeUnitAt(i);
    if (u != 0x20 && u != 0x09 && u != 0x0D && u != 0x0A) return false;
  }
  return true;
}

String _trimRightSpaces(String line) {
  var end = line.length;
  while (end > 0 && line.codeUnitAt(end - 1) == 0x20) {
    end--;
  }
  return end == line.length ? line : line.substring(0, end);
}

/// 结合首行在终端网格中的起始列，零分配逐行计算多行选区共有的左侧排版空格数；
/// 公共边距降为 0 时立即早退。
int computeSelectionMargin(String raw, int startCol) {
  final firstNL = raw.indexOf('\n');
  if (firstNL < 0) return 0;

  var margin = -1;
  if (!_isSliceBlank(raw, 0, firstNL)) {
    margin = startCol + _leadingSpaces(raw, 0, firstNL);
    if (margin == 0) return 0;
  }

  var pos = firstNL + 1;
  while (pos <= raw.length) {
    final nextNL = raw.indexOf('\n', pos);
    final lineEnd = nextNL < 0 ? raw.length : nextNL;
    if (!_isSliceBlank(raw, pos, lineEnd)) {
      final ind = _leadingSpaces(raw, pos, lineEnd);
      if (margin < 0 || ind < margin) {
        margin = ind;
        if (margin == 0) return 0;
      }
    }
    if (nextNL < 0) break;
    pos = nextNL + 1;
  }
  return margin < 0 ? 0 : margin;
}

/// 按公共左边距剥离多行选区的排版缩进，并清理每行尾部空格，保留代码块内部相对缩进。
String trimSelectionText(String raw, int startCol, int margin) {
  if (!raw.contains('\n')) return raw;
  final lines = raw.split('\n');
  for (var i = 0; i < lines.length; i++) {
    var line = _trimRightSpaces(lines[i]);
    if (line.isEmpty) {
      lines[i] = '';
      continue;
    }
    if (margin > 0) {
      if (i == 0) {
        final diff = margin - startCol;
        if (diff > 0) {
          final drop = math.min(diff, _leadingSpaces(line));
          line = line.substring(drop);
        } else if (diff < 0) {
          line = '${' ' * (-diff)}$line';
        }
      } else {
        final drop = math.min(margin, _leadingSpaces(line));
        line = line.substring(drop);
      }
    }
    lines[i] = line;
  }
  return lines.join('\n');
}

/// 格式化当前终端选区：纯文本模式开启行尾空白裁剪，并在普通多行选区中剥离公共 TUI 左边距。
String formatTrimmedSelection(
  Terminal terminal, {
  FormatterFormat format = .plain,
}) {
  final selection = terminal.selection;
  if (selection == null) return '';
  final formatted =
      terminal.formatSelection(
        format: format,
        unwrap: !selection.rectangle,
        trim: format == .plain,
        selection: selection,
      ) ??
      '';
  if (format != .plain ||
      selection.rectangle ||
      formatted.isEmpty ||
      !formatted.contains('\n')) {
    return formatted;
  }
  final bounds = resolveSelectionBounds(terminal);
  if (bounds == null || bounds.rectangle) return formatted;
  final margin = bounds.marginEligible
      ? computeSelectionMargin(formatted, bounds.startCol)
      : 0;
  return trimSelectionText(formatted, bounds.startCol, margin);
}

/// 采集当前帧视觉选区收紧参数；单行、矩形及首格非空的第 0 列选区均跳过 `formatSelection`。
PosseSelectionVisual? resolveSelectionVisual(Terminal terminal, {int? topRow}) {
  final bounds = resolveSelectionBounds(terminal);
  if (bounds == null) return null;
  if (bounds.rectangle) {
    return PosseSelectionVisual(
      rectangle: true,
      multiLine: bounds.multiLine,
      margin: 0,
      startRow: bounds.startRow,
      endRow: bounds.endRow,
      topRow: 0,
    );
  }
  final resolvedTop = topRow ?? terminal.scrollbar.offset;
  var margin = 0;
  if (bounds.marginEligible &&
      !(bounds.startCol == 0 &&
          !screenPrefixBlank(terminal, bounds.startRow, 1))) {
    final raw = terminal.formatSelection(
      format: .plain,
      unwrap: true,
      trim: true,
    );
    if (raw != null && raw.contains('\n')) {
      margin = computeSelectionMargin(raw, bounds.startCol);
    }
  }
  return PosseSelectionVisual(
    rectangle: false,
    multiLine: bounds.multiLine,
    margin: margin,
    startRow: bounds.startRow,
    endRow: bounds.endRow,
    topRow: resolvedTop,
  );
}

/// 将单行选区高亮范围收紧到有效文字边界；返回 null 表示该行暂不高亮。
RowSelectionRange? trimVisualRowSelection({
  required int startCol,
  required int endCol,
  required int cols,
  required int viewportRow,
  required bool rowWrapped,
  required bool prevWrapped,
  required int lastNonBlankCol,
  required bool prefixBlankBeforeMargin,
  required PosseSelectionVisual visual,
}) {
  if (cols <= 0) return null;
  var a = math.max(0, startCol);
  var b = math.min(endCol, cols - 1);
  if (a > b) return null;

  if (!visual.multiLine) {
    if (!rowWrapped && b == cols - 1 && lastNonBlankCol >= a) {
      b = lastNonBlankCol;
    }
    return (startCol: a, endCol: b);
  }

  final screenRow = visual.topRow + viewportRow;
  if (visual.margin > 0 &&
      !prevWrapped &&
      a < visual.margin &&
      prefixBlankBeforeMargin) {
    if (lastNonBlankCol >= visual.margin) {
      a = visual.margin;
    } else if (lastNonBlankCol < 0 &&
        screenRow == visual.endRow &&
        b < visual.margin) {
      return null;
    }
  }

  if (rowWrapped) {
    return (startCol: a, endCol: b);
  }
  if (lastNonBlankCol >= a) {
    return (startCol: a, endCol: lastNonBlankCol);
  }

  var pos = a;
  if (visual.margin > 0 && !prevWrapped) {
    pos = math.max(a, visual.margin);
  }
  pos = math.min(pos, cols - 1);
  return (startCol: pos, endCol: pos);
}
