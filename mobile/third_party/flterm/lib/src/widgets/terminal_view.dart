import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/services.dart';
import 'package:flutter/widgets.dart';
import 'package:libghostty/libghostty.dart'
    show RgbColor, colorPerceivedLuminance;

import '../foundation.dart';
import '../links/link_settings.dart';
import '../rendering.dart';
import '../rendering/terminal_render_cache.dart';
import 'link_interaction.dart';
import 'terminal_controller.dart';
import 'terminal_gesture_detector.dart';
import 'terminal_scope.dart';
import 'terminal_scroll_controller.dart';
import 'terminal_shortcut_scope.dart';
import 'terminal_view_binding.dart';

/// Displays a terminal and handles user interaction.
///
/// Pair with a [TerminalController] to create a working terminal. The
/// controller owns the terminal state; the view handles rendering,
/// scrolling, gestures, focus, and keyboard shortcuts.
///
/// Fills the available space and computes the grid dimensions (columns
/// and rows) from the font metrics and pixel area.
///
/// ```dart
/// final controller = TerminalController()
///   ..onOutput = (bytes) => pty.write(bytes);
///
/// TerminalView(
///   controller: controller,
///   theme: TerminalTheme.dark(),
///   autofocus: true,
/// );
/// ```
class TerminalView extends StatefulWidget {
  /// The controller that owns the terminal instance.
  ///
  /// Can be swapped at runtime; the view detaches from the old controller
  /// and attaches to the new one.
  final TerminalController controller;

  /// Visual style. Defaults to [TerminalTheme.dark()].
  ///
  /// Changing the font family or size recalculates cell metrics and
  /// may resize the grid.
  final TerminalTheme? theme;

  /// Focus node for this terminal. Created internally when null.
  ///
  /// Supply your own to manage focus externally (e.g. for tab switching
  /// or split pane navigation).
  final FocusNode? focusNode;

  /// Whether to request focus when first inserted into the tree.
  final bool autofocus;

  /// Whether to show the soft keyboard when focus is gained.
  ///
  /// The keyboard can still be shown programmatically via
  /// [TerminalController.showKeyboard] regardless of this setting.
  final bool showKeyboard;

  /// When to auto-hide the mouse cursor.
  final MouseAutoHide mouseAutoHide;

  /// Controls which selection gestures are enabled and how they behave.
  final TerminalGestureSettings gestureSettings;

  /// Controls terminal link detection, styling, and activation callbacks.
  final LinkSettings linkSettings;

  /// Posse: 长按 OSC 8 链接，交给外层处理原始地址。
  final ValueChanged<String>? onHyperlinkLongPress;

  /// Padding around the terminal grid.
  ///
  /// Filled with the theme background color. The grid is sized from
  /// the remaining space after padding. Defaults to 8px on all sides.
  final EdgeInsets padding;

  /// Posse: 这个视图外面还有多宽的内边距，格子外面的底色要接着画过去，见 [TerminalRenderer.backgroundBleed]。
  final EdgeInsets backgroundBleed;

  /// Posse: 画面里到第几行为止有内容，见 [TerminalRenderer.onContentRows]。
  final ValueChanged<int>? onContentRows;

  /// Scroll physics for scrollback navigation.
  ///
  /// Disabled automatically when the terminal program requests mouse
  /// tracking, so gestures are forwarded as mouse events instead.
  final ScrollPhysics? scrollPhysics;

  /// Scroll controller for programmatic scrollback access.
  ///
  /// Created internally when null.
  final TerminalScrollController? scrollController;

  /// Shortcut bindings merged over platform defaults.
  ///
  /// Defaults: Cmd+C/V/A/K on macOS, Ctrl+Shift+C/V/A/K on Linux,
  /// Ctrl+C/V/A/K on Windows.
  final Map<ShortcutActivator, Intent>? shortcuts;

  /// Posse: 让快捷键和选区浮层共用外层的复制流程。
  final VoidCallback? onCopy;

