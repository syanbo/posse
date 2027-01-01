import 'dart:async';
import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_svg/flutter_svg.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/files/files.dart';
import 'package:posse_mobile/files/svg_text.dart';
import 'package:posse_mobile/history/history.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:posse_mobile/ui/loading.dart';
import 'package:posse_mobile/ui/media_pager.dart';
import 'package:posse_mobile/ui/reicon.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';

void main() {
  _treeStatusTests();
  _cacheTests();
  _searchTests();
  _mediaPagerTests();
  _directoryAndAbsoluteTests();
  _svgTextTests();
  test('directories come first and paths join the parent', () {
    final rows = parseDir('lib', [
      {'name': 'main.dart', 'isDirectory': false},
      {'name': 'ui', 'isDirectory': true},
      {'name': 'App.dart', 'isDirectory': false},
      {'name': ''},
      'junk',
    ]);
    expect(rows.map((e) => e.path), [
      'lib/ui',
      'lib/App.dart',
      'lib/main.dart',
    ]);
    expect(rows.first.dir, isTrue);
    expect(
      parseDir('', [
        {'name': 'a', 'isDirectory': false},
      ]).single.path,
      'a',
    );
    expect(parseDir('', null), isEmpty);
    // 符号链接画带箭头的图标；旧电脑不给 isSymlink 时当普通文件
    final links = parseDir('', [
      {'name': 'docs', 'isDirectory': true, 'isSymlink': true},
      {'name': 'a.go', 'isDirectory': false},
    ]);
    expect(links.map((e) => e.link), [true, false]);
  });
}

// 1×1 的 PNG
final _png = base64Decode(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=',
);

class _FilesRpc implements PhoneRpc {
  final previews = <String>[];
  final treeReads = <List<String>>[];
  final marks = <String, String>{};
  final ignored = <String>{};
  bool treeSupported = true;
  bool treeFails = false;
  bool extraFile = false;
  bool gitUnavailable = false;
  bool splitTree = false;
  final dirReads = <String>[];
  final searches = <String>[];
  final stats = <String>[];
  List<String> searchHits = const ['src/main.go', 'notes.md'];
  Completer<Map<String, Object?>>? pendingSearch;
  bool failSearch = false;
  Completer<Map<String, Object?>>? pendingTree;
  Completer<Map<String, Object?>>? pendingDir;

