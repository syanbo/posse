import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/rendering.dart';
import 'package:flutter/scheduler.dart';
import 'package:flutter/widgets.dart';
import 'package:libghostty/libghostty.dart';
import 'package:meta/meta.dart';

import '../foundation/scrollback_clears.dart';
import '../foundation.dart';
import '../links/link_snapshot.dart';
import 'atlas/atlas_config.dart';
import 'paint_state.dart';
import 'terminal_frame_builder.dart' show RowEdgeColors;
import 'terminal_render_cache.dart';
import 'terminal_render_pipeline.dart';

/// Renders a terminal screen with cell backgrounds, styled text, cursors,
/// and selection overlays.
///
/// This is the core rendering widget used internally by [TerminalView].
/// It owns a [TerminalRenderBox] that orchestrates layout (grid sizing,
/// terminal resize), frame sync, and a paint stack.
///
/// Sizing is determined by the parent constraints and cell metrics: the
/// widget computes how many columns and rows fit, then sizes itself to
/// exactly that grid. When the grid dimensions change, the terminal is
/// resized and [onResize] fires.
///
/// ```dart
/// TerminalRenderer(
///   terminal: myTerminal,
///   theme: TerminalTheme.dark(),
///   metrics: measureCellMetrics(fontFamily: 'monospace', fontSize: 14),
///   offset: ViewportOffset.zero(),
///   renderObserver: controller,
/// )
/// ```
@internal
class TerminalRenderer extends LeafRenderObjectWidget {
  /// The terminal whose screen is rendered.
  final Terminal terminal;

  /// Visual style applied to the terminal.
  ///
  /// When changed, theme colors are pushed to the terminal (foreground,
  /// background, palette, cursor color), the glyph atlas is updated if
  /// font properties changed, and a full repaint is scheduled.
  final TerminalTheme theme;

  /// Cell pixel dimensions used for grid sizing and coordinate conversion.
  ///
  /// When changed, the glyph atlas is cleared and layout is recalculated.
  /// A grid dimension change triggers terminal resize and [onResize].
  final CellMetrics metrics;

  /// Scroll offset provided by a [Scrollable] ancestor.
  ///
  /// At `pixels == 0`, the oldest scrollback row is visible.
  /// At `pixels == maxScrollExtent`, the live screen is visible.
  final ViewportOffset offset;

  /// Observable focus state.
  ///
  /// Listened to by the render box. Changes trigger a repaint to update
  /// cursor appearance (filled vs hollow).
  final TerminalRenderObserver renderObserver;

  /// Whether the cursor blink is currently in the visible phase.
  ///
  /// When false, the cursor and blinking text (SGR 5) are hidden.
  /// Toggled by a timer in [TerminalView].
  final bool blinkVisible;

  /// IME preedit text to draw at the cursor before it is committed.
  final String preeditText;

  /// Visible link styling state prepared by the view layer.
  final LinkSnapshot linkSnapshot;

  /// Called when the terminal grid dimensions change during layout.
  ///
  /// Fires after the terminal has been resized. Use this to notify the
  /// backend (PTY, SSH) of the new dimensions.
  final OnResize? onResize;

  /// Internal render cache used to share compatible atlas state.
  final TerminalRenderCache renderCache;

  /// Reports viewport movement that bypasses [Terminal] listeners.
  ///
  /// Scrolling may change [Terminal.compressionActivity] by making previously
  /// visible scrollback eligible for compression.
  final VoidCallback? onViewportChanged;

  /// Posse: 格子外面还有多宽的内边距要接着画底色（见 [RowEdgeColors]）。
  /// 格子铺不满的零头总是按两端的底色画；这里是再往外的那一圈。
  final EdgeInsets backgroundBleed;

  /// Posse: 画面里到第几行为止有内容（最后一行有字或底色的行和光标所在行取靠下的，行数从 1 算），
  /// 变了在帧末报一次。手机弹键盘时按它决定终端往上挪多少。
  final ValueChanged<int>? onContentRows;

  /// Posse: 光标所在视口行（从 0 算；隐藏光标 TUI 时回退到最后一行有内容的行）及光标是否可见，
  /// 用于防误弹键盘热区与行尾自适应微按钮定位（外层可据此区分隐藏重绘闪烁与持久无光标界面）。
  final void Function(int row, bool cursorVisible)? onCursorRow;

  const TerminalRenderer({
    super.key,
    required this.terminal,
    required this.theme,
    required this.metrics,
    required this.offset,
    required this.renderObserver,
    required this.renderCache,
    this.blinkVisible = true,
    this.preeditText = '',
    this.linkSnapshot = .empty,
    this.onResize,
    this.onViewportChanged,
    this.backgroundBleed = EdgeInsets.zero,
    this.onContentRows,
    this.onCursorRow,
  });

