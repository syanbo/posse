import 'dart:convert';
import 'dart:typed_data';
import 'dart:ui';

import 'package:flterm/flterm.dart' show TerminalController, TerminalView;
import 'package:flterm/src/foundation/cell_metrics.dart';
import 'package:flterm/src/foundation/terminal_theme.dart';
import 'package:flterm/src/rendering/kitty_image_cache.dart';
import 'package:flterm/src/rendering/kitty_placeholders.dart';
import 'package:flterm/src/rendering/kitty_placement_cache.dart';
import 'package:flterm/src/rendering/paint_state.dart';
import 'package:flterm/src/widgets/terminal_controller_impl.dart';
import 'package:flutter/material.dart' show MaterialApp, Scaffold;
import 'package:flutter_test/flutter_test.dart';

const _png32x32Base64 =
    'iVBORw0KGgoAAAANSUhEUgAAACAAAAAgCAYAAABzenr0AAAAL0lEQVR4nO3OIQEAAAgDMLKQlrRUgBg3E/Ornr2kEhAQEBAQEBAQEBAQEBAQSAceutxcl706aP8AAAAASUVORK5CYII=';
const _png16x16Base64 =
    'iVBORw0KGgoAAAANSUhEUgAAABAAAAAQCAYAAAAf8/9hAAAAGUlEQVR4nGNQ6nj3nxLMMGrAqAGjBgwXAwCMX5cfvLE+RgAAAABJRU5ErkJggg==';

