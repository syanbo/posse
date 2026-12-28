import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_svg/flutter_svg.dart';

import '../l10n/l10n.dart';
import 'aibrands.dart';
import 'brand_paths.dart';
import 'loading.dart';
import 'svg_path.dart';
import 'theme.dart';
import '../ui/reicon.dart';

/// 所在页面的推入动画结束时完成，不在动画里就马上完成。
///
/// 进页时数据常在滑入途中到达，那一帧要建整页、排一屏文字，动画就顿一下。
/// 首次拿到的数据等这里完成再上屏；必须在 initState 之后调用。
Future<void> routeSettled(BuildContext context) {
  final animation = ModalRoute.of(context)?.animation;
  if (animation == null || animation.status != AnimationStatus.forward) {
    return Future.value();
  }
  final done = Completer<void>();
  void onStatus(AnimationStatus status) {
    if (status == AnimationStatus.forward) return;
    animation.removeStatusListener(onStatus);
    done.complete();
  }

  animation.addStatusListener(onStatus);
  return done.future;
}

final _brandPaths = <String, Path>{};

Path _brand(String d) => _brandPaths.putIfAbsent(d, () => parseSvgPath(d));

const _pinBadgePath =
    'M14.7 3.3a1 1 0 0 1 1.4 0l4.6 4.6a1 1 0 0 1 0 1.4l-2 2a1 1 0 0 1-.86.28l-1.3-.2-2.6 2.6.38 1.9a1 1 0 0 1-.27.9l-1.2 1.2a1 1 0 0 1-1.42 0l-2.72-2.72-3.7 3.7a1 1 0 1 1-1.42-1.42l3.7-3.7-2.72-2.72a1 1 0 0 1 0-1.42l1.2-1.2a1 1 0 0 1 .9-.27l1.9.38 2.6-2.6-.2-1.3a1 1 0 0 1 .28-.86z';

/// agent 的色块图标，颜色和桌面端 agentTile 一致；不是 agent 的终端画成中性底的提示符。
/// [pinned] 为真时在右上角叠加带卡片底衬的小图钉角标，[lark] 为真时在左下角叠加官方三色飞书角标，
/// [parked] 为真时降低底层色块透明度。
class AgentTile extends StatelessWidget {
  const AgentTile({
    super.key,
    required this.agent,
    this.size = 32,
    this.pinned = false,
    this.parked = false,
    this.lark = false,
  });

  final String? agent;
  final double size;
  final bool pinned;
  final bool parked;
  final bool lark;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final (String? path, Color bg, Color fg) = switch (agent) {
      'claude' => (brandClaudePath, Brand.claude, Colors.white),
      // Codex 主标在下方直接渲染官方紫蓝渐变彩标（与桌面端 agentIcon 同步）。
      'codex' => (null, Colors.white, Colors.black),
      'grok' => (brandGrokPath, c.text, c.card),
      'antigravity' => (brandAntigravityPath, Brand.antigravity, Colors.white),
      'opencode' => (brandOpenCodePath, Brand.opencode, Colors.white),
      _ => (null, c.fill, c.muted),
    };
    Widget tile = Container(
      width: size,
      height: size,
      decoration: BoxDecoration(
        color: bg,
        borderRadius: BorderRadius.circular(size * 0.26),
        // Codex 的白底在浅色卡片、OpenCode 的深底在深色卡片上容易融掉，各描一圈细边（和桌面端一致）
        border: agent == 'codex'
            ? Border.all(color: Brand.codexEdge)
            : agent == 'opencode' && c.dark
            ? Border.all(color: Brand.opencodeDarkEdge)
            : null,
      ),
      alignment: Alignment.center,
      child: agent == 'codex'
          ? SvgPicture.asset(
              AiBrands.lookup('codex')!.assetPath(color: true),
              width: size * 0.68,
              height: size * 0.68,
            )
          : path == null
          ? ReiconView(Reicons.terminal, size: size * 0.72, color: fg)
          : CustomPaint(
              size: Size.square(size * 0.62),
              painter: _PathPainter(_brand(path), fg),
            ),
    );
    if (parked) {
      tile = Opacity(opacity: 0.55, child: tile);
    }
    if (!pinned && !lark) return tile;
    final badge = (size * 0.34).clamp(7.5, 14.0);
    final ring = badge + 2;
    final offset = -ring * 0.24;
    final larkSize = (size * 0.5).clamp(8.0, 16.0);
    final larkRing = larkSize + 2;
    final larkOffset = -larkRing * 0.28;
    final isLight = Theme.of(context).brightness == Brightness.light;
    return SizedBox.square(
      dimension: size,
      child: Stack(
        clipBehavior: Clip.none,
        children: [
          tile,
          if (pinned)
            Positioned(
              top: offset,
              right: offset,
              child: IgnorePointer(
                child: Container(
                  width: ring,
                  height: ring,
                  decoration: BoxDecoration(
                    color: c.card,
                    shape: BoxShape.circle,
                  ),
                  alignment: Alignment.center,
                  child: Container(
                    width: badge,
                    height: badge,
                    decoration: BoxDecoration(
                      color: c.accent,
                      shape: BoxShape.circle,
                    ),
                    alignment: Alignment.center,
                    child: CustomPaint(
                      size: Size.square(badge * 0.68),
                      painter: _PathPainter(
                        _brand(_pinBadgePath),
                        Colors.white,
                      ),
                    ),
                  ),
                ),
              ),
            ),
          if (lark)
            Positioned(
              key: const Key('agent-tile-lark-badge'),
              bottom: larkOffset,
              left: larkOffset,
              child: IgnorePointer(
                child: Container(
                  width: larkRing,
                  height: larkRing,
                  decoration: BoxDecoration(
                    color: c.card,
                    shape: BoxShape.circle,
                  ),
                  alignment: Alignment.center,
                  child: Container(
                    width: larkSize,
                    height: larkSize,
                    decoration: BoxDecoration(
                      color: Colors.white,
                      shape: BoxShape.circle,
                      border: isLight ? Border.all(color: c.line) : null,
                    ),
                    alignment: Alignment.center,
                    child: SvgPicture.string(
                      brandLarkBadgeSvg,
                      width: larkSize * 0.76,
                      height: larkSize * 0.76,
                    ),
                  ),
                ),
              ),
            ),
        ],
      ),
    );
  }
}

/// 飞书（Lark）官方三色标志图标，复用与桌面端一致的 SVG，用于飞书群/会话行内标识。
class LarkIcon extends StatelessWidget {
  const LarkIcon({super.key, this.size = Ic.inline, this.semanticsLabel});

  final double size;
  final String? semanticsLabel;

  @override
  Widget build(BuildContext context) => SvgPicture.string(
    brandLarkBadgeSvg,
    width: size,
    height: size,
    semanticsLabel: semanticsLabel,
  );
}

class _PathPainter extends CustomPainter {
  _PathPainter(this.path, this.color);

  final Path path;
  final Color color;

