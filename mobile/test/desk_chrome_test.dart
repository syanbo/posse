import 'dart:async';
import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/desk/chrome.dart';
import 'package:posse_mobile/desk/desk_page.dart';
import 'package:posse_mobile/desk/events.dart';
import 'package:posse_mobile/desk/gestures.dart';
import 'package:posse_mobile/desk/hint.dart';
import 'package:posse_mobile/desk/key_bar.dart';
import 'package:posse_mobile/desk/mods.dart';
import 'package:posse_mobile/desk/keys.dart';
import 'package:posse_mobile/desk/plugin.dart';
import 'package:posse_mobile/desk/toolbar.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/theme.dart';

import 'package:posse_mobile/ui/reicon.dart';

import 'reicon_finder.dart';

final zh = lookupAppLocalizations(const Locale('zh'));

void main() {
  test('landscape choice and the one-time hint round-trip', () async {
    expect(AppSettings().deskLandscape, isFalse);
    expect(AppSettings().deskGesturesSeen, isFalse);
    expect(
      AppSettings.decode(
        jsonEncode({'deskLandscape': 'yes', 'deskGesturesSeen': 1}),
      ).deskLandscape,
      isFalse,
    );
    final store = MemorySettingsStore();
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: store,
    );
    model.updateSettings((s) {
      s.deskLandscape = true;
      s.deskGesturesSeen = true;
      s.deskTrackpad = true;
    });
    await Future<void>.delayed(Duration.zero);
    final back = AppSettings.decode(store.data);
    expect(back.deskLandscape, isTrue);
    expect(back.deskGesturesSeen, isTrue);
    expect(back.deskTrackpad, isTrue);
    expect(AppSettings().deskTrackpad, isTrue);
    expect(deskLockedOrientations(false), [DeviceOrientation.portraitUp]);
    expect(deskLockedOrientations(true), [
      DeviceOrientation.landscapeLeft,
      DeviceOrientation.landscapeRight,
    ]);
    expect(deskAppOrientations, isEmpty);
  });

  test('floating control positions round-trip separately and invalid values fall back', () {
    final settings = AppSettings(
      deskToolbarPortrait: const Offset(0.3, 0.7),
      deskToolbarLandscape: const Offset(0.8, 0.4),
      deskBackPortrait: const Offset(0.1, 0.2),
      deskBackLandscape: const Offset(0.2, 0.5),
      deskStatusPortrait: const Offset(0.9, 0.1),
      deskStatusLandscape: const Offset(0.7, 0.8),
    );
    final back = AppSettings.decode(jsonEncode(settings.toJson()));
    expect(back.deskToolbarPortrait, const Offset(0.3, 0.7));
    expect(back.deskToolbarLandscape, const Offset(0.8, 0.4));
    expect(back.deskBackPortrait, const Offset(0.1, 0.2));
    expect(back.deskBackLandscape, const Offset(0.2, 0.5));
    expect(back.deskStatusPortrait, const Offset(0.9, 0.1));
    expect(back.deskStatusLandscape, const Offset(0.7, 0.8));
    final invalid = AppSettings.decode(
      jsonEncode({
        'deskToolbarPortrait': [-2, 3],
        'deskToolbarLandscape': ['bad', 0],
        'deskBackPortrait': [-1, 2],
        'deskStatusPortrait': ['bad', 0],
      }),
    );
    expect(invalid.deskToolbarPortrait, const Offset(0, 1));
    expect(invalid.deskToolbarLandscape, isNull);
    expect(invalid.deskBackPortrait, const Offset(0, 1));
    expect(invalid.deskStatusPortrait, isNull);
    final empty = AppSettings.decode('{}');
    expect(empty.deskToolbarPortrait, isNull);
    expect(empty.deskBackPortrait, isNull);
    expect(empty.deskStatusPortrait, isNull);
  });

  test('the shortcut bar stays up for an explicit open or the keyboard', () {
    final chrome = DeskChrome();
    expect(chrome.keysVisible(false), isFalse);
    expect(chrome.keysVisible(true), isTrue);
    chrome.toggleShortcuts();
    expect(chrome.keysVisible(false), isTrue);
    chrome.toggleShortcuts();
    expect(chrome.keysVisible(false), isFalse);
    expect(chrome.keysVisible(true), isTrue);
  });

  test('picture padding, fps and the right-click haptic', () {
    expect(
      deskPicturePadding(
        landscape: false,
        viewPadding: const EdgeInsets.only(left: 50, top: 59),
      ),
      EdgeInsets.zero,
    );
    expect(
      deskPicturePadding(
        landscape: true,
        viewPadding: const EdgeInsets.only(left: 59, right: 21),
      ),
      const EdgeInsets.only(left: 59, right: 21),
    );
    expect(deskBarTrack(390, 280), 110);
    expect(deskFpsLabel(zh, 59.6, video: true), '60 fps');
    expect(deskFpsLabel(zh, 0, video: false), '— fps');
    expect(deskFpsLabel(zh, -1, video: true), '— fps');
    expect(deskFpsLabel(zh, 0, video: true, still: true), '静止');
    expect(deskFpsValue(zh, 59.6, video: true), '60fps');
    expect(deskFpsValue(zh, 0, video: false), '—');
    expect(deskFpsValue(zh, -1, video: true), '—');
    expect(deskFpsValue(zh, 0, video: true, still: true), '静止');
    expect(
      deskHapticFor(const DeskRightClickEvent(DeskPoint(0.2, 0.3))),
      isTrue,
    );
    expect(
      deskHapticFor(const DeskDragEvent(DeskDragPhase.down, DeskPoint(0, 0))),
      isFalse,
    );
  });

  test('a long press arms the drag once', () {
    var arms = 0;
    final events = <DeskEvent>[];
    final g = DeskGestures(
      width: 400,
      height: 200,
      aspect: 2,
      onEvent: events.add,
      onArm: () => arms++,
    );
    g.down(1, 100, 80, Duration.zero);
    g.advance(const Duration(milliseconds: 299));
    expect(arms, 0);
    g.advance(const Duration(milliseconds: 300));
    expect(arms, 1);
    g.move(1, 130, 80, const Duration(milliseconds: 360));
    expect(arms, 1);
    expect(g.dragging, isTrue);
    expect(events.first, isA<DeskDragEvent>());
    expect((events.first as DeskDragEvent).phase, DeskDragPhase.down);
  });

  test('a move past the slop after the hold arms inside the move', () {
    var arms = 0;
    final events = <DeskEvent>[];
    final g = DeskGestures(
      width: 400,
      height: 200,
      aspect: 2,
      onEvent: events.add,
      onArm: () => arms++,
    );
    g.down(1, 100, 80, Duration.zero);
    g.move(1, 130, 80, const Duration(milliseconds: 299));
    expect(arms, 0);
    expect(g.dragging, isFalse);
    g.up(1, 130, 80, const Duration(milliseconds: 299));

    g.down(1, 100, 80, const Duration(milliseconds: 299));
    g.move(1, 130, 80, const Duration(milliseconds: 599));
    expect(arms, 1);
    expect(g.dragging, isTrue);
    expect(events.first, isA<DeskDragEvent>());
    expect((events.first as DeskDragEvent).phase, DeskDragPhase.down);
  });

  testWidgets('the hint goes away on any tap and does not come back', (
    tester,
  ) async {
    var seen = false;
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: StatefulBuilder(
          builder: (context, setState) {
            if (seen) return const Text('gone');
            return DeskGestureHint(
              onDismiss: () => setState(() => seen = true),
            );
          },
        ),
      ),
    );
    expect(find.text('直接点按模式'), findsOneWidget);
    expect(find.text('右键'), findsOneWidget);
    expect(find.text('双指捏合'), findsOneWidget);
    expect(find.text('长按到震一下，再拖'), findsOneWidget);
    await tester.tap(find.byKey(const Key('desk-gesture-hint')));
    await tester.pump();
    expect(find.text('gone'), findsOneWidget);
    expect(find.text('右键'), findsNothing);
  });

  testWidgets('connection status shows compact fps and expands only on alert', (
    tester,
  ) async {
    var taps = 0;
    var shieldTaps = 0;
    Future<void> pump(
      int? latency, {
      bool unresponsive = false,
      bool reconnecting = false,
      bool detailsOpen = false,
      double fps = 59.6,
      bool video = true,
      bool still = false,
      String? path = 'lan',
      bool shielded = false,
      bool shieldSupported = false,
      bool shieldBusy = false,
      bool bindShieldTap = false,
    }) => tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: Scaffold(
          body: DeskStatusPill(
            latency: latency == null ? null : Duration(milliseconds: latency),
            unresponsive: unresponsive,
            reconnecting: reconnecting,
            detailsOpen: detailsOpen,
            fps: fps,
            video: video,
            still: still,
            path: path,
            shielded: shielded,
            shieldSupported: shieldSupported,
            shieldBusy: shieldBusy,
            onShieldTap: bindShieldTap ? () => shieldTaps++ : null,
            onTap: () => taps++,
          ),
        ),
      ),
    );
    final status = find.byKey(const Key('desk-status'));
    await pump(299);
    expect(tester.getSize(status).height, deskControlExtent);
    expect(find.text('299ms'), findsOneWidget);
    expect(find.text(zh.deskPathLan), findsNothing);
    expect(find.text('60fps'), findsOneWidget);
    expect(find.byKey(const Key('desk-status-shield')), findsNothing);
    // 轻点延迟位原位切换直连/中转，不触发外层详情面板，3 秒后自动回切
    await tester.tap(find.byKey(const Key('desk-status-route')));
    await tester.pumpAndSettle();
    expect(taps, 0);
    expect(find.text('299ms'), findsNothing);
    expect(find.text(zh.deskPathLan), findsOneWidget);
    await tester.pump(const Duration(seconds: 3));
    await tester.pumpAndSettle();
    expect(find.text('299ms'), findsOneWidget);
    expect(find.text(zh.deskPathLan), findsNothing);

    // 支持屏幕保护但未开启时：胶囊尾部仅显示精简图标，轻点触发快捷开关且不误开详情
    await pump(
      48,
      fps: 30,
      path: 'relay',
      shieldSupported: true,
      bindShieldTap: true,
    );
    expect(find.byKey(const Key('desk-status-shield')), findsOneWidget);
    expect(find.byReicon(Reicons.shieldOff), findsOneWidget);
    expect(find.byReicon(Reicons.shieldCheck), findsNothing);
    expect(find.text(zh.deskShieldBadge), findsNothing);
    await tester.tap(find.byKey(const Key('desk-status-shield')));
    await tester.pump();
    expect(shieldTaps, 1);
    expect(taps, 0);

    // 切换进行中（shieldBusy）：连点被吞掉，既不重复触发也不误开连接详情
    await pump(
      48,
      fps: 30,
      path: 'relay',
      shieldSupported: true,
      shieldBusy: true,
      bindShieldTap: true,
    );
    await tester.tap(find.byKey(const Key('desk-status-shield')));
    await tester.pump();
    expect(shieldTaps, 1);
    expect(taps, 0);

    // 中转线路默认藏在延迟位点击态里；保护开启时尾部槽位展示图标 + 保护文字，点它触发快捷关闭
    await pump(
      48,
      fps: 30,
      path: 'relay',
      shielded: true,
      shieldSupported: true,
      bindShieldTap: true,
    );
    expect(find.text('48ms'), findsOneWidget);
    expect(find.text(zh.deskPathRelay), findsNothing);
    expect(find.text('30fps'), findsOneWidget);
    expect(find.byKey(const Key('desk-status-shield')), findsOneWidget);
    expect(find.byReicon(Reicons.shieldCheck), findsOneWidget);
    expect(find.byReicon(Reicons.shieldOff), findsNothing);
    expect(find.text(zh.deskShieldBadge), findsOneWidget);
    await tester.tap(find.byKey(const Key('desk-status-shield')));
    await tester.pump();
    expect(shieldTaps, 2);
    expect(taps, 0);
    await tester.tap(find.byKey(const Key('desk-status-route')));
    await tester.pumpAndSettle();
    expect(taps, 0);
    expect(find.text(zh.deskPathRelay), findsOneWidget);
    await tester.tap(find.byKey(const Key('desk-status-route')));
    await tester.pumpAndSettle();
    expect(find.text('48ms'), findsOneWidget);
    // 点中间帧率仍正常打开连接详情
    await tester.tap(find.text('30fps'));
    await tester.pump();
    expect(taps, 1);

    // 详情已展开时，点延迟位与保护位都直接收起详情面板，不触发内层快捷操作
    await pump(
      48,
      fps: 30,
      path: 'relay',
      detailsOpen: true,
      shielded: true,
      shieldSupported: true,
      bindShieldTap: true,
    );
    expect(find.byKey(const Key('desk-status-route')), findsNothing);
    await tester.tap(find.text('48ms'));
    await tester.pump();
    await tester.tap(find.byKey(const Key('desk-status-shield')));
    await tester.pump();
    expect(taps, 3);
    expect(shieldTaps, 2);

    await pump(299, fps: 0, still: true);
    expect(tester.getSize(status).height, deskControlExtent);
    expect(find.text(zh.deskFpsStill), findsOneWidget);
    await pump(299, fps: 0, video: false);
    expect(tester.getSize(status).height, deskControlExtent);
    expect(find.text('—'), findsOneWidget);
    await pump(300);
    expect(find.text('300ms'), findsOneWidget);
    expect(find.text('60fps'), findsOneWidget);
    await pump(300, unresponsive: true, shielded: true);
    expect(find.text(zh.chatLatencyUnresponsive), findsOneWidget);
    expect(find.byKey(const Key('desk-status-shield')), findsNothing);
    await pump(null, reconnecting: true, shielded: true);
    expect(find.text(zh.deskReconnecting), findsOneWidget);
    expect(find.byKey(const Key('desk-status-shield')), findsNothing);
  });

  testWidgets('the toolbar starts collapsed and collapses after key controls', (
    tester,
  ) async {
    addTearDown(tester.view.reset);
    _surface(tester, const Size(800, 400), FakeViewPadding.zero);
    _mockDeskChannels(tester);
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    addTearDown(model.dispose);
    model.updateSettings((s) => s.deskGesturesSeen = true);
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: DeskPage(model: model),
      ),
    );
    await tester.pumpAndSettle();
    final bar = find.byKey(const Key('desk-toolbar'));
    final toggle = find.byKey(const Key('desk-toolbar-toggle'));
    final shortcuts = find.byKey(const Key('desk-toolbar-shortcuts'));
    final keyboard = find.byKey(const Key('desk-toolbar-keyboard'));
    final settings = find.byKey(const Key('desk-toolbar-settings'));
    final home = tester.getCenter(toggle);
    expect(tester.getSize(bar), const Size.square(deskControlExtent));
    expect(shortcuts, findsNothing);

    await _expandToolbar(tester);
    expect(tester.getCenter(toggle), home);
    expect(
      tester.getCenter(keyboard).dx,
      lessThan(tester.getCenter(shortcuts).dx),
    );
    expect(
      tester.getCenter(shortcuts).dx,
      lessThan(tester.getCenter(settings).dx),
    );
    expect(find.byReicon(Reicons.linkOff), findsNothing);
    await tester.tap(toggle);
    await tester.pumpAndSettle();
    expect(shortcuts, findsNothing);

    await _expandToolbar(tester);
    await tester.tap(shortcuts);
    await tester.pumpAndSettle();
    expect(find.byType(DeskKeyBar), findsOneWidget);
    expect(shortcuts, findsNothing);

    Finder keyBarKeyboard(ReiconData icon) => find.descendant(
      of: find.byType(DeskKeyBar),
      matching: find.byReicon(icon),
    );
    await _expandToolbar(tester);
    await tester.tap(keyBarKeyboard(Reicons.keyboard));
    await tester.pumpAndSettle();
    expect(keyboard, findsNothing);
    await tester.tap(keyBarKeyboard(Reicons.keyboardHide));
    await tester.pumpAndSettle();

    await _expandToolbar(tester);
    await tester.tap(shortcuts);
    await tester.pumpAndSettle();
    expect(find.byType(DeskKeyBar), findsNothing);

    await _expandToolbar(tester);
    await tester.tap(keyboard);
    await tester.pumpAndSettle();
    expect(find.byType(DeskKeyBar), findsOneWidget);
    expect(keyboard, findsNothing);
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pumpAndSettle();
  });

  testWidgets('焦点已脱节但软键盘仍弹起时，点放下键盘仍显式发送 TextInput.hide', (tester) async {
    addTearDown(tester.view.reset);
    _surface(tester, const Size(800, 400), FakeViewPadding.zero);
    _mockDeskChannels(tester);
    final calls = <String>[];
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.textInput,
      (call) async {
        calls.add(call.method);
        return null;
      },
    );
    addTearDown(
      () => tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.textInput,
        null,
      ),
    );
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    addTearDown(model.dispose);
    model.updateSettings((s) => s.deskGesturesSeen = true);
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: DeskPage(model: model),
      ),
    );
    await tester.pumpAndSettle();
    await _expandToolbar(tester);
    await tester.tap(find.byKey(const Key('desk-toolbar-shortcuts')));
    await tester.pumpAndSettle();

    // 模拟焦点已丢失但系统键盘仍停留在屏幕上（viewInsets.bottom > 0）
    tester.view.viewInsets = const FakeViewPadding(bottom: 260);
    await tester.pump();
    calls.clear();

    final hideBtn = find.descendant(
      of: find.byType(DeskKeyBar),
      matching: find.byReicon(Reicons.keyboardHide),
    );
    expect(hideBtn, findsOneWidget);
    await tester.tap(hideBtn);
    await tester.pump();

    expect(calls, contains('TextInput.hide'));
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pumpAndSettle();
  });

  testWidgets('taps beside the toolbar still reach the picture', (
    tester,
  ) async {
    var stage = 0;
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: Stack(
            children: [
              Positioned.fill(
                child: GestureDetector(
                  onTap: () => stage++,
                  child: const ColoredBox(color: Color(0xFF000000)),
                ),
              ),
              Positioned(
                top: 20,
                left: 0,
                right: 0,
                bottom: 0,
                child: DeskBarSlot(
                  anchor: ValueNotifier<Offset?>(const Offset(0.5, 0)),
                  onDragEnd: () {},
                  child: const SizedBox(
                    key: Key('desk-pill'),
                    width: 80,
                    height: 28,
                    child: ColoredBox(color: Color(0xFFFFFFFF)),
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
    await tester.pump();
    await tester.tapAt(const Offset(20, 34));
    expect(stage, 1);
    final pill = tester.getRect(find.byKey(const Key('desk-pill')));
    await tester.tapAt(pill.center);
    expect(stage, 1);
  });

  testWidgets('a landscape key bar is the short one', (tester) async {
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: Scaffold(
          body: DeskKeyBar(
            mods: DeskMods(),
            keyboardUp: false,
            dense: true,
            onKeyboard: () {},
            onKey: (_) {},
            onModTap: (_) {},
            onModLock: (_) {},
          ),
        ),
      ),
    );
    expect(
      find.byWidgetPredicate(
        (widget) => widget is SizedBox && widget.height == deskKeyBarDense,
      ),
      findsOneWidget,
    );
    final box = tester.widget<Container>(find.byType(Container).first);
    final color = (box.decoration! as BoxDecoration).color!;
    expect(color.a, lessThan(1));
  });

  test('the desk route turns off the back swipe', () {
    expect(
      DeskRoute(builder: (_) => const SizedBox()).popGestureEnabled,
      isFalse,
    );
  });

  testWidgets('the orientation button shows the current orientation', (
    tester,
  ) async {
    var turns = 0;
    Future<void> pump(bool landscape) {
      return tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: Scaffold(
            body: Center(
              child: DeskToolbar(
                landscape: landscape,
                expanded: true,
                keyboardUp: false,
                shortcuts: false,
                onToggle: () {},
                onOrientation: () => turns++,
                onKeyboard: () {},
                onShortcuts: () {},
                onSettings: () {},
              ),
            ),
          ),
        ),
      );
    }

    ReiconData icon() => tester
        .widget<ReiconView>(
          find.descendant(
            of: find.byKey(const Key('desk-toolbar-orientation')),
            matching: find.byType(ReiconView),
          ),
        )
        .icon;

    await pump(false);
    await tester.pump(const Duration(milliseconds: 200));
    expect(icon(), Reicons.portrait);
    await tester.tap(find.byKey(const Key('desk-toolbar-orientation')));
    expect(turns, 1);
    await pump(true);
    await tester.pump(const Duration(milliseconds: 200));
    expect(icon(), Reicons.landscape);
  });

  testWidgets('a drag after the bar finishes opening uses the opened width', (
    tester,
  ) async {
    final anchor = ValueNotifier<Offset?>(const Offset(0.5, 0));
    addTearDown(anchor.dispose);
    var expanded = false;
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: SizedBox(
            width: 300,
            height: 120,
            child: StatefulBuilder(
              builder: (context, setState) {
                return Column(
                  children: [
                    Expanded(
                      child: DeskBarSlot(
                        anchor: anchor,
                        onDragEnd: () {},
                        child: AnimatedSize(
                          duration: const Duration(milliseconds: 160),
                          child: ColoredBox(
                            key: const Key('desk-pill'),
                            color: const Color(0xFFFFFFFF),
                            child: SizedBox(
                              width: expanded ? 200 : 40,
                              height: 28,
                            ),
                          ),
                        ),
                      ),
                    ),
                    TextButton(
                      onPressed: () => setState(() => expanded = true),
                      child: const Text('open'),
                    ),
                  ],
                );
              },
            ),
          ),
        ),
      ),
    );
    await tester.pump();
    await tester.tap(find.text('open'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    final pill = tester.getCenter(find.byKey(const Key('desk-pill')));
    final finger = await tester.startGesture(pill);
    await tester.pump();
    // 先过拖动的起步距离，再量这一段移动
    await finger.moveBy(const Offset(30, 0));
    await tester.pump();
    final start = anchor.value!.dx;
    await finger.moveBy(const Offset(24, 0));
    await tester.pump();
    expect(anchor.value!.dx - start, closeTo(24 / (300 - 200), 0.05));
    final beforeBatch = anchor.value!.dx;
    await finger.moveBy(const Offset(-5, 0));
    await finger.moveBy(const Offset(-5, 0));
    await tester.pump();
    expect(anchor.value!.dx - beforeBatch, closeTo(-10 / (300 - 200), 0.001));
    final released = anchor.value;
    await finger.up();
    await tester.pump();
    expect(anchor.value, released);
  });

  testWidgets(
    'entering locks orientation and edges, a quick return is not undone',
    (tester) async {
      final orientations = <List<String>>[];
      final edges = <bool>[];
      _mockDeskChannels(tester, orientations: orientations, edges: edges);
      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
      );
      addTearDown(model.dispose);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: const SizedBox.shrink(),
        ),
      );
      final nav = tester.state<NavigatorState>(find.byType(Navigator));
      nav.push(DeskRoute(builder: (_) => DeskPage(model: model)));
      await tester.pumpAndSettle();
      expect(orientations, isNotEmpty);
      expect(orientations.last, ['DeviceOrientation.portraitUp']);
      expect(edges, [true]);

      nav.pop();
      nav.push(DeskRoute(builder: (_) => DeskPage(model: model)));
      await tester.pumpAndSettle();
      expect(orientations.last, ['DeviceOrientation.portraitUp']);
      expect(edges, isNot(contains(false)));

      await tester.tap(find.byKey(const Key('desk-toolbar-back')));
      await tester.pumpAndSettle();
      expect(find.byType(DeskPage), findsNothing);
      expect(orientations.last, isEmpty);
      expect(edges.last, isFalse);
    },
  );

  testWidgets(
    'desk enters immersive mode and restores edgeToEdge before pop finishes',
    (tester) async {
      final uiModes = <String>[];
      _mockDeskChannels(tester, uiModes: uiModes);
      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
      );
      addTearDown(model.dispose);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: const SizedBox.shrink(),
        ),
      );
      final nav = tester.state<NavigatorState>(find.byType(Navigator));
      nav.push(DeskRoute(builder: (_) => DeskPage(model: model)));
      await tester.pumpAndSettle();
      expect(uiModes, isNotEmpty);
      expect(uiModes.last, 'SystemUiMode.immersiveSticky');

      await tester.tap(find.byKey(const Key('desk-toolbar-back')));
      // 仅推进一帧（退栈动画尚未结束、DeskPage 尚未 dispose），系统栏就必须已恢复 edgeToEdge。
      await tester.pump();
      expect(find.byType(DeskPage), findsOneWidget);
      expect(uiModes.last, 'SystemUiMode.edgeToEdge');

      await tester.pumpAndSettle();
      expect(find.byType(DeskPage), findsNothing);
    },
  );

  testWidgets('a reopened desk waits for the previous desktop stream to end', (
    tester,
  ) async {
    _mockDeskChannels(tester);
    final rpc = _DeskRpc()..sendEndOnUnsubscribe = false;
    final model = _DeskModel(rpc);
    final receiver = _DeskReceiver();
    addTearDown(model.dispose);
    addTearDown(rpc.frames.close);
    addTearDown(receiver.frames.close);
    model.updateSettings((s) => s.deskGesturesSeen = true);
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: const SizedBox.shrink(),
      ),
    );
    final nav = tester.state<NavigatorState>(find.byType(Navigator));
    DeskRoute route() => DeskRoute(
      builder: (_) => DeskPage(model: model, receiver: receiver),
    );
    Future<void> transition() async {
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 600));
      await _flushStreamCleanup(tester);
    }

    nav.push(route());
    await transition();
    expect(rpc.calls, ['desk.subscribe']);

    nav.pop();
    nav.push(route());
    await transition();
    expect(rpc.calls, ['desk.subscribe', 'desk.unsubscribe']);
    await tester.tapAt(tester.getCenter(find.byType(DeskPage)));
    await tester.pump();
    expect(receiver.inputs, 0);

    rpc.frames.add({'type': 'end', 'reason': 'unsubscribed'});
    await _flushStreamCleanup(tester);
    expect(rpc.calls, ['desk.subscribe', 'desk.unsubscribe', 'desk.subscribe']);

    rpc.sendEndOnUnsubscribe = true;
    await tester.tap(find.byKey(const Key('desk-toolbar-back')));
    await transition();
    expect(rpc.calls.last, 'desk.unsubscribe');
  });

  testWidgets(
    'free position persists and header stays fixed across keyboard and rotation',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockDeskChannels(tester);
      final store = MemorySettingsStore();
      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: store,
      );
      addTearDown(model.dispose);
      model.updateSettings((s) => s.deskGesturesSeen = true);
      _surface(
        tester,
        const Size(400, 800),
        const FakeViewPadding(top: 47, bottom: 34),
      );
      Future<void> open() => tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model),
        ),
      );
      await open();
      await tester.pumpAndSettle();
      Rect bar() => tester.getRect(find.byKey(const Key('desk-toolbar')));
      Rect back() => tester.getRect(find.byKey(const Key('desk-toolbar-back')));
      Rect status() => tester.getRect(find.byKey(const Key('desk-status')));
      final toggle = find.byKey(const Key('desk-toolbar-toggle'));
      Future<void> checkTogglePosition() async {
        final before = tester.getCenter(toggle);
        await _expandToolbar(tester);
        expect((tester.getCenter(toggle) - before).distance, lessThan(0.001));
        await tester.tap(toggle);
        await tester.pumpAndSettle();
        expect((tester.getCenter(toggle) - before).distance, lessThan(0.001));
      }

      final first = bar();
      final backAt = back();
      final statusAt = status();
      expect(first.right, 392);
      expect(first.top, greaterThan(backAt.bottom));
      expect(first.size, const Size.square(deskControlExtent));
      await tester.drag(
        find.byKey(const Key('desk-toolbar-toggle')),
        const Offset(-220, 300),
      );
      await tester.pumpAndSettle();
      final moved = bar();
      expect(moved.left, greaterThan(50));
      expect(moved.right, lessThan(300));
      expect(moved.top, greaterThan(first.top + 200));
      expect(find.byKey(const Key('desk-toolbar-settings')), findsNothing);
      expect(back(), backAt);
      expect(status(), statusAt);
      final saved = model.settings.deskToolbarPortrait;
      expect(AppSettings.decode(store.data).deskToolbarPortrait, saved);
      await checkTogglePosition();

      // 键盘只推开实际被遮住的工具条，不改变偏好；固定控件也不跟着动。
      tester.view.viewInsets = const FakeViewPadding(bottom: 450);
      await tester.pumpAndSettle();
      expect(bar().bottom, lessThanOrEqualTo(342));
      expect(bar().size, first.size);
      expect(model.settings.deskToolbarPortrait, saved);
      expect(back(), backAt);
      expect(status(), statusAt);
      tester.view.viewInsets = FakeViewPadding.zero;
      await tester.pumpAndSettle();
      expect(bar(), moved);

      _surface(
        tester,
        const Size(800, 400),
        const FakeViewPadding(left: 59, bottom: 21),
      );
      await tester.pumpAndSettle();
      expect(bar().right, 792);
      expect(bar().size, first.size);
      await tester.drag(
        find.byKey(const Key('desk-toolbar-toggle')),
        const Offset(-180, 100),
      );
      await tester.pumpAndSettle();
      final side = bar();
      expect(model.settings.deskToolbarLandscape, isNotNull);
      await checkTogglePosition();

      _surface(
        tester,
        const Size(400, 800),
        const FakeViewPadding(top: 47, bottom: 34),
      );
      await tester.pumpAndSettle();
      expect(bar(), moved);
      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pumpAndSettle();
      await open();
      await tester.pumpAndSettle();
      expect(bar(), moved);
      _surface(
        tester,
        const Size(800, 400),
        const FakeViewPadding(left: 59, bottom: 21),
      );
      await tester.pumpAndSettle();
      expect(bar(), side);
      await _expandToolbar(tester);
      await tester.drag(toggle, const Offset(-70, 45));
      await tester.pumpAndSettle();
      final expandedToggle = tester.getCenter(toggle);
      await tester.tap(toggle);
      await tester.pumpAndSettle();
      expect(
        (tester.getCenter(toggle) - expandedToggle).distance,
        lessThan(0.001),
      );
      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pumpAndSettle();
    },
  );

  for (final hold in [
    Duration.zero,
    const Duration(milliseconds: 180),
    const Duration(milliseconds: 600),
  ]) {
    testWidgets(
      'dragging a toolbar button after ${hold.inMilliseconds}ms never taps it or the desktop',
      (tester) async {
        final anchor = ValueNotifier<Offset?>(const Offset(0.7, 0.2));
        addTearDown(anchor.dispose);
        var help = 0;
        var desktop = 0;
        var saves = 0;
        await tester.pumpWidget(
          MaterialApp(
            theme: posseTheme(Brightness.dark),
            home: Scaffold(
              body: Stack(
                children: [
                  Positioned.fill(
                    child: GestureDetector(
                      onTap: () => desktop++,
                      onPanUpdate: (_) => desktop++,
                      child: const ColoredBox(color: Colors.black),
                    ),
                  ),
                  Positioned.fill(
                    child: DeskBarSlot(
                      anchor: anchor,
                      onDragEnd: () => saves++,
                      child: _toolbar(onSettings: () => help++),
                    ),
                  ),
                ],
              ),
            ),
          ),
        );
        final before = anchor.value;
        final gesture = await tester.startGesture(
          tester.getCenter(find.byKey(const Key('desk-toolbar-settings'))),
        );
        await tester.pump(hold);
        await gesture.moveBy(const Offset(-30, 18));
        await tester.pump(const Duration(milliseconds: 100));
        await gesture.moveBy(const Offset(-70, 42));
        await gesture.up();
        await tester.pumpAndSettle();
        expect(anchor.value, isNot(before));
        expect(help, 0);
        expect(desktop, 0);
        expect(saves, 1);
        await tester.tap(find.byKey(const Key('desk-toolbar-settings')));
        expect(help, 1);
        expect(saves, 1);
      },
    );
  }

  testWidgets('dragging a full-width toolbar preserves its horizontal anchor', (
    tester,
  ) async {
    final anchor = ValueNotifier<Offset?>(const Offset(1, 0));
    addTearDown(anchor.dispose);
    Future<void> pump(double width) => tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: Scaffold(
          body: SizedBox(
            width: width,
            height: 180,
            child: DeskBarSlot(
              anchor: anchor,
              onDragEnd: () {},
              child: _toolbar(landscape: true),
            ),
          ),
        ),
      ),
    );
    await pump(240);
    await tester.pumpAndSettle();
    await tester.drag(
      find.byKey(const Key('desk-toolbar-toggle')),
      const Offset(-30, 24),
    );
    await tester.pumpAndSettle();
    expect(anchor.value!.dx, 1);
    expect(anchor.value!.dy, greaterThan(0));
    await pump(500);
    await tester.pumpAndSettle();
    expect(tester.getRect(find.byKey(const Key('desk-toolbar'))).right, 500);
  });

  for (final (screen, keyboard) in [
    (const Size(568, 320), 250.0),
    (const Size(280, 568), 470.0),
  ]) {
    testWidgets('controls remain reachable above tall keyboard on $screen', (
      tester,
    ) async {
      addTearDown(tester.view.reset);
      _mockDeskChannels(tester);
      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
      );
      addTearDown(model.dispose);
      model.updateSettings((s) => s.deskGesturesSeen = true);
      _surface(tester, screen, FakeViewPadding.zero);
      tester.view.viewInsets = FakeViewPadding(bottom: keyboard);
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model),
        ),
      );
      await tester.pumpAndSettle();
      await _expandToolbar(tester);
      Rect rect(String key) => tester.getRect(find.byKey(Key(key)));
      final bar = rect('desk-toolbar');
      expect(bar.height, deskControlExtent);
      expect(bar.bottom, lessThanOrEqualTo(screen.height - keyboard));
      expect(bar.overlaps(rect('desk-toolbar-back')), isFalse);
      expect(bar.overlaps(rect('desk-status')), isFalse);
      final scroll = find.descendant(
        of: find.byKey(const Key('desk-toolbar')),
        matching: find.byType(SingleChildScrollView),
      );
      if (scroll.evaluate().isNotEmpty) {
        await tester.drag(scroll, const Offset(-500, 0));
        await tester.pumpAndSettle();
      }
      final settings = rect('desk-toolbar-settings');
      expect(settings.left, greaterThanOrEqualTo(bar.left));
      expect(settings.right, lessThanOrEqualTo(bar.right));
      expect(tester.takeException(), isNull);
      tester.view.viewInsets = FakeViewPadding.zero;
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-toolbar-toggle')), findsOneWidget);
      expect(model.settings.deskToolbarPortrait, isNull);
      expect(model.settings.deskToolbarLandscape, isNull);
      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pumpAndSettle();
    });
  }

  testWidgets(
    'back, status, and toolbar drag into safe area and persist positions',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockDeskChannels(tester);
      final store = MemorySettingsStore();
      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: store,
      );
      addTearDown(model.dispose);
      model.updateSettings((s) => s.deskGesturesSeen = true);
      _surface(
        tester,
        const Size(400, 800),
        const FakeViewPadding(top: 47, bottom: 34, left: 24, right: 24),
      );
      Future<void> open() => tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model),
        ),
      );
      await open();
      await tester.pumpAndSettle();

      Rect rect(String key) => tester.getRect(find.byKey(Key(key)));
      // 默认位置保持在安全区内，返回和状态胶囊等高
      expect(rect('desk-toolbar-back').topLeft, const Offset(32, 47));
      expect(rect('desk-status').topRight, const Offset(368, 47));
      expect(rect('desk-status').height, rect('desk-toolbar-back').height);
      expect(
        rect('desk-toolbar').topRight,
        const Offset(368, 47 + deskControlExtent + 8),
      );

      // 三个按钮都可以拖进安全区（顶部、左/右侧、底部）
      await tester.drag(
        find.byKey(const Key('desk-toolbar-back')),
        const Offset(-80, -80),
      );
      await tester.pumpAndSettle();
      final backMoved = rect('desk-toolbar-back');
      expect(backMoved.left, 0);
      expect(backMoved.top, 0);

      await tester.drag(
        find.byKey(const Key('desk-status')),
        const Offset(80, -80),
      );
      await tester.pumpAndSettle();
      final statusMoved = rect('desk-status');
      expect(statusMoved.right, 400);
      expect(statusMoved.top, 0);

      await tester.drag(
        find.byKey(const Key('desk-toolbar-toggle')),
        const Offset(40, 800),
      );
      await tester.pumpAndSettle();
      final barMoved = rect('desk-toolbar');
      expect(barMoved.right, 400);
      expect(barMoved.bottom, 800);

      // 位置持久化并在重新进入页面后恢复
      final decoded = AppSettings.decode(store.data);
      expect(decoded.deskBackPortrait, model.settings.deskBackPortrait);
      expect(decoded.deskStatusPortrait, model.settings.deskStatusPortrait);
      expect(decoded.deskToolbarPortrait, model.settings.deskToolbarPortrait);

      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pumpAndSettle();
      await open();
      await tester.pumpAndSettle();
      expect(rect('desk-toolbar-back'), backMoved);
      expect(rect('desk-status'), statusMoved);
      expect(rect('desk-toolbar'), barMoved);

      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pumpAndSettle();
    },
  );

  testWidgets(
    'legacy default toolbar [1,0] migrates below status and stays clickable',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockDeskChannels(tester);
      final store = MemorySettingsStore()
        ..data = jsonEncode({
          'deskGesturesSeen': true,
          'deskToolbarPortrait': [1, 0],
          'deskToolbarLandscape': [0.4, 0.5],
        });
      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: store,
      );
      addTearDown(model.dispose);
      await model.restore();
      expect(model.settings.deskToolbarPortrait, isNull);
      expect(model.settings.deskToolbarLandscape, const Offset(0.4, 0.5));

      _surface(tester, const Size(400, 800), FakeViewPadding.zero);
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model),
        ),
      );
      await tester.pumpAndSettle();
      final status = tester.getRect(find.byKey(const Key('desk-status')));
      final bar = tester.getRect(find.byKey(const Key('desk-toolbar')));
      expect(bar.overlaps(status), isFalse);
      expect(bar.top, greaterThanOrEqualTo(status.bottom));
      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-toolbar-settings')), findsOneWidget);
      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pumpAndSettle();
    },
  );

  testWidgets(
    'controls dragged to the same corner do not overlap and stay clickable',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockDeskChannels(tester);
      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
      );
      addTearDown(model.dispose);
      model.updateSettings((s) => s.deskGesturesSeen = true);
      _surface(tester, const Size(400, 800), FakeViewPadding.zero);
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model),
        ),
      );
      await tester.pumpAndSettle();

      await tester.drag(
        find.byKey(const Key('desk-toolbar-toggle')),
        const Offset(400, 800),
      );
      await tester.pumpAndSettle();
      await tester.drag(
        find.byKey(const Key('desk-status')),
        const Offset(400, 800),
      );
      await tester.pumpAndSettle();

      final status = tester.getRect(find.byKey(const Key('desk-status')));
      final bar = tester.getRect(find.byKey(const Key('desk-toolbar')));
      expect(status.overlaps(bar), isFalse);

      await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-toolbar-settings')), findsOneWidget);
      await tester.tap(find.byKey(const Key('desk-status')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-debug-panel')), findsOneWidget);

      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pumpAndSettle();
    },
  );

  testWidgets('status pill handles 3x text scaling without overflow', (
    tester,
  ) async {
    for (final locale in const [Locale('zh'), Locale('en')]) {
      await tester.pumpWidget(
        MaterialApp(
          locale: locale,
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          theme: posseTheme(Brightness.dark),
          builder: (context, child) => MediaQuery(
            data: MediaQuery.of(context)
                .copyWith(textScaler: const TextScaler.linear(3.0)),
            child: child!,
          ),
          home: Scaffold(
            body: DeskStatusPill(
              latency: const Duration(milliseconds: 20),
              unresponsive: false,
              reconnecting: false,
              detailsOpen: false,
              fps: 0,
              video: true,
              still: true,
              path: 'relay',
              shielded: true,
              onTap: () {},
            ),
          ),
        ),
      );
      expect(tester.takeException(), isNull);
      expect(
        tester.getSize(find.byKey(const Key('desk-status'))).height,
        deskControlExtent,
      );
    }
  });

  testWidgets('rotation mid-drag still persists the moved position', (
    tester,
  ) async {
    addTearDown(tester.view.reset);
    _mockDeskChannels(tester);
    final store = MemorySettingsStore();
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: store,
    );
    addTearDown(model.dispose);
    model.updateSettings((s) => s.deskGesturesSeen = true);
    _surface(tester, const Size(400, 800), FakeViewPadding.zero);
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: DeskPage(model: model),
      ),
    );
    await tester.pumpAndSettle();

    final gesture = await tester.startGesture(
      tester.getCenter(find.byKey(const Key('desk-toolbar-back'))),
    );
    await tester.pump();
    // 先越过拖动起步距离，再移动一段，此时不松手直接旋转。
    await gesture.moveBy(const Offset(30, 30));
    await tester.pump();
    await gesture.moveBy(const Offset(60, 100));
    await tester.pump();
    // 未松手直接切横屏：应把刚才拖动的位置落盘，不与内存分离。
    _surface(tester, const Size(800, 400), FakeViewPadding.zero);
    await tester.pumpAndSettle();
    await gesture.up();
    await tester.pumpAndSettle();
    expect(model.settings.deskBackPortrait, isNotNull);
    expect(
      AppSettings.decode(store.data).deskBackPortrait,
      model.settings.deskBackPortrait,
    );
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pumpAndSettle();
  });

  testWidgets('connection details open from the signal and tuck away tools', (
    tester,
  ) async {
    addTearDown(tester.view.reset);
    _mockDeskChannels(tester);
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
    );
    addTearDown(model.dispose);
    model.updateSettings((s) => s.deskGesturesSeen = true);
    _surface(tester, const Size(700, 320), const FakeViewPadding(left: 44));
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: DeskPage(model: model),
      ),
    );
    await tester.pumpAndSettle();
    await _expandToolbar(tester);
    final signal = find.byKey(const Key('desk-status'));
    await tester.tap(signal);
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('desk-toolbar-keyboard')), findsNothing);
    expect(find.text(zh.deskDebugLoss('0')), findsOneWidget);
    expect(find.text(zh.deskDebugHeadline('— fps', '0')), findsOneWidget);
    final bar = tester.getRect(find.byKey(const Key('desk-toolbar')));
    final details = find.byKey(const Key('desk-debug-panel'));
    final panel = tester.getRect(details);
    expect(panel.top, greaterThan(bar.bottom));
    expect(bar.overlaps(panel), isFalse);
    await tester.tap(signal);
    await tester.pumpAndSettle();
    expect(details, findsNothing);
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pumpAndSettle();
  });

  testWidgets(
    'desktop settings update the active mode without leaving the page',
    (tester) async {
      addTearDown(tester.view.reset);
      _mockDeskChannels(tester);
      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
      );
      addTearDown(model.dispose);
      model.updateSettings((s) => s.deskGesturesSeen = true);
      _surface(
        tester,
        const Size(390, 844),
        const FakeViewPadding(top: 47, bottom: 34),
      );
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model),
        ),
      );
      await tester.pumpAndSettle();
      await _expandToolbar(tester);
      await tester.tap(find.byKey(const Key('desk-toolbar-settings')));
      await tester.pumpAndSettle();
      expect(find.text(zh.settingsDeskPasswords), findsOneWidget);
      await tester.tap(find.text(zh.settingsDeskDirect));
      await tester.pumpAndSettle();
      expect(model.settings.deskTrackpad, isFalse);
      await tester.tapAt(const Offset(20, 70));
      await tester.pumpAndSettle();
      expect(find.byType(DeskPage), findsOneWidget);
      expect(find.byKey(const Key('desk-gesture-hint')), findsOneWidget);
      expect(find.text('直接点按模式'), findsOneWidget);
      await tester.tap(find.byKey(const Key('desk-gesture-hint')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-toolbar-settings')), findsNothing);
      await _expandToolbar(tester);
      await tester.tap(find.byKey(const Key('desk-toolbar-settings')));
      await tester.pumpAndSettle();
      await tester.tap(find.text(zh.deskGestureTitle));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-gesture-hint')), findsOneWidget);
      expect(find.text(zh.settingsDeskPasswords), findsNothing);
      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pumpAndSettle();
    },
  );

  test('the picture rises just enough to show the last tap', () {
    // 没点过不动
    expect(deskLift(targetY: null, screenHeight: 800, covered: 300), 0);
    // 点在露着的地方不动
    expect(deskLift(targetY: 200, screenHeight: 800, covered: 300), 0);
    // 点在会被盖住的地方：露到盖住的边上面 48
    expect(deskLift(targetY: 600, screenHeight: 800, covered: 300), 148);
    // 最多移盖住的那么高
    expect(deskLift(targetY: 790, screenHeight: 800, covered: 300), 300);
    expect(deskLift(targetY: 800, screenHeight: 800, covered: 300), 300);
    expect(deskLift(targetY: 810, screenHeight: 800, covered: 300), 0);
  });

  testWidgets(
    'fit to screen resets zoom locally even without display metadata',
    (tester) async {
      final rpc = await _pumpDeskPicture(tester);
      final picture = find.byKey(const Key('desk-picture'));
      final view = find.byKey(const Key('desk-toolbar-view'));
      final fit = tester.getRect(picture);
      await _expandToolbar(tester);
      expect(view, findsNothing);

      final left = await tester.startGesture(
        const Offset(370, 200),
        pointer: 1,
      );
      final right = await tester.startGesture(
        const Offset(430, 200),
        pointer: 2,
      );
      await left.moveBy(const Offset(-10, 0));
      await right.moveBy(const Offset(10, 0));
      await left.moveBy(const Offset(-70, 0));
      await right.moveBy(const Offset(70, 0));
      await left.up();
      await right.up();
      await tester.pumpAndSettle();
      expect(tester.getSize(picture).width, greaterThan(fit.width));
      await tester.tap(view);
      await tester.pumpAndSettle();
      expect(find.text(zh.deskFitScreen), findsOneWidget);
      expect(find.text(zh.deskEntireScreen), findsNothing);
      await tester.tap(find.text(zh.deskFitScreen));
      await tester.pumpAndSettle();
      expect(tester.getRect(picture), fit);
      expect(find.text(zh.deskFitScreen), findsNothing);
      await _expandToolbar(tester);
      expect(view, findsNothing);
      expect(rpc.calls, ['desk.subscribe']);
      await tester.pumpWidget(const SizedBox.shrink());
      await _flushStreamCleanup(tester);
      expect(rpc.calls, ['desk.subscribe', 'desk.unsubscribe']);
    },
  );

  for (final trackpad in [true, false]) {
    testWidgets('keyboard reveals the ${trackpad ? 'cursor' : 'last tap'}', (
      tester,
    ) async {
      await _pumpDeskPicture(tester, trackpad: trackpad);
      final picture = find.byKey(const Key('desk-picture'));
      final before = tester.getRect(picture);
      if (trackpad) {
        await tester.tapAt(const Offset(400, 190));
        await tester.dragFrom(const Offset(400, 190), const Offset(0, 150));
      } else {
        await tester.tapAt(const Offset(400, 340));
      }
      await _expandToolbar(tester);
      await tester.tap(find.byKey(const Key('desk-toolbar-keyboard')));
      tester.view.viewInsets = const FakeViewPadding(bottom: 110);
      await tester.pumpAndSettle();
      final raised = tester.getRect(picture);
      expect(raised.top, lessThan(before.top - 70));
      expect(raised.size, before.size);

      if (trackpad) {
        await tester.dragFrom(const Offset(400, 210), const Offset(0, -120));
        await tester.pumpAndSettle();
        expect(tester.getRect(picture).top, greaterThan(raised.top + 50));
      }

      tester.view.viewInsets = FakeViewPadding.zero;
      await tester.pumpAndSettle();
      expect(tester.getRect(picture), before);
      await tester.pumpWidget(const SizedBox.shrink());
      await _flushStreamCleanup(tester);
    });
  }

  test('DeskStats parses UDP rttMs only when measured', () {
    final initial = DeskStats.parse({'rttMs': 150.0, 'hasMeasuredRtt': false});
    expect(initial.hasMeasuredRtt, isFalse);
    expect(initial.rtt, isNull);

    final legacy = DeskStats.parse({'rttMs': 42.0});
    expect(legacy.hasMeasuredRtt, isFalse);
    expect(legacy.rtt, isNull);

    final measured = DeskStats.parse({'rttMs': 28.6, 'hasMeasuredRtt': true});
    expect(measured.hasMeasuredRtt, isTrue);
    expect(measured.rtt, const Duration(milliseconds: 29));
  });

  testWidgets(
    'desk status pill and debug panel prefer throttled UDP stream RTT',
    (tester) async {
      addTearDown(tester.view.reset);
      _surface(tester, const Size(800, 400), FakeViewPadding.zero);
      _mockDeskChannels(tester);
      final rpc = _DeskRpc();
      final receiver = _DeskReceiver();
      final model = _DeskModel(
        rpc,
        latencyOverride: const Duration(milliseconds: 95),
      );
      addTearDown(model.dispose);
      addTearDown(receiver.frames.close);
      addTearDown(rpc.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await tester.pump();
      // 未收到有效 UDP RTT 时回退主控延迟
      receiver.frames.add(
        const DeskStats(
          video: true,
          width: 1600,
          height: 900,
          rttMs: 150,
          hasMeasuredRtt: false,
        ),
      );
      await tester.pumpAndSettle();
      expect(find.text('95ms'), findsOneWidget);

      // 首次收到有效 UDP RTT 立刻展示，并覆盖主控延迟
      receiver.frames.add(
        const DeskStats(
          video: true,
          width: 1600,
          height: 900,
          rttMs: 28.4,
          hasMeasuredRtt: true,
        ),
      );
      await tester.pumpAndSettle();
      expect(find.text('28ms'), findsOneWidget);

      // 1 秒内再次上报保持节流不跳动
      receiver.frames.add(
        const DeskStats(
          video: true,
          width: 1600,
          height: 900,
          rttMs: 64.0,
          hasMeasuredRtt: true,
        ),
      );
      await tester.pumpAndSettle();
      expect(find.text('28ms'), findsOneWidget);

      // 打开详情面板核验同时展示画面延迟与控制延迟
      await tester.tap(find.byKey(const Key('desk-status')));
      await tester.pumpAndSettle();
      expect(find.text(zh.deskDebugStreamLatency(28)), findsOneWidget);
      expect(find.text(zh.deskDebugControlLatency(95)), findsOneWidget);

      // 原生会话重置 hasMeasuredRtt=false 时应清空旧画面延迟并回退主控延迟
      receiver.frames.add(
        const DeskStats(
          video: true,
          width: 1600,
          height: 900,
          rttMs: 150,
          hasMeasuredRtt: false,
        ),
      );
      await tester.pumpAndSettle();
      expect(find.text('95ms'), findsOneWidget);
      expect(find.text(zh.chatLatencyLabel(95)), findsOneWidget);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flushStreamCleanup(tester);
    },
  );

  testWidgets(
    'status pill toggles privacy screen directly on and confirms before turning off',
    (tester) async {
      addTearDown(tester.view.reset);
      _surface(tester, const Size(800, 400), FakeViewPadding.zero);
      _mockDeskChannels(tester);
      final rpc = _DeskRpc();
      final receiver = _DeskReceiver();
      final model = _DeskModel(
        rpc,
        latencyOverride: const Duration(milliseconds: 12),
      );
      addTearDown(model.dispose);
      addTearDown(receiver.frames.close);
      addTearDown(rpc.frames.close);
      model.updateSettings((s) => s.deskGesturesSeen = true);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: DeskPage(model: model, receiver: receiver),
        ),
      );
      await tester.pump();
      await tester.runAsync(() => Future<void>.delayed(Duration.zero));
      rpc.frames.add({
        'type': 'ready',
        'port': 50000,
        'codec': 'hevc',
        'nonceB64': base64.encode(Uint8List(16)),
        'shield': true,
        'shielded': false,
      });
      await _flushStreamCleanup(tester);
      receiver.frames.add(
        const DeskStats(video: true, width: 1600, height: 900, path: 'lan'),
      );
      await tester.pumpAndSettle();

      // 未开启时胶囊尾部显示快捷图标（无「保护」文字），轻点直接开启且不弹确认窗
      final shieldBtn = find.byKey(const Key('desk-status-shield'));
      expect(shieldBtn, findsOneWidget);
      expect(find.text(zh.deskShieldBadge), findsNothing);
      await tester.tap(shieldBtn);
      await tester.pumpAndSettle();
      expect(rpc.shieldCalls, [true]);
      expect(find.text(zh.deskShieldBadge), findsOneWidget);
      expect(find.text(zh.deskShieldEnabledNote), findsOneWidget);
      expect(find.byType(BottomSheet), findsNothing);

      // 已开启时轻点先弹二次确认；点取消保持保护开启，不发关闭 RPC
      await tester.tap(shieldBtn);
      await tester.pumpAndSettle();
      expect(find.text(zh.deskShieldOffConfirmTitle), findsOneWidget);
      expect(find.text(zh.deskShieldOffConfirmBody), findsOneWidget);
      await tester.tap(find.text('取消'));
      await tester.pumpAndSettle();
      expect(rpc.shieldCalls, [true]);
      expect(find.text(zh.deskShieldBadge), findsOneWidget);

      // 再次点击并确认「关闭保护」后才发出关闭 RPC 并移除徽章
      await tester.tap(shieldBtn);
      await tester.pumpAndSettle();
      await tester.tap(find.text(zh.deskShieldOffConfirmAction));
      await tester.pumpAndSettle();
      expect(rpc.shieldCalls, [true, false]);
      expect(find.text(zh.deskShieldBadge), findsNothing);
      expect(find.text(zh.deskShieldDisabledNote), findsOneWidget);

      await tester.pumpWidget(const SizedBox.shrink());
      await _flushStreamCleanup(tester);
    },
  );

  testWidgets(
    'DeskFloatingLayer relayouts defaultPosition when layoutKey changes',
    (tester) async {
      final anchor = ValueNotifier<Offset?>(null);
      addTearDown(anchor.dispose);
      Future<void> pumpWithPad(double padLeft) => tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: SizedBox(
              width: 400,
              height: 200,
              child: DeskFloatingLayer(
                layoutKey: padLeft,
                items: [
                  DeskFloatingItem(
                    id: 'back',
                    anchor: anchor,
                    onDragEnd: () {},
                    defaultPosition: (_, _) => Offset(padLeft + 8, 8),
                    child: const SizedBox(
                      key: Key('floating-test-item'),
                      width: 40,
                      height: 40,
                    ),
                  ),
                ],
              ),
            ),
          ),
        ),
      );

      await pumpWithPad(0);
      expect(
        tester.getTopLeft(find.byKey(const Key('floating-test-item'))).dx,
        8,
      );
      // 模拟横屏 180° 翻转：容器尺寸不变，仅安全区左内边距变化
      await pumpWithPad(44);
      expect(
        tester.getTopLeft(find.byKey(const Key('floating-test-item'))).dx,
        52,
      );
    },
  );
}

