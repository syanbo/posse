import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/desk/events.dart';
import 'package:posse_mobile/desk/gestures.dart';
import 'package:posse_mobile/desk/viewport.dart';

void main() {
  test('classify waits until thresholds and distinguishes scroll vs zoom', () {
    expect(
      classifyTwoFinger([
        for (var i = 0; i < 30; i++)
          DeskSample(
            Offset(-20 + i * 0.15, 0),
            Offset(20 + i * 0.45, 0),
            Duration(milliseconds: i),
          ),
      ]),
      isNull,
    );
    // 双指对称反拉超过双指门槛（18 > 17）判缩放。
    expect(
      classifyTwoFinger([
        const DeskSample(Offset(-20, 0), Offset(20, 0), Duration.zero),
        const DeskSample(
          Offset(-29, 0),
          Offset(29, 0),
          Duration(milliseconds: 80),
        ),
      ]),
      DeskTwoFinger.zoom,
    );
    // 双指同向平移超过 10px 判滚动。
    expect(
      classifyTwoFinger([
        const DeskSample(Offset(-20, 0), Offset(20, 0), Duration.zero),
        const DeskSample(
          Offset(-9, 0),
          Offset(31, 0),
          Duration(milliseconds: 80),
        ),
      ]),
      DeskTwoFinger.scroll,
    );
    // 间距变化未达到缩放主导倍率（20 <= 18 * 1.25）时算滚动。
    expect(
      classifyTwoFinger([
        const DeskSample(Offset(-20, 0), Offset(20, 0), Duration.zero),
        const DeskSample(
          Offset(-30, 18),
          Offset(30, 18),
          Duration(milliseconds: 80),
        ),
      ]),
      DeskTwoFinger.scroll,
    );
  });

  test('panning keeps the desktop point under the finger', () {
    final g = _gestures();
    g.viewport.zoom = 2;
    g.down(1, 200, 100, Duration.zero);
    g.move(1, 100, 100, const Duration(milliseconds: 50));
    expect(g.viewport.panX, closeTo(0.125, 1e-9));
    expect(g.viewport.panY, closeTo(0, 1e-9));
    final under = mapDesktop(x: 100, y: 100, fit: g.fit, viewport: g.viewport)!;
    expect(under.x, closeTo(0.25, 1e-9));
    expect(under.y, closeTo(0.25, 1e-9));
  });

  test('a drag at zoom 1 does not pan and is not a tap', () {
    final g = _gestures();
    g.down(1, 200, 100, Duration.zero);
    g.move(1, 100, 100, const Duration(milliseconds: 50));
    g.up(1, 100, 100, const Duration(milliseconds: 80));
    expect(g.viewport.panX, 0);
    expect(g.viewport.panY, 0);
    expect(g.events, isEmpty);
  });

  test('letterbox touches are dropped and a tap on the picture counts', () {
    final g = _gestures(width: 200, height: 400);
    g.down(1, 100, 20, Duration.zero);
    g.up(1, 100, 20, const Duration(milliseconds: 40));
    expect(g.events, isEmpty);

    g.down(1, 100, 200, const Duration(milliseconds: 80));
    g.up(1, 100, 200, const Duration(milliseconds: 100));
    final tap = g.events.single as DeskTapEvent;
    expect(tap.clicks, 1);
    expect(tap.at.x, closeTo(0.5, 1e-9));
    expect(tap.at.y, closeTo(0.5, 1e-9));
  });

  test('taps within 400 ms and 24 px accumulate click state', () {
    final g = _gestures();
    _tap(g, 100, 100, 0);
    _tap(g, 100, 100, 200);
    _tap(g, 100, 100, 400);
    expect(g.events.map((e) => (e as DeskTapEvent).clicks), [1, 2, 3]);

    final boundary = _gestures();
    _tap(boundary, 100, 100, 0);
    _tap(boundary, 124, 100, 400);
    expect((boundary.events.last as DeskTapEvent).clicks, 2);

    final late = _gestures();
    _tap(late, 100, 100, 0);
    _tap(late, 100, 100, 401);
    expect((late.events.last as DeskTapEvent).clicks, 1);

    final far = _gestures();
    _tap(far, 100, 100, 0);
    _tap(far, 125, 100, 100);
    expect((far.events.last as DeskTapEvent).clicks, 1);
  });

  test('a two-finger tap is a right click at the centroid', () {
    final g = _gestures();
    g.down(1, 100, 100, Duration.zero);
    g.down(2, 140, 120, Duration.zero);
    g.up(2, 140, 120, const Duration(milliseconds: 40));
    g.up(1, 100, 100, const Duration(milliseconds: 50));
    final click = g.events.single as DeskRightClickEvent;
    expect(click.at.x, closeTo(0.3, 1e-9));
    expect(click.at.y, closeTo(0.55, 1e-9));
  });

  test('a long-press drag presses where the finger landed', () {
    final g = _gestures();
    // 落下在 (0.5, 0.4)。停够长按后先只越过 slop，再拖到 (0.7, 0.5)。
    g.down(1, 200, 80, Duration.zero);
    g.advance(const Duration(milliseconds: 500));
    g.move(1, 213, 80, const Duration(milliseconds: 520));
    g.move(1, 280, 100, const Duration(milliseconds: 560));
    g.up(1, 280, 100, const Duration(milliseconds: 600));
    final events = [for (final event in g.events) event as DeskDragEvent];
    expect(events.map((event) => event.phase), [
      DeskDragPhase.down,
      DeskDragPhase.move,
      DeskDragPhase.move,
      DeskDragPhase.up,
    ]);
    expect(events[0].at.x, closeTo(0.5, 1e-9));
    expect(events[0].at.y, closeTo(0.4, 1e-9));
    expect(events[1].at.x, closeTo(213 / 400, 1e-9));
    expect(events[1].at.y, closeTo(0.4, 1e-9));
    expect(events[2].at.x, closeTo(0.7, 1e-9));
    expect(events[2].at.y, closeTo(0.5, 1e-9));
    expect(events[3].at.x, closeTo(0.7, 1e-9));
    expect(events[3].at.y, closeTo(0.5, 1e-9));
  });

  test('holding 300 ms then moving drags, and 299 ms pans', () {
    final drag = _gestures();
    drag.down(1, 200, 100, Duration.zero);
    drag.advance(const Duration(milliseconds: 300));
    drag.move(1, 230, 100, const Duration(milliseconds: 300));
    drag.move(1, 260, 100, const Duration(milliseconds: 340));
    drag.up(1, 260, 100, const Duration(milliseconds: 360));
    expect(drag.viewport.panX, 0);
    expect(drag.events.map((e) => (e as DeskDragEvent).phase), [
      DeskDragPhase.down,
      DeskDragPhase.move,
      DeskDragPhase.move,
      DeskDragPhase.up,
    ]);

    final pan = _gestures();
    pan.viewport.zoom = 2;
    pan.viewport.panX = 0.25;
    pan.down(1, 200, 100, Duration.zero);
    pan.move(1, 230, 100, const Duration(milliseconds: 299));
    expect(pan.events, isEmpty);
    expect(pan.viewport.panX, closeTo(0.25 - 30 / 800, 1e-9));
  });

  test('a drag at the edge pans the viewport and the point follows', () {
    final g = _gestures();
    g.viewport.zoom = 2;
    g.down(1, 200, 100, Duration.zero);
    g.advance(const Duration(milliseconds: 300));
    g.move(1, 390, 100, const Duration(milliseconds: 310));
    final down = g.events.first as DeskDragEvent;
    g.advance(const Duration(milliseconds: 360));
    expect(g.viewport.panX, greaterThan(0));
    final move = g.events.last as DeskDragEvent;
    expect(move.phase, DeskDragPhase.move);
    expect(move.at.x, greaterThan(down.at.x));
  });

  test('a bilateral pinch locks without jump and later motion stays a pinch', () {
    final g = _gestures();
    g.down(1, 180, 100, Duration.zero);
    g.down(2, 220, 100, Duration.zero);
    for (var i = 1; i <= 2; i++) {
      final t = Duration(milliseconds: 10 * i);
      g.move(1, 180 - 4.0 * i, 100, t);
      g.move(2, 220 + 4.0 * i, 100, t);
    }
    expect(g.viewport.zoom, 1);
    expect(g.events, isEmpty);

    // 越过双指反拉门槛锁定当帧：基准间距更新为 58，倍率与平移均零跳变。
    g.move(1, 171, 100, const Duration(milliseconds: 30));
    g.move(2, 229, 100, const Duration(milliseconds: 30));
    expect(g.viewport.zoom, 1);
    expect(g.viewport.panX, 0);
    expect(g.viewport.panY, 0);
    expect(g.events, isEmpty);

    // 继续外张到间距 116（相对锁定基准 58 放大 2 倍）。
    g.move(1, 142, 100, const Duration(milliseconds: 40));
    g.move(2, 258, 100, const Duration(milliseconds: 40));
    expect(g.viewport.zoom, closeTo(2.0, 1e-9));
    expect(g.events, isEmpty);
    final focal = mapDesktop(x: 200, y: 100, fit: g.fit, viewport: g.viewport)!;
    expect(focal.x, closeTo(0.5, 1e-9));
    expect(focal.y, closeTo(0.5, 1e-9));

    // 锁入缩放后再平移双指仍保持缩放，焦点随中点移动。
    g.move(1, 182, 100, const Duration(milliseconds: 50));
    g.move(2, 298, 100, const Duration(milliseconds: 60));
    expect(g.events.whereType<DeskScrollEvent>(), isEmpty);
    expect(g.viewport.zoom, closeTo(2.0, 1e-9));
    final stayed = mapDesktop(
      x: 240,
      y: 100,
      fit: g.fit,
      viewport: g.viewport,
    )!;
    expect(stayed.x, closeTo(0.5, 1e-9));
    expect(stayed.y, closeTo(0.5, 1e-9));
  });

  test('a pinch clamps at 4 and at 1', () {
    final open = _gestures();
    open.down(1, 180, 100, Duration.zero);
    open.down(2, 220, 100, Duration.zero);
    open.move(1, 170, 100, const Duration(milliseconds: 10));
    open.move(2, 230, 100, const Duration(milliseconds: 10));
    open.move(1, 50, 100, const Duration(milliseconds: 20));
    open.move(2, 350, 100, const Duration(milliseconds: 20));
    expect(open.viewport.zoom, deskMaxZoom);

    final shut = _gestures();
    shut.viewport.zoom = 2;
    shut.down(1, 150, 100, Duration.zero);
    shut.down(2, 250, 100, Duration.zero);
    shut.move(1, 160, 100, const Duration(milliseconds: 10));
    shut.move(2, 240, 100, const Duration(milliseconds: 10));
    shut.move(1, 185, 100, const Duration(milliseconds: 20));
    shut.move(2, 215, 100, const Duration(milliseconds: 20));
    expect(shut.viewport.zoom, deskMinZoom);
    expect(shut.viewport.panX, 0);
  });

  test(
    'a parallel two-finger drag scrolls, then flicks with a decaying tail',
    () {
      final g = _gestures();
      g.down(1, 100, 100, Duration.zero);
      g.down(2, 140, 100, Duration.zero);
      // 两指一起走。单指先动的那几像素不到 10，不会被当成捏合。
      for (var i = 1; i <= 20; i++) {
        final x = i * 5.0;
        final t = Duration(milliseconds: 4 * i);
        g.move(1, 100 + x, 100, t);
        g.move(2, 140 + x, 100, t);
      }
      expect(g.viewport.zoom, 1);
      // 滚动之前先把指针移到两指按下时的中点，滚动落在手指下面的窗口
      final point = g.events.first as DeskPointEvent;
      final expected = mapDesktop(
        x: 120,
        y: 100,
        fit: g.fit,
        viewport: g.viewport,
      )!;
      expect(point.at.x, closeTo(expected.x, 1e-9));
      expect(point.at.y, closeTo(expected.y, 1e-9));
      expect(g.events[1], isA<DeskScrollEvent>());
      expect(g.events.whereType<DeskPointEvent>(), hasLength(1));
      final scrolls = g.events.whereType<DeskScrollEvent>().toList();
      expect(scrolls, isNotEmpty);
      expect(scrolls.every((event) => !event.inertia), isTrue);
      expect(
        scrolls.fold<double>(0, (sum, event) => sum + event.dx),
        closeTo(100, 1e-9),
      );
      expect(scrolls.every((event) => event.dy == 0), isTrue);

      g.up(1, 200, 100, const Duration(milliseconds: 80));
      g.up(2, 240, 100, const Duration(milliseconds: 80));
      final steps = <double>[];
      var time = const Duration(milliseconds: 80);
      for (var i = 0; i < 80 && g.needsTick; i++) {
        time += const Duration(milliseconds: 16);
        g.advance(time);
        final last = g.events.last;
        if (last is DeskScrollEvent && last.inertia) steps.add(last.dx);
      }
      expect(steps.first, closeTo(20, 1e-6));
      expect(steps[1], lessThan(steps[0]));
      expect(steps.last, greaterThan(0));
      expect(g.needsTick, isFalse);
      expect(g.events.whereType<DeskScrollEvent>().last.inertia, isTrue);
    },
  );

  test('a slow unilateral pinch ignores small drift and zooms past 32 px', () {
    final g = _gestures();
    g.down(1, 150, 100, Duration.zero);
    g.down(2, 250, 100, Duration.zero);
    for (var i = 1; i <= 11; i++) {
      final t = Duration(milliseconds: 20 * i);
      g.move(1, 150, 100, t);
      g.move(2, 250 + i.toDouble(), 100, t);
    }
    expect(g.viewport.zoom, 1);
    expect(g.events, isEmpty);

    // 首帧越过单指缩放门槛（32px）时暂缓等待同帧次指确认；下一时间戳确认后锁定（span = 150），继续拉开平滑放大。
    g.move(2, 284, 100, const Duration(milliseconds: 240));
    expect(g.viewport.zoom, 1);
    g.move(2, 300, 100, const Duration(milliseconds: 260));
    expect(g.viewport.zoom, 1);
    g.move(2, 375, 100, const Duration(milliseconds: 280));
    expect(g.viewport.zoom, closeTo(225 / 150, 1e-9));
    expect(g.events.whereType<DeskScrollEvent>(), isEmpty);
  });

  test('a slow two-finger drag ignores noise under 10 px and then scrolls', () {
    final g = _gestures();
    g.down(1, 100, 100, Duration.zero);
    g.down(2, 160, 100, Duration.zero);
    for (var i = 1; i <= 9; i++) {
      g.move(1, 100 + i.toDouble(), 100, Duration(milliseconds: 20 * i));
      g.move(2, 160 + i.toDouble(), 100, Duration(milliseconds: 20 * i));
    }
    expect(g.viewport.zoom, 1);
    expect(g.events, isEmpty);

    g.move(1, 112, 100, const Duration(milliseconds: 200));
    g.move(2, 172, 100, const Duration(milliseconds: 210));
    expect(g.viewport.zoom, 1);
    final scrolls = g.events.whereType<DeskScrollEvent>().toList();
    expect(scrolls, isNotEmpty);
    expect(scrolls.every((event) => !event.inertia), isTrue);
    expect(
      scrolls.fold<double>(0, (sum, event) => sum + event.dx),
      closeTo(12, 1e-9),
    );
  });

  test(
    'a pinch past threshold zooms before the fingers lift, and a third finger abandons',
    () {
      final pinch = _gestures();
      pinch.down(1, 180, 100, Duration.zero);
      pinch.down(2, 220, 100, Duration.zero);
      pinch.move(1, 170, 100, const Duration(milliseconds: 10));
      pinch.move(2, 230, 100, const Duration(milliseconds: 10));
      pinch.move(1, 110, 100, const Duration(milliseconds: 20));
      pinch.move(2, 290, 100, const Duration(milliseconds: 20));
      expect(pinch.viewport.zoom, closeTo(3, 1e-9));
      pinch.up(1, 110, 100, const Duration(milliseconds: 30));
      pinch.up(2, 290, 100, const Duration(milliseconds: 30));
      expect(pinch.viewport.zoom, closeTo(3, 1e-9));
      expect(pinch.events.whereType<DeskScrollEvent>(), isEmpty);

    final abandoned = _gestures();
    abandoned.down(1, 100, 100, Duration.zero);
    abandoned.down(2, 160, 100, Duration.zero);
    abandoned.down(3, 200, 100, const Duration(milliseconds: 20));
    abandoned.up(1, 100, 100, const Duration(milliseconds: 40));
    abandoned.up(2, 160, 100, const Duration(milliseconds: 40));
    abandoned.up(3, 200, 100, const Duration(milliseconds: 40));
    abandoned.advance(const Duration(milliseconds: 800));
    expect(abandoned.events, isEmpty);
    expect(abandoned.viewport.zoom, 1);

    // 过了 slop，但间距和中心都还没到 10 像素：不是右键，也不滚动。
    final wobble = _gestures();
    wobble.down(1, 100, 100, Duration.zero);
    wobble.down(2, 180, 100, Duration.zero);
    wobble.move(1, 100, 113, const Duration(milliseconds: 20));
    wobble.up(1, 100, 113, const Duration(milliseconds: 30));
    wobble.up(2, 180, 100, const Duration(milliseconds: 30));
    expect(wobble.events, isEmpty);
    expect(wobble.viewport.zoom, 1);
  });

  test(
    'trackpad: a slow slide moves the cursor 1:1 and a tap clicks there',
    () {
      final g = _gestures()..gestures.trackpad = true;
      g.down(1, 100, 100, Duration.zero);
      g.move(1, 140, 100, const Duration(seconds: 1));
      g.up(1, 140, 100, const Duration(milliseconds: 1020));
      final point = g.events.single as DeskPointEvent;
      expect(point.at.x, closeTo(0.6, 1e-9));
      expect(point.at.y, closeTo(0.5, 1e-9));
      // 点哪都按在指针上
      _tap(g, 10, 10, 2000);
      final tap = g.events.last as DeskTapEvent;
      expect(tap.at.x, closeTo(0.6, 1e-9));
      expect(tap.at.y, closeTo(0.5, 1e-9));
      _tap(g, 300, 150, 2200);
      expect((g.events.last as DeskTapEvent).clicks, 2);
    },
  );

  test('trackpad: a fast slide is accelerated and clamped to the screen', () {
    expect(deskPointerGain(10, const Duration(seconds: 1)), 1);
    expect(deskPointerGain(40, const Duration(milliseconds: 20)), 2.5);
    final g = _gestures()..gestures.trackpad = true;
    g.down(1, 100, 100, Duration.zero);
    g.move(1, 140, 100, const Duration(milliseconds: 20));
    expect(g.gestures.cursor.x, closeTo(0.75, 1e-9));
    g.move(1, 400, 100, const Duration(milliseconds: 40));
    expect(g.gestures.cursor.x, 1);
  });

  test('trackpad: zoomed in, the viewport follows the cursor', () {
    final g = _gestures()..gestures.trackpad = true;
    g.viewport
      ..zoom = 2
      ..panX = 0.25
      ..panY = 0.25;
    g.down(1, 0, 100, Duration.zero);
    g.move(1, 180, 100, const Duration(seconds: 2));
    expect(g.gestures.cursor.x, closeTo(0.725, 1e-9));
    expect(g.gestures.cursorView.dx, closeTo(400 - deskEdgePx, 1e-9));
    expect(g.viewport.panY, 0.25);
  });

  test(
    'trackpad: tap-then-slide only points and two-finger tap uses the cursor',
    () {
      final g = _gestures()..gestures.trackpad = true;
      _tap(g, 50, 50, 0);
      g.events.clear();
      g.down(1, 50, 50, const Duration(milliseconds: 200));
      g.move(1, 70, 50, const Duration(milliseconds: 600));
      g.up(1, 70, 50, const Duration(milliseconds: 700));
      g.advance(const Duration(milliseconds: 1800));
      final point = g.events.single as DeskPointEvent;
      expect(point.at.x, closeTo(0.55, 1e-9));
      expect(g.gestures.buttonHeld, isFalse);

      g.events.clear();
      g.down(1, 10, 10, const Duration(seconds: 1));
      g.down(2, 300, 190, const Duration(seconds: 1));
      g.up(2, 300, 190, const Duration(milliseconds: 1040));
      g.up(1, 10, 10, const Duration(milliseconds: 1050));
      final click = g.events.single as DeskRightClickEvent;
      expect(click.at.x, closeTo(0.55, 1e-9));
      expect(click.at.y, closeTo(0.5, 1e-9));
    },
  );

  test('trackpad: a tap first brings an off-screen cursor into view', () {
    final g = _gestures()..gestures.trackpad = true;
    g.viewport.zoom = 2;
    g.gestures.cursor = const DeskPoint(0.9, 0.5);
    _tap(g, 100, 100, 0);
    expect(g.gestures.cursorView.dx, closeTo(400 - deskEdgePx, 1e-9));
    final tap = g.events.single as DeskTapEvent;
    expect(tap.at.x, closeTo(0.9, 1e-9));
  });

  test('trackpad: grace expires or releases before a normal tap', () {
    final wait = _gestures()..gestures.trackpad = true;
    _threeDrag(wait);
    wait.advance(const Duration(milliseconds: 1300));
    expect(wait.gestures.buttonHeld, isTrue);
    expect(
      wait.gestures.graceLeft(const Duration(milliseconds: 800)),
      closeTo(0.5, 1e-9),
    );
    wait.advance(const Duration(milliseconds: 1301));
    expect((wait.events.last as DeskDragEvent).phase, DeskDragPhase.up);
    expect(wait.gestures.buttonHeld, isFalse);
    expect(wait.needsTick, isFalse);

    for (final count in [1, 2]) {
      final tap = _gestures()..gestures.trackpad = true;
      _threeDrag(tap);
      tap.events.clear();
      for (var id = 1; id <= count; id++) {
        tap.down(id, 100.0 + id * 40, 100, const Duration(milliseconds: 800));
      }
      for (var id = 1; id <= count; id++) {
        tap.up(id, 100.0 + id * 40, 100, const Duration(milliseconds: 850));
      }
      expect((tap.events.first as DeskDragEvent).phase, DeskDragPhase.up);
      expect(tap.events.length, 2);
      expect(
        tap.events.last,
        count == 1 ? isA<DeskTapEvent>() : isA<DeskRightClickEvent>(),
      );
      expect(tap.gestures.buttonHeld, isFalse);
    }
  });

  test('trackpad: one or two fingers release before moving during grace', () {
    for (final count in [1, 2]) {
      final g = _gestures()..gestures.trackpad = true;
      _threeDrag(g);
      g.events.clear();
      for (var id = 1; id <= count; id++) {
        g.down(id, 100.0 + id * 40, 100, const Duration(milliseconds: 800));
      }
      for (var id = 1; id <= count; id++) {
        g.move(id, 100.0 + id * 40, 130, const Duration(milliseconds: 900));
      }
      expect((g.events.first as DeskDragEvent).phase, DeskDragPhase.up);
      expect(g.events.whereType<DeskDragEvent>().length, 1);
      expect(g.events.whereType<DeskPointEvent>(), isNotEmpty);
      if (count == 2) expect(g.events.whereType<DeskScrollEvent>(), isNotEmpty);
      expect(g.gestures.buttonHeld, isFalse);
    }
  });

  test(
    'trackpad: lifting down to one or two fingers stops dragging on movement',
    () {
      for (final count in [1, 2]) {
        final g = _gestures()..gestures.trackpad = true;
        _threeDrag(g, lift: false);
        for (var id = 3; id > count; id--) {
          g.up(id, 140.0 + id * 40, 100, const Duration(milliseconds: 300));
        }
        g.events.clear();
        for (var id = 1; id <= count; id++) {
          g.move(id, 140.0 + id * 40, 130, const Duration(milliseconds: 400));
        }
        expect((g.events.first as DeskDragEvent).phase, DeskDragPhase.up);
        expect(g.events.whereType<DeskDragEvent>().length, 1);
        expect(g.events.whereType<DeskPointEvent>(), isNotEmpty);
        if (count == 2) {
          expect(g.events.whereType<DeskScrollEvent>(), isNotEmpty);
        }
        expect(g.gestures.buttonHeld, isFalse);
      }
    },
  );

  test(
    'trackpad: extra finger, cancellation and mode change release the button',
    () {
      final extra = _gestures()..gestures.trackpad = true;
      _threeDrag(extra, lift: false);
      extra.down(4, 300, 100, const Duration(milliseconds: 300));
      expect((extra.events.last as DeskDragEvent).phase, DeskDragPhase.up);
      expect(extra.gestures.buttonHeld, isFalse);

      for (final lift in [false, true]) {
        final g = _gestures()..gestures.trackpad = true;
        _threeDrag(g, lift: lift);
        if (lift) g.down(1, 100, 100, const Duration(milliseconds: 400));
        g.gestures.cancel(1, const Duration(milliseconds: 500));
        expect((g.events.last as DeskDragEvent).phase, DeskDragPhase.up);
        expect(g.gestures.buttonHeld, isFalse);
      }

      final mode = _gestures()..gestures.trackpad = true;
      _threeDrag(mode);
      mode.gestures.trackpad = false;
      expect((mode.events.last as DeskDragEvent).phase, DeskDragPhase.up);
      expect(mode.gestures.buttonHeld, isFalse);
    },
  );

  test(
    'trackpad: late touches cannot resume an expired drag without a tick',
    () {
      final g = _gestures()..gestures.trackpad = true;
      _threeDrag(g);
      g.events.clear();
      g.down(1, 100, 100, const Duration(milliseconds: 1400));
      expect((g.events.single as DeskDragEvent).phase, DeskDragPhase.up);
      expect(g.gestures.buttonHeld, isFalse);
    },
  );
  test('trackpad: a drag is not accelerated and buzzes once', () {
    var armed = 0;
    late _Harness g;
    g = _Harness._(
      DeskGestures(
        width: 400,
        height: 200,
        aspect: 2,
        onEvent: (event) => g.events.add(event),
        onArm: () => armed++,
      ),
    );
    g.gestures.trackpad = true;
    _threeDrag(g, lift: false, moveAt: 20);
    expect(g.gestures.cursor.x, closeTo(0.6, 1e-9));
    expect(armed, 1);
  });

  test(
    'trackpad: holding still does not arm a drag or suppress a double click',
    () {
      final g = _gestures()..gestures.trackpad = true;
      _tap(g, 50, 50, 0);
      g.down(1, 50, 50, const Duration(milliseconds: 100));
      g.up(1, 50, 50, const Duration(milliseconds: 400));
      expect(g.events.whereType<DeskTapEvent>().map((e) => e.clicks), [1, 2]);
      expect(g.events.whereType<DeskDragEvent>(), isEmpty);
      expect(g.gestures.buttonHeld, isFalse);

      // 按得快还是双击
      final quick = _gestures()..gestures.trackpad = true;
      _tap(quick, 50, 50, 0);
      _tap(quick, 50, 50, 100);
      expect(quick.events.whereType<DeskTapEvent>().map((e) => e.clicks), [
        1,
        2,
      ]);
    },
  );

  test(
    'trackpad: three fingers drag, and put back within the grace resume',
    () {
      List<DeskDragPhase> phases(_Harness g) => [
        for (final e in g.events.whereType<DeskDragEvent>()) e.phase,
      ];
      void slide(_Harness g, int ms, double dx) {
        for (final id in [1, 2, 3]) {
          g.down(id, 100.0 + id * 40, 100, Duration(milliseconds: ms));
        }
        for (final id in [1, 2, 3]) {
          g.move(
            id,
            100.0 + id * 40 + dx,
            100,
            Duration(milliseconds: ms + 200),
          );
        }
        for (final id in [1, 2, 3]) {
          g.up(id, 100.0 + id * 40 + dx, 100, Duration(milliseconds: ms + 300));
        }
      }

      final g = _gestures()..gestures.trackpad = true;
      slide(g, 0, 30);
      expect(g.events.whereType<DeskTapEvent>(), isEmpty);
      expect(phases(g).first, DeskDragPhase.down);
      expect(phases(g), isNot(contains(DeskDragPhase.up)));
      expect(g.gestures.cursor.x, closeTo(0.575, 1e-9));
      expect(g.gestures.buttonHeld, isTrue);
      slide(g, 800, 30);
      expect(g.gestures.cursor.x, closeTo(0.65, 1e-9));
      g.advance(const Duration(milliseconds: 2200));
      expect(phases(g).where((p) => p != DeskDragPhase.move), [
        DeskDragPhase.down,
        DeskDragPhase.up,
      ]);
      expect(g.gestures.buttonHeld, isFalse);

      // 三指轻点、没滑开就抬起一根：都不认
      final tap = _gestures()..gestures.trackpad = true;
      slide(tap, 0, 0);
      for (final id in [1, 2, 3]) {
        tap.down(id, 100.0 + id * 40, 100, const Duration(seconds: 2));
      }
      tap.up(1, 140, 100, const Duration(milliseconds: 2050));
      tap.move(2, 230, 100, const Duration(milliseconds: 2100));
      tap.move(3, 270, 100, const Duration(milliseconds: 2100));
      tap.up(2, 230, 100, const Duration(milliseconds: 2150));
      tap.up(3, 270, 100, const Duration(milliseconds: 2150));
      expect(tap.events, isEmpty);
      expect(tap.gestures.cursor.x, 0.5);
    },
  );

  test('releaseGrace releases an active drag grace immediately', () {
    final g = _gestures()..gestures.trackpad = true;
    _threeDrag(g);
    expect(g.gestures.buttonHeld, isTrue);
    g.events.clear();
    g.gestures.releaseGrace();
    expect(g.gestures.buttonHeld, isFalse);
    expect(g.events.length, 1);
    expect((g.events.single as DeskDragEvent).phase, DeskDragPhase.up);
  });

  test('onThreeFingerTap fires cleanly in both direct and trackpad modes without Mac events', () {
    for (final trackpad in [false, true]) {
      var taps = 0;
      late _Harness g;
      g = _Harness._(
        DeskGestures(
          width: 400,
          height: 200,
          aspect: 2,
          onEvent: (event) => g.events.add(event),
          onThreeFingerTap: () => taps++,
        )..trackpad = trackpad,
      );

      // 合法三指轻点（位移 <= slop、总时长 < 300ms）
      for (final id in [1, 2, 3]) {
        g.down(id, 100.0 + id * 30, 100, Duration(milliseconds: id * 10));
      }
      for (final id in [1, 2, 3]) {
        g.up(id, 100.0 + id * 30, 100, Duration(milliseconds: 120 + id * 10));
      }
      expect(taps, 1);
      expect(g.events, isEmpty);

      // 超时（>= 300ms）不触发
      for (final id in [1, 2, 3]) {
        g.down(id, 100.0 + id * 30, 100, const Duration(milliseconds: 500));
      }
      for (final id in [1, 2, 3]) {
        g.up(id, 100.0 + id * 30, 100, const Duration(milliseconds: 850));
      }
      expect(taps, 1);

      // 四指轻点不触发
      for (final id in [1, 2, 3, 4]) {
        g.down(id, 80.0 + id * 25, 100, const Duration(milliseconds: 1000));
      }
      for (final id in [1, 2, 3, 4]) {
        g.up(id, 80.0 + id * 25, 100, const Duration(milliseconds: 1100));
      }
      expect(taps, 1);

      // 滑过 slop 不触发
      for (final id in [1, 2, 3]) {
        g.down(id, 100.0 + id * 30, 100, const Duration(milliseconds: 1500));
      }
      for (final id in [1, 2, 3]) {
        g.move(id, 130.0 + id * 30, 100, const Duration(milliseconds: 1560));
      }
      for (final id in [1, 2, 3]) {
        g.up(id, 130.0 + id * 30, 100, const Duration(milliseconds: 1600));
      }
      expect(taps, 1);
    }
  });

  test(
    'trackpad: zoomAtCursor anchors pinch at cursor even in letterbox area',
    () {
      final events = <DeskEvent>[];
      // 200x400 容器配 2:1 画面，fit 在 y=[150, 250]，y=20 处于顶部黑边区域。
      final g = DeskGestures(
        width: 200,
        height: 400,
        aspect: 2,
        onEvent: events.add,
        zoomAtCursor: true,
      )..trackpad = true;
      g.cursor = const DeskPoint(0.25, 0.3);
      final anchorBefore = g.cursorView;

      // 模拟下半屏独立触控板在局部顶部 (y=20) 双指捏合放大并伴随中点漂移。
      g.down(1, 40, 20, Duration.zero);
      g.down(2, 80, 20, Duration.zero);
      g.move(1, 30, 25, const Duration(milliseconds: 20));
      g.move(2, 90, 25, const Duration(milliseconds: 20));
      expect(g.viewport.zoom, 1);
      g.move(1, 10, 30, const Duration(milliseconds: 30));
      g.move(2, 160, 30, const Duration(milliseconds: 30));
      g.up(1, 10, 30, const Duration(milliseconds: 50));
      g.up(2, 160, 30, const Duration(milliseconds: 50));

      expect(g.viewport.zoom, closeTo(2.5, 1e-9));
      expect(events, isEmpty);
      // 远端指针在视图中的落点保持在捏合前的锚点位置（不随触控板手指中点偏移）。
      expect(g.cursorView.dx, closeTo(anchorBefore.dx, 1e-6));
      expect(g.cursorView.dy, closeTo(anchorBefore.dy, 1e-6));
      final under = mapDesktop(
        x: anchorBefore.dx,
        y: anchorBefore.dy,
        fit: g.fit,
        viewport: g.viewport,
      )!;
      expect(under.x, closeTo(0.25, 1e-6));
      expect(under.y, closeTo(0.3, 1e-6));
    },
  );

  test('trackpad: zero or sub-frame dt does not spike pointer gain', () {
    expect(deskPointerGain(3, Duration.zero), 1.0);
    expect(deskPointerGain(3, const Duration(microseconds: -10)), 1.0);

    final g = _gestures()..gestures.trackpad = true;
    g.down(1, 100, 100, Duration.zero);
    // 先慢速对准目标
    g.move(1, 120, 100, const Duration(milliseconds: 400));
    final aimedX = g.gestures.cursor.x;
    expect(aimedX, closeTo(0.55, 1e-9));
    // 紧接着同帧批处理（dt = 0 与 dt = 0.2ms）的 3px 抖动，不能触发 2.5 倍跳变
    g.move(1, 123, 100, const Duration(milliseconds: 400));
    expect(g.gestures.cursor.x - aimedX, closeTo(3 / 400, 1e-9));
    g.move(1, 126, 100, const Duration(milliseconds: 400, microseconds: 200));
    // 6ms 下限 + EMA 平滑后增益接近 1x（远低于旧版 2.5x = 7.5/400）
    expect(g.gestures.cursor.x - aimedX, lessThan(8.5 / 400));
  });

  test(
    'trackpad: lift-off drift after settling rolls cursor back to aimed target',
    () {
      final g = _gestures()..gestures.trackpad = true;
      g.down(1, 100, 100, Duration.zero);
      g.move(1, 140, 100, const Duration(milliseconds: 400));
      final aimed = g.gestures.cursor;
      expect(aimed.x, closeTo(0.6, 1e-9));
      expect(aimed.y, closeTo(0.5, 1e-9));

      // 停稳 60ms 后抬手，抬指最后 30ms 电容屏产生 2 帧指腹滚动偏移
      g.move(1, 142, 103, const Duration(milliseconds: 460));
      g.move(1, 143, 105, const Duration(milliseconds: 475));
      expect(g.gestures.cursor.x, isNot(closeTo(aimed.x, 1e-6)));

      g.up(1, 143, 105, const Duration(milliseconds: 490));
      expect(g.gestures.cursor.x, closeTo(aimed.x, 1e-9));
      expect(g.gestures.cursor.y, closeTo(aimed.y, 1e-9));
      final lastPoint = g.events.last as DeskPointEvent;
      expect(lastPoint.at.x, closeTo(aimed.x, 1e-9));
      expect(lastPoint.at.y, closeTo(aimed.y, 1e-9));

      // 紧接着轻点应精确落在原对准位置
      _tap(g, 200, 120, 600);
      final tap = g.events.last as DeskTapEvent;
      expect(tap.at.x, closeTo(aimed.x, 1e-9));
      expect(tap.at.y, closeTo(aimed.y, 1e-9));
    },
  );

  test('trackpad: sideways peel-off at end of fast swipe rolls back only the peel-off', () {
    final g = _gestures()..gestures.trackpad = true;
    g.down(1, 50, 100, Duration.zero);
    g.move(1, 90, 100, const Duration(milliseconds: 20));
    g.move(1, 130, 100, const Duration(milliseconds: 40));
    final afterSwipe = g.gestures.cursor;
    // 抬手前最后一帧横向剥离抖动 4px（方向与主滑移垂直）
    g.move(1, 130, 104, const Duration(milliseconds: 52));
    g.up(1, 130, 104, const Duration(milliseconds: 60));

    expect(g.gestures.cursor.x, closeTo(afterSwipe.x, 1e-9));
    expect(g.gestures.cursor.y, closeTo(afterSwipe.y, 1e-9));
  });

  test(
    'trackpad: intentional small nudge followed by clean lift is preserved',
    () {
      final g = _gestures()..gestures.trackpad = true;
      g.down(1, 100, 100, Duration.zero);
      g.move(1, 140, 100, const Duration(milliseconds: 400));
      g.move(1, 145, 100, const Duration(milliseconds: 500));
      final nudged = g.gestures.cursor;
      // 停稳超过抬指窗口（>45ms）再干净抬手，不回退
      g.up(1, 145, 100, const Duration(milliseconds: 600));
      expect(g.gestures.cursor.x, closeTo(nudged.x, 1e-9));
      expect(g.gestures.cursor.y, closeTo(nudged.y, 1e-9));
    },
  );

  test(
    'trackpad: continuous fast swipe lifted mid-motion is not rolled back',
    () {
      final g = _gestures()..gestures.trackpad = true;
      g.down(1, 40, 100, Duration.zero);
      g.move(1, 80, 100, const Duration(milliseconds: 20));
      g.move(1, 120, 100, const Duration(milliseconds: 40));
      g.move(1, 126, 100, const Duration(milliseconds: 50));
      final landed = g.gestures.cursor;
      g.up(1, 126, 100, const Duration(milliseconds: 58));
      expect(g.gestures.cursor.x, closeTo(landed.x, 1e-9));
    },
  );

  test('trackpad: steady slow straight drag with 60Hz coalesced frame is not rolled back', () {
    final g = _gestures()..gestures.trackpad = true;
    g.down(1, 100, 100, Duration.zero);
    // 模拟 60Hz 均匀慢拖（每帧 3.33px ≈ 208 px/s），末帧合并掉一帧（33ms / 6.67px）
    var x = 100.0;
    for (var i = 1; i <= 14; i++) {
      x += 3.33;
      g.move(1, x, 100, Duration(milliseconds: i * 16));
    }
    x += 6.67;
    g.move(1, x, 100, const Duration(milliseconds: 14 * 16 + 33));
    final landed = g.gestures.cursor;
    g.up(1, x, 100, const Duration(milliseconds: 14 * 16 + 49));
    expect(g.gestures.cursor.x, closeTo(landed.x, 1e-9));
    expect(g.gestures.cursor.y, closeTo(landed.y, 1e-9));
  });

  test('trackpad: pause boundary preserves pre-pause fine nudge on lift', () {
    final g = _gestures()..gestures.trackpad = true;
    g.down(1, 100, 100, Duration.zero);
    g.move(1, 130, 100, const Duration(milliseconds: 200));
    // 停顿前最后一次有效微调在抬手前 45ms，停顿 40ms 后发生 3px 同向抬指漂移
    g.move(1, 134, 100, const Duration(milliseconds: 245));
    final aimed = g.gestures.cursor;
    g.move(1, 137, 100, const Duration(milliseconds: 285));
    g.up(1, 137, 100, const Duration(milliseconds: 290));
    expect(g.gestures.cursor.x, closeTo(aimed.x, 1e-9));
    expect(g.gestures.cursor.y, closeTo(aimed.y, 1e-9));
  });

  test('trackpad: three-finger drag lift does not jerk cursor on first up', () {
    final g = _gestures()..gestures.trackpad = true;
    _threeDrag(g, lift: false);
    final beforeLift = g.gestures.cursor;
    // 第一根抬起时坐标偏移 6px（模拟抬指漂移），不应把拖动物体甩偏
    g.up(1, 146, 106, const Duration(milliseconds: 250));
    g.up(2, 180, 100, const Duration(milliseconds: 260));
    g.up(3, 220, 100, const Duration(milliseconds: 270));
    expect(g.gestures.cursor.x, closeTo(beforeLift.x, 1e-9));
    expect(g.gestures.cursor.y, closeTo(beforeLift.y, 1e-9));
  });

  test(
    'DeskPointerClock preserves hardware intervals across batched frames',
    () {
      final clock = DeskPointerClock();
      // 三个批处理事件在同一墙钟（500ms）到达，但硬件时间戳相隔 8ms
      final t1 = clock.sample(
        const Duration(milliseconds: 10000),
        const Duration(milliseconds: 500),
      );
      final t2 = clock.sample(
        const Duration(milliseconds: 10008),
        const Duration(milliseconds: 500),
      );
      final t3 = clock.sample(
        const Duration(milliseconds: 10016),
        const Duration(milliseconds: 500),
      );
      expect(t2 - t1, const Duration(milliseconds: 8));
      expect(t3 - t2, const Duration(milliseconds: 8));

      // 无硬件时间戳（如单测构造的 PointerEvent）回退到页面时钟
      final fallback = DeskPointerClock();
      expect(
        fallback.sample(Duration.zero, const Duration(milliseconds: 120)),
        const Duration(milliseconds: 120),
      );
    },
  );

  test(
    'same-frame serial moves of angled two-finger fast scroll stay scroll with full delta',
    () {
      final g = _gestures();
      // 45° 斜放双指，单指先上滑 24pt，同时间戳第二指补齐 24pt。
      g.down(1, 100, 100, Duration.zero);
      g.down(2, 130, 130, Duration.zero);
      const t1 = Duration(milliseconds: 16);
      g.move(1, 100, 76, t1);
      expect(g.viewport.zoom, 1);
      g.move(2, 130, 106, t1);

      expect(g.viewport.zoom, 1);
      final scrolls = g.events.whereType<DeskScrollEvent>().toList();
      expect(scrolls, isNotEmpty);
      expect(
        scrolls.fold<double>(0, (sum, e) => sum + e.dy),
        closeTo(-24, 1e-9),
      );
      expect(
        scrolls.fold<double>(0, (sum, e) => sum + e.dx),
        closeTo(0, 1e-9),
      );
    },
  );

  test(
    'co-directional unequal-speed two-finger scroll vetoes zoom even when |Δspan| > pan',
    () {
      final g = _gestures();
      g.down(1, 100, 100, Duration.zero);
      g.down(2, 115, 130, Duration.zero);
      // 食指快（-40pt）、中指慢（-8pt），同向滚动且 |Δspan| (~30.25) > pan (24)。
      for (var i = 1; i <= 8; i++) {
        final t = Duration(milliseconds: 10 * i);
        g.move(1, 100, 100 - 5.0 * i, t);
        g.move(2, 115, 130 - 1.0 * i, t);
      }

      expect(g.viewport.zoom, 1);
      final scrolls = g.events.whereType<DeskScrollEvent>().toList();
      expect(scrolls, isNotEmpty);
      expect(
        scrolls.fold<double>(0, (sum, e) => sum + e.dy),
        closeTo(-24, 1e-9),
      );
    },
  );

  test(
    '1.5 pt opposite landing jitter on second finger does not collapse unilateral threshold',
    () {
      final g = _gestures();
      g.down(1, 100, 100, Duration.zero);
      g.down(2, 100, 140, Duration.zero);
      // 首帧第一指上滑 24pt，第二指出现 1.5pt 反向落指抖动：连续权重不塌缩，不误锁缩放。
      const t1 = Duration(milliseconds: 16);
      g.move(1, 100, 76, t1);
      g.move(2, 100, 141.5, t1);
      expect(g.viewport.zoom, 1);
      expect(g.events, isEmpty);

      // 下一帧第二指同向跟上，正常输出全量滚动。
      const t2 = Duration(milliseconds: 32);
      g.move(2, 100, 116, t2);
      expect(g.viewport.zoom, 1);
      final scrolls = g.events.whereType<DeskScrollEvent>().toList();
      expect(scrolls, isNotEmpty);
      expect(
        scrolls.fold<double>(0, (sum, e) => sum + e.dy),
        closeTo(-24, 1e-9),
      );
    },
  );

  test(
    'single-finger anchored pinch reaches zoom smoothly with or without 2 pt skin pull',
    () {
      for (final anchorPull in [0.0, 2.0]) {
        final g = _gestures();
        g.down(1, 150, 100, Duration.zero);
        g.down(2, 230, 100, Duration.zero);

        // 连续匀速拉过 32pt 单指门槛并继续张开，中间 pan 在 10~20pt 区间不被滚动截胡。
        for (var i = 1; i <= 25; i++) {
          final t = Duration(milliseconds: 12 * i);
          final pull = anchorPull * (i / 25.0);
          g.move(1, 150 + pull, 100, t);
          g.move(2, 230 + 2.0 * i, 100, t);
        }

        expect(g.viewport.zoom, greaterThan(1.0));
        expect(g.events.whereType<DeskScrollEvent>(), isEmpty);
      }
    },
  );

  test(
    'diagonal edge-target pinch spread with overall translation locks zoom',
    () {
      final g = _gestures(width: 400, height: 400);
      g.down(1, 180, 300, Duration.zero);
      g.down(2, 220, 300, Duration.zero);

      // d1=(-16,-20), d2=(+16,-20) 线性推进再继续张开：absSpan > pan * 1.25 判缩放。
      for (var i = 1; i <= 10; i++) {
        final t = Duration(milliseconds: 12 * i);
        final k = i / 8.0;
        g.move(1, 180 - 16.0 * k, 300 - 20.0 * k, t);
        g.move(2, 220 + 16.0 * k, 300 - 20.0 * k, t);
      }

      expect(g.viewport.zoom, greaterThan(1.0));
      expect(g.events.whereType<DeskScrollEvent>(), isEmpty);
    },
  );

  test(
    'min-zoom boundary splits co-directional contraction to scroll and symmetric pinch-in to clamped zoom',
    () {
      for (final startZoom in [deskMinZoom, 1.006]) {
        // 6a: 同向微拢 -> 顺畅判 scroll。
        final scrollCase = _gestures();
        scrollCase.viewport.zoom = startZoom;
        scrollCase.down(1, 100, 100, Duration.zero);
        scrollCase.down(2, 180, 100, Duration.zero);
        const t1 = Duration(milliseconds: 20);
        scrollCase.move(1, 109, 114, t1);
        scrollCase.move(2, 171, 114, t1);
        expect(scrollCase.events.whereType<DeskScrollEvent>(), isNotEmpty);
        expect(scrollCase.viewport.zoom, closeTo(startZoom, 1e-9));

        // 6b: 对称反向内捏 -> 锁 zoom 静默夹在 1.0、零滚动事件，不抬手反拉立即可放大。
        final pinchCase = _gestures();
        pinchCase.viewport.zoom = startZoom;
        pinchCase.down(1, 100, 100, Duration.zero);
        pinchCase.down(2, 200, 100, Duration.zero);
        pinchCase.move(1, 128, 111, const Duration(milliseconds: 20));
        pinchCase.move(2, 172, 111, const Duration(milliseconds: 20));
        // 继续内捏触底夹紧在 1.0，重对齐基准消除回拉死区。
        pinchCase.move(1, 134, 111, const Duration(milliseconds: 40));
        pinchCase.move(2, 166, 111, const Duration(milliseconds: 40));
        expect(pinchCase.viewport.zoom, deskMinZoom);
        expect(pinchCase.events.whereType<DeskScrollEvent>(), isEmpty);

        // 不抬手反向外张立即离开 1.0 放大。
        pinchCase.move(1, 120, 111, const Duration(milliseconds: 60));
        pinchCase.move(2, 180, 111, const Duration(milliseconds: 60));
        expect(pinchCase.viewport.zoom, closeTo(60 / 32, 1e-9));
        expect(pinchCase.events.whereType<DeskScrollEvent>(), isEmpty);
      }
    },
  );

  test(
    'lock frame produces zero zoom and pan jump for both zoomAtCursor modes, and letterbox scroll emits point',
    () {
      for (final zoomAtCursor in [false, true]) {
        final events = <DeskEvent>[];
        final g = DeskGestures(
          width: 400,
          height: 200,
          aspect: 2,
          onEvent: events.add,
          zoomAtCursor: zoomAtCursor,
        )..trackpad = zoomAtCursor;
        g.viewport
          ..zoom = 2.0
          ..panX = 0.2
          ..panY = 0.2;
        g.cursor = const DeskPoint(0.45, 0.45);

        g.down(1, 180, 100, Duration.zero);
        g.down(2, 220, 100, Duration.zero);
        // 采样期中点偏移 (+4, +5) 同时双指对称张开 24pt 越过门槛锁定（span_lock = 64）。
        const t1 = Duration(milliseconds: 20);
        g.move(1, 172, 105, t1);
        g.move(2, 236, 105, t1);

        expect(g.viewport.zoom, closeTo(2.0, 1e-9));
        expect(g.viewport.panX, closeTo(0.2, 1e-9));
        expect(g.viewport.panY, closeTo(0.2, 1e-9));
        expect(events, isEmpty);

        // 下一帧继续外张到 span = 96，相对锁定基准 64 平滑放大 1.5 倍（总倍率 3.0）。
        const t2 = Duration(milliseconds: 40);
        g.move(1, 156, 105, t2);
        g.move(2, 252, 105, t2);
        expect(g.viewport.zoom, closeTo(3.0, 1e-9));
      }

      // 一指在画面内、一指在黑边导致中点落在黑边时，起滚仍补发合法 DeskPointEvent。
      final letterbox = _gestures(width: 200, height: 400);
      // 200x400 配 2:1 画面，fit 在 y=[150, 250]；两指中点 y=110 落在上方黑边。
      letterbox.down(1, 100, 160, Duration.zero);
      letterbox.down(2, 100, 60, Duration.zero);
      const t = Duration(milliseconds: 20);
      letterbox.move(1, 100, 180, t);
      letterbox.move(2, 100, 80, t);
      expect(letterbox.events.first, isA<DeskPointEvent>());
      final point = letterbox.events.first as DeskPointEvent;
      expect(point.at.y, closeTo(0.0, 1e-9));
      expect(letterbox.events.whereType<DeskScrollEvent>(), isNotEmpty);
    },
  );

  test(
    'two-finger tap with 4 pt co-directional wobble still triggers right click',
    () {
      final g = _gestures();
      g.down(1, 100, 100, Duration.zero);
      g.down(2, 140, 100, Duration.zero);
      const t1 = Duration(milliseconds: 20);
      g.move(1, 100, 104, t1);
      g.move(2, 140, 104, t1);
      g.up(1, 100, 104, const Duration(milliseconds: 40));
      g.up(2, 140, 104, const Duration(milliseconds: 45));

      expect(g.events.single, isA<DeskRightClickEvent>());
    },
  );

  test(
    'zoomEnabled false (PiP) never zooms, preserves scroll, and ignores in-place pinch',
    () {
      final events = <DeskEvent>[];
      final g = DeskGestures(
        width: 240,
        height: 135,
        aspect: 16 / 9,
        onEvent: events.add,
        zoomAtCursor: true,
        zoomEnabled: false,
      )..trackpad = true;

      // 任意张开伴随 >10pt 平移：恒为 scroll，不缩放。
      g.down(1, 100, 60, Duration.zero);
      g.down(2, 140, 60, Duration.zero);
      const t1 = Duration(milliseconds: 20);
      g.move(1, 70, 75, t1);
      g.move(2, 170, 75, t1);
      g.up(1, 70, 75, const Duration(milliseconds: 40));
      g.up(2, 170, 75, const Duration(milliseconds: 40));
      expect(g.viewport.zoom, deskMinZoom);
      expect(events.whereType<DeskScrollEvent>(), isNotEmpty);

      // 原地对称捏合（多帧每帧各张 10pt，总张开 80pt 但中点不动）：不缩放、不发滚轮。
      events.clear();
      g.down(3, 100, 60, const Duration(milliseconds: 100));
      g.down(4, 140, 60, const Duration(milliseconds: 100));
      for (var i = 1; i <= 4; i++) {
        final t = Duration(milliseconds: 100 + 16 * i);
        g.move(3, 100 - 10.0 * i, 60, t);
        g.move(4, 140 + 10.0 * i, 60, t);
      }
      g.up(3, 60, 60, const Duration(milliseconds: 180));
      g.up(4, 180, 60, const Duration(milliseconds: 180));
      expect(g.viewport.zoom, deskMinZoom);
      expect(events.whereType<DeskScrollEvent>(), isEmpty);
    },
  );

  test(
    'same-timestamp merge and _startFlick gap guard preserve scroll inertia',
    () {
      final g = _gestures();
      g.down(1, 100, 100, Duration.zero);
      g.down(2, 140, 100, Duration.zero);
      // 先锁入滚动并停顿超过 100ms。
      const t1 = Duration(milliseconds: 20);
      g.move(1, 100, 115, t1);
      g.move(2, 140, 115, t1);

      // 超过 100ms 后同时间戳快拨双指并在同一时间戳抬手。
      const t2 = Duration(milliseconds: 180);
      g.move(1, 100, 215, t2);
      g.move(2, 140, 215, t2);
      g.up(1, 100, 215, t2);
      g.up(2, 140, 215, t2);

      expect(g.needsTick, isTrue);
      g.advance(const Duration(milliseconds: 196));
      final inertiaEvents = g.events
          .whereType<DeskScrollEvent>()
          .where((e) => e.inertia)
          .toList();
      expect(inertiaEvents, isNotEmpty);
      expect(inertiaEvents.first.dy, greaterThan(0));
    },
  );

  test(
    '60Hz high-speed angled equal-speed same-frame scroll (45 pt/frame) stays scroll without zoom',
    () {
      final g = _gestures();
      // 45° 斜放双指，单帧位移 45pt（> 32pt 单指门槛），同时间戳先后派发两指。
      g.down(1, 100, 120, Duration.zero);
      g.down(2, 130, 150, Duration.zero);
      const t1 = Duration(milliseconds: 16);
      g.move(1, 100, 75, t1);
      expect(g.viewport.zoom, deskMinZoom);
      expect(g.events, isEmpty);
      g.move(2, 130, 105, t1);

      expect(g.viewport.zoom, deskMinZoom);
      final scrolls = g.events.whereType<DeskScrollEvent>().toList();
      expect(scrolls, isNotEmpty);
      expect(
        scrolls.fold<double>(0, (sum, e) => sum + e.dy),
        closeTo(-45, 1e-9),
      );
      expect(
        scrolls.fold<double>(0, (sum, e) => sum + e.dx),
        closeTo(0, 1e-9),
      );
    },
  );

  test(
    '60Hz high-speed angled unequal-speed same-frame scroll (40 pt / 20 pt) stays scroll without zoom',
    () {
      final g = _gestures();
      // 45° 斜放双指，同帧 finger1 移动 40pt、finger2 同时间戳移动 20pt，半帧不误锁缩放。
      g.down(1, 100, 120, Duration.zero);
      g.down(2, 130, 150, Duration.zero);
      const t1 = Duration(milliseconds: 16);
      g.move(1, 100, 80, t1);
      expect(g.viewport.zoom, deskMinZoom);
      g.move(2, 130, 130, t1);

      expect(g.viewport.zoom, deskMinZoom);
      final scrolls = g.events.whereType<DeskScrollEvent>().toList();
      expect(scrolls, isNotEmpty);
      expect(
        scrolls.fold<double>(0, (sum, e) => sum + e.dy),
        closeTo(-30, 1e-9),
      );
    },
  );

  test(
    'single-finger anchored pinch confirms across two timestamps and zooms smoothly',
    () {
      final g = _gestures();
      g.down(1, 150, 100, Duration.zero);
      g.down(2, 230, 100, Duration.zero);

      // 第 1 帧单指越过 32pt：暂缓锁定，等待同帧另一指事件。
      g.move(2, 266, 100, const Duration(milliseconds: 16));
      expect(g.viewport.zoom, deskMinZoom);
      expect(g.events, isEmpty);

      // 第 2 帧严格更新的时间戳仍为单指缩放：确认锁定（span_lock = 120，零跳变）。
      g.move(2, 270, 100, const Duration(milliseconds: 32));
      expect(g.viewport.zoom, deskMinZoom);
      expect(g.events, isEmpty);

      // 第 3 帧继续拉开：相对锁定基准 120 平滑放大。
      g.move(2, 330, 100, const Duration(milliseconds: 48));
      expect(g.viewport.zoom, closeTo(180 / 120, 1e-9));
      expect(g.events.whereType<DeskScrollEvent>(), isEmpty);
    },
  );
}

