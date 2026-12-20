import 'dart:math' as math;
import 'dart:typed_data';
import 'dart:ui';

import 'package:libghostty/libghostty.dart';

import '../foundation/dynamic_color.dart';
import '../foundation/posse_selection.dart'; // Posse
import '../foundation/terminal_theme.dart';
import '../links/link_snapshot.dart';
import 'atlas/atlas.dart';
import 'atlas/sprite_buffer.dart';
import 'cell_content_resolver.dart';
import 'kitty_placeholders.dart'; // Posse
import 'paint_state.dart';

int _resolveColorArgb(
  TerminalPaintState state,
  CellColor color, {
  required bool isForeground,
  int? defaultForeground,
  int? defaultBackground,
}) {
  return switch (color) {
    DefaultColor() =>
      isForeground
          ? defaultForeground ?? state.terminalForegroundArgb
          : defaultBackground ?? state.terminalBackgroundArgb,
    RgbColor() => color.toArgb32,
    PaletteColor(:final index) => state.terminalPaletteArgb[index],
  };
}

(int foreground, int background) _resolveStyleColors(
  TerminalPaintState state,
  Style style, {
  int? defaultForeground,
  int? defaultBackground,
}) {
  var foreground = _resolveColorArgb(
    state,
    style.foreground,
    isForeground: true,
    defaultForeground: defaultForeground,
    defaultBackground: defaultBackground,
  );
  var background = _resolveColorArgb(
    state,
    style.background,
    isForeground: false,
    defaultForeground: defaultForeground,
    defaultBackground: defaultBackground,
  );

  if (style.bold) {
    final boldColor = state.theme.boldColor;
    if (boldColor != null) {
      foreground = boldColor.toARGB32();
    } else if (state.theme.boldIsBright) {
      final raw = style.foreground;
      if (raw is PaletteColor && raw.index < 8) {
        foreground = state.terminalPaletteArgb[raw.index + 8];
      }
    }
  }

  if (style.inverse) (foreground, background) = (background, foreground);
  if (style.faint) {
    foreground = (state.faintAlpha << 24) | (foreground & 0x00FFFFFF);
  }
  // Posse: 实现 minimumContrast（照 Ghostty 的 minimum-contrast）。程序按电脑的深浅色配的字色
  // （深色主题的暗灰、黄色）画在手机另一种底色上看不清，压到最低对比度。
  // 淡色字按叠到底色上的实际颜色算，不够时换成不透明的颜色。
  final minimum = state.theme.minimumContrast;
  if (minimum > 1) {
    foreground = _ensureContrast(foreground, background, minimum);
  }

  return (foreground, background);
}

final _contrastCache = <int, int>{};
var _contrastCacheMinimum = 0.0;

int _ensureContrast(int foreground, int background, double minimum) {
  // 字色和底色相同是程序有意藏字（占位、进度条的空格），不调
  if ((foreground ^ background) & 0x00FFFFFF == 0) return foreground;
  if (minimum != _contrastCacheMinimum) {
    _contrastCache.clear();
    _contrastCacheMinimum = minimum;
  }
  final key = (foreground << 32) ^ (background & 0xFFFFFFFF);
  final cached = _contrastCache[key];
  if (cached != null) return cached;
  if (_contrastCache.length > 4096) _contrastCache.clear();
  final bg = background | 0xFF000000;
  final fg = _blendOver(foreground, bg);
  final bgLum = _luminance(bg);
  var result = foreground;
  if (_contrast(_luminance(fg), bgLum) < minimum) {
    // 底色亮往黑里调，底色暗往白里调，保留色相；二分找刚够的那一点
    final target = bgLum > 0.18 ? 0xFF000000 : 0xFFFFFFFF;
    if (_contrast(_luminance(target), bgLum) <= minimum) {
      result = target;
    } else {
      var lo = 0.0, hi = 1.0;
      for (var i = 0; i < 10; i++) {
        final mid = (lo + hi) / 2;
        if (_contrast(_luminance(_mix(fg, target, mid)), bgLum) < minimum) {
          lo = mid;
        } else {
          hi = mid;
        }
      }
      result = _mix(fg, target, hi);
    }
  }
  _contrastCache[key] = result;
  return result;
}

int _blendOver(int argb, int opaque) {
  final a = (argb >>> 24) / 255;
  if (a >= 1) return argb;
  int ch(int shift) =>
      (((argb >> shift) & 0xFF) * a + ((opaque >> shift) & 0xFF) * (1 - a))
          .round();
  return 0xFF000000 | (ch(16) << 16) | (ch(8) << 8) | ch(0);
}

int _mix(int a, int b, double t) {
  int ch(int shift) =>
      (((a >> shift) & 0xFF) * (1 - t) + ((b >> shift) & 0xFF) * t).round();
  return 0xFF000000 | (ch(16) << 16) | (ch(8) << 8) | ch(0);
}

double _luminance(int argb) {
  double ch(int shift) {
    final v = ((argb >> shift) & 0xFF) / 255;
    return v <= 0.04045
        ? v / 12.92
        : math.pow((v + 0.055) / 1.055, 2.4).toDouble();
  }

  return 0.2126 * ch(16) + 0.7152 * ch(8) + 0.0722 * ch(0);
}

double _contrast(double a, double b) =>
    (math.max(a, b) + 0.05) / (math.min(a, b) + 0.05);

/// Tracks per-row dirtiness from sources outside libghostty's own row-dirty
/// flag, such as selection, blink, layout, or atlas changes.
///
/// [TerminalFrameBuilder] combines this with [RowIterator.dirty] when deciding
/// whether to re-emit each row, and clears it at the end of every build.
class RowDirtyTracker {
  var _rows = Uint8List(0);
  var _anyDirty = false;

  bool get anyDirty => _anyDirty;

  /// Whether [row] is marked dirty. Out-of-range rows read as clean.
  bool isDirty(int row) => row >= 0 && row < _rows.length && _rows[row] != 0;

  void markAll() {
    if (_rows.isEmpty) return;
    _rows.fillRange(0, _rows.length, 1);
    _anyDirty = true;
  }

  /// Marks rows `[from, toExclusive)` dirty, clamped to the current row count.
  void markRange(int from, int toExclusive) {
    final start = from < 0 ? 0 : from;
    final end = toExclusive > _rows.length ? _rows.length : toExclusive;
    if (start >= end) return;
    _rows.fillRange(start, end, 1);
    _anyDirty = true;
  }

  /// Marks a single [row] dirty. Out-of-range rows are ignored.
  void markRow(int row) {
    if (row < 0 || row >= _rows.length) return;
    _rows[row] = 1;
    _anyDirty = true;
  }

  /// Resizes to track [rowCount] rows and clears all flags.
  void resize(int rowCount) {
    if (_rows.length != rowCount) {
      _rows = Uint8List(rowCount);
    } else {
      _rows.fillRange(0, rowCount, 0);
    }
    _anyDirty = false;
  }

  void _clear() {
    if (!_anyDirty) return;
    _rows.fillRange(0, _rows.length, 0);
    _anyDirty = false;
  }
}

