import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/pair/scan.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/workspace/workspace.dart';

void main() {
  test('a pairing url or raw code connects once; other codes do not', () {
    final code = _pairCode();
    final url = 'posse://pair?code=$code';
    expect(_run(url), [url]);
    expect(_run('  $url  '), [url]);
    expect(_run(code), [code]);

    expect(_run('https://example.com'), isEmpty);
    expect(_run('not a pairing code'), isEmpty);
    expect(_run(''), isEmpty);

    final watched = _watch();
    watched.onCode('https://example.com?code=nope');
    watched.onCode('posse://pair?code=$code');
    watched.onCode('posse://pair?code=$code');
    watched.onCode(_pairCode(token: 'other'));
    expect(watched.connected, ['posse://pair?code=$code']);
    expect(watched.stops, 1);
  });

  testWidgets(
    'adding a computer keeps its failure after the model clears error',
    (tester) async {
      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
      );
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          locale: const Locale('en'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: PairScreen(model: model, adding: true, manual: true),
        ),
      );
      final l = AppLocalizations.of(tester.element(find.byType(PairScreen)));
      await tester.enterText(find.byType(TextField), 'not a pairing code');
      await tester.scrollUntilVisible(
        find.text(l.pairConnect),
        200,
        scrollable: find.byType(Scrollable).first,
      );
      await tester.tap(find.text(l.pairConnect));
      await tester.pumpAndSettle();
      expect(find.text(l.errorBadPairingCode), findsOneWidget);

      // 已连着的那台电脑定时刷新成功，清掉共用的 error
      model.error = null;
      // ignore: invalid_use_of_protected_member
      model.notifyListeners();
      await tester.pumpAndSettle();
      expect(find.text(l.errorBadPairingCode), findsOneWidget);
    },
  );
}

List<String> _run(String raw) {
  final watched = _watch();
  watched.onCode(raw);
  expect(watched.stops, watched.connected.isEmpty ? 0 : 1);
  return watched.connected;
}

_Watch _watch() => _Watch();

class _Watch {
  _Watch() {
    session = ScanSession(stop: () => stops++, connect: connected.add);
  }

  late final ScanSession session;
  final connected = <String>[];
  var stops = 0;

  void onCode(String raw) => session.onCode(raw);
}

String _pairCode({String token = 'tok'}) {
  final payload = {
    'v': 2,
    'endpoint': 'ws://127.0.0.1:6788',
    'endpoints': ['ws://127.0.0.1:6788'],
    'deviceToken': token,
    'publicKeyB64': 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=',
    'pairedDeviceId': 'dev',
    'scope': 'mobile',
  };
  return base64Url.encode(utf8.encode(jsonEncode(payload))).replaceAll('=', '');
}
