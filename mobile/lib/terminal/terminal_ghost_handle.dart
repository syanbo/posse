import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../app_state.dart';
import '../files/files.dart';
import '../git/branches.dart';
import '../git/git.dart';
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import '../workspace/models.dart';
import 'terminal_micro_ux.dart';

/// 按 [hintId] 解析弧环按键的本地化短提示。
String radialHintLabel(AppLocalizations l, String hintId) {
  return switch (hintId) {
    'tasks' => l.terminalRadialTasks,
    'expand' => l.terminalRadialExpand,
    'sendNow' => l.terminalRadialSendNow,
    'mode' => l.terminalRadialMode,
    'interrupt' => l.terminalRadialInterrupt,
    'search' => l.terminalRadialSearch,
    'rewind' => l.terminalRadialRewind,
    'transcript' => l.terminalRadialTranscript,
    'plan' => l.terminalRadialPlan,
    'prevOption' => l.terminalRadialPrevOption,
    'nextOption' => l.terminalRadialNextOption,
    'answer' => l.terminalRadialAnswer,
    'subagent' => l.terminalRadialSubagent,
    'prompt' => l.terminalRadialPrompt,
    'clear' => l.terminalRadialClear,
    'commands' => l.terminalRadialCommands,
    'timeline' => l.terminalRadialTimeline,
    'model' => l.terminalRadialModel,
    'sessions' => l.terminalRadialSessions,
    'complete' => l.terminalRadialComplete,
    'lineStart' => l.terminalRadialLineStart,
    'lineEnd' => l.terminalRadialLineEnd,
    'eof' => l.terminalRadialEof,
    _ => hintId,
  };
}

/// 单帧像素小蜜蜂扑翼姿态（相对静止态的增量参数）。
class BeeFlapPose {
  const BeeFlapPose({
    required this.frontScaleX,
    required this.frontScaleY,
    required this.frontAngle,
    required this.backScaleX,
    required this.backScaleY,
    required this.backAngle,
    required this.bodyOffsetY,
  });

  static const rest = BeeFlapPose(
    frontScaleX: 1.0,
    frontScaleY: 1.0,
    frontAngle: 0.0,
    backScaleX: 1.0,
    backScaleY: 1.0,
    backAngle: 0.0,
    bodyOffsetY: 0.0,
  );

  final double frontScaleX;
  final double frontScaleY;
  final double frontAngle;
  final double backScaleX;
  final double backScaleY;
  final double backAngle;
  final double bodyOffsetY;
}

/// 按归一化进度 [progress]（0..1）计算像素小蜜蜂在亮起前段的翅膀扑翼姿态：
/// - 前 10% 快速起振，中段全幅扑动，尾段 40% 平滑衰减收翅；
/// - 两片翅膀绕各自翼根做对称开合缩放与摆角，后翼略微滞后形成错相立体感；
/// - 起止点（0 与 1）精确归零，回到与静止像素图一致的原位。
BeeFlapPose evaluateBeeFlapPose(double progress) {
  final t = progress.clamp(0.0, 1.0);
  if (t <= 0.0 || t >= 1.0) return BeeFlapPose.rest;

  final double env;
  if (t < 0.10) {
    env = Curves.easeOut.transform(t / 0.10);
  } else if (t <= 0.60) {
    env = 1.0;
  } else {
    env = 1.0 - Curves.easeInOut.transform((t - 0.60) / 0.40);
  }

  const cycles = 5.0;
  const backPhaseLag = 0.42;
  final phase = t * cycles * 2 * math.pi;
  final frontWave = env * math.sin(phase);
  final backWave = env * math.sin(phase - backPhaseLag);

  final frontScaleY = frontWave >= 0
      ? 1.0 + 0.26 * frontWave
      : 1.0 + 0.68 * frontWave;
  final backScaleY = backWave >= 0
      ? 1.0 + 0.26 * backWave
      : 1.0 + 0.68 * backWave;

  return BeeFlapPose(
    frontScaleX: 1.0 - 0.07 * frontWave,
    frontScaleY: frontScaleY,
    frontAngle: frontWave >= 0 ? 0.12 * frontWave : 0.20 * frontWave,
    backScaleX: 1.0 - 0.07 * backWave,
    backScaleY: backScaleY,
    backAngle: backWave >= 0 ? -0.12 * backWave : -0.24 * backWave,
    // 下压产生轻微升力反作用，整段扑翼间身体微幅悬停浮起后平落回原位。
    bodyOffsetY: -1.2 * env + 0.45 * frontWave,
  );
}

/// 终端右侧「小幽灵」双模单手手柄：
/// - 静止 3 秒后自动淡隐，交互或外部 [wakeSignal] 触发时立刻唤醒并在亮起前段播放翅膀扑翼动画；
/// - 短按：在手柄上方展开 Posse 专属 5 项纵向快捷轨（切换会话 / 桌面小窗[长按直进全屏] / 发图文件 / 看图 / Git 改动）；
/// - 按住（≥300ms）或按住向左滑出：在全屏 Overlay 展开 7 键上下文弧环，滑回中心安全区松手取消。
class TerminalGhostHandle extends StatefulWidget {
  const TerminalGhostHandle({
    super.key,
    required this.agent,
    required this.showMedia,
    required this.canAttach,
    required this.bottomOffset,
    required this.rightOffset,
    required this.onSwitchSession,
    this.onDeskPip,
    this.onDeskFullscreen,
    this.pipActive = false,
    required this.onAttach,
    required this.onMedia,
    required this.onGit,
    required this.onRadialKey,
    this.onRailOpening,
    this.wakeSignal,
  });

