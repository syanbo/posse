import 'dart:async';
import 'dart:convert';
import 'dart:ui' as ui;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/desk/desk_page.dart';
import 'package:posse_mobile/desk/keys.dart';
import 'package:posse_mobile/desk/mods.dart';
import 'package:posse_mobile/desk/plugin.dart';
import 'package:posse_mobile/desk/wire.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
import 'package:posse_mobile/protocol/pairing.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';

final _zh = lookupAppLocalizations(const Locale('zh'));

void main() {
  testWidgets(
    'gesture hint supports interactive practice, live mode switch, and center-tap dismiss',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      _setSurface(tester, const Size(400, 844));

      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
      );
      addTearDown(model.dispose);
      model.updateSettings((s) {
        s.deskTrackpad = false;
        s.deskGesturesSeen = false;
      });

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model),
        ),
      );
      await tester.pumpAndSettle();

      // 1. 直接点按模式：点击目标进入完成态，不关闭引导
      expect(find.byKey(const Key('desk-gesture-hint')), findsOneWidget);
      expect(find.byKey(const Key('desk-gesture-try')), findsOneWidget);
      expect(find.text(_zh.deskGestureTryDirect), findsOneWidget);
      await tester.tap(find.byKey(const Key('desk-gesture-try-target')));
      await tester.pump();
      expect(find.text(_zh.deskGestureTryDone), findsOneWidget);
      expect(find.byKey(const Key('desk-gesture-hint')), findsOneWidget);

      // 2. 顶部切换模式到触控板：不关闭引导、同步设置、重置练习框
      await tester.tap(find.byKey(const Key('desk-gesture-switch-mode')));
      await tester.pump();
      expect(model.settings.deskTrackpad, isTrue);
      expect(find.text(_zh.deskModeTrackpad), findsOneWidget);
      expect(find.text(_zh.deskGestureTryTrackpad), findsOneWidget);
      expect(find.byKey(const Key('desk-gesture-hint')), findsOneWidget);

      // 拖动迷你指针向右侧目标移动并轻点完成
      final tryBox = tester.getRect(find.byKey(const Key('desk-gesture-try')));
      final cursorStart = tester.getCenter(
        find.byKey(const Key('desk-gesture-try-cursor')),
      );
      final targetCenter = tester.getCenter(
        find.byKey(const Key('desk-gesture-try-target')),
      );
      final slide = await tester.startGesture(tryBox.center);
      await slide.moveBy(targetCenter - cursorStart);
      await slide.up();
      await tester.pump();
      await tester.tapAt(tryBox.center);
      await tester.pump();
      expect(find.text(_zh.deskGestureTryDone), findsOneWidget);
      expect(find.byKey(const Key('desk-gesture-hint')), findsOneWidget);

      // 3. 点击几何中心（落在手势说明行上）照常关闭引导
      await tester.tap(find.byKey(const Key('desk-gesture-hint')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-gesture-hint')), findsNothing);
      expect(model.settings.deskGesturesSeen, isTrue);

      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pumpAndSettle();
    },
  );

  testWidgets('viewport HUD appears while zoomed and fades out cleanly', (
    tester,
  ) async {
    addTearDown(tester.view.reset);
    _mockChannels(tester);
    _setSurface(tester, const Size(800, 400));

    final rpc = _FakeRpc();
    final receiver = _FakeReceiver();
    final model = _FakeModel(rpc);
    addTearDown(model.dispose);
    addTearDown(rpc.frames.close);
    addTearDown(receiver.frames.close);
    model.updateSettings((s) => s.deskGesturesSeen = true);

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: DeskPage(model: model, receiver: receiver),
      ),
    );
    await tester.pump();
    receiver.emitVideo();
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('desk-viewport-hud')), findsNothing);

    // 双指捏合放大 -> 出现定位框与倍率文字
    final left = await tester.startGesture(const Offset(360, 200), pointer: 1);
    final right = await tester.startGesture(const Offset(440, 200), pointer: 2);
    await left.moveBy(const Offset(-10, 0));
    await right.moveBy(const Offset(10, 0));
    await left.moveBy(const Offset(-70, 0));
    await right.moveBy(const Offset(70, 0));
    await left.up();
    await right.up();
    await tester.pump();

    expect(find.byKey(const Key('desk-viewport-hud')), findsOneWidget);
    expect(find.textContaining('×'), findsOneWidget);

    // 弹出软键盘与快捷键栏时，HUD 应留在覆盖区域上方不被遮挡
    await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('desk-toolbar-shortcuts')));
    tester.view.viewInsets = const FakeViewPadding(bottom: 160);
    await tester.pump();
    // 轻挪视口再次唤起 HUD，核验其位于软键盘与快捷键栏之上
    final p1 = await tester.startGesture(const Offset(360, 100), pointer: 3);
    final p2 = await tester.startGesture(const Offset(440, 100), pointer: 4);
    await p1.moveBy(const Offset(-10, 0));
    await p2.moveBy(const Offset(10, 0));
    await p1.moveBy(const Offset(-10, 0));
    await p2.moveBy(const Offset(10, 0));
    await p1.up();
    await p2.up();
    await tester.pump();
    expect(find.byKey(const Key('desk-viewport-hud')), findsOneWidget);
    final hudRect = tester.getRect(find.byKey(const Key('desk-viewport-hud')));
    expect(hudRect.bottom, lessThanOrEqualTo(400 - 160));
    tester.view.viewInsets = FakeViewPadding.zero;

    // 静止超过 1.2s 后自动收起
    await tester.pump(const Duration(milliseconds: 1300));
    expect(find.byKey(const Key('desk-viewport-hud')), findsNothing);

    await tester.pumpWidget(const SizedBox.shrink());
    await _flush(tester);
  });

  testWidgets(
    'hiding controls restores via edge handle, three-finger tap, and Ctrl+Opt+Cmd+T',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      _setSurface(tester, const Size(800, 400));

      final rpc = _FakeRpc();
      final receiver = _FakeReceiver();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await tester.pump();
      receiver.emitVideo();
      await tester.pumpAndSettle();

      Future<void> hideViaSettings() async {
        await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
        await tester.pumpAndSettle();
        // 悬浮工具条不再放无文字的小眼睛按钮，防止误触
        expect(find.byKey(const Key('desk-toolbar-hide')), findsNothing);
        await tester.tap(find.byKey(const Key('desk-toolbar-settings')));
        await tester.pumpAndSettle();
        final hideRow = find.byKey(const Key('desk-settings-hide-chrome'));
        await tester.ensureVisible(hideRow);
        await tester.pumpAndSettle();
        await tester.tap(hideRow);
        await tester.pumpAndSettle();
        expect(find.byKey(const Key('desk-toolbar')), findsNothing);
        expect(find.byKey(const Key('desk-toolbar-back')), findsNothing);
        expect(find.byKey(const Key('desk-status')), findsNothing);
        expect(find.byKey(const Key('desk-chrome-restore')), findsOneWidget);
        expect(
          find.byKey(const Key('desk-chrome-hidden-pill')),
          findsOneWidget,
        );
      }

      // 1. 通过右侧恢复钮恢复（并验证支持沿右边上下拖动）
      await hideViaSettings();
      expect(find.text(_zh.deskToolbarHiddenHint), findsOneWidget);
      final handleBefore = tester.getCenter(
        find.byKey(const Key('desk-chrome-restore')),
      );
      await tester.drag(
        find.byKey(const Key('desk-chrome-restore')),
        const Offset(0, 60),
      );
      await tester.pumpAndSettle();
      final handleAfter = tester.getCenter(
        find.byKey(const Key('desk-chrome-restore')),
      );
      expect(handleAfter.dy, greaterThan(handleBefore.dy + 20));
      await tester.tap(find.byKey(const Key('desk-chrome-restore')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-toolbar')), findsOneWidget);
      expect(find.byKey(const Key('desk-chrome-restore')), findsNothing);
      expect(find.byKey(const Key('desk-chrome-hidden-pill')), findsNothing);

      // 1b. 通过毛玻璃提示胶囊里的「恢复」按钮立即撤销隐藏
      await hideViaSettings();
      await tester.tap(find.byKey(const Key('desk-chrome-restore-undo')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-toolbar')), findsOneWidget);
      expect(find.byKey(const Key('desk-chrome-restore')), findsNothing);

      // 2. 通过三指轻点恢复，且不向 Mac 发送任何鼠标/滚轮输入包
      await hideViaSettings();
      receiver.timeline.clear();
      final f1 = await tester.startGesture(const Offset(300, 200), pointer: 11);
      final f2 = await tester.startGesture(const Offset(360, 200), pointer: 12);
      final f3 = await tester.startGesture(const Offset(420, 200), pointer: 13);
      await tester.pump(const Duration(milliseconds: 60));
      await f1.up();
      await f2.up();
      await f3.up();
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-toolbar')), findsOneWidget);
      expect(receiver.timeline, isEmpty);

      Future<void> sendCtrlOptCmdT() async {
        await tester.sendKeyDownEvent(LogicalKeyboardKey.controlLeft);
        await tester.sendKeyDownEvent(LogicalKeyboardKey.altLeft);
        await tester.sendKeyDownEvent(LogicalKeyboardKey.metaLeft);
        await tester.sendKeyDownEvent(LogicalKeyboardKey.keyT);
        await tester.sendKeyUpEvent(LogicalKeyboardKey.keyT);
        await tester.sendKeyUpEvent(LogicalKeyboardKey.metaLeft);
        await tester.sendKeyUpEvent(LogicalKeyboardKey.altLeft);
        await tester.sendKeyUpEvent(LogicalKeyboardKey.controlLeft);
        await tester.pumpAndSettle();
      }

      // 3. 通过外接键盘 ⌃⌥⌘T 双向切换隐藏与恢复：拦截 T 不发给 Mac，且已按下的三个修饰键按精确顺序成对释放
      void expectOnlyBalancedModifiers(List<DeskWireEvent> events) {
        const ctrl = 1 << 0;
        const alt = 1 << 2;
        const cmd = 1 << 3;
        expect(events.map((e) => (e.kind, e.hid, e.mods)).toList(), [
          (deskEventKeyDown, 0xE0, ctrl),
          (deskEventKeyDown, 0xE2, ctrl | alt),
          (deskEventKeyDown, 0xE3, ctrl | alt | cmd),
          (deskEventKeyUp, 0xE0, alt | cmd),
          (deskEventKeyUp, 0xE2, cmd),
          (deskEventKeyUp, 0xE3, 0),
        ]);
      }

      receiver.timeline.clear();
      await sendCtrlOptCmdT();
      expect(find.byKey(const Key('desk-toolbar')), findsNothing);
      expect(find.byKey(const Key('desk-chrome-restore')), findsOneWidget);
      expectOnlyBalancedModifiers(receiver.timeline);

      receiver.timeline.clear();
      await sendCtrlOptCmdT();
      expect(find.byKey(const Key('desk-toolbar')), findsOneWidget);
      expect(find.byKey(const Key('desk-chrome-restore')), findsNothing);
      expectOnlyBalancedModifiers(receiver.timeline);

      // 4. 模态底部面板打开时，⌃⌥⌘T 不被下层页面误拦截切换控件显隐
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-toolbar-settings')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-observe-switch')), findsOneWidget);
      await sendCtrlOptCmdT();
      Navigator.of(tester.element(find.byKey(const Key('desk-observe-switch'))))
          .pop();
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-toolbar')), findsOneWidget);
      expect(find.byKey(const Key('desk-chrome-restore')), findsNothing);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flush(tester);
    },
  );

  testWidgets(
    'system shortcuts emit full modifier down/key/up batches without consuming user mods',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      _setSurface(tester, const Size(900, 400));

      final rpc = _FakeRpc();
      final receiver = _FakeReceiver();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await tester.pump();
      receiver.emitVideo();
      await tester.pumpAndSettle();

      // 展开快捷键栏
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-toolbar-shortcuts')));
      await tester.pumpAndSettle();

      // 先点亮一次 Shift，验证点击系统快捷键不会消耗掉它
      await tester.tap(find.text('⇧'));
      await tester.pump();

      // 点 ⌘Tab（switchApp）
      receiver.timeline.clear();
      await tester.tap(find.byKey(const Key('desk-key-switchApp')));
      await tester.pump();
      expect(receiver.timeline.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (
          deskEventKeyDown,
          deskModHid(DeskMod.command),
          deskModBit(DeskMod.command),
        ),
        (deskEventKeyDown, 0x2B, deskModBit(DeskMod.command)),
        (deskEventKeyUp, 0x2B, deskModBit(DeskMod.command)),
        (deskEventKeyUp, deskModHid(DeskMod.command), 0),
      ]);

      // 点 ⌘Space（spotlight）
      receiver.timeline.clear();
      await tester.tap(find.byKey(const Key('desk-key-spotlight')));
      await tester.pump();
      expect(receiver.timeline.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (
          deskEventKeyDown,
          deskModHid(DeskMod.command),
          deskModBit(DeskMod.command),
        ),
        (deskEventKeyDown, 0x2C, deskModBit(DeskMod.command)),
        (deskEventKeyUp, 0x2C, deskModBit(DeskMod.command)),
        (deskEventKeyUp, deskModHid(DeskMod.command), 0),
      ]);

      // 点 ⌃↓（appWindows）
      receiver.timeline.clear();
      await tester.tap(find.byKey(const Key('desk-key-appWindows')));
      await tester.pump();
      expect(receiver.timeline.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (
          deskEventKeyDown,
          deskModHid(DeskMod.control),
          deskModBit(DeskMod.control),
        ),
        (deskEventKeyDown, 0x51, deskModBit(DeskMod.control)),
        (deskEventKeyUp, 0x51, deskModBit(DeskMod.control)),
        (deskEventKeyUp, deskModHid(DeskMod.control), 0),
      ]);

      // 之前点亮的 ⇧ 仍然有效，按 Tab 应带完整 Shift 按下/松开批次并随后消耗
      receiver.timeline.clear();
      await tester.tap(find.byKey(const Key('desk-key-Tab')));
      await tester.pump();
      expect(receiver.timeline.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (
          deskEventKeyDown,
          deskModHid(DeskMod.shift),
          deskModBit(DeskMod.shift),
        ),
        (deskEventKeyDown, 0x2B, deskModBit(DeskMod.shift)),
        (deskEventKeyUp, 0x2B, deskModBit(DeskMod.shift)),
        (deskEventKeyUp, deskModHid(DeskMod.shift), 0),
      ]);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flush(tester);
    },
  );

  testWidgets(
    'observe mode blocks remote input while allowing local zoom, and exits cleanly',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      _setSurface(tester, const Size(800, 400));

      final rpc = _FakeRpc();
      final receiver = _FakeReceiver();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await tester.pump();
      receiver.emitVideo();
      await tester.pumpAndSettle();

      // 从设置面板开启观察模式并关闭底部面板
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-toolbar-settings')));
      await tester.pumpAndSettle();
      final observeSwitch = find.byKey(const Key('desk-observe-switch'));
      await tester.ensureVisible(observeSwitch);
      await tester.pumpAndSettle();
      await tester.tap(observeSwitch);
      await tester.pumpAndSettle();
      Navigator.of(tester.element(find.byKey(const Key('desk-observe-switch'))))
          .pop();
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-observe-switch')), findsNothing);

      expect(find.byKey(const Key('desk-observe-pill')), findsOneWidget);
      expect(find.byKey(const Key('desk-cursor-ring')), findsNothing);

      // 观察模式下点击与快捷键均不向 Mac 发包
      receiver.timeline.clear();
      await tester.tapAt(const Offset(400, 200));
      await tester.pump();
      expect(receiver.timeline, isEmpty);

      // 本地双指捏合缩放照常生效
      final beforeW = tester
          .getSize(find.byKey(const Key('desk-picture')))
          .width;
      final left = await tester.startGesture(
        const Offset(360, 200),
        pointer: 1,
      );
      final right = await tester.startGesture(
        const Offset(440, 200),
        pointer: 2,
      );
      await left.moveBy(const Offset(-10, 0));
      await right.moveBy(const Offset(10, 0));
      await left.moveBy(const Offset(-50, 0));
      await right.moveBy(const Offset(50, 0));
      await left.up();
      await right.up();
      await tester.pump();
      expect(
        tester.getSize(find.byKey(const Key('desk-picture'))).width,
        greaterThan(beforeW),
      );
      expect(receiver.timeline, isEmpty);

      // 点击「切回控制」退出观察模式，恢复远端点击
      await tester.tap(find.byKey(const Key('desk-observe-exit')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-observe-pill')), findsNothing);

      await tester.tapAt(const Offset(400, 200));
      await tester.pump();
      expect(receiver.timeline.any((e) => e.kind == deskEventDown), isTrue);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flush(tester);
    },
  );

  testWidgets(
    'no-accessibility pill appears over video and stage/pad release drag grace mutually',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      const duoSize = Size(669, 951);
      const hinge = Rect.fromLTWH(0, 465, 669, 20);
      _setSurface(tester, duoSize);

      final rpc = _FakeRpc();
      final receiver = _FakeReceiver();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          builder: (context, inner) => MediaQuery(
            data: MediaQuery.of(context).copyWith(
              displayFeatures: const [
                ui.DisplayFeature(
                  bounds: hinge,
                  type: ui.DisplayFeatureType.hinge,
                  state: ui.DisplayFeatureState.postureHalfOpened,
                ),
              ],
            ),
            child: inner!,
          ),
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await _waitSubscribed(tester, rpc);
      receiver.emitVideo();
      await tester.pumpAndSettle();

      // 1. 缺辅助功能改为顶部非阻塞胶囊，保留原文字，恢复后消失
      rpc.frames.add({'type': 'state', 'state': 'no_accessibility'});
      await _flush(tester);
      expect(find.byKey(const Key('desk-no-access-pill')), findsOneWidget);
      expect(find.text(_zh.deskNoAccessibility), findsOneWidget);
      rpc.frames.add({'type': 'state', 'state': 'accessibility'});
      await _flush(tester);
      expect(find.byKey(const Key('desk-no-access-pill')), findsNothing);

      // 2. 下半屏触控板三指拖动松手进入 1s 续拖宽限 -> 点上半屏立即先释放左键
      final padCenter = tester.getCenter(
        find.byKey(const Key('desk-laptop-trackpad')),
      );
      final p1 = await tester.startGesture(
        padCenter + const Offset(-40, 0),
        pointer: 21,
      );
      final p2 = await tester.startGesture(padCenter, pointer: 22);
      final p3 = await tester.startGesture(
        padCenter + const Offset(40, 0),
        pointer: 23,
      );
      await p1.moveBy(const Offset(30, 0));
      await p2.moveBy(const Offset(30, 0));
      await p3.moveBy(const Offset(30, 0));
      await p1.up();
      await p2.up();
      await p3.up();
      await tester.pump();
      expect(
        receiver.timeline.where((e) => e.kind == deskEventDown),
        isNotEmpty,
      );
      expect(receiver.timeline.where((e) => e.kind == deskEventUp), isEmpty);

      // 立即触摸上半屏舞台 -> 应同步释放触控板的续拖宽限（发出 buttonUp）
      await tester.tapAt(const Offset(300, 220));
      await tester.pump();
      expect(receiver.timeline.where((e) => e.kind == deskEventUp), isNotEmpty);

      // 3. 观察模式 + 隐藏控件时，在下半屏独立触控板三指轻点仍可唤回控件且不发远端输入
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-toolbar-settings')));
      await tester.pumpAndSettle();
      final observeSwitch = find.byKey(const Key('desk-observe-switch'));
      await tester.ensureVisible(observeSwitch);
      await tester.pumpAndSettle();
      await tester.tap(observeSwitch);
      await tester.pumpAndSettle();
      final hideRow = find.byKey(const Key('desk-settings-hide-chrome'));
      await tester.ensureVisible(hideRow);
      await tester.pumpAndSettle();
      await tester.tap(hideRow);
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-toolbar')), findsNothing);
      expect(find.byKey(const Key('desk-observe-pill')), findsOneWidget);

      receiver.timeline.clear();
      final t1 = await tester.startGesture(
        padCenter + const Offset(-40, 0),
        pointer: 31,
      );
      final t2 = await tester.startGesture(padCenter, pointer: 32);
      final t3 = await tester.startGesture(
        padCenter + const Offset(40, 0),
        pointer: 33,
      );
      await tester.pump(const Duration(milliseconds: 60));
      await t1.up();
      await t2.up();
      await t3.up();
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-toolbar')), findsOneWidget);
      expect(receiver.timeline, isEmpty);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flush(tester);
    },
  );

  testWidgets(
    'waiting banner shows connection steps and consecutive failures offer auto-fallback retry',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      _setSurface(tester, const Size(400, 800));

      final rpc = _FakeRpc()..failSubscribe = false;
      final receiver = _FakeReceiver();
      final model = _FakeModel(rpc, keyB64: 'test-computer-key');
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) {
        s.deskGesturesSeen = true;
        s.deskResolution['test-computer-key'] = 1440;
        s.deskFps['test-computer-key'] = 60;
      });

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await _waitSubscribed(tester, rpc);

      // 1. 首连等待显示三步状态行
      expect(find.byKey(const Key('desk-connect-steps')), findsOneWidget);
      expect(find.text(_zh.deskStepConnect), findsOneWidget);
      expect(find.text(_zh.deskStepChannel), findsOneWidget);
      expect(find.text(_zh.deskStepPicture), findsOneWidget);

      // 2. 连续两次失败后出现一键回退自动设置并重试按钮
      rpc.frames.addError(RpcException('capture_failed', 'boom'));
      await _flush(tester);
      expect(find.byKey(const Key('desk-retry')), findsOneWidget);
      expect(find.byKey(const Key('desk-fallback-retry')), findsNothing);

      rpc.failSubscribe = true;
      await tester.tap(find.byKey(const Key('desk-retry')));
      await _flush(tester);
      expect(find.byKey(const Key('desk-fallback-retry')), findsOneWidget);

      // 点降级重试：清空手动清晰度/帧率覆盖并重新发起订阅
      rpc.failSubscribe = false;
      await tester.tap(find.byKey(const Key('desk-fallback-retry')));
      await _flush(tester);
      expect(model.settings.deskResolution['test-computer-key'], isNull);
      expect(model.settings.deskFps['test-computer-key'], isNull);
      expect(rpc.subscribeCount, 3);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flush(tester);
    },
  );

  testWidgets(
    'hidden text field keeps autocorrect and suggestions enabled for iOS Chinese IMEs',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      _setSurface(tester, const Size(400, 840));

      final rpc = _FakeRpc();
      final receiver = _FakeReceiver();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          locale: const Locale('zh'),
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await tester.pump();
      receiver.emitVideo();
      await tester.pumpAndSettle();

      // 隐藏输入框保留自动纠错与候选建议，避免 iOS 第三方输入法（如微信输入法）锁死「中/英」键
      final editable = tester.widget<EditableText>(
        find.byType(EditableText).first,
      );
      expect(editable.autocorrect, isTrue);
      expect(editable.enableSuggestions, isTrue);

      // 展开悬浮工具条并点亮快捷键按钮，确认高亮底色相对外框保留内缩留白而非贴边撑满
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-toolbar-shortcuts')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();

      final keysBtn = find.byKey(const Key('desk-toolbar-shortcuts'));
      final padding = tester.widget<Padding>(
        find.descendant(of: keysBtn, matching: find.byType(Padding)).first,
      );
      expect(padding.padding, const EdgeInsets.all(4));

      await tester.pumpWidget(const SizedBox.shrink());
      await _flush(tester);
    },
  );

  testWidgets(
    'two-finger scroll direction switches live in desk settings and applies across control modes',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      _setSurface(tester, const Size(800, 400));

      final rpc = _FakeRpc();
      final receiver = _FakeReceiver();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          locale: const Locale('zh'),
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await _waitSubscribed(tester, rpc);
      receiver.emitVideo();
      await tester.pumpAndSettle();
      final subsBefore = rpc.subscribeCount;

      Future<List<DeskWireEvent>> twoFingerDragDownRight(int baseId) async {
        receiver.timeline.clear();
        final f1 = await tester.startGesture(
          const Offset(360, 140),
          pointer: baseId,
        );
        final f2 = await tester.startGesture(
          const Offset(440, 140),
          pointer: baseId + 1,
        );
        await f1.moveBy(const Offset(40, 60));
        await f2.moveBy(const Offset(40, 60));
        await tester.pump();
        await f1.up();
        await f2.up();
        await _flush(tester);
        // 用一次不触发点击的按下+取消立刻止住松手惯性 ticker（DeskPage 用真实 Stopwatch）
        final stop = await tester.startGesture(
          const Offset(360, 140),
          pointer: baseId + 2,
        );
        await stop.cancel();
        await _flush(tester);
        return [
          for (final ev in receiver.timeline)
            if (ev.kind == deskEventScroll) ev,
        ];
      }

      // 1. 默认自然滚动：手指向右、向下时发出正 dx、正 dy
      final naturalEvents = await twoFingerDragDownRight(30);
      expect(naturalEvents, isNotEmpty);
      expect(naturalEvents.first.dx, greaterThan(0));
      expect(naturalEvents.first.dy, greaterThan(0));

      // 2. 通过页内设置切到「反向」并关闭面板，不重新订阅
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-toolbar-settings')));
      await tester.pumpAndSettle();
      final reverseOption = find.text(_zh.settingsDeskScrollReverse);
      await tester.ensureVisible(reverseOption);
      await tester.pumpAndSettle();
      await tester.tap(reverseOption);
      await tester.pumpAndSettle();
      expect(model.settings.deskNaturalScroll, isFalse);
      // 关掉底部面板
      Navigator.of(
        tester.element(find.byKey(const Key('desk-scroll-segmented'))),
      ).pop();
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-scroll-segmented')), findsNothing);
      expect(rpc.subscribeCount, subsBefore);

      final reverseEvents = await twoFingerDragDownRight(40);
      expect(reverseEvents, isNotEmpty);
      expect(reverseEvents.first.dx, lessThan(0));
      expect(reverseEvents.first.dy, lessThan(0));

      // 3. 切到直接点按模式，共用同一滚动方向设置（仍为反向）
      model.updateSettings((s) => s.deskTrackpad = false);
      await tester.pumpAndSettle();
      final directReverseEvents = await twoFingerDragDownRight(50);
      expect(directReverseEvents, isNotEmpty);
      expect(directReverseEvents.first.dx, lessThan(0));
      expect(directReverseEvents.first.dy, lessThan(0));

      await tester.pumpWidget(const SizedBox.shrink());
      await _flush(tester);
    },
  );

  testWidgets(
    'hardware keyboard types directly without tapping keyboard icon, supports chords/repeat, and yields to system keyboard',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      _setSurface(tester, const Size(900, 600));

      final rpc = _FakeRpc();
      final receiver = _FakeReceiver();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      var popped = false;
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: Navigator(
            pages: [
              const MaterialPage<void>(child: SizedBox.shrink()),
              MaterialPage<void>(
                child: DeskPage(model: model, receiver: receiver),
              ),
            ],
            onDidRemovePage: (_) => popped = true,
          ),
        ),
      );
      await _waitSubscribed(tester, rpc);
      receiver.emitVideo();
      await tester.pumpAndSettle();

      // 1. 不点上方【键盘图标】，点击画面选中输入框后直接敲蓝牙键盘
      await tester.tapAt(const Offset(400, 300));
      await tester.pump();
      receiver.timeline.clear();

      await tester.sendKeyEvent(LogicalKeyboardKey.keyH);
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.sendKeyEvent(LogicalKeyboardKey.space);
      await tester.sendKeyEvent(LogicalKeyboardKey.enter);
      await tester.sendKeyEvent(LogicalKeyboardKey.arrowLeft);
      await _flush(tester);

      // Tab/Space/Enter 均被舞台消费，不误触返回键或工具条
      expect(popped, isFalse);
      expect(find.byKey(const Key('desk-toolbar-keyboard')), findsNothing);
      expect(
        receiver.timeline
            .where(
              (e) => e.kind == deskEventKeyDown || e.kind == deskEventKeyUp,
            )
            .map((e) => (e.kind, e.hid, e.mods))
            .toList(),
        [
          (deskEventKeyDown, 0x0B, 0),
          (deskEventKeyUp, 0x0B, 0),
          (deskEventKeyDown, 0x2B, 0),
          (deskEventKeyUp, 0x2B, 0),
          (deskEventKeyDown, 0x2C, 0),
          (deskEventKeyUp, 0x2C, 0),
          (deskEventKeyDown, 0x28, 0),
          (deskEventKeyUp, 0x28, 0),
          (deskEventKeyDown, 0x50, 0),
          (deskEventKeyUp, 0x50, 0),
        ],
      );

      // 2. 组合快捷键 ⌘C 与长按退格连发
      receiver.timeline.clear();
      await tester.sendKeyDownEvent(LogicalKeyboardKey.metaLeft);
      await tester.sendKeyDownEvent(LogicalKeyboardKey.keyC);
      await tester.sendKeyUpEvent(LogicalKeyboardKey.keyC);
      await tester.sendKeyUpEvent(LogicalKeyboardKey.metaLeft);
      await tester.sendKeyDownEvent(LogicalKeyboardKey.backspace);
      await tester.sendKeyRepeatEvent(LogicalKeyboardKey.backspace);
      await tester.sendKeyUpEvent(LogicalKeyboardKey.backspace);
      await _flush(tester);

      const cmdBit = 1 << 3;
      expect(receiver.timeline.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (deskEventKeyDown, 0xE3, cmdBit),
        (deskEventKeyDown, 0x06, cmdBit),
        (deskEventKeyUp, 0x06, cmdBit),
        (deskEventKeyUp, 0xE3, 0),
        (deskEventKeyDown, 0x2A, 0),
        (deskEventKeyDown, 0x2A, 0),
        (deskEventKeyUp, 0x2A, 0),
      ]);

      // 3. 点击【键盘图标】切入隐藏输入框后，硬件键盘直通暂停（避免与 TextField 重复发字）
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-toolbar-keyboard')));
      await tester.pumpAndSettle();
      receiver.timeline.clear();

      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await _flush(tester);
      expect(
        receiver.timeline.where(
          (e) => e.kind == deskEventKeyDown || e.kind == deskEventKeyUp,
        ),
        isEmpty,
      );

      // 4. 收起【键盘图标】后自动恢复硬件键盘直通
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-toolbar-keyboard')));
      await tester.pumpAndSettle();
      receiver.timeline.clear();

      await tester.sendKeyEvent(LogicalKeyboardKey.keyB);
      await _flush(tester);
      expect(receiver.timeline.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (deskEventKeyDown, 0x05, 0),
        (deskEventKeyUp, 0x05, 0),
      ]);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flush(tester);
    },
  );

  testWidgets(
    'hardware keyboard blocks and releases held keys on modals, observe mode, debug panel, and inactive lifecycle',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      _setSurface(tester, const Size(900, 600));

      final rpc = _FakeRpc();
      final receiver = _FakeReceiver();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await _waitSubscribed(tester, rpc);
      receiver.emitVideo();
      await tester.pumpAndSettle();

      // 1. 按住 Shift 期间打开设置弹窗 -> 自动释放 Shift，且弹窗打开期间按键不发给 Mac
      receiver.timeline.clear();
      await tester.sendKeyDownEvent(LogicalKeyboardKey.shiftLeft);
      await _flush(tester);
      expect(receiver.timeline.map((e) => (e.kind, e.hid)).toList(), [
        (deskEventKeyDown, 0xE1),
      ]);

      receiver.timeline.clear();
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-toolbar-settings')));
      await tester.pumpAndSettle();
      expect(receiver.timeline.map((e) => (e.kind, e.hid)).toList(), [
        (deskEventKeyUp, 0xE1),
      ]);

      // 弹窗内敲键不发给 Mac
      receiver.timeline.clear();
      await tester.sendKeyUpEvent(LogicalKeyboardKey.shiftLeft);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await _flush(tester);
      expect(receiver.timeline, isEmpty);

      // 在设置里开启观察模式并关闭弹窗 -> 观察模式下不转发任何按键
      await tester.tap(find.byKey(const Key('desk-observe-switch')));
      await tester.pumpAndSettle();
      Navigator.of(tester.element(find.byKey(const Key('desk-observe-switch'))))
          .pop();
      await tester.pumpAndSettle();

      receiver.timeline.clear();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await _flush(tester);
      expect(receiver.timeline, isEmpty);

      // 切回控制模式后恢复直通
      await tester.tap(find.byKey(const Key('desk-observe-exit')));
      await tester.pumpAndSettle();
      receiver.timeline.clear();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await _flush(tester);
      expect(receiver.timeline.map((e) => (e.kind, e.hid)).toList(), [
        (deskEventKeyDown, 0x04),
        (deskEventKeyUp, 0x04),
      ]);

      // 2. 展开连接详情浮层时暂停转发，关闭后恢复
      await tester.tap(find.byKey(const Key('desk-status')));
      await tester.pumpAndSettle();
      receiver.timeline.clear();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await _flush(tester);
      expect(receiver.timeline, isEmpty);

      await tester.tap(find.byKey(const Key('desk-status')));
      await tester.pumpAndSettle();

      // 3. 按住键时进入 inactive 生命周期自动释放防卡键，且 inactive 期间拒绝新键直至 resumed
      receiver.timeline.clear();
      await tester.sendKeyDownEvent(LogicalKeyboardKey.metaLeft);
      await _flush(tester);
      expect(receiver.timeline.map((e) => (e.kind, e.hid)).toList(), [
        (deskEventKeyDown, 0xE3),
      ]);

      receiver.timeline.clear();
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
      await _flush(tester);
      expect(receiver.timeline.map((e) => (e.kind, e.hid)).toList(), [
        (deskEventKeyUp, 0xE3),
      ]);
      receiver.timeline.clear();
      await tester.sendKeyUpEvent(LogicalKeyboardKey.metaLeft);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await _flush(tester);
      expect(receiver.timeline, isEmpty);

      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
      await _flush(tester);
      receiver.timeline.clear();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await _flush(tester);
      expect(receiver.timeline.map((e) => (e.kind, e.hid)).toList(), [
        (deskEventKeyDown, 0x04),
        (deskEventKeyUp, 0x04),
      ]);

      // 4. Mac 锁屏到达时立刻释放硬件按键并在锁屏期间阻止直通，解锁后恢复直通
      receiver.timeline.clear();
      await tester.sendKeyDownEvent(LogicalKeyboardKey.shiftLeft);
      await _flush(tester);
      expect(receiver.timeline.map((e) => (e.kind, e.hid)).toList(), [
        (deskEventKeyDown, 0xE1),
      ]);

      receiver.timeline.clear();
      rpc.frames.add({'type': 'state', 'state': 'locked'});
      await tester.pumpAndSettle();
      expect(receiver.timeline.map((e) => (e.kind, e.hid)).toList(), [
        (deskEventKeyUp, 0xE1),
      ]);
      receiver.timeline.clear();
      await tester.sendKeyUpEvent(LogicalKeyboardKey.shiftLeft);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyP);
      await _flush(tester);
      expect(receiver.timeline, isEmpty);

      rpc.frames.add({'type': 'state', 'state': 'unlocked'});
      await tester.pumpAndSettle();
      receiver.timeline.clear();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyP);
      await _flush(tester);
      expect(receiver.timeline.map((e) => (e.kind, e.hid)).toList(), [
        (deskEventKeyDown, 0x13),
        (deskEventKeyUp, 0x13),
      ]);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flush(tester);
    },
  );

  testWidgets(
    'hardware keyboard coordinates modifiers with touch/keybar and recovers when system dismisses IME',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      _setSurface(tester, const Size(900, 600));

      final rpc = _FakeRpc();
      final receiver = _FakeReceiver();
      final model = _FakeModel(rpc);
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) {
        s.deskGesturesSeen = true;
        s.deskTrackpad = false;
      });

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await _waitSubscribed(tester, rpc);
      receiver.emitVideo();
      await tester.pumpAndSettle();

      // 1. 展开快捷键栏，锁定 ⌘ 并点亮一次性 ⇧；敲物理键后 ⇧ 熄灭而 ⌘ 保持锁定
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-toolbar-shortcuts')));
      await tester.pumpAndSettle();

      await tester.longPress(find.text('⌘'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('⇧'));
      await tester.pumpAndSettle();

      const shiftBit = 1 << 1;
      const cmdBit = 1 << 3;
      receiver.timeline.clear();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await _flush(tester);
      expect(receiver.timeline.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (deskEventKeyDown, 0xE1, shiftBit),
        (deskEventKeyDown, 0xE3, shiftBit | cmdBit),
        (deskEventKeyDown, 0x04, shiftBit | cmdBit),
        (deskEventKeyUp, 0x04, shiftBit | cmdBit),
        (deskEventKeyUp, 0xE3, shiftBit),
        (deskEventKeyUp, 0xE1, 0),
      ]);

      // 2. 同时按住物理 ⌘ 并点击画面：不会因为屏幕锁定 ⌘ 而提前发出物理 ⌘ 的 keyUp
      receiver.timeline.clear();
      await tester.sendKeyDownEvent(LogicalKeyboardKey.metaLeft);
      await _flush(tester);
      expect(receiver.timeline.map((e) => (e.kind, e.hid)).toList(), [
        (deskEventKeyDown, 0xE3),
      ]);

      receiver.timeline.clear();
      await tester.tapAt(const Offset(400, 300));
      await _flush(tester);
      expect(
        receiver.timeline.where(
          (e) => e.kind == deskEventKeyUp && e.hid == 0xE3,
        ),
        isEmpty,
      );

      // 松开物理 ⌘，解除屏幕 ⌘ 锁定
      await tester.sendKeyUpEvent(LogicalKeyboardKey.metaLeft);
      await _flush(tester);
      await tester.tap(find.text('⌘'));
      await tester.pumpAndSettle();

      // 3. 按住物理 ⇧ 再点屏幕方向键 ↑：应带着物理 ⇧ 发出 ⇧↑
      await tester.sendKeyDownEvent(LogicalKeyboardKey.shiftLeft);
      await _flush(tester);
      receiver.timeline.clear();
      await tester.tap(find.byKey(const Key('desk-key-↑')));
      await _flush(tester);
      expect(receiver.timeline.map((e) => (e.kind, e.hid, e.mods)).toList(), [
        (deskEventKeyDown, 0x52, shiftBit),
        (deskEventKeyUp, 0x52, shiftBit),
      ]);
      await tester.sendKeyUpEvent(LogicalKeyboardKey.shiftLeft);
      await _flush(tester);

      // 4. 点开【键盘图标】并模拟软键盘弹起 -> 系统外部收起（viewInsets 归零）自动恢复硬件直通
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('desk-toolbar-keyboard')));
      tester.view.viewInsets = const FakeViewPadding(bottom: 240);
      await tester.pumpAndSettle();

      receiver.timeline.clear();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await _flush(tester);
      expect(receiver.timeline, isEmpty);

      tester.view.viewInsets = FakeViewPadding.zero;
      await tester.pumpAndSettle();
      receiver.timeline.clear();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyB);
      await _flush(tester);
      expect(receiver.timeline.map((e) => (e.kind, e.hid)).toList(), [
        (deskEventKeyDown, 0x05),
        (deskEventKeyUp, 0x05),
      ]);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flush(tester);
    },
  );

  testWidgets(
    'virtual spotlight keeps hidden TextField alive when quick pill hides and resists nav-bar inset flicker',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockChannels(tester);
      _setSurface(tester, const Size(400, 840));

      final rpc = _FakeRpc();
      final receiver = _FakeReceiver();
      final model = _FakeModel(
        rpc,
        keyB64: base64Encode(List<int>.filled(32, 7)),
      );
      addTearDown(model.dispose);
      addTearDown(rpc.frames.close);
      addTearDown(receiver.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await _waitSubscribed(tester, rpc);
      rpc.frames.add({
        'type': 'ready',
        'port': 50000,
        'codec': 'hevc',
        'nonceB64': base64Encode(List<int>.filled(16, 7)),
        'virtualDisplay': true,
        'moveActiveWindow': true,
      });
      rpc.frames.add({
        'type': 'displays',
        'current': 9,
        'displays': [
          {
            'id': 1,
            'name': 'DELL P24',
            'x': 0,
            'y': 0,
            'w': 1920,
            'h': 1080,
            'pw': 3840,
            'ph': 2160,
            'main': true,
          },
          {
            'id': 9,
            'name': 'Posse Virtual',
            'x': 1920,
            'y': 0,
            'w': 456,
            'h': 964,
            'pw': 912,
            'ph': 1928,
            'main': false,
            'isVirtual': true,
            'refreshRate': 120,
          },
        ],
      });
      await _flush(tester);
      receiver.emitVideo();
      await tester.pumpAndSettle();

      expect(find.byKey(const Key('desk-virtual-auto-hint')), findsNothing);
      expect(
        find.byKey(const Key('desk-virtual-quick-actions')),
        findsOneWidget,
      );

      final before = tester.state<EditableTextState>(find.byType(EditableText));
      receiver.timeline.clear();
      await tester.tap(find.byKey(const Key('desk-virtual-pill-spotlight')));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 100));

      // 快捷胶囊随键盘收起时，隐藏 TextField 必须保持同一实例不被误拆，避免触发 TextInput.hide。
      final after = tester.state<EditableTextState>(find.byType(EditableText));
      expect(identical(before, after), isTrue);
      expect(after.widget.focusNode.hasFocus, isTrue);
      expect(find.byKey(const Key('desk-virtual-quick-actions')), findsNothing);

      // Android 12+ 沉浸式动画途中的 40dp 导航栏 inset 闪动不得误判为外部收起输入法。
      tester.view.viewInsets = const FakeViewPadding(bottom: 40);
      await tester.pump();
      tester.view.viewInsets = FakeViewPadding.zero;
      await tester.pump();
      expect(after.widget.focusNode.hasFocus, isTrue);

      // 80ms 后应发送 ⌘Space 唤起 Mac 聚焦搜索。
      final keyEvents = receiver.timeline
          .where((e) => e.kind == deskEventKeyDown || e.kind == deskEventKeyUp)
          .map((e) => (e.kind, e.hid))
          .toList();
      expect(keyEvents, [
        (deskEventKeyDown, 0xE3),
        (deskEventKeyDown, 0x2C),
        (deskEventKeyUp, 0x2C),
        (deskEventKeyUp, 0xE3),
      ]);

      // 外接物理键盘在隐藏 TextField 占焦点时按方向键/Esc 应自动退焦并直通 Mac，避免锁死 Spotlight 操作。
      receiver.timeline.clear();
      await tester.sendKeyEvent(LogicalKeyboardKey.arrowDown);
      await _flush(tester);
      expect(after.widget.focusNode.hasFocus, isFalse);
      expect(
        receiver.timeline
            .where(
              (e) => e.kind == deskEventKeyDown || e.kind == deskEventKeyUp,
            )
            .map((e) => (e.kind, e.hid))
            .toList(),
        [(deskEventKeyDown, 0x51), (deskEventKeyUp, 0x51)],
      );

      await tester.pumpWidget(const SizedBox.shrink());
      await _flush(tester);
    },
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
  const password = MethodChannel('posse/desk/password');
  final messenger = tester.binding.defaultBinaryMessenger;
  messenger.setMockMethodCallHandler(orientation, (_) async => null);
  messenger.setMockMethodCallHandler(edges, (_) async => null);
  messenger.setMockMethodCallHandler(password, (call) async {
    if (call.method == 'count') return 0;
    return null;
  });
  addTearDown(() {
    messenger.setMockMethodCallHandler(orientation, null);
    messenger.setMockMethodCallHandler(edges, null);
    messenger.setMockMethodCallHandler(password, null);
  });
}