  @override
  void paint(Canvas canvas, Size size) {
    canvas.scale(size.width / 24, size.height / 24);
    canvas.drawPath(path, Paint()..color = color);
  }

  @override
  bool shouldRepaint(_PathPainter old) =>
      old.path != path || old.color != color;
}

/// agent 的状态。工作区的 permission 和标签的 waiting 都是待处理。
/// 后五个只用来显示（[shownStateOf]）：启动中、等派出去的任务、后台等待、本轮完成了还没看、上一个常驻进程留下还没恢复。
enum AgentState {
  working,
  waiting,
  done,
  idle,
  none,
  starting,
  tasks,
  background,
  unread,
  lost,
}

AgentState agentStateOf(String? state) => switch (state) {
  'working' || 'starting' => AgentState.working,
  'waiting' || 'permission' => AgentState.waiting,
  'done' || 'idle' => AgentState.done,
  'active' => AgentState.idle,
  _ => AgentState.none,
};

/// 首页和会话顶栏显示的状态：常驻进程给了 posseStatus（和桌面侧栏一样的状态）就照它，
/// 旧常驻进程没有时按 state。在不在干活这类判断仍用 [agentStateOf]：等任务时 state 照旧是工作中。
AgentState shownStateOf(String? state, String? posse) => switch (posse) {
  'starting' => AgentState.starting,
  'working' => AgentState.working,
  'waiting' => AgentState.waiting,
  'idle' => AgentState.done,
  'tasks' => AgentState.tasks,
  'background' => AgentState.background,
  'unread' => AgentState.unread,
  'lost' => AgentState.lost,
  'parked' => AgentState.none,
  _ => agentStateOf(state),
};

final _hex = roundHex(const Offset(12, 12), 9.25, 9.25 * 0.22);

/// [StatusHex] 是否画得出东西；画不出时不必给它留位置的地方（顶栏、项目行）就省掉。
bool hasGlyph(AgentState state) =>
    state != AgentState.none && state != AgentState.done;

/// 状态图标，和桌面端 statusGlyph 一致：工作中是 Claude Code 那样来回变换的陶土色星号（减少动态效果时
/// 退回静止的实心蜂巢格，用中性色），空心带圆点的琥珀色是待处理，空心灰色是启动中，
/// 中间一道横线的灰色是未恢复。等任务是陶土色波形、没看是陶土色铃铛，减少动态效果时不动。
/// 看过的本轮完成和没有状态一样只占位置：它是多数会话平时的样子，画出来反而冲淡了要处理的几种。
class StatusHex extends StatelessWidget {
  const StatusHex({super.key, required this.state, this.size = 16, this.color});

  final AgentState state;
  final double size;
  final Color? color;

  @override
  Widget build(BuildContext context) {
    if (!hasGlyph(state)) return SizedBox.square(dimension: size);
    final c = PosseColors.of(context);
    final still = reduceMotionOf(context);
    if (state == AgentState.working && this.color == null && !still) {
      return WorkingStar(size: size, color: c.accent);
    }
    final color =
        this.color ??
        switch (state) {
          AgentState.working ||
          AgentState.starting ||
          AgentState.background ||
          AgentState.lost => c.muted,
          AgentState.waiting => c.honey,
          AgentState.tasks || AgentState.unread => c.accent,
          _ => c.faint,
        };
    if (state == AgentState.background) {
      return ReiconView(Reicons.clock, size: size, color: color);
    }
    final tickerOn = TickerMode.valuesOf(context).enabled;
    final animate = !still && this.color == null && tickerOn;
    if (state == AgentState.tasks) {
      final child = CustomPaint(
        size: Size.square(size),
        painter: _PulsePainter(color, animate: animate),
      );
      return animate ? RepaintBoundary(child: child) : child;
    }
    if (state == AgentState.unread) {
      final child = CustomPaint(
        size: Size.square(size),
        painter: _BellPainter(color, animate: animate),
      );
      return animate ? RepaintBoundary(child: child) : child;
    }
    return CustomPaint(
      size: Size.square(size),
      painter: _HexPainter(state, color),
    );
  }
}

/// 星号的帧和桌面端 starFrames 相同，每 160ms 换一个字符。
const _starFrames = ['·', '✢', '✳', '✶', '✻', '✽', '✻', '✶', '✳', '✢'];
const _starFrame = Duration(milliseconds: 160);

/// 按固定周期加一的时钟：用它的图标一起变，屏幕上没有它们或 App 退后台时停掉计时器；
/// 支持配置单周期内的活动窗（[activeMs]/[cycleMs]），静息阶段整段休眠不空跑定时器。
/// 相位完全按自身 Timer 推进（不读宿主墙钟），既免疫系统校时跳变，也在 FakeAsync 单测中严格确定。
class _Clock extends ValueNotifier<int> {
  _Clock(this.period, {this.activeMs, this.cycleMs}) : super(0);

  final Duration period;
  final int? activeMs;
  final int? cycleMs;
  Timer? _timer;
  bool _active = true;
  int _phaseMs = 0;

  bool get isRunning => _timer?.isActive ?? false;
  int get phaseMs => _phaseMs;

  void setActive(bool active) {
    if (_active == active) return;
    _active = active;
    if (!active) {
      _timer?.cancel();
      _timer = null;
    } else if (hasListeners) {
      _phaseMs = 0;
      value++;
      _schedule();
    }
  }

  void _schedule() {
    if (!_active || !hasListeners || _timer != null) return;
    final cycle = cycleMs;
    final active = activeMs;
    if (cycle == null || active == null) {
      _timer = Timer.periodic(period, (_) => value++);
      return;
    }
    _armNext(cycle, active);
  }

  void _armNext(int cycle, int active) {
    if (!_active || !hasListeners) return;
    final stepMs = _phaseMs < active
        ? math.min(period.inMilliseconds, active - _phaseMs)
        : math.max(1, cycle - _phaseMs);
    _timer = Timer(Duration(milliseconds: stepMs), () {
      _timer = null;
      if (!_active || !hasListeners) return;
      _phaseMs = (_phaseMs + stepMs) % cycle;
      value++;
      _armNext(cycle, active);
    });
  }

  @override
  void addListener(VoidCallback listener) {
    final wasEmpty = !hasListeners;
    super.addListener(listener);
    if (wasEmpty) _phaseMs = 0;
    _schedule();
  }

  @override
  void removeListener(VoidCallback listener) {
    super.removeListener(listener);
    if (!hasListeners) {
      _timer?.cancel();
      _timer = null;
      _phaseMs = 0;
    }
  }
}

final _starClock = _Clock(_starFrame);

/// 等任务的波形和没看的铃铛各用独立周期时钟，静息阶段休眠不空跑 50ms 定时器。
final _pulseClock = _Clock(
  const Duration(milliseconds: 50),
  activeMs: _pulseSweep,
  cycleMs: _pulseSweep + _pulseRest,
);
final _bellClock = _Clock(
  const Duration(milliseconds: 50),
  activeMs: _bellRing,
  cycleMs: _bellRing + _bellRest,
);