void main() {
  test('kittyDiacriticIndex resolves boundary and invalid codepoints', () {
    expect(kittyDiacriticIndex(0x0305), 0);
    expect(kittyDiacriticIndex(0x030d), 1);
    expect(kittyDiacriticIndex(0x1d244), 296);
    expect(kittyDiacriticIndex(0x0041), -1);
  });

  test('readKittyPlaceholder and addKittyPlaceholderRun decode and merge runs', () {
    final style = Style(
      foreground: const RgbColor(0x01, 0x02, 0x03),
      underlineColor: const PaletteColor(7),
    );
    // row=0 (0x0305), col=0 (0x0305), high=2 (0x030e)
    final first = readKittyPlaceholder(
      style,
      String.fromCharCodes([kittyPlaceholderCodepoint, 0x0305, 0x0305, 0x030e]),
    );
    expect(first.imageLow24, 0x010203);
    expect(first.placementId, 7);
    expect(first.row, 0);
    expect(first.col, 0);
    expect(first.high, 2);

    // 紧邻下一格省略变音符时应续接前一段
    final cont = readKittyPlaceholder(
      style,
      String.fromCharCodes([kittyPlaceholderCodepoint]),
    );
    // 第三格显式写 col=2 (0x030e) 也应合并进同一段
    final third = readKittyPlaceholder(
      style,
      String.fromCharCodes([kittyPlaceholderCodepoint, 0x0305, 0x030e]),
    );
    // 隔一列开始新段
    final gap = readKittyPlaceholder(
      style,
      String.fromCharCodes([kittyPlaceholderCodepoint, 0x0305, 0x0310]),
    );

    final runs = <KittyPlaceholderRun>[];
    addKittyPlaceholderRun(runs, 4, first);
    addKittyPlaceholderRun(runs, 5, cont);
    addKittyPlaceholderRun(runs, 6, third);
    addKittyPlaceholderRun(runs, 8, gap);

    expect(runs, hasLength(2));
    expect(runs[0].x, 4);
    expect(runs[0].w, 3);
    expect(runs[0].imageId, 0x02010203);
    expect(runs[0].placementId, 7);
    expect(runs[0].row, 0);
    expect(runs[0].col, 0);

    expect(runs[1].x, 8);
    expect(runs[1].w, 1);
    expect(runs[1].col, 3);
  });

  test('lookupVirtualPlacement picks exact id or lowest id for 0', () {
    final map = <int, List<KittyVirtualPlacement>>{
      42: const [
        KittyVirtualPlacement(
          imageId: 42,
          placementId: 9,
          imgWidth: 16,
          imgHeight: 16,
          cols: 2,
          rows: 1,
          z: 0,
        ),
        KittyVirtualPlacement(
          imageId: 42,
          placementId: 3,
          imgWidth: 16,
          imgHeight: 16,
          cols: 2,
          rows: 1,
          z: -1,
        ),
      ],
    };
    expect(lookupVirtualPlacement(map, 42, 9)?.placementId, 9);
    expect(lookupVirtualPlacement(map, 42, 0)?.placementId, 3);
    expect(lookupVirtualPlacement(map, 42, 99), isNull);
  });

  test('resolveKittyPlaceholderRegion computes aspect-fit slices', () {
    // 20x20 正方形图放在 4x2 格（每格 10x20 逻辑像素、dpr=2 -> 20x40 物理像素，总框 80x80，scale=4）
    const vp = KittyVirtualPlacement(
      imageId: 1,
      placementId: 1,
      imgWidth: 20,
      imgHeight: 20,
      cols: 4,
      rows: 2,
      z: 0,
    );
    final run = KittyPlaceholderRun(
      x: 2,
      w: 2,
      imageId: 1,
      placementId: 1,
      row: 1,
      col: 1,
      high: -1,
    );
    final region = resolveKittyPlaceholderRegion(
      run,
      vp,
      cellWidth: 10,
      cellHeight: 20,
      devicePixelRatio: 2,
      viewportRow: 3,
    );
    expect(region, isNotNull);
    expect(region!.src, const Rect.fromLTWH(5, 10, 10, 10));
    expect(region.dst, const Rect.fromLTWH(20, 60, 20, 20));
  });

  test('KittyPlacementCache resolves virtual placements with RowKittyPlaceholders', () {
    final controller = TerminalControllerImpl(scheduleCompressionIdle: (_) {});
    addTearDown(controller.dispose);
    final terminal = controller.terminal;
    terminal.resize(
      cols: 40,
      rows: 12,
      cellWidthPx: 16,
      cellHeightPx: 32,
    );

    // 上传一个虚拟放置（i=42,p=7,c=2,r=1）并在第 2 行放置两个连续占位格
    terminal.write(
      Uint8List.fromList(
        utf8.encode(
          '\x1b_Ga=T,U=1,t=d,f=100,i=42,p=7,c=2,r=1,q=2;$_png32x32Base64\x1b\\',
        ),
      ),
    );

    final state = TerminalPaintState(
      TerminalTheme.dark(),
      const CellMetrics(
        cellWidth: 8,
        cellHeight: 16,
        baseline: 12,
        underlinePosition: 14,
        underlineThickness: 1,
        strikethroughPosition: 8,
        strikethroughThickness: 1,
        overlinePosition: 1,
      ),
    )
      ..cols = 40
      ..rows = 12
      ..devicePixelRatio = 2.0;

    var decodedCount = 0;
    final imageCache = KittyImageCache(
      onImageReady: () {},
      decodeImage: (pixels, w, h, format, cb) {
        decodedCount++;
      },
    );
    addTearDown(imageCache.dispose);

    final placeholders = RowKittyPlaceholders()..resize(12);
    placeholders.setRow(2, [
      KittyPlaceholderRun(
        x: 3,
        w: 2,
        imageId: 42,
        placementId: 7,
        row: 0,
        col: 0,
        high: -1,
      ),
    ]);

    final cache = KittyPlacementCache(state: state, images: imageCache);
    expect(
      cache.sync(terminal, geometryDirty: true, placeholders: placeholders),
      isTrue,
    );
    expect(decodedCount, 1);

    final snaps = cache.snapshots.toList();
    expect(snaps, hasLength(1));
    expect(snaps[0].imageId, 42);
    expect(snaps[0].src, const Rect.fromLTWH(0, 0, 32, 32));
    expect(snaps[0].dst, const Rect.fromLTWH(24, 32, 16, 16));

    // 清空视口占位格（如图片已滚出视口）后，不应再对视口外虚拟图片解码并应回收已缓存纹理。
    placeholders.setRow(2, const []);
    expect(
      cache.sync(terminal, geometryDirty: false, placeholders: placeholders),
      isTrue,
    );
    expect(cache.snapshots, isEmpty);
    expect(imageCache.lookupById(42), isNull);
  });

  test('KittyPlacementCache skips decoding off-screen virtual placements', () {
    final controller = TerminalControllerImpl(scheduleCompressionIdle: (_) {});
    addTearDown(controller.dispose);
    final terminal = controller.terminal;
    terminal.resize(cols: 40, rows: 12, cellWidthPx: 16, cellHeightPx: 32);
    terminal.write(
      Uint8List.fromList(
        utf8.encode(
          '\x1b_Ga=T,U=1,t=d,f=100,i=77,p=1,c=2,r=1,q=2;$_png32x32Base64\x1b\\',
        ),
      ),
    );
    final state = TerminalPaintState(
      TerminalTheme.dark(),
      const CellMetrics(
        cellWidth: 8,
        cellHeight: 16,
        baseline: 12,
        underlinePosition: 14,
        underlineThickness: 1,
        strikethroughPosition: 8,
        strikethroughThickness: 1,
        overlinePosition: 1,
      ),
    )
      ..cols = 40
      ..rows = 12
      ..devicePixelRatio = 2.0;

    var decodedCount = 0;
    final imageCache = KittyImageCache(
      onImageReady: () {},
      decodeImage: (pixels, w, h, format, cb) => decodedCount++,
    );
    addTearDown(imageCache.dispose);

    final emptyPlaceholders = RowKittyPlaceholders()..resize(12);
    final cache = KittyPlacementCache(state: state, images: imageCache);
    cache.sync(terminal, geometryDirty: true, placeholders: emptyPlaceholders);
    expect(decodedCount, 0);
    expect(cache.snapshots, isEmpty);
  });

  testWidgets('TerminalView renders normal and virtual Kitty placeholders', (
    tester,
  ) async {
    final controller = TerminalController();
    addTearDown(controller.dispose);
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(body: TerminalView(controller: controller)),
      ),
    );
    await tester.pump();

    // 同时写入普通放置（OpenCode 风格）与虚拟放置 + U+10EEEE 占位格（含外层 OSC 8 超链接，验证 F-5）
    const seq =
        'OpenCode:\r\n'
        '\x1b_Ga=T,t=d,f=100,i=10,p=1,c=2,r=2,C=1,q=2;$_png16x16Base64\x1b\\\r\n\r\n'
        'Claude:\r\n'
        '\x1b_Ga=T,U=1,t=d,f=100,i=42,p=7,c=2,r=1,q=2;$_png16x16Base64\x1b\\'
        '\x1b]8;;https://example.com/img.png\x1b\\'
        '\x1b[38;5;42;58;5;7m\u{10eeee}\u0305\u0305\u{10eeee}\u0305\u030d\x1b[0m'
        '\x1b]8;;\x1b\\\r\n';
    controller.write(Uint8List.fromList(utf8.encode(seq)));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));

    expect(tester.takeException(), isNull);
  });

  test('PNG header pre-check rejects oversized dimensions before decoding', () {
    final controller = TerminalControllerImpl(scheduleCompressionIdle: (_) {});
    addTearDown(controller.dispose);
    final terminal = controller.terminal;
    // 5000x5000 RGBA = 100 MiB > 64 MiB 上限，应在 IHDR 预检直接拒绝
    final hdr = Uint8List.fromList([
      0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
      0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
      0x00, 0x00, 0x13, 0x88, 0x00, 0x00, 0x13, 0x88,
      0x08, 0x06, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
    ]);
    final b64 = base64Encode(hdr);
    var reply = '';
    terminal.onWritePty = (bytes) => reply += utf8.decode(bytes);
    terminal.write(
      Uint8List.fromList(utf8.encode('\x1b_Gi=88,a=t,t=d,f=100;$b64\x1b\\')),
    );
    expect(reply.contains(';OK'), isFalse);
  });
}