/// Builds terminal visual layers for the current frame.
///
/// Reads terminal cells and writes [SpriteBuffer] channels for text, emoji,
/// built-in sprites, backgrounds, and decorations. The render object owns
/// lifecycle/layout/paint ordering; this class owns frame state sync, dirty-row
/// buffer generation, cursor visual resolution, and cell-content routing.
class TerminalFrameBuilder {
  final Atlas _atlas;
  final RowIterator _rows;
  final CellIterator _cells;
  final SpriteBuffer _sprites;
  final RenderState _renderState;
  final TerminalPaintState _state;
  final RowDirtyTracker _dirtyRows;
  final CellContentResolver _content;

  late final _TerminalRowBuilder _rowBuilder;
  late final _CursorFrameBuilder _cursorBuilder;
  PosseSelectionVisual? _selectionVisual; // Posse: 视觉选区收紧缓存
  int? _extraScreenRow; // Posse: 主屏亚行平移时补画的底部绝对行号
  var _extraScrollbackRows = -1;
  var _extraRowPopulated = false;

  TerminalFrameBuilder(this._atlas, this._sprites, this._state)
    : _content = CellContentResolver(_atlas),
      _renderState = RenderState(),
      _rows = RowIterator(),
      _cells = CellIterator(),
      _dirtyRows = RowDirtyTracker() {
    _rowBuilder = _TerminalRowBuilder(
      atlas: _atlas,
      sprites: _sprites,
      state: _state,
      content: _content,
    );
    _cursorBuilder = _CursorFrameBuilder(_state, _content);
  }

  /// Reconfigures sprite storage for the current grid size.
  /// Posse: 额外预留第 [rows] 槽给主屏亚行平滑滚动时的底部缓冲行，避免独立 drawCall。
  void configure(int rows, int cols) {
    _sprites.configure(rows + 1, cols);
    _dirtyRows.resize(rows);
    _rowBuilder.edges.resize(rows, extraRow: true);
    _rowBuilder.placeholders.resize(rows); // Posse
    _extraScreenRow = null;
    _extraScrollbackRows = -1;
    _extraRowPopulated = false;
  }

  /// Posse: 每行最左、最右一格的底色，给格子外面的内边距接着画。
  RowEdgeColors get edges => _rowBuilder.edges;

  /// Posse: 可见区域每一行的 Kitty Unicode Placeholder 占位格运行段。
  RowKittyPlaceholders get placeholders => _rowBuilder.placeholders;

  /// Posse: 当前是否已填充第 [rows] 槽（主屏亚行平移底部缓冲行）。
  bool get hasExtraRow => _extraRowPopulated;

  /// Releases the owned libghostty iterators.
  void dispose() {
    _cells.dispose();
    _rows.dispose();
    _renderState.dispose();
  }

  /// Rebuilds every visible row on the next sync.
  void markAllRowsDirty() => _dirtyRows.markAll();

  /// Rebuilds rows `[from, toExclusive)` on the next sync.
  void markRowsDirty(int from, int toExclusive) {
    _dirtyRows.markRange(from, toExclusive);
  }

  /// Re-resolves the cursor glyph from the last cursor cell snapshot.
  ///
  /// Used when flterm-side state changes, such as focus or blink visibility,
  /// without a new terminal render state.
  void refreshCursorGlyph() => _cursorBuilder.refreshGlyph();

  /// Syncs terminal state into paint-ready buffers.
  void sync(
    Terminal terminal, {
    required bool terminalDirty,
    String preeditText = '',
    LinkSnapshot linkSnapshot = .empty,
    int? extraScreenRow,
  }) {
    var dirty = DirtyState.clean;

    _rowBuilder.linkSnapshot = linkSnapshot;

    if (terminalDirty) {
      dirty = _renderState.update(terminal);
      final scrollbar = terminal.scrollbar;
      final terminalColorsChanged = _state.updateTerminalColors(
        _renderState.colors,
      );

      _state.viewportOffset = scrollbar.offset;
      // Posse: 与 RenderState 同帧采集视觉选区收紧参数；边距或起止行变动时触发重算选中行。
      final nextSelectionVisual = resolveSelectionVisual(
        terminal,
        topRow: scrollbar.offset,
      );
      if (nextSelectionVisual != _selectionVisual) {
        _selectionVisual = nextSelectionVisual;
        _rowBuilder.selectionVisual = nextSelectionVisual;
        dirty = .full;
      }
      // RenderState updates colors even when its dirty result is clean.
      // Since sprite buffers cache resolved ARGB values, color changes need
      // the same full rebuild as other global terminal-state changes.
      if (terminalColorsChanged) dirty = .full;

      _cursorBuilder.sync(
        terminal: terminal,
        renderState: _renderState,
        scrollbar: scrollbar,
      );
    }

    // Preedit text is render-only state. It can dirty rows even when the
    // terminal render state is unchanged, such as a composing update over a
    // stable prompt.
    final preeditRows = _rowBuilder.updatePreedit(
      preeditText,
      cursor: _state.cursor,
    );
    if (preeditRows.previous case final row?) _dirtyRows.markRow(row);
    if (preeditRows.current case final row?) _dirtyRows.markRow(row);
    _state.preeditActive = _rowBuilder.hasPreedit;

    final hasDirtyRows = _dirtyRows.anyDirty;
    final rebuildMain =
        (terminalDirty && (dirty != .clean || hasDirtyRows)) ||
        (!terminalDirty && hasDirtyRows);
    final scrollbackRows = extraScreenRow != null ? terminal.scrollbackRows : -1;
    // Posse: 仅当补画行号变化、全屏重建、回滚行数变化，或补画行位于活跃区（可能被新输出改写）时
    // 才重建底部缓冲行；停在历史半行且后台流式输出时不重复遍历历史页。
    final extraChanged =
        extraScreenRow != _extraScreenRow ||
        (extraScreenRow != null &&
            (dirty == .full ||
                hasDirtyRows ||
                scrollbackRows != _extraScrollbackRows ||
                (terminalDirty && extraScreenRow >= scrollbackRows)));

    if (rebuildMain) {
      _build(
        terminal,
        terminalDirty && dirty != .clean ? dirty : .partial,
        extraScreenRow: extraScreenRow,
        scrollbackRows: scrollbackRows,
        updateExtra: extraChanged,
      );
      if (terminalDirty) _renderState.dirty = .clean;
    } else if (extraChanged) {
      _syncExtraRowOnly(
        terminal,
        extraScreenRow,
        scrollbackRows: scrollbackRows,
      );
    }
  }

  void _build(
    Terminal terminal,
    DirtyState dirty, {
    required int? extraScreenRow,
    required int scrollbackRows,
    required bool updateExtra,
  }) {
    _rowBuilder.beginFrame();

    final rebuildAll = dirty != DirtyState.partial;
    _rows.reset(_renderState);

    var row = 0;
    while (_rows.next()) {
      if (row >= _state.rows) break;
      if (rebuildAll || _rows.dirty || _dirtyRows.isDirty(row)) {
        _rowBuilder.rebuildRow(row, _rows, _cells);
        _rows.dirty = false;
      }
      row++;
    }

    if (updateExtra) {
      _applyExtraRow(terminal, extraScreenRow, scrollbackRows: scrollbackRows);
    }

    _dirtyRows._clear();
    _atlas.ensureImage();
    _sprites.seal();
  }