/// App 前后台切换时启停全局状态图标时钟，避免开启 iOS 后台静音保活后定时器在后台持续空转。
void setStatusClocksActive(bool active) {
  _starClock.setActive(active);
  _pulseClock.setActive(active);
  _bellClock.setActive(active);
}

@visibleForTesting
bool get statusClocksRunning =>
    _starClock.isRunning || _pulseClock.isRunning || _bellClock.isRunning;

@visibleForTesting
int get bellClockTicks => _bellClock.value;

@visibleForTesting
int get pulseClockTicks => _pulseClock.value;

class WorkingStar extends StatelessWidget {
  const WorkingStar({super.key, required this.size, required this.color});

  final double size;
  final Color color;

  Widget _glyphText(String glyph) {
    // Android 把 ✳（默认 emoji 样式）交给彩色 emoji 字体、不认 U+FE0E，会画成绿色。
    // 换成同样是星号、只有文字样式的 ✱，系统的符号字体里有
    if (glyph == '✳' && defaultTargetPlatform == TargetPlatform.android) {
      glyph = '✱';
    }
    // 行高 1、上下均分时星号的墨迹本来就在正中，不用像桌面端那样往上挪
    // 字号比格子大一点，放在 OverflowBox 里居中，不被格子挤得折行
    return OverflowBox(
      maxWidth: size * 2,
      maxHeight: size * 2,
      child: Text(
        // U+FE0E 要文字样式：不然 iOS 把 ✳ 画成绿色 emoji
        '$glyph\uFE0E',
        textAlign: TextAlign.center,
        textHeightBehavior: const TextHeightBehavior(
          leadingDistribution: TextLeadingDistribution.even,
        ),
        style: TextStyle(
          fontSize: size * 1.15,
          height: 1,
          color: color,
          fontFamilyFallback: const ['Apple Symbols', 'Menlo'],
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    // 被压在底层路由（TickerMode=false）时不订阅全局时钟，避免离屏持续唤醒渲染管线。
    if (!TickerMode.valuesOf(context).enabled) {
      return SizedBox.square(
        dimension: size,
        child: _glyphText(_starFrames[2]),
      );
    }
    return RepaintBoundary(
      child: SizedBox.square(
        dimension: size,
        child: ValueListenableBuilder<int>(
          valueListenable: _starClock,
          builder: (context, tick, _) =>
              _glyphText(_starFrames[tick % _starFrames.length]),
        ),
      ),
    );
  }
}

/// 等任务的波形照桌面端 waitingPulse：一段亮的像心电图一样从左进、右出（1 秒，两头加减速），停 0.3 秒再来。
const _pulseSweep = 1000;
const _pulseRest = 300;
const _pulseLen = 0.4;

final _pulse = () {
  const pts = [
    (2.0, 12.0),
    (6.5, 12.0),
    (9.5, 5.0),
    (14.5, 19.0),
    (17.5, 12.0),
    (22.0, 12.0),
  ];
  final path = Path()..moveTo(pts.first.$1, pts.first.$2);
  for (final p in pts.skip(1)) {
    path.lineTo(p.$1, p.$2);
  }
  return path;
}();

class _PulsePainter extends CustomPainter {
  _PulsePainter(this.color, {required this.animate})
    : super(repaint: animate ? _pulseClock : null);

  final Color color;
  final bool animate;

  @override
  void paint(Canvas canvas, Size size) {
    final k = size.width / 24;
    canvas.scale(k);
    Paint stroke(Color c) => Paint()
      ..color = c
      ..style = PaintingStyle.stroke
      ..strokeWidth = math.max(1.3, size.width / 9) / k
      ..strokeJoin = StrokeJoin.round
      ..strokeCap = StrokeCap.round;
    if (!animate) {
      canvas.drawPath(_pulse, stroke(color));
      return;
    }
    canvas.drawPath(_pulse, stroke(color.withValues(alpha: 0.3)));
    final at = _pulseClock.phaseMs;
    if (at >= _pulseSweep) return;
    final x = at / _pulseSweep;
    final head = x * x * (3 - 2 * x) * (1 + _pulseLen);
    final metric = _pulse.computeMetrics().first;
    final from = math.max(0.0, head - _pulseLen) * metric.length;
    final to = math.min(1.0, head) * metric.length;
    if (to > from) {
      canvas.drawPath(metric.extractPath(from, to), stroke(color));
    }
  }

  @override
  bool shouldRepaint(_PulsePainter old) =>
      old.color != color || old.animate != animate;
}

/// 没看的铃铛照桌面端：每 2.4 秒里前 0.8 秒绕顶上的挂钩来回摆三次、越摆越小，其余时间静止。
final _bell = parseSvgPath(
  'M5.25 9A6.75 6.75 0 0 1 12 2.25 6.75 6.75 0 0 1 18.75 9v3.75c0 .526.214 1.03.594 1.407l.53.532a.75.75 0 0 1-.53 1.28H4.656a.75.75 0 0 1-.53-1.28l.53-.532A1.989 1.989 0 0 0 5.25 12.75V9Zm6.75 12a3 3 0 0 0 2.996-2.825.75.75 0 0 0-.748-.8h-4.5a.75.75 0 0 0-.748.8A3 3 0 0 0 12 21Z',
);
const _bellRing = 800;
const _bellRest = 1600;
const _bellSwing = 16.0;

class _BellPainter extends CustomPainter {
  _BellPainter(this.color, {required this.animate})
    : super(repaint: animate ? _bellClock : null);

  final Color color;
  final bool animate;

  @override
  void paint(Canvas canvas, Size size) {
    if (animate) {
      final d = _bellClock.phaseMs;
      if (d < _bellRing) {
        final x = d / _bellRing;
        final angle = _bellSwing * (1 - x) * math.sin(x * 3 * 2 * math.pi);
        final pivot = Offset(size.width / 2, size.height * 0.1);
        canvas
          ..translate(pivot.dx, pivot.dy)
          ..rotate(angle * math.pi / 180)
          ..translate(-pivot.dx, -pivot.dy);
      }
    }
    canvas.scale(size.width / 24);
    canvas.drawPath(_bell, Paint()..color = color);
  }

  @override
  bool shouldRepaint(_BellPainter old) =>
      old.color != color || old.animate != animate;
}

class _HexPainter extends CustomPainter {
  _HexPainter(this.state, this.color);

  final AgentState state;
  final Color color;

  @override
  void paint(Canvas canvas, Size size) {
    canvas.scale(size.width / 24, size.height / 24);
    final paint = Paint()
      ..color = color
      ..strokeWidth = 2.2
      ..strokeJoin = StrokeJoin.round
      ..style = state == AgentState.working
          ? PaintingStyle.fill
          : PaintingStyle.stroke;
    canvas.drawPath(_hex, paint);
    if (state == AgentState.waiting) {
      canvas.drawCircle(const Offset(12, 12), 3, Paint()..color = color);
    }
    if (state == AgentState.lost) {
      canvas.drawLine(const Offset(8.5, 12), const Offset(15.5, 12), paint);
    }
  }

  @override
  bool shouldRepaint(_HexPainter old) =>
      old.state != state || old.color != color;
}

/// 弹框：从略小放大到原大、从下方升起、同时淡入，放大带一点回弹；收起时缩回去、比出来快，不回弹。
/// Material 默认只淡入一下，看着生硬。动画只改变换和透明度，不重排内容。系统开了减少动态效果时只淡入淡出。
Future<T?> showPosseDialog<T>({
  required BuildContext context,
  required WidgetBuilder builder,
}) {
  return Navigator.of(context, rootNavigator: true).push<T>(
    _PosseDialogRoute<T>(
      barrierLabel: MaterialLocalizations.of(context).modalBarrierDismissLabel,
      pageBuilder: (dialog, _, _) => SafeArea(child: Builder(builder: builder)),
      transitionBuilder: (dialog, animation, _, child) {
        final fade = CurvedAnimation(
          parent: animation,
          curve: Curves.easeOutCubic,
          reverseCurve: Curves.easeInCubic,
        );
        if (reduceMotionOf(dialog)) {
          return FadeTransition(opacity: fade, child: child);
        }
        final grow = CurvedAnimation(
          parent: animation,
          curve: Curves.easeOutBack,
          reverseCurve: Curves.easeInCubic,
        );
        return FadeTransition(
          opacity: fade,
          child: AnimatedBuilder(
            animation: fade,
            builder: (_, child) => Transform.translate(
              offset: Offset(0, _dialogRise * (1 - fade.value)),
              child: child,
            ),
            child: ScaleTransition(
              scale: Tween(begin: 0.94, end: 1.0).animate(grow),
              child: child,
            ),
          ),
        );
      },
    ),
  );
}

/// 弹框出现时从下方升起的距离。
const _dialogRise = 8.0;

class _PosseDialogRoute<T> extends RawDialogRoute<T> {
  _PosseDialogRoute({
    required super.pageBuilder,
    required super.transitionBuilder,
    super.barrierLabel,
  }) : super(
         barrierColor: PosseColors.barrier,
         transitionDuration: const Duration(milliseconds: 280),
       );

  @override
  Duration get reverseTransitionDuration => const Duration(milliseconds: 160);
}

/// 确认框的语气：普通确认、有风险（琥珀色警示图标）、删除类（红色按钮）。
enum ConfirmTone { normal, warning, danger }

/// 三选项确认面板的结果：取消、主操作、次操作（如「固定并关闭」）。
enum ConfirmChoice { cancel, primary, secondary }

/// 弹出底部确认面板（与套餐额度一致从底部滑出、背景延伸至安全区并用 padding 避让底部安全区与实时软键盘）。
/// 确认返回 true，取消或点遮罩返回 false。
Future<bool> showPosseConfirm(
  BuildContext context, {
  required String title,
  String? subtitle,
  String? body,
  required String confirm,
  ConfirmTone tone = ConfirmTone.normal,
}) async {
  final choice = await showPosseConfirmChoice(
    context,
    title: title,
    subtitle: subtitle,
    body: body,
    confirm: confirm,
    tone: tone,
  );
  return choice == ConfirmChoice.primary;
}

/// 弹出支持额外次操作按钮的底部确认面板；点遮罩或取消返回 [ConfirmChoice.cancel]。
Future<ConfirmChoice> showPosseConfirmChoice(
  BuildContext context, {
  required String title,
  String? subtitle,
  String? body,
  required String confirm,
  String? secondary,
  ConfirmTone tone = ConfirmTone.normal,
}) async {
  final choice = await showModalBottomSheet<ConfirmChoice>(
    context: context,
    showDragHandle: true,
    isScrollControlled: true,
    useSafeArea: true,
    sheetAnimationStyle: reduceMotionOf(context)
        ? AnimationStyle.noAnimation
        : null,
    builder: (_) => PosseConfirm(
      title: title,
      subtitle: subtitle,
      body: body,
      confirm: confirm,
      secondary: secondary,
      tone: tone,
    ),
  );
  return choice ?? ConfirmChoice.cancel;
}

/// 底部确认面板：警示图标（风险操作）、标题、说明可独立滚动，底部取消与确认两个等宽按钮（可选上方全宽次按钮）；
/// 高度受软键盘或大字挤压时退化为整张滚动，避免按钮溢出。
class PosseConfirm extends StatelessWidget {
  const PosseConfirm({
    super.key,
    required this.title,
    this.subtitle,
    this.body,
    required this.confirm,
    this.secondary,
    this.tone = ConfirmTone.normal,
  });

  final String title;
  final String? subtitle;
  final String? body;
  final String confirm;
  final String? secondary;
  final ConfirmTone tone;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final route = reduceMotionOf(context)
        ? null
        : ModalRoute.of(context)?.animation;
    final subtitle = this.subtitle;
    final body = this.body;
    final size = MediaQuery.sizeOf(context);
    final safeBottom = MediaQuery.paddingOf(context).bottom;
    final keyboard = MediaQuery.viewInsetsOf(context).bottom;
    final topActionPad = keyboard > 0 ? 12.0 : 20.0;
    final bottomPad =
        (keyboard > 0 ? 12.0 : 20.0) + (keyboard > 0 ? 0.0 : safeBottom);

    final content = Padding(
      padding: const EdgeInsets.fromLTRB(20, 4, 20, 0),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          if (tone == ConfirmTone.warning) ...[
            _WarnIcon(route: route),
            const SizedBox(height: 14),
          ],
          Text(
            title,
            style: TextStyle(
              fontSize: Fs.title,
              fontWeight: Fw.bold,
              height: Lh.title,
              color: c.text,
            ),
          ),
          if (subtitle != null && subtitle.isNotEmpty) ...[
            const SizedBox(height: 6),
            Text(
              subtitle,
              maxLines: 2,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(
                fontSize: Fs.body,
                fontWeight: Fw.medium,
                height: Lh.body,
                color: c.text,
              ),
            ),
          ],
          if (body != null && body.isNotEmpty) ...[
            const SizedBox(height: 8),
            Text(
              body,
              style: TextStyle(
                fontSize: Fs.body,
                height: Lh.body,
                color: c.muted,
              ),
            ),
          ],
        ],
      ),
    );

    final secondary = this.secondary;
    final actions = Padding(
      padding: EdgeInsets.fromLTRB(20, topActionPad, 20, bottomPad),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          if (secondary != null && secondary.isNotEmpty) ...[
            _Press(
              child: FilledButton(
                style: FilledButton.styleFrom(
                  backgroundColor: c.fill,
                  foregroundColor: c.text,
                ),
                onPressed: () =>
                    Navigator.pop(context, ConfirmChoice.secondary),
                child: Text(
                  secondary,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                ),
              ),
            ),
            const SizedBox(height: 8),
          ],
          Row(
            children: [
              Expanded(
                child: _Press(
                  child: TextButton(
                    onPressed: () =>
                        Navigator.pop(context, ConfirmChoice.cancel),
                    child: Text(l.commonCancel),
                  ),
                ),
              ),
              const SizedBox(width: 8),
              Expanded(
                child: _Press(
                  child: FilledButton(
                    style: tone == ConfirmTone.danger
                        ? FilledButton.styleFrom(backgroundColor: c.danger)
                        : null,
                    onPressed: () =>
                        Navigator.pop(context, ConfirmChoice.primary),
                    child: Text(
                      confirm,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                    ),
                  ),
                ),
              ),
            ],
          ),
        ],
      ),
    );

    // 实时读取键盘 inset 与路由可用高度：常规高度固定底部按钮，空间被横屏键盘或大字挤压时整张一起滚，绝不溢出。
    return Padding(
      padding: EdgeInsets.only(bottom: keyboard),
      child: LayoutBuilder(
        builder: (context, box) {
          final cap = keyboard > 0
              ? box.maxHeight
              : math.min(box.maxHeight, size.height * 0.85);
          if (!box.hasBoundedHeight || cap < 180) {
            return ConstrainedBox(
              constraints: BoxConstraints(
                maxHeight: cap.isFinite ? math.max(0.0, cap) : double.infinity,
              ),
              child: SingleChildScrollView(
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [content, actions],
                ),
              ),
            );
          }
          return ConstrainedBox(
            constraints: BoxConstraints(maxHeight: cap),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                Flexible(child: SingleChildScrollView(child: content)),
                actions,
              ],
            ),
          );
        },
      ),
    );
  }
}