  /// Raw TTF/OTF font file bytes for exact metric extraction.
  ///
  /// When provided, takes priority over automatic font resolution. The
  /// font's `post` and `OS/2` tables are parsed to get exact underline
  /// and strikethrough thickness and position values.
  ///
  /// When null (the default), the widget automatically resolves font
  /// data by searching asset bundles and system font directories via
  /// [FontDataResolver]. If auto-resolution also fails, heuristic
  /// fallbacks are used.
  final Uint8List? fontData;

  /// Posse: 手指点击（不是链接）时调用，设了就不再自己聚焦，弹不弹键盘交给外层。
  final VoidCallback? onTap;

  /// Posse: 备用屏下每滑动多少格行高触发一次滚轮事件（例如 OpenCode 默认一次滚轮滚 3 行，设 3.0）。
  final double alternateScrollStep;

  const TerminalView({
    super.key,
    required this.controller,
    this.theme,
    this.fontData,
    this.focusNode,
    this.shortcuts,
    this.onCopy,
    this.scrollPhysics,
    this.scrollController,
    this.autofocus = false,
    this.showKeyboard = true,
    this.padding = const .all(8),
    this.backgroundBleed = EdgeInsets.zero,
    this.onContentRows,
    this.mouseAutoHide = .onInput,
    this.linkSettings = const LinkSettings(),
    this.onHyperlinkLongPress,
    this.gestureSettings = const TerminalGestureSettings(),
    this.onTap,
    this.alternateScrollStep = 1.0,
  });

  @override
  State<TerminalView> createState() => _TerminalViewState();
}

class _TerminalViewState extends State<TerminalView> {
  late FocusNode _focusNode;
  late TerminalTheme _theme;
  late CellMetrics _metrics;
  late TerminalViewBinding _binding;
  late TerminalScrollController _scrollController;
  final _links = LinkInteraction();
  final _rendererKey = GlobalKey();

  Uint8List? _resolvedFontData;
  var _ownsFocusNode = false;
  var _ownsScrollController = false;
  var _mouseCursorHidden = false;
  var _lastAlternatePixels = 0.0;
  // Posse: 手指最近一次按下、移动的位置，全屏程序跟踪鼠标时滚轮报在这里。抬手后的惯性滚动沿用它。
  Offset? _scrollAnchor;
  // Posse: 备用屏按远端输出节拍背压：首批立即发出，在途期间新产生的行偏移合并到 pending，
  // 等下一帧终端输出到达或兜底超时后一次性合发，避免远端重绘不及造成积压。
  static const _altScrollPaceTimeout = Duration(milliseconds: 60);
  var _pendingAltScrollLines = 0;
  Offset? _pendingAltAnchor;
  var _altScrollInFlight = false;
  Timer? _altScrollPaceTimer;
  var _visibleCols = 0;
  var _visibleRows = 0;
  var _devicePixelRatio = 1.0;
  Timer? _blinkTimer;
  var _blinkVisible = true;
  int? _viewId;

  TerminalController get _controller => widget.controller;

  Brightness get _themeBrightness {
    final background = _theme.background;
    final luminance = colorPerceivedLuminance(
      RgbColor(
        (background.r * 255.0).round(),
        (background.g * 255.0).round(),
        (background.b * 255.0).round(),
      ),
    );
    return luminance > 0.5 ? .light : .dark;
  }

  @override
  Widget build(BuildContext context) {
    final cache = terminalScopeRenderCacheOf(context);
    if (cache != null) return _build(context, cache);

    return TerminalScope(
      child: Builder(
        builder: (context) =>
            _build(context, terminalScopeRenderCacheOf(context)!),
      ),
    );
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final viewId = View.of(context).viewId;
    if (_viewId != viewId) {
      _viewId = viewId;
      _binding.attach(_focusNode, _scrollController, viewId: viewId);
    }

    final devicePixelRatio = MediaQuery.devicePixelRatioOf(context);
    if (_devicePixelRatio == devicePixelRatio) return;

    _devicePixelRatio = devicePixelRatio;
    _metrics = _measureMetrics();
    _links.cancel();
    _syncLinkInteraction();
  }