  void _syncExtraRowOnly(
    Terminal terminal,
    int? extraScreenRow, {
    required int scrollbackRows,
  }) {
    if (_state.rows <= 0 || _state.cols <= 0) return;
    _rowBuilder.beginFrame();
    _applyExtraRow(terminal, extraScreenRow, scrollbackRows: scrollbackRows);
    _atlas.ensureImage();
    _sprites.seal();
  }

  void _applyExtraRow(
    Terminal terminal,
    int? extraScreenRow, {
    required int scrollbackRows,
  }) {
    final slot = _state.rows;
    _extraScreenRow = extraScreenRow;
    _extraScrollbackRows = scrollbackRows;
    if (extraScreenRow == null) {
      if (_extraRowPopulated) {
        _rowBuilder.clearExtraRow(slot);
        _extraRowPopulated = false;
      }
      return;
    }
    _rowBuilder.rebuildExtraScreenRow(
      terminal,
      slot,
      extraScreenRow,
      scrollbackRows: scrollbackRows,
    );
    _extraRowPopulated = true;
  }
}

/// Snapshot of the cell under the cursor.
///
/// Captured during state sync so cursor painting can render the character
/// under a block cursor without touching terminal state during paint.
final class _CursorCellSnapshot {
  final String content;
  final Style style;
  final bool wide;

  const _CursorCellSnapshot(this.content, this.style, {required this.wide});
}

/// Resolves cursor geometry, colors, and block-cursor glyph state.
final class _CursorFrameBuilder {
  final TerminalPaintState _state;
  final CellContentResolver _content;
  var _cursor = const Cursor();
  _CursorCellSnapshot? _lastCell;

  _CursorFrameBuilder(this._state, this._content);

  void refreshGlyph() {
    final cell = _lastCell;
    final entry = _resolveGlyph();
    _state.cursorAtlasEntry = entry;
    if (entry == null || cell == null) return;

    // The character under a block cursor paints in CursorTheme.text (or the
    // terminal background when unset) so it contrasts with the cursor fill.
    final (cellFg, cellBg) = _resolveCellColors(cell);
    final glyphColor =
        _state.theme.cursor.text?.resolve(
          cellForeground: cellFg,
          cellBackground: cellBg,
        ) ??
        Color(_state.terminalBackgroundArgb);
    _state.cursorGlyphPaint.colorFilter = ColorFilter.mode(
      glyphColor,
      BlendMode.modulate,
    );
  }

  void sync({
    required Terminal terminal,
    required RenderState renderState,
    required Scrollbar scrollbar,
  }) {
    final cursor = renderState.cursor;
    final scrollbackLen = scrollbar.total - scrollbar.visible;
    final inViewport =
        cursor.visible &&
        (scrollbackLen <= 0 || scrollbar.offset >= scrollbackLen) &&
        cursor.position.row >= 0 &&
        cursor.position.row < _state.rows &&
        cursor.position.col >= 0 &&
        cursor.position.col < _state.cols;

    if (!inViewport) {
      _hide(cursor);
      return;
    }

    final adjustedCursor = cursor.wideTail && cursor.position.col > 0
        ? cursor.copyWith(
            position: cursor.position.copyWith(col: cursor.position.col - 1),
          )
        : cursor;
    final effectiveCursor = adjustedCursor.shape == CursorShape.block
        ? adjustedCursor.copyWith(shape: _state.theme.cursor.shape)
        : adjustedCursor;
    final ref = GridRef.at(terminal, effectiveCursor.position);
    final cell = _CursorCellSnapshot(ref.content, ref.style, wide: ref.isWide);

    _cursor = effectiveCursor;
    _lastCell = cell;
    _state.cursor = effectiveCursor;
    _state.cursorWide = cell.wide;
    _resolveFillColor(terminal, cell);
    refreshGlyph();
  }

  void _hide(Cursor cursor) {
    _cursor = cursor;
    _lastCell = null;
    _state.cursor = cursor.copyWith(visible: false);
    _state.cursorWide = false;
    _state.cursorAtlasEntry = null;
  }

  (Color, Color) _resolveCellColors(_CursorCellSnapshot cell) {
    final (fg, bg) = _resolveStyleColors(_state, cell.style);
    return (Color(fg), Color(bg));
  }

  // An OSC 12 color reported by libghostty overrides the theme cursor color.
  void _resolveFillColor(Terminal terminal, _CursorCellSnapshot cell) {
    final osc = terminal.cursorColor;
    if (osc != null) {
      _state.cursorColorArgb = osc.toArgb32;
      return;
    }
    final themeCursor = _state.theme.cursor.color;
    if (themeCursor == null) {
      _state.cursorColorArgb = _state.terminalForegroundArgb;
      return;
    }
    final (cellFg, cellBg) = _resolveCellColors(cell);
    _state.cursorColorArgb = themeCursor
        .resolve(cellForeground: cellFg, cellBackground: cellBg)
        .toARGB32();
  }

  AtlasEntry? _resolveGlyph() {
    final cell = _lastCell;
    if (cell == null ||
        !_state.cursorFocused ||
        _cursor.shape != CursorShape.block) {
      return null;
    }
    final style = cell.style;
    if (cell.content.isEmpty ||
        style.invisible ||
        (style.blink && !_state.blinkVisible)) {
      return null;
    }

    final runes = cell.content.runes;
    return _content.resolve(
      content: cell.content,
      codepoint: runes.first,
      graphemeLength: runes.length,
      style: style,
      span: cell.wide ? 2 : 1,
    );
  }
}

/// Emits text, emoji, and built-in sprite foreground channels.
final class _ForegroundEmitter {
  final SpriteBuffer _sprites;
  final _FrameSnapshot _frame;
  final TerminalPaintState _state;
  final CellContentResolver _content;

  _ForegroundEmitter(this._sprites, this._content, this._frame, this._state);

  void emit(CellIterator cell, _RowBuildState row, {required int span}) {
    if (!cell.hasText) return;

    final codepoint = cell.codepoint;
    final style = row.style;

    // Posse: 内置 GeistMono 无 liga/calt 连字，所有可打印 ASCII 运算符直接走 Atlas 逐格绘制，
    // 省去每帧大量 ShapedRun Paragraph 重建与 clip/drawParagraph 开销。
    if (span == 1 && codepoint > 0x20 && codepoint < 0x7F) {
      _emitCodepoint(codepoint, row, style: style, x: row.spriteX);
      return;
    }

    final entry = _content.resolveCell(cell, style: style, span: span);
    if (entry == null) return;
    _emitEntry(entry, row, x: row.spriteX, wideText: span == 2);
  }

