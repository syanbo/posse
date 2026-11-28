import 'package:flutter/material.dart';
import 'package:flutter_svg/flutter_svg.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/ui/reicon.dart';
import 'package:posse_mobile/ui/theme.dart';

void main() {
  testWidgets('ReiconView keeps target size inside min-size prefixIcon slot', (
    tester,
  ) async {
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        home: const Scaffold(
          body: TextField(
            decoration: InputDecoration(
              prefixIcon: ReiconView(Reicons.search, size: Ic.medium),
            ),
          ),
        ),
      ),
    );
    final svgSize = tester.getSize(find.byType(SvgPicture));
    expect(svgSize, const Size(Ic.medium, Ic.medium));
  });

  testWidgets('ReiconView preserves IconTheme opacity, disabled color, and IconButton hit area', (
    tester,
  ) async {
    var tapped = 0;
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        home: Scaffold(
          body: Column(
            children: [
              const IconTheme(
                data: IconThemeData(color: Color(0xFF102030), opacity: 0.25),
                child: ReiconView(Reicons.info, size: Ic.small),
              ),
              FilledButton.icon(
                onPressed: null,
                icon: const ReiconView(Reicons.add),
                label: const Text('disabled'),
              ),
              IconButton(
                key: const Key('reicon-btn'),
                onPressed: () => tapped++,
                icon: const ReiconView(Reicons.settings),
              ),
            ],
          ),
        ),
      ),
    );

    final svgs = tester.widgetList<SvgPicture>(find.byType(SvgPicture)).toList();
    // 第一个继承 IconTheme.opacity = 0.25
    expect(
      (svgs[0].bytesLoader as SvgStringLoader).theme?.currentColor.a,
      closeTo(0.25, 0.01),
    );
    // 第二个继承禁用 FilledButton 的 disabledForegroundColor (c.faint)
    expect(
      (svgs[1].bytesLoader as SvgStringLoader).theme?.currentColor,
      PosseColors.light.faint,
    );

    // 点击 IconButton 外缘（不在 SVG 内部）仍应命中按钮热区
    final btnRect = tester.getRect(find.byKey(const Key('reicon-btn')));
    await tester.tapAt(btnRect.topLeft + const Offset(2, 2));
    expect(tapped, 1);
  });

  testWidgets('upgraded 24x24 rounded Reicons and 3-tier Wi-Fi signals render cleanly', (
    tester,
  ) async {
    const upgraded = [
      Reicons.archive,
      Reicons.atSign,
      Reicons.bolt,
      Reicons.camera,
      Reicons.chevronDown,
      Reicons.chevronExpandY,
      Reicons.chevronLeft,
      Reicons.chevronRight,
      Reicons.chevronUp,
      Reicons.close,
      Reicons.computer,
      Reicons.extension,
      Reicons.eye,
      Reicons.history,
      Reicons.list,
      Reicons.pointer,
      Reicons.refresh,
      Reicons.sparkle,
      Reicons.systemUpdate,
      Reicons.signalFull,
      Reicons.signalMedium,
      Reicons.signalWeak,
      Reicons.signalNone,
    ];
    for (final icon in upgraded) {
      expect(icon.svg, contains('viewBox="0 0 24 24"'));
      expect(icon.svg, isNot(contains('<mask')));
      expect(icon.svg, isNot(contains('clip-path')));
      expect(icon.svg, isNot(contains('translate(3')));
    }
    for (final signal in [
      Reicons.signalFull,
      Reicons.signalMedium,
      Reicons.signalWeak,
      Reicons.signalNone,
    ]) {
      // 状态行三格信号用 2px SVG 线宽对齐 ContextMeter 1.35pt 圆环
      expect(signal.svg, contains('stroke-width="2"'));
    }
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: Scaffold(
          body: Wrap(
            children: [
              for (final icon in upgraded) ReiconView(icon, size: Ic.small),
            ],
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byType(SvgPicture), findsNWidgets(upgraded.length));
  });

  testWidgets('posseTheme replaces AppBar back and close icons with Reicons', (
    tester,
  ) async {
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: Builder(
          builder: (context) => Scaffold(
            body: Column(
              children: [
                TextButton(
                  onPressed: () => Navigator.of(context).push(
                    MaterialPageRoute<void>(
                      builder: (_) => Scaffold(appBar: AppBar()),
                    ),
                  ),
                  child: const Text('push'),
                ),
                TextButton(
                  onPressed: () => Navigator.of(context).push(
                    MaterialPageRoute<void>(
                      fullscreenDialog: true,
                      builder: (_) => Scaffold(appBar: AppBar()),
                    ),
                  ),
                  child: const Text('modal'),
                ),
              ],
            ),
          ),
        ),
      ),
    );

    await tester.tap(find.text('push'));
    await tester.pumpAndSettle();
    expect(
      find.byWidgetPredicate(
        (w) => w is ReiconView && w.icon == Reicons.chevronLeft,
      ),
      findsOneWidget,
    );
    await tester.tap(find.byType(BackButton));
    await tester.pumpAndSettle();

    await tester.tap(find.text('modal'));
    await tester.pumpAndSettle();
    expect(
      find.byWidgetPredicate(
        (w) => w is ReiconView && w.icon == Reicons.close,
      ),
      findsOneWidget,
    );
    await tester.tap(find.byType(CloseButton));
    await tester.pumpAndSettle();

    // RTL 环境下自动返回键切换为向右箭头
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        builder: (_, child) =>
            Directionality(textDirection: TextDirection.rtl, child: child!),
        home: Builder(
          builder: (context) => Scaffold(
            body: TextButton(
              onPressed: () => Navigator.of(context).push(
                MaterialPageRoute<void>(
                  builder: (_) => Scaffold(appBar: AppBar()),
                ),
              ),
              child: const Text('push-rtl'),
            ),
          ),
        ),
      ),
    );
    await tester.tap(find.text('push-rtl'));
    await tester.pumpAndSettle();
    expect(
      find.byWidgetPredicate(
        (w) => w is ReiconView && w.icon == Reicons.chevronRight,
      ),
      findsOneWidget,
    );
  });
}
