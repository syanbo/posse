import 'dart:math' as math;
import 'dart:ui';

import 'events.dart';
import 'viewport.dart';

const deskSlop = 12.0;
const deskLongPress = Duration(milliseconds: 300);
const deskMultiTap = Duration(milliseconds: 400);
const deskMultiTapPx = 24.0;

/// 双指滚动的最小平移门槛；低于此值保持采样，避免破坏双指轻点右键。
const deskScrollClassifyPx = 10.0;

/// 保留旧常量别名，等价于 [deskScrollClassifyPx]。
const deskClassifyPx = deskScrollClassifyPx;

/// 强径向单指拉动时的滚动暂缓上限，留出驻留指皮肤微移余量，避免截胡单指锚定缩放。
const deskScrollDeferPx = 20.0;

/// 双指协同反向捏合的间距变化门槛，紧凑保留小握距内捏行程。
const deskZoomBilateralPx = 17.0;

/// 单指独动或半帧落差下的缩放间距门槛，防止快速双指滚动半帧误锁缩放。
const deskZoomUnilateralPx = 32.0;

/// 缩放判定要求间距变化严格主导中点平移的最小倍率。
const deskZoomDominance = 1.25;

/// 判定为强径向拉动（暂缓锁定滚动）的间距与平移最小倍率。
const deskScrollDominanceRatio = 1.20;

/// 双指同向滚动否决缩放的最小单指有效位移与最大夹角余弦（约 36.9°）。
const deskCoDirMinFingerPx = 6.0;
const deskCoDirMinCos = 0.80;

/// 视口缩放上下限视觉容差，对齐主界面 1.01 隐藏缩放 HUD 的阈值。
const deskZoomBoundEps = 0.01;

/// 按住拖到离视图边缘这个距离以内时，视口跟着挪。
const deskEdgePx = 36.0;

/// 手指贴着边缘时，视口每秒移动的整屏比例。
const deskEdgeSpeed = 0.5;

/// 触控板模式的指针加速：手指速度（逻辑像素/秒）在慢、快两档之间时，倍数从 1 线性升到最大。
const deskPointerSlow = 150.0;
const deskPointerFast = 1500.0;
const deskPointerMaxGain = 2.5;

/// 触控板计算瞬时速度的最小有效时间间隔，防止批处理微间隔把抖动放大到最高倍率。
const deskPointerMinDt = Duration(milliseconds: 6);
const _deskPointerSpeedAlpha = 0.35;
const _deskPointerSpeedResetGap = Duration(milliseconds: 80);

/// 抬指防漂移窗口：松手前这段时间内的指腹滚动微位移会被识别并回退到停稳位置。
const deskLiftWindow = Duration(milliseconds: 45);
const deskLiftMaxPx = 10.0;
// 60Hz 屏幕偶发合并一帧约 33ms，停顿阈值取 40ms 避免把单帧丢帧误判为停稳。
const _deskLiftPauseGap = Duration(milliseconds: 40);
const _deskLiftCreepSpeed = 60.0;
const _deskLiftSpikeSpeed = 120.0;
const _deskLiftHistoryKeep = Duration(milliseconds: 200);

/// 触控板模式拖动中松手后，左键再按住这么久：手指放回来接着拖，屏幕小也能拖得远。
const deskDragGrace = Duration(seconds: 1);

/// 松手后滚轮速度的时间常数，约 0.7 秒收完。
const deskFlickTau = 0.18;
const deskFlickStop = 20.0;

class DeskSample {
  const DeskSample(this.a, this.b, this.time);

  final Offset a;
  final Offset b;
  final Duration time;

  double get span => (a - b).distance;
  Offset get centroid => (a + b) / 2;
}