/// 有风险的确认前的警示图标：琥珀色淡底圆。弹框落定后，淡底向外扩一圈并淡出，只播一次。
class _WarnIcon extends StatefulWidget {
  const _WarnIcon({required this.route});

  /// 弹框的推入动画；为空时（减少动态效果）不播光圈。
  final Animation<double>? route;

  @override
  State<_WarnIcon> createState() => _WarnIconState();
}

class _WarnIconState extends State<_WarnIcon>
    with SingleTickerProviderStateMixin {
  late final _halo = AnimationController(
    vsync: this,
    duration: const Duration(milliseconds: 600),
  );

  @override
  void initState() {
    super.initState();
    final route = widget.route;
    if (route == null) return;
    if (route.status == AnimationStatus.completed) {
      _halo.forward();
    } else {
      route.addStatusListener(_onRoute);
    }
  }

  void _onRoute(AnimationStatus status) {
    if (status != AnimationStatus.completed) return;
    widget.route?.removeStatusListener(_onRoute);
    if (mounted) _halo.forward();
  }

  @override
  void dispose() {
    widget.route?.removeStatusListener(_onRoute);
    _halo.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final disc = BoxDecoration(color: c.soft(c.honey), shape: BoxShape.circle);
    final icon = Container(
      padding: const EdgeInsets.all(8),
      decoration: disc,
      child: ReiconView(Reicons.warning, size: Ic.button, color: c.honey),
    );
    // 光圈只重绘图标这一块
    return RepaintBoundary(
      child: Stack(
        clipBehavior: Clip.none,
        children: [
          Positioned.fill(
            child: AnimatedBuilder(
              animation: _halo,
              builder: (_, _) {
                final t = Curves.easeOutCubic.transform(_halo.value);
                if (_halo.isDismissed || _halo.isCompleted) {
                  return const SizedBox.shrink();
                }
                return Transform.scale(
                  scale: 1 + 0.4 * t,
                  child: Opacity(
                    opacity: 1 - t,
                    child: DecoratedBox(decoration: disc),
                  ),
                );
              },
            ),
          ),
          icon,
        ],
      ),
    );
  }
}

