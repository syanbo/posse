import 'dart:async';
import 'dart:math' as math;
import 'dart:ui' as ui;

import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';

/// 铰链开合状态，与 iOS `UIHinge.Status` 字符串映射一致。
enum DeskHingeStatus { unknown, closed, partiallyOpen, fullyOpen }

/// 看桌面四姿态：合盖/普通手机、展平宽屏、横向半折（笔记本）、竖向半折（翻书）。
enum DeskPostureKind { compact, flat, laptop, book }

/// 临界角度防抖（Hysteresis）：未处于半折时需进入 [45°, 145°]，已处于半折时需离开 [35°, 155°]。
const deskPostureEnterMinDeg = 45.0;
const deskPostureEnterMaxDeg = 145.0;
const deskPostureExitMinDeg = 35.0;
const deskPostureExitMaxDeg = 155.0;

/// 半折分屏两侧各自至少需要的可用尺寸（逻辑点）。
const deskPostureMinPaneExtent = 160.0;

/// 展平宽屏的最短边阈值（逻辑点）。
const deskPostureFlatMinSide = 600.0;

/// 折痕与遮挡区避让外扩边距（逻辑点）。
const deskPostureAvoidMargin = 4.0;

/// 原生 `posse/desk/posture` 通道上报的快照。
@immutable
class DeskNativePosture {
  const DeskNativePosture({
    this.status = DeskHingeStatus.unknown,
    this.angleRadians,
    this.divisions = const [],
    this.occlusions = const [],
  });

  final DeskHingeStatus status;
  final double? angleRadians;
  final List<Rect> divisions;
  final List<Rect> occlusions;

  static DeskNativePosture parse(Object? raw) {
    if (raw is! Map) return const DeskNativePosture();
    final status = switch (raw['status']) {
      'closed' => DeskHingeStatus.closed,
      'partiallyOpen' => DeskHingeStatus.partiallyOpen,
      'fullyOpen' => DeskHingeStatus.fullyOpen,
      _ => DeskHingeStatus.unknown,
    };
    final angleRaw = raw['angle'];
    final double? angleRadians = angleRaw is num && angleRaw.isFinite
        ? angleRaw.toDouble()
        : null;
    return DeskNativePosture(
      status: status,
      angleRadians: angleRadians,
      divisions: _parseRectList(raw['divisions']),
      occlusions: _parseRectList(raw['occlusions']),
    );
  }

  static List<Rect> _parseRectList(Object? raw) {
    if (raw is! List) return const [];
    final out = <Rect>[];
    for (final item in raw) {
      if (item is! List || item.length < 4) continue;
      final x = _num(item[0]);
      final y = _num(item[1]);
      final w = _num(item[2]);
      final h = _num(item[3]);
      if (x == null || y == null || w == null || h == null) continue;
      if (w < 0 || h < 0 || (w == 0 && h == 0)) continue;
      out.add(Rect.fromLTWH(x, y, w, h));
    }
    return List.unmodifiable(out);
  }

  static double? _num(Object? value) =>
      value is num && value.isFinite ? value.toDouble() : null;

  @override
  bool operator ==(Object other) =>
      identical(this, other) ||
      other is DeskNativePosture &&
          status == other.status &&
          angleRadians == other.angleRadians &&
          listEquals(divisions, other.divisions) &&
          listEquals(occlusions, other.occlusions);

  @override
  int get hashCode => Object.hash(
    status,
    angleRadians,
    Object.hashAll(divisions),
    Object.hashAll(occlusions),
  );
}

/// 监听原生 `posse/desk/posture` 事件流；无插件平台或测试环境静默忽略 `MissingPluginException`。
class DeskPostureChannel {
  DeskPostureChannel({
    EventChannel? events,
    Stream<DeskNativePosture>? stream,
  }) : _events = events ?? const EventChannel('posse/desk/posture'),
       _override = stream;

  final EventChannel _events;
  final Stream<DeskNativePosture>? _override;
  Stream<DeskNativePosture>? _snapshots;

  Stream<DeskNativePosture> snapshots() {
    if (_override != null) return _override;
    return _snapshots ??= _openSafeEventStream(_events).map(DeskNativePosture.parse);
  }
}