  /// Posse: 供主屏亚行平滑滚动的底部缓冲行复用同一套 Atlas 发射管线。
  void emitText(
    String content,
    int firstCodepoint,
    int graphemeLength,
    _RowBuildState row, {
    required int span,
  }) {
    if (content.isEmpty) return;
    final style = row.style;
    if (span == 1 &&
        graphemeLength == 1 &&
        firstCodepoint > 0x20 &&
        firstCodepoint < 0x7F) {
      _emitCodepoint(firstCodepoint, row, style: style, x: row.spriteX);
      return;
    }
    final entry = _content.resolve(
      content: content,
      codepoint: firstCodepoint,
      graphemeLength: graphemeLength,
      style: style,
      span: span,
    );
    if (entry == null) return;
    _emitEntry(entry, row, x: row.spriteX, wideText: span == 2);
  }

  void emitPreedit(
    _PreeditCluster cluster,
    _RowBuildState row, {
    required double x,
  }) {
    final entry = _content.resolve(
      content: cluster.text,
      codepoint: cluster.firstCodepoint,
      graphemeLength: cluster.graphemeLength,
      style: const Style(),
      span: cluster.span,
    );
    if (entry == null) return;
    _emitEntry(
      entry,
      row,
      x: x,
      wideText: cluster.span == 2,
      foreground: _state.terminalForegroundArgb,
    );
  }

  // Posse: 保留空 flush 以便与外部补丁调用保持兼容。
  void flush(_RowBuildState row) {}

  void _emitCodepoint(
    int codepoint,
    _RowBuildState row, {
    required Style style,
    required double x,
  }) {
    final entry = _content.resolveCodepoint(codepoint, style: style);
    _emitEntry(entry, row, x: x, wideText: false);
  }

  void _emitEntry(
    AtlasEntry entry,
    _RowBuildState row, {
    required double x,
    required bool wideText,
    int? foreground,
  }) {
    final color = foreground ?? row.foreground;
    switch (entry.lane) {
      case .emoji:
        _sprites.emoji.add(x, row.rowY, entry, _frame.inverseDpr);
      case .sprite:
        _sprites.sprite.add(
          x + entry.bearingX * _frame.inverseDpr,
          row.rowY + entry.bearingY * _frame.inverseDpr,
          entry,
          _frame.inverseDpr,
          color,
        );
      case .text:
        final sprites = wideText ? _sprites.wide : _sprites.regular;
        sprites.add(
          x + entry.bearingX * _frame.inverseDpr,
          row.rowY + entry.bearingY * _frame.inverseDpr,
          entry,
          _frame.inverseDpr,
          color,
        );
      case .decoration:
        throw StateError('Decoration atlas entries cannot paint cell content.');
    }
  }
}

/// Frame-scoped metrics and theme values read by row emitters.
final class _FrameSnapshot {
  var cellWidth = 0.0;
  var cellHeight = 0.0;
  var underlinePosition = 0.0;
  var underlineThickness = 0.0;
  var strikethroughPosition = 0.0;
  var strikethroughThickness = 0.0;
  var overlinePosition = 0.0;
  var inverseDpr = 1.0;
  var defaultBackgroundArgb = 0;
  var cols = 0;
  var applyCellOpacity = false;
  var cellOpacityAlpha = 255;
  int resolveBgArgb(int argb, {required bool inverse}) {
    if (!applyCellOpacity || inverse) return argb;
    final currentAlpha = (argb >>> 24) & 0xFF;
    final newAlpha = (currentAlpha * cellOpacityAlpha + 127) ~/ 255;
    return (newAlpha << 24) | (argb & 0x00FFFFFF);
  }

  void update(TerminalPaintState state, {required Atlas atlas}) {
    final metrics = state.metrics;
    cellWidth = metrics.cellWidth;
    cellHeight = metrics.cellHeight;
    underlinePosition = metrics.underlinePosition;
    underlineThickness = metrics.underlineThickness;
    strikethroughPosition = metrics.strikethroughPosition;
    strikethroughThickness = metrics.strikethroughThickness;
    overlinePosition = metrics.overlinePosition;
    inverseDpr = 1.0 / atlas.devicePixelRatio;
    defaultBackgroundArgb = state.terminalBackgroundArgb;
    cols = state.cols;

    final theme = state.theme;
    applyCellOpacity =
        theme.backgroundOpacityCells && theme.backgroundOpacity < 1.0;
    cellOpacityAlpha = theme.backgroundOpacityAlpha;
  }
}

final class _PreeditCluster {
  final String text;
  final int firstCodepoint;
  final int graphemeLength;
  final int span;

  const _PreeditCluster({
    required this.text,
    required this.firstCodepoint,
    required this.graphemeLength,
    required this.span,
  });
}

/// Cell-based terminal range temporarily replaced by visible preedit text.
///
/// [startCol] and [endCol] are terminal columns. [clusterOffset] points at
/// the first visible grapheme cluster when overflow clips the preedit from
/// the left.
final class _PreeditRange {
  final int row;
  final int startCol;
  final int endCol;
  final int clusterOffset;
  final List<_PreeditCluster> clusters;

  const _PreeditRange({
    required this.row,
    required this.startCol,
    required this.endCol,
    required this.clusterOffset,
    required this.clusters,
  });

  bool overlaps(int row, int col, int span) {
    final cellEndCol = col + span;
    return row == this.row && col < endCol && cellEndCol > startCol;
  }

  bool sameGeometry(_PreeditRange? other) {
    return other != null &&
        row == other.row &&
        startCol == other.startCol &&
        endCol == other.endCol &&
        clusterOffset == other.clusterOffset;
  }

  static _PreeditRange? resolve({
    required String text,
    required Cursor cursor,
    required int rows,
    required int cols,
  }) {
    if (!cursor.visible ||
        cursor.position.row < 0 ||
        cursor.position.row >= rows ||
        cursor.position.col < 0 ||
        cursor.position.col >= cols ||
        rows <= 0 ||
        cols <= 0) {
      return null;
    }

    final preedit = _PreeditText.parse(text);
    if (preedit.isEmpty) return null;

    final startCol = preedit.startCol(cursor.position.col, cols);
    final visible = preedit.visibleSuffix(cols - startCol);
    final visibleWidth = visible.width;
    final endCol = startCol + visibleWidth;
    if (startCol >= endCol) return null;

    return _PreeditRange(
      row: cursor.position.row,
      startCol: startCol,
      endCol: endCol,
      clusterOffset: visible.clusterOffset,
      clusters: preedit.clusters,
    );
  }
}

/// Preedit text split into terminal-cell spans.
///
/// Rendering uses libghostty's grapheme-cluster spans instead of paragraph
/// widths so preedit text replaces exactly the terminal cells it occupies.
final class _PreeditText {
  final List<_PreeditCluster> clusters;
  final int cellWidth;

  const _PreeditText(this.clusters, this.cellWidth);

  factory _PreeditText.parse(String text) {
    if (text.isEmpty) return const _PreeditText([], 0);

    final codepoints = text.runes.toList(growable: false);
    final clusters = <_PreeditCluster>[];
    var cellWidth = 0;
    var index = 0;
    while (index < codepoints.length) {
      final result = unicodeGraphemeWidth(codepoints.sublist(index));
      final end = math.min(index + result.consumed, codepoints.length);
      if (end <= index) break;

      final span = result.width;
      if (span > 0) {
        cellWidth += span;
        clusters.add(
          _PreeditCluster(
            text: String.fromCharCodes(codepoints, index, end),
            firstCodepoint: codepoints[index],
            graphemeLength: end - index,
            span: span,
          ),
        );
      }
      index = end;
    }

    return _PreeditText(clusters, cellWidth);
  }