  @override
  void didUpdateWidget(TerminalView oldWidget) {
    super.didUpdateWidget(oldWidget);

    if (widget.controller != oldWidget.controller) {
      oldWidget.controller.removeListener(_onControllerChanged);
      _binding.terminal.removeListener(_onTerminalOutputForScrollPace);
      _resetAltScrollPace();
      _binding.detach();
      _binding = _asBinding(_controller);
      _binding.brightness = _themeBrightness;
      _binding.attach(_focusNode, _scrollController, viewId: _viewId!);
      _binding.terminal.addListener(_onTerminalOutputForScrollPace);
      _controller.addListener(_onControllerChanged);
      _links.invalidateContent();
    }

    if (widget.focusNode != oldWidget.focusNode) {
      if (_ownsFocusNode) _focusNode.dispose();
      _focusNode = widget.focusNode ?? FocusNode();
      _ownsFocusNode = widget.focusNode == null;
      _binding.attach(_focusNode, _scrollController, viewId: _viewId!);
    }

    if (widget.scrollController != oldWidget.scrollController) {
      _scrollController.removeListener(_onScrollChanged);
      if (_ownsScrollController) _scrollController.dispose();
      _scrollController = widget.scrollController ?? TerminalScrollController();
      _ownsScrollController = widget.scrollController == null;
      _scrollController.activeScreen = _controller.activeScreen;
      _scrollController.addListener(_onScrollChanged);
      _binding.attach(_focusNode, _scrollController, viewId: _viewId!);
    }

    if (widget.theme != oldWidget.theme) {
      final oldTheme = _theme;
      _theme = widget.theme ?? TerminalTheme.dark();

      // Only recalculate metrics when font properties change.
      // Color-only theme changes must not trigger metric recalculation,
      // which would clear the atlas and cause decoration flicker.
      if (_theme.fontSize != oldTheme.fontSize ||
          _theme.fontWeight != oldTheme.fontWeight ||
          _theme.fontFamily != oldTheme.fontFamily ||
          _theme.fontFamilyFallback != oldTheme.fontFamilyFallback) {
        _metrics = _measureMetrics();
        _links.cancel();
      }

      _binding.brightness = _themeBrightness;
      if (_theme.cursor.blinkInterval != oldTheme.cursor.blinkInterval) {
        _syncBlink();
      }
      if (_theme.fontFamily != oldTheme.fontFamily && widget.fontData == null) {
        _resolvedFontData = null;
        unawaited(_resolveFontData(_theme.fontFamily));
      }
    }

    _syncLinkInteraction();
  }

  @override
  void dispose() {
    _blinkTimer?.cancel();
    _resetAltScrollPace();
    _binding.terminal.removeListener(_onTerminalOutputForScrollPace);
    _controller.removeListener(_onControllerChanged);
    _binding.detach();
    if (_ownsFocusNode) _focusNode.dispose();
    _scrollController.removeListener(_onScrollChanged);
    if (_ownsScrollController) _scrollController.dispose();
    super.dispose();
  }

  @override
  void initState() {
    super.initState();

    _binding = _asBinding(_controller);

    _focusNode = widget.focusNode ?? FocusNode();
    _ownsFocusNode = widget.focusNode == null;

    _theme = widget.theme ?? TerminalTheme.dark();
    _devicePixelRatio =
        WidgetsBinding.instance.platformDispatcher.views.first.devicePixelRatio;
    _metrics = _measureMetrics();

    if (widget.fontData == null) {
      unawaited(_resolveFontData(_theme.fontFamily));
    }

    _scrollController = widget.scrollController ?? TerminalScrollController();
    _ownsScrollController = widget.scrollController == null;
    // Posse: 接上时控制器可能已经在备用屏幕（less 停着不输出），不同步的话滚动按主屏幕夹住，不会换成方向键。
    _scrollController.activeScreen = _controller.activeScreen;
    _scrollController.addListener(_onScrollChanged);

    _binding.brightness = _themeBrightness;
    _binding.terminal.addListener(_onTerminalOutputForScrollPace);
    _controller.addListener(_onControllerChanged);
    _syncLinkInteraction();
  }

