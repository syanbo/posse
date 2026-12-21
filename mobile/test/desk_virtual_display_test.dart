import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/desk/display_picker.dart';
import 'package:posse_mobile/desk/displays.dart';
import 'package:posse_mobile/desk/virtual_display.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/ui/theme.dart';

void main() {
  test(
    'computePhoneVirtualDisplaySize preserves aspect ratio with even bounds',
    () {
      final compact = computePhoneVirtualDisplaySize(
        const Size(393, 852),
        density: DeskVirtualDensity.compact,
      );
      final standard = computePhoneVirtualDisplaySize(
        const Size(393, 852),
        density: DeskVirtualDensity.standard,
      );
      final wide = computePhoneVirtualDisplaySize(
        const Size(393, 852),
        density: DeskVirtualDensity.wide,
      );
      expect(compact.width.isEven, isTrue);
      expect(compact.height.isEven, isTrue);
      expect(standard.width, greaterThan(compact.width));
      expect(wide.width, greaterThan(standard.width));
      expect(standard.height, greaterThan(standard.width));

      final landscape = computePhoneVirtualDisplaySize(
        const Size(852, 393),
        density: DeskVirtualDensity.standard,
      );
      expect(landscape.width, greaterThan(landscape.height));
      expect(landscape.width.isEven, isTrue);
      expect(landscape.height.isEven, isTrue);
    },
  );

  test(
    'computePipVirtualDisplaySize maps small 2D PiP to readable macOS size',
    () {
      final tall = computePipVirtualDisplaySize(const Size(180, 260));
      expect(tall.width, greaterThanOrEqualTo(380));
      expect(tall.height, greaterThan(tall.width));
      expect(tall.width.isEven, isTrue);
      expect(tall.height.isEven, isTrue);

      final wide = computePipVirtualDisplaySize(const Size(300, 150));
      expect(wide.width, greaterThan(wide.height));
      expect(wide.height, greaterThanOrEqualTo(380));
    },
  );

  test(
    'DeskVirtualDisplayDebouncer coalesces rapid resizes and deduplicates',
    () async {
      final debouncer = DeskVirtualDisplayDebouncer(
        delay: const Duration(milliseconds: 30),
      );
      final fired = <DeskVirtualDisplaySpec>[];
      const s1 = DeskVirtualDisplaySpec(
        width: 480,
        height: 1040,
        refreshRate: 120,
      );
      const s2 = DeskVirtualDisplaySpec(
        width: 1040,
        height: 480,
        refreshRate: 120,
      );
      debouncer.schedule(s1, fired.add);
      debouncer.schedule(s2, fired.add);
      await Future<void>.delayed(const Duration(milliseconds: 60));
      expect(fired, [s2]);

      // 重复相同规格不再重复派发
      debouncer.schedule(s2, fired.add);
      await Future<void>.delayed(const Duration(milliseconds: 50));
      expect(fired, [s2]);

      // 销毁立即触发
      debouncer.schedule(
        const DeskVirtualDisplaySpec.destroy(),
        fired.add,
        immediate: true,
      );
      expect(fired.last.isDestroy, isTrue);
      debouncer.dispose();
    },
  );

  test('DeskDisplay parses isVirtual and refreshRate', () {
    final parsed = DeskDisplays.parse({
      'type': 'displays',
      'current': 7,
      'displays': [
        {
          'id': 1,
          'name': 'Built-in Retina Display',
          'x': 0,
          'y': 0,
          'w': 1512,
          'h': 982,
          'pw': 3024,
          'ph': 1964,
          'main': true,
          'refreshRate': 120,
        },
        {
          'id': 7,
          'name': 'Posse Virtual Display',
          'x': 1512,
          'y': 0,
          'w': 480,
          'h': 1040,
          'pw': 960,
          'ph': 2080,
          'isVirtual': true,
          'refreshRate': 120,
        },
      ],
    });
    expect(parsed.watchingVirtual, isTrue);
    expect(parsed.virtualDisplay?.id, 7);
    expect(parsed.virtualDisplay?.refreshRate, 120);
  });

  test(
    'AppSettings persists deskVirtualDensity, deskVirtualPrimary and 120fps',
    () {
      final s = AppSettings()
        ..deskFps['k1'] = 120
        ..deskVirtualDensity['k1'] = 'wide'
        ..deskVirtualPrimary['k1'] = true;
      final restored = AppSettings.decode(jsonEncode(s.toJson()));
      expect(restored.deskFps['k1'], 120);
      expect(restored.deskVirtualDensity['k1'], 'wide');
      expect(restored.deskVirtualPrimary['k1'], isTrue);
    },
  );

  testWidgets('pickDeskView exposes virtual display card controls', (
    tester,
  ) async {
    bool? toggled;
    DeskVirtualDensity? density;
    bool? primary;
    var moved = false;

    final displays = DeskDisplays.parse({
      'type': 'displays',
      'current': 1,
      'displays': [
        {
          'id': 1,
          'name': 'Built-in Retina Display',
          'x': 0,
          'y': 0,
          'w': 1512,
          'h': 982,
          'pw': 3024,
          'ph': 1964,
          'main': true,
        },
      ],
    });

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Builder(
          builder: (context) => TextButton(
            onPressed: () => pickDeskView(
              context,
              displays,
              fps: 120,
              fpsChoices: deskFpsChoices,
              onFps: (_) {},
              virtualSupported: true,
              virtualActive: true,
              virtualDensity: DeskVirtualDensity.standard,
              virtualPrimary: false,
              virtualSize: (width: 480, height: 1040),
              virtualFps: 120,
              onToggleVirtual: (v) async => toggled = v,
              onVirtualDensity: (d) async => density = d,
              onVirtualPrimary: (p) async => primary = p,
              onMoveActiveWindow: () async => moved = true,
            ),
            child: const Text('open'),
          ),
        ),
      ),
    );

    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    await tester.ensureVisible(find.byKey(const Key('desk-virtual-switch')));
    expect(find.byKey(const Key('desk-virtual-switch')), findsOneWidget);
    await tester.ensureVisible(
      find.byKey(const Key('desk-virtual-density-wide')),
    );
    await tester.tap(find.byKey(const Key('desk-virtual-density-wide')));
    await tester.pumpAndSettle();
    expect(density, DeskVirtualDensity.wide);

    await tester.ensureVisible(
      find.byKey(const Key('desk-virtual-primary-switch')),
    );
    await tester.tap(find.byKey(const Key('desk-virtual-primary-switch')));
    await tester.pumpAndSettle();
    expect(primary, isTrue);

    await tester.ensureVisible(
      find.byKey(const Key('desk-virtual-move-window')),
    );
    await tester.tap(find.byKey(const Key('desk-virtual-move-window')));
    await tester.pumpAndSettle();
    expect(moved, isTrue);

    await tester.ensureVisible(find.byKey(const Key('desk-virtual-switch')));
    await tester.tap(find.byKey(const Key('desk-virtual-switch')));
    await tester.pumpAndSettle();
    expect(toggled, isFalse);
  });

  testWidgets(
    'pickDeskView puts display map above virtual settings without duplicate chips',
    (tester) async {
      DeskPick? picked;
      final zh = lookupAppLocalizations(const Locale('zh'));
      final displays = DeskDisplays.parse({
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
            'id': 2,
            'name': 'Built-in Retina Display',
            'x': 1920,
            'y': 0,
            'w': 1512,
            'h': 982,
            'pw': 3024,
            'ph': 1964,
            'main': false,
          },
          {
            'id': 9,
            'name': 'Posse Virtual',
            'x': 3432,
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

      expect(deskDisplayName(zh, displays, displays.virtualDisplay!), '手机虚拟屏');

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Builder(
            builder: (context) => TextButton(
              onPressed: () async {
                picked = await pickDeskView(
                  context,
                  displays,
                  virtualSupported: true,
                  virtualActive: true,
                  virtualSize: (width: 456, height: 964),
                  virtualFps: 120,
                  onToggleVirtual: (_) async {},
                );
              },
              child: const Text('open'),
            ),
          ),
        ),
      );

      await tester.tap(find.text('open'));
      await tester.pumpAndSettle();

      // 整块屏幕排布图位于虚拟屏设置卡之上，打开即见无需滚动，且不重复渲染选屏胶囊。
      final mapTop = tester
          .getTopLeft(find.byKey(const Key('desk-display-map-1')))
          .dy;
      final switchTop = tester
          .getTopLeft(find.byKey(const Key('desk-virtual-switch')))
          .dy;
      expect(mapTop, lessThan(switchTop));
      expect(find.byKey(const Key('desk-display-chip-2')), findsNothing);

      await tester.tap(find.byKey(const Key('desk-display-map-2')));
      await tester.pumpAndSettle();
      expect(picked, (window: false, id: 2));
    },
  );

  testWidgets('pickWindowToMoveToVirtual returns chosen window', (
    tester,
  ) async {
    DeskWindow? chosen;
    final list = const [
      DeskWindow(id: 101, app: 'Google Chrome', title: 'Posse Docs'),
      DeskWindow(id: 202, app: 'Feishu', title: '工作台'),
    ];
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Builder(
          builder: (context) => TextButton(
            onPressed: () async {
              chosen = await pickWindowToMoveToVirtual(
                context,
                windows: Future.value(list),
              );
            },
            child: const Text('pick'),
          ),
        ),
      ),
    );

    await tester.tap(find.text('pick'));
    await tester.pumpAndSettle();
    expect(find.text('移入窗口到虚拟屏'), findsOneWidget);
    await tester.tap(find.byKey(const Key('desk-move-window-202')));
    await tester.pumpAndSettle();
    expect(chosen?.id, 202);
    expect(chosen?.app, 'Feishu');
  });
}