  @override
  TerminalRenderBox createRenderObject(BuildContext context) {
    return TerminalRenderBox(
      theme: theme,
      offset: offset,
      metrics: metrics,
      terminal: terminal,
      renderCache: renderCache,
      onResize: onResize,
      onViewportChanged: onViewportChanged,
      blinkVisible: blinkVisible,
      preeditText: preeditText,
      linkSnapshot: linkSnapshot,
      renderObserver: renderObserver,
      backgroundBleed: backgroundBleed,
      onContentRows: onContentRows,
      onCursorRow: onCursorRow,
    );
  }

  @override
  void debugFillProperties(DiagnosticPropertiesBuilder properties) {
    super.debugFillProperties(properties);
    properties
      ..add(DiagnosticsProperty<Terminal>('terminal', terminal))
      ..add(DiagnosticsProperty<TerminalTheme>('theme', theme))
      ..add(DiagnosticsProperty<CellMetrics>('metrics', metrics))
      ..add(DiagnosticsProperty<ViewportOffset>('offset', offset))
      ..add(
        FlagProperty(
          'blinkVisible',
          value: blinkVisible,
          ifTrue: 'blink visible',
        ),
      )
      ..add(StringProperty('preeditText', preeditText, defaultValue: ''));
  }

  @override
  void updateRenderObject(
    BuildContext context,
    TerminalRenderBox renderObject,
  ) {
    renderObject
      ..terminal = terminal
      ..theme = theme
      ..renderCache = renderCache
      ..offset = offset
      ..metrics = metrics
      ..onResize = onResize
      ..onViewportChanged = onViewportChanged
      ..renderObserver = renderObserver
      ..blinkVisible = blinkVisible
      ..preeditText = preeditText
      ..linkSnapshot = linkSnapshot
      ..backgroundBleed = backgroundBleed
      ..onContentRows = onContentRows
      ..onCursorRow = onCursorRow;
  }
}

/// Render object orchestrating terminal layout, state sync, and painting.
///
/// Three phases per frame:
///
/// 1. **Layout**: computes grid size from constraints and [CellMetrics],
///    configures the glyph atlas for the current DPR, resizes the terminal
///    if the grid changed, and updates scroll extents.
///
/// 2. **Sync** (start of paint): snapshots terminal cells, resolves colors
///    (including OSC 10/11 overrides, bold-is-bright, inverse, faint),
///    builds frame data for text/backgrounds/decorations, resolves
///    the cursor cell glyph, and collects Kitty graphics placements.
///
/// 3. **Paint**: delegates to a paint stack that owns painter instances,
///    Kitty image snapshots, and z-order.
///
/// Created and managed by [TerminalRenderer]. Not intended for direct use.
@internal
class TerminalRenderBox extends RenderBox {
  Terminal _terminal;
  ViewportOffset _offset;
  TerminalRenderObserver _renderObserver;
  OnResize? _onResize;
  VoidCallback? _onViewportChanged;
  TerminalRenderCache _renderCache;
  late TerminalAtlasHandle _atlasHandle;
  var _performingLayout = false;
  var _needsFrameSync = false;
  var _stickToBottom = true;
  var _lastScrollbackRows = 0;

  /// Posse: 上次布局时的屏幕。切进备用屏幕时回滚行数常常不变（刚建的终端都是 0），
  /// 只重画不重新布局的话，滚动范围停在主屏幕的 0..0，备用屏幕里滑不动，要等改尺寸才好。
  TerminalScreen? _lastScreen;

  /// Posse: 等程序这次同步更新（mode 2026）结束的计时，不在同步更新里时是 null；
  /// 到点后 [_holdExpired] 为真，不再等。
  Timer? _holdTimer;
  var _holdExpired = false;

  /// Posse: 清回滚后的等待，见 [_startClearHold]。[_seenClears] 是处理过的清回滚次数；
  /// [_clearQuiet] 每隔 [_clearQuietGap] 看一次期间有没有新输出，[_clearLimit] 从清掉时算起，不续。
  var _seenClears = 0;
  var _outputDuringGap = false;
  Timer? _clearQuiet;
  Timer? _clearLimit;
  var _preeditText = '';
  LinkSnapshot _linkSnapshot;

  final TerminalPaintState _paintState;
  late final TerminalRenderPipeline _pipeline;

  TerminalRenderBox({
    required this._terminal,
    required TerminalTheme theme,
    required CellMetrics metrics,
    required this._offset,
    required this._renderObserver,
    required this._renderCache,
    bool blinkVisible = true,
    this._linkSnapshot = .empty,
    this._preeditText = '',
    this._onResize,
    this._onViewportChanged,
    EdgeInsets backgroundBleed = EdgeInsets.zero,
    this._onContentRows,
    this._onCursorRow,
  }) : _bleed = backgroundBleed,
       _paintState = TerminalPaintState(theme, metrics)
         ..blinkVisible = blinkVisible
         ..cursorFocused = _renderObserver.hasFocus {
    _atlasHandle = _renderCache.acquireAtlas(
      .fromTheme(
        theme: theme,
        metrics: metrics,
        devicePixelRatio: _currentDevicePixelRatio,
      ),
    );
    final atlas = _atlasHandle.atlas;
    _pipeline = TerminalRenderPipeline(
      atlas: atlas,
      state: _paintState,
      onImageReady: markNeedsPaint,
    );

    _applyTerminalThemeColors();
  }

