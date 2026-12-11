import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/winkfold.dart';

void main() {
  test('Winkfold catalog has 118 items across 6 packs and validates refs', () {
    expect(Winkfold.all.length, 118);
    for (final pack in WinkfoldPack.values) {
      expect(Winkfold.inPack(pack), isNotEmpty);
    }
    final seen = <String>{};
    for (final it in Winkfold.all) {
      expect(seen.add(it.id), isTrue);
      expect(Winkfold.validRef(it.ref), isTrue);
      expect(Winkfold.parseRef(it.ref)?.id, it.id);
    }
    for (final bad in [
      '',
      'wf:',
      'wf:../escape',
      'blocks/cheeky-bleb',
      'wf:unknown/x',
      'wf:blocks/nonexistent',
    ]) {
      expect(Winkfold.validRef(bad), isFalse);
    }
  });

  test('Winkfold deterministic defaults match Go vectors exactly', () {
    expect(
      Winkfold.defaultFor(WinkfoldPack.defaultBot, 'bot_alpha').ref,
      'wf:blocks/ecstatic-pop',
    );
    expect(
      Winkfold.defaultFor(WinkfoldPack.defaultPerson, 'fp_demo_user_1').ref,
      'wf:profiles/temple-comb',
    );
    expect(
      Winkfold.defaultFor(WinkfoldPack.defaultHost, 'host_mac_studio').ref,
      'wf:stamps/processing',
    );
    expect(
      Winkfold.defaultFor(WinkfoldPack.defaultProject, 'proj_posse').ref,
      'wf:doodles/sparkling',
    );
    expect(
      Winkfold.defaultFor(WinkfoldPack.pixels, '').ref,
      'wf:pixels/cat-ears',
    );
    expect(
      Winkfold.defaultFor(WinkfoldPack.bloom, '中文种子').ref,
      'wf:bloom/chuckle',
    );
    expect(
      Winkfold.defaultFor(WinkfoldPack.defaultBot, '  bot_alpha  ').ref,
      'wf:blocks/ecstatic-pop',
    );
  });

  testWidgets('Winkfold picker sheet switches packs and returns selected ref', (
    tester,
  ) async {
    String? picked;
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        locale: const Locale('zh'),
        home: Builder(
          builder: (context) => Scaffold(
            body: TextButton(
              onPressed: () async {
                picked = await showWinkfoldPickerSheet(
                  context,
                  currentRef: 'wf:profiles/tabby-cat',
                  defaultPack: WinkfoldPack.defaultPerson,
                );
              },
              child: const Text('open'),
            ),
          ),
        ),
      ),
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    expect(find.text('选择内置头像'), findsOneWidget);
    await tester.tap(find.text('水彩'));
    await tester.pumpAndSettle();

    final firstBloom = Winkfold.inPack(WinkfoldPack.bloom).first;
    await tester.tap(find.byTooltip(firstBloom.name));
    await tester.pumpAndSettle();

    expect(picked, firstBloom.ref);
  });
}