void _threeDrag(_Harness g, {bool lift = true, int moveAt = 200}) {
  for (final id in [1, 2, 3]) {
    g.down(id, 100.0 + id * 40, 100, Duration.zero);
  }
  for (final id in [1, 2, 3]) {
    g.move(id, 140.0 + id * 40, 100, Duration(milliseconds: moveAt));
  }
  if (lift) {
    for (final id in [1, 2, 3]) {
      g.up(id, 140.0 + id * 40, 100, const Duration(milliseconds: 300));
    }
  }
}

class _Harness {
  _Harness._(this.gestures);
  final DeskGestures gestures;
  final events = <DeskEvent>[];

  DeskViewport get viewport => gestures.viewport;
  DeskFrame get fit => gestures.fit;
  bool get needsTick => gestures.needsTick;

  void down(int id, double x, double y, Duration time) =>
      gestures.down(id, x, y, time);
  void move(int id, double x, double y, Duration time) =>
      gestures.move(id, x, y, time);
  void up(int id, double x, double y, Duration time) =>
      gestures.up(id, x, y, time);
  void advance(Duration time) => gestures.advance(time);
}

_Harness _gestures({double width = 400, double height = 200}) {
  late _Harness harness;
  harness = _Harness._(
    DeskGestures(
      width: width,
      height: height,
      aspect: 2,
      onEvent: (event) => harness.events.add(event),
    ),
  );
  return harness;
}

void _tap(_Harness g, double x, double y, int ms) {
  final time = Duration(milliseconds: ms);
  g.down(1, x, y, time);
  g.up(1, x, y, time + const Duration(milliseconds: 20));
}