  EdgeInsets _bleed;
  var _available = Size.zero;
  final _bleedPaint = Paint();
  // Posse: 主屏亚行平滑滚动与 iOS 越界回弹的画布纵移量（-(subY + overscroll)）。
  var _scrollPaintOffsetY = 0.0;
  // Posse: 当前是否需要在主屏底部额外补画一行（绝对行号在 _syncFrameState 中按实时 scrollbar 现算，避免环形淘汰错位）。
  var _needsExtraRow = false;
  // Posse: 记录最近一次真实同步（非 held）的帧是否处于贴底实时视口，与 TerminalFrameBuilder._CursorBuilder 精确同源。
  var _lastSyncedAtBottom = true;
  var _lastFrameHeld = false;

  /// Posse: 当前主屏亚行平移 + 越界回弹的画布纵移量，供点击、选区与 IME 坐标换算。
  double get scrollPaintOffsetY => _scrollPaintOffsetY;

  ValueChanged<int>? _onContentRows;
  var _contentRows = -1;

  set onContentRows(ValueChanged<int>? value) {
    if (_onContentRows == value) return;
    _onContentRows = value;
    _contentRows = -1;
    markNeedsPaint();
  }

  void Function(int row, bool cursorVisible)? _onCursorRow;
  var _cursorRow = -1;
  bool? _cursorVisible;

  set onCursorRow(void Function(int row, bool cursorVisible)? value) {
    if (_onCursorRow == value) return;
    _onCursorRow = value;
    _cursorRow = -1;
    _cursorVisible = null;
    markNeedsPaint();
  }

  /// Posse: 画完这一帧后看内容底边和光标行变了没有，变了在帧末报（画的途中不能让外面 setState）。
  /// 仅在非 held 且真实贴底实时视口（与 TerminalFrameBuilder 同源）下上报，避免离底翻历史、
  /// 精确向上滚整 1 行或同步更新挂起期间滑回底部把历史页末行/视口偏移误报为程序状态。
  void _reportContentRows() {
    final rowsCb = _onContentRows;
    final cursorCb = _onCursorRow;
    if (rowsCb == null && cursorCb == null) return;
    if (_lastFrameHeld || !_lastSyncedAtBottom) return;
    final cursor = _paintState.cursor;
    var last = _pipeline.edges.lastInkRow;
    if (cursor.visible && cursor.position.row > last) {
      last = cursor.position.row;
    }
    if (rowsCb != null) {
      final rows = last + 1;
      if (rows != _contentRows) {
        _contentRows = rows;
        SchedulerBinding.instance.addPostFrameCallback((_) {
          if (attached && _contentRows == rows) rowsCb(rows);
        });
      }
    }
    if (cursorCb != null) {
      final visible = cursor.visible && cursor.position.row >= 0;
      final anchorRow = visible
          ? cursor.position.row
          : (last >= 0 ? last : 0);
      if (anchorRow != _cursorRow || visible != _cursorVisible) {
        _cursorRow = anchorRow;
        _cursorVisible = visible;
        SchedulerBinding.instance.addPostFrameCallback((_) {
          if (attached &&
              _cursorRow == anchorRow &&
              _cursorVisible == visible) {
            cursorCb(anchorRow, visible);
          }
        });
      }
    }
  }

  set backgroundBleed(EdgeInsets value) {
    if (_bleed == value) return;
    _bleed = value;
    markNeedsPaint();
  }

  bool get blinkVisible => _paintState.blinkVisible;

  set blinkVisible(bool value) {
    if (_paintState.blinkVisible == value) return;
    _paintState.blinkVisible = value;
    _pipeline.markAllRowsDirty();
    _pipeline.refreshCursorGlyph();
    markNeedsPaint();
  }

  set preeditText(String value) {
    if (_preeditText == value) return;
    _preeditText = value;
    markNeedsPaint();
  }

  set linkSnapshot(LinkSnapshot value) {
    if (_linkSnapshot == value) return;
    final previous = _linkSnapshot;
    _linkSnapshot = value;
    if (identical(previous.matches, value.matches)) {
      _markLinkRowsDirty(previous.highlighted);
      _markLinkRowsDirty(value.highlighted);
    } else {
      _markLinkSnapshotRowsDirty(previous);
      _markLinkSnapshotRowsDirty(value);
    }
    markNeedsPaint();
  }

