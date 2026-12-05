import 'dart:convert';
import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/chat/media.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/ui/mermaid.dart';
import 'package:posse_mobile/usage/usage.dart';

// 界面文字经 lib/l10n 的 ARB（gen-l10n）：英文表 app_en.arb 是模板，中文表 app_zh.arb 键要一样全；
// lib 里不写中文字面量（新文件也一样；l10nPending 留着给以后成批改造用，现在是空的）。
// 原生插件（Kotlin、Swift）也不写：报错给英文 message 和 code，界面文字由 Dart 按 code 写；
// iOS 的权限说明 Info.plist 写英文，中文在 zh-Hans.lproj/InfoPlist.strings。

/// 界面文字还没换成 ARB 键的文件（相对 lib/），换完一个去掉一个。
const l10nPending = <String>{};

/// 允许中文的：生成的中文表，和各语言用自己名字的语言列表。
const allowed = {'l10n/app_localizations_zh.dart', 'l10n/l10n.dart'};

Set<String> _keys(String name) {
  final map = jsonDecode(File('lib/l10n/$name').readAsStringSync()) as Map;
  return {
    for (final k in map.keys.cast<String>())
      if (!k.startsWith('@')) k,
  };
}

final _hanString = RegExp(r'''(['"])[^'"\n]*\p{Script=Han}''', unicode: true);

/// 去掉注释后含汉字字符串的行号（Dart、Kotlin、Swift 的注释写法一样）。
List<int> _hanLines(String text) {
  final out = <int>[];
  final lines = text.split('\n');
  var block = false;
  for (var i = 0; i < lines.length; i++) {
    var line = lines[i];
    final t = line.trimLeft();
    if (block) {
      if (t.contains('*/')) block = false;
      continue;
    }
    if (t.startsWith('/*')) {
      block = !t.contains('*/');
      continue;
    }
    if (t.startsWith('//') || t.startsWith('* ')) continue;
    final comment = line.indexOf(' // ');
    if (comment >= 0) line = line.substring(0, comment);
    if (_hanString.hasMatch(line)) out.add(i + 1);
  }
  return out;
}