  /// 读 src 时先失败几次。
  var failSrc = 0;

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    if (method == 'files.readDir') {
      dirReads.add(params['relativePath'] as String);
      if (pendingDir case final pending?) {
        pendingDir = null;
        return pending.future;
      }
    }
    switch (method) {
      case 'files.tree':
        final dirs = (params['directories'] as List).cast<String>();
        treeReads.add(dirs);
        if (!treeSupported) throw RpcException('method_not_found', 'old host');
        if (treeFails) throw RpcException('git', 'query failed');
        if (pendingTree case final pending?) {
          pendingTree = null;
          return pending.future;
        }
        final snapshots = <String, Object?>{};
        for (final dir in splitTree ? dirs.take(1) : dirs) {
          try {
            final result = await call('files.readDir', {'relativePath': dir});
            snapshots[dir] = {
              'entries': [
                for (final raw in result['value'] as List)
                  {
                    ...raw as Map,
                    'gitStatus':
                        marks[dir.isEmpty
                            ? raw['name']
                            : '$dir/${raw['name']}'] ??
                        '',
                    'ignored': ignored.contains(
                      dir.isEmpty ? raw['name'] : '$dir/${raw['name']}',
                    ),
                  },
              ],
            };
          } catch (_) {
            snapshots[dir] = {'error': 'read failed'};
          }
        }
        return {
          'directories': snapshots,
          if (gitUnavailable) 'gitError': 'Git status unavailable',
          if (splitTree && dirs.length > 1) 'remaining': dirs.skip(1).toList(),
        };
      case 'files.readDir' when params['relativePath'] == 'src':
        if (failSrc > 0) {
          failSrc--;
          throw RpcException('timeout', 'request timed out');
        }
        return {
          'value': [
            {'name': 'main.go', 'isDirectory': false},
          ],
        };
      case 'files.readDir':
        return {
          'value': [
            {'name': 'notes.md', 'isDirectory': false},
            {'name': 'a.png', 'isDirectory': false},
            {'name': 'b.jpg', 'isDirectory': false},
            {'name': 'src', 'isDirectory': true},
            if (extraFile) {'name': 'new.txt', 'isDirectory': false},
          ],
        };
      case 'files.searchPaths':
        searches.add(params['query'] as String);
        if (pendingSearch case final pending?) {
          pendingSearch = null;
          return pending.future;
        }
        if (failSearch) throw RpcException('timeout', 'search failed');
        return {
          'files': [
            for (final p in searchHits) {'relativePath': p},
          ],
        };
      case 'files.stat':
        stats.add(params['relativePath'] as String);
        throw RpcException('io', 'simulated stop after stat');
      case 'files.readPreview':
        previews.add(params['relativePath'] as String);
        return {'isImage': true, 'content': base64Encode(_png)};
      case 'history.list':
        return {'sessions': const []};
    }
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _Model extends PosseAppModel {
  _Model(this.fake)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  _FilesRpc fake;

  void reconnect(_FilesRpc rpc) {
    fake = rpc;
    notifyListeners();
  }

  @override
  PhoneRpc? get rpc => fake;
}

void _treeStatusTests() {
  for (final brightness in Brightness.values) {
    testWidgets(
      'file tree follows desktop status colors and ignored priority $brightness',
      (tester) async {
        final rpc = _FilesRpc()
          ..marks.addAll({
            'src': 'M',
            'src/main.go': 'A',
            'notes.md': '?',
            'a.png': 'U',
            'b.jpg': 'A',
          })
          ..ignored.add('b.jpg');
        final model = _Model(rpc);
        addTearDown(model.dispose);
        await tester.pumpWidget(
          MaterialApp(
            theme: posseTheme(brightness),
            home: Scaffold(
              body: FilesPane(model: model, worktree: 'w'),
            ),
          ),
        );
        await tester.pumpAndSettle();
        final c = PosseColors.of(tester.element(find.text('notes.md')));
        Color? color(String name) =>
            tester.widget<Text>(find.text(name)).style?.color;
        expect(color('src'), c.sky);
        expect(color('notes.md'), c.gitUntracked);
        expect(color('a.png'), c.gitDanger);
        expect(color('b.jpg'), c.muted);
        final faded = find.ancestor(
          of: find.text('b.jpg'),
          matching: find.byType(Opacity),
        );
        expect(tester.widget<Opacity>(faded.first).opacity, 0.7);
        await tester.tap(find.text('src'));
        await tester.pumpAndSettle();
        expect(color('main.go'), c.sage);
        rpc.marks.clear();
        rpc.ignored.clear();
        rpc.extraFile = true;
        await tester.pump(const Duration(seconds: 3));
        await tester.pumpAndSettle();
        expect(rpc.treeReads.last, ['', 'src']);
        expect(color('main.go'), c.text);
        expect(color('notes.md'), c.text);
        expect(color('src'), c.text);
        expect(find.text('new.txt'), findsOneWidget);
        await tester.pumpWidget(const SizedBox());
      },
    );
  }

  testWidgets(
    'file tree pauses when hidden and keeps colors after failed refresh',
    (tester) async {
      final rpc = _FilesRpc()..marks['notes.md'] = '?';
      final model = _Model(rpc);
      addTearDown(model.dispose);
      Widget app(bool active) => MaterialApp(
        home: Scaffold(
          body: FilesPane(model: model, worktree: 'w', active: active),
        ),
      );
      await tester.pumpWidget(app(true));
      await tester.pumpAndSettle();
      final color = tester.widget<Text>(find.text('notes.md')).style?.color;
      final reads = rpc.treeReads.length;
      await tester.pumpWidget(app(false));
      await tester.pump(const Duration(seconds: 9));
      expect(rpc.treeReads.length, reads);
      rpc.treeFails = true;
      await tester.pumpWidget(app(true));
      await tester.pumpAndSettle();
      expect(rpc.treeReads.length, reads + 1);
      expect(tester.widget<Text>(find.text('notes.md')).style?.color, color);
      expect(find.text('query failed'), findsNothing);
      await tester.pumpWidget(const SizedBox());
    },
  );

  testWidgets(
    'Git failures keep browsing and old colors; split replies finish',
    (tester) async {
      final rpc = _FilesRpc()..marks['notes.md'] = '?';
      final model = _Model(rpc);
      addTearDown(model.dispose);
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: FilesPane(model: model, worktree: 'w'),
          ),
        ),
      );
      await tester.pumpAndSettle();
      final color = tester.widget<Text>(find.text('notes.md')).style?.color;
      rpc
        ..gitUnavailable = true
        ..extraFile = true
        ..marks.clear();
      await tester.pump(const Duration(seconds: 3));
      await tester.pumpAndSettle();
      expect(find.text('new.txt'), findsOneWidget);
      expect(find.text('Git status unavailable'), findsOneWidget);
      expect(tester.widget<Text>(find.text('notes.md')).style?.color, color);
      await tester.tap(find.text('src'));
      await tester.pumpAndSettle();
      expect(find.text('main.go'), findsOneWidget);
      rpc
        ..gitUnavailable = false
        ..splitTree = true
        ..marks['src/main.go'] = 'A';
      await tester.pump(const Duration(seconds: 3));
      await tester.pumpAndSettle();
      expect(rpc.treeReads.sublist(rpc.treeReads.length - 2), [
        ['', 'src'],
        ['src'],
      ]);
      expect(find.text('Git status unavailable'), findsNothing);
      final c = PosseColors.of(tester.element(find.text('main.go')));
      expect(tester.widget<Text>(find.text('main.go')).style?.color, c.sage);
      expect(tester.widget<Text>(find.text('notes.md')).style?.color, c.text);
      await tester.pumpWidget(const SizedBox());
    },
  );

  for (final leave in ['hidden', 'disposed', 'reconnected', 'background']) {
    testWidgets('old host stops pending directory batch when $leave', (
      tester,
    ) async {
      final rpc = _FilesRpc()..treeSupported = false;
      final model = _Model(rpc);
      addTearDown(model.dispose);
      Widget app(bool active) => MaterialApp(
        home: Scaffold(
          body: FilesPane(model: model, worktree: 'w', active: active),
        ),
      );
      await tester.pumpWidget(app(true));
      await tester.pumpAndSettle();
      await tester.tap(find.text('src'));
      await tester.pumpAndSettle();
      final pending = Completer<Map<String, Object?>>();
      rpc.pendingDir = pending;
      final before = rpc.dirReads.length;
      await tester.pump(const Duration(seconds: 3));
      expect(rpc.dirReads.length, before + 1);
      switch (leave) {
        case 'hidden':
          await tester.pumpWidget(app(false));
        case 'disposed':
          await tester.pumpWidget(const SizedBox());
        case 'reconnected':
          model.reconnect(_FilesRpc());
          await tester.pumpAndSettle();
        case 'background':
          tester.binding.handleAppLifecycleStateChanged(
            AppLifecycleState.hidden,
          );
          addTearDown(
            () => tester.binding.handleAppLifecycleStateChanged(
              AppLifecycleState.resumed,
            ),
          );
      }
      pending.complete({'value': <Object>[]});
      await tester.pumpAndSettle();
      expect(rpc.dirReads.length, before + 1);
      await tester.pumpWidget(const SizedBox());
    });
  }

  testWidgets('old hosts keep browsing and reconnect ignores old snapshots', (
    tester,
  ) async {
    final old = _FilesRpc()..treeSupported = false;
    final model = _Model(old);
    addTearDown(model.dispose);
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: FilesPane(model: model, worktree: 'w'),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('notes.md'), findsOneWidget);
    await tester.pump(const Duration(seconds: 3));
    await tester.pumpAndSettle();
    expect(old.treeReads.length, 1);
    final pending = Completer<Map<String, Object?>>();
    final slow = _FilesRpc()..pendingTree = pending;
    model.reconnect(slow);
    await tester.pump();
    final fresh = _FilesRpc()..marks['notes.md'] = 'A';
    model.reconnect(fresh);
    await tester.pumpAndSettle();
    pending.complete({
      'directories': {
        '': {'entries': []},
      },
    });
    await tester.pumpAndSettle();
    final c = PosseColors.of(tester.element(find.text('notes.md')));
    expect(tester.widget<Text>(find.text('notes.md')).style?.color, c.sage);
    await tester.pumpWidget(const SizedBox());
  });
}

