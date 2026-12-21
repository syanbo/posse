import 'dart:async';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/desk/pip_controller.dart';
import 'package:posse_mobile/desk/pip_geometry.dart';
import 'package:posse_mobile/desk/pip_handoff.dart';
import 'package:posse_mobile/desk/pip_overlay.dart';
import 'package:posse_mobile/desk/wire.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/ui/theme.dart';

void main() {
  test('clampPipRect lifts PiP above soft keyboard inset', () {
    const bounds = Size(390, 844);
    const lowRect = Rect.fromLTWH(20, 540, 200, 220);
    final lifted = clampPipRect(lowRect, bounds, topSafe: 44, bottomInset: 320);
    expect(lifted.bottom, lessThanOrEqualTo(844 - 320 - 8));
    expect(lifted.top, greaterThanOrEqualTo(52));
  });

  test(
    'resizePipRect supports unconstrained 2D aspect ratio with min/max clamps',
    () {
      const bounds = Size(390, 844);
      const origin = Rect.fromLTWH(16, 60, 180, 200);
      final wider = resizePipRect(origin, const Offset(100, -40), bounds);
      expect(wider.width, closeTo(280, 0.5));
      expect(wider.height, closeTo(160, 0.5));

      final tooSmall = resizePipRect(origin, const Offset(-200, -200), bounds);
      expect(tooSmall.width, deskPipMinWidth);
      expect(tooSmall.height, deskPipMinHeight);
    },
  );

  test('detectPipEdgeDock triggers past 32% left/right screen edge', () {
    expect(
      detectPipEdgeDock(const Rect.fromLTWH(-70, 80, 200, 200), 390),
      DeskPipDockSide.left,
    );
    expect(
      detectPipEdgeDock(const Rect.fromLTWH(260, 80, 200, 200), 390),
      DeskPipDockSide.right,
    );
    expect(
      detectPipEdgeDock(const Rect.fromLTWH(40, 80, 200, 200), 390),
      isNull,
    );
  });

  test('mapPipContentPoint ignores letterbox and normalizes inner video coordinates', () {
    // 200x200 视口内显示 16:9（200x112.5）画面，上下各留 43.75pt 黑边
    final outsideTop = mapPipContentPoint(
      localPosition: const Offset(100, 10),
      viewSize: const Size(200, 200),
      videoWidth: 1600,
      videoHeight: 900,
    );
    expect(outsideTop, isNull);

    final center = mapPipContentPoint(
      localPosition: const Offset(100, 100),
      viewSize: const Size(200, 200),
      videoWidth: 1600,
      videoHeight: 900,
    );
    expect(center, isNotNull);
    expect(center!.normalized.dx, closeTo(0.5, 0.01));
    expect(center.normalized.dy, closeTo(0.5, 0.01));
    expect(center.fitHeight, closeTo(112.5, 0.5));
  });

  test('DeskWatchBarrier serializes close before next session wait', () async {
    final barrier = DeskWatchBarrier();
    final order = <String>[];
    final firstDone = Completer<void>();
    barrier.register(firstDone.future);
    final waiter = barrier.waitPrevious().then((_) => order.add('next'));
    await Future<void>.delayed(const Duration(milliseconds: 10));
    expect(order, isEmpty);
    order.add('closed');
    firstDone.complete();
    await waiter;
    expect(order, ['closed', 'next']);
  });

  testWidgets('DeskPipOverlay transient keyboard clamp preserves saved rect', (
    tester,
  ) async {
    final model = PosseAppModel();
    addTearDown(model.dispose);
    final ctrl = DeskPipController(model);
    addTearDown(ctrl.dispose);

    const saved = Rect.fromLTWH(20, 300, 200, 180);
    ctrl.updateRect(saved);
    await ctrl.open(initialSize: const Size(390, 600));

    Widget buildWithInset(double inset) => MaterialApp(
      theme: posseTheme(Brightness.dark),
      locale: const Locale('zh'),
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      home: Scaffold(
        body: SizedBox(
          width: 390,
          height: 600,
          child: Stack(
            children: [
              Positioned.fill(
                child: DeskPipOverlay(
                  controller: ctrl,
                  topSafe: 12,
                  bottomInset: inset,
                  onExpandFullscreen: () {},
                ),
              ),
            ],
          ),
        ),
      ),
    );

    // 弹键盘时渲染顶起避让，但不污染 ctrl.rect
    await tester.pumpWidget(buildWithInset(240));
    await tester.pumpAndSettle();
    expect(ctrl.rect, saved);
    final liftedTop = tester
        .getTopLeft(find.byKey(const Key('terminal-desk-pip')))
        .dy;
    expect(liftedTop, lessThan(saved.top));

    // 收起键盘后回到原始位置
    await tester.pumpWidget(buildWithInset(64));
    await tester.pumpAndSettle();
    final restoredTop = tester
        .getTopLeft(find.byKey(const Key('terminal-desk-pip')))
        .dy;
    expect(restoredTop, closeTo(saved.top, 0.5));
  });

  testWidgets(
    'DeskPipOverlay toggles interactive mode, docks to edge, and closes',
    (tester) async {
      final model = PosseAppModel();
      addTearDown(model.dispose);
      final ctrl = DeskPipController(model);
      addTearDown(ctrl.dispose);

      // 无 RPC 时 open 也会进入可见态（展示重试/不可用面板，便于验证壳层交互）
      await ctrl.open(initialSize: const Size(390, 844));
      var expanded = false;

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: Stack(
              children: [
                Positioned.fill(
                  child: DeskPipOverlay(
                    controller: ctrl,
                    topSafe: 12,
                    bottomInset: 64,
                    onExpandFullscreen: () => expanded = true,
                  ),
                ),
              ],
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.byKey(const Key('terminal-desk-pip')), findsOneWidget);
      expect(ctrl.interactive, isFalse);

      // 切换观看态 -> 直控态
      await tester.tap(find.byKey(const Key('terminal-desk-pip-interact')));
      await tester.pumpAndSettle();
      expect(ctrl.interactive, isTrue);

      // 贴边收折 -> 仅显示贴边胶囊，再点弹回
      await tester.tap(find.byKey(const Key('terminal-desk-pip-dock')));
      await tester.pumpAndSettle();
      expect(ctrl.docked, isTrue);
      expect(find.byKey(const Key('terminal-desk-pip-edge')), findsOneWidget);
      expect(find.byKey(const Key('terminal-desk-pip')), findsNothing);

      await tester.tap(find.byKey(const Key('terminal-desk-pip-edge')));
      await tester.pumpAndSettle();
      expect(ctrl.docked, isFalse);
      expect(find.byKey(const Key('terminal-desk-pip')), findsOneWidget);

      // 展开全屏回调
      await tester.tap(find.byKey(const Key('terminal-desk-pip-expand')));
      await tester.pumpAndSettle();
      expect(expanded, isTrue);

      // 关闭小窗
      await tester.tap(find.byKey(const Key('terminal-desk-pip-close')));
      await tester.pumpAndSettle();
      expect(ctrl.visible, isFalse);
      expect(find.byKey(const Key('terminal-desk-pip')), findsNothing);
    },
  );

  test('DeskInputLink preserves monotonic sequence and unacked events across handoff', () {
    final packetsA = <Uint8List>[];
    final linkA = DeskInputLink(onPacket: packetsA.add);
    linkA.scroll(0, 12);
    linkA.scroll(0, 18);
    linkA.noteAck(1); // 序号 1 已确认，序号 2 仍在未确认队列
    final state = linkA.exportState();

    final packetsB = <Uint8List>[];
    final linkB = DeskInputLink(onPacket: packetsB.add);
    linkB.restoreState(state);
    expect(linkB.needsRetry, isTrue);
    expect(linkB.confirmed, 1);

    linkB.scroll(0, 24);
    expect(packetsB, isNotEmpty);
    final decoded = decodeDeskInput(packetsB.last)!;
    // 必须保留未确认的序号 2，且新事件从序号 3 继续单调递增，避免被 Mac InputOrder 丢弃。
    expect(decoded.map((e) => e.seq).toList(), [2, 3]);
  });
}