  final String? agent;
  final bool showMedia;
  final bool canAttach;
  final double bottomOffset;
  final double rightOffset;
  final VoidCallback onSwitchSession;

  /// 轻点开/关桌面小窗；为空时条目保持原位并置灰。
  final VoidCallback? onDeskPip;

  /// 长按桌面小窗项时直接全屏打开桌面。
  final VoidCallback? onDeskFullscreen;
  final bool pipActive;
  final VoidCallback? onAttach;
  final VoidCallback onMedia;
  final VoidCallback onGit;
  final ValueChanged<RadialShortcutKey> onRadialKey;

  /// 短按展开 5 项专属轨前回调（用于收起软键盘，避免小屏/横屏下菜单被裁切）。
  final VoidCallback? onRailOpening;
  final Listenable? wakeSignal;

  static const handleSize = 40.0;
  static const holdDelay = Duration(milliseconds: 300);
  static const idleDelay = Duration(seconds: 3);

  /// 亮起前段的翅膀扑翼时长（占 3 秒亮起窗口的前段，收翅后安静悬停直至淡隐）。
  static const flapDuration = Duration(milliseconds: 900);

  @override
  State<TerminalGhostHandle> createState() => _TerminalGhostHandleState();
}

class _TerminalGhostHandleState extends State<TerminalGhostHandle>
    with SingleTickerProviderStateMixin {
  final _anchorKey = GlobalKey();
  late final AnimationController _flapController = AnimationController(
    vsync: this,
    duration: TerminalGhostHandle.flapDuration,
  );
  Timer? _idleTimer;
  Timer? _holdTimer;
  var _didInitialFlap = false;
  var _dimmed = false;
  var _railOpen = false;
  var _radialOpen = false;
  var _hoveredIdx = -1;
  var _everLeftCancel = false;
  int? _activePointer;
  DateTime? _downAt;
  Offset _downGlobal = Offset.zero;
  Offset _ringCenter = Offset.zero;
  OverlayEntry? _radialOverlay;

  List<RadialShortcutKey> get _radialKeys =>
      radialShortcutsForAgent(widget.agent);

  bool get _canFlap =>
      mounted &&
      !reduceMotionOf(context) &&
      TickerMode.valuesOf(context).enabled;

  @override
  void initState() {
    super.initState();
    widget.wakeSignal?.addListener(_wake);
    _armIdle();
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (!_canFlap) {
      _stopFlap();
      _didInitialFlap = true;
      return;
    }
    if (!_didInitialFlap) {
      _didInitialFlap = true;
      _scheduleInitialFlap();
    }
  }

  void _scheduleInitialFlap({bool allowOffstageDefer = true}) {
    if (!mounted) return;
    final route = ModalRoute.of(context);
    if (allowOffstageDefer && route != null && route.offstage) {
      // HeroController 在推入首帧会把目标路由临时置 offstage 并将 animation 代理为 completed；
      // 延到本帧 post-frame 回调（晚于 HeroController 恢复 onstage）再读取真实转场状态。
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted) _scheduleInitialFlap(allowOffstageDefer: false);
      });
      return;
    }
    final routeAnim = route?.animation;
    if (routeAnim != null && routeAnim.status == AnimationStatus.forward) {
      // 推入转场完成后再开播，避免滑入途中消耗前几拍。
      unawaited(
        routeSettled(context).then((_) {
          if (!mounted || routeAnim.status != AnimationStatus.completed) return;
          _startFlap();
          _armIdle();
        }),
      );
      return;
    }
    _startFlap();
  }

  @override
  void didUpdateWidget(TerminalGhostHandle old) {
    super.didUpdateWidget(old);
    if (old.wakeSignal != widget.wakeSignal) {
      old.wakeSignal?.removeListener(_wake);
      widget.wakeSignal?.addListener(_wake);
    }
  }

  @override
  void dispose() {
    widget.wakeSignal?.removeListener(_wake);
    _idleTimer?.cancel();
    _holdTimer?.cancel();
    _flapController.dispose();
    _removeRadialOverlay();
    super.dispose();
  }

  void _startFlap() {
    if (!_canFlap || _dimmed || _railOpen || _radialOpen) return;
    _flapController.forward(from: 0);
  }

  void _stopFlap() {
    if (!_flapController.isAnimating &&
        (_flapController.value == 0 || _flapController.value == 1)) {
      return;
    }
    _flapController.stop();
    _flapController.value = 0;
  }

  void _armIdle() {
    _idleTimer?.cancel();
    if (_railOpen || _radialOpen) return;
    _idleTimer = Timer(TerminalGhostHandle.idleDelay, () {
      if (mounted && !_railOpen && !_radialOpen && !_dimmed) {
        _stopFlap();
        setState(() => _dimmed = true);
      }
    });
  }

  void _wake() {
    if (!mounted) return;
    final wasDimmed = _dimmed;
    if (wasDimmed) {
      setState(() => _dimmed = false);
      if (!_railOpen && !_radialOpen) _startFlap();
    }
    _armIdle();
  }

  void _closeRail() {
    if (!_railOpen) return;
    setState(() => _railOpen = false);
    _startFlap();
    _armIdle();
  }

  Offset _resolveClampedRingCenter(Offset fallback) {
    final box = _anchorKey.currentContext?.findRenderObject();
    final raw = (box is RenderBox && box.hasSize)
        ? box.localToGlobal(box.size.center(Offset.zero))
        : fallback;
    final screen = MediaQuery.sizeOf(context);
    final safe = MediaQuery.paddingOf(context);
    final minY =
        safe.top + radialRingRadius + _RadialRingOverlay.nodeHeight * 0.6 + 8.0;
    // 底部预留单行底栏高度，确保最下方键帽不压到草稿栏或安全区。
    final maxY =
        screen.height -
        safe.bottom -
        radialRingRadius -
        _RadialRingOverlay.nodeHeight * 0.6 -
        64.0;
    final minX = radialRingRadius + _RadialRingOverlay.nodeWidth * 0.6;
    final maxX = math.max(minX, screen.width - 48.0);
    return Offset(
      raw.dx.clamp(minX, maxX),
      maxY > minY ? raw.dy.clamp(minY, maxY) : raw.dy,
    );
  }

  void _openRadial(Offset pointerGlobal) {
    if (!mounted || _radialOpen) return;
    _holdTimer?.cancel();
    _idleTimer?.cancel();
    _stopFlap();
    // 绘制中心与命中计算共用同一个 clamp 后的 _ringCenter，确保手指所指即高亮与松手所发按键。
    _ringCenter = _resolveClampedRingCenter(pointerGlobal);
    final keys = _radialKeys;
    _hoveredIdx = hitTestRadialRing(
      delta: pointerGlobal - _ringCenter,
      count: keys.length,
      onRightEdge: true,
    );
    _everLeftCancel = _hoveredIdx >= 0;
    HapticFeedback.mediumImpact();
    setState(() {
      _dimmed = false;
      _railOpen = false;
      _radialOpen = true;
    });
    _insertRadialOverlay();
  }

  void _insertRadialOverlay() {
    _removeRadialOverlay();
    final overlay = Overlay.maybeOf(context);
    if (overlay == null) return;
    _radialOverlay = OverlayEntry(
      builder: (ctx) => _RadialRingOverlay(
        center: _ringCenter,
        keys: _radialKeys,
        hoveredIndex: _hoveredIdx,
      ),
    );
    overlay.insert(_radialOverlay!);
  }

  void _removeRadialOverlay() {
    final entry = _radialOverlay;
    _radialOverlay = null;
    entry?.remove();
    entry?.dispose();
  }

  void _toggleRail() {
    HapticFeedback.selectionClick();
    final next = !_railOpen;
    if (next) {
      widget.onRailOpening?.call();
      _stopFlap();
    }
    setState(() {
      _dimmed = false;
      _railOpen = next;
    });
    if (!next) {
      _startFlap();
      _armIdle();
    }
  }

  void _onPointerDown(PointerDownEvent e) {
    if (_activePointer != null) return;
    _activePointer = e.pointer;
    _downGlobal = e.position;
    _downAt = DateTime.now();
    _everLeftCancel = false;
    _wake();
    _holdTimer?.cancel();
    _holdTimer = Timer(TerminalGhostHandle.holdDelay, () {
      if (mounted && _activePointer == e.pointer && !_radialOpen) {
        _openRadial(_downGlobal);
      }
    });
  }

  void _onPointerMove(PointerMoveEvent e) {
    if (e.pointer != _activePointer) return;
    final moved = e.position - _downGlobal;
    if (!_radialOpen) {
      // Android 全面屏边缘左滑容易与系统返回手势竞争，要求先长按达标再展开；iOS 支持顺手左滑速开。
      final isAndroid = Theme.of(context).platform == TargetPlatform.android;
      if (!isAndroid && (moved.dx < -14 || moved.distance > 18)) {
        _openRadial(e.position);
      }
      return;
    }
    final next = hitTestRadialRing(
      delta: e.position - _ringCenter,
      count: _radialKeys.length,
      onRightEdge: true,
    );
    if (next >= 0) _everLeftCancel = true;
    if (next != _hoveredIdx) {
      _hoveredIdx = next;
      HapticFeedback.selectionClick();
      _radialOverlay?.markNeedsBuild();
    }
  }

  void _onPointerUp(PointerUpEvent e) {
    if (e.pointer != _activePointer) return;
    _activePointer = null;
    _holdTimer?.cancel();
    final elapsed = _downAt == null
        ? Duration.zero
        : DateTime.now().difference(_downAt!);
    _downAt = null;
    if (_radialOpen) {
      final idx = _hoveredIdx;
      final everLeft = _everLeftCancel;
      final keys = _radialKeys;
      _removeRadialOverlay();
      setState(() {
        _radialOpen = false;
        _hoveredIdx = -1;
      });
      if (idx >= 0 && idx < keys.length) {
        _startFlap();
        _armIdle();
        HapticFeedback.mediumImpact();
        widget.onRadialKey(keys[idx]);
      } else if (!everLeft && elapsed.inMilliseconds < 380) {
        // 刚刚越过阈值但手指从未离开圆心，仍按短按处理展开快捷轨，避免真机轻点失灵。
        _toggleRail();
      } else {
        _startFlap();
        _armIdle();
      }
      return;
    }
    if ((e.position - _downGlobal).distance <= 14) {
      _toggleRail();
    }
  }

  void _onPointerCancel(PointerCancelEvent e) {
    if (e.pointer != _activePointer) return;
    _activePointer = null;
    _holdTimer?.cancel();
    if (_radialOpen) {
      _removeRadialOverlay();
      setState(() {
        _radialOpen = false;
        _hoveredIdx = -1;
      });
      _startFlap();
    }
    _armIdle();
  }

  void _runAction(VoidCallback? action) {
    _closeRail();
    action?.call();
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final reduced = reduceMotionOf(context);
    final fadeDuration = reduced
        ? Duration.zero
        : const Duration(milliseconds: 220);

    return LayoutBuilder(
      builder: (context, constraints) {
        final maxRailHeight = math.max(
          0.0,
          constraints.maxHeight -
              widget.bottomOffset -
              TerminalGhostHandle.handleSize -
              20.0,
        );
        return Stack(
          fit: StackFit.expand,
          children: [
            if (_railOpen)
              Positioned.fill(
                key: const ValueKey('terminal-ghost-scrim-slot'),
                child: GestureDetector(
                  key: const Key('terminal-ghost-scrim'),
                  behavior: HitTestBehavior.opaque,
                  onTap: _closeRail,
                  child: ColoredBox(color: c.band.withValues(alpha: 0.42)),
                ),
              ),
            Positioned(
              key: const ValueKey('terminal-ghost-anchor-slot'),
              right: widget.rightOffset,
              bottom: widget.bottomOffset,
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.end,
                children: [
                  if (_railOpen) ...[
                    TweenAnimationBuilder<double>(
                      tween: Tween(begin: 0.0, end: 1.0),
                      duration: reduced
                          ? Duration.zero
                          : const Duration(milliseconds: 150),
                      curve: Curves.easeOutCubic,
                      builder: (context, t, child) => Opacity(
                        opacity: t,
                        child: Transform.translate(
                          offset: Offset(0, 8 * (1 - t)),
                          child: child,
                        ),
                      ),
                      child: ConstrainedBox(
                        constraints: BoxConstraints(maxHeight: maxRailHeight),
                        child: SingleChildScrollView(
                          reverse: true,
                          child: Column(
                            mainAxisSize: MainAxisSize.min,
                            crossAxisAlignment: CrossAxisAlignment.end,
                            children: [
                              _GhostRailItem(
                                key: const Key('terminal-ghost-git'),
                                icon: Reicons.branch,
                                label: l.terminalGhostGit,
                                onTap: () => _runAction(widget.onGit),
                              ),
                              const SizedBox(height: 8),
                              if (widget.showMedia) ...[
                                _GhostRailItem(
                                  key: const Key('terminal-ghost-media'),
                                  icon: Reicons.photoLibrary,
                                  label: l.terminalGhostMedia,
                                  onTap: () => _runAction(widget.onMedia),
                                ),
                                const SizedBox(height: 8),
                              ],
                              _GhostRailItem(
                                key: const Key('terminal-ghost-attach'),
                                icon: Reicons.attach,
                                label: l.terminalGhostAttach,
                                enabled:
                                    widget.canAttach && widget.onAttach != null,
                                onTap:
                                    widget.canAttach && widget.onAttach != null
                                    ? () => _runAction(widget.onAttach)
                                    : null,
                              ),
                              const SizedBox(height: 8),
                              _GhostRailItem(
                                key: const Key('terminal-ghost-desk-pip'),
                                icon: Reicons.window,
                                label: widget.pipActive
                                    ? l.terminalGhostDeskPipActive
                                    : l.terminalGhostDeskPip,
                                enabled: widget.onDeskPip != null,
                                highlighted: widget.pipActive,
                                onTap: widget.onDeskPip != null
                                    ? () => _runAction(widget.onDeskPip)
                                    : null,
                                onLongPress: widget.onDeskFullscreen != null
                                    ? () {
                                        HapticFeedback.mediumImpact();
                                        _runAction(widget.onDeskFullscreen);
                                      }
                                    : null,
                              ),
                              const SizedBox(height: 8),
                              _GhostRailItem(
                                key: const Key('terminal-ghost-sessions'),
                                icon: Reicons.swapHorizontal,
                                label: l.terminalGhostSessions,
                                onTap: () => _runAction(widget.onSwitchSession),
                              ),
                            ],
                          ),
                        ),
                      ),
                    ),
                    const SizedBox(height: 10),
                  ],
                  AnimatedOpacity(
                    duration: fadeDuration,
                    // 弧环展开时隐去底层手柄，仅保留弧环圆心「滑回取消」按钮，避免上下出现双圆叠加。
                    opacity: _radialOpen
                        ? 0.0
                        : (_railOpen || !_dimmed)
                        ? 1.0
                        : 0.34,
                    child: Semantics(
                      button: true,
                      label: l.terminalGhostTooltip,
                      onTap: _toggleRail,
                      child: Listener(
                        key: const Key('terminal-ghost-handle'),
                        behavior: HitTestBehavior.opaque,
                        onPointerDown: _onPointerDown,
                        onPointerMove: _onPointerMove,
                        onPointerUp: _onPointerUp,
                        onPointerCancel: _onPointerCancel,
                        child: Container(
                          key: _anchorKey,
                          width: TerminalGhostHandle.handleSize,
                          height: TerminalGhostHandle.handleSize,
                          // 收起态去掉外层圆形底框让像素小蜜蜂自由悬浮；仅铺无边界径向柔影，防止与底层终端文字粘连。
                          decoration: BoxDecoration(
                            gradient: RadialGradient(
                              colors: [c.shadow, c.shadow.withValues(alpha: 0)],
                              stops: const [0.22, 1.0],
                            ),
                          ),
                          alignment: Alignment.center,
                          child: AnimatedSwitcher(
                            duration: reduced
                                ? Duration.zero
                                : const Duration(milliseconds: 140),
                            transitionBuilder: (child, anim) => FadeTransition(
                              opacity: anim,
                              child: ScaleTransition(
                                scale: Tween<double>(
                                  begin: 0.84,
                                  end: 1.0,
                                ).animate(anim),
                                child: child,
                              ),
                            ),
                            child: _railOpen
                                ? const ReiconView(
                                    Reicons.hexClose,
                                    key: ValueKey('terminal-ghost-close'),
                                    size: Ic.hero,
                                  )
                                : _PixelBeeGlyph(
                                    key: const ValueKey('terminal-ghost-bee'),
                                    size: Ic.hero,
                                    flap: _flapController,
                                  ),
                          ),
                        ),
                      ),
                    ),
                  ),
                ],
              ),
            ),
          ],
        );
      },
    );
  }
}