/// 用连续双指协同权重、同向滚动否决与径向主导延迟窗口区分双指滚动和捏合缩放。
/// 仍处采样期时返回 null；一旦定性，本次双指手势不再切换。
DeskTwoFinger? classifyTwoFinger(
  List<DeskSample> samples, {
  double currentZoom = deskMinZoom,
  bool zoomEnabled = true,
}) {
  if (samples.length < 2) return null;
  final first = samples.first;
  final last = samples.last;
  final pan = (last.centroid - first.centroid).distance;
  if (!zoomEnabled) {
    return pan > deskScrollClassifyPx ? DeskTwoFinger.scroll : null;
  }

  final d1 = last.a - first.a;
  final d2 = last.b - first.b;
  final len1 = d1.distance;
  final len2 = d2.distance;
  final dMin = math.min(len1, len2);
  final cosAlpha = (len1 > 0 && len2 > 0)
      ? ((d1.dx * d2.dx + d1.dy * d2.dy) / (len1 * len2)).clamp(-1.0, 1.0)
      : 0.0;

  final deltaSpan = last.span - first.span;
  final absSpan = deltaSpan.abs();

  final coDirectional =
      dMin >= deskCoDirMinFingerPx && cosAlpha >= deskCoDirMinCos;
  final zoomBlocked =
      (currentZoom <= deskMinZoom + deskZoomBoundEps && deltaSpan < 0) ||
      (currentZoom >= deskMaxZoom - deskZoomBoundEps && deltaSpan > 0);

  // 明确的双指对称反向对捏撞上缩放上下限时锁入 zoom 静默夹紧，绝不误滚页面。
  if (zoomBlocked &&
      dMin >= deskCoDirMinFingerPx &&
      cosAlpha <= -0.25 &&
      absSpan > deskZoomBilateralPx &&
      absSpan > pan * deskZoomDominance) {
    return DeskTwoFinger.zoom;
  }

  if (!coDirectional && !zoomBlocked) {
    final angleWeight = ((0.75 - cosAlpha) / 0.75).clamp(0.0, 1.0);
    final bPinch = dMin * angleWeight;
    final tau = (bPinch / 8.0).clamp(0.0, 1.0);
    final spanThreshold =
        deskZoomUnilateralPx -
        (deskZoomUnilateralPx - deskZoomBilateralPx) * tau;
    if (absSpan > spanThreshold && absSpan > pan * deskZoomDominance) {
      return DeskTwoFinger.zoom;
    }
  }

  if (pan > deskScrollClassifyPx) {
    // 撞上下限时，仅在半帧未齐或已呈反向对捏时保留暂缓，避免半帧误把反向内捏锁成滚动。
    final canZoom =
        !zoomBlocked || dMin < deskCoDirMinFingerPx || cosAlpha <= -0.25;
    final radialAmbiguous =
        !coDirectional && canZoom && absSpan > pan * deskScrollDominanceRatio;
    if (!radialAmbiguous || pan > deskScrollDeferPx) {
      return DeskTwoFinger.scroll;
    }
  }
  return null;
}

enum DeskTwoFinger { scroll, zoom }

/// 将系统触控采样时间戳对齐到页面单调时钟，保留硬件真实采样间隔，
/// 避免 Flutter 同帧批处理把相邻 move 的间隔压成接近 0。
class DeskPointerClock {
  Duration? _offset;
  Duration _last = Duration.zero;

  Duration sample(Duration eventTimeStamp, Duration now) {
    if (eventTimeStamp <= Duration.zero) {
      if (now > _last) _last = now;
      return _last;
    }
    var offset = _offset;
    if (offset == null ||
        (eventTimeStamp - offset - now).abs() >
            const Duration(milliseconds: 500)) {
      offset = eventTimeStamp - now;
      _offset = offset;
    }
    var t = eventTimeStamp - offset;
    if (t < _last) t = _last;
    _last = t;
    return t;
  }
}

/// 手指在 [dt] 里走了 [distance] 逻辑像素时指针的倍数；无效或零间隔不触发加速。
double deskPointerGain(double distance, Duration dt) {
  final seconds = dt.inMicroseconds / 1e6;
  if (seconds <= 0) return 1.0;
  return deskPointerGainForSpeed(distance / seconds);
}

double deskPointerGainForSpeed(double speed) {
  final t = ((speed - deskPointerSlow) / (deskPointerFast - deskPointerSlow))
      .clamp(0.0, 1.0);
  return 1 + (deskPointerMaxGain - 1) * t;
}

enum _One { pending, panning, pointing, dragging }

enum _Two { sampling, scroll, zoom }

class _Finger {
  _Finger(this.x, this.y, this.downAt) : originX = x, originY = y;

  double x;
  double y;
  double originX;
  double originY;
  Duration downAt;

  double distanceFromOrigin() =>
      (Offset(x, y) - Offset(originX, originY)).distance;
}

class _Flick {
  _Flick(this.velocity, this.at);

  Offset velocity;
  Duration at;
}

class _PointStep {
  const _PointStep({
    required this.time,
    required this.dx,
    required this.dy,
    required this.cursorBefore,
    required this.speedBefore,
  });

  final Duration time;
  final double dx;
  final double dy;
  final DeskPoint cursorBefore;
  final double speedBefore;
}

/// 看桌面的手势：直接点按，或把屏幕当触控板（[trackpad]）。不读时钟，时间由调用方传入。
///
/// 触控板模式下单指滑动按相对位移移动 [cursor]，点按、右键、拖动、滚动都落在指针上，
/// 放大后视口跟着指针走，不再单指平移。拖动只认三指滑动，按中点走、不加速；
/// 全部松手后左键再按住 [deskDragGrace]，期间放回三指接着拖。
/// 一、两指开始普通操作前先松开左键；多指逐个落下或抬起时的抖动不算操作。
class DeskGestures {
  DeskGestures({
    required this.width,
    required this.height,
    required this.aspect,
    required this.onEvent,
    this.onArm,
    this.onThreeFingerTap,
    this.zoomAtCursor = false,
    this.zoomEnabled = true,
  });

  double width;
  double height;
  double aspect;
  final void Function(DeskEvent event) onEvent;

  /// 即将按下左键开始拖动时调用一次：长按满 300 ms，或触控板模式开始拖动。界面用来给轻触感。
  final void Function()? onArm;

  /// 三指同时轻点（未滑动、未触发拖动、总时长短于 [deskLongPress]）且全部抬起时触发，不向 Mac 发事件。
  final void Function()? onThreeFingerTap;

  /// 为真时（独立触控板），双指捏合始终围绕当前远端指针位置缩放，不把触控板局部坐标映射成画面坐标。
  bool zoomAtCursor;