Future<void> _flushStreamCleanup(WidgetTester tester) async {
  // 让取消广播监听的 Future 和测试帧里的延续交替跑完。
  for (var turn = 0; turn < 4; turn++) {
    await tester.pump();
    await tester.runAsync(() => Future<void>.delayed(Duration.zero));
  }
  await tester.pump();
}

Future<_DeskRpc> _pumpDeskPicture(
  WidgetTester tester, {
  bool trackpad = true,
}) async {
  addTearDown(tester.view.reset);
  _surface(tester, const Size(800, 400), FakeViewPadding.zero);
  _mockDeskChannels(tester);
  final rpc = _DeskRpc();
  final receiver = _DeskReceiver();
  final model = _DeskModel(rpc);
  addTearDown(model.dispose);
  addTearDown(receiver.frames.close);
  addTearDown(rpc.frames.close);
  model.updateSettings((s) {
    s.deskGesturesSeen = true;
    s.deskTrackpad = trackpad;
  });
  await tester.pumpWidget(
    MaterialApp(
      theme: posseTheme(Brightness.dark),
      home: DeskPage(model: model, receiver: receiver),
    ),
  );
  await tester.pump();
  expect(receiver.frames.hasListener, isTrue);
  receiver.frames.add(const DeskStats(video: true, width: 1600, height: 900));
  await tester.pumpAndSettle();
  return rpc;
}