  @override
  bool get isRepaintBoundary => true;

  /// Current terminal input caret rect in this render box's local coordinates.
  Rect get textInputCaretRect {
    final metrics = _paintState.metrics;
    final rows = _paintState.rows;
    final cols = _paintState.cols;
    if (rows <= 0 || cols <= 0) {
      return Offset.zero & Size(metrics.cellWidth, metrics.cellHeight);
    }

    final cursor = _paintState.cursor;
    final row = cursor.position.row.clamp(0, rows - 1);
    final rawCol = cursor.wideTail && cursor.position.col > 0
        ? cursor.position.col - 1
        : cursor.position.col;
    final col = rawCol.clamp(0, cols - 1);
    return metrics
        .cellRect(Position(row: row, col: col), .zero)
        .shift(Offset(0, _scrollPaintOffsetY));
  }

  /// Current terminal composing rect in this render box's local coordinates.
  Rect get textInputComposingRect => textInputCaretRect;

  void _markLinkRowsDirty(CellRange? range) {
    if (range == null) return;
    final rows = _paintState.rows;
    if (rows <= 0) return;

    var start = range.start.row;
    var end = range.end.row + 1;
    if (start < 0) start = 0;
    if (end > rows) end = rows;
    if (start >= end) return;

    _pipeline.markRowsDirty(start, end);
  }

  void _markLinkSnapshotRowsDirty(LinkSnapshot snapshot) {
    _markLinkRowsDirty(snapshot.highlighted);
    for (final match in snapshot.matches) {
      _markLinkRowsDirty(match.link.range);
    }
  }

  set metrics(CellMetrics value) {
    if (_paintState.metrics == value) return;
    _paintState.metrics = value;
    markNeedsLayout();
  }

  set offset(ViewportOffset value) {
    if (_offset == value) return;
    if (attached) _offset.removeListener(_onScroll);
    _offset = value;
    if (attached) _offset.addListener(_onScroll);
    markNeedsLayout();
  }

  set onResize(OnResize? value) => _onResize = value;

  set onViewportChanged(VoidCallback? value) => _onViewportChanged = value;

  set renderObserver(TerminalRenderObserver value) {
    if (_renderObserver == value) return;
    if (attached) _renderObserver.removeListener(_onRenderObserverChanged);
    _renderObserver = value;
    if (attached) _renderObserver.addListener(_onRenderObserverChanged);
    _onRenderObserverChanged();
  }

  set renderCache(TerminalRenderCache value) {
    if (identical(value, _renderCache)) return;

    _renderCache = value;
    final atlasChanged = _acquireAtlasForCurrentConfig(force: true);
    if (atlasChanged) _markFrameDirty();
  }

  set terminal(Terminal value) {
    if (_terminal == value) return;
    if (attached) _terminal.removeListener(_onTerminalChanged);
    _terminal = value;
    if (attached) _terminal.addListener(_onTerminalChanged);
    _seenClears = scrollbackClears[value] ?? 0;
    _endClearHold();
    _applyTerminalThemeColors();
    _needsFrameSync = true;
    markNeedsLayout();
  }

  TerminalTheme get theme => _paintState.theme;

  /// Updates the theme, clearing the atlas only if font properties changed.
  ///
  /// Color-only changes (palette, foreground, background) use markNeedsPaint
  /// which repaints with the existing atlas. Font changes (size, weight,
  /// family) use markNeedsLayout which reconfigures the atlas, re-measures
  /// the grid, and pre-seeds glyphs.
  set theme(TerminalTheme value) {
    if (_paintState.theme == value) return;
    final oldTheme = _paintState.theme;
    final fontChanged =
        oldTheme.fontSize != value.fontSize ||
        oldTheme.fontWeight != value.fontWeight ||
        oldTheme.fontFamily != value.fontFamily ||
        !_listEquals(oldTheme.fontFamilyFallback, value.fontFamilyFallback);
    _paintState.updateTheme(value);
    _applyTerminalThemeColors();
    _pipeline.markAllRowsDirty();
    _needsFrameSync = true;

    if (fontChanged) {
      markNeedsLayout();
    } else {
      markNeedsPaint();
    }
  }

  @override
  void attach(PipelineOwner owner) {
    super.attach(owner);
    _offset.addListener(_onScroll);
    _renderObserver.addListener(_onRenderObserverChanged);
    _terminal.addListener(_onTerminalChanged);
    _seenClears = scrollbackClears[_terminal] ?? 0;
    markNeedsLayout();
  }