/// 按下时缩到 0.97，松手弹回。
class _Press extends StatefulWidget {
  const _Press({required this.child});

  final Widget child;

  @override
  State<_Press> createState() => _PressState();
}

class _PressState extends State<_Press> {
  var _down = false;

  void _set(bool down) {
    if (_down != down) setState(() => _down = down);
  }

  @override
  Widget build(BuildContext context) {
    return Listener(
      onPointerDown: (_) => _set(true),
      onPointerUp: (_) => _set(false),
      onPointerCancel: (_) => _set(false),
      child: AnimatedScale(
        scale: _down ? 0.97 : 1,
        duration: reduceMotionOf(context)
            ? Duration.zero
            : const Duration(milliseconds: 100),
        curve: Curves.easeOut,
        child: widget.child,
      ),
    );
  }
}

/// 拖动排序 [Section] 卡片时向内传递抬起动画，让缩放与阴影直接落在圆角卡片本体上，
/// 避免套在 [Section.margin] 外层的透明 Material 露出直角或阴影错位。
class SectionDragLift extends InheritedWidget {
  const SectionDragLift({
    super.key,
    required this.animation,
    required super.child,
  });

  final Animation<double> animation;

  static Animation<double>? maybeOf(BuildContext context) =>
      context.dependOnInheritedWidgetOfExactType<SectionDragLift>()?.animation;

  @override
  bool updateShouldNotify(SectionDragLift old) => old.animation != animation;
}

/// 列表分组：上面一行小标题，下面一张卡片，行之间是缩进的细线。
class Section extends StatelessWidget {
  const Section({
    super.key,
    this.title,
    this.trailing,
    required this.children,
    this.inset = 16,
    this.margin = const EdgeInsets.fromLTRB(16, 0, 16, 20),
    this.folded,
    this.foldInstant = false,
  });

  final String? title;
  final Widget? trailing;
  final List<Widget> children;

  /// 不为空时，children 只有第一行（标题行）常显，其余行收在可展开的一块里：
  /// true 收起、false 展开，切换时上下滑动。
  final bool? folded;

  /// 为真时跳过折叠过渡动画，立刻切到目标高度（项目长按起拖前先瞬时收起，便于锁准单行高度）。
  final bool foldInstant;

  /// 分隔线左边留出的宽度，对齐行里的文字而不是图标。
  final double inset;

  /// 卡片外边距。放在已经有左右内边距的页面里时传 bottom-only。
  final EdgeInsets margin;

  List<Widget> _rows(PosseColors c, List<Widget> rows, {required bool first}) =>
      _rowsImpl(c, rows, inset, first: first);

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final radius = BorderRadius.circular(Rd.card);
    final body = folded == null
        ? Column(children: _rows(c, children, first: true))
        : Column(
            children: [
              children.first,
              Fold(
                open: !folded!,
                instant: foldInstant,
                child: Column(
                  children: _rows(c, children.sublist(1), first: false),
                ),
              ),
            ],
          );
    final lift = SectionDragLift.maybeOf(context);
    // 用带圆角裁剪的 Material 作为卡片表面，让内部 InkWell 的按下/长按高亮始终贴合卡片圆角不变直角。
    final Widget card = lift == null
        ? Material(
            color: c.card,
            borderRadius: radius,
            clipBehavior: Clip.antiAlias,
            child: body,
          )
        : AnimatedBuilder(
            animation: lift,
            builder: (context, child) {
              final t = Curves.easeOut.transform(lift.value);
              return Transform.scale(
                scale: 1 + 0.02 * t,
                child: Material(
                  color: c.card,
                  elevation: 8 * t,
                  shadowColor: PosseColors.lift,
                  borderRadius: radius,
                  clipBehavior: Clip.antiAlias,
                  child: child,
                ),
              );
            },
            child: body,
          );
    return Padding(
      padding: margin,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          if (title != null) _SectionTitle(title!, trailing: trailing),
          card,
        ],
      ),
    );
  }
}