class _DeskReceiver extends DeskReceiver {
  final frames = StreamController<DeskStats>.broadcast();
  var inputs = 0;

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
    inputs++;
  }

  @override
  Future<void> stop() async {}
}

class _DeskRpc implements PhoneRpc {
  final frames = StreamController<Map<String, Object?>>.broadcast();
  final calls = <String>[];
  final shieldCalls = <bool>[];
  var sendEndOnUnsubscribe = true;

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
    if (method == 'desk.shield') {
      final on = params['on'] == true;
      shieldCalls.add(on);
      return {'shielded': on};
    }
    if (method == 'desk.unsubscribe' && sendEndOnUnsubscribe) {
      frames.add({'type': 'end', 'reason': 'unsubscribed'});
    }
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _DeskModel extends PosseAppModel {
  _DeskModel(this.rpc, {this.latencyOverride})
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  @override
  final PhoneRpc rpc;

  final Duration? latencyOverride;

  @override
  Duration? get latency => latencyOverride ?? super.latency;

  @override
  String get connectedUrl => 'ws://127.0.0.1:6789';
}

DeskToolbar _toolbar({VoidCallback? onSettings, bool landscape = false}) =>
    DeskToolbar(
      landscape: landscape,
      expanded: true,
      keyboardUp: false,
      shortcuts: false,
      onToggle: () {},
      onOrientation: () {},
      onKeyboard: () {},
      onShortcuts: () {},
      onSettings: onSettings ?? () {},
      onView: () {},
    );

Future<void> _expandToolbar(WidgetTester tester) async {
  await tester.tap(find.byKey(const Key('desk-toolbar-toggle')));
  await tester.pumpAndSettle();
}

void _surface(WidgetTester tester, Size size, FakeViewPadding inset) {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  tester.view.viewPadding = inset;
  tester.view.padding = inset;
}

void _mockDeskChannels(
  WidgetTester tester, {
  List<List<String>>? orientations,
  List<bool>? edges,
  List<String>? uiModes,
}) {
  tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
    SystemChannels.platform,
    (call) async {
      if (call.method == 'SystemChrome.setPreferredOrientations' &&
          orientations != null) {
        final args = call.arguments as List<dynamic>;
        orientations.add([for (final item in args) '$item']);
      } else if (call.method == 'SystemChrome.setEnabledSystemUIMode' &&
          uiModes != null) {
        uiModes.add('${call.arguments}');
      }
      return null;
    },
  );
  // iOS 上方向走插件：锁记成要锁的方向，放开记成空列表，和 SystemChrome 的记法一样
  const orientation = MethodChannel('posse/desk/orientation');
  tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(orientation, (
    call,
  ) async {
    if (orientations == null) return null;
    if (call.method == 'lock') {
      orientations.add([
        for (final item in deskLockedOrientations(call.arguments == true))
          '$item',
      ]);
    } else if (call.method == 'release') {
      orientations.add([]);
    }
    return null;
  });
  const channel = MethodChannel('posse/desk/edges');
  tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(channel, (
    call,
  ) async {
    if (call.method == 'set' && edges != null) {
      edges.add(call.arguments == true);
    }
    return null;
  });
  addTearDown(() {
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      null,
    );
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      channel,
      null,
    );
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      orientation,
      null,
    );
  });
}