  @override
  void debugFillProperties(DiagnosticPropertiesBuilder properties) {
    super.debugFillProperties(properties);
    properties
      ..add(IntProperty('cols', _paintState.cols))
      ..add(IntProperty('rows', _paintState.rows))
      ..add(DiagnosticsProperty<TerminalTheme>('theme', _paintState.theme))
      ..add(DiagnosticsProperty<CellMetrics>('metrics', _paintState.metrics))
      ..add(
        FlagProperty(
          'blinkVisible',
          value: _paintState.blinkVisible,
          ifTrue: 'cursor visible',
        ),
      )
      ..add(
        DiagnosticsProperty<TerminalRenderObserver?>(
          'renderObserver',
          _renderObserver,
        ),
      );
  }

  @override
  void detach() {
    _offset.removeListener(_onScroll);
    _renderObserver.removeListener(_onRenderObserverChanged);
    _terminal.removeListener(_onTerminalChanged);
    _holdTimer?.cancel();
    _holdTimer = null;
    _endClearHold();
    super.detach();
  }

  @override
  void dispose() {
    _paintState.rows = 0;
    _paintState.cols = 0;
    _pipeline.dispose();
    _atlasHandle.release();
    super.dispose();
  }

  @override
  bool hitTestSelf(Offset position) => true;

  @override
  void paint(PaintingContext context, Offset offset) {
    _syncFrameState();

    final canvas = context.canvas;

    canvas.save();
    canvas.translate(offset.dx, offset.dy);
    if (_scrollPaintOffsetY != 0.0) {
      // Posse: 主屏亚行平滑或越界回弹时裁剪在终端含 bleed 的区域内再平移，避免越出顶栏/底栏。
      canvas.clipRect(
        Rect.fromLTRB(
          -_bleed.left,
          -_bleed.top,
          _available.width + _bleed.right,
          _available.height + _bleed.bottom,
        ),
      );
      canvas.translate(0, _scrollPaintOffsetY);
    }
    _pipeline.paint(canvas);
    _paintBleed(canvas);
    canvas.restore();
    _reportContentRows();
  }

  @override
  void performLayout() {
    _performingLayout = true;

    final maxW = constraints.hasBoundedWidth ? constraints.maxWidth : 0.0;
    final maxH = constraints.hasBoundedHeight ? constraints.maxHeight : 0.0;
    final (newCols, newRows) = _paintState.metrics.gridSize(maxW, maxH);
    _available = Size(maxW, maxH);

    size = constraints.constrain(
      Size(
        newCols * _paintState.metrics.cellWidth,
        newRows * _paintState.metrics.cellHeight,
      ),
    );

    final dpr = _currentDevicePixelRatio;
    final atlasReconfigured = _acquireAtlasForCurrentConfig(dpr: dpr);

    final gridChanged =
        newCols != _paintState.cols || newRows != _paintState.rows;
    if (gridChanged) {
      _paintState.cols = newCols;
      _paintState.rows = newRows;
      _paintState.devicePixelRatio = dpr;
      if (newCols > 0 && newRows > 0) {
        _pipeline.configureGrid(newRows, newCols);
        // Cell size is reported in physical pixels so size-report
        // escapes and Kitty graphics geometry match a native terminal
        // at the same DPI.
        _terminal.resize(
          cols: newCols,
          rows: newRows,
          cellWidthPx: (_paintState.metrics.cellWidth * dpr).round(),
          cellHeightPx: (_paintState.metrics.cellHeight * dpr).round(),
        );
        _onResize?.call(newCols, newRows);
      }
    } else if (_paintState.devicePixelRatio != dpr) {
      _paintState.devicePixelRatio = dpr;
    }

    _syncScrollLayout();

    // Grid changes invalidate every row's sprite slot layout. Atlas
    // rebinding invalidates atlas references inside the pipeline.
    if (gridChanged) _pipeline.markAllRowsDirty();

    if (gridChanged || atlasReconfigured) _markFrameDirty();

    _performingLayout = false;
  }