void main() {
  test('中文表和英文表的键一样', () {
    final en = _keys('app_en.arb');
    final zh = _keys('app_zh.arb');
    expect(en.difference(zh), isEmpty, reason: 'app_zh.arb 缺的键');
    expect(zh.difference(en), isEmpty, reason: 'app_zh.arb 多的键');
  });

  test('app_en.arb 每个键都带非空 description 且不用直撇号', () {
    final map = jsonDecode(File('lib/l10n/app_en.arb').readAsStringSync()) as Map;
    final errors = <String>[];
    for (final k in _keys('app_en.arb')) {
      final meta = map['@$k'];
      final desc = meta is Map ? (meta['description'] as String?) : null;
      if (desc == null || desc.trim().isEmpty) {
        errors.add('app_en.arb missing @$k.description');
      }
      final val = map[k];
      if (val is String && val.contains("'")) {
        errors.add("app_en.arb $k contains straight apostrophe '; use curly ’: $val");
      }
    }
    if (errors.isNotEmpty) fail(errors.join('\n'));
  });

  test('lib 里不写中文字面量', () {
    final errors = <String>[];
    final seen = <String>{};
    for (final f in Directory(
      'lib',
    ).listSync(recursive: true).whereType<File>()) {
      if (!f.path.endsWith('.dart')) continue;
      final path = f.path.substring('lib/'.length);
      if (allowed.contains(path)) continue;
      final lines = _hanLines(f.readAsStringSync());
      if (l10nPending.contains(path)) {
        seen.add(path);
        if (lines.isEmpty) errors.add('$path 已经没有中文字面量，从 l10nPending 里去掉');
      } else {
        for (final n in lines) {
          errors.add('$path:$n 界面文字要经 lib/l10n 的 ARB 键');
        }
      }
    }
    for (final p in l10nPending.difference(seen)) {
      errors.add('l10nPending 里的 $p 不存在了');
    }
    if (errors.isNotEmpty) fail(errors.join('\n'));
  });

  test('原生插件不写中文字面量', () {
    final errors = <String>[];
    for (final (dir, ext) in [
      ('android/app/src/main/kotlin', '.kt'),
      ('ios/Runner', '.swift'),
      ('ios/PushService', '.swift'),
    ]) {
      for (final f in Directory(
        dir,
      ).listSync(recursive: true).whereType<File>()) {
        if (!f.path.endsWith(ext)) continue;
        for (final n in _hanLines(f.readAsStringSync())) {
          errors.add('${f.path}:$n 原生插件给英文 message 和 code，文字由 Dart 写');
        }
      }
    }
    final plist = File('ios/Runner/Info.plist').readAsStringSync();
    if (RegExp(r'\p{Script=Han}', unicode: true).hasMatch(plist)) {
      errors.add(
        'ios/Runner/Info.plist 写英文，中文写在 zh-Hans.lproj/InfoPlist.strings',
      );
    }
    if (errors.isNotEmpty) fail(errors.join('\n'));
  });

  test('clock follows the 12/24-hour setting in both languages', () {
    final zh = lookupAppLocalizations(const Locale('zh'));
    final en = lookupAppLocalizations(const Locale('en'));
    final at = DateTime(2026, 10, 23, 18, 4, 5);
    expect(clockTime(en, at, h24: true), '18:04');
    expect(clockTime(zh, at, h24: true), '18:04');
    expect(clockTime(en, at, h24: false), '6:04 PM');
    expect(clockTime(zh, at, h24: false), '下午6:04');
    expect(clockTime(zh, DateTime(2026, 1, 2, 8, 5), h24: true), '08:05');
    expect(clockTime(zh, DateTime(2026, 1, 2, 8, 5), h24: false), '上午8:05');
    expect(monthDayTime(en, at, h24: true), 'Oct 23 18:04');
    expect(monthDayTime(zh, at, h24: true), '10月23日 18:04');
    expect(monthDayTime(en, at, h24: false), 'Oct 23 6:04 PM');
    expect(monthDayTime(zh, at, h24: false), '10月23日 下午6:04');
  });

  testWidgets('use24Hour reads the system setting', (tester) async {
    late bool h24;
    Widget app() => MaterialApp(
      home: Builder(
        builder: (context) {
          h24 = use24Hour(context);
          return const SizedBox();
        },
      ),
    );
    await tester.pumpWidget(app());
    expect(h24, isTrue); // flutter_test_config 把测试固定在 24 小时制
    // 测试的设值不通知界面，照系统改了设置时那样让 MediaQuery 重读
    tester.platformDispatcher.alwaysUse24HourFormatTestValue = false;
    tester.binding.handleAccessibilityFeaturesChanged();
    await tester.pump();
    expect(h24, isFalse);
  });

  test('media items without a name are labelled by their tag', () {
    MediaItem item(Map<String, Object?> j) =>
        MediaItem.fromJson({'id': 'x', 'kind': 'image', ...j});
    final zh = lookupAppLocalizations(const Locale('zh'));
    final en = lookupAppLocalizations(const Locale('en'));
    expect(item({'tag': 'generated', 'label': ''}).name(zh), '生成的图片');
    expect(item({'tag': 'codeOutput', 'label': ''}).name(zh), '代码产出');
    expect(item({'tag': 'pasted', 'label': ''}).name(zh), '粘贴');
    expect(item({'tag': 'pasted', 'label': ''}).name(en), 'Pasted');
    // 存到手机时用电脑给的名字，没有名字的按时间起名，不用界面语言的叫法
    expect(item({'tag': 'pasted', 'label': ''}).label, '');
    expect(item({'label': '#3'}).name(zh), '#3');
  });

  test('a plan’s monthly price says /月', () {
    final zh = lookupAppLocalizations(const Locale('zh'));
    final en = lookupAppLocalizations(const Locale('en'));
    expect(planLabel(zh, planName('Ultra \$200/mo')), 'Ultra \$200/月');
    expect(planLabel(en, planName('Ultra \$200/mo')), 'Ultra \$200/mo');
    expect(planName('plus'), 'Plus');
  });

  test('the Go library’s own diagram errors are translated', () {
    final zh = lookupAppLocalizations(const Locale('zh'));
    expect(mermaidErrorText(zh, 'drawing the diagram timed out'), '画图超时');
    expect(
      mermaidErrorText(zh, 'Parse error on line 2'),
      'Parse error on line 2',
    );
  });

  test('the phone tells the computer its language', () {
    expect(posseLocale(), 'zh-Hans');
  });
}
