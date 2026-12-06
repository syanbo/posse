import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/terminal/terminal_scrollbar.dart';
import 'package:posse_mobile/ui/theme.dart';

void main() {
  group('computeScrollbarThumb', () {
    test('备用屏幕无限边界或无回滚历史时返回 null', () {
      expect(
        computeScrollbarThumb(
          pixels: 0,
          minExtent: double.negativeInfinity,
          maxExtent: double.infinity,
          viewportDimension: 400,
          trackHeight: 380,
        ),
        isNull,
      );
      expect(
        computeScrollbarThumb(
          pixels: 0,
          minExtent: 0,
          maxExtent: 0,
          viewportDimension: 400,
          trackHeight: 380,
        ),
        isNull,
      );
    });

    test('按可视区占总高度算滑块长度，按滚动比例算顶部偏移', () {
      // viewport 200 + scrollback 800 = total 1000 → 滑块占 20% = 80
      final top = computeScrollbarThumb(
        pixels: 0,
        minExtent: 0,
        maxExtent: 800,
        viewportDimension: 200,
        trackHeight: 400,
      )!;
      expect(top.height, closeTo(80, 0.01));
      expect(top.top, closeTo(0, 0.01));
      expect(top.progress, 0.0);
      expect(top.atBottom, isFalse);

      final mid = computeScrollbarThumb(
        pixels: 400,
        minExtent: 0,
        maxExtent: 800,
        viewportDimension: 200,
        trackHeight: 400,
      )!;
      expect(mid.top, closeTo(160, 0.01));
      expect(mid.progress, closeTo(0.5, 0.001));
      expect(mid.atBottom, isFalse);

      final bottom = computeScrollbarThumb(
        pixels: 800,
        minExtent: 0,
        maxExtent: 800,
        viewportDimension: 200,
        trackHeight: 400,
      )!;
      expect(bottom.top, closeTo(320, 0.01));
      expect(bottom.progress, 1.0);
      expect(bottom.atBottom, isTrue);
    });

    test('超长回滚时保持最小滑块高度并可准确反算位置', () {
      final thumb = computeScrollbarThumb(
        pixels: 25000,
        minExtent: 0,
        maxExtent: 100000,
        viewportDimension: 400,
        trackHeight: 400,
        minThumbHeight: 32,
      )!;
      expect(thumb.height, 32);
      expect(thumb.top, closeTo((400 - 32) * 0.25, 0.01));

      final back = scrollbarPixelsForThumbTop(
        thumbTop: thumb.top,
        thumbHeight: thumb.height,
        trackHeight: 400,
        minExtent: 0,
        maxExtent: 100000,
      );
      expect(back, closeTo(25000, 1.0));
    });
  });

  group('TerminalScrollbar Widget', () {
    Widget buildHarness({
      required ScrollController controller,
      required int itemCount,
      ValueNotifier<int>? metrics,
      bool Function()? isDisabled,
    }) {
      return MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: Scaffold(
          body: SizedBox(
            width: 320,
            height: 400,
            child: Stack(
              children: [
                Positioned.fill(
                  child: ListView.builder(
                    controller: controller,
                    itemCount: itemCount,
                    itemExtent: 40,
                    itemBuilder: (_, i) => Text('line $i'),
                  ),
                ),
                Positioned(
                  top: 0,
                  right: 0,
                  height: 400,
                  child: TerminalScrollbar(
                    controller: controller,
                    metricsListenable: metrics,
                    color: Colors.white,
                    isDisabled: isDisabled,
                  ),
                ),
              ],
            ),
          ),
        ),
      );
    }

    double currentOpacity(WidgetTester tester) => tester
        .widget<AnimatedOpacity>(
          find.descendant(
            of: find.byType(TerminalScrollbar),
            matching: find.byType(AnimatedOpacity),
          ),
        )
        .opacity;

    testWidgets('贴底静止隐藏，向上滚动显现，停在历史中保留轻度可见，回底后淡出', (tester) async {
      final scroll = ScrollController(initialScrollOffset: 3600);
      addTearDown(scroll.dispose);
      await tester.pumpWidget(buildHarness(controller: scroll, itemCount: 100));
      await tester.pump();

      // 初始贴底时完全隐藏
      expect(currentOpacity(tester), 0.0);

      // 向上滚动离开底部后立即显现
      scroll.jumpTo(1200);
      await tester.pump();
      expect(currentOpacity(tester), greaterThan(0.8));

      // 停手超过 1.2 秒仍在历史中，保持轻度可见方便继续判断位置
      await tester.pump(const Duration(milliseconds: 1300));
      expect(currentOpacity(tester), closeTo(0.45, 0.01));

      // 回到最底部后先短暂显示，再淡出隐藏
      scroll.jumpTo(scroll.position.maxScrollExtent);
      await tester.pump();
      expect(currentOpacity(tester), greaterThan(0.8));
      await tester.pump(const Duration(milliseconds: 1300));
      expect(currentOpacity(tester), 0.0);
    });

    testWidgets('按住右侧滚动条拖动可直接拉到顶部与底部', (tester) async {
      final scroll = ScrollController(initialScrollOffset: 3600);
      addTearDown(scroll.dispose);
      await tester.pumpWidget(buildHarness(controller: scroll, itemCount: 100));
      await tester.pump();

      // 先滚离底部激活滚动条
      scroll.jumpTo(2000);
      await tester.pump();

      final bar = find.byKey(const Key('terminal-scrollbar'));
      final rect = tester.getRect(bar);
      final gesture = await tester.startGesture(
        Offset(rect.center.dx, rect.top + rect.height * 0.5),
      );
      await tester.pump();
      // 拖到最顶
      await gesture.moveTo(Offset(rect.center.dx, rect.top + 6));
      await tester.pump();
      expect(scroll.position.pixels, closeTo(0, 1.0));

      // 拖到最底
      await gesture.moveTo(Offset(rect.center.dx, rect.bottom - 6));
      await tester.pump();
      expect(
        scroll.position.pixels,
        closeTo(scroll.position.maxScrollExtent, 1.0),
      );
      await gesture.up();
      await tester.pump(const Duration(milliseconds: 1300));
      expect(currentOpacity(tester), 0.0);
    });

    testWidgets('选区禁用态或无回滚历史时隐藏滚动条', (tester) async {
      final scroll = ScrollController(initialScrollOffset: 1000);
      final metrics = ValueNotifier<int>(0);
      var disabled = false;
      addTearDown(() {
        scroll.dispose();
        metrics.dispose();
      });

      await tester.pumpWidget(
        buildHarness(
          controller: scroll,
          itemCount: 100,
          metrics: metrics,
          isDisabled: () => disabled,
        ),
      );
      await tester.pump();
      expect(currentOpacity(tester), greaterThan(0.0));

      disabled = true;
      metrics.value++;
      await tester.pump();
      expect(currentOpacity(tester), 0.0);

      // 无回滚历史时隐藏（独立短内容列表）
      final shortScroll = ScrollController();
      addTearDown(shortScroll.dispose);
      await tester.pumpWidget(
        KeyedSubtree(
          key: const Key('short-harness'),
          child: buildHarness(controller: shortScroll, itemCount: 3),
        ),
      );
      await tester.pump();
      expect(currentOpacity(tester), 0.0);
    });
  });
}
