import 'dart:async';
import 'dart:math' as math;
import 'dart:ui' as ui;

import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/desk/posture.dart';
import 'package:posse_mobile/desk/wire.dart';

double _rad(double deg) => deg * math.pi / 180.0;

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  test('deskKeyHid includes Space and ForwardDelete', () {
    expect(deskKeyHid['Space'], 0x2C);
    expect(deskKeyHid['ForwardDelete'], 0x4C);
  });

  test('DeskNativePosture.parse handles status, angle, and region lists', () {
    final parsed = DeskNativePosture.parse({
      'status': 'partiallyOpen',
      'angle': _rad(110),
      'divisions': [
        [0, 465, 669, 20],
        [0, 0, 0, 0], // 无效空区域应过滤
        ['bad', 1, 2, 3],
      ],
      'occlusions': [
        [280, 0, 100, 32],
      ],
    });
    expect(parsed.status, DeskHingeStatus.partiallyOpen);
    expect(parsed.angleRadians, closeTo(_rad(110), 1e-6));
    expect(parsed.divisions, [const Rect.fromLTWH(0, 465, 669, 20)]);
    expect(parsed.occlusions, [const Rect.fromLTWH(280, 0, 100, 32)]);

    expect(DeskNativePosture.parse(null), const DeskNativePosture());
    expect(
      DeskNativePosture.parse({'status': 'closed', 'angle': double.nan}),
      const DeskNativePosture(status: DeskHingeStatus.closed),
    );
  });

  test('DeskPostureChannel receives native event stream and ignores missing plugin', () async {
    const channelName = 'posse/desk/posture/test';
    const codec = StandardMethodCodec();
    final messenger =
        TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;

    // 1. 未注册任何原生实现时，监听和取消均静默忽略 MissingPluginException。
    final missingChannel = DeskPostureChannel(
      events: const EventChannel('posse/desk/posture/missing'),
    );
    final missingSub = missingChannel.snapshots().listen((_) {});
    await Future<void>.delayed(Duration.zero);
    await missingSub.cancel();

    // 2. 注册原生 mock 后，可正常接收状态、角度与区域字典。
    var listened = false;
    var cancelled = false;
    messenger.setMockMethodCallHandler(const MethodChannel(channelName), (
      call,
    ) async {
      if (call.method == 'listen') {
        listened = true;
        scheduleMicrotask(() {
          messenger.handlePlatformMessage(
            channelName,
            codec.encodeSuccessEnvelope({
              'status': 'partiallyOpen',
              'angle': _rad(95),
              'divisions': [
                [0.0, 465.0, 669.0, 20.0],
              ],
              'occlusions': <List<double>>[],
            }),
            (_) {},
          );
        });
      } else if (call.method == 'cancel') {
        cancelled = true;
      }
      return null;
    });
    addTearDown(
      () => messenger.setMockMethodCallHandler(
        const MethodChannel(channelName),
        null,
      ),
    );

    final channel = DeskPostureChannel(events: const EventChannel(channelName));
    final got = Completer<DeskNativePosture>();
    final sub = channel.snapshots().listen((snap) {
      if (!got.isCompleted) got.complete(snap);
    });
    final snap = await got.future;
    expect(listened, isTrue);
    expect(snap.status, DeskHingeStatus.partiallyOpen);
    expect(snap.angleRadians, closeTo(_rad(95), 1e-6));
    expect(snap.divisions, [const Rect.fromLTWH(0, 465, 669, 20)]);
    await sub.cancel();
    expect(cancelled, isTrue);
  });

  test('classifies compact, flat, laptop, and book postures with avoidBounds', () {
    // 1. 普通手机 / 合盖外屏 -> compact
    final compact = resolveDeskPosture(size: const Size(390, 844));
    expect(compact.kind, DeskPostureKind.compact);
    expect(compact.isHalfOpen, isFalse);
    expect(compact.avoidBounds, isEmpty);

    // 2. 展平内屏 -> flat
    final flat = resolveDeskPosture(
      size: const Size(669, 951),
      native: const DeskNativePosture(status: DeskHingeStatus.fullyOpen),
    );
    expect(flat.kind, DeskPostureKind.flat);
    expect(flat.isHalfOpen, isFalse);

    // 3. 横向半折（水平分隔） -> laptop
    final laptop = resolveDeskPosture(
      size: const Size(669, 951),
      native: DeskNativePosture(
        status: DeskHingeStatus.partiallyOpen,
        angleRadians: _rad(105),
        divisions: const [Rect.fromLTWH(0, 465, 669, 20)],
        occlusions: const [Rect.fromLTWH(280, 0, 100, 24)],
      ),
    );
    expect(laptop.kind, DeskPostureKind.laptop);
    expect(laptop.topBounds, const Rect.fromLTWH(0, 0, 669, 465));
    expect(laptop.bottomBounds, const Rect.fromLTWH(0, 485, 669, 466));
    expect(laptop.avoidBounds, [
      const Rect.fromLTWH(0, 461, 669, 28),
      const Rect.fromLTWH(276, 0, 108, 28),
    ]);

    // 4. 竖向半折（竖直分隔） -> book
    final book = resolveDeskPosture(
      size: const Size(951, 669),
      native: DeskNativePosture(
        status: DeskHingeStatus.partiallyOpen,
        angleRadians: _rad(115),
        divisions: const [Rect.fromLTWH(465, 0, 20, 669)],
      ),
    );
    expect(book.kind, DeskPostureKind.book);
    expect(book.leftBounds, const Rect.fromLTWH(0, 0, 465, 669));
    expect(book.rightBounds, const Rect.fromLTWH(485, 0, 466, 669));
    expect(book.avoidBounds, [const Rect.fromLTWH(461, 0, 28, 669)]);

    // 5. 半折但一侧可用高度不足 160 pt -> 不进入 laptop，回退到 flat/compact
    final tooSmall = resolveDeskPosture(
      size: const Size(669, 300),
      native: const DeskNativePosture(
        status: DeskHingeStatus.partiallyOpen,
        divisions: [Rect.fromLTWH(0, 140, 669, 20)],
      ),
    );
    expect(tooSmall.kind, DeskPostureKind.compact);
  });

  test('resolves posture from MediaQuery displayFeatures (hinge and fold)', () {
    const duoPortrait = Size(669, 951);
    const duoLandscape = Size(951, 669);

    // 0 厚度 fold 线 + postureHalfOpened -> laptop
    final foldLaptop = resolveDeskPosture(
      size: duoPortrait,
      displayFeatures: const [
        ui.DisplayFeature(
          bounds: Rect.fromLTWH(0, 475, 669, 0),
          type: ui.DisplayFeatureType.fold,
          state: ui.DisplayFeatureState.postureHalfOpened,
        ),
      ],
    );
    expect(foldLaptop.kind, DeskPostureKind.laptop);
    expect(foldLaptop.topBounds, const Rect.fromLTWH(0, 0, 669, 475));
    expect(foldLaptop.bottomBounds, const Rect.fromLTWH(0, 475, 669, 476));

    // 非空 hinge bounds（即使 state 为 unknown） -> book
    final hingeBook = resolveDeskPosture(
      size: duoLandscape,
      displayFeatures: const [
        ui.DisplayFeature(
          bounds: Rect.fromLTWH(465, 0, 20, 669),
          type: ui.DisplayFeatureType.hinge,
          state: ui.DisplayFeatureState.unknown,
        ),
      ],
    );
    expect(hingeBook.kind, DeskPostureKind.book);
    expect(hingeBook.leftBounds, const Rect.fromLTWH(0, 0, 465, 669));

    // postureFlat 不进入半折
    final flatFeature = resolveDeskPosture(
      size: duoPortrait,
      displayFeatures: const [
        ui.DisplayFeature(
          bounds: Rect.fromLTWH(0, 465, 669, 20),
          type: ui.DisplayFeatureType.fold,
          state: ui.DisplayFeatureState.postureFlat,
        ),
      ],
    );
    expect(flatFeature.kind, DeskPostureKind.flat);
  });

  test('applies angle hysteresis for entering [45, 145] and exiting [35, 155]', () {
    final tracker = DeskPostureTracker();
    const size = Size(669, 951);
    const div = [Rect.fromLTWH(0, 465, 669, 20)];

    DeskPosture step(double? deg, {DeskHingeStatus status = DeskHingeStatus.partiallyOpen}) {
      return tracker.resolve(
        size: size,
        native: DeskNativePosture(
          status: status,
          angleRadians: deg == null ? null : _rad(deg),
          divisions: div,
        ),
      );
    }

    // 未处于半折态：44° 和 146° 不进入
    expect(step(44).kind, DeskPostureKind.flat);
    expect(step(146).kind, DeskPostureKind.flat);

    // 进入 45°..145° -> 进入 laptop
    expect(step(145).kind, DeskPostureKind.laptop);
    expect(tracker.wasHalfOpen, isTrue);

    // 已处于半折态：在 35°..155° 区间内保持半折，不反复抖动
    expect(step(154).kind, DeskPostureKind.laptop);
    expect(step(36).kind, DeskPostureKind.laptop);

    // 离开 [35°, 155°] -> 退出半折
    expect(step(156).kind, DeskPostureKind.flat);
    expect(tracker.wasHalfOpen, isFalse);

    // 退出后回到 150° 仍不进入，进入 140° 才重新进入
    expect(step(150).kind, DeskPostureKind.flat);
    expect(step(140).kind, DeskPostureKind.laptop);

    // 下界离开 34° 退出
    expect(step(34).kind, DeskPostureKind.flat);

    // 无角度读数（null 或 <= 0）时直接采用 partiallyOpen 状态
    expect(step(null).kind, DeskPostureKind.laptop);
    expect(step(0).kind, DeskPostureKind.laptop);

    // 原生报 fullyOpen 时立即退出
    expect(
      step(90, status: DeskHingeStatus.fullyOpen).kind,
      DeskPostureKind.flat,
    );
  });
}