class _SectionTitle extends StatelessWidget {
  const _SectionTitle(this.title, {this.trailing});

  final String title;
  final Widget? trailing;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return Padding(
      padding: const EdgeInsets.fromLTRB(4, 0, 4, 8),
      child: Row(
        children: [
          Expanded(
            child: Text(
              title,
              style: TextStyle(
                fontSize: Fs.small,
                fontWeight: Fw.medium,
                color: c.muted,
              ),
            ),
          ),
          ?trailing,
        ],
      ),
    );
  }
}

/// 和 [Section] 一样的卡片，放在 CustomScrollView 里按需建行：几百行的列表一次全建，
/// 数据到的那一帧要几十毫秒。
class SliverSection extends StatelessWidget {
  const SliverSection({
    super.key,
    this.title,
    required this.itemCount,
    required this.itemBuilder,
    this.inset = 16,
    this.margin = const EdgeInsets.fromLTRB(16, 0, 16, 20),
  });

  final String? title;
  final int itemCount;
  final IndexedWidgetBuilder itemBuilder;
  final double inset;
  final EdgeInsets margin;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    const radius = Radius.circular(Rd.card);
    return SliverPadding(
      padding: margin,
      sliver: SliverMainAxisGroup(
        slivers: [
          if (title != null) SliverToBoxAdapter(child: _SectionTitle(title!)),
          DecoratedSliver(
            decoration: BoxDecoration(
              color: c.card,
              borderRadius: BorderRadius.circular(Rd.card),
            ),
            sliver: SliverList.separated(
              itemCount: itemCount,
              separatorBuilder: (_, _) => Padding(
                padding: EdgeInsets.only(left: inset),
                child: Divider(height: 1, thickness: 1, color: c.line),
              ),
              // 装饰不裁剪，首尾两行自己裁成圆角，按下的底色不溢出卡片
              itemBuilder: (context, i) {
                final row = itemBuilder(context, i);
                final first = i == 0;
                final last = i == itemCount - 1;
                if (!first && !last) return row;
                return ClipRRect(
                  borderRadius: BorderRadius.vertical(
                    top: first ? radius : Radius.zero,
                    bottom: last ? radius : Radius.zero,
                  ),
                  child: row,
                );
              },
            ),
          ),
        ],
      ),
    );
  }
}

/// 行之间画分隔线；first 为假时第一行上面也画（接在常显的标题行后面）。
List<Widget> _rowsImpl(
  PosseColors c,
  List<Widget> rows,
  double inset, {
  required bool first,
}) => [
  for (var i = 0; i < rows.length; i++) ...[
    if (i > 0 || !first)
      Padding(
        padding: EdgeInsets.only(left: inset),
        child: Divider(height: 1, thickness: 1, color: c.line),
      ),
    rows[i],
  ],
];

/// 展开收起时上下滑动的一块，收起后不占高度。减少动态效果或 [instant] 为真时直接切换。
class Fold extends StatefulWidget {
  const Fold({
    super.key,
    required this.open,
    this.instant = false,
    required this.child,
  });

  final bool open;
  final bool instant;
  final Widget child;

  @override
  State<Fold> createState() => _FoldState();
}

class _FoldState extends State<Fold> with SingleTickerProviderStateMixin {
  late final _ctrl = AnimationController(
    vsync: this,
    duration: const Duration(milliseconds: 220),
    value: widget.open ? 1 : 0,
  );
  late final _curve = CurvedAnimation(
    parent: _ctrl,
    curve: Curves.easeOutCubic,
    reverseCurve: Curves.easeInCubic,
  );

  @override
  void didUpdateWidget(Fold old) {
    super.didUpdateWidget(old);
    if (old.open == widget.open) return;
    if (widget.instant || reduceMotionOf(context)) {
      _ctrl.value = widget.open ? 1 : 0;
    } else if (widget.open) {
      _ctrl.forward();
    } else {
      _ctrl.reverse();
    }
  }

  @override
  void dispose() {
    _ctrl.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => AnimatedBuilder(
    animation: _ctrl,
    // 收起停稳后不再构建里面的行
    builder: (context, child) => _ctrl.value == 0
        ? const SizedBox(width: double.infinity)
        : ClipRect(
            child: Align(
              alignment: Alignment.topCenter,
              heightFactor: _curve.value,
              child: Opacity(opacity: _curve.value, child: child),
            ),
          ),
    child: widget.child,
  );
}

/// 卡片里的一行：左边图标，中间标题和副标题，右边状态。
/// 带长按或外层挂长按拖拽排序时默认关闭按下灰底，避免按住时整行糊出一块选中底色。
class RowTile extends StatelessWidget {
  const RowTile({
    super.key,
    this.leading,
    required this.title,
    this.subtitle,
    this.trailing,
    this.onTap,
    this.onLongPress,
    this.chevron = true,
    this.indent = 0,
    this.highlight,
    this.compact = false,
  });

  final Widget? leading;
  final Widget title;
  final Widget? subtitle;
  final Widget? trailing;
  final VoidCallback? onTap;
  final VoidCallback? onLongPress;
  final bool chevron;
  final double indent;

  /// 是否显示按下高亮；未指定时仅普通点击行启用，带 [onLongPress] 的行默认关闭。
  final bool? highlight;

  /// 底部操作菜单等高密度场景使用紧凑行高（44pt），减少整页垂直占位。
  final bool compact;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final showHighlight = highlight ?? onLongPress == null;
    final vPad = compact ? 6.0 : 10.0;
    return InkWell(
      onTap: onTap,
      onLongPress: onLongPress,
      highlightColor: showHighlight ? c.wash : Colors.transparent,
      splashColor: showHighlight ? null : Colors.transparent,
      child: ConstrainedBox(
        constraints: BoxConstraints(minHeight: compact ? 44 : 60),
        child: Padding(
          padding: EdgeInsets.fromLTRB(
            14 + indent,
            vPad,
            compact ? 12 : 10,
            vPad,
          ),
          child: Row(
            children: [
              if (leading != null) ...[
                leading!,
                SizedBox(width: compact ? 10 : 12),
              ],
              Expanded(
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    DefaultTextStyle.merge(
                      style: TextStyle(
                        fontSize: Fs.body,
                        fontWeight: Fw.medium,
                        color: c.text,
                      ),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      child: title,
                    ),
                    if (subtitle != null) ...[
                      const SizedBox(height: 2),
                      DefaultTextStyle.merge(
                        style: TextStyle(fontSize: Fs.small, color: c.muted),
                        maxLines: 2,
                        overflow: TextOverflow.ellipsis,
                        child: subtitle!,
                      ),
                    ],
                  ],
                ),
              ),
              if (trailing != null) ...[const SizedBox(width: 8), trailing!],
              if (chevron && onTap != null)
                Padding(
                  padding: const EdgeInsets.only(left: 4),
                  child: ReiconView(
                    Reicons.chevronRight,
                    size: Ic.medium,
                    color: c.faint,
                  ),
                ),
            ],
          ),
        ),
      ),
    );
  }
}