void _searchTests() {
  testWidgets('files and history share the 38px PosseSearchField inline', (
    tester,
  ) async {
    final rpc = _FilesRpc();
    final model = _Model(rpc);
    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.dark),
        home: Scaffold(
          body: Column(
            children: [
              Expanded(child: FilesPane(model: model, worktree: 'w')),
              Expanded(child: HistoryScreen(model: model, cwd: '/repo')),
            ],
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();

    final fields = find.byType(PosseSearchField);
    expect(fields, findsNWidgets(2));
    expect(tester.getSize(fields.at(0)).height, 38);
    expect(tester.getSize(fields.at(1)).height, 38);
    expect(
      tester.getRect(fields.at(0)).left,
      tester.getRect(fields.at(1)).left,
    );
    expect(
      tester.getRect(fields.at(0)).right,
      tester.getRect(fields.at(1)).right,
    );

    await tester.enterText(
      find.descendant(of: fields.at(0), matching: find.byType(TextField)),
      'main',
    );
    await tester.pump(const Duration(milliseconds: 250));
    await tester.pumpAndSettle();
    expect(rpc.searches, ['main']);
    expect(find.text('main.go'), findsOneWidget);
    expect(find.text('src'), findsOneWidget);
    expect(find.byType(SliverSection), findsOneWidget);

    await tester.tap(
      find.descendant(
        of: fields.at(0),
        matching: find.byWidgetPredicate(
          (w) => w is ReiconView && w.icon == Reicons.closeCircle,
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('a.png'), findsOneWidget);

    rpc.searchHits = const [];
    await tester.enterText(
      find.descendant(of: fields.at(0), matching: find.byType(TextField)),
      'missing',
    );
    await tester.pump(const Duration(milliseconds: 250));
    await tester.pumpAndSettle();
    expect(
      find.byWidgetPredicate(
        (w) => w is ReiconView && w.icon == Reicons.searchOff,
      ),
      findsOneWidget,
    );

    await tester.pumpWidget(const SizedBox());
  });

  testWidgets(
    'stale search reply during debounce is dropped and failed search offers retry without stale rows',
    (tester) async {
      final rpc = _FilesRpc();
      final model = _Model(rpc);
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: Scaffold(body: FilesPane(model: model, worktree: 'w')),
        ),
      );
      await tester.pumpAndSettle();

      final input = find.byType(TextField);
      final stale = Completer<Map<String, Object?>>();
      rpc.pendingSearch = stale;
      await tester.enterText(input, 'old');
      await tester.pump(const Duration(milliseconds: 250));
      expect(rpc.searches, ['old']);

      // 新输入立即令防抖窗口内的旧请求失效
      rpc.failSearch = true;
      await tester.enterText(input, 'new');
      stale.complete({
        'files': [
          {'relativePath': 'stale-old.go'},
        ],
      });
      await tester.pump();
      expect(find.text('stale-old.go'), findsNothing);

      // 新请求失败时展示可重试错误态，且不保留旧结果
      await tester.pump(const Duration(milliseconds: 250));
      await tester.pumpAndSettle();
      expect(find.text('stale-old.go'), findsNothing);
      expect(find.text('重试'), findsOneWidget);

      rpc.failSearch = false;
      rpc.searchHits = const ['fresh.go'];
      await tester.tap(find.text('重试'));
      await tester.pumpAndSettle();
      expect(find.text('fresh.go'), findsOneWidget);
      await tester.pumpWidget(const SizedBox());
    },
  );

  testWidgets(
    'short screen with keyboard open and narrow 2x text scale keep search single-line without overflow',
    (tester) async {
      final rpc = _FilesRpc()..failSearch = true;
      final model = _Model(rpc);
      tester.view.physicalSize = const Size(320, 568);
      tester.view.devicePixelRatio = 1.0;
      addTearDown(tester.view.reset);

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          builder: (context, child) => MediaQuery(
            data: MediaQuery.of(context).copyWith(
              textScaler: const TextScaler.linear(2.0),
              viewInsets: const EdgeInsets.only(bottom: 300),
            ),
            child: child!,
          ),
          home: Scaffold(
            resizeToAvoidBottomInset: true,
            body: FilesPane(model: model, worktree: 'w'),
          ),
        ),
      );
      await tester.pumpAndSettle();

      final field = tester.widget<TextField>(find.byType(TextField));
      expect(field.maxLines, 1);
      await tester.enterText(
        find.byType(TextField),
        'very_long_search_query_that_must_scroll_horizontally_on_narrow_screen',
      );
      await tester.pump(const Duration(milliseconds: 250));
      await tester.pumpAndSettle();
      expect(find.text('重试'), findsOneWidget);
      expect(tester.takeException(), isNull);

      // 退化尺寸加载器不抛出或产生 NaN
      await tester.pumpWidget(
        const MaterialApp(
          home: Scaffold(body: HexSpinner(size: 0)),
        ),
      );
      await tester.pump();
      expect(tester.takeException(), isNull);
      await tester.pumpWidget(const SizedBox());
    },
  );

  testWidgets(
    'long-press save sheet survives search rows unmounting before confirmation',
    (tester) async {
      final rpc = _FilesRpc()..searchHits = const ['src/main.go'];
      final model = _Model(rpc);
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.dark),
          home: Scaffold(body: FilesPane(model: model, worktree: 'w')),
        ),
      );
      await tester.pumpAndSettle();

      await tester.enterText(find.byType(TextField), 'main');
      await tester.pump(const Duration(milliseconds: 250));
      await tester.pumpAndSettle();
      expect(find.text('main.go'), findsOneWidget);

      // 启动下一次返回空结果的搜索（同一查询，在途期间旧行仍在），长按旧行弹出保存面板，
      // 再让空结果落回卸载旧行，最后点确认保存：必须使用页面级 context 且不抛 deactivated 错。
      final pendingEmpty = Completer<Map<String, Object?>>();
      rpc.pendingSearch = pendingEmpty;
      await tester.testTextInput.receiveAction(TextInputAction.search);
      await tester.pump();
      await tester.longPress(find.text('main.go'));
      await tester.pump(const Duration(milliseconds: 350));
      expect(find.byType(BottomSheet), findsOneWidget);

      pendingEmpty.complete({'files': const []});
      await tester.pump();
      expect(find.text('main.go'), findsNothing);

      // 同一连接下确认保存：即使原结果行已卸载，仍用页面级 context 正常触发 files.stat 且不抛异常
      await tester.tap(
        find
            .descendant(
              of: find.byType(BottomSheet),
              matching: find.byType(RowTile),
            )
            .first,
      );
      await tester.pumpAndSettle();
      expect(rpc.stats, ['src/main.go']);
      expect(tester.takeException(), isNull);
      await tester.pumpWidget(const SizedBox());
    },
  );
}