  bool get isEmpty => clusters.isEmpty;

  int startCol(int cursorCol, int cols) {
    final rightWidth = cols - cursorCol;
    return cellWidth <= rightWidth
        ? cursorCol
        : math.max(0, cursorCol - (cellWidth - rightWidth));
  }

  ({int clusterOffset, int width}) visibleSuffix(int maxWidth) {
    var clusterOffset = clusters.length;
    var width = 0;
    for (var i = clusters.length - 1; i >= 0; i--) {
      final nextWidth = width + clusters[i].span;
      if (nextWidth > maxWidth) break;
      width = nextWidth;
      clusterOffset = i;
    }
    return (clusterOffset: clusterOffset, width: width);
  }
}

/// Mutable visual state for the row currently being rebuilt.
final class _RowBuildState {
  var row = 0;
  var col = 0;
  var spriteX = 0.0;
  var rowY = 0.0;
  var rowBottom = 0.0;

  var prevStyleId = -1;
  int? prevBackgroundArgb;
  var prevSelected = false;
  HyperlinkStyle? prevLinkStyle;

  var baseForeground = 0xFFFFFFFF;
  var baseBackground = 0;
  var baseBackgroundExplicit = false;
  var foreground = 0xFFFFFFFF;
  var background = 0;
  var backgroundInverse = false;
  var backgroundExplicit = false;
  var hidden = false;
  var hasDecoration = false;
  var baseStyle = const Style(); // Posse: 保留链接高亮覆写前的原始样式，供 U+10EEEE 读取 SGR 58 placementId
  var style = const Style();

  var bgRunStart = 0;
  var bgRunArgb = 0;
  var bgRunInverse = false;
  var bgRunExplicit = false;
  var preeditEmitted = false;

  void advance(int span, double cellWidth) {
    col += span;
    spriteX += cellWidth * span;
  }

  void reset(int row, _FrameSnapshot frame) {
    this.row = row;
    rowY = row * frame.cellHeight;
    rowBottom = rowY + frame.cellHeight;
    col = 0;
    spriteX = 0.0;
    prevStyleId = -1;
    prevBackgroundArgb = null;
    prevSelected = false;
    prevLinkStyle = null;
    baseForeground = 0xFFFFFFFF;
    baseBackground = frame.defaultBackgroundArgb;
    baseBackgroundExplicit = false;
    foreground = 0xFFFFFFFF;
    background = frame.defaultBackgroundArgb;
    backgroundInverse = false;
    backgroundExplicit = false;
    hidden = false;
    hasDecoration = false;
    baseStyle = const Style(); // Posse
    style = const Style();
    bgRunStart = 0;
    bgRunArgb = frame.defaultBackgroundArgb;
    bgRunInverse = false;
    bgRunExplicit = false;
    preeditEmitted = false;
  }
}

/// Resolves and caches style-derived colors for the current frame.
final class _StyleResolver {
  // Covers common 256-color fg/bg animation palettes within one frame.
  static const _maxEntries = 1024;

  final TerminalPaintState _state;
  final Int32List _gen;
  final Int32List _foreground;
  final Int32List _background;
  final Uint8List _explicitBg;
  final List<Style?> _styles;
  var _generation = 0;

  var _defaultFg = 0;
  var _defaultBg = 0;

  _StyleResolver(this._state)
    : _gen = Int32List(_maxEntries),
      _foreground = Int32List(_maxEntries),
      _background = Int32List(_maxEntries),
      _explicitBg = Uint8List(_maxEntries),
      _styles = List<Style?>.filled(_maxEntries, null);

  void beginFrame() {
    _generation++;
    _defaultFg = _state.terminalForegroundArgb;
    _defaultBg = _state.terminalBackgroundArgb;
  }

  void update(
    CellIterator cell, {
    required int? backgroundArgb,
    required bool selected,
    required HyperlinkStyle? linkStyle,
    required _RowBuildState row,
  }) {
    if (cell.styleId != row.prevStyleId ||
        backgroundArgb != row.prevBackgroundArgb ||
        linkStyle != row.prevLinkStyle) {
      final (fg, bg, style, explicitBg) = _resolveBase(
        cell,
        backgroundArgb: backgroundArgb,
      );
      row.prevStyleId = cell.styleId;
      row.prevBackgroundArgb = backgroundArgb;
      row.baseForeground = fg;
      row.baseBackground = bg;
      row.baseBackgroundExplicit = explicitBg;
      row.backgroundInverse = style.inverse;
      row.baseStyle = style; // Posse
      row.style = style;
      row.hidden = style.invisible || (!_state.blinkVisible && style.blink);
      row.hasDecoration =
          style.underline != .none || style.strikethrough || style.overline;
    }

    if (selected) {
      final selection = _state.theme.selection;
      row.foreground = _resolveSelectionColor(
        row,
        selection.foreground,
        _state.terminalBackgroundArgb,
      );
      row.background = _resolveSelectionColor(
        row,
        selection.background,
        _state.terminalForegroundArgb,
      );
      row.backgroundExplicit = true;
    } else {
      row.foreground = row.baseForeground;
      row.background = row.baseBackground;
      row.backgroundExplicit = row.baseBackgroundExplicit;
    }

    if (linkStyle != null) {
      final textColor = linkStyle.textColor;
      if (textColor != null) row.foreground = textColor.toARGB32();
      if (linkStyle.underline != .none) {
        final style = row.style;
        row.style = Style(
          bold: style.bold,
          italic: style.italic,
          faint: style.faint,
          blink: style.blink,
          inverse: style.inverse,
          invisible: style.invisible,
          overline: style.overline,
          strikethrough: style.strikethrough,
          foreground: style.foreground,
          background: style.background,
          underline: style.underline == .none ? linkStyle.underline : .double,
          underlineColor: _rgbColor(linkStyle.underlineColor),
        );
        row.hasDecoration = true;
      }
    }

    row.prevSelected = selected;
    row.prevLinkStyle = linkStyle;
  }

  (int foreground, int background, Style style, bool explicitBg) _resolveBase(
    CellIterator cell, {
    required int? backgroundArgb,
  }) {
    final id = cell.styleId;
    if (!cell.hasStyling && backgroundArgb == null) {
      return (_defaultFg, _defaultBg, const Style(), false);
    }

    final style = cell.style;
    final contentBackground = style.background is DefaultColor
        ? backgroundArgb
        : null;
    if (contentBackground != null) {
      final (foreground, background) = _resolveStyleColors(
        _state,
        style,
        defaultForeground: _defaultFg,
        defaultBackground: _defaultBg,
      );
      return (
        foreground,
        style.inverse ? background : contentBackground,
        style,
        true,
      );
    }

    if (id < _maxEntries && _gen[id] == _generation) {
      return (
        _foreground[id],
        _background[id],
        _styles[id]!,
        _explicitBg[id] != 0,
      );
    }

    final (foreground, background) = _resolveStyleColors(
      _state,
      style,
      defaultForeground: _defaultFg,
      defaultBackground: _defaultBg,
    );
    var explicitBg = style.background is! DefaultColor;

    if (style.inverse) explicitBg = true;

    if (id < _maxEntries) {
      _gen[id] = _generation;
      _foreground[id] = foreground;
      _background[id] = background;
      _explicitBg[id] = explicitBg ? 1 : 0;
      _styles[id] = style;
    }

    return (foreground, background, style, explicitBg);
  }

