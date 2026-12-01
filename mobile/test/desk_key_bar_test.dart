import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/desk/key_bar.dart';
import 'package:posse_mobile/desk/mods.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/ui/theme.dart';

void main() {
  testWidgets('a narrow key bar fades the cut-off end until it is scrolled', (
    tester,
  ) async {
    await _pump(tester, 320);
    await tester.pump();
    expect(find.byKey(const Key('desk-key-fade')), findsOneWidget);

    await tester.drag(find.byType(ListView), const Offset(-800, 0));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('desk-key-fade')), findsNothing);
  });

  testWidgets('a wide key bar shows every key without a fade', (tester) async {
    addTearDown(tester.view.reset);
    tester.view.physicalSize = const Size(900, 600);
    tester.view.devicePixelRatio = 1;
    for (final locale in const [Locale('zh'), Locale('en')]) {
      await tester.pumpWidget(const SizedBox.shrink());
      await _pump(tester, 900, locale: locale);
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('desk-key-fade')), findsNothing);
      expect(find.text('⌃'), findsOneWidget);
      expect(find.byKey(const Key('desk-key-switchApp')), findsOneWidget);
      expect(find.byKey(const Key('desk-key-spotlight')), findsOneWidget);
      expect(find.byKey(const Key('desk-key-appWindows')), findsOneWidget);
    }
  });

  test('a tap arms the next key, another tap lets go', () {
    final mods = DeskMods();
    expect(mods.mode(DeskMod.command), DeskModMode.off);
    mods.tap(DeskMod.command);
    expect(mods.mode(DeskMod.command), DeskModMode.once);
    expect(mods.any, isTrue);
    mods.tap(DeskMod.command);
    expect(mods.mode(DeskMod.command), DeskModMode.off);
    expect(mods.any, isFalse);
  });

  test('a lock stays through consume, a one-shot does not', () {
    final mods = DeskMods();
    mods.tap(DeskMod.shift);
    mods.lock(DeskMod.command);
    mods.tap(DeskMod.command);
    expect(mods.mode(DeskMod.command), DeskModMode.off);

    mods.lock(DeskMod.command);
    mods.lock(DeskMod.option);
    expect(mods.consume(), {DeskMod.command, DeskMod.shift, DeskMod.option});
    expect(mods.mode(DeskMod.shift), DeskModMode.off);
    expect(mods.mode(DeskMod.command), DeskModMode.locked);
    expect(mods.mode(DeskMod.option), DeskModMode.locked);
    expect(mods.consume(), {DeskMod.command, DeskMod.option});
  });

  test('chords use the command shift option control order', () {
    expect(
      deskChord({DeskMod.control, DeskMod.command, DeskMod.option}, 'C'),
      '⌘⌥⌃C',
    );
    expect(deskChord({DeskMod.shift}, 'Tab'), '⇧Tab');
    expect(deskChord({}, 'Esc'), 'Esc');
  });
}

Future<void> _pump(WidgetTester tester, double width, {Locale? locale}) {
  return tester.pumpWidget(
    MaterialApp(
      locale: locale,
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      theme: posseTheme(Brightness.dark),
      home: Scaffold(
        body: Align(
          alignment: Alignment.bottomCenter,
          child: SizedBox(
            width: width,
            child: DeskKeyBar(
              mods: DeskMods(),
              keyboardUp: false,
              onKeyboard: () {},
              onKey: (_) {},
              onModTap: (_) {},
              onModLock: (_) {},
            ),
          ),
        ),
      ),
    ),
  );
}