  /// Posse: 格子外面（铺不满的零头和 [_bleed] 那一圈）照 Ghostty 的 window-padding-color = extend，
  /// 按最近一格的底色画：左右按每一行两端，上下按第一行、最后一行（两端同色才延伸，免得半行的状态栏拉成一片）。
  /// 程序没设底色的格子还是主题色，普通 shell 看起来不变。画在自己的范围外面，外层没有裁剪。
  void _paintBleed(Canvas canvas) {
    if (_paintState.theme.backgroundOpacity < 1.0) return;
    final rows = _paintState.rows, cols = _paintState.cols;
    final edges = _pipeline.edges;
    if (rows <= 0 || cols <= 0 || edges.rows != rows) return;
    final cw = _paintState.metrics.cellWidth,
        ch = _paintState.metrics.cellHeight;
    final gridW = cols * cw;
    final left = _bleed.left, top = _bleed.top;
    final right =
        (_available.width - gridW).clamp(0.0, double.infinity) + _bleed.right;
    // Posse: 画布平移（亚行 subY 或顶部/底部越界回弹）后，上下底色必须按平移后的可视边界补全，避免露边。
    final topExtent = top + math.max(0.0, _scrollPaintOffsetY);
    final bottomStartY =
        (_pipeline.hasExtraRow && edges.capacity > rows ? rows + 1 : rows) * ch;
    final bottomEndY = math.max(
      bottomStartY,
      _available.height + _bleed.bottom - _scrollPaintOffsetY,
    );
    if (left <= 0 && topExtent <= 0 && right <= 0 && bottomEndY <= bottomStartY) {
      return;
    }
    final fallback = _paintState.terminalBackgroundArgb;
    int pick(int argb) => argb == 0 ? fallback : argb;
    int across(int row) {
      final l = edges.left(row);
      return l == edges.right(row) ? pick(l) : fallback;
    }

    void fill(Rect rect, int argb) {
      _bleedPaint.color = Color(argb);
      canvas.drawRect(rect, _bleedPaint);
    }

    // Posse: 相邻同色行合并成单次 drawRect，避免每帧逐行发上百次碎矩形。
    final paintRows = _pipeline.hasExtraRow && edges.capacity > rows
        ? rows + 1
        : rows;
    void paintEdgeRuns(
      double x,
      double width,
      int Function(int row) colorAt,
    ) {
      if (width <= 0 || paintRows <= 0) return;
      var runStart = 0;
      var runColor = pick(colorAt(0));
      for (var r = 1; r < paintRows; r++) {
        final color = pick(colorAt(r));
        if (color == runColor) continue;
        fill(
          Rect.fromLTWH(x, runStart * ch, width, (r - runStart) * ch),
          runColor,
        );
        runStart = r;
        runColor = color;
      }
      fill(
        Rect.fromLTWH(x, runStart * ch, width, (paintRows - runStart) * ch),
        runColor,
      );
    }

    paintEdgeRuns(-left, left, edges.left);
    paintEdgeRuns(gridW, right, edges.right);

    if (topExtent > 0) {
      fill(Rect.fromLTRB(-left, -topExtent, gridW + right, 0), across(0));
    }
    if (bottomEndY > bottomStartY) {
      fill(
        Rect.fromLTRB(-left, bottomStartY, gridW + right, bottomEndY),
        across(paintRows - 1),
      );
    }
  }

  void _applyTerminalThemeColors() {
    _terminal.foreground = _paintState.theme.foreground.toRgbColor();
    _terminal.background = _paintState.theme.background.toRgbColor();
    // Sentinel cursor colors (cellForeground/cellBackground) can't be
    // reported as a single RGB, so we only push a fixed color down to
    // libghostty; the flterm cursor painter resolves sentinels locally.
    _terminal.cursorColor = _paintState.theme.cursor.color?.fixedColor
        ?.toRgbColor();
    _terminal.palette = [
      for (var i = 0; i < 256; i++) _paintState.theme.palette[i].toRgbColor(),
    ];
  }

  bool _acquireAtlasForCurrentConfig({double? dpr, bool force = false}) {
    final config = AtlasConfig.fromTheme(
      theme: _paintState.theme,
      metrics: _paintState.metrics,
      devicePixelRatio: dpr ?? _currentDevicePixelRatio,
    );
    if (!force && config == _atlasHandle.config) return false;

    final previousHandle = _atlasHandle;
    _atlasHandle = _renderCache.acquireAtlas(config);
    _pipeline.bindAtlas(_atlasHandle.atlas);
    previousHandle.release();
    return true;
  }

  double get _currentDevicePixelRatio {
    return WidgetsBinding
        .instance
        .platformDispatcher
        .views
        .first
        .devicePixelRatio;
  }

  static bool _listEquals(List<String> a, List<String> b) {
    if (identical(a, b)) return true;
    if (a.length != b.length) return false;
    for (var i = 0; i < a.length; i++) {
      if (a[i] != b[i]) return false;
    }
    return true;
  }

  void _markFrameDirty() {
    _needsFrameSync = true;
    markNeedsPaint();
  }

  void _onRenderObserverChanged() {
    _paintState.cursorFocused = _renderObserver.hasFocus;
    _pipeline.refreshCursorGlyph();
    markNeedsPaint();
  }