  int _resolveSelectionColor(
    _RowBuildState row,
    DynamicColor? override,
    int fallbackArgb,
  ) {
    if (override == null) return fallbackArgb;
    return override
        .resolve(
          cellForeground: Color(row.baseForeground),
          cellBackground: Color(row.baseBackground),
        )
        .toARGB32();
  }
}

RgbColor? _rgbColor(Color? color) {
  if (color == null) return null;
  return RgbColor(
    (color.r * 255.0).round().clamp(0, 255),
    (color.g * 255.0).round().clamp(0, 255),
    (color.b * 255.0).round().clamp(0, 255),
  );
}

/// Rebuilds dirty rows into background, foreground, and decoration channels.
final class _TerminalRowBuilder {
  final Atlas _atlas;
  final SpriteBuffer _sprites;
  final TerminalPaintState _state;
  final _FrameSnapshot _frame;
  final _RowBuildState _row;
  final _StyleResolver _styles;
  late final _ForegroundEmitter _foreground;
  var _preeditText = '';
  _PreeditRange? _preeditRange;
  LinkSnapshot linkSnapshot = .empty;
  var _hasLinks = false;
  PosseSelectionVisual? selectionVisual; // Posse: 当前帧选区收紧参数
  RowSelectionRange? _rowSelection; // Posse: 当前重建行收紧后的选区范围
  var _useTrimmedSelection = false; // Posse
  final edges = RowEdgeColors();
  final placeholders = RowKittyPlaceholders(); // Posse: 按行缓存 U+10EEEE 占位运行段
  final _rowPlaceholders = <KittyPlaceholderRun>[]; // Posse

  _TerminalRowBuilder({
    required this._atlas,
    required this._sprites,
    required this._state,
    required CellContentResolver content,
  }) : _frame = _FrameSnapshot(),
       _row = _RowBuildState(),
       _styles = _StyleResolver(_state) {
    _foreground = _ForegroundEmitter(_sprites, content, _frame, _state);
  }

  bool get hasPreedit => _preeditRange != null;

  void beginFrame() {
    _frame.update(_state, atlas: _atlas);
    _styles.beginFrame();
    _hasLinks = !linkSnapshot.isEmpty;
  }

  void rebuildRow(int rowIndex, RowIterator rows, CellIterator cells) {
    _sprites.beginRow(rowIndex);
    _row.reset(rowIndex, _frame);
    edges.clearRow(rowIndex);
    _rowPlaceholders.clear(); // Posse
    // Posse: 非矩形选区所在行按有效文字边界收紧视觉高亮。
    final vis = selectionVisual;
    if (vis != null && !vis.rectangle) {
      _useTrimmedSelection = true;
      final rawSel = rows.selection;
      if (rawSel == null) {
        _rowSelection = null;
      } else {
        _rowSelection = _resolveTrimmedRowSelection(
          rowIndex,
          rows,
          cells,
          rawSel,
          vis,
        );
      }
    } else {
      _useTrimmedSelection = false;
      _rowSelection = null;
    }
    cells.reset(rows);

    while (cells.next() && _row.col < _frame.cols) {
      _writeCell(cells);
    }

    _foreground.flush(_row);
    _finishBackgroundRun(_row);
    placeholders.setRow(rowIndex, _rowPlaceholders); // Posse
    _sprites.endRow();
  }

  // Posse: 预扫描当前选中行，找出最后非空白列及前缀是否全空白以裁剪选区高亮。
  RowSelectionRange? _resolveTrimmedRowSelection(
    int rowIndex,
    RowIterator rows,
    CellIterator cells,
    RowSelectionRange rawSel,
    PosseSelectionVisual vis,
  ) {
    final cols = _frame.cols;
    var lastNonBlankCol = -1;
    var prefixBlankBeforeMargin = true;
    cells.reset(rows);
    while (cells.next()) {
      final col = cells.col;
      if (col >= cols || col > rawSel.endCol) break;
      if (col < rawSel.startCol) continue;
      final wide = cells.wide;
      if (wide == CellWidth.spacerTail || wide == CellWidth.spacerHead) {
        continue;
      }
      final nonBlank =
          cells.graphemeLength > 1 ||
          (cells.graphemeLength == 1 &&
              cells.codepoint != 0 &&
              cells.codepoint != 0x20 &&
              cells.codepoint != 0x09);
      if (nonBlank) {
        if (col < vis.margin) prefixBlankBeforeMargin = false;
        final end =
            wide == CellWidth.wide && col + 1 <= rawSel.endCol && col + 1 < cols
            ? col + 1
            : col;
        lastNonBlankCol = end;
      }
    }
    return trimVisualRowSelection(
      startCol: rawSel.startCol,
      endCol: rawSel.endCol,
      cols: cols,
      viewportRow: rowIndex,
      rowWrapped: rows.wrap,
      prevWrapped: rows.wrapContinuation,
      lastNonBlankCol: lastNonBlankCol,
      prefixBlankBeforeMargin: prefixBlankBeforeMargin,
      visual: vis,
    );
  }

  ({int? previous, int? current}) updatePreedit(
    String text, {
    required Cursor cursor,
  }) {
    final previous = _preeditRange;
    final previousText = _preeditText;
    final next = _PreeditRange.resolve(
      text: text,
      cursor: cursor,
      rows: _state.rows,
      cols: _state.cols,
    );

    _preeditText = text;
    _preeditRange = next;

    if (previousText == text &&
        (next?.sameGeometry(previous) ?? previous == null)) {
      return (previous: null, current: null);
    }

    return (previous: previous?.row, current: next?.row);
  }

  void _closeBackgroundSpan(_RowBuildState row, int span) {
    final endCol = row.col + span > _frame.cols ? _frame.cols : row.col + span;
    _flushBackgroundRun(row, endCol);
    row.bgRunStart = endCol;
    row.bgRunArgb = _frame.defaultBackgroundArgb;
    row.bgRunInverse = false;
    row.bgRunExplicit = false;
  }

  void _emitDecorations(
    _RowBuildState row, {
    required double x,
    required int span,
  }) {
    final style = row.style;
    final right = x + _frame.cellWidth * span;

    final underlineColor = style.underlineColor;
    final color = underlineColor != null
        ? _resolveColorArgb(_state, underlineColor, isForeground: true)
        : row.foreground;

    if (style.underline != UnderlineStyle.none) {
      final entry = _atlas.addDecoration(style.underline);
      for (var i = 0; i < span; i++) {
        _sprites.underline.add(
          x + _frame.cellWidth * i,
          row.rowY,
          entry,
          _frame.inverseDpr,
          color,
        );
      }
    }

    if (style.strikethrough) {
      final strikeY = row.rowY + _frame.strikethroughPosition;
      _sprites.decoration.add(
        x,
        strikeY,
        right,
        strikeY + _frame.strikethroughThickness,
        row.foreground,
      );
    }

    if (style.overline) {
      final overY = row.rowY + _frame.overlinePosition;
      _sprites.decoration.add(
        x,
        overY,
        right,
        overY + _frame.underlineThickness,
        row.foreground,
      );
    }
  }

