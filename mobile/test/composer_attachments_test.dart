import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:image_picker/image_picker.dart' show XFile;
import 'package:posse_mobile/chat/composer_attachments.dart';
import 'package:posse_mobile/chat/image_upload.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/ui/theme.dart';

final _png = base64Decode(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=',
);

void main() {
  test('composeTerminalDraftText joins empty, single-line, and multi-line drafts', () {
    final items = [
      ComposerAttachment(name: 'a.png', remotePath: '/Users/me/.posse/t/a1b2/a.png', isImage: true),
      ComposerAttachment(name: 'report (1).pdf', remotePath: '/Users/me/.posse/t/c3d4/report (1).pdf'),
    ];
    expect(
      composeTerminalDraftText('', items, singleLine: false),
      r'/Users/me/.posse/t/a1b2/a.png /Users/me/.posse/t/c3d4/report\ \(1\).pdf',
    );
    expect(
      composeTerminalDraftText('cat', items, singleLine: false),
      r'cat /Users/me/.posse/t/a1b2/a.png /Users/me/.posse/t/c3d4/report\ \(1\).pdf',
    );
    expect(
      composeTerminalDraftText('line1\nline2', items, singleLine: false),
      'line1\nline2\n/Users/me/.posse/t/a1b2/a.png\n'
      r'/Users/me/.posse/t/c3d4/report\ \(1\).pdf',
    );
    expect(
      composeTerminalDraftText('  diff  ', items, singleLine: true),
      r'diff /Users/me/.posse/t/a1b2/a.png /Users/me/.posse/t/c3d4/report\ \(1\).pdf',
    );
  });

  test('ComposerAttachment formats size and displayName fallbacks', () {
    final zh = lookupAppLocalizations(const Locale('zh'));
    final byName = ComposerAttachment(name: 'crash.log', sizeBytes: 512);
    expect(byName.displayName(zh), 'crash.log');
    expect(byName.formattedSize, '512 B');

    final byPath = ComposerAttachment(
      name: '',
      remotePath: '/Users/me/.posse/t/a3f2c1.png',
      sizeBytes: 2048,
      isImage: true,
    );
    expect(byPath.displayName(zh), 'a3f2c1.png');
    expect(byPath.formattedSize, '2 KB');

    final unnamed = ComposerAttachment(
      name: '',
      bytes: Uint8List.fromList(_png),
      sizeBytes: 3 * 1024 * 1024,
      isImage: true,
    );
    expect(unnamed.displayName(zh), '图片');
    expect(unnamed.formattedSize, '3.0 MB');
  });

  testWidgets('ComposerAttachmentTray renders image and file tiles and fires callbacks', (
    tester,
  ) async {
    int? tapped;
    int? removed;
    final items = [
      ComposerAttachment(
        name: 'shot.png',
        bytes: Uint8List.fromList(_png),
        sizeBytes: 420,
        isImage: true,
      ),
      ComposerAttachment(
        name: 'spec.pdf',
        remotePath: '/Users/me/.posse/t/a1b2/spec.pdf',
        sizeBytes: 2400000,
      ),
    ];

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: ComposerAttachmentTray(
            attachments: items,
            enabled: true,
            onTap: (i) => tapped = i,
            onRemove: (i) => removed = i,
          ),
        ),
      ),
    );

    expect(find.byKey(const Key('composer-attachment-0')), findsOneWidget);
    expect(find.byKey(const Key('composer-attachment-1')), findsOneWidget);
    expect(find.text('spec.pdf'), findsOneWidget);
    expect(find.text('#1'), findsOneWidget);

    await tester.tap(find.byKey(const Key('composer-attachment-1')));
    expect(tapped, 1);

    await tester.tap(find.byKey(const Key('composer-attachment-remove-0')));
    expect(removed, 0);
  });

  test('antigravityImageKeys escapes non-image paths with spaces and parens', () {
    final keys = antigravityImageKeys(
      'check',
      [
        '/Users/me/.posse/t/a1b2/shot 1.png',
        '/Users/me/.posse/t/c3d4/report (2).pdf',
      ],
      imageOnlyCaption: '2 attachments',
    );
    expect(keys, isNotNull);
    final decoded = [for (final k in keys!) utf8.decode(k)];
    expect(decoded.first, contains(r'/Users/me/.posse/t/a1b2/shot\ 1.png'));
    expect(decoded.last, contains(r'/Users/me/.posse/t/c3d4/report\ \(2\).pdf'));
  });

  test('readImagePreviewBytes respects remainingBudget and maxBytes', () async {
    final img = XFile.fromData(Uint8List.fromList(_png), path: 'big.png');
    expect(await readImagePreviewBytes(img, remainingBudget: 0), isNull);
    expect(
      await readImagePreviewBytes(img, remainingBudget: _png.length - 1),
      isNull,
    );
    expect(
      await readImagePreviewBytes(img, remainingBudget: _png.length),
      isNotNull,
    );
    final pdf = XFile.fromData(Uint8List.fromList([1, 2, 3]), path: 'a.pdf');
    expect(await readImagePreviewBytes(pdf), isNull);
  });

  testWidgets('ComposerAttachmentTray keeps stable refNumber and handles large text scale without overflow', (
    tester,
  ) async {
    final items = [
      ComposerAttachment(
        name: 'spec.pdf',
        remotePath: '/Users/me/.posse/t/a1b2/spec.pdf',
        sizeBytes: 2400000,
        refNumber: 3,
      ),
      ComposerAttachment(
        name: 'broken.png',
        bytes: Uint8List.fromList([1, 2, 3, 4]),
        isImage: true,
        refNumber: 4,
      ),
    ];

    await tester.pumpWidget(
      MediaQuery(
        data: const MediaQueryData(textScaler: TextScaler.linear(1.6)),
        child: MaterialApp(
          theme: posseTheme(Brightness.light),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: ComposerAttachmentTray(
              attachments: items,
              enabled: true,
              onRemove: (_) {},
            ),
          ),
        ),
      ),
    );
    await tester.pump();
    expect(tester.takeException(), isNull);
    expect(find.text('#3'), findsOneWidget);
    expect(find.text('#4'), findsOneWidget);
  });
}
