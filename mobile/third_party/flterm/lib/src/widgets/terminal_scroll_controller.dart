import 'dart:math' as math;

import 'package:flutter/physics.dart';
import 'package:flutter/widgets.dart';
import 'package:libghostty/libghostty.dart' show TerminalScreen;
import 'package:meta/meta.dart';

/// Scroll controller for [TerminalView].
///
/// On the primary screen, scrolls through the scrollback buffer like
/// a normal [ScrollController]. On the alternate screen (vim, less),
/// scroll gestures are converted to cursor key input instead.
///
/// Created internally by [TerminalView] when not provided. Supply your
/// own to observe or control the scroll position programmatically.
///
/// ```dart
/// final scrollController = TerminalScrollController();
///
/// TerminalView(
///   controller: controller,
///   scrollController: scrollController,
/// );
///
/// // Jump to the top of scrollback.
/// scrollController.jumpTo(0);
/// ```
class TerminalScrollController extends ScrollController {
  var _activeScreen = TerminalScreen.primary;

  TerminalScrollController();

  /// The active terminal screen.
  TerminalScreen get activeScreen => _activeScreen;

  @internal
  set activeScreen(TerminalScreen value) {
    if (_activeScreen == value) return;
    _activeScreen = value;
    for (final position in positions) {
      (position as TerminalScrollPosition).activeScreen = value;
    }
  }

  @override
  TerminalScrollPosition createScrollPosition(
    ScrollPhysics physics,
    ScrollContext context,
    ScrollPosition? oldPosition,
  ) {
    return TerminalScrollPosition(
      physics: physics,
      context: context,
      oldPosition: oldPosition,
      activeScreen: _activeScreen,
    );
  }
}

/// Scroll position used by [TerminalScrollController].
///
/// Adapts to the active terminal screen. On the alternate screen,
/// accepts all scroll extents so gestures are never rejected. Saves
/// and restores the primary screen scroll offset across screen switches.
class TerminalScrollPosition extends ScrollPositionWithSingleContext {
  double? _savedPixels;
  TerminalScreen _activeScreen;

  TerminalScrollPosition({
    required super.physics,
    required super.context,
    required this._activeScreen,
    super.oldPosition,
  });

  TerminalScreen get activeScreen => _activeScreen;

  @internal
  set activeScreen(TerminalScreen value) {
    if (_activeScreen == value) return;
    if (value == .alternate && hasPixels) {
      _savedPixels = pixels;
    }
    _activeScreen = value;
    if (value == .primary && _savedPixels != null) {
      correctPixels(_savedPixels!);
      _savedPixels = null;
    }
  }

  @override
  bool applyContentDimensions(double minScrollExtent, double maxScrollExtent) {
    if (_activeScreen == .alternate) {
      return super.applyContentDimensions(
        double.negativeInfinity,
        double.infinity,
      );
    }
    return super.applyContentDimensions(minScrollExtent, maxScrollExtent);
  }
}

/// Posse: 备用屏下限制 iOS/Android 惯性滚动长尾，主屏完全透传父级物理特性。
///
/// 备用屏滚动边界是 ±∞，若沿用原生 ballistic 模拟，一次轻甩会持续发几十次鼠标滚轮
/// 导致 OpenCode / Codex 松手后继续猛跳。慢拖抬手直接停稳，快甩封顶到约半屏距离平滑刹停。
class TerminalAlternateScrollPhysics extends ScrollPhysics {
  /// 低于此抬手速度（pt/s）时不触发惯性，实现微调指哪停哪。
  static const double alternateMinFlingVelocity = 350.0;

  /// 备用屏单次惯性滑行的最大像素上限。
  static const double alternateMaxFlingDistance = 240.0;

  const TerminalAlternateScrollPhysics({super.parent});

  @override
  TerminalAlternateScrollPhysics applyTo(ScrollPhysics? ancestor) {
    return TerminalAlternateScrollPhysics(parent: buildParent(ancestor));
  }

  @override
  Simulation? createBallisticSimulation(
    ScrollMetrics position,
    double velocity,
  ) {
    if (position is! TerminalScrollPosition ||
        position.activeScreen != TerminalScreen.alternate) {
      return super.createBallisticSimulation(position, velocity);
    }

    // 父级禁止滚动（如 NeverScrollableScrollPhysics）时直接返回 null。
    final base = super.createBallisticSimulation(position, velocity);
    if (base == null) return null;

    final absVelocity = velocity.abs();
    if (absVelocity < alternateMinFlingVelocity) return null;

    final viewportCap = position.viewportDimension > 0
        ? position.viewportDimension * 0.45
        : alternateMaxFlingDistance;
    final cap = math.min(viewportCap, alternateMaxFlingDistance);
    final distance = ((absVelocity - alternateMinFlingVelocity) * 0.12).clamp(
      0.0,
      cap,
    );
    final tolerance = toleranceFor(position);
    if (distance < tolerance.distance || distance <= 0.0) return null;

    final endVelocity = math.min(
      math.max(tolerance.velocity, 1.0),
      absVelocity * 0.5,
    );
    return FrictionSimulation.through(
      position.pixels,
      position.pixels + velocity.sign * distance,
      velocity,
      velocity.sign * endVelocity,
    );
  }
}