  void _emitPreedit(_PreeditRange range) {
    final row = _row;
    final underlineY = row.rowY + _frame.underlinePosition;
    _sprites.decoration.add(
      range.startCol * _frame.cellWidth,
      underlineY,
      range.endCol * _frame.cellWidth,
      underlineY + _frame.underlineThickness,
      _state.terminalForegroundArgb,
    );

    var col = range.startCol;
    for (var i = range.clusterOffset; i < range.clusters.length; i++) {
      final cluster = range.clusters[i];
      final nextCol = col + cluster.span;
      if (nextCol > range.endCol) break;
      final x = col * _frame.cellWidth;
      _foreground.emitPreedit(cluster, row, x: x);
      col = nextCol;
    }
  }

  void _finishBackgroundRun(_RowBuildState row) {
    _flushBackgroundRun(row, _frame.cols);
  }

  void _flushBackgroundRun(_RowBuildState row, int endCol) {
    if (!row.bgRunExplicit || row.bgRunStart >= endCol) return;
    final argb = _frame.resolveBgArgb(row.bgRunArgb, inverse: row.bgRunInverse);
    _sprites.background.add(
      row.bgRunStart * _frame.cellWidth,
      row.rowY,
      endCol * _frame.cellWidth,
      row.rowBottom,
      argb,
    );
  }

  void _skipPreeditCell(CellIterator cell, _PreeditRange range, int span) {
    final row = _row;
    if (!row.preeditEmitted) {
      // Emit the overlay once at the first covered terminal cell, after
      // closing real background/text runs up to the overlay boundary.
      _foreground.flush(row);
      _flushBackgroundRun(row, range.startCol);
      row.bgRunStart = range.endCol;
      row.bgRunArgb = _frame.defaultBackgroundArgb;
      row.bgRunInverse = false;
      row.bgRunExplicit = false;
      _emitPreedit(range);
      row.preeditEmitted = true;
    }

    if (span == 2) cell.next();
    row.advance(span, _frame.cellWidth);
  }

  void _syncBackgroundRun(_RowBuildState row) {
    final sameRun =
        row.background == row.bgRunArgb &&
        row.backgroundExplicit == row.bgRunExplicit &&
        row.backgroundInverse == row.bgRunInverse;
    if (sameRun) return;

    _flushBackgroundRun(row, row.col);

    row.bgRunArgb = row.background;
    row.bgRunStart = row.col;
    row.bgRunInverse = row.backgroundInverse;
    row.bgRunExplicit = row.backgroundExplicit;
  }

  void _writeCell(CellIterator cell) {
    final row = _row;
    final span = cell.wide == .wide ? 2 : 1;
    final preedit = _preeditRange;
    if (preedit != null && preedit.overlaps(row.row, row.col, span)) {
      _skipPreeditCell(cell, preedit, span);
      return;
    }

    // Posse: 普通选区按收紧后的行范围决定单元格高亮，避免左右空白涂色。
    final selected = _useTrimmedSelection
        ? (_rowSelection != null &&
              row.col >= _rowSelection!.startCol &&
              row.col <= _rowSelection!.endCol)
        : cell.isSelected;
    final HyperlinkStyle? linkStyle;
    if (!_hasLinks) {
      linkStyle = null;
    } else {
      final position = Position(row: row.row, col: row.col);
      linkStyle = linkSnapshot.isHighlighted(position)
          ? _state.theme.hyperlink.highlighted
          : linkSnapshot.contains(position)
          ? _state.theme.hyperlink.idle
          : null;
    }
    final backgroundArgb = cell.hasText ? null : cell.backgroundArgb;
    if (cell.styleId != row.prevStyleId ||
        backgroundArgb != row.prevBackgroundArgb ||
        selected != row.prevSelected ||
        linkStyle != row.prevLinkStyle) {
      _foreground.flush(row);
      _styles.update(
        cell,
        backgroundArgb: backgroundArgb,
        selected: selected,
        linkStyle: linkStyle,
        row: row,
      );
    }
    _syncBackgroundRun(row);
    // Posse: 外边距与有内容行只看程序自身底色，不把选区高亮色延伸到边距 bleed。
    if (row.baseBackgroundExplicit) {
      final baseArgb = _frame.resolveBgArgb(
        row.baseBackground,
        inverse: row.backgroundInverse,
      );
      if (row.col == 0) edges.setLeft(row.row, baseArgb);
      if (row.col + span >= _frame.cols) edges.setRight(row.row, baseArgb);
      edges.setInk(row.row);
    } else if (cell.hasText) {
      edges.setInk(row.row);
    }

    // Posse: 拦截 Kitty Unicode Placeholder（U+10EEEE），按原始样式前景色/下划线色/变音符合批，跳过字形与装饰绘制。
    if (cell.hasText && cell.codepoint == kittyPlaceholderCodepoint) {
      _foreground.flush(row);
      addKittyPlaceholderRun(
        _rowPlaceholders,
        row.col,
        readKittyPlaceholder(row.baseStyle, cell.content),
      );
    } else if (!row.hidden) {
      final x = row.spriteX;
      _foreground.emit(cell, row, span: span);
      if (row.hasDecoration) {
        _emitDecorations(row, x: x, span: span);
      }
    } else {
      _foreground.flush(row);
    }

    if (span == 2) {
      _closeBackgroundSpan(row, span);
      cell.next();
    }
    row.advance(span, _frame.cellWidth);
  }

  /// Posse: 清空主屏亚行平滑滚出的底部缓冲行槽位。
  void clearExtraRow(int slotRow) {
    _sprites.beginRow(slotRow);
    edges.clearRow(slotRow);
    _sprites.endRow();
  }