void _mediaPagerTests() {
  testWidgets('a folder that fails to read says so and reads again on tap', (
    tester,
  ) async {
    final rpc = _FilesRpc()..failSrc = 1;
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: FilesPane(model: _Model(rpc), worktree: 'w'),
        ),
      ),
    );
    await tester.pump();
    await tester.pump();
    await tester.tap(find.text('src'));
    await tester.pump();
    await tester.pump();
    expect(find.text('重试'), findsOneWidget);
    expect(find.text('main.go'), findsNothing);

    await tester.tap(find.text('重试'));
    await tester.pump();
    await tester.pump();
    expect(find.text('重试'), findsNothing);
    expect(find.text('main.go'), findsOneWidget);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('an image opened from the tree swipes to the next image', (
    tester,
  ) async {
    final rpc = _FilesRpc();
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: FilesPane(model: _Model(rpc), worktree: 'w'),
        ),
      ),
    );
    await tester.pump();
    await tester.pump();
    await tester.tap(find.text('a.png'));
    await tester.pumpAndSettle();
    expect(find.byType(ZoomImage), findsOneWidget);
    expect(rpc.previews, ['a.png']);

    await tester.fling(find.byType(ZoomImage), const Offset(-400, 0), 1500);
    await tester.pumpAndSettle();
    expect(rpc.previews, ['a.png', 'b.jpg']);
    expect(find.text('b.jpg'), findsOneWidget, reason: '顶栏标题跟着换');

    // 到头了
    await tester.fling(find.byType(ZoomImage), const Offset(-400, 0), 1500);
    await tester.pumpAndSettle();
    expect(rpc.previews, ['a.png', 'b.jpg']);
    await tester.pumpWidget(const SizedBox());
  });
}