/// 兼容标准 [EventChannel] 协议，但把 `listen`/`cancel` 阶段产生的 [MissingPluginException]
/// 静默吞掉，避免 Flutter 原生 `receiveBroadcastStream` 通过 `FlutterError.reportError` 污染无插件环境与测试。
Stream<Object?> _openSafeEventStream(EventChannel channel) {
  final methodChannel = MethodChannel(
    channel.name,
    channel.codec,
    channel.binaryMessenger,
  );
  late final StreamController<Object?> controller;
  var activated = false;

  controller = StreamController<Object?>.broadcast(
    onListen: () async {
      channel.binaryMessenger.setMessageHandler(channel.name, (
        ByteData? reply,
      ) async {
        if (reply == null) {
          if (!controller.isClosed) await controller.close();
          return null;
        }
        try {
          if (!controller.isClosed) {
            controller.add(channel.codec.decodeEnvelope(reply));
          }
        } on PlatformException catch (error) {
          if (!controller.isClosed) controller.addError(error);
        }
        return null;
      });
      try {
        await methodChannel.invokeMethod<void>('listen');
        activated = true;
      } on MissingPluginException {
        channel.binaryMessenger.setMessageHandler(channel.name, null);
        activated = false;
      } on PlatformException {
        channel.binaryMessenger.setMessageHandler(channel.name, null);
        activated = false;
      }
    },
    onCancel: () async {
      channel.binaryMessenger.setMessageHandler(channel.name, null);
      if (!activated) return;
      activated = false;
      try {
        await methodChannel.invokeMethod<void>('cancel');
      } on MissingPluginException {
        // 平台未注册通道时静默忽略。
      } on PlatformException {
        // 取消阶段失败不阻断页面退出。
      }
    },
  );
  return controller.stream;
}

/// 归一后的看桌面折叠姿态与分区几何。
@immutable
class DeskPosture {
  const DeskPosture({
    required this.kind,
    required this.screenSize,
    this.division,
    this.occlusions = const [],
    this.avoidBounds = const [],
    this.topBounds,
    this.bottomBounds,
    this.leftBounds,
    this.rightBounds,
  });

  final DeskPostureKind kind;
  final Size screenSize;
  final Rect? division;
  final List<Rect> occlusions;
  final List<Rect> avoidBounds;
  final Rect? topBounds;
  final Rect? bottomBounds;
  final Rect? leftBounds;
  final Rect? rightBounds;

  bool get isLaptop => kind == DeskPostureKind.laptop;
  bool get isBook => kind == DeskPostureKind.book;
  bool get isHalfOpen => isLaptop || isBook;

  @override
  bool operator ==(Object other) =>
      identical(this, other) ||
      other is DeskPosture &&
          kind == other.kind &&
          screenSize == other.screenSize &&
          division == other.division &&
          listEquals(occlusions, other.occlusions) &&
          listEquals(avoidBounds, other.avoidBounds) &&
          topBounds == other.topBounds &&
          bottomBounds == other.bottomBounds &&
          leftBounds == other.leftBounds &&
          rightBounds == other.rightBounds;

  @override
  int get hashCode => Object.hash(
    kind,
    screenSize,
    division,
    Object.hashAll(occlusions),
    Object.hashAll(avoidBounds),
    topBounds,
    bottomBounds,
    leftBounds,
    rightBounds,
  );
}

/// 带回差记忆的姿态解析器：跨帧稳定判定半折进入与退出，避免临界角度抖动。
class DeskPostureTracker {
  var _wasHalfOpen = false;

  bool get wasHalfOpen => _wasHalfOpen;

  void reset() => _wasHalfOpen = false;

  DeskPosture resolve({
    required Size size,
    DeskNativePosture? native,
    List<ui.DisplayFeature> displayFeatures = const [],
  }) {
    final result = resolveDeskPosture(
      size: size,
      native: native,
      displayFeatures: displayFeatures,
      wasHalfOpen: _wasHalfOpen,
    );
    _wasHalfOpen = result.isHalfOpen;
    return result;
  }
}