  /// 为假时禁用本地双指缩放（如 PiP 小窗强制锁死 1x 视口），双指移动只判滚动。
  final bool zoomEnabled;
  final viewport = DeskViewport();

  final Map<int, _Finger> _fingers = {};
  var _trackpad = false;

  /// 触控板模式下 Mac 指针在整屏上的位置。Mac 不报指针在哪，从画面中间开始。
  DeskPoint cursor = const DeskPoint(0.5, 0.5);
  Duration? _moveAt;
  double? _pointerSpeed;
  final _pointSteps = <_PointStep>[];

  /// 拖动中松手的时刻，左键还按着。
  Duration? _graceFrom;

  /// 触控板模式下手指按着左键在拖。
  var _pad = false;

  /// 拖动中上一次的手指中点。手指数变了重新记，免得中点跳一下指针跟着跳。
  Offset? _padFrom;

  /// 这一下是松手后放回来接着拖的，没滑就抬起是轻点，松开左键。
  var _resumed = false;

  /// 这次放上来后有手指滑过 slop。
  var _padMoved = false;
  _One? _one;
  int? _oneId;
  bool _armed = false;
  _Two? _two;
  int? _twoIdA;
  int? _twoIdB;
  Duration? _unilateralZoomAt;
  var _samples = <DeskSample>[];
  double _zoom0 = 1;
  double _zoomBaseSpan = 1;
  DeskPoint? _focal;
  Offset? _zoomAnchor;
  Offset? _scrollFrom;
  _Flick? _flick;
  Duration? _edgeAt;
  var _ignore = false;

  /// 触控板模式三指按下、还没滑开时的中点。滑过 slop 开始拖动。
  Offset? _three;

  /// 单次触摸周期（从 0 指落起到全部抬起）内的三指轻点检测状态。
  var _touchPeak = 0;
  Duration? _touchStart;
  var _touchMoved = false;
  var _touchDragged = false;
  var _touchCancelled = false;

  int _clicks = 0;
  Offset? _lastTapScreen;

  Duration _lastTapTime = Duration.zero;

  bool get trackpad => _trackpad;

  /// 手指按着时不换模式，免得一个手势前后两种算法。
  set trackpad(bool on) {
    if (_fingers.isEmpty && _trackpad != on) {
      _releaseGrace();
      _trackpad = on;
    }
  }

  /// 指针在视图里的位置。
  Offset get cursorView => deskViewPoint(cursor, fit, viewport);

  bool get needsTick =>
      _fingers.isNotEmpty || _flick != null || _graceFrom != null;

  /// 左键按着：拖动中，或触控板模式松手后还在等手指放回来。
  bool get buttonHeld => _one == _One.dragging || _pad || _graceFrom != null;

  /// 松手等续拖时还剩的比例，1 到 0；不在等时是 null。
  double? graceLeft(Duration now) {
    final from = _graceFrom;
    if (from == null) return null;
    final left = 1 - (now - from).inMicroseconds / deskDragGrace.inMicroseconds;
    return left.clamp(0.0, 1.0);
  }

  bool get dragging => _one == _One.dragging;

  int? get dragPointer => dragging ? _oneId : null;

  DeskFrame get fit => fitContain(width, height, aspect);

  void resize(double width, double height, double aspect) {
    this.width = width;
    this.height = height;
    this.aspect = aspect;
  }

  void down(int id, double x, double y, Duration time) {
    final grace = _graceFrom;
    if (grace != null && time - grace > deskDragGrace) _releaseGrace();
    if (_fingers.isEmpty) {
      _touchPeak = 0;
      _touchStart = time;
      _touchMoved = false;
      _touchDragged = false;
      _touchCancelled = false;
    }
    _fingers[id] = _Finger(x, y, time);
    if (_fingers.length > _touchPeak) _touchPeak = _fingers.length;
    if (_ignore) return;
    _flick = null;
    if (_pad) {
      _touchDragged = true;
      _preparePadRemainder(time);
      _padFrom = _centroid();
      if (_fingers.length > 3) {
        _clearPad();
        onEvent(DeskDragEvent(DeskDragPhase.up, cursor));
        _ignore = true;
      }
      return;
    }
    // 三指的 down 逐个到来；先辨认手指数，不能第一指落下就接着拖。
    if (_graceFrom != null && _fingers.length == 3) {
      _touchDragged = true;
      _endTwo(time, still: false, abandon: true);
      _clearOne();
      _graceFrom = null;
      _pad = true;
      _resumed = true;
      _padMoved = false;
      _padFrom = _centroid();
      return;
    }
    if (_fingers.length > 2) {
      _endTwo(time, still: false, abandon: true);
      _cancelOne();
      // 触控板模式三指拖动，其余三指以上不认
      if (_trackpad && _fingers.length == 3) {
        _three = _centroid();
      } else {
        _three = null;
        _ignore = true;
      }
      return;
    }
    if (_fingers.length == 1) {
      // 触控板模式整块视图都是触控板，留空的地方也认
      if (!_trackpad && _map(x, y) == null) return;
      _one = _One.pending;
      _oneId = id;
      _armed = false;
      _edgeAt = null;
      _moveAt = time;
      _pointerSpeed = null;
      _pointSteps.clear();
      return;
    }
    if (!_trackpad && !_anyOnPicture()) return;
    _cancelOne();
    _beginTwo(time);
  }