  Widget _build(BuildContext context, TerminalRenderCache cache) {
    return ColoredBox(
      // Backdrop tinted by backgroundOpacity. The repaint boundary
      // TerminalRenderBox skips its own grid fill below 1.0 and
      // relies on this as the sole tint source, so default background
      // cells show through to whatever sits behind the widget without
      // composing twice across the two layers.
      color: _theme.background.withValues(alpha: _theme.backgroundOpacity),
      child: Padding(
        padding: widget.padding,
        child: Focus(
          onKeyEvent: _handleKeyEvent,
          child: TerminalShortcutScope(
            onCopy: widget.onCopy,
            onPaste: _handlePaste,
            controller: _controller,
            shortcuts: widget.shortcuts,
            enableSelectAll: widget.gestureSettings.selectAllShortcut,
            child: MouseRegion(
              onHover: _handleMouseHover,
              onExit: _handleMouseExit,
              cursor: _effectiveMouseCursor(),
              child: Focus(
                focusNode: _focusNode,
                autofocus: widget.autofocus,
                onFocusChange: _handleFocusChange,
                child: TerminalGestureDetector(
                  links: _links,
                  metrics: _metrics,
                  binding: _binding,
                  visibleRows: _visibleRows,
                  settings: widget.gestureSettings,
                  scrollController: _scrollController,
                  onLinkActivate: widget.linkSettings.onActivate,
                  onHyperlinkLongPress: widget.onHyperlinkLongPress,
                  onTap: widget.onTap,
                  scrollPaintOffsetY: _scrollPaintOffsetY,
                  child: Listener(
                    onPointerDown: (e) => _scrollAnchor = e.localPosition,
                    onPointerMove: (e) => _scrollAnchor = e.localPosition,
                    child: Scrollable(
                      controller: _scrollController,
                      physics: TerminalAlternateScrollPhysics(
                        parent: widget.scrollPhysics,
                      ),
                      viewportBuilder: (_, offset) => TerminalRenderer(
                        key: _rendererKey,
                        theme: _theme,
                        offset: offset,
                        metrics: _metrics,
                        renderObserver: _controller,
                        terminal: _binding.terminal,
                        renderCache: cache,
                        preeditText: _binding.preeditText,
                        blinkVisible: _blinkVisible,
                        linkSnapshot: _links.snapshot(),
                        onResize: _handleResize,
                        onViewportChanged: _binding.handleViewportChanged,
                        backgroundBleed: widget.backgroundBleed,
                        onContentRows: widget.onContentRows,
                      ),
                    ),
                  ),
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }

  MouseCursor _effectiveMouseCursor() {
    if (_mouseCursorHidden) return SystemMouseCursors.none;
    if (_links.highlighted != null) return SystemMouseCursors.click;
    if (_controller.mouseTracking != .none) return SystemMouseCursors.basic;
    return SystemMouseCursors.text;
  }

  void _handleFocusChange(bool focused) {
    if (focused &&
        widget.showKeyboard &&
        _controller.keyboardState != .disabled) {
      _controller.showKeyboard();
      _updateTextInputGeometry();
    }
  }

  KeyEventResult _handleKeyEvent(FocusNode node, KeyEvent event) {
    _updateTextInputGeometry();
    final result = _binding.handleKeyEvent(event);

    if (result == .handled || result == .skipRemainingHandlers) {
      _updateTextInputGeometry();
      _syncBlink();
      if (widget.mouseAutoHide == .onInput && !_mouseCursorHidden) {
        setState(() => _mouseCursorHidden = true);
      }
    }

    _syncHoveredLink();
    return result;
  }

  void _handleMouseExit(PointerExitEvent event) {
    final previous = _links.highlighted;
    _links.cancelHover();
    if (previous != null) setState(() {});
  }

  void _handleMouseHover(PointerHoverEvent event) {
    final previous = _links.highlighted;
    final dy = _scrollPaintOffsetY();
    final pos = dy == 0.0
        ? event.localPosition
        : Offset(event.localPosition.dx, event.localPosition.dy - dy);
    _links.handleHover(
      localPosition: pos,
      metrics: _metrics,
      virtualMods: _binding.virtualMods,
    );
    if (_mouseCursorHidden || _links.highlighted != previous) {
      setState(() => _mouseCursorHidden = false);
    }
  }

  void _syncHoveredLink() {
    final previous = _links.highlighted;
    _links.refreshHover(metrics: _metrics, virtualMods: _binding.virtualMods);
    if (_links.highlighted == previous) return;
    setState(() {});
  }

  Future<void> _handlePaste() async {
    final data = await Clipboard.getData(Clipboard.kTextPlain);
    if (data?.text == null || data!.text!.isEmpty) return;
    _controller.paste(data.text!);
  }

  void _handleResize(int cols, int rows) {
    _visibleCols = cols;
    _visibleRows = rows;
    _binding.handleResize(
      cols: cols,
      rows: rows,
      metrics: _metrics,
      padding: .zero,
      devicePixelRatio: _devicePixelRatio,
    );
    _syncLinkInteraction();
  }

  CellMetrics _measureMetrics({Uint8List? fontData}) {
    return measureCellMetrics(
      fontSize: _theme.fontSize,
      fontWeight: _theme.fontWeight,
      fontFamily: _theme.fontFamily,
      fontFamilyFallback: _theme.fontFamilyFallback,
      fontData: fontData ?? widget.fontData ?? _resolvedFontData,
      devicePixelRatio: _devicePixelRatio,
    );
  }

  void _onControllerChanged() {
    _links.invalidateContent();
    _syncLinkInteraction();
    if (_scrollController.activeScreen != _controller.activeScreen) {
      _resetAltScrollPace();
      if (_scrollController.hasClients) {
        // Posse: 换屏时滚动换算的基准对齐当前位置，不然第一次滑动按主屏幕的偏移算出一大串滚轮
        _lastAlternatePixels = _scrollController.position.pixels;
      }
    }
    _scrollController.activeScreen = _controller.activeScreen;
    _updateTextInputGeometry();
    setState(_syncBlink);
  }

  void _syncLinkInteraction() {
    final cwd = _controller.pwd;
    final context = LinkContext(
      terminal: _binding.terminal,
      rows: _visibleRows,
      cols: _visibleCols,
      cwd: cwd.isEmpty ? null : cwd,
    );

    _links.update(
      context: context,
      settings: widget.linkSettings,
      idleStyle: _theme.hyperlink.idle,
    );
  }

  void _onScrollChanged() {
    if (_binding.cursorBlinks != (_blinkTimer != null) || !_blinkVisible) {
      _syncBlink();
    }
    if (!_scrollController.hasClients) return;
    final cellHeight = _metrics.cellHeight;
    if (cellHeight <= 0) return;
    final pixels = _scrollController.position.pixels;
    final isAlternate = _controller.activeScreen == .alternate;
    final step = isAlternate && widget.alternateScrollStep > 0
        ? cellHeight * widget.alternateScrollStep
        : cellHeight;
    final delta = pixels - _lastAlternatePixels;
    final lines = (delta / step).truncate();
    if (lines == 0) return;
    _lastAlternatePixels += lines * step;
    if (isAlternate) {
      _queueAltScroll(lines, _scrollAnchor);
    }
    _links.invalidateContent();
    _syncLinkInteraction();
    _updateTextInputGeometry();
  }

  double _scrollPaintOffsetY() {
    final renderObject = _rendererKey.currentContext?.findRenderObject();
    if (renderObject is TerminalRenderBox && renderObject.attached) {
      return renderObject.scrollPaintOffsetY;
    }
    return 0.0;
  }

  void _queueAltScroll(int lines, Offset? anchor) {
    final maxPending = math.max(12, _visibleRows);
    if (!_altScrollInFlight) {
      final batch = lines.clamp(-maxPending, maxPending);
      _binding.handleScroll(batch, at: anchor);
      _altScrollInFlight = true;
      _altScrollPaceTimer?.cancel();
      _altScrollPaceTimer = Timer(_altScrollPaceTimeout, _releaseAltScrollPace);
      return;
    }
    // 方向反转时立刻丢弃旧方向残余，避免反向刹车拖尾。
    if (_pendingAltScrollLines != 0 &&
        _pendingAltScrollLines.sign != lines.sign) {
      _pendingAltScrollLines = lines.clamp(-maxPending, maxPending);
    } else {
      _pendingAltScrollLines = (_pendingAltScrollLines + lines).clamp(
        -maxPending,
        maxPending,
      );
    }
    _pendingAltAnchor = anchor;
  }

  void _onTerminalOutputForScrollPace() {
    if (!_altScrollInFlight) return;
    _releaseAltScrollPace();
  }

  void _releaseAltScrollPace() {
    _altScrollPaceTimer?.cancel();
    _altScrollPaceTimer = null;
    if (!mounted || _controller.activeScreen != .alternate) {
      _altScrollInFlight = false;
      _pendingAltScrollLines = 0;
      _pendingAltAnchor = null;
      return;
    }
    final pending = _pendingAltScrollLines;
    if (pending == 0) {
      _altScrollInFlight = false;
      _pendingAltAnchor = null;
      return;
    }
    final anchor = _pendingAltAnchor;
    _pendingAltScrollLines = 0;
    _pendingAltAnchor = null;
    _binding.handleScroll(pending, at: anchor);
    _altScrollPaceTimer = Timer(_altScrollPaceTimeout, _releaseAltScrollPace);
  }

  void _resetAltScrollPace() {
    _altScrollPaceTimer?.cancel();
    _altScrollPaceTimer = null;
    _altScrollInFlight = false;
    _pendingAltScrollLines = 0;
    _pendingAltAnchor = null;
  }

  void _updateTextInputGeometry() {
    final renderObject = _rendererKey.currentContext?.findRenderObject();
    if (renderObject is! TerminalRenderBox ||
        !renderObject.attached ||
        !renderObject.hasSize) {
      return;
    }

    _binding.updateTextInputGeometry(
      editableSize: renderObject.size,
      transform: renderObject.getTransformTo(null),
      caretRect: renderObject.textInputCaretRect,
      composingRect: renderObject.textInputComposingRect,
    );
  }

  /// Asynchronously resolves font data and recomputes metrics when found.
  Future<void> _resolveFontData(String fontFamily) async {
    if (!mounted || _theme.fontFamily != fontFamily) return;
    final data = await FontDataResolver.resolve(fontFamily);
    if (data == null) return;

    _resolvedFontData = data;
    _metrics = _measureMetrics(fontData: data);
    _links.cancel();
    setState(() {});
  }

  void _syncBlink() {
    _blinkTimer?.cancel();
    _blinkTimer = null;
    if (_binding.cursorBlinks) {
      _blinkTimer = Timer.periodic(_theme.cursor.blinkInterval, (_) {
        if (mounted) setState(() => _blinkVisible = !_blinkVisible);
      });
    }
    if (!_blinkVisible) setState(() => _blinkVisible = true);
  }

  static TerminalViewBinding _asBinding(TerminalController controller) {
    assert(
      controller is TerminalViewBinding,
      'TerminalController must implement TerminalViewBinding. '
      'Use the TerminalController() factory constructor.',
    );
    return controller as TerminalViewBinding;
  }
}