/// 合并原生姿态快照与 Flutter [ui.DisplayFeature]，输出当前四姿态、分区及折痕避让矩形。
DeskPosture resolveDeskPosture({
  required Size size,
  DeskNativePosture? native,
  List<ui.DisplayFeature> displayFeatures = const [],
  bool wasHalfOpen = false,
}) {
  final screen = Offset.zero & size;
  final nativeDivisions = [
    if (native != null)
      for (final r in native.divisions)
        if (_validFeatureRect(r, screen)) r,
  ];
  final nativeOcclusions = [
    if (native != null)
      for (final r in native.occlusions)
        if (_validFeatureRect(r, screen)) r,
  ];

  // 提取 Flutter DisplayFeature 中的折痕/铰链特征（兼容 Android 折叠屏与测试注入）。
  Rect? featureDivision;
  var featureHalfOpen = false;
  for (final feature in displayFeatures) {
    final isFoldLike =
        feature.type == ui.DisplayFeatureType.hinge ||
        feature.type == ui.DisplayFeatureType.fold;
    final halfState =
        feature.state == ui.DisplayFeatureState.postureHalfOpened;
    if (!isFoldLike && !halfState) continue;
    final bounds = feature.bounds;
    if (!_validFeatureRect(bounds, screen)) continue;
    featureDivision ??= bounds;
    if (halfState ||
        (isFoldLike &&
            !bounds.isEmpty &&
            feature.state != ui.DisplayFeatureState.postureFlat)) {
      featureHalfOpen = true;
    }
  }

  // 合并半折判据：原生明确上报状态时优先使用原生状态并结合角度回差；否则使用 DisplayFeature。
  final bool halfOpen;
  if (native != null && native.status != DeskHingeStatus.unknown) {
    if (native.status == DeskHingeStatus.partiallyOpen) {
      halfOpen = _angleAllowsHalfOpen(
        native.angleRadians,
        wasHalfOpen: wasHalfOpen,
      );
    } else {
      halfOpen = false;
    }
  } else {
    halfOpen = featureHalfOpen;
  }

  final division = nativeDivisions.isNotEmpty
      ? nativeDivisions.first
      : featureDivision;

  // 汇总所有活跃折痕与遮挡区，外扩安全边距供浮动控件避让。
  final rawAvoid = <Rect>[...nativeDivisions, ...nativeOcclusions];
  if (featureDivision != null &&
      (halfOpen || !featureDivision.isEmpty) &&
      !rawAvoid.contains(featureDivision)) {
    rawAvoid.add(featureDivision);
  }
  final avoidBounds = <Rect>[];
  for (final r in rawAvoid) {
    final inflated = r.inflate(deskPostureAvoidMargin).intersect(screen);
    if (!inflated.isEmpty) avoidBounds.add(inflated);
  }

  if (halfOpen && division != null) {
    if (division.width > division.height) {
      final topH = division.top.clamp(0.0, size.height);
      final bottomTop = division.bottom.clamp(0.0, size.height);
      final bottomH = (size.height - bottomTop).clamp(0.0, size.height);
      if (topH >= deskPostureMinPaneExtent &&
          bottomH >= deskPostureMinPaneExtent) {
        return DeskPosture(
          kind: DeskPostureKind.laptop,
          screenSize: size,
          division: division,
          occlusions: List.unmodifiable(nativeOcclusions),
          avoidBounds: List.unmodifiable(avoidBounds),
          topBounds: Rect.fromLTWH(0, 0, size.width, topH),
          bottomBounds: Rect.fromLTWH(0, bottomTop, size.width, bottomH),
        );
      }
    } else {
      final leftW = division.left.clamp(0.0, size.width);
      final rightLeft = division.right.clamp(0.0, size.width);
      final rightW = (size.width - rightLeft).clamp(0.0, size.width);
      if (leftW >= deskPostureMinPaneExtent &&
          rightW >= deskPostureMinPaneExtent) {
        return DeskPosture(
          kind: DeskPostureKind.book,
          screenSize: size,
          division: division,
          occlusions: List.unmodifiable(nativeOcclusions),
          avoidBounds: List.unmodifiable(avoidBounds),
          leftBounds: Rect.fromLTWH(0, 0, leftW, size.height),
          rightBounds: Rect.fromLTWH(rightLeft, 0, rightW, size.height),
        );
      }
    }
  }

  final kind = size.shortestSide >= deskPostureFlatMinSide
      ? DeskPostureKind.flat
      : DeskPostureKind.compact;
  return DeskPosture(
    kind: kind,
    screenSize: size,
    division: division,
    occlusions: List.unmodifiable(nativeOcclusions),
    avoidBounds: List.unmodifiable(avoidBounds),
  );
}

bool _angleAllowsHalfOpen(double? angleRadians, {required bool wasHalfOpen}) {
  if (angleRadians == null || !angleRadians.isFinite || angleRadians <= 0) {
    return true;
  }
  final degrees = angleRadians * 180.0 / math.pi;
  if (wasHalfOpen) {
    return degrees >= deskPostureExitMinDeg && degrees <= deskPostureExitMaxDeg;
  }
  return degrees >= deskPostureEnterMinDeg && degrees <= deskPostureEnterMaxDeg;
}

/// 折痕/遮挡矩形需有正跨度且落在屏幕范围内（兼容 0 厚度折痕线与有宽度铰链）。
bool _validFeatureRect(Rect rect, Rect screen) {
  if (rect.width < 0 || rect.height < 0) return false;
  if (rect.width == 0 && rect.height == 0) return false;
  if (rect.right <= screen.left || rect.left >= screen.right) return false;
  if (rect.bottom <= screen.top || rect.top >= screen.bottom) return false;
  return true;
}