  void move(int id, double x, double y, Duration time) {
    final finger = _fingers[id];
    if (finger == null) return;
    final dx = x - finger.x;
    final dy = y - finger.y;
    finger.x = x;
    finger.y = y;
    if (finger.distanceFromOrigin() > deskSlop) _touchMoved = true;
    if (_ignore) return;
    if (_pad) {
      if (_fingers.length == 3) {
        if (finger.distanceFromOrigin() > deskSlop) _padMoved = true;
        _padStep(time);
        return;
      }
      if (_pairStill()) return;
      _clearPad();
      onEvent(DeskDragEvent(DeskDragPhase.up, cursor));
    }
    if (_graceFrom != null) {
      if (_pairStill()) return;
      _releaseGrace();
    }
    if (_three case final from?) {
      if ((_centroid() - from).distance <= deskSlop) return;
      _three = null;
      _startPad(from, time);
      return;
    }
    if (_two != null) {
      _pushSample(time);
      return;
    }
    if (_oneId != id || _one == null) return;
    if (_one == _One.pending) {
      if (finger.distanceFromOrigin() <= deskSlop) return;
      if (_trackpad) {
        _one = _One.pointing;
        _nudge(
          finger.x - finger.originX,
          finger.y - finger.originY,
          time,
          recordLift: true,
        );
        onEvent(DeskPointEvent(cursor));
        return;
      } else if (_armed || time - finger.downAt >= deskLongPress) {
        _armHold();
        _startDrag(finger, time);
      } else {
        _one = _One.panning;
        // 越过阈值的那一下要把按下之后的位移算进去，不能只算最后一小段。
        _panBy(finger.x - finger.originX, finger.y - finger.originY);
        return;
      }
    }
    if (_one == _One.panning) {
      _panBy(dx, dy);
    } else if (_one == _One.pointing) {
      _nudge(dx, dy, time, recordLift: true);
      onEvent(DeskPointEvent(cursor));
    } else if (_one == _One.dragging) {
      onEvent(DeskDragEvent(DeskDragPhase.move, _dragPoint(finger)));
    }
  }

  void up(int id, double x, double y, Duration time) {
    final finger = _fingers[id];
    if (finger == null) return;
    finger.x = x;
    finger.y = y;
    if (finger.distanceFromOrigin() > deskSlop) _touchMoved = true;
    if (_pad) {
      _touchDragged = true;
      if (_fingers.length == 3 && finger.distanceFromOrigin() > deskSlop) {
        _padMoved = true;
      }
      _fingers.remove(id);
      _preparePadRemainder(time);
      if (_fingers.isNotEmpty) {
        _padFrom = _centroid();
        return;
      }
      _endPad(time);
      _ignore = false;
      _finishTouchCycle(time);
      return;
    }
    _releaseGrace();
    if (_three != null) {
      // 三指还没滑开就抬起一根：不向 Mac 发事件，但保留整轮周期以识别三指轻点。
      _fingers.remove(id);
      _three = null;
      _ignore = _fingers.isNotEmpty;
      if (_fingers.isEmpty) _finishTouchCycle(time);
      return;
    }
    if (_two != null) {
      // 抬手的位置也算进这段移动，不然最后一下过了 10 像素还按轻点处理。
      _pushSample(time);
      _endTwo(time, still: _pairStill());
      _fingers.remove(id);
      if (_fingers.isEmpty) {
        _ignore = false;
        _finishTouchCycle(time);
      }
      return;
    }
    _fingers.remove(id);
    if (_oneId == id) _endOne(finger, time);
    if (_fingers.isEmpty) {
      _ignore = false;
      _finishTouchCycle(time);
    }
  }

  void cancel(int id, Duration time) {
    final finger = _fingers.remove(id);
    _touchCancelled = true;
    _releaseGrace();
    if (_pad) {
      _clearOne();
      _endTwo(time, still: false, abandon: true);
      _clearPad();
      onEvent(DeskDragEvent(DeskDragPhase.up, cursor));
      _ignore = _fingers.isNotEmpty;
      return;
    }
    if (_three != null) {
      _three = null;
      _ignore = _fingers.isNotEmpty;
      return;
    }
    if (_two != null) {
      _endTwo(time, still: false, abandon: true);
    } else if (finger != null && _oneId == id && _one == _One.dragging) {
      onEvent(DeskDragEvent(DeskDragPhase.up, _dragPoint(finger)));
      _clearOne();
    } else if (_oneId == id) {
      _clearOne();
    }
    if (_fingers.isEmpty) _ignore = false;
  }

  /// 若当前正处于松手续拖宽限期，立即释放左键。跨主舞台/独立触控板切换或暂停时调用。
  void releaseGrace() => _releaseGrace();