  void _onScroll() {
    if (_performingLayout) return;
    if (_paintState.rows == 0 || _paintState.metrics.cellHeight <= 0) return;

    if (_terminal.activeScreen == .alternate) {
      if (_scrollPaintOffsetY != 0.0 || _needsExtraRow) {
        _scrollPaintOffsetY = 0.0;
        _needsExtraRow = false;
        markNeedsPaint();
      }
      return;
    }

    final scrollbar = _terminal.scrollbar;
    final scrollbackLen = scrollbar.total - scrollbar.visible;
    final cellHeight = _paintState.metrics.cellHeight;
    final maxExtent = scrollbackLen > 0 ? scrollbackLen * cellHeight : 0.0;
    final rawPixels = _offset.hasPixels ? _offset.pixels : maxExtent;
    final pixels = rawPixels.clamp(0.0, maxExtent);

    _stickToBottom = maxExtent <= 0 || pixels >= maxExtent - cellHeight;

    final targetRow = scrollbackLen > 0
        ? (pixels / cellHeight).floor().clamp(0, scrollbackLen)
        : 0;
    final subY = scrollbackLen > 0 && targetRow < scrollbackLen
        ? (pixels - targetRow * cellHeight).clamp(0.0, cellHeight)
        : 0.0;
    final overscroll = rawPixels - pixels;
    final nextPaintOffsetY = -(subY + overscroll);
    final nextNeedsExtra = subY > 0.01 && targetRow < scrollbackLen;

    var needsPaint = false;
    if (scrollbackLen > 0 && targetRow != scrollbar.offset) {
      _terminal.scrollToRow(targetRow);
      _onViewportChanged?.call();
      _needsFrameSync = true;
      needsPaint = true;
    }
    if ((_scrollPaintOffsetY - nextPaintOffsetY).abs() > 0.01) {
      _scrollPaintOffsetY = nextPaintOffsetY;
      needsPaint = true;
    }
    if (_needsExtraRow != nextNeedsExtra) {
      _needsExtraRow = nextNeedsExtra;
      needsPaint = true;
    }
    if (needsPaint) markNeedsPaint();
  }

  // Handles terminal change notifications.
  //
  // When scrollback length changes, a layout pass is needed because scroll
  // extents must be recalculated. For normal output (same scrollback
  // length), only a repaint is needed.
  void _onTerminalChanged() {
    if (_paintState.rows == 0 || _performingLayout) return;

    final clears = scrollbackClears[_terminal] ?? 0;
    if (clears != _seenClears) {
      _seenClears = clears;
      if (_clearLimit == null && _terminal.activeScreen == .primary) {
        _startClearHold();
      }
    }
    // 等的是主屏幕的重写，程序切进备用屏幕（全屏界面）就不再等
    if (_clearLimit != null && _terminal.activeScreen != .primary) {
      _endClearHold();
    }
    // 先取同步更新的状态：它的计时要和清回滚的等待同时开始，前后接着等会超过一秒
    final syncHeld = _syncHeld;

    if (_clearLimit != null) {
      _outputDuringGap = true;
      _needsFrameSync = true;
      return;
    }

    if (syncHeld) {
      _needsFrameSync = true;
      return;
    }

    if (_terminal.scrollbackRows != _lastScrollbackRows ||
        _terminal.activeScreen != _lastScreen) {
      _needsFrameSync = true;
      markNeedsLayout();
      return;
    }

    _markFrameDirty();
  }

  /// Posse: 程序在同步更新（mode 2026）里时先不画新内容，等它结束，最多等 [_syncHoldLimit]，
  /// 同桌面端和 Ghostty。Claude Code 每次重画都包在同步更新里，经网络分几段到，
  /// 中间出帧会画出半截，状态行折行时整屏上下跳一行。
  /// libghostty 的 Dart 绑定不报同步更新的开始，从看到它在同步更新里算起。
  bool get _syncHeld {
    if (!_terminal.modeGet(const .syncOutput())) {
      _holdTimer?.cancel();
      _holdTimer = null;
      _holdExpired = false;
      return false;
    }
    _holdTimer ??= Timer(_syncHoldLimit, () {
      _holdExpired = true;
      // 清回滚还在等时不算新输出，那边放行时会一起画
      if (attached && _clearLimit == null) _onTerminalChanged();
    });
    return !_holdExpired;
  }

  static const _syncHoldLimit = Duration(seconds: 1);

  /// Posse: 主屏幕上程序清了回滚（CSI 3J，手机复位重接也带）后先不画，输出停下
  /// 一到两个 [_clearQuietGap] 再画，最多等 [_syncHoldLimit]。Cursor 的 Ink 在要改的行
  /// 超出屏幕时清屏清回滚、把整段对话从头重写一遍，不包同步更新；几百 KB 经网络分段到，
  /// 中间出帧会闪出对话开头。
  void _startClearHold() {
    _outputDuringGap = false;
    _clearQuiet = Timer(_clearQuietGap, _checkClearQuiet);
    _clearLimit = Timer(_syncHoldLimit, _releaseClearHold);
  }

  /// 输出一段段到时不每段重建计时器，到点看这段时间里有没有新输出。
  void _checkClearQuiet() {
    if (_outputDuringGap) {
      _outputDuringGap = false;
      _clearQuiet = Timer(_clearQuietGap, _checkClearQuiet);
      return;
    }
    _releaseClearHold();
  }

  void _releaseClearHold() {
    _endClearHold();
    if (!attached || _paintState.rows == 0) return;
    _needsFrameSync = true;
    markNeedsLayout();
  }

