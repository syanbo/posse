import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/desk/events.dart';
import 'package:posse_mobile/desk/keys.dart';
import 'package:posse_mobile/desk/pip_controller.dart';
import 'package:posse_mobile/desk/pip_geometry.dart';
import 'package:posse_mobile/desk/pip_handoff.dart';
import 'package:posse_mobile/desk/pip_overlay.dart';
import 'package:posse_mobile/desk/plugin.dart';
import 'package:posse_mobile/desk/toolbar.dart';
import 'package:posse_mobile/desk/unlock.dart';
import 'package:posse_mobile/desk/wire.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
import 'package:posse_mobile/protocol/pairing.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/reicon.dart';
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
      // 默认开启触控板模式
      expect(ctrl.interactive, isTrue);

      // 切换触控板 -> 观看态 -> 再切回触控板
      await tester.tap(find.byKey(const Key('terminal-desk-pip-interact')));
      await tester.pumpAndSettle();
      expect(ctrl.interactive, isFalse);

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

  testWidgets(
    'DeskPipOverlay works above Navigator, supports dragbar double-tap expand and dock ear vertical drag',
    (tester) async {
      final model = PosseAppModel();
      addTearDown(model.dispose);
      final ctrl = DeskPipController(model);
      addTearDown(ctrl.dispose);

      await ctrl.open();
      var expanded = 0;

      // 模拟 main.dart MaterialApp.builder 位于 Navigator 之上（无 Overlay）
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          builder: (context, child) => Stack(
            children: [
              child!,
              Positioned.fill(
                child: DeskPipOverlay(
                  controller: ctrl,
                  topSafe: 12,
                  bottomInset: 12,
                  initialTopInset: 48,
                  initialBottomInset: 64,
                  onExpandFullscreen: () => expanded++,
                ),
              ),
            ],
          ),
          home: const Scaffold(body: Center(child: Text('Home'))),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.byKey(const Key('terminal-desk-pip')), findsOneWidget);

      // 允许向上拖进原顶栏区域（直至 topSafe + edgeMargin = 16）
      final beforeTop = tester
          .getTopLeft(find.byKey(const Key('terminal-desk-pip')))
          .dy;
      await tester.drag(
        find.byKey(const Key('terminal-desk-pip-dragbar')),
        const Offset(0, -120),
      );
      await tester.pumpAndSettle();
      final afterTop = tester
          .getTopLeft(find.byKey(const Key('terminal-desk-pip')))
          .dy;
      expect(afterTop, lessThan(beforeTop));
      expect(afterTop, closeTo(16, 1));

      // 双击顶栏展开全屏
      final dragBar = find.byKey(const Key('terminal-desk-pip-dragbar'));
      final barLeft = tester.getTopLeft(dragBar) + const Offset(20, 12);
      await tester.tapAt(barLeft);
      await tester.pump(const Duration(milliseconds: 50));
      await tester.tapAt(barLeft);
      await tester.pumpAndSettle();
      expect(expanded, 1);

      // 贴边收折记住纵坐标，支持上下拖动小耳朵，且点开恢复时同步到新纵坐标
      await tester.tap(find.byKey(const Key('terminal-desk-pip-dock')));
      await tester.pumpAndSettle();
      final ear = find.byKey(const Key('terminal-desk-pip-edge'));
      expect(ear, findsOneWidget);
      final earBefore = tester.getTopLeft(ear).dy;
      await tester.drag(ear, const Offset(0, 120));
      await tester.pumpAndSettle();
      final earAfter = tester.getTopLeft(ear).dy;
      expect(earAfter, greaterThan(earBefore + 80));

      await tester.tap(ear);
      await tester.pumpAndSettle();
      final undockedTop = tester
          .getTopLeft(find.byKey(const Key('terminal-desk-pip')))
          .dy;
      expect(undockedTop, closeTo(earAfter, 2));

      // 缩放手势中途关闭再重开时，不得残留 _liveRect 或 _resizing 尺寸 HUD
      final resizeGrip = find.byKey(const Key('terminal-desk-pip-resize'));
      final g = await tester.startGesture(tester.getCenter(resizeGrip));
      await g.moveBy(const Offset(30, 30));
      await tester.pump();
      await ctrl.close();
      await tester.pumpAndSettle();
      await g.up();

      const freshRect = Rect.fromLTWH(24, 180, 220, 180);
      ctrl.updateRect(freshRect);
      await ctrl.open();
      await tester.pumpAndSettle();
      expect(
        tester.getTopLeft(find.byKey(const Key('terminal-desk-pip'))),
        const Offset(24, 180),
      );
      expect(find.textContaining('×'), findsNothing);
    },
  );

  test('DeskPipController closes visible error PiP when deskWatch disabled or disconnected', () async {
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    addTearDown(model.dispose);
    final ctrl = DeskPipController(model);
    addTearDown(ctrl.dispose);

    await ctrl.open();
    expect(ctrl.visible, isTrue);

    model.updateSettings((s) => s.deskWatch = false);
    await Future<void>.delayed(Duration.zero);
    expect(ctrl.visible, isFalse);

    model.updateSettings((s) => s.deskWatch = true);
    await ctrl.open();
    expect(ctrl.visible, isTrue);

    model.disconnected = true;
    model.notifyListeners();
    await Future<void>.delayed(Duration.zero);
    expect(ctrl.visible, isFalse);
  });

  testWidgets('DeskBackButton uses chevronDown and supports tap + longPress', (
    tester,
  ) async {
    var tapped = 0;
    var longPressed = 0;
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: Center(
            child: DeskBackButton(
              shrinkToPip: true,
              onBack: () => tapped++,
              onLongPress: () => longPressed++,
            ),
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();

    final icon = tester.widget<ReiconView>(find.byType(ReiconView));
    expect(icon.icon, Reicons.chevronDown);

    await tester.tap(find.byKey(const Key('desk-toolbar-back')));
    await tester.pumpAndSettle();
    expect(tapped, 1);

    await tester.longPress(find.byKey(const Key('desk-toolbar-back')));
    await tester.pumpAndSettle();
    expect(longPressed, 1);
  });

  testWidgets(
    'DeskPipOverlay defaults to trackpad mode with cursor ring, relative move, tap, right-click, scroll, watch drag and handoff cursor continuity',
    (tester) async {
      final rpc = _FakePipRpc();
      final receiver = _FakePipReceiver();
      final model = _FakePipModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);

      final ctrl = DeskPipController(model);
      addTearDown(ctrl.dispose);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: SizedBox(
              width: 390,
              height: 844,
              child: Stack(
                children: [
                  Positioned.fill(
                    child: DeskPipOverlay(
                      controller: ctrl,
                      topSafe: 12,
                      bottomInset: 64,
                      onExpandFullscreen: () {},
                    ),
                  ),
                ],
              ),
            ),
          ),
        ),
      );

      unawaited(
        ctrl.open(
          initialSize: const Size(390, 844),
          receiverOverride: receiver,
        ),
      );
      for (var i = 0; i < 10 && !rpc.frames.hasListener; i++) {
        await tester.pump();
        await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      }
      rpc.frames.add({
        'type': 'ready',
        'port': 9000,
        'codec': 'hevc',
        'nonceB64': base64.encode(Uint8List(16)),
      });
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      receiver.emitVideo();
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      expect(ctrl.up, isTrue);
      expect(ctrl.interactive, isTrue);
      expect(find.byKey(const Key('terminal-desk-pip-trackpad')), findsOneWidget);
      expect(find.byKey(const Key('terminal-desk-pip-cursor')), findsOneWidget);
      expect(find.text('触控板'), findsOneWidget);

      // 1. 单指滑动：相对移动光标并发送 DeskMove，小窗位置保持不动
      final pipBefore = tester.getTopLeft(
        find.byKey(const Key('terminal-desk-pip')),
      );
      final padCenter = tester.getCenter(
        find.byKey(const Key('terminal-desk-pip-trackpad')),
      );
      final moveGesture = await tester.startGesture(padCenter);
      await tester.pump(const Duration(milliseconds: 20));
      await moveGesture.moveBy(const Offset(36, 18));
      await tester.pump(const Duration(milliseconds: 20));
      await moveGesture.up();
      await tester.pump(const Duration(milliseconds: 20));
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));

      expect(
        tester.getTopLeft(find.byKey(const Key('terminal-desk-pip'))),
        pipBefore,
      );
      expect(ctrl.cursor.x, greaterThan(0.55));
      expect(ctrl.cursor.y, greaterThan(0.55));
      expect(
        receiver.timeline.any((e) => e.kind == deskEventMove),
        isTrue,
      );

      // 2. 单指轻点：在当前光标处发出左键单击
      final beforeTapCount = receiver.timeline.length;
      final tapGesture = await tester.startGesture(padCenter);
      await tester.pump(const Duration(milliseconds: 20));
      await tapGesture.up();
      await tester.pump(const Duration(milliseconds: 20));
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));

      final tapEvents = receiver.timeline.sublist(beforeTapCount);
      expect(
        tapEvents.any(
          (e) => e.kind == deskEventDown && e.button == deskButtonLeft,
        ),
        isTrue,
      );
      expect(
        tapEvents.any(
          (e) => e.kind == deskEventUp && e.button == deskButtonLeft,
        ),
        isTrue,
      );

      // 3. 双指轻点：在当前光标处发出右键点击
      final beforeRightCount = receiver.timeline.length;
      final f1 = await tester.startGesture(padCenter + const Offset(-14, 0));
      final f2 = await tester.startGesture(padCenter + const Offset(14, 0));
      await tester.pump(const Duration(milliseconds: 20));
      await f1.up();
      await f2.up();
      await tester.pump(const Duration(milliseconds: 20));
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));

      final rightEvents = receiver.timeline.sublist(beforeRightCount);
      expect(
        rightEvents.any(
          (e) => e.kind == deskEventDown && e.button == deskButtonRight,
        ),
        isTrue,
      );

      // 4. 双指平行滑动：发出滚动事件
      final beforeScrollCount = receiver.timeline.length;
      final s1 = await tester.startGesture(padCenter + const Offset(-14, 0));
      final s2 = await tester.startGesture(padCenter + const Offset(14, 0));
      await tester.pump(const Duration(milliseconds: 16));
      await s1.moveBy(const Offset(0, -28));
      await s2.moveBy(const Offset(0, -28));
      await tester.pump(const Duration(milliseconds: 16));
      await s1.up();
      await s2.up();
      await tester.pump(const Duration(milliseconds: 16));
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));

      expect(
        receiver.timeline
            .sublist(beforeScrollCount)
            .any((e) => e.kind == deskEventScroll),
        isTrue,
      );

      // 5. 切回观看态：画面区可整窗拖动，且双击画面可重新启触控板
      await tester.tap(find.byKey(const Key('terminal-desk-pip-interact')));
      await tester.pump();
      expect(ctrl.interactive, isFalse);
      expect(find.byKey(const Key('terminal-desk-pip-cursor')), findsNothing);
      expect(find.text('双击启触控板'), findsOneWidget);

      await tester.drag(
        find.byKey(const Key('terminal-desk-pip-watch')),
        const Offset(-24, 60),
      );
      await tester.pump();
      final pipAfterWatchDrag = tester.getTopLeft(
        find.byKey(const Key('terminal-desk-pip')),
      );
      expect(pipAfterWatchDrag.dy, greaterThan(pipBefore.dy + 20));

      final watchCenter = tester.getCenter(
        find.byKey(const Key('terminal-desk-pip-watch')),
      );
      await tester.tapAt(watchCenter);
      await tester.pump(const Duration(milliseconds: 50));
      await tester.tapAt(watchCenter);
      await tester.pump();
      expect(ctrl.interactive, isTrue);

      // 6. 交接光标连续性：takeHandoff 携带光标，adoptHandoff 还原光标并默认触控板
      final movedCursor = DeskPoint(ctrl.cursor.x, ctrl.cursor.y);
      final handoff = ctrl.takeHandoff();
      expect(handoff, isNotNull);
      expect(handoff!.cursor?.x, closeTo(movedCursor.x, 0.001));
      expect(handoff.cursor?.y, closeTo(movedCursor.y, 0.001));

      ctrl.adoptHandoff(handoff);
      await tester.pump();
      expect(ctrl.interactive, isTrue);
      expect(ctrl.cursor.x, closeTo(movedCursor.x, 0.001));
      expect(ctrl.cursor.y, closeTo(movedCursor.y, 0.001));

      await tester.runAsync(() => ctrl.close());
      await tester.pumpAndSettle();
    },
    timeout: const Timeout(Duration(seconds: 15)),
  );

  testWidgets(
    'DeskPipOverlay displays privacy shield state, reflects live updates, toggles with off-confirm above Navigator, and shows docked shield icon',
    (tester) async {
      final rpc = _FakePipRpc();
      final receiver = _FakePipReceiver();
      final model = _FakePipModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);

      final ctrl = DeskPipController(model);
      addTearDown(ctrl.dispose);
      final navigatorKey = GlobalKey<NavigatorState>();

      await tester.pumpWidget(
        MaterialApp(
          navigatorKey: navigatorKey,
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          builder: (context, child) => Stack(
            children: [
              child!,
              Positioned.fill(
                child: DeskPipOverlay(
                  controller: ctrl,
                  topSafe: 12,
                  bottomInset: 64,
                  navigatorKey: navigatorKey,
                  onExpandFullscreen: () {},
                ),
              ),
            ],
          ),
          home: const Scaffold(body: Center(child: Text('Home'))),
        ),
      );

      unawaited(
        ctrl.open(
          initialSize: const Size(390, 844),
          receiverOverride: receiver,
        ),
      );
      for (var i = 0; i < 10 && !rpc.frames.hasListener; i++) {
        await tester.pump();
        await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      }
      rpc.frames.add({
        'type': 'ready',
        'port': 9000,
        'codec': 'hevc',
        'nonceB64': base64.encode(Uint8List(16)),
        'shield': true,
        'shielded': false,
      });
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      receiver.emitVideo();
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      final shieldBadge = find.byKey(const Key('terminal-desk-pip-shield'));
      expect(shieldBadge, findsOneWidget);
      expect(ctrl.shieldSupported, isTrue);
      expect(ctrl.shielded, isFalse);
      expect(find.text('保护'), findsNothing);

      // 1. 失败时（如 Mac 未设屏保密码）展示友好错误并保持原状态
      rpc.shieldError = RpcException(
        'password_required',
        'set a screen saver password on your Mac first',
      );
      await tester.tap(shieldBadge);
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(rpc.shieldCalls, [true]);
      expect(ctrl.shielded, isFalse);
      expect(find.text('请先在电脑端设置隐私屏保密码'), findsOneWidget);
      expect(receiver.timeline, isEmpty);

      // 2. 点击徽标一键开启屏幕保护，不透传给底层触控板
      rpc.shieldError = null;
      await tester.tap(shieldBadge);
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(rpc.shieldCalls, [true, true]);
      expect(ctrl.shielded, isTrue);
      expect(find.text('保护'), findsOneWidget);
      expect(find.text('已开启屏幕保护'), findsOneWidget);
      expect(receiver.timeline, isEmpty);

      // 3. 贴边收折后在小耳朵上显示屏幕保护图标，展开后保留状态
      await tester.tap(find.byKey(const Key('terminal-desk-pip-dock')));
      await tester.pump();
      expect(
        find.byKey(const Key('terminal-desk-pip-edge-shield')),
        findsOneWidget,
      );
      await tester.tap(find.byKey(const Key('terminal-desk-pip-edge')));
      await tester.pump();
      expect(find.text('保护'), findsOneWidget);

      // 4. 关闭屏幕保护需经底部确认框；点取消不关闭且小窗恢复可见
      await tester.tap(shieldBadge);
      await tester.pumpAndSettle();
      expect(find.text('关闭屏幕保护？'), findsOneWidget);
      expect(find.byKey(const Key('terminal-desk-pip')), findsNothing);
      await tester.tap(find.text('取消'));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('terminal-desk-pip')), findsOneWidget);
      expect(rpc.shieldCalls, [true, true]);
      expect(ctrl.shielded, isTrue);

      // 5. 确认关闭保护后发 RPC 并更新徽标与提示
      await tester.tap(shieldBadge);
      await tester.pumpAndSettle();
      await tester.tap(find.text('关闭保护'));
      await tester.pumpAndSettle();
      expect(rpc.shieldCalls, [true, true, false]);
      expect(ctrl.shielded, isFalse);
      expect(find.text('保护'), findsNothing);
      expect(find.text('已关闭屏幕保护'), findsOneWidget);

      // 6. Mac 侧实时推送 shielded / unshielded 状态，小窗实时同步并在 handoff 中保留
      rpc.frames.add({'type': 'state', 'state': 'shielded'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(ctrl.shielded, isTrue);
      expect(find.text('保护'), findsOneWidget);

      final handoff = ctrl.takeHandoff();
      expect(handoff, isNotNull);
      expect(handoff!.shieldSupported, isTrue);
      expect(handoff.shielded, isTrue);
      // 交接后原控制器复位状态，避免残留
      expect(ctrl.shieldSupported, isFalse);
      expect(ctrl.shielded, isFalse);

      ctrl.adoptHandoff(handoff);
      await tester.pump();
      expect(ctrl.shieldSupported, isTrue);
      expect(ctrl.shielded, isTrue);
      expect(find.text('保护'), findsOneWidget);

      rpc.frames.add({'type': 'state', 'state': 'unshielded'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(ctrl.shielded, isFalse);
      expect(find.text('保护'), findsNothing);

      await tester.runAsync(() => ctrl.close());
      await tester.pumpAndSettle();
    },
    timeout: const Timeout(Duration(seconds: 15)),
  );

  testWidgets(
    'DeskPipOverlay supports lock-screen password entry, remember-on-unlock, one-tap saved unlock, forget, docked lock icon, and handoff',
    (tester) async {
      final rpc = _FakePipRpc();
      final receiver = _FakePipReceiver();
      final model = _FakePipModel(rpc);
      final passwords = _MemoryPasswordStore();
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);

      final ctrl = DeskPipController(model, passwords: passwords);
      addTearDown(ctrl.dispose);
      final navigatorKey = GlobalKey<NavigatorState>();

      // 验证最小宽度 204×132 下锁屏胶囊无溢出
      ctrl.updateRect(const Rect.fromLTWH(20, 80, 204, 132));

      await tester.pumpWidget(
        MaterialApp(
          navigatorKey: navigatorKey,
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          builder: (context, child) => Stack(
            children: [
              child!,
              Positioned.fill(
                child: DeskPipOverlay(
                  controller: ctrl,
                  topSafe: 12,
                  bottomInset: 64,
                  navigatorKey: navigatorKey,
                  onExpandFullscreen: () {},
                ),
              ),
            ],
          ),
          home: const Scaffold(body: Center(child: Text('Home'))),
        ),
      );

      unawaited(
        ctrl.open(
          initialSize: const Size(390, 844),
          receiverOverride: receiver,
        ),
      );
      for (var i = 0; i < 10 && !rpc.frames.hasListener; i++) {
        await tester.pump();
        await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      }
      rpc.frames.add({
        'type': 'ready',
        'port': 9000,
        'codec': 'hevc',
        'nonceB64': base64.encode(Uint8List(16)),
        'password': true,
      });
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      receiver.emitVideo();
      await tester.pump();

      // 1. 收到 locked 后显示锁屏胶囊（未保存密码时展示「输入密码」，无钥匙按钮）
      rpc.frames.add({'type': 'state', 'state': 'locked'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      expect(find.byKey(const Key('terminal-desk-pip-locked')), findsOneWidget);
      expect(find.byKey(const Key('terminal-desk-pip-unlock')), findsOneWidget);
      expect(
        find.byKey(const Key('terminal-desk-pip-unlock-edit')),
        findsNothing,
      );
      expect(find.text('输入密码'), findsOneWidget);

      // 2. 点击「输入密码」：小窗暂避让隐藏并弹出输入底栏；输入密码、勾记住并提交
      await tester.tap(find.byKey(const Key('terminal-desk-pip-unlock')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('terminal-desk-pip')), findsNothing);
      expect(find.byKey(const Key('desk-password')), findsOneWidget);

      await tester.enterText(find.byKey(const Key('desk-password')), 'Pass!1');
      await tester.tap(find.byKey(const Key('desk-password-remember')));
      await tester.pump();
      await tester.tap(find.byKey(const Key('desk-unlock-send')));
      await tester.pumpAndSettle();

      // 恢复小窗、仅发出密码事件（不透传触控板点击）、进入冷却中
      expect(find.byKey(const Key('terminal-desk-pip')), findsOneWidget);
      expect(receiver.timeline.length, 1);
      expect(receiver.timeline.single.kind, deskEventPassword);
      expect(receiver.timeline.single.text, 'Pass!1');
      expect(find.text('正在解锁…'), findsOneWidget);

      // 3. 收到 password_typed 后再收到 unlocked：写入钥匙串并提示「已记住密码」
      rpc.frames.add({'type': 'state', 'state': 'password_typed'});
      rpc.frames.add({'type': 'state', 'state': 'unlocked'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      expect(find.byKey(const Key('terminal-desk-pip-locked')), findsNothing);
      expect(passwords.entries['pip-test-key'], 'Pass!1');
      expect(find.text('已记住密码'), findsOneWidget);

      // 4. 再次锁屏：识别到已保存密码，展示「解锁」与钥匙按钮；贴边收折显示锁图标
      rpc.frames.add({'type': 'state', 'state': 'locked'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      expect(find.byKey(const Key('terminal-desk-pip-locked')), findsOneWidget);
      expect(
        find.byKey(const Key('terminal-desk-pip-unlock-edit')),
        findsOneWidget,
      );
      expect(find.text('解锁'), findsOneWidget);

      await tester.tap(find.byKey(const Key('terminal-desk-pip-dock')));
      await tester.pump();
      expect(
        find.byKey(const Key('terminal-desk-pip-edge-lock')),
        findsOneWidget,
      );
      await tester.tap(find.byKey(const Key('terminal-desk-pip-edge')));
      await tester.pump();

      // 5. 一键解锁：无需弹窗直接发送已存密码，且冷却期间连点不重发
      await tester.tap(find.byKey(const Key('terminal-desk-pip-unlock')));
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      expect(receiver.timeline.length, 2);
      expect(receiver.timeline.last.kind, deskEventPassword);
      expect(receiver.timeline.last.text, 'Pass!1');
      expect(find.text('正在解锁…'), findsOneWidget);

      await tester.tap(find.byKey(const Key('terminal-desk-pip-unlock')));
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      expect(receiver.timeline.length, 2);

      // 收到 unlocked 提前结束冷却
      rpc.frames.add({'type': 'state', 'state': 'unlocked'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(ctrl.unlocking, isFalse);

      // 6. Handoff 交接保留锁屏状态并重查钥匙串
      rpc.frames.add({'type': 'state', 'state': 'locked'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      final handoff = ctrl.takeHandoff();
      expect(handoff, isNotNull);
      expect(handoff!.macLocked, isTrue);
      expect(handoff.passwordEvent, isTrue);

      ctrl.adoptHandoff(handoff);
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(ctrl.macLocked, isTrue);
      expect(ctrl.passwordSaved, isTrue);
      expect(find.text('解锁'), findsOneWidget);

      // 7. 点击钥匙按钮忘掉密码：删除钥匙串记录并切回「输入密码」
      await tester.tap(find.byKey(const Key('terminal-desk-pip-unlock-edit')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-password-forget')));
      await tester.pumpAndSettle();

      expect(passwords.entries, isEmpty);
      expect(ctrl.passwordSaved, isFalse);
      expect(find.text('输入密码'), findsOneWidget);
      expect(find.text('已忘掉记住的密码'), findsOneWidget);

      await tester.runAsync(() => ctrl.close());
      await tester.pumpAndSettle();
    },
    timeout: const Timeout(Duration(seconds: 15)),
  );

  testWidgets(
    'DeskPipOverlay guards against old desktop without password event and skips saving if unlocked without password_typed',
    (tester) async {
      final rpc = _FakePipRpc();
      final receiver = _FakePipReceiver();
      final model = _FakePipModel(rpc);
      final passwords = _MemoryPasswordStore();
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);

      final ctrl = DeskPipController(model, passwords: passwords);
      addTearDown(ctrl.dispose);
      final navigatorKey = GlobalKey<NavigatorState>();

      await tester.pumpWidget(
        MaterialApp(
          navigatorKey: navigatorKey,
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          builder: (context, child) => Stack(
            children: [
              child!,
              Positioned.fill(
                child: DeskPipOverlay(
                  controller: ctrl,
                  topSafe: 12,
                  bottomInset: 64,
                  navigatorKey: navigatorKey,
                  onExpandFullscreen: () {},
                ),
              ),
            ],
          ),
          home: const Scaffold(body: Center(child: Text('Home'))),
        ),
      );

      // 场景 A：旧版电脑（ready 无 password: true）提示升级且不弹输入框
      unawaited(
        ctrl.open(
          initialSize: const Size(390, 844),
          receiverOverride: receiver,
        ),
      );
      for (var i = 0; i < 10 && !rpc.frames.hasListener; i++) {
        await tester.pump();
        await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      }
      rpc.frames.add({
        'type': 'ready',
        'port': 9000,
        'codec': 'hevc',
        'nonceB64': base64.encode(Uint8List(16)),
      });
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      rpc.frames.add({'type': 'state', 'state': 'locked'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      await tester.tap(find.byKey(const Key('terminal-desk-pip-unlock')));
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(find.byKey(const Key('desk-password')), findsNothing);
      expect(find.byKey(const Key('terminal-desk-pip-note')), findsOneWidget);
      expect(receiver.timeline, isEmpty);

      await tester.runAsync(() => ctrl.close());
      await tester.pumpAndSettle();

      // 场景 B：未收到 password_typed 就 unlocked（如本机 Touch ID 解锁）时不得保存密码
      unawaited(
        ctrl.open(
          initialSize: const Size(390, 844),
          receiverOverride: receiver,
        ),
      );
      for (var i = 0; i < 10 && !rpc.frames.hasListener; i++) {
        await tester.pump();
        await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      }
      rpc.frames.add({
        'type': 'ready',
        'port': 9000,
        'codec': 'hevc',
        'nonceB64': base64.encode(Uint8List(16)),
        'password': true,
      });
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      rpc.frames.add({'type': 'state', 'state': 'locked'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      await tester.tap(find.byKey(const Key('terminal-desk-pip-unlock')));
      await tester.pumpAndSettle();
      await tester.enterText(find.byKey(const Key('desk-password')), 'WrongPw');
      await tester.tap(find.byKey(const Key('desk-password-remember')));
      await tester.pump();
      await tester.tap(find.byKey(const Key('desk-unlock-send')));
      await tester.pumpAndSettle();

      // 跳过 password_typed 直接 unlocked
      rpc.frames.add({'type': 'state', 'state': 'unlocked'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      expect(passwords.entries, isEmpty);
      expect(ctrl.passwordSaved, isFalse);

      // 场景 C：密码弹层打开期间 Mac 已在本地解锁，提交时提示「Mac 已经解锁，密码没有发送」且不发包
      final beforeCount = receiver.timeline.length;
      rpc.frames.add({'type': 'state', 'state': 'locked'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();

      await tester.tap(find.byKey(const Key('terminal-desk-pip-unlock')));
      await tester.pumpAndSettle();
      rpc.frames.add({'type': 'state', 'state': 'unlocked'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.enterText(find.byKey(const Key('desk-password')), 'LatePw');
      await tester.pump();
      await tester.tap(find.byKey(const Key('desk-unlock-send')));
      await tester.pumpAndSettle();

      expect(receiver.timeline.length, beforeCount);
      expect(find.text('Mac 已经解锁，密码没有发送'), findsOneWidget);

      // 场景 D：密码弹层打开期间小窗被关闭，迟到的「忘掉密码」提交被 sessionGen 忽略不误删钥匙串
      passwords.entries['pip-test-key'] = 'KeepMe';
      rpc.frames.add({'type': 'state', 'state': 'locked'});
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      await tester.pump();
      expect(ctrl.passwordSaved, isTrue);

      await tester.tap(find.byKey(const Key('terminal-desk-pip-unlock-edit')));
      await tester.pumpAndSettle();
      await tester.runAsync(() => ctrl.close());
      await tester.pump();
      await tester.tap(find.byKey(const Key('desk-password-forget')));
      await tester.pumpAndSettle();

      expect(passwords.entries['pip-test-key'], 'KeepMe');
    },
    timeout: const Timeout(Duration(seconds: 15)),
  );

  testWidgets(
    'DeskPipController preserves resumeToken/hasFrame on transient closed error and resumes seamlessly on new RPC',
    (tester) async {
      final rpc1 = _WarmPipRpc();
      final rpc2 = _WarmPipRpc();
      final receiver = _WarmPipReceiver();
      final model = _SwappablePipModel(rpc1);
      addTearDown(model.dispose);
      addTearDown(rpc1.frames.close);
      addTearDown(rpc2.frames.close);
      addTearDown(receiver.frames.close);

      final ctrl = DeskPipController(model);
      addTearDown(ctrl.dispose);

      unawaited(
        ctrl.open(
          initialSize: const Size(390, 844),
          receiverOverride: receiver,
        ),
      );
      for (var i = 0; i < 10 && !rpc1.frames.hasListener; i++) {
        await tester.pump();
        await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      }
      rpc1.frames.add({
        'type': 'ready',
        'port': 9001,
        'codec': 'hevc',
        'nonceB64': base64.encode(Uint8List(16)),
        'pause': true,
        'resume': {'token': 'tok-pip-closed', 'graceSec': 60},
      });
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      receiver.frames.add(
        const DeskStats(
          video: true,
          hasFrame: true,
          linkAlive: true,
          width: 1600,
          height: 900,
        ),
      );
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));

      expect(ctrl.up, isTrue);
      expect(ctrl.warmState.resumeToken, 'tok-pip-closed');
      expect(ctrl.warmState.hasFrame, isTrue);
      final texBefore = ctrl.textureId;
      expect(texBefore, isNotNull);

      // 模拟瞬时断链：旧流先抛出 RpcException('closed')
      rpc1.frames.addError(RpcException('closed', 'connection closed'));
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));

      // 必须保留 resumeToken、hasFrame 与纹理，不进入 failed/disconnected 黑屏
      expect(ctrl.warmState.resumeToken, 'tok-pip-closed');
      expect(ctrl.warmState.hasFrame, isTrue);
      expect(ctrl.textureId, texBefore);
      expect(ctrl.errorCode, isNull);
      expect(ctrl.resuming, isTrue);

      // 新 RPC 到位后自动走 desk.resume + rekey 无缝续接
      model.swapRpc(rpc2);
      for (var i = 0; i < 10 && !rpc2.frames.hasListener; i++) {
        await tester.pump();
        await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      }
      expect(
        rpc2.subscribes.any(
          (s) => s.$1 == 'desk.resume' && s.$2['token'] == 'tok-pip-closed',
        ),
        isTrue,
      );
      rpc2.frames.add({
        'type': 'ready',
        'port': 9002,
        'codec': 'hevc',
        'nonceB64': base64.encode(Uint8List(16)),
        'pause': true,
        'resumed': true,
        'resume': {'token': 'tok-pip-2', 'graceSec': 60},
      });
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      receiver.frames.add(
        const DeskStats(
          video: true,
          hasFrame: true,
          linkAlive: true,
          width: 1600,
          height: 900,
        ),
      );
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));

      expect(receiver.calls, contains('rekey'));
      expect(ctrl.up, isTrue);
      expect(ctrl.resuming, isFalse);

      await tester.runAsync(() => ctrl.close());
    },
    timeout: const Timeout(Duration(seconds: 15)),
  );

  testWidgets(
    'DeskPipController reconnects automatically instead of freezing after background pause timeout or background stream end',
    (tester) async {
      var now = DateTime(2027, 1, 1, 12, 0, 0);
      final rpc = _WarmPipRpc();
      final receiver = _WarmPipReceiver();
      final model = _SwappablePipModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);

      final ctrl = DeskPipController(model, clock: () => now);
      addTearDown(ctrl.dispose);

      Future<void> pumpTicks([int count = 6]) async {
        for (var i = 0; i < count; i++) {
          await tester.pump();
          await tester.runAsync(() => Future<void>.delayed(Duration.zero));
        }
      }

      unawaited(
        ctrl.open(
          initialSize: const Size(390, 844),
          receiverOverride: receiver,
        ),
      );
      await pumpTicks(10);
      rpc.frames.add({
        'type': 'ready',
        'port': 9001,
        'codec': 'hevc',
        'nonceB64': base64.encode(Uint8List(16)),
        'pause': true,
        'resume': {'token': 'tok-bg-1', 'graceSec': 60},
      });
      await pumpTicks();
      receiver.frames.add(
        const DeskStats(
          video: true,
          hasFrame: true,
          linkAlive: true,
          width: 1600,
          height: 900,
        ),
      );
      await pumpTicks();
      expect(ctrl.up, isTrue);
      expect(
        rpc.subscribes.where((s) => s.$1 == 'desk.subscribe').length,
        1,
      );

      // 场景 1：退后台后进程被挂起超过 60s（Timer 未触发），回前台不得卡在过期暂停态，自动重新拉流
      ctrl.didChangeAppLifecycleState(AppLifecycleState.paused);
      await pumpTicks();
      now = now.add(const Duration(seconds: 120));
      ctrl.didChangeAppLifecycleState(AppLifecycleState.resumed);
      await pumpTicks(10);

      expect(
        rpc.subscribes.where((s) => s.$1 == 'desk.subscribe').length,
        2,
      );
      rpc.frames.add({
        'type': 'ready',
        'port': 9002,
        'codec': 'hevc',
        'nonceB64': base64.encode(Uint8List(16)),
        'pause': true,
        'resume': {'token': 'tok-bg-2', 'graceSec': 60},
      });
      await pumpTicks();
      receiver.frames.add(
        const DeskStats(
          video: true,
          hasFrame: true,
          linkAlive: true,
          width: 1600,
          height: 900,
        ),
      );
      await pumpTicks();
      expect(ctrl.up, isTrue);

      // 场景 2：退后台期间服务端因超时推 end 帧使 warm.phase 回到 idle（但 visible 仍为 true），
      // 回前台须自动重新订阅拉流，不得被 open() 的 if (_visible) return 短路冻结。
      ctrl.didChangeAppLifecycleState(AppLifecycleState.paused);
      await pumpTicks();
      rpc.frames.add({'type': 'end', 'reason': 'timeout'});
      await pumpTicks();
      expect(ctrl.visible, isTrue);
      expect(ctrl.up, isFalse);

      ctrl.didChangeAppLifecycleState(AppLifecycleState.resumed);
      await pumpTicks(10);

      expect(
        rpc.subscribes.where((s) => s.$1 == 'desk.subscribe').length,
        3,
      );
      rpc.frames.add({
        'type': 'ready',
        'port': 9003,
        'codec': 'hevc',
        'nonceB64': base64.encode(Uint8List(16)),
        'pause': true,
        'resume': {'token': 'tok-bg-3', 'graceSec': 60},
      });
      await pumpTicks();
      receiver.frames.add(
        const DeskStats(
          video: true,
          hasFrame: true,
          linkAlive: true,
          width: 1600,
          height: 900,
        ),
      );
      await pumpTicks();
      expect(ctrl.up, isTrue);

      await tester.runAsync(() => ctrl.close());
    },
    timeout: const Timeout(Duration(seconds: 15)),
  );
}

class _MemoryPasswordStore extends DeskPasswordStore {
  final entries = <String, String>{};

  @override
  Future<bool> has(String key) async => entries.containsKey(key);

  @override
  Future<String?> read(String key) async => entries[key];

  @override
  Future<bool> save(String key, String password) async {
    entries[key] = password;
    return true;
  }

  @override
  Future<int> count() async => entries.length;

  @override
  Future<void> forget(String key) async {
    entries.remove(key);
  }

  @override
  Future<void> forgetAll() async {
    entries.clear();
  }
}

class _FakePipReceiver extends DeskReceiver {
  final frames = StreamController<DeskStats>.broadcast();
  final timeline = <DeskWireEvent>[];
  final _seenSeq = <int>{};
  var _ack = 0;

  void emitVideo() {
    frames.add(DeskStats(video: true, width: 1600, height: 900, ack: _ack));
  }

  @override
  Future<int> start({
    String? host,
    int? port,
    String? tsHost,
    int? tsPort,
    String? relay,
    Uint8List? relayToken,
    required Uint8List keyToPhone,
    required Uint8List keyToMac,
    DeskCodec codec = DeskCodec.hevc,
    bool nack = false,
  }) async => 1;

  @override
  Stream<DeskStats> stats() => frames.stream;

  @override
  Future<void> sendInput(Uint8List plain) async {
    final decoded = decodeDeskInput(plain);
    if (decoded == null) return;
    var maxSeq = _ack;
    for (final event in decoded) {
      if (event.kind == deskEventMove) {
        timeline.add(event);
      } else if (_seenSeq.add(event.seq)) {
        timeline.add(event);
        if (event.seq > maxSeq) maxSeq = event.seq;
      }
    }
    if (maxSeq > _ack) {
      _ack = maxSeq;
      emitVideo();
    }
  }

  @override
  Future<void> stop() async {}
}

class _FakePipRpc implements PhoneRpc {
  final frames = StreamController<Map<String, Object?>>.broadcast();
  final shieldCalls = <bool>[];
  Object? shieldError;

  @override
  final E2eeSession session = E2eeSession(
    id: Uint8List(16),
    sendKey: Uint8List(32),
    recvKey: Uint8List(32),
    transcriptHash: Uint8List(32),
  );

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async => RpcStream(method, frames.stream, () async {});

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    if (method == 'desk.shield') {
      final on = params['on'] == true;
      shieldCalls.add(on);
      if (shieldError case final err?) throw err;
      return {'shielded': on};
    }
    if (method == 'desk.unsubscribe') {
      frames.add({'type': 'end', 'reason': 'unsubscribed'});
    }
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _FakePipModel extends PosseAppModel {
  _FakePipModel(this.rpc)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  @override
  final PhoneRpc rpc;

  @override
  PairingOffer? get offer => PairingOffer(
    endpoint: 'ws://127.0.0.1:6789',
    endpoints: const ['ws://127.0.0.1:6789'],
    publicKeyB64: 'pip-test-key',
    deviceToken: 'tok',
  );

  @override
  String get connectedUrl => 'ws://127.0.0.1:6789';
}

class _WarmPipReceiver extends _FakePipReceiver {
  final calls = <String>[];

  @override
  Future<int> start({
    String? host,
    int? port,
    String? tsHost,
    int? tsPort,
    String? relay,
    Uint8List? relayToken,
    required Uint8List keyToPhone,
    required Uint8List keyToMac,
    DeskCodec codec = DeskCodec.hevc,
    bool nack = false,
  }) async {
    calls.add('start');
    return 1;
  }

  @override
  Future<int> rekey({
    String? host,
    int? port,
    String? tsHost,
    int? tsPort,
    String? relay,
    Uint8List? relayToken,
    required Uint8List keyToPhone,
    required Uint8List keyToMac,
    DeskCodec codec = DeskCodec.hevc,
    bool nack = false,
  }) async {
    calls.add('rekey');
    return 1;
  }

  @override
  Future<void> pause() async {
    calls.add('pause');
  }

  @override
  Future<void> resume() async {
    calls.add('resume');
  }

  @override
  Future<void> stop() async {
    calls.add('stop');
  }
}

class _WarmPipRpc extends _FakePipRpc {
  final subscribes = <(String, Map<String, Object?>)>[];

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async {
    subscribes.add((method, Map<String, Object?>.of(params)));
    return RpcStream(method, frames.stream, () async {});
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    if (method == 'desk.pause') {
      return {'paused': params['paused'] == true, 'graceSec': 60};
    }
    return super.call(method, params, timeout: timeout);
  }
}

class _SwappablePipModel extends PosseAppModel {
  _SwappablePipModel(this._rpc)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  PhoneRpc? _rpc;

  @override
  PhoneRpc? get rpc => _rpc;

  void swapRpc(PhoneRpc? next) {
    _rpc = next;
    notifyListeners();
  }

  @override
  PairingOffer? get offer => PairingOffer(
    endpoint: 'ws://127.0.0.1:6789',
    endpoints: const ['ws://127.0.0.1:6789'],
    publicKeyB64: 'pip-test-key',
    deviceToken: 'tok',
  );

  @override
  String get connectedUrl => 'ws://127.0.0.1:6789';
}