  void _finishTouchCycle(Duration time) {
    final start = _touchStart;
    final fire =
        _touchPeak == 3 &&
        !_touchMoved &&
        !_touchDragged &&
        !_touchCancelled &&
        start != null &&
        time - start < deskLongPress;
    _touchPeak = 0;
    _touchStart = null;
    _touchMoved = false;
    _touchDragged = false;
    _touchCancelled = false;
    if (fire) onThreeFingerTap?.call();
  }

  /// 长按计时、边缘跟手、松手后的惯性。视图没有新的指针事件时也要调用。
  void advance(Duration time) {
    if (_one == _One.pending && !_armed && !_trackpad) {
      final finger = _fingers[_oneId];
      if (finger != null && time - finger.downAt >= deskLongPress) {
        _armHold();
      }
    }
    if (_one == _One.dragging) {
      final finger = _fingers[_oneId];
      if (finger != null && _edgePan(finger, time)) {
        onEvent(DeskDragEvent(DeskDragPhase.move, _dragPoint(finger)));
      }
    }
    final grace = _graceFrom;
    if (grace != null && time - grace > deskDragGrace) _releaseGrace();
    _tickFlick(time);
  }

  void _releaseGrace() {
    if (_graceFrom == null) return;
    _graceFrom = null;
    onEvent(DeskDragEvent(DeskDragPhase.up, cursor));
  }

  /// 触控板模式在指针处按下左键，指针再从 [from] 跟到手指现在的中点。
  void _startPad(Offset from, Duration time) {
    _touchDragged = true;
    onArm?.call();
    _revealCursor();
    _pad = true;
    _resumed = false;
    _padMoved = true;
    _padFrom = from;
    onEvent(DeskDragEvent(DeskDragPhase.down, cursor));
    _padStep(time);
  }

  void _padStep(Duration time) {
    final c = _centroid();
    final d = c - (_padFrom ?? c);
    _padFrom = c;
    if (d == Offset.zero) return;
    _nudge(d.dx, d.dy, time, accelerate: false);
    onEvent(DeskDragEvent(DeskDragPhase.move, cursor));
  }

  /// 手指全抬起：放回来没滑过是轻点，松开左键；否则等手指放回来。
  void _endPad(Duration time) {
    final release = _resumed && !_padMoved;
    _clearPad();
    if (release) {
      onEvent(DeskDragEvent(DeskDragPhase.up, cursor));
    } else {
      _graceFrom = time;
    }
  }

  // 抬指事件逐个到来：先为剩余手指建立普通手势基线，滑开后才释放拖动。
  void _preparePadRemainder(Duration time) {
    _clearOne();
    _endTwo(time, still: false, abandon: true);
    for (final finger in _fingers.values) {
      finger.originX = finger.x;
      finger.originY = finger.y;
      finger.downAt = time;
    }
    if (_fingers.length == 1) {
      _one = _One.pending;
      _oneId = _fingers.keys.single;
      _moveAt = time;
    } else if (_fingers.length == 2) {
      _beginTwo(time);
    }
  }

  void _clearPad() {
    _pad = false;
    _padFrom = null;
    _resumed = false;
    _padMoved = false;
  }

  void _beginTwo(Duration time) {
    final ids = _fingers.keys.take(2).toList(growable: false);
    if (ids.length < 2) return;
    _two = _Two.sampling;
    _twoIdA = ids[0];
    _twoIdB = ids[1];
    _unilateralZoomAt = null;
    _samples = [];
    _zoom0 = viewport.zoom;
    _zoomBaseSpan = 1.0;
    _scrollFrom = null;
    _focal = null;
    _zoomAnchor = null;
    _pushSample(time);
  }

  void _pushSample(Duration time) {
    if (_two == null) return;
    final idA = _twoIdA;
    final idB = _twoIdB;
    if (idA == null || idB == null) return;
    final fingerA = _fingers[idA];
    final fingerB = _fingers[idB];
    if (fingerA == null || fingerB == null) return;
    final sample = DeskSample(
      Offset(fingerA.x, fingerA.y),
      Offset(fingerB.x, fingerB.y),
      time,
    );
    // 同帧逐指事件共用同一采样时间戳，原地合并避免半帧残影和尾部 dt == 0。
    if (_samples.length >= 2 && _samples.last.time == time) {
      _samples[_samples.length - 1] = sample;
    } else {
      _samples.add(sample);
    }
    if (_two == _Two.sampling) {
      final kind = classifyTwoFinger(
        _samples,
        currentZoom: viewport.zoom,
        zoomEnabled: zoomEnabled,
      );
      if (kind == DeskTwoFinger.zoom && _samples.length >= 2) {
        final first = _samples.first;
        final last = _samples.last;
        final unilateral =
            math.min((last.a - first.a).distance, (last.b - first.b).distance) <
            deskCoDirMinFingerPx;
        // 60Hz 高速甩滑单帧单指位移可超过 32pt；单指缩放需跨时间戳确认另一指未在同帧跟进。
        if (unilateral) {
          final seenAt = _unilateralZoomAt;
          if (seenAt == null || time <= seenAt) {
            _unilateralZoomAt = seenAt ?? time;
            return;
          }
        }
      }
      _unilateralZoomAt = null;
      if (kind != null) {
        _lockTwo(kind);
        return;
      }
    }
    if (_two == _Two.scroll) _emitScrollStep();
    if (_two == _Two.zoom) _applyZoom();
  }