  void _endClearHold() {
    _clearQuiet?.cancel();
    _clearLimit?.cancel();
    _clearQuiet = null;
    _clearLimit = null;
  }

  static const _clearQuietGap = Duration(milliseconds: 60);

  // Maintains scroll position and content dimensions.
  //
  // "Stick to bottom" keeps the viewport pinned to the latest output,
  // which is the normal mode when the user hasn't scrolled up. Once the
  // user scrolls away from the bottom, new output no longer forces the
  // viewport down. Stick-to-bottom re-engages when the user scrolls
  // back to within one cell of the bottom edge.
  void _syncScrollLayout() {
    _offset.applyViewportDimension(size.height);
    _lastScreen = _terminal.activeScreen;

    if (_terminal.activeScreen == .alternate) {
      _offset.applyContentDimensions(0, 0);
      _lastScrollbackRows = 0;
      _stickToBottom = true;
      _scrollPaintOffsetY = 0.0;
      _needsExtraRow = false;
      return;
    }

    final scrollbar = _terminal.scrollbar;
    final scrollbackLen = scrollbar.total - scrollbar.visible;
    final cellHeight = _paintState.metrics.cellHeight;
    final oldMaxExtent = _lastScrollbackRows * cellHeight;
    final maxExtent = scrollbackLen * cellHeight;

    // Detect if the terminal was scrolled to bottom externally.
    if (!_stickToBottom &&
        scrollbackLen > 0 &&
        scrollbar.offset >= scrollbackLen) {
      _stickToBottom = true;
    }

    if (_stickToBottom && maxExtent > 0) {
      // Posse: 底部越界回弹期间（pixels > oldMaxExtent）仅补回滚增量，不把 overscroll 清零导致抖动。
      final double correction;
      if (_offset.hasPixels && _offset.pixels > oldMaxExtent) {
        final delta = maxExtent - oldMaxExtent;
        correction = delta > 0 ? delta : 0.0;
      } else {
        correction = maxExtent - _offset.pixels;
      }
      if (correction.abs() > 0.01) _offset.correctBy(correction);
      if (scrollbar.offset < scrollbackLen) {
        _terminal.scrollToBottom();
        _onViewportChanged?.call();
      }
    }
    _offset.applyContentDimensions(0, maxExtent);
    _lastScrollbackRows = scrollbackLen;
    _stickToBottom = maxExtent <= 0 || _offset.pixels >= maxExtent - cellHeight;
    if (cellHeight > 0 && _offset.hasPixels) {
      final rawPixels = _offset.pixels;
      final clamped = rawPixels.clamp(0.0, maxExtent);
      final targetRow = scrollbackLen > 0
          ? (clamped / cellHeight).floor().clamp(0, scrollbackLen)
          : 0;
      final subY = scrollbackLen > 0 && targetRow < scrollbackLen
          ? (clamped - targetRow * cellHeight).clamp(0.0, cellHeight)
          : 0.0;
      final overscroll = rawPixels - clamped;
      _scrollPaintOffsetY = -(subY + overscroll);
      _needsExtraRow = subY > 0.01 && targetRow < scrollbackLen;
    } else {
      _scrollPaintOffsetY = 0.0;
      _needsExtraRow = false;
    }
  }

  // Syncs terminal state into paint-ready frame buffers.
  void _syncFrameState() {
    if (_paintState.rows == 0) return;

    // 同步更新里别的原因（滚动、光标闪烁）要重画时，接着画上一帧的内容
    final held = _needsFrameSync && (_clearLimit != null || _syncHeld);
    _lastFrameHeld = held;
    final terminalDirty = _needsFrameSync && !held;
    if (!held) _needsFrameSync = false;
    if (terminalDirty) {
      final sb = _terminal.scrollbar;
      final scrollbackLen = sb.total - sb.visible;
      _lastSyncedAtBottom =
          _terminal.activeScreen == .alternate ||
          scrollbackLen <= 0 ||
          sb.offset >= scrollbackLen;
    }
    // Posse: 实时按当前 scrollbar.offset 现算底部缓冲行号，防止回滚环形淘汰后与主画面错开一行。
    int? extraScreenRow;
    if (_needsExtraRow && !held && _terminal.activeScreen == .primary) {
      final sb = _terminal.scrollbar;
      final scrollbackLen = sb.total - sb.visible;
      if (sb.offset < scrollbackLen) {
        extraScreenRow = sb.offset + _paintState.rows;
      }
    }
    _pipeline.sync(
      _terminal,
      terminalDirty: terminalDirty,
      preeditText: _preeditText,
      linkSnapshot: _linkSnapshot,
      extraScreenRow: extraScreenRow,
    );
  }
}

extension on Color {
  RgbColor toRgbColor() => RgbColor(
    (r * 255.0).round().clamp(0, 255),
    (g * 255.0).round().clamp(0, 255),
    (b * 255.0).round().clamp(0, 255),
  );
}