  /// Posse: 主屏亚行平移时，用 [GridRef] 补画视口下方露出的一行（绝对行号 [screenRow]），
  /// 直接写入第 [slotRow] 槽与主画面合批提交。
  /// 位于活跃区时走 [PointTag.active] 快查避免遍历回滚页链；同步渲染选区高亮与空闲链接样式
  /// （注：libghostty 公开的 GridRef 暂不暴露纯底色内容标签，普通 style.background 与反显均正常还原）。
  void rebuildExtraScreenRow(
    Terminal terminal,
    int slotRow,
    int screenRow, {
    required int scrollbackRows,
  }) {
    _sprites.beginRow(slotRow);
    _row.reset(slotRow, _frame);
    edges.clearRow(slotRow);

    final cols = _frame.cols;
    final defaultFg = _state.terminalForegroundArgb;
    final defaultBg = _state.terminalBackgroundArgb;
    final inActive = scrollbackRows >= 0 && screenRow >= scrollbackRows;
    final lookupRow = inActive ? screenRow - scrollbackRows : screenRow;
    final lookupTag = inActive ? PointTag.active : PointTag.screen;
    final selRange = _extraRowSelectionRange(terminal, screenRow, cols);
    final idleLink = _state.theme.hyperlink.idle;
    final hasIdleLinkStyle =
        idleLink.underline != .none ||
        idleLink.underlineColor != null ||
        idleLink.textColor != null;

    var col = 0;
    while (col < cols) {
      GridRef ref;
      try {
        ref = GridRef.at(
          terminal,
          Position(row: lookupRow, col: col),
          pointTag: lookupTag,
        );
      } on InvalidValueException {
        break;
      }

      final wide = ref.wide;
      if (wide == CellWidth.spacerTail || wide == CellWidth.spacerHead) {
        _row.advance(1, _frame.cellWidth);
        col++;
        continue;
      }

      final span = wide == CellWidth.wide && col + 1 < cols ? 2 : 1;
      var style = ref.style;
      final (baseFg, baseBg) = _resolveStyleColors(
        _state,
        style,
        defaultForeground: defaultFg,
        defaultBackground: defaultBg,
      );
      final baseExplicitBg = style.background is! DefaultColor || style.inverse;
      final selected =
          selRange != null && col >= selRange.startCol && col <= selRange.endCol;

      var fg = baseFg;
      var bg = baseBg;
      var explicitBg = baseExplicitBg;
      _row
        ..baseForeground = baseFg
        ..baseBackground = baseBg
        ..baseBackgroundExplicit = baseExplicitBg;
      if (selected) {
        final selection = _state.theme.selection;
        fg = _styles._resolveSelectionColor(
          _row,
          selection.foreground,
          _state.terminalBackgroundArgb,
        );
        bg = _styles._resolveSelectionColor(
          _row,
          selection.background,
          _state.terminalForegroundArgb,
        );
        explicitBg = true;
      }

      var hasDecoration =
          style.underline != .none || style.strikethrough || style.overline;
      if (hasIdleLinkStyle && ref.hyperlinkUri != null) {
        final textColor = idleLink.textColor;
        if (textColor != null) fg = textColor.toARGB32();
        if (idleLink.underline != .none) {
          style = Style(
            bold: style.bold,
            italic: style.italic,
            faint: style.faint,
            blink: style.blink,
            inverse: style.inverse,
            invisible: style.invisible,
            overline: style.overline,
            strikethrough: style.strikethrough,
            foreground: style.foreground,
            background: style.background,
            underline: style.underline == .none ? idleLink.underline : .double,
            underlineColor: _rgbColor(idleLink.underlineColor),
          );
          hasDecoration = true;
        }
      }

      _row
        ..foreground = fg
        ..background = bg
        ..backgroundInverse = style.inverse
        ..backgroundExplicit = explicitBg
        ..style = style
        ..hidden = style.invisible || (!_state.blinkVisible && style.blink)
        ..hasDecoration = hasDecoration;

      _syncBackgroundRun(_row);
      if (baseExplicitBg) {
        final baseArgb = _frame.resolveBgArgb(baseBg, inverse: style.inverse);
        if (_row.col == 0) edges.setLeft(slotRow, baseArgb);
        if (_row.col + span >= cols) edges.setRight(slotRow, baseArgb);
      }

      if (!_row.hidden) {
        final content = ref.content;
        if (content.isNotEmpty) {
          final runes = content.runes;
          final firstCp = runes.first;
          // 跳过 Kitty Unicode Placeholder（U+10EEEE），避免补画行出现占位符乱码。
          if (firstCp != kittyPlaceholderCodepoint) {
            final x = _row.spriteX;
            _foreground.emitText(
              content,
              firstCp,
              runes.length,
              _row,
              span: span,
            );
            if (_row.hasDecoration) {
              _emitDecorations(_row, x: x, span: span);
            }
          }
        }
      }

      if (span == 2) _closeBackgroundSpan(_row, span);
      _row.advance(span, _frame.cellWidth);
      col += span;
    }

    _finishBackgroundRun(_row);
    _sprites.endRow();
  }

  /// Posse: 计算绝对行 [screenRow] 在当前终端选区内的列范围（无选区或不在范围内返回 null）。
  ({int startCol, int endCol})? _extraRowSelectionRange(
    Terminal terminal,
    int screenRow,
    int cols,
  ) {
    final selection = terminal.selection;
    if (selection == null || cols <= 0) return null;
    final a = selection.start.positionIn(.screen);
    final b = selection.end.positionIn(.screen);
    if (a == null || b == null) return null;
    final aFirst = a.row < b.row || (a.row == b.row && a.col <= b.col);
    final start = aFirst ? a : b;
    final end = aFirst ? b : a;
    if (screenRow < start.row || screenRow > end.row) return null;
    if (selection.rectangle) {
      final lo = math.min(start.col, end.col).clamp(0, cols - 1);
      final hi = math.max(start.col, end.col).clamp(0, cols - 1);
      return (startCol: lo, endCol: hi);
    }
    final startCol = screenRow == start.row ? start.col.clamp(0, cols - 1) : 0;
    final endCol = screenRow == end.row
        ? end.col.clamp(0, cols - 1)
        : cols - 1;
    if (startCol > endCol) return null;
    return (startCol: startCol, endCol: endCol);
  }
}

/// Posse: 可见区域每一行两端格子的底色，0 表示用的是终端默认底色。程序（比如 grok）自己铺了底色时，
/// 格子外面的内边距和铺不满的零头按它接着画，不露出一圈主题色。
final class RowEdgeColors {
  var _visibleRows = 0;
  var _left = Int32List(0);
  var _right = Int32List(0);
  var _ink = Uint8List(0);

  int get rows => _visibleRows;

  int get capacity => _left.length;

  void resize(int rows, {bool extraRow = false}) {
    _visibleRows = rows;
    final total = rows + (extraRow ? 1 : 0);
    if (total == _left.length) return;
    _left = Int32List(total);
    _right = Int32List(total);
    _ink = Uint8List(total);
  }

  void clearRow(int row) {
    if (row < 0 || row >= _left.length) return;
    _left[row] = 0;
    _right[row] = 0;
    _ink[row] = 0;
  }

  void setInk(int row) {
    if (row >= 0 && row < _visibleRows) _ink[row] = 1;
  }

  /// Posse: 最后一行有内容（有字或铺了底色）的行号，整屏空白时为 -1。
  /// 只扫描可见区 [0, rows)，不把亚行平滑的底部缓冲行计入内容高度。
  int get lastInkRow {
    for (var row = _visibleRows - 1; row >= 0; row--) {
      if (_ink[row] != 0) return row;
    }
    return -1;
  }

  void setLeft(int row, int argb) {
    if (row >= 0 && row < _left.length) _left[row] = argb;
  }

  void setRight(int row, int argb) {
    if (row >= 0 && row < _right.length) _right[row] = argb;
  }

  /// 这一行最左一格的底色；没设过时是 0。
  int left(int row) => _left[row] & 0xFFFFFFFF;

  int right(int row) => _right[row] & 0xFFFFFFFF;
}