/// 像素小蜜蜂三层组合视图（后翼、前翼、身体）：
/// 静止态与 [Reicons.pixelBee] 像素对齐；[flap] 推进时只更新 GPU 侧两翼矩阵与轻微悬停位移，
/// 不重建底层 SVG 且用 RepaintBoundary 隔离重绘范围。
class _PixelBeeGlyph extends StatelessWidget {
  const _PixelBeeGlyph({super.key, required this.size, required this.flap});

  final double size;
  final Animation<double> flap;

  // 基于 18×18 viewBox 换算的翼根锚点：前翼 (7.5, 7.0)、后翼 (11.8, 7.2)。
  static const _frontWingPivot = Alignment(-1.5 / 9.0, -2.0 / 9.0);
  static const _backWingPivot = Alignment(2.8 / 9.0, -1.8 / 9.0);

  // 默认尺寸直接复用编译期常量节点，父组件重建时 O(1) 跳过三棵 SVG 子树 diff。
  static const _heroBackWing = ReiconView(
    Reicons.pixelBeeBackWing,
    size: Ic.hero,
  );
  static const _heroFrontWing = ReiconView(
    Reicons.pixelBeeFrontWing,
    size: Ic.hero,
  );
  static const _heroBody = ReiconView(Reicons.pixelBeeBody, size: Ic.hero);
  static final _identity = Matrix4.identity();

