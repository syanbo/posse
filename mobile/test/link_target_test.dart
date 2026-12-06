// ignore: implementation_imports
import 'package:flterm/src/links/text_link_patterns.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/terminal/link_target.dart';

const root = '/Users/me/code/app';

String? fileOf(LinkTarget? target) => target is OpenFile ? target.path : null;

void main() {
  test('网址交给浏览器，别的协议不管', () {
    final web = resolveLink(uri: Uri.parse('https://example.com/a?b=1'));
    expect(web, isA<OpenUrl>());
    expect((web as OpenUrl).uri.host, 'example.com');
    expect(resolveLink(uri: Uri.parse('mailto:a@b.c')), isA<OpenUrl>());
    expect(resolveLink(uri: Uri.parse('vscode://file/x')), isNull);
  });

  test('工作区里的文件换成相对路径', () {
    expect(
      fileOf(resolveLink(filePath: 'lib/main.dart', root: root)),
      'lib/main.dart',
    );
    expect(
      fileOf(
        resolveLink(
          filePath: 'main.dart',
          resolvedPath: '$root/lib/./main.dart',
          root: '$root/',
        ),
      ),
      'lib/main.dart',
    );
    expect(
      fileOf(
        resolveLink(uri: Uri.parse('file://$root/docs/a%20b.md'), root: root),
      ),
      'docs/a b.md',
    );
  });

  test('/private 前缀两边都认', () {
    expect(
      fileOf(resolveLink(filePath: '/private/tmp/w/x.png', root: '/tmp/w')),
      'x.png',
    );
    expect(
      fileOf(resolveLink(filePath: '/var/w/x.png', root: '/private/var/w')),
      'x.png',
    );
  });

  test('工作区外和 ~ 路径保留绝对路径可直接预览，非法路径返回空或不支持', () {
    expect(fileOf(resolveLink(filePath: '/tmp/shot.png', root: root)), '/tmp/shot.png');
    expect(
      fileOf(resolveLink(filePath: '/Users/me/code/application/a', root: root)),
      '/Users/me/code/application/a',
    );
    expect(fileOf(resolveLink(filePath: '/a/b', root: null)), '/a/b');
    expect(fileOf(resolveLink(filePath: '~/notes.md', root: root)), '~/notes.md');
    expect(fileOf(resolveLink(filePath: '~', root: root)), '~');
    expect(fileOf(resolveLink(filePath: '~/a/../b', root: root)), '~/b');
    expect(fileOf(resolveLink(filePath: root, root: root)), root);
    expect(
      fileOf(resolveLink(filePath: '../other/a.txt', root: root)),
      '/Users/me/code/other/a.txt',
    );
    expect(resolveLink(filePath: '../secret', root: null), isNull);
    expect(resolveLink(filePath: '~/../secret', root: root), isNull);
    expect(
      resolveLink(filePath: '~someone/notes.md', root: root),
      isA<NotInWorkspace>(),
    );
  });

  test('flterm 识别无点号多段相对目录并避开非路径短语与日期', () {
    List<String> matches(String line) => [
      // ignore: invalid_use_of_internal_member
      for (final m in TextLinkPatterns.link.allMatches(line)) m.group(0)!,
    ];

    expect(matches('local/beadsnap-bg-candidates/backgrounds'), [
      'local/beadsnap-bg-candidates/backgrounds',
    ]);
    expect(matches('查看local/beadsnap-bg-candidates/backgrounds目录'), [
      'local/beadsnap-bg-candidates/backgrounds',
    ]);
    expect(matches('dir: `src/utils/` and (internal/mobile/files)'), [
      'src/utils/',
      'internal/mobile/files',
    ]);
    expect(matches('file foo/bar/baz.txt:12:3 and https://example.com/a/b/c'), [
      'foo/bar/baz.txt:12:3',
      'https://example.com/a/b/c',
    ]);
    expect(matches('yes/no read/write text/plain 2026/12/06 1/2/3 --flag/a/b'), isEmpty);
  });
}