/// 设置页和会话面板共用的开关。系统开关在卡片里显得大，缩到八成，打开时轨道用强调色。
/// [compact] 为真时收紧纵向触控留白（40pt），仅用于紧凑底部菜单等高密度行，默认保留标准高度以维持常规设置行对齐与独立开关热区。
class PosseSwitch extends StatelessWidget {
  const PosseSwitch({
    super.key,
    required this.value,
    required this.onChanged,
    this.compact = false,
  });

  final bool value;
  final ValueChanged<bool>? onChanged;
  final bool compact;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return Transform.scale(
      scale: 0.8,
      child: Switch.adaptive(
        value: value,
        activeTrackColor: c.accent,
        materialTapTargetSize: compact
            ? MaterialTapTargetSize.shrinkWrap
            : null,
        onChanged: onChanged,
      ),
    );
  }
}

/// 分段选择：填充底，选中段是淡底陶土字。
class Segmented extends StatelessWidget {
  const Segmented({
    super.key,
    required this.labels,
    required this.selected,
    required this.onChanged,
    this.leading,
  });

  final List<String> labels;
  final int selected;
  final ValueChanged<int> onChanged;
  final List<Widget?>? leading;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return Container(
      height: 36,
      padding: const EdgeInsets.all(2),
      decoration: BoxDecoration(
        color: c.fill,
        borderRadius: BorderRadius.circular(Rd.input),
      ),
      child: Row(
        children: [
          for (var i = 0; i < labels.length; i++)
            Expanded(
              child: GestureDetector(
                behavior: HitTestBehavior.opaque,
                onTap: () => onChanged(i),
                child: AnimatedContainer(
                  duration: const Duration(milliseconds: 150),
                  curve: Curves.easeOut,
                  alignment: Alignment.center,
                  padding: const EdgeInsets.symmetric(horizontal: 4),
                  decoration: BoxDecoration(
                    color: i == selected ? c.tint : Colors.transparent,
                    borderRadius: BorderRadius.circular(Rd.input - 2),
                  ),
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      if (leading != null &&
                          i < leading!.length &&
                          leading![i] != null) ...[
                        leading![i]!,
                        const SizedBox(width: 4),
                      ],
                      Flexible(
                        child: Text(
                          labels[i],
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            fontSize: Fs.body,
                            fontWeight: Fw.medium,
                            color: i == selected ? c.accent : c.muted,
                          ),
                        ),
                      ),
                    ],
                  ),
                ),
              ),
            ),
        ],
      ),
    );
  }
}

/// 页面中间的空状态：图标、一句说明，可选一个按钮。
class EmptyState extends StatelessWidget {
  const EmptyState({
    super.key,
    required this.icon,
    required this.text,
    this.action,
    this.error = false,
  });

  final ReiconData icon;
  final String text;
  final Widget? action;
  final bool error;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return LayoutBuilder(
      builder: (context, constraints) {
        final content = Center(
          child: Padding(
            padding: const EdgeInsets.all(32),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                ReiconView(
                  icon,
                  size: Ic.hero,
                  color: error ? c.danger : c.faint,
                ),
                const SizedBox(height: 12),
                Text(
                  text,
                  textAlign: TextAlign.center,
                  style: TextStyle(
                    fontSize: Fs.body,
                    height: Lh.body,
                    color: error ? c.danger : c.muted,
                  ),
                ),
                if (action != null) ...[const SizedBox(height: 16), action!],
              ],
            ),
          ),
        );
        if (!constraints.hasBoundedHeight) return content;
        return SingleChildScrollView(
          keyboardDismissBehavior: ScrollViewKeyboardDismissBehavior.onDrag,
          child: ConstrainedBox(
            constraints: BoxConstraints(minHeight: constraints.maxHeight),
            child: content,
          ),
        );
      },
    );
  }
}

/// 错误条：一行文字，留在原处，等下一次成功时消失。
class NoticeBar extends StatelessWidget {
  const NoticeBar(this.text, {super.key, this.onClose, this.floating = false});

  final String text;

  /// 点一下关掉。
  final VoidCallback? onClose;

  /// 浮在内容上面（放进 Stack 用）：底色不透明、带阴影，出现消失不挪动下面的终端或列表。
  final bool floating;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final tint = c.soft(c.danger);
    final bar = Container(
      margin: floating
          ? const EdgeInsets.symmetric(horizontal: 16)
          : const EdgeInsets.fromLTRB(16, 4, 16, 8),
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
      decoration: BoxDecoration(
        color: floating ? Color.alphaBlend(tint, c.card) : tint,
        borderRadius: BorderRadius.circular(Rd.input),
        boxShadow: floating
            ? [
                BoxShadow(
                  color: c.shadow,
                  blurRadius: 16,
                  offset: const Offset(0, 4),
                ),
              ]
            : null,
      ),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          ReiconView(Reicons.error, size: Ic.medium, color: c.danger),
          const SizedBox(width: 8),
          Expanded(
            child: Text(
              text,
              style: TextStyle(
                fontSize: Fs.small,
                height: Lh.code,
                color: c.danger,
              ),
            ),
          ),
        ],
      ),
    );
    if (onClose == null) return bar;
    return GestureDetector(
      behavior: HitTestBehavior.opaque,
      onTap: onClose,
      child: bar,
    );
  }
}

/// 发图片、文件的进度：第几张、传了多少。浮在内容上面（放进 Stack 用），出现和消失都不挪动列表或终端，
/// 终端也就不会因此改尺寸、让 agent 重排。
class UploadBar extends StatelessWidget {
  const UploadBar({
    super.key,
    required this.index,
    required this.count,
    required this.done,
    this.files = false,
  });

  /// 传的是文件还是图片，写在「正在发送」后面。
  final bool files;

  /// 正在传第几张（从 0 数）。
  final int index;
  final int count;

