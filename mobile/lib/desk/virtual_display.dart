import 'dart:async';
import 'dart:math' as math;
import 'dart:ui' show Size;

/// 手机虚拟屏逻辑视口缩放密度。
/// 数值越大，macOS 逻辑分辨率越高，同屏可容纳更多窗口与内容；数值越小，界面元素越大越易单手点按。
enum DeskVirtualDensity {
  compact('compact', 1.0),
  standard('standard', 1.22),
  wide('wide', 1.48);

  const DeskVirtualDensity(this.id, this.scale);

  final String id;
  final double scale;
}

DeskVirtualDensity parseDeskVirtualDensity(Object? raw) {
  if (raw is String) {
    for (final d in DeskVirtualDensity.values) {
      if (d.id == raw) return d;
    }
  }
  return DeskVirtualDensity.standard;
}

/// 发送给 `desk.virtualDisplay` 的规格。宽高均为 0 表示销毁虚拟屏并还原物理主屏。
class DeskVirtualDisplaySpec {
  const DeskVirtualDisplaySpec({
    required this.width,
    required this.height,
    this.hiDPI = true,
    this.refreshRate = 60,
    this.primary = false,
  });

  const DeskVirtualDisplaySpec.destroy()
    : width = 0,
      height = 0,
      hiDPI = false,
      refreshRate = 0,
      primary = false;

  final int width;
  final int height;
  final bool hiDPI;
  final double refreshRate;
  final bool primary;

  bool get isDestroy => width == 0 && height == 0;

  Map<String, Object?> toJson() => {
    'width': width,
    'height': height,
    'hiDPI': hiDPI,
    if (refreshRate > 0) 'refreshRate': refreshRate,
    if (primary) 'primary': true,
  };

  @override
  bool operator ==(Object other) =>
      other is DeskVirtualDisplaySpec &&
      other.width == width &&
      other.height == height &&
      other.hiDPI == hiDPI &&
      other.refreshRate == refreshRate &&
      other.primary == primary;

  @override
  int get hashCode => Object.hash(width, height, hiDPI, refreshRate, primary);
}

int _even(double v) => math.max(2, (v / 2).round() * 2);

/// 根据手机当前逻辑视口尺寸与密度档位，计算符合 CoreGraphics 约束（偶数、保比例、安全范围）的虚拟屏逻辑宽高。
({int width, int height}) computePhoneVirtualDisplaySize(
  Size viewport, {
  DeskVirtualDensity density = DeskVirtualDensity.standard,
  bool hiDPI = true,
}) {
  final vw = viewport.width.isFinite && viewport.width > 0
      ? viewport.width
      : 390.0;
  final vh = viewport.height.isFinite && viewport.height > 0
      ? viewport.height
      : 844.0;
  var w = vw * density.scale;
  var h = vh * density.scale;

  final minShort = 360.0;
  final shortEdge = math.min(w, h);
  if (shortEdge < minShort) {
    final boost = minShort / shortEdge;
    w *= boost;
    h *= boost;
  }

  final maxLong = hiDPI ? 3840.0 : 7680.0;
  final longEdge = math.max(w, h);
  if (longEdge > maxLong) {
    final shrink = maxLong / longEdge;
    w *= shrink;
    h *= shrink;
  }

  final maxDim = hiDPI ? 3840 : 7680;
  return (
    width: _even(w).clamp(320, maxDim),
    height: _even(h).clamp(200, maxDim),
  );
}

/// 根据终端 2D PiP 小窗的逻辑尺寸计算匹配的 macOS 虚拟屏分辨率（保比例且可读，避免窗口过小无法排版）。
({int width, int height}) computePipVirtualDisplaySize(
  Size pipSize, {
  bool hiDPI = true,
}) {
  final pw = pipSize.width.isFinite && pipSize.width > 0
      ? pipSize.width
      : 200.0;
  final ph = pipSize.height.isFinite && pipSize.height > 0
      ? pipSize.height
      : 240.0;
  // 小窗一般占屏 180-320pt，按 2.2x 映射为 macOS 逻辑分辨率，保证网页与模拟器在小窗内清晰排版。
  var w = pw * 2.2;
  var h = ph * 2.2;
  const minShort = 380.0;
  const maxLong = 1600.0;
  final shortEdge = math.min(w, h);
  if (shortEdge < minShort) {
    final k = minShort / shortEdge;
    w *= k;
    h *= k;
  }
  final longEdge = math.max(w, h);
  if (longEdge > maxLong) {
    final k = maxLong / longEdge;
    w *= k;
    h *= k;
  }
  final maxDim = hiDPI ? 3840 : 7680;
  return (
    width: _even(w).clamp(320, maxDim),
    height: _even(h).clamp(200, maxDim),
  );
}

/// 合并旋转或 2D PiP 拖拽缩放产生的连续虚拟屏重配请求，避免短时间触发多次 CGVirtualDisplay 重排。
class DeskVirtualDisplayDebouncer {
  DeskVirtualDisplayDebouncer({this.delay = const Duration(milliseconds: 280)});

  final Duration delay;
  Timer? _timer;
  DeskVirtualDisplaySpec? _lastDispatched;

  void schedule(
    DeskVirtualDisplaySpec spec,
    void Function(DeskVirtualDisplaySpec spec) onFire, {
    bool immediate = false,
  }) {
    _timer?.cancel();
    _timer = null;
    if (!spec.isDestroy && _lastDispatched == spec) return;
    if (immediate) {
      _lastDispatched = spec.isDestroy ? null : spec;
      onFire(spec);
      return;
    }
    _timer = Timer(delay, () {
      _timer = null;
      if (!spec.isDestroy && _lastDispatched == spec) return;
      _lastDispatched = spec.isDestroy ? null : spec;
      onFire(spec);
    });
  }

  void markApplied(DeskVirtualDisplaySpec? spec) {
    _lastDispatched = (spec == null || spec.isDestroy) ? null : spec;
  }

  void cancel() {
    _timer?.cancel();
    _timer = null;
  }

  void reset() {
    cancel();
    _lastDispatched = null;
  }

  void dispose() {
    reset();
  }
}