  @override
  Widget build(BuildContext context) {
    final backWing = size == Ic.hero
        ? _heroBackWing
        : ReiconView(Reicons.pixelBeeBackWing, size: size);
    final frontWing = size == Ic.hero
        ? _heroFrontWing
        : ReiconView(Reicons.pixelBeeFrontWing, size: size);
    final body = size == Ic.hero
        ? _heroBody
        : ReiconView(Reicons.pixelBeeBody, size: size);
    final scale = size / Ic.hero;
    return RepaintBoundary(
      child: SizedBox.square(
        dimension: size,
        child: AnimatedBuilder(
          animation: flap,
          builder: (context, _) {
            final pose = evaluateBeeFlapPose(flap.value);
            final resting = identical(pose, BeeFlapPose.rest);
            return Transform.translate(
              key: const Key('terminal-ghost-bee-body'),
              offset: resting
                  ? Offset.zero
                  : Offset(0, pose.bodyOffsetY * scale),
              child: Stack(
                fit: StackFit.expand,
                clipBehavior: Clip.none,
                children: [
                  Transform(
                    key: const Key('terminal-ghost-bee-back-wing'),
                    alignment: _backWingPivot,
                    transform: resting
                        ? _identity
                        : (Matrix4.identity()
                            ..rotateZ(pose.backAngle)
                            ..scaleByDouble(
                              pose.backScaleX,
                              pose.backScaleY,
                              1,
                              1,
                            )),
                    child: backWing,
                  ),
                  Transform(
                    key: const Key('terminal-ghost-bee-front-wing'),
                    alignment: _frontWingPivot,
                    transform: resting
                        ? _identity
                        : (Matrix4.identity()
                            ..rotateZ(pose.frontAngle)
                            ..scaleByDouble(
                              pose.frontScaleX,
                              pose.frontScaleY,
                              1,
                              1,
                            )),
                    child: frontWing,
                  ),
                  body,
                ],
              ),
            );
          },
        ),
      ),
    );
  }
}

