import 'dart:convert';

import 'package:shared_preferences/shared_preferences.dart';

import '../l10n/l10n.dart';

/// 一条可复用的常用提示词片段（与桌面端 internal/snippets.Item 对齐）。
class PromptSnippet {
  const PromptSnippet({
    required this.id,
    this.title = '',
    required this.text,
    this.pinned = false,
  });

  final String id;
  final String title;
  final String text;
  final bool pinned;

  String get displayTitle {
    final t = title.trim();
    if (t.isNotEmpty) return t;
    final trimmed = text.trim();
    final nl = trimmed.indexOf('\n');
    return (nl < 0 ? trimmed : trimmed.substring(0, nl)).trim();
  }

  String get displayPreview {
    var body = text.trim();
    if (title.trim().isEmpty) {
      final nl = body.indexOf('\n');
      if (nl < 0) return '';
      body = body.substring(nl + 1).trim();
    }
    return body.replaceAll(RegExp(r'\s+'), ' ');
  }

  PromptSnippet copyWith({
    String? id,
    String? title,
    String? text,
    bool? pinned,
  }) => PromptSnippet(
    id: id ?? this.id,
    title: title ?? this.title,
    text: text ?? this.text,
    pinned: pinned ?? this.pinned,
  );

  Map<String, Object?> toJson() => {
    'id': id,
    if (title.isNotEmpty) 'title': title,
    'text': text,
    if (pinned) 'pinned': true,
  };

  static PromptSnippet? fromJson(Object? raw) {
    if (raw is! Map) return null;
    final id = (raw['id'] as String? ?? '').trim();
    final text = (raw['text'] as String? ?? '').trim();
    if (id.isEmpty || text.isEmpty) return null;
    return PromptSnippet(
      id: id,
      title: (raw['title'] as String? ?? '').trim(),
      text: text,
      pinned: raw['pinned'] == true,
    );
  }
}

/// 手机端片段抽屉的返回结果：轻点卡片填入（send=false），点右侧箭头直发（send=true）。
class SnippetPickResult {
  const SnippetPickResult({required this.text, required this.send});

  final String text;
  final bool send;
}

/// 按置顶组在前、普通组在后整理片段顺序，组内保持原有相对顺序。
List<PromptSnippet> normalizeSnippetOrder(List<PromptSnippet> items) {
  if (items.isEmpty) return const [];
  return [
    for (final it in items)
      if (it.pinned) it,
    for (final it in items)
      if (!it.pinned) it,
  ];
}

/// 清洗送入终端的提示词文本：规范化换行并过滤除 `\n` 外的所有 C0 控制字符、DEL(0x7f) 与 8-bit CSI(0x9b)，防控制序列注入。
String sanitizeSnippetForTerminal(String raw) {
  final normalized = raw.replaceAll('\r\n', '\n').replaceAll('\r', '\n');
  final buf = StringBuffer();
  for (final r in normalized.runes) {
    if (r == 0x0a) {
      buf.writeCharCode(r);
      continue;
    }
    if (r == 0x09) {
      buf.write(' ');
      continue;
    }
    if (r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f)) {
      continue;
    }
    buf.writeCharCode(r);
  }
  return buf.toString().trim();
}

/// 本地兜底的 3 条默认片段（连接旧版宿主机且尚无缓存时展示）。
List<PromptSnippet> defaultPromptSnippets(AppLocalizations l) => [
  PromptSnippet(
    id: 'default_review',
    title: l.snippetsDefaultReviewTitle,
    text: l.snippetsDefaultReviewText,
  ),
  PromptSnippet(
    id: 'default_restate',
    title: l.snippetsDefaultRestateTitle,
    text: l.snippetsDefaultRestateText,
  ),
  PromptSnippet(
    id: 'default_summary',
    title: l.snippetsDefaultSummaryTitle,
    text: l.snippetsDefaultSummaryText,
  ),
];

/// 按宿主机公钥隔离的片段缓存快照。
class SnippetsCacheEntry {
  const SnippetsCacheEntry({
    required this.rev,
    required this.items,
    this.fromDefault = false,
  });

  final int rev;
  final List<PromptSnippet> items;
  final bool fromDefault;

  String encode() => jsonEncode({
    'rev': rev,
    'fromDefault': fromDefault,
    'items': [for (final it in items) it.toJson()],
  });

  static SnippetsCacheEntry? decode(String? raw) {
    if (raw == null || raw.isEmpty) return null;
    try {
      final map = jsonDecode(raw);
      if (map is! Map) return null;
      final rev = (map['rev'] as num?)?.toInt() ?? 0;
      final fromDefault = map['fromDefault'] == true;
      final list = <PromptSnippet>[];
      final rawItems = map['items'];
      if (rawItems is List) {
        for (final entry in rawItems) {
          final parsed = PromptSnippet.fromJson(entry);
          if (parsed != null) list.add(parsed);
        }
      }
      return SnippetsCacheEntry(
        rev: rev,
        items: normalizeSnippetOrder(list),
        fromDefault: fromDefault,
      );
    } catch (_) {
      return null;
    }
  }
}

/// 片段本地缓存存储接口：按宿主机公钥分桶，支持单测注入内存实现。
abstract class SnippetsStore {
  Future<SnippetsCacheEntry?> read(String hostKey);
  Future<void> write(String hostKey, SnippetsCacheEntry entry);
}

class MemorySnippetsStore implements SnippetsStore {
  final _map = <String, SnippetsCacheEntry>{};

  @override
  Future<SnippetsCacheEntry?> read(String hostKey) async => _map[hostKey];

  @override
  Future<void> write(String hostKey, SnippetsCacheEntry entry) async {
    _map[hostKey] = entry;
  }
}

class PrefsSnippetsStore implements SnippetsStore {
  static String _key(String hostKey) => 'posse.snippets.$hostKey';

  @override
  Future<SnippetsCacheEntry?> read(String hostKey) async {
    if (hostKey.isEmpty) return null;
    try {
      final prefs = await SharedPreferences.getInstance();
      return SnippetsCacheEntry.decode(prefs.getString(_key(hostKey)));
    } catch (_) {
      return null;
    }
  }

  @override
  Future<void> write(String hostKey, SnippetsCacheEntry entry) async {
    if (hostKey.isEmpty) return;
    try {
      final prefs = await SharedPreferences.getInstance();
      await prefs.setString(_key(hostKey), entry.encode());
    } catch (_) {}
  }
}
