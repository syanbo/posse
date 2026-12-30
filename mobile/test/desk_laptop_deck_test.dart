import 'dart:async';
import 'dart:ui' as ui;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/desk/desk_page.dart';
import 'package:posse_mobile/desk/key_bar.dart';
import 'package:posse_mobile/desk/laptop_deck.dart';
import 'package:posse_mobile/desk/mods.dart';
import 'package:posse_mobile/desk/plugin.dart';
import 'package:posse_mobile/desk/posture.dart';
import 'package:posse_mobile/desk/toolbar.dart';
import 'package:posse_mobile/desk/wire.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';

void main() {
  testWidgets(
    'laptop mode supports typing -> moving pointer on trackpad -> clicking -> typing without lift or reconnect',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      const duoSize = Size(669, 951);
      const hinge = Rect.fromLTWH(0, 465, 669, 20);
      _setSurface(tester, duoSize);

      final rpc = _TestDeskRpc();
      final receiver = _TestDeskReceiver();
      final model = _TestDeskModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      // 即使全局设置为「直接点按」模式，笔记本下半屏触控板仍按触控板工作，且上半屏显示指针环。
      model.updateSettings((s) {
        s.deskGesturesSeen = true;
        s.deskTrackpad = false;
      });

      await tester.pumpWidget(
        _wrapWithFeatures(
          features: const [
            ui.DisplayFeature(
              bounds: hinge,
              type: ui.DisplayFeatureType.hinge,
              state: ui.DisplayFeatureState.postureHalfOpened,
            ),
          ],
          child: DeskPage(model: model, receiver: receiver),
        ),
      );
      await tester.pump();
      receiver.emitVideo();
      await tester.pumpAndSettle();

      // 校验上下分屏结构与不重复渲染全屏 DeskKeyBar
      expect(find.byKey(const Key('desk-laptop-deck')), findsOneWidget);
      expect(find.byKey(const Key('desk-laptop-keyboard')), findsOneWidget);
      expect(find.byKey(const Key('desk-laptop-trackpad')), findsOneWidget);
      expect(find.byType(DeskKeyBar), findsNothing);
      expect(find.byKey(const Key('desk-cursor-ring')), findsOneWidget);

      final pictureFinder = find.byKey(const Key('desk-picture'));
      final deckFinder = find.byKey(const Key('desk-laptop-deck'));
      final pictureBefore = tester.getRect(pictureFinder);
      final deckRect = tester.getRect(deckFinder);
      expect(pictureBefore.bottom, lessThanOrEqualTo(hinge.top + 0.01));
      expect(deckRect.top, closeTo(hinge.bottom, 0.01));

      // 校验 MacBook ANSI 键盘错位与等宽：1 -> q (0.5u)、q -> a (0.25u)、a -> z (0.5u)
      final rect1 = tester.getRect(find.byKey(const Key('desk-laptop-key-1')));
      final rectQ = tester.getRect(find.byKey(const Key('desk-laptop-key-q')));
      final rectA = tester.getRect(find.byKey(const Key('desk-laptop-key-a')));
      final rectZ = tester.getRect(find.byKey(const Key('desk-laptop-key-z')));
      expect(rectQ.width, closeTo(rect1.width, 0.5));
      expect(rectA.width, closeTo(rect1.width, 0.5));
      expect(rectZ.width, closeTo(rect1.width, 0.5));
      expect(rectQ.left, greaterThan(rect1.left + rect1.width * 0.35));
      expect(rectA.left, greaterThan(rectQ.left + rect1.width * 0.15));
      expect(rectZ.left, greaterThan(rectA.left + rect1.width * 0.35));
      expect(find.byKey(const Key('desk-laptop-key-tab')), findsOneWidget);
      expect(find.byKey(const Key('desk-laptop-key-capslock')), findsOneWidget);
      expect(
        find.byKey(const Key('desk-laptop-key-shift-right')),
        findsOneWidget,
      );
      expect(
        find.byKey(const Key('desk-laptop-key-input-source')),
        findsOneWidget,
      );
      expect(find.byKey(const Key('desk-laptop-key-left')), findsOneWidget);
      expect(find.byKey(const Key('desk-laptop-key-up')), findsOneWidget);
      expect(find.byKey(const Key('desk-laptop-key-down')), findsOneWidget);
      expect(find.byKey(const Key('desk-laptop-key-right')), findsOneWidget);

      // 1. 用内置 Mac 键盘打字：a、⇧+b（均走原生 HID 键码以支持 Mac 中文输入法）、🌐 切输入法、
      //    Space、⌘+c、⌫、⌦
      await tester.tap(find.byKey(const Key('desk-laptop-key-a')));
      await tester.pump();
      await tester.tap(find.byKey(const Key('desk-laptop-key-shift')));
      await tester.pump();
      expect(find.text('B'), findsOneWidget);
      await tester.tap(find.byKey(const Key('desk-laptop-key-b')));
      await tester.pump();
      // 单次 Shift 消费后字母回到小写
      expect(find.text('b'), findsOneWidget);
      await tester.tap(find.byKey(const Key('desk-laptop-key-input-source')));
      await tester.pump();
      await tester.tap(find.byKey(const Key('desk-laptop-key-space')));
      await tester.pump();
      await tester.tap(find.byKey(const Key('desk-laptop-mod-command')));
      await tester.pump();
      await tester.tap(find.byKey(const Key('desk-laptop-key-c')));
      await tester.pump();
      await tester.tap(find.byKey(const Key('desk-laptop-key-backspace')));
      await tester.pump();
      await tester.tap(find.byKey(const Key('desk-laptop-key-forward-delete')));
      await tester.pump();

      // 2. 在下半屏独立触控板上滑动移指针并轻点左键
      final cursorBefore = tester.getCenter(
        find.byKey(const Key('desk-cursor-ring')),
      );
      final padCenter = tester.getCenter(
        find.byKey(const Key('desk-laptop-trackpad')),
      );
      final drag = await tester.startGesture(padCenter);
      await tester.pump(const Duration(milliseconds: 20));
      await drag.moveBy(const Offset(48, -32));
      await tester.pump(const Duration(milliseconds: 20));
      await drag.moveBy(const Offset(48, -24));
      await tester.pump(const Duration(milliseconds: 20));
      await drag.up();
      await tester.pumpAndSettle();

      final cursorAfter = tester.getCenter(
        find.byKey(const Key('desk-cursor-ring')),
      );
      expect(cursorAfter.dx, greaterThan(cursorBefore.dx + 20));
      expect(cursorAfter.dy, lessThan(cursorBefore.dy - 10));

      // 在触控板上轻点左键（点击上半屏新位置）
      await tester.tapAt(padCenter);
      await tester.pumpAndSettle();

      // 3. 继续用内置键盘输入 z 和回车
      await tester.tap(find.byKey(const Key('desk-laptop-key-z')));
      await tester.pump();
      await tester.tap(find.byKey(const Key('desk-laptop-key-return')));
      await tester.pumpAndSettle();

      // 验证完整输入事件顺序：全部走原生 HID 键码，前半段打字 -> 切输入法 -> 指针移动与点击 -> 后半段打字
      final events = receiver.timeline;
      expect(events.where((e) => e.kind == deskEventText), isEmpty);
      final idxA = events.indexWhere(
        (e) => e.kind == deskEventKeyDown && e.hid == deskCharHid['a'] && e.mods == 0,
      );
      final idxUpperB = events.indexWhere(
        (e) =>
            e.kind == deskEventKeyDown &&
            e.hid == deskCharHid['b'] &&
            e.mods == deskModBit(DeskMod.shift),
      );
      final idxSwitchInput = events.indexWhere(
        (e) =>
            e.kind == deskEventKeyDown &&
            e.hid == 0x2C &&
            e.mods == deskModBit(DeskMod.control),
      );
      final idxSpace = events.indexWhere(
        (e) => e.kind == deskEventKeyDown && e.hid == 0x2C && e.mods == 0,
      );
      final idxCmdC = events.indexWhere(
        (e) =>
            e.kind == deskEventKeyDown &&
            e.hid == deskCharHid['c'] &&
            e.mods == deskModBit(DeskMod.command),
      );
      final idxBackspace = events.indexWhere(
        (e) => e.kind == deskEventKeyDown && e.hid == deskBackspaceHid,
      );
      final idxFwdDel = events.indexWhere(
        (e) => e.kind == deskEventKeyDown && e.hid == 0x4C,
      );
      final idxMove = events.indexWhere((e) => e.kind == deskEventMove);
      final idxClickDown = events.indexWhere(
        (e) => e.kind == deskEventDown && e.button == deskButtonLeft,
      );
      final idxClickUp = events.indexWhere(
        (e) => e.kind == deskEventUp && e.button == deskButtonLeft,
      );
      final idxZ = events.indexWhere(
        (e) => e.kind == deskEventKeyDown && e.hid == deskCharHid['z'] && e.mods == 0,
      );
      final idxReturn = events.indexWhere(
        (e) => e.kind == deskEventKeyDown && e.hid == 0x28,
      );

      expect(idxA, greaterThanOrEqualTo(0));
      expect(idxUpperB, greaterThan(idxA));
      expect(idxSwitchInput, greaterThan(idxUpperB));
      expect(idxSpace, greaterThan(idxSwitchInput));
      expect(idxCmdC, greaterThan(idxSpace));
      expect(idxBackspace, greaterThan(idxCmdC));
      expect(idxFwdDel, greaterThan(idxBackspace));
      expect(idxMove, greaterThan(idxFwdDel));
      expect(idxClickDown, greaterThan(idxMove));
      expect(idxClickUp, greaterThan(idxClickDown));
      expect(idxZ, greaterThan(idxClickUp));
      expect(idxReturn, greaterThan(idxZ));

      // 4. 独立触控板双指滚动同步遵循自然 / 反向滚动偏好
      Future<List<DeskWireEvent>> padScrollDownRight(int baseId) async {
        receiver.timeline.clear();
        final f1 = await tester.startGesture(
          padCenter + const Offset(-30, -20),
          pointer: baseId,
        );
        final f2 = await tester.startGesture(
          padCenter + const Offset(30, -20),
          pointer: baseId + 1,
        );
        await f1.moveBy(const Offset(30, 40));
        await f2.moveBy(const Offset(30, 40));
        await tester.pump();
        await f1.up();
        await f2.up();
        await _flushCleanup(tester);
        final stop = await tester.startGesture(padCenter, pointer: baseId + 2);
        await stop.cancel();
        await _flushCleanup(tester);
        return [
          for (final ev in receiver.timeline)
            if (ev.kind == deskEventScroll) ev,
        ];
      }

      final padNatural = await padScrollDownRight(60);
      expect(padNatural, isNotEmpty);
      expect(padNatural.first.dx, greaterThan(0));
      expect(padNatural.first.dy, greaterThan(0));

      model.updateSettings((s) => s.deskNaturalScroll = false);
      await tester.pump();
      final padReverse = await padScrollDownRight(70);
      expect(padReverse, isNotEmpty);
      expect(padReverse.first.dx, lessThan(0));
      expect(padReverse.first.dy, lessThan(0));

      // 画面全程无 deskLift 偏移，也未重新订阅连接
      expect(tester.getRect(pictureFinder), pictureBefore);
      expect(rpc.calls, ['desk.subscribe']);
      expect(tester.takeException(), isNull);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flushCleanup(tester);
    },
  );

  testWidgets(
    'laptop mode collapses built-in keyboard on system IME and expands trackpad on pad-only toggle',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      const duoSize = Size(669, 951);
      const hinge = Rect.fromLTWH(0, 465, 669, 20);
      _setSurface(tester, duoSize);

      final rpc = _TestDeskRpc();
      final receiver = _TestDeskReceiver();
      final model = _TestDeskModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        _wrapWithFeatures(
          features: const [
            ui.DisplayFeature(
              bounds: hinge,
              type: ui.DisplayFeatureType.hinge,
              state: ui.DisplayFeatureState.postureHalfOpened,
            ),
          ],
          child: DeskPage(model: model, receiver: receiver),
        ),
      );
      await tester.pump();
      receiver.emitVideo();
      await tester.pumpAndSettle();

      final pictureBefore = tester.getRect(find.byKey(const Key('desk-picture')));
      final padHeightDefault = tester
          .getSize(find.byKey(const Key('desk-laptop-trackpad')))
          .height;
      expect(padHeightDefault, greaterThanOrEqualTo(110));

      // 1. 切换 pad-only 大触控板模式
      await tester.tap(find.byKey(const Key('desk-laptop-pad-only')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-laptop-keyboard')), findsNothing);
      final padHeightExpanded = tester
          .getSize(find.byKey(const Key('desk-laptop-trackpad')))
          .height;
      expect(padHeightExpanded, greaterThan(padHeightDefault + 100));

      // 再点一次恢复内置键盘
      await tester.tap(find.byKey(const Key('desk-laptop-pad-only')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-laptop-keyboard')), findsOneWidget);

      // 2. 点系统键盘并模拟系统软键盘弹出（viewInsets.bottom > 0）：隐藏内置键盘，保留顶栏与触控条
      await tester.tap(find.byKey(const Key('desk-laptop-ime')));
      tester.view.viewInsets = const FakeViewPadding(bottom: 260);
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-laptop-keyboard')), findsNothing);
      expect(find.byKey(const Key('desk-laptop-ime')), findsOneWidget);
      expect(find.byKey(const Key('desk-laptop-trackpad')), findsOneWidget);
      expect(
        tester.getRect(find.byKey(const Key('desk-laptop-deck'))).bottom,
        lessThanOrEqualTo(duoSize.height - 260 + 0.01),
      );
      // 上半屏无 deskLift 上移
      expect(tester.getRect(find.byKey(const Key('desk-picture'))), pictureBefore);
      expect(tester.takeException(), isNull);

      // 收起系统软键盘后内置紧凑键盘恢复
      tester.view.viewInsets = FakeViewPadding.zero;
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-laptop-keyboard')), findsOneWidget);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flushCleanup(tester);
    },
  );

  testWidgets(
    'book mode keeps floating controls, banner, and gesture hint off the vertical crease',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      const bookSize = Size(951, 669);
      const crease = Rect.fromLTWH(465, 0, 20, 669);
      const avoid = Rect.fromLTWH(461, 0, 28, 669);
      _setSurface(tester, bookSize);

      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
      );
      addTearDown(model.dispose);
      // 初始未看过手势提示，先验证手势引导卡片在左半屏不跨折痕
      await tester.pumpWidget(
        _wrapWithFeatures(
          features: const [
            ui.DisplayFeature(
              bounds: crease,
              type: ui.DisplayFeatureType.hinge,
              state: ui.DisplayFeatureState.postureHalfOpened,
            ),
          ],
          child: DeskPage(model: model),
        ),
      );
      await tester.pumpAndSettle();

      final hintCard = find.descendant(
        of: find.byKey(const Key('desk-gesture-hint')),
        matching: find.byType(Material),
      ).first;
      expect(hintCard, findsOneWidget);
      expect(tester.getRect(hintCard).right, lessThanOrEqualTo(crease.left));
      // 点右半屏遮罩同样能关闭提示
      await tester.tapAt(const Offset(750, 300));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-gesture-hint')), findsNothing);

      // 居中横幅（无插件失败卡片）应限制在左半屏居中，不压竖直折痕
      final bannerRect = tester.getRect(find.byKey(const Key('desk-banner')));
      expect(bannerRect.overlaps(crease), isFalse);
      expect(bannerRect.right, lessThanOrEqualTo(crease.left));

      // 拖动返回按钮到折痕正中央：最终落点不得与折痕（及外扩避让区）相交
      final backFinder = find.byKey(const Key('desk-toolbar-back'));
      final backStart = tester.getCenter(backFinder);
      await tester.drag(backFinder, Offset(475 - backStart.dx, 200));
      await tester.pumpAndSettle();
      final backAfter = tester.getRect(backFinder);
      expect(backAfter.overlaps(avoid), isFalse);
      expect(backAfter.overlaps(crease), isFalse);

      // 状态与悬浮工具条也均不压折痕
      expect(
        tester.getRect(find.byKey(const Key('desk-status'))).overlaps(avoid),
        isFalse,
      );
      expect(
        tester.getRect(find.byKey(const Key('desk-toolbar'))).overlaps(avoid),
        isFalse,
      );
      expect(tester.takeException(), isNull);

      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pumpAndSettle();
    },
  );

  testWidgets(
    'switching between flat and laptop preserves zoom, viewport center, and subscription',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      const duoSize = Size(669, 951);
      const hinge = Rect.fromLTWH(0, 465, 669, 20);
      _setSurface(tester, duoSize);

      final rpc = _TestDeskRpc();
      final receiver = _TestDeskReceiver();
      final postureStream = StreamController<DeskNativePosture>.broadcast();
      final model = _TestDeskModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      addTearDown(postureStream.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(
            model: model,
            receiver: receiver,
            postureChannel: DeskPostureChannel(stream: postureStream.stream),
          ),
        ),
      );
      await tester.pump();
      receiver.emitVideo();
      postureStream.add(
        const DeskNativePosture(status: DeskHingeStatus.fullyOpen),
      );
      await tester.pumpAndSettle();

      expect(find.byKey(const Key('desk-laptop-deck')), findsNothing);
      final picture = find.byKey(const Key('desk-picture'));
      final baseWidth = tester.getSize(picture).width;

      // 双指放大到约 2 倍（先跨过双指门槛完成锁定，再继续外张）
      final left = await tester.startGesture(
        const Offset(280, 475),
        pointer: 1,
      );
      final right = await tester.startGesture(
        const Offset(380, 475),
        pointer: 2,
      );
      await left.moveBy(const Offset(-10, 0));
      await right.moveBy(const Offset(10, 0));
      await left.moveBy(const Offset(-60, 0));
      await right.moveBy(const Offset(60, 0));
      await left.up();
      await right.up();
      await tester.pumpAndSettle();

      final zoomedFlatRect = tester.getRect(picture);
      final flatZoom = zoomedFlatRect.width / baseWidth;
      expect(flatZoom, greaterThan(1.5));
      // 展平态下舞台中心 (334.5, 475.5) 对应的桌面归一坐标
      final flatCenterUnit = Offset(
        (duoSize.width / 2 - zoomedFlatRect.left) / zoomedFlatRect.width,
        (duoSize.height / 2 - zoomedFlatRect.top) / zoomedFlatRect.height,
      );

      // 切换到横向半折 laptop
      postureStream.add(
        const DeskNativePosture(
          status: DeskHingeStatus.partiallyOpen,
          angleRadians: 1.7,
          divisions: [hinge],
        ),
      );
      await tester.pumpAndSettle();

      expect(find.byKey(const Key('desk-laptop-deck')), findsOneWidget);
      final laptopRect = tester.getRect(picture);
      // 上半屏 fit 宽度仍为 669，缩放倍数保持不变
      expect(laptopRect.width / baseWidth, closeTo(flatZoom, 0.05));
      final laptopCenterUnit = Offset(
        (duoSize.width / 2 - laptopRect.left) / laptopRect.width,
        (hinge.top / 2 - laptopRect.top) / laptopRect.height,
      );
      expect(laptopCenterUnit.dx, closeTo(flatCenterUnit.dx, 0.05));
      expect(laptopCenterUnit.dy, closeTo(flatCenterUnit.dy, 0.05));

      // 切回展平 flat：缩放、视口中心与订阅均保持无损
      postureStream.add(
        const DeskNativePosture(status: DeskHingeStatus.fullyOpen),
      );
      await tester.pumpAndSettle();

      expect(find.byKey(const Key('desk-laptop-deck')), findsNothing);
      final restoredRect = tester.getRect(picture);
      expect(restoredRect.width / baseWidth, closeTo(flatZoom, 0.05));
      final restoredCenterUnit = Offset(
        (duoSize.width / 2 - restoredRect.left) / restoredRect.width,
        (duoSize.height / 2 - restoredRect.top) / restoredRect.height,
      );
      expect(restoredCenterUnit.dx, closeTo(flatCenterUnit.dx, 0.05));
      expect(restoredCenterUnit.dy, closeTo(flatCenterUnit.dy, 0.05));
      expect(rpc.calls, ['desk.subscribe']);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flushCleanup(tester);
    },
  );

  testWidgets('DeskFloatingLayer pushes items off avoidBounds without overlap', (
    tester,
  ) async {
    final anchor = ValueNotifier<Offset?>(const Offset(0.5, 0.2));
    addTearDown(anchor.dispose);
    const avoid = Rect.fromLTWH(280, 0, 40, 400);

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: Scaffold(
          body: SizedBox(
            width: 600,
            height: 400,
            child: DeskFloatingLayer(
              avoidBounds: const [avoid],
              items: [
                DeskFloatingItem(
                  id: 'pill',
                  anchor: anchor,
                  onDragEnd: () {},
                  defaultPosition: (_, _) => const Offset(290, 60),
                  child: const SizedBox(
                    key: Key('avoid-pill'),
                    width: 60,
                    height: 40,
                    child: ColoredBox(color: Colors.white),
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
    await tester.pump();
    final rect = tester.getRect(find.byKey(const Key('avoid-pill')));
    expect(rect.overlaps(avoid), isFalse);
  });

  testWidgets('DeskLaptopDeck hides keyboard when height is below threshold', (
    tester,
  ) async {
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: Scaffold(
          body: SizedBox(
            width: 669,
            height: deskLaptopMinKeyboardHeight - 40,
            child: DeskLaptopDeck(
              mods: DeskMods(),
              systemKeyboardUp: false,
              systemKeyboardVisible: false,
              padOnly: false,
              onToggleSystemKeyboard: () {},
              onTogglePadOnly: () {},
              onKey: (_) {},
              onBackspace: () {},
              onChar: (_, _) {},
              onModTap: (_) {},
              onModLock: (_) {},
              onPadDown: (_) {},
              onPadMove: (_) {},
              onPadUp: (_) {},
              onPadCancel: (_) {},
            ),
          ),
        ),
      ),
    );
    await tester.pump();
    expect(find.byKey(const Key('desk-laptop-keyboard')), findsNothing);
    expect(find.byKey(const Key('desk-laptop-trackpad')), findsOneWidget);
    expect(tester.takeException(), isNull);
  });
}

Widget _wrapWithFeatures({
  required List<ui.DisplayFeature> features,
  required Widget child,
}) {
  return MaterialApp(
    theme: posseTheme(Brightness.dark),
    builder: (context, inner) => MediaQuery(
      data: MediaQuery.of(context).copyWith(displayFeatures: features),
      child: inner!,
    ),
    home: child,
  );
}

void _setSurface(WidgetTester tester, Size size) {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  tester.view.viewPadding = FakeViewPadding.zero;
  tester.view.padding = FakeViewPadding.zero;
  tester.view.viewInsets = FakeViewPadding.zero;
}

void _mockChannels(WidgetTester tester) {
  const orientation = MethodChannel('posse/desk/orientation');
  const edges = MethodChannel('posse/desk/edges');
  final messenger = tester.binding.defaultBinaryMessenger;
  messenger.setMockMethodCallHandler(orientation, (_) async => null);
  messenger.setMockMethodCallHandler(edges, (_) async => null);
  addTearDown(() {
    messenger.setMockMethodCallHandler(orientation, null);
    messenger.setMockMethodCallHandler(edges, null);
  });
}

Future<void> _flushCleanup(WidgetTester tester) async {
  for (var i = 0; i < 4; i++) {
    await tester.pump();
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
  }
  await tester.pump();
}

class _TestDeskReceiver extends DeskReceiver {
  final frames = StreamController<DeskStats>.broadcast();
  final timeline = <DeskWireEvent>[];
  final _seenSeq = <int>{};
  var _ack = 0;

  void emitVideo() {
    frames.add(DeskStats(video: true, width: 1600, height: 900, ack: _ack));
  }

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

class _TestDeskRpc implements PhoneRpc {
  final frames = StreamController<Map<String, Object?>>.broadcast();
  final calls = <String>[];

  @override
  Future<RpcStream> subscribe(
    String method,
    Map<String, Object?> params,
  ) async {
    calls.add(method);
    return RpcStream(method, frames.stream, () async {});
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    calls.add(method);
    if (method == 'desk.unsubscribe') {
      frames.add({'type': 'end', 'reason': 'unsubscribed'});
    }
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _TestDeskModel extends PosseAppModel {
  _TestDeskModel(this.rpc)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  @override
  final PhoneRpc rpc;

  @override
  String get connectedUrl => 'ws://127.0.0.1:6789';
}