Future<void> _waitSubscribed(WidgetTester tester, _FakeRpc rpc) async {
  for (var i = 0; i < 20; i++) {
    await tester.pump();
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
    if (rpc.frames.hasListener) break;
  }
  await tester.pump();
}

Future<void> _flush(WidgetTester tester) async {
  for (var i = 0; i < 4; i++) {
    await tester.pump();
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
  }
  await tester.pump();
}

class _FakeReceiver extends DeskReceiver {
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

class _FakeRpc implements PhoneRpc {
  final frames = StreamController<Map<String, Object?>>.broadcast();
  var failSubscribe = false;
  var subscribeCount = 0;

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
  ) async {
    subscribeCount++;
    if (failSubscribe) throw RpcException('capture_failed', 'failed');
    return RpcStream(method, frames.stream, () async {});
  }

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    if (method == 'desk.unsubscribe') {
      frames.add({'type': 'end', 'reason': 'unsubscribed'});
    }
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _FakeModel extends PosseAppModel {
  _FakeModel(this.rpc, {String? keyB64})
    : _offer = keyB64 == null
          ? null
          : PairingOffer(
              endpoint: 'ws://127.0.0.1:6789',
              endpoints: const ['ws://127.0.0.1:6789'],
              publicKeyB64: keyB64,
              deviceToken: 'tok',
            ),
      super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  @override
  final PhoneRpc rpc;

  final PairingOffer? _offer;

  @override
  PairingOffer? get offer => _offer;

  @override
  String get connectedUrl => 'ws://127.0.0.1:6789';
}