  void _lockTwo(DeskTwoFinger kind) {
    _two = kind == DeskTwoFinger.zoom ? _Two.zoom : _Two.scroll;
    if (_two == _Two.zoom) {
      _zoom0 = viewport.zoom;
      _zoomBaseSpan = math.max(1.0, _samples.last.span);
      if (zoomAtCursor) {
        _focal = cursor;
        _zoomAnchor = cursorView;
      } else {
        // 用锁定当刻中点做精确仿射逆变换，确保锁定帧缩放与平移均零跳变，且黑边中点不退化。
        final c = _samples.last.centroid;
        final frame = fit;
        if (frame.width > 0 && frame.height > 0 && viewport.zoom > 0) {
          _focal = DeskPoint(
            viewport.panX +
                (c.dx - frame.left) / (frame.width * viewport.zoom),
            viewport.panY +
                (c.dy - frame.top) / (frame.height * viewport.zoom),
          );
        }
      }
      _applyZoom();
    } else {
      _emitScrollFromStart();
    }
  }

  void _applyZoom() {
    if (_samples.isEmpty) return;
    final base = math.max(1.0, _zoomBaseSpan);
    final span = _samples.last.span;
    final rawZoom = _zoom0 * (span / base);
    final clampedZoom = rawZoom.clamp(deskMinZoom, deskMaxZoom);
    viewport.zoom = clampedZoom;
    // 触达上下限夹紧时动态重对齐基准间距，避免过捏后反向回拉出现空程死区。
    if (rawZoom != clampedZoom && span >= 1.0) {
      _zoom0 = clampedZoom;
      _zoomBaseSpan = span;
    }
    final focal = _focal;
    final c = zoomAtCursor
        ? (_zoomAnchor ?? cursorView)
        : _samples.last.centroid;
    final frame = fit;
    if (focal != null && frame.width > 0 && frame.height > 0) {
      viewport.panX =
          focal.x - (c.dx - frame.left) / (frame.width * viewport.zoom);
      viewport.panY =
          focal.y - (c.dy - frame.top) / (frame.height * viewport.zoom);
    }
    viewport.clamp();
  }

  void _emitScrollFromStart() {
    if (_samples.length < 2) return;
    final a = _samples.first.centroid;
    final b = _samples.last.centroid;
    _revealCursor();
    final at = _trackpad ? cursor : _pointAt(a.dx, a.dy);
    onEvent(DeskPointEvent(at));
    _scrollFrom = b;
    final d = b - a;
    if (d.distance == 0) return;
    onEvent(DeskScrollEvent(d.dx, d.dy, inertia: false));
  }

  void _emitScrollStep() {
    final c = _samples.last.centroid;
    final from = _scrollFrom ?? c;
    _scrollFrom = c;
    final d = c - from;
    if (d.distance == 0) return;
    onEvent(DeskScrollEvent(d.dx, d.dy, inertia: false));
  }

  void _endTwo(Duration time, {required bool still, bool abandon = false}) {
    // 还没到滚动或缩放门槛就抬手：两指都在 slop 里才是右键，再大一点的晃动直接丢掉。
    if (!abandon && _two == _Two.sampling && still) _rightClick();
    if (!abandon && _two == _Two.scroll) _startFlick(time);
    _two = null;
    _twoIdA = null;
    _twoIdB = null;
    _unilateralZoomAt = null;
    _samples = [];
    _zoomBaseSpan = 1.0;
    _scrollFrom = null;
    _focal = null;
    _zoomAnchor = null;
  }

  void _rightClick() {
    final pts = _fingers.values.take(2).toList();
    if (pts.isEmpty) return;
    var x = 0.0, y = 0.0;
    for (final finger in pts) {
      x += finger.x;
      y += finger.y;
    }
    _revealCursor();
    final point = _trackpad ? cursor : _map(x / pts.length, y / pts.length);
    if (point == null) return;
    onEvent(DeskRightClickEvent(point));
  }

  void _startFlick(Duration time) {
    if (_samples.length < 2) return;
    final last = _samples.last;
    DeskSample? early;
    // 排除末尾样本本身，防止前序间隔大于 100ms 时误命中 last 导致 dt == 0 吞掉惯性。
    for (var i = 0; i < _samples.length - 1; i++) {
      final sample = _samples[i];
      if (sample.time < last.time &&
          last.time - sample.time <= const Duration(milliseconds: 100)) {
        early = sample;
        break;
      }
    }
    early ??= _samples[_samples.length - 2];
    final dt = (last.time - early.time).inMicroseconds / 1e6;
    if (dt <= 0.001) return;
    final velocity = (last.centroid - early.centroid) / dt;
    if (velocity.distance < deskFlickStop) return;
    _flick = _Flick(velocity, time);
  }

  void _tickFlick(Duration time) {
    final flick = _flick;
    if (flick == null) return;
    var dt = (time - flick.at).inMicroseconds / 1e6;
    if (dt <= 0) return;
    if (dt > 0.05) dt = 0.05;
    final step = flick.velocity * dt;
    onEvent(DeskScrollEvent(step.dx, step.dy, inertia: true));
    flick.velocity *= math.exp(-dt / deskFlickTau);
    flick.at = time;
    if (flick.velocity.distance < deskFlickStop) _flick = null;
  }