  /// 这一张传了多少，0 到 1。
  final double done;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    // 整体进度按张数摊开，多张时进度条一路走到底，不在每张开头跳回去
    final overall = count == 0 ? 0.0 : (index + done) / count;
    return IgnorePointer(
      child: Center(
        child: Container(
          width: 220,
          padding: const EdgeInsets.fromLTRB(12, 8, 12, 10),
          decoration: BoxDecoration(
            color: c.card,
            borderRadius: BorderRadius.circular(Rd.card),
            border: Border.all(color: c.line),
            boxShadow: [
              BoxShadow(
                color: c.shadow,
                blurRadius: 16,
                offset: const Offset(0, 4),
              ),
            ],
          ),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Row(
                children: [
                  Expanded(
                    child: Text(
                      files
                          ? context.l10n.uploadSendingFile(count, index + 1)
                          : context.l10n.uploadSendingImage(count, index + 1),
                      style: TextStyle(fontSize: Fs.small, color: c.text),
                    ),
                  ),
                  Text(
                    '${(done * 100).round()}%',
                    style: TextStyle(
                      fontSize: Fs.small,
                      color: c.muted,
                      fontFeatures: const [FontFeature.tabularFigures()],
                    ),
                  ),
                ],
              ),
              const SizedBox(height: 6),
              ClipRRect(
                borderRadius: BorderRadius.circular(Rd.small),
                child: LinearProgressIndicator(
                  value: overall,
                  minHeight: 3,
                  color: c.accent,
                  backgroundColor: c.fill,
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// 一次性的提示（剪贴板是空的、发送失败……）过一会儿自己消失，不一直挡在输入框上面。
const noticeLife = Duration(seconds: 4);

/// 终端标题里 agent 自己加的状态符号（Claude 的 ✳、转圈的盲文字符）。界面另有状态图标，标题里不再重复。
String cleanTitle(String title) {
  final trimmed = title.replaceFirst(RegExp(r'^[\s⠀-⣿︎️✳✶✻✽✢·*⏺●○◐◓◑◒]+'), '');
  return trimmed.trim().isEmpty ? title.trim() : trimmed.trim();
}

/// 用户目录换成 ~，路径短一截。
String tildePath(String path) =>
    path.replaceFirst(RegExp(r'^/Users/[^/]+(?=/|$)'), '~');

/// 文件大小，按 1024 进位：12 B、3.4 KB、5.6 MB。
String formatBytes(int n) {
  if (n < 1024) return '$n B';
  if (n < 1024 * 1024) return '${(n / 1024).toStringAsFixed(1)} KB';
  return '${(n / 1024 / 1024).toStringAsFixed(1)} MB';
}

/// 立即发送（Ctrl+Enter）的键帽：⌃ 和 ↩ 用两个 Material 图标拼，笔画和别的图标键一致；
/// 写成字符时两个符号都要退到别的字体，粗细、基线对不上。
class SendNowGlyph extends StatelessWidget {
  const SendNowGlyph({super.key, this.size = 18, this.color});

  final double size;
  final Color? color;

  @override
  Widget build(BuildContext context) {
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        ReiconView(Reicons.chevronUp, size: size * 0.85, color: color),
        ReiconView(Reicons.returnKey, size: size, color: color),
      ],
    );
  }
}

/// 页面内容让开横屏时刘海和圆角那两侧；页面底色照样铺满，顶栏、底栏自己让。
/// 竖向列表不替子项让左右（只把左右留白交给子项），整页的 body 都要包一层。
class SideSafe extends StatelessWidget {
  const SideSafe({super.key, required this.child});

  final Widget child;

  @override
  Widget build(BuildContext context) =>
      SafeArea(top: false, bottom: false, child: child);
}

/// 文件与历史共用的单行搜索框：固定 38 高度，避免加载转圈和清除键切换时抖动。
class PosseSearchField extends StatelessWidget {
  const PosseSearchField({
    super.key,
    required this.controller,
    required this.hintText,
    this.onChanged,
    this.onSubmitted,
    this.onClear,
    this.loading = false,
    this.autofocus = false,
    this.clearTooltip,
  });

  final TextEditingController controller;
  final String hintText;
  final ValueChanged<String>? onChanged;
  final ValueChanged<String>? onSubmitted;
  final VoidCallback? onClear;
  final bool loading;
  final bool autofocus;
  final String? clearTooltip;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return ValueListenableBuilder<TextEditingValue>(
      valueListenable: controller,
      builder: (context, value, _) {
        final hasText = value.text.trim().isNotEmpty;
        final hasSuffix = loading || hasText;
        return ConstrainedBox(
          constraints: const BoxConstraints(minHeight: 38),
          child: TextField(
            controller: controller,
            autofocus: autofocus,
            onChanged: onChanged,
            textInputAction: TextInputAction.search,
            onSubmitted: onSubmitted,
            maxLines: 1,
            inputFormatters: [FilteringTextInputFormatter.deny('\n')],
            textAlignVertical: TextAlignVertical.center,
            style: TextStyle(fontSize: Fs.body, color: c.text),
            decoration: InputDecoration(
              isDense: true,
              contentPadding: hasSuffix
                  ? EdgeInsets.zero
                  : const EdgeInsets.only(right: 12),
              hintText: hintText,
              prefixIcon: ReiconView(
                Reicons.search,
                size: Ic.medium,
                color: c.muted,
              ),
              prefixIconConstraints: const BoxConstraints.tightFor(
                width: 38,
                height: 38,
              ),
              suffixIconConstraints: const BoxConstraints.tightFor(
                width: 38,
                height: 38,
              ),
              suffixIcon: loading
                  ? const Center(widthFactor: 1, child: HexSpinner())
                  : hasText
                  ? IconButton(
                      tooltip: clearTooltip ?? context.l10n.historyClearSearch,
                      padding: EdgeInsets.zero,
                      icon: ReiconView(
                        Reicons.closeCircle,
                        size: Ic.medium,
                        color: c.faint,
                      ),
                      onPressed:
                          onClear ??
                          () {
                            controller.clear();
                            onChanged?.call('');
                          },
                    )
                  : null,
            ),
          ),
        );
      },
    );
  }
}

/// 机器人权限与沙箱边界紧凑徽标（与桌面端 4 档预设口径一致：只读 / 需审批 / 工作区 / 自动）。
/// 权限为空时不渲染，确保未带权限字段的旧数据或精简卡片不受影响。
class BotPolicyBadge extends StatelessWidget {
  const BotPolicyBadge({
    super.key,
    required this.permission,
    this.sandbox = '',
  });

  final String permission;
  final String sandbox;

  @override
  Widget build(BuildContext context) {
    final perm = permission.trim().toLowerCase();
    if (perm.isEmpty) return const SizedBox.shrink();
    final sbx = sandbox.trim().toLowerCase();
    final c = PosseColors.of(context);
    final l = context.l10n;
    final (String label, Color bg, Color fg) = switch (perm) {
      'readonly' => (l.botPermReadOnly, c.soft(c.sky), c.sky),
      'skip' when sbx == 'workspace' => (
        l.botPermWorkspace,
        c.soft(c.sage),
        c.sage,
      ),
      'skip' => (l.botPermSkip, c.fill, c.muted),
      _ => (l.botPermAsk, c.soft(c.honey), c.honey),
    };
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
      decoration: BoxDecoration(
        color: bg,
        borderRadius: BorderRadius.circular(Rd.small),
      ),
      child: Text(
        label,
        maxLines: 1,
        overflow: TextOverflow.ellipsis,
        style: TextStyle(
          fontSize: Fs.tiny,
          fontWeight: Fw.medium,
          color: fg,
        ),
      ),
    );
  }
}