class _GhostRailItem extends StatelessWidget {
  const _GhostRailItem({
    super.key,
    required this.icon,
    required this.label,
    required this.onTap,
    this.onLongPress,
    this.enabled = true,
    this.highlighted = false,
  });

  final ReiconData icon;
  final String label;
  final VoidCallback? onTap;
  final VoidCallback? onLongPress;
  final bool enabled;
  final bool highlighted;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final active = enabled && highlighted;
    final fg = !enabled
        ? c.faint
        : active
        ? c.accent
        : c.text;
    final bg = active ? c.tint : c.raised;
    return Opacity(
      opacity: enabled ? 1.0 : 0.5,
      child: GestureDetector(
        behavior: HitTestBehavior.opaque,
        onTap: onTap,
        onLongPress: onLongPress,
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            Material(
              color: bg,
              borderRadius: BorderRadius.circular(Rd.button),
              elevation: 3,
              shadowColor: c.shadow,
              child: InkWell(
                borderRadius: BorderRadius.circular(Rd.button),
                onTap: onTap,
                onLongPress: onLongPress,
                child: Padding(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 10,
                    vertical: 6,
                  ),
                  child: Text(
                    label,
                    style: TextStyle(
                      fontSize: Fs.small,
                      fontWeight: Fw.medium,
                      color: fg,
                    ),
                  ),
                ),
              ),
            ),
            const SizedBox(width: 8),
            Material(
              color: bg,
              shape: const CircleBorder(),
              elevation: 3,
              shadowColor: c.shadow,
              child: InkWell(
                customBorder: const CircleBorder(),
                onTap: onTap,
                onLongPress: onLongPress,
                child: SizedBox(
                  width: TerminalGhostHandle.handleSize,
                  height: TerminalGhostHandle.handleSize,
                  child: Center(
                    child: ReiconView(icon, size: Ic.small, color: fg),
                  ),
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// 7 键上下文弧环 Overlay：跟随按住位置展开，滑回圆心安全区自动提示取消。
class _RadialRingOverlay extends StatelessWidget {
  const _RadialRingOverlay({
    required this.center,
    required this.keys,
    required this.hoveredIndex,
  });

  final Offset center;
  final List<RadialShortcutKey> keys;
  final int hoveredIndex;

  static const nodeWidth = 58.0;
  static const nodeHeight = 40.0;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final cancelActive = hoveredIndex < 0;
    final activeOffset = (hoveredIndex >= 0 && hoveredIndex < keys.length)
        ? radialKeyOffset(
            index: hoveredIndex,
            count: keys.length,
            onRightEdge: true,
          )
        : null;
    final activeColor =
        (hoveredIndex >= 0 &&
            hoveredIndex < keys.length &&
            keys[hoveredIndex].hintId == 'interrupt')
        ? c.danger
        : c.accent;

    return IgnorePointer(
      child: Material(
        key: const Key('terminal-radial-overlay'),
        color: c.band.withValues(alpha: 0.48),
        child: Stack(
          clipBehavior: Clip.none,
          children: [
            Positioned.fill(
              child: CustomPaint(
                painter: _RadialTrackPainter(
                  center: center,
                  trackColor: c.line.withValues(alpha: 0.65),
                  beamColor: activeColor.withValues(alpha: 0.55),
                  activeOffset: activeOffset,
                ),
              ),
            ),
            // 中心防误触取消区
            Positioned(
              left: center.dx - radialCancelRadius,
              top: center.dy - radialCancelRadius,
              child: Container(
                width: radialCancelRadius * 2,
                height: radialCancelRadius * 2,
                decoration: BoxDecoration(
                  color: cancelActive
                      ? c.raised
                      : c.raised.withValues(alpha: 0.92),
                  shape: BoxShape.circle,
                  boxShadow: [
                    BoxShadow(
                      color: c.shadow,
                      blurRadius: 12,
                      offset: const Offset(0, 2),
                    ),
                  ],
                ),
                alignment: Alignment.center,
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    ReiconView(
                      Reicons.close,
                      size: Ic.inline,
                      color: cancelActive ? c.accent : c.muted,
                    ),
                    const SizedBox(height: 2),
                    Text(
                      l.terminalRadialCancel,
                      textAlign: TextAlign.center,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        fontSize: Fs.tiny,
                        fontWeight: Fw.medium,
                        color: cancelActive ? c.accent : c.muted,
                      ),
                    ),
                  ],
                ),
              ),
            ),
            // 7 键弧环扇区节点
            for (var i = 0; i < keys.length; i++)
              _buildNode(context, c, l, center, i),
          ],
        ),
      ),
    );
  }

  Widget _buildNode(
    BuildContext context,
    PosseColors c,
    AppLocalizations l,
    Offset center,
    int index,
  ) {
    final item = keys[index];
    final offset = radialKeyOffset(
      index: index,
      count: keys.length,
      onRightEdge: true,
    );
    final active = hoveredIndex == index;
    final isDanger = item.hintId == 'interrupt';
    final accent = isDanger ? c.danger : c.accent;
    // 无边框设计：普通键用 c.raised，中轴地标（⇧Tab / ^C）靠柔和底色 tint 区分，悬停时翻转为纯强调底。
    final bg = active ? accent : c.raised;
    final wash = active
        ? Colors.transparent
        : item.isPrimaryAxis
        ? c.soft(accent)
        : Colors.transparent;
    final fg = active
        ? Colors.white
        : item.isPrimaryAxis
        ? accent
        : c.text;
    final hintColor = active ? Colors.white : c.muted;

    final left = center.dx + offset.dx - nodeWidth / 2;
    final top = center.dy + offset.dy - nodeHeight / 2;
    final reduced = reduceMotionOf(context);

    return Positioned(
      left: left,
      top: top,
      child: AnimatedScale(
        scale: active ? 1.12 : 1.0,
        duration: reduced ? Duration.zero : const Duration(milliseconds: 90),
        curve: Curves.easeOutCubic,
        child: Container(
          key: Key('terminal-radial-key-$index'),
          width: nodeWidth,
          height: nodeHeight,
          clipBehavior: Clip.antiAlias,
          decoration: BoxDecoration(
            color: bg,
            borderRadius: BorderRadius.circular(Rd.button),
            boxShadow: [
              BoxShadow(
                color: c.shadow,
                blurRadius: active ? 12 : 6,
                offset: const Offset(0, 2),
              ),
            ],
          ),
          child: ColoredBox(
            color: wash,
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 2),
              child: Column(
                mainAxisAlignment: MainAxisAlignment.center,
                children: [
                  Text(
                    item.keyLabel,
                    maxLines: 1,
                    style: mono(
                      Fs.small,
                      color: fg,
                    ).copyWith(fontWeight: Fw.bold),
                  ),
                  Text(
                    radialHintLabel(l, item.hintId),
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(fontSize: Fs.tiny, color: hintColor),
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }
}

/// 弧环轨道与指向当前高亮键的细引导线，强化 7 键的整体感与瞄准反馈。
class _RadialTrackPainter extends CustomPainter {
  const _RadialTrackPainter({
    required this.center,
    required this.trackColor,
    required this.beamColor,
    required this.activeOffset,
  });

  final Offset center;
  final Color trackColor;
  final Color beamColor;
  final Offset? activeOffset;

  @override
  void paint(Canvas canvas, Size size) {
    final trackPaint = Paint()
      ..color = trackColor
      ..style = PaintingStyle.stroke
      ..strokeWidth = 1.25;
    final rect = Rect.fromCircle(center: center, radius: radialRingRadius);
    const startAngle = 96.0 * math.pi / 180.0;
    const sweepAngle = 168.0 * math.pi / 180.0;
    canvas.drawArc(rect, startAngle, sweepAngle, false, trackPaint);

    if (activeOffset case final target?) {
      final len = target.distance;
      if (len > radialCancelRadius + 6) {
        final dir = target / len;
        final p1 = center + dir * (radialCancelRadius + 2);
        final p2 = center + dir * math.max(radialCancelRadius + 4, len - 28);
        final beamPaint = Paint()
          ..color = beamColor
          ..style = PaintingStyle.stroke
          ..strokeWidth = 1.5
          ..strokeCap = StrokeCap.round;
        canvas.drawLine(p1, p2, beamPaint);
      }
    }
  }

  @override
  bool shouldRepaint(_RadialTrackPainter old) =>
      old.center != center ||
      old.trackColor != trackColor ||
      old.beamColor != beamColor ||
      old.activeOffset != activeOffset;
}

/// 活跃会话快速切换底部面板：跨工作区列出所有运行中会话，一点原地切换终端。
String _worktreeTitle(WorktreeRow row, AppLocalizations l) {
  if (row.isChat) return l.homeDrafts;
  if (row.repo.isEmpty || row.name == row.repo) return row.name;
  return '${row.repo} / ${row.name}';
}

Future<void> showTerminalSessionSwitcherSheet(
  BuildContext context, {
  required PosseAppModel model,
  required SessionTab current,
  required ValueChanged<SessionTab> onSelect,
}) async {
  final c = PosseColors.of(context);
  final l = context.l10n;
  final items = <(WorktreeRow, SessionTab)>[];
  for (final wt in model.worktrees) {
    final tabs = model.tabs[wt.id] ?? const <SessionTab>[];
    for (final t in tabs) {
      // 仅列出仍在运行的活跃会话，过滤休眠（parked）及已断开失联（lost）的旧终端。
      if (t.parked || t.shown == AgentState.lost) continue;
      items.add((wt, t));
    }
  }
  final hasOtherSessions = items.any(
    (e) => e.$2.terminalId != current.terminalId,
  );
  await showModalBottomSheet<void>(
    context: context,
    showDragHandle: true,
    isScrollControlled: true,
    useSafeArea: true,
    constraints: BoxConstraints(
      minWidth: double.infinity,
      maxHeight: MediaQuery.sizeOf(context).height * 0.7,
    ),
    builder: (sheetCtx) {
      final pad = MediaQuery.paddingOf(sheetCtx);
      return Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Padding(
            padding: EdgeInsets.fromLTRB(pad.left + 16, 0, pad.right + 16, 12),
            child: Text(
              l.terminalGhostSessions,
              style: TextStyle(
                fontSize: Fs.title,
                fontWeight: Fw.bold,
                color: c.text,
              ),
            ),
          ),
          if (!hasOtherSessions)
            Padding(
              padding: EdgeInsets.fromLTRB(
                pad.left + 16,
                20,
                pad.right + 16,
                pad.bottom + 20,
              ),
              child: Center(
                child: Text(
                  l.terminalGhostSessionsEmpty,
                  style: TextStyle(fontSize: Fs.body, color: c.muted),
                ),
              ),
            )
          else
            Flexible(
              child: ListView.separated(
                key: const Key('terminal-session-switcher-list'),
                shrinkWrap: true,
                // 列表内容直接延伸至底部安全区，末尾留出 pad.bottom + 16 避让 Home Indicator
                padding: EdgeInsets.fromLTRB(
                  pad.left + 16,
                  0,
                  pad.right + 16,
                  pad.bottom + 16,
                ),
                itemCount: items.length,
                separatorBuilder: (_, _) => const SizedBox(height: 6),
                itemBuilder: (context, i) {
                  final (wt, tab) = items[i];
                  final isCurrent = tab.terminalId == current.terminalId;
                  final title = cleanTitle(tab.title).isEmpty
                      ? (tab.agent ?? l.sessionTerminal)
                      : cleanTitle(tab.title);
                  final subtitle = _worktreeTitle(wt, l);
                  return Material(
                    color: isCurrent ? c.tint : c.fill,
                    borderRadius: BorderRadius.circular(Rd.card),
                    clipBehavior: Clip.antiAlias,
                    child: InkWell(
                      borderRadius: BorderRadius.circular(Rd.card),
                      onTap: () {
                        Navigator.of(sheetCtx).pop();
                        if (!isCurrent) onSelect(tab);
                      },
                      child: Padding(
                        padding: const EdgeInsets.symmetric(
                          horizontal: 12,
                          vertical: 10,
                        ),
                        child: Row(
                          children: [
                            AgentTile(
                              agent: tab.agent,
                              size: Ic.large,
                              pinned: tab.pinned,
                              lark: tab.lark,
                            ),
                            const SizedBox(width: 10),
                            Expanded(
                              child: Column(
                                crossAxisAlignment: CrossAxisAlignment.start,
                                mainAxisSize: MainAxisSize.min,
                                children: [
                                  Text(
                                    title,
                                    maxLines: 1,
                                    overflow: TextOverflow.ellipsis,
                                    style: TextStyle(
                                      fontSize: Fs.body,
                                      fontWeight: Fw.medium,
                                      color: isCurrent ? c.accent : c.text,
                                    ),
                                  ),
                                  const SizedBox(height: 2),
                                  Text(
                                    subtitle,
                                    maxLines: 1,
                                    overflow: TextOverflow.ellipsis,
                                    style: TextStyle(
                                      fontSize: Fs.small,
                                      color: c.muted,
                                    ),
                                  ),
                                ],
                              ),
                            ),
                            const SizedBox(width: 8),
                            StatusHex(state: tab.shown),
                            if (isCurrent) ...[
                              const SizedBox(width: 8),
                              ReiconView(
                                Reicons.check,
                                size: Ic.small,
                                color: c.accent,
                              ),
                            ],
                          ],
                        ),
                      ),
                    ),
                  );
                },
              ),
            ),
        ],
      );
    },
  );
}

/// 终端内快捷打开当前工作区 Git 改动的轻量路由页（复用 [GitPane]）。
class TerminalGitScreen extends StatelessWidget {
  const TerminalGitScreen({
    super.key,
    required this.model,
    required this.worktreeId,
  });

  final PosseAppModel model;
  final String worktreeId;

  Future<T> _git<T>(Future<T> Function(PhoneRpc rpc) fn) {
    final rpc = model.rpc;
    if (rpc == null) {
      return Future.error(RpcException('closed', 'disconnected'));
    }
    return fn(rpc);
  }

  @override
  Widget build(BuildContext context) {
    final l = context.l10n;
    WorktreeRow? row;
    for (final w in model.worktrees) {
      if (w.id == worktreeId) {
        row = w;
        break;
      }
    }
    final title = row == null ? l.terminalGhostGit : _worktreeTitle(row, l);
    final path = row == null ? null : tildePath(row.path);
    return Scaffold(
      appBar: AppBar(title: Text(l.terminalGhostGit)),
      body: SideSafe(
        child: GitPane(
          active: true,
          title: title,
          path: path,
          loadStatus: () => _git((rpc) => loadGitStatus(rpc, worktreeId)),
          loadDiff: (file) => _git((rpc) => loadGitDiff(rpc, worktreeId, file)),
          branches: GitBranchActions(
            load: (repo) =>
                _git((rpc) => loadGitBranches(rpc, worktreeId, repo)),
            checkout: (repo, branch, force) => _git(
              (rpc) => gitCheckout(rpc, worktreeId, repo, branch, force: force),
            ),
            workspaceName: (id) {
              for (final w in model.worktrees) {
                if (w.id == id) return _worktreeTitle(w, l);
              }
              return null;
            },
            onSwitched: () => unawaited(model.refreshWorktrees()),
          ),
          onOpenFile: (filePath) => Navigator.of(context).push(
            MaterialPageRoute<void>(
              builder: (_) => FileViewer(
                model: model,
                worktree: worktreeId,
                path: filePath,
              ),
            ),
          ),
        ),
      ),
    );
  }
}