class _DirAndAbsRpc extends _FilesRpc {
  final calls = <(String, Map<String, Object?>)>[];

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    calls.add((method, Map<String, Object?>.from(params)));
    final path =
        (params['absolutePath'] as String?) ??
        (params['relativePath'] as String?) ??
        '';
    switch (method) {
      case 'files.read':
        if (path == 'local/beadsnap-bg-candidates/backgrounds' ||
            path == '/tmp/outside-dir') {
          throw RpcException('not_a_file', 'not_a_file');
        }
        return {'content': 'content of $path', 'truncated': false};
      case 'files.readDir':
        if (path == 'local/beadsnap-bg-candidates/backgrounds') {
          return {
            'value': [
              {'name': 'nested', 'isDirectory': true},
              {'name': 'bg1.png', 'isDirectory': false},
              {'name': 'bg2.png', 'isDirectory': false},
            ],
          };
        }
        if (path == 'local/beadsnap-bg-candidates/backgrounds/nested') {
          return {
            'value': [
              {'name': 'readme.txt', 'isDirectory': false},
            ],
          };
        }
        return {'value': []};
      case 'files.readPreview':
        return {'isImage': true, 'content': base64Encode(_png)};
      default:
        return {};
    }
  }
}

void _directoryAndAbsoluteTests() {
  test('parseDir handles root path without double slashes', () {
    final rows = parseDir('/', [
      {'name': 'tmp', 'isDirectory': true},
      {'name': 'etc', 'isDirectory': true},
    ]);
    expect(rows.map((e) => e.path), ['/etc', '/tmp']);
  });

  testWidgets('FileViewer turns into directory browser on not_a_file and supports media siblings', (
    tester,
  ) async {
    final rpc = _DirAndAbsRpc();
    await tester.pumpWidget(
      MaterialApp(
        home: FileViewer(
          model: _Model(rpc),
          worktree: 'w',
          path: 'local/beadsnap-bg-candidates/backgrounds',
        ),
      ),
    );
    await tester.pumpAndSettle();

    // 不报「这不是文件」，直接列出目录子项且隐藏顶栏保存按钮
    expect(find.text('这不是文件'), findsNothing);
    expect(find.text('nested'), findsOneWidget);
    expect(find.text('bg1.png'), findsOneWidget);
    expect(find.text('bg2.png'), findsOneWidget);
    expect(find.byType(IconButton), findsNothing);

    // 点目录里的图片后可左右滑翻同目录其他图片
    await tester.tap(find.text('bg1.png'));
    await tester.pumpAndSettle();
    expect(find.byType(ZoomImage), findsOneWidget);
    await tester.fling(find.byType(ZoomImage), const Offset(-400, 0), 1500);
    await tester.pumpAndSettle();
    expect(find.text('bg2.png'), findsOneWidget);

    // 返回目录并钻入子目录
    tester.state<NavigatorState>(find.byType(Navigator)).pop();
    await tester.pumpAndSettle();
    await tester.tap(find.text('nested'));
    await tester.pumpAndSettle();
    expect(find.byType(DirectoryViewer), findsOneWidget);
    expect(find.text('readme.txt'), findsOneWidget);
  });

  testWidgets('FileViewer sends absolutePath for files outside workspace', (
    tester,
  ) async {
    final rpc = _DirAndAbsRpc();
    await tester.pumpWidget(
      MaterialApp(
        home: FileViewer(
          model: _Model(rpc),
          worktree: 'w',
          path: '/tmp/outside/report.txt',
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.text('content of /tmp/outside/report.txt'), findsOneWidget);
    final readCall = rpc.calls.firstWhere((c) => c.$1 == 'files.read');
    expect(readCall.$2['absolutePath'], '/tmp/outside/report.txt');
    expect(readCall.$2.containsKey('relativePath'), isFalse);
  });
}

// img.shields.io/badge/build-passing-brightgreen 的原文
const _svgBadge =
    r'''<svg xmlns="http://www.w3.org/2000/svg" width="88" height="20" role="img" aria-label="build: passing"><title>build: passing</title><filter id="blur"><feGaussianBlur stdDeviation="16"/></filter><linearGradient id="s" x2="0" y2="100%"><stop offset="0" stop-color="#bbb" stop-opacity=".1"/><stop offset="1" stop-opacity=".1"/></linearGradient><clipPath id="r"><rect width="88" height="20" rx="3"/></clipPath><g clip-path="url(#r)"><rect width="37" height="20" fill="#555"/><rect x="37" width="51" height="20" fill="#4b0"/><rect width="88" height="20" fill="url(#s)"/></g><g fill="#fff" text-anchor="middle" font-family="Verdana,Geneva,DejaVu Sans,sans-serif" text-rendering="geometricPrecision" font-size="110"><g transform="scale(.1)"><g aria-hidden="true" fill="#010101"><text x="195" y="150" fill-opacity=".8" filter="url(#blur)" textLength="270">build</text><text x="195" y="150" fill-opacity=".3" textLength="270">build</text></g><text x="195" y="140" textLength="270">build</text></g><g transform="scale(.1)"><g aria-hidden="true" fill="#010101"><text x="615" y="150" fill-opacity=".8" filter="url(#blur)" textLength="410">passing</text><text x="615" y="150" fill-opacity=".3" textLength="410">passing</text></g><text x="615" y="140" textLength="410">passing</text></g></g></svg>''';

void _svgTextTests() {
  test('shields badge text is scaled down and blurred shadows dropped', () {
    final out = utf8.decode(fixSvgText(utf8.encode(_svgBadge)));
    expect(out, isNot(contains('scale(')));
    expect(out, isNot(contains('filter="url(#blur)"')));
    expect(
      out,
      contains(
        '<text x="19.5" y="14" textLength="27" font-size="11">build</text>',
      ),
    );
    expect(out, contains('fill-opacity=".3" textLength="27" font-size="11"'));
  });

  test('tspans inside a scaled group are scaled too', () {
    final out = utf8.decode(
      fixSvgText(
        utf8.encode(
          '<svg xmlns="http://www.w3.org/2000/svg"><g font-size="110"><g transform="scale(.1)"><text x="100" y="100">a<tspan x="200" font-size="50">b</tspan><tspan dx="30">c</tspan></text></g></g></svg>',
        ),
      ),
    );
    expect(out, contains('<tspan x="20" font-size="5">b</tspan>'));
    expect(out, contains('<tspan dx="3" font-size="11">c</tspan>'));
  });

  test('svg without text tricks is left alone', () {
    final plain = utf8.encode(
      '<svg xmlns="http://www.w3.org/2000/svg"><g transform="scale(2)"><rect width="1" height="1"/><text>x</text></g></svg>',
    );
    expect(identical(fixSvgText(plain), plain), isTrue);
  });
}

class _TextCacheRpc extends _FilesRpc {
  String textContent = 'v1';
  bool textTruncated = false;
  Completer<Map<String, Object?>>? pendingRead;
  RpcException? readError;
  var readCount = 0;

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    if (method == 'files.read') {
      readCount++;
      if (pendingRead case final pending?) {
        pendingRead = null;
        return pending.future;
      }
      if (readError case final err?) throw err;
      return {'content': textContent, 'truncated': textTruncated};
    }
    return super.call(method, params, timeout: timeout);
  }
}

void _cacheTests() {
  test('FileCache enforces LRU limits and clears by computer', () {
    final cache = FileCache();
    List<FileEntry> entries(String prefix, int count) => [
      for (var i = 0; i < count; i++)
        FileEntry(path: '$prefix/$i', name: '$i', dir: false),
    ];

    // 超出工作区个数上限时淘汰最久未用的条目，命中可续命。
    for (var i = 0; i < FileCache.maxTreeWorktrees + 2; i++) {
      cache.putTree('c1', 'w$i', {'': entries('w$i', 2)}, const {});
      if (i == 0) cache.getTree('c1', 'w0');
    }
    expect(cache.treeCount, FileCache.maxTreeWorktrees);
    expect(cache.getTree('c1', 'w0'), isNull);
    expect(cache.getTree('c1', 'w2'), isNotNull);

    // 文本字节预算淘汰与单文件上限校验。
    final halfLimit = 'a' * (FileCache.maxSingleTextBytes ~/ 2);
    cache.putText(
      'c1',
      'w',
      '1.txt',
      FileTextSnapshot(content: halfLimit, truncated: false, binary: false),
    );
    cache.putText(
      'c1',
      'w',
      '2.txt',
      FileTextSnapshot(content: halfLimit, truncated: false, binary: false),
    );
    cache.putText(
      'c1',
      'w',
      '3.txt',
      FileTextSnapshot(content: halfLimit, truncated: false, binary: false),
    );
    cache.putText(
      'c1',
      'w',
      '4.txt',
      FileTextSnapshot(content: halfLimit, truncated: false, binary: false),
    );
    expect(cache.textBytes, lessThanOrEqualTo(FileCache.maxTextBytes));
    expect(cache.getText('c1', 'w', '1.txt'), isNull);
    expect(cache.getText('c1', 'w', '4.txt'), isNotNull);

    // 超过单文件上限的文本不入缓存。
    cache.putText(
      'c1',
      'w',
      'huge.txt',
      FileTextSnapshot(
        content: 'x' * (FileCache.maxSingleTextBytes ~/ 2 + 1),
        truncated: false,
        binary: false,
      ),
    );
    expect(cache.getText('c1', 'w', 'huge.txt'), isNull);

    // clearComputer 只清指定电脑，不影响另一台电脑。
    cache.putTree('c2', 'w', {'': entries('c2', 1)}, const {});
    cache.putDir('c1', 'w', 'sub', entries('sub', 1));
    cache.putDir('c2', 'w', 'sub', entries('sub', 1));
    cache.putText(
      'c2',
      'w',
      'keep.txt',
      const FileTextSnapshot(content: 'ok', truncated: false, binary: false),
    );
    cache.clearComputer('c1');
    expect(cache.getTree('c1', 'w2'), isNull);
    expect(cache.getDir('c1', 'w', 'sub'), isNull);
    expect(cache.getText('c1', 'w', '4.txt'), isNull);
    expect(cache.getTree('c2', 'w'), isNotNull);
    expect(cache.getDir('c2', 'w', 'sub'), isNotNull);
    expect(cache.getText('c2', 'w', 'keep.txt'), isNotNull);

    cache.clear();
    expect(cache.treeCount, 0);
    expect(cache.treeEntryCount, 0);
    expect(cache.dirCount, 0);
    expect(cache.dirEntryCount, 0);
    expect(cache.textCount, 0);
    expect(cache.textBytes, 0);
  });

  testWidgets(
    'FilesPane restores cached tree and expanded folders immediately and refreshes quietly',
    (tester) async {
      final rpc = _FilesRpc()..marks['notes.md'] = '?';
      final model = _Model(rpc);
      addTearDown(model.dispose);

      // 首次进入并展开 src。
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(body: FilesPane(model: model, worktree: 'w')),
        ),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text('src'));
      await tester.pumpAndSettle();
      expect(find.text('main.go'), findsOneWidget);

      // 销毁页面模拟返回，再重新进入同一工作区（新请求先挂起）。
      await tester.pumpWidget(const SizedBox());
      final pending = Completer<Map<String, Object?>>();
      rpc
        ..pendingTree = pending
        ..extraFile = true;

      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(body: FilesPane(model: model, worktree: 'w')),
        ),
      );
      // 首帧即命中缓存：直接展示文件树和展开的 src，不出现整页加载圈。
      expect(find.byType(PosseLoader), findsNothing);
      expect(find.text('notes.md'), findsOneWidget);
      expect(find.text('main.go'), findsOneWidget);

      // 首帧后后台静默刷新发出，到达后无感合入新文件。
      await tester.pump();
      pending.complete({
        'directories': {
          '': {
            'entries': [
              {'name': 'notes.md', 'isDirectory': false},
              {'name': 'new.txt', 'isDirectory': false},
              {'name': 'src', 'isDirectory': true},
            ],
          },
          'src': {
            'entries': [
              {'name': 'main.go', 'isDirectory': false},
            ],
          },
        },
      });
      await tester.pumpAndSettle();
      expect(find.text('new.txt'), findsOneWidget);
      await tester.pumpWidget(const SizedBox());
    },
  );

  testWidgets(
    'expanding an uncached folder is not blocked by an in-flight background poll',
    (tester) async {
      final rpc = _FilesRpc();
      final model = _Model(rpc);
      addTearDown(model.dispose);

      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(body: FilesPane(model: model, worktree: 'w')),
        ),
      );
      await tester.pumpAndSettle();

      // 触发 3 秒静默轮询并挂起它。
      final pollPending = Completer<Map<String, Object?>>();
      rpc.pendingTree = pollPending;
      await tester.pump(const Duration(seconds: 3));
      expect(rpc.treeReads.last, ['']);

      // 在轮询尚未返回时展开 src：应立即发请求并显示 main.go，不被轮询阻塞。
      await tester.tap(find.text('src'));
      await tester.pump();
      await tester.pump();
      expect(rpc.treeReads.last, ['src']);
      expect(find.text('main.go'), findsOneWidget);

      pollPending.complete({
        'directories': {
          '': {
            'entries': [
              {'name': 'notes.md', 'isDirectory': false},
              {'name': 'src', 'isDirectory': true},
            ],
          },
        },
      });
      await tester.pumpAndSettle();
      await tester.pumpWidget(const SizedBox());
    },
  );

  testWidgets(
    'FileViewer shows cached text immediately, updates quietly, and handles errors safely',
    (tester) async {
      final rpc = _TextCacheRpc()..textContent = 'first version';
      final model = _Model(rpc);
      addTearDown(model.dispose);

      // 首次打开并写入文本缓存。
      await tester.pumpWidget(
        MaterialApp(
          home: FileViewer(model: model, worktree: 'w', path: 'readme.txt'),
        ),
      );
      await tester.pumpAndSettle();
      expect(find.text('first version'), findsOneWidget);

      // 退出并再次打开，挂起静默刷新：首帧立即可见旧内容，无转圈。
      await tester.pumpWidget(const SizedBox());
      final pending = Completer<Map<String, Object?>>();
      rpc.pendingRead = pending;
      await tester.pumpWidget(
        MaterialApp(
          home: FileViewer(model: model, worktree: 'w', path: 'readme.txt'),
        ),
      );
      expect(find.byType(PosseLoader), findsNothing);
      expect(find.text('first version'), findsOneWidget);

      // 静默刷新返回新版本后自动更新。
      pending.complete({'content': 'second version', 'truncated': false});
      await tester.pumpAndSettle();
      expect(find.text('second version'), findsOneWidget);

      // 再次打开但后台校验超时：保留已展示的缓存内容，不刷成错误页。
      await tester.pumpWidget(const SizedBox());
      rpc.readError = RpcException('timeout', 'timed out');
      await tester.pumpWidget(
        MaterialApp(
          home: FileViewer(model: model, worktree: 'w', path: 'readme.txt'),
        ),
      );
      await tester.pumpAndSettle();
      expect(find.text('second version'), findsOneWidget);

      // 后台返回 not_found 时清缓存并显示错误。
      await tester.pumpWidget(const SizedBox());
      rpc.readError = RpcException('not_found', 'missing file');
      await tester.pumpWidget(
        MaterialApp(
          home: FileViewer(model: model, worktree: 'w', path: 'readme.txt'),
        ),
      );
      await tester.pumpAndSettle();
      expect(find.text('missing file'), findsOneWidget);
      expect(model.fileCache.getText('', 'w', 'readme.txt'), isNull);
    },
  );

  testWidgets(
    'FileViewer previews SVG with ZoomImage and toggles source cleanly',
    (tester) async {
      const sampleSvg =
          '<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><circle cx="32" cy="32" r="24" fill="#e76f51"/></svg>';
      final rpc = _TextCacheRpc()..textContent = sampleSvg;
      final model = _Model(rpc);
      addTearDown(model.dispose);

      await tester.pumpWidget(
        MaterialApp(
          home: FileViewer(model: model, worktree: 'w', path: 'icon.svg'),
        ),
      );
      await tester.pumpAndSettle();
      expect(find.byType(ZoomImage), findsOneWidget);
      final svgInZoom = find.descendant(
        of: find.byType(ZoomImage),
        matching: find.byType(SvgPicture),
      );
      expect(svgInZoom, findsOneWidget);
      expect(find.text('源码'), findsOneWidget);

      await tester.tap(find.text('源码'));
      await tester.pumpAndSettle();
      expect(find.byType(ZoomImage), findsNothing);
      expect(find.text('预览'), findsOneWidget);
      expect(find.textContaining('<svg'), findsOneWidget);

      // 非法内容时降级显示错误态，切到源码仍可查看原文。
      await tester.pumpWidget(const SizedBox());
      rpc.textContent = 'not valid svg content';
      await tester.pumpWidget(
        MaterialApp(
          home: FileViewer(model: model, worktree: 'w', path: 'broken.svg'),
        ),
      );
      await tester.pumpAndSettle();
      expect(find.text('无法渲染这个 SVG'), findsOneWidget);
      await tester.tap(find.text('源码'));
      await tester.pumpAndSettle();
      expect(find.text('not valid svg content'), findsOneWidget);

      // >512KB 截断 SVG 按安全降级提示展示，不交给 SvgPicture 闪红错，切到源码仍可看原文与截断提示。
      await tester.pumpWidget(const SizedBox());
      rpc
        ..textContent = '<svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0'
        ..textTruncated = true;
      await tester.pumpWidget(
        MaterialApp(
          home: FileViewer(model: model, worktree: 'w', path: 'huge.svg'),
        ),
      );
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('files-svg-too-large')), findsOneWidget);
      expect(find.byType(ZoomImage), findsNothing);
      expect(
        find.byWidgetPredicate(
          (w) => w is SvgPicture && w.bytesLoader is SvgBytesLoader,
        ),
        findsNothing,
      );
      expect(find.text('无法渲染这个 SVG'), findsNothing);
      expect(find.textContaining('512 KB'), findsOneWidget);

      await tester.tap(find.text('源码'));
      await tester.pumpAndSettle();
      expect(find.textContaining('<svg'), findsOneWidget);
      expect(find.text('文件太大，只显示前 512 KB'), findsOneWidget);
    },
  );
}