  void _endOne(_Finger finger, Duration time) {
    if (_one == _One.dragging) {
      onEvent(DeskDragEvent(DeskDragPhase.up, _dragPoint(finger)));
    } else if (_one == _One.pointing) {
      _stabilizeLiftOff(time);
    } else if (_one == _One.pending &&
        finger.distanceFromOrigin() <= deskSlop) {
      _tap(finger.x, finger.y, time);
    }
    _clearOne();
  }

  void _tap(double x, double y, Duration time) {
    _revealCursor();
    final point = _trackpad ? cursor : _map(x, y);
    if (point == null) return;
    final screen = _trackpad ? cursorView : Offset(x, y);
    final last = _lastTapScreen;
    final near =
        last != null &&
        time - _lastTapTime <= deskMultiTap &&
        (screen - last).distance <= deskMultiTapPx;
    _clicks = near ? _clicks + 1 : 1;
    _lastTapScreen = screen;
    _lastTapTime = time;
    onEvent(DeskTapEvent(point, _clicks));
  }

  void _armHold() {
    if (_armed) return;
    _armed = true;
    onArm?.call();
  }

  void _startDrag(_Finger finger, Duration time) {
    _touchDragged = true;
    _one = _One.dragging;
    _edgeAt = time;
    // 越过 slop 时手指已经离开原点。按下记落下的位置，这一下的移动另发。
    onEvent(
      DeskDragEvent(
        DeskDragPhase.down,
        _pointAt(finger.originX, finger.originY),
      ),
    );
  }

  Offset _centroid() {
    var x = 0.0, y = 0.0;
    for (final f in _fingers.values) {
      x += f.x;
      y += f.y;
    }
    final n = _fingers.isEmpty ? 1 : _fingers.length;
    return Offset(x / n, y / n);
  }

  void _cancelOne() {
    final finger = _fingers[_oneId];
    if (_one == _One.dragging && finger != null) {
      onEvent(DeskDragEvent(DeskDragPhase.up, _dragPoint(finger)));
    }
    _clearOne();
  }

  void _clearOne() {
    _one = null;
    _oneId = null;
    _armed = false;
    _edgeAt = null;
    _pointerSpeed = null;
    _pointSteps.clear();
  }

  void _panBy(double dx, double dy) {
    final frame = fit;
    if (frame.width <= 0 || frame.height <= 0) return;
    final zoom = viewport.zoom;
    viewport.panX -= dx / (frame.width * zoom);
    viewport.panY -= dy / (frame.height * zoom);
    viewport.clamp();
  }

  /// 触控板模式：手指移动 (dx, dy) 逻辑像素，指针按平滑后的速度加速跟着走；拖动时不加速，
  /// 好对准放下的位置。放大时按看得见的画面换算，指针在屏幕上走的距离和缩放无关。
  void _nudge(
    double dx,
    double dy,
    Duration time, {
    bool accelerate = true,
    bool recordLift = false,
  }) {
    final frame = fit;
    if (frame.width <= 0 || frame.height <= 0) return;
    final prev = _moveAt ?? time;
    _moveAt = time;
    final prevSpeed = _pointerSpeed ?? 0.0;
    final before = cursor;
    final gain = accelerate ? _smoothedPointerGain(dx, dy, time - prev) : 1.0;
    final scale = gain / viewport.zoom;
    cursor = DeskPoint(
      (cursor.x + dx * scale / frame.width).clamp(0.0, 1.0),
      (cursor.y + dy * scale / frame.height).clamp(0.0, 1.0),
    );
    if (recordLift && (dx != 0 || dy != 0)) {
      _pointSteps.add(
        _PointStep(
          time: time,
          dx: dx,
          dy: dy,
          cursorBefore: before,
          speedBefore: prevSpeed,
        ),
      );
      final cutoff = time - _deskLiftHistoryKeep;
      while (_pointSteps.length > 2 && _pointSteps[1].time < cutoff) {
        _pointSteps.removeAt(0);
      }
    }
    _followCursor();
  }

  double _smoothedPointerGain(double dx, double dy, Duration dt) {
    final dist = Offset(dx, dy).distance;
    if (dist <= 0) return 1.0;
    if (dt <= Duration.zero) {
      return deskPointerGainForSpeed(_pointerSpeed ?? 0.0);
    }
    final effDt = dt < deskPointerMinDt ? deskPointerMinDt : dt;
    final instant = dist / (effDt.inMicroseconds / 1e6);
    final prev = _pointerSpeed;
    final smoothed = prev == null || dt > _deskPointerSpeedResetGap
        ? instant
        : prev * (1 - _deskPointerSpeedAlpha) +
              instant * _deskPointerSpeedAlpha;
    _pointerSpeed = smoothed;
    return deskPointerGainForSpeed(smoothed);
  }

  /// 抬指防漂移：松手前 [deskLiftWindow] 内若出现小幅指腹滚动漂移（停顿后再动、方向突折或近乎静止后突跳），
  /// 将指针回退到抬指前的停稳位置并补发一次落点，避免「对准后一抬手又飘走」，同时保留连续匀速慢拖。
  void _stabilizeLiftOff(Duration upTime) {
    if (_pointSteps.length < 2) return;
    var tailStart = _pointSteps.length;
    var tailPath = 0.0;
    var tailDx = 0.0;
    var tailDy = 0.0;
    for (var i = _pointSteps.length - 1; i >= 1; i--) {
      final step = _pointSteps[i];
      if (upTime - step.time > deskLiftWindow) break;
      final d = Offset(step.dx, step.dy).distance;
      if (tailPath + d > deskLiftMaxPx) break;
      tailPath += d;
      tailDx += step.dx;
      tailDy += step.dy;
      tailStart = i;
      // 停顿边界即为抬指尾段起点，避免把停顿前的有效微调吞进回退段。
      if (step.time - _pointSteps[i - 1].time >= _deskLiftPauseGap) break;
    }
    if (tailStart >= _pointSteps.length || tailPath <= 0) return;

    final firstTail = _pointSteps[tailStart];
    final prev = _pointSteps[tailStart - 1];
    final gap = firstTail.time - prev.time;
    final paused = gap >= _deskLiftPauseGap;
    var turned = false;
    final prevLen = Offset(prev.dx, prev.dy).distance;
    final tailLen = Offset(tailDx, tailDy).distance;
    if (prevLen > 0 && tailLen > 0) {
      final cosAngle =
          (prev.dx * tailDx + prev.dy * tailDy) / (prevLen * tailLen);
      turned = cosAngle < 0.5;
    }
    final tailSpan = upTime - prev.time;
    final tailSec =
        (tailSpan < deskPointerMinDt ? deskPointerMinDt : tailSpan)
            .inMicroseconds /
        1e6;
    final tailSpeed = tailPath / tailSec;
    final peelSpike =
        firstTail.speedBefore <= _deskLiftCreepSpeed &&
        tailSpeed >= math.max(_deskLiftSpikeSpeed, firstTail.speedBefore * 2.0);
    if (!paused && !turned && !peelSpike) return;

    final anchor = firstTail.cursorBefore;
    if (anchor.x != cursor.x || anchor.y != cursor.y) {
      cursor = anchor;
      _followCursor();
      onEvent(DeskPointEvent(cursor));
    }
  }

  /// 触控板模式下按在指针上之前先让它看得见：捏合缩放后指针可能在视口外面。
  void _revealCursor() {
    if (_trackpad) _followCursor();
  }

  /// 放大时指针离视图边缘不到 [deskEdgePx] 就挪视口，让指针一直看得见。
  void _followCursor() {
    final frame = fit;
    final zoom = viewport.zoom;
    if (zoom <= deskMinZoom || frame.width <= 0 || frame.height <= 0) return;
    final at = cursorView;
    viewport.panX += _overshoot(at.dx, width) / (frame.width * zoom);
    viewport.panY += _overshoot(at.dy, height) / (frame.height * zoom);
    viewport.clamp();
  }

  double _overshoot(double pos, double limit) {
    if (limit <= deskEdgePx * 2) return 0;
    if (pos < deskEdgePx) return pos - deskEdgePx;
    if (pos > limit - deskEdgePx) return pos - (limit - deskEdgePx);
    return 0;
  }

  bool _edgePan(_Finger finger, Duration time) {
    final prev = _edgeAt ?? time;
    _edgeAt = time;
    var dt = (time - prev).inMicroseconds / 1e6;
    if (dt <= 0) return false;
    if (dt > 0.05) dt = 0.05;
    final vx = _edgePush(finger.x, width);
    final vy = _edgePush(finger.y, height);
    if (vx == 0 && vy == 0) return false;
    final beforeX = viewport.panX;
    final beforeY = viewport.panY;
    viewport.panX += vx * deskEdgeSpeed * dt;
    viewport.panY += vy * deskEdgeSpeed * dt;
    viewport.clamp();
    return viewport.panX != beforeX || viewport.panY != beforeY;
  }

  double _edgePush(double pos, double limit) {
    if (limit <= deskEdgePx * 2) return 0;
    if (pos < deskEdgePx) return -((deskEdgePx - pos) / deskEdgePx);
    if (pos > limit - deskEdgePx) {
      return (pos - (limit - deskEdgePx)) / deskEdgePx;
    }
    return 0;
  }

  DeskPoint _dragPoint(_Finger finger) => _pointAt(finger.x, finger.y);

  DeskPoint _pointAt(double x, double y) {
    final mapped = _map(x, y);
    if (mapped != null) return mapped;
    final image = deskImageRect(fit, viewport);
    return _map(
          x.clamp(image.left, image.right),
          y.clamp(image.top, image.bottom),
        ) ??
        const DeskPoint(0, 0);
  }

  DeskPoint? _map(double x, double y) =>
      mapDesktop(x: x, y: y, fit: fit, viewport: viewport);

  bool _anyOnPicture() => _fingers.values.any((f) => _map(f.x, f.y) != null);

  bool _pairStill() =>
      _fingers.values.every((f) => f.distanceFromOrigin() <= deskSlop);
}
