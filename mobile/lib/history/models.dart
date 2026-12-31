import '../l10n/l10n.dart';

/// 会话卡片预览里的一条精简对话内容（模型层预留，供后续同步桌面端两行预览卡片）。
class HistoryPreviewLine {
  const HistoryPreviewLine({required this.role, required this.text});

  final String role;
  final String text;

  static HistoryPreviewLine? fromJson(Object? raw) {
    if (raw is! Map) return null;
    final text = (raw['text'] as String? ?? '').trim();
    if (text.isEmpty) return null;
    return HistoryPreviewLine(
      role: (raw['role'] as String? ?? '').trim(),
      text: text,
    );
  }
}

/// 电脑上的一个历史会话（常驻进程 history.list / history.search 的一项）。
class HistorySession {
  const HistorySession({
    required this.agent,
    required this.id,
    required this.title,
    required this.cwd,
    required this.branch,
    required this.updatedAt,
    required this.messages,
    required this.path,
    this.model = '',
    this.effort = '',
    this.lastMsg,
    this.prevMsg,
    this.snippet,
    this.children = const [],
  });

  final String agent;
  final String id;
  final String title;
  final String cwd;
  final String branch;
  final DateTime? updatedAt;
  final int messages;

  /// 会话文件，看内容时按它读（同一个 ID 可能对应几个不同的会话）。
  final String path;

  /// 最近一次回复用的模型与思考深度（预留字段）。
  final String model;
  final String effort;

  /// 会话末尾两条精简对话预览（预留字段）。
  final HistoryPreviewLine? lastMsg;
  final HistoryPreviewLine? prevMsg;

  /// 搜索时命中的那条消息的摘要。
  final String? snippet;

  /// 挂在这条会话下面的子会话。搜索结果是平的，没有这项。
  final List<HistorySession> children;

  /// 这条会话和它所有子会话里最近的更新时间。列表按它排先后和分组，行上显示的仍是 [updatedAt]。
  DateTime? get latest {
    var t = updatedAt;
    for (final c in children) {
      final l = c.latest;
      if (l != null && (t == null || l.isAfter(t))) t = l;
    }
    return t;
  }

  /// 会话目录的最后一段，列表里当项目名看。
  String get folder {
    final parts = cwd.split('/').where((p) => p.isNotEmpty).toList();
    return parts.isEmpty ? '' : parts.last;
  }

  static DateTime? _parseTimestamp(Object? raw) {
    if (raw is! String || raw.isEmpty) return null;
    final parsed = DateTime.tryParse(raw);
    if (parsed == null) return null;
    // Go 零值 time.Time{} 序列化为 "0001-01-01T00:00:00Z"，需视为无时间而非公元 1 年。
    if (parsed.toUtc().year <= 1 || parsed.millisecondsSinceEpoch <= 0) {
      return null;
    }
    return parsed.toLocal();
  }

  static HistorySession? fromJson(Object? raw) {
    if (raw is! Map) return null;
    final id = raw['id'];
    final agent = raw['agent'];
    if (id is! String || id.isEmpty || agent is! String) return null;
    final snippet = raw['snippet'];
    return HistorySession(
      agent: agent,
      id: id,
      title: (raw['title'] as String? ?? '').trim(),
      cwd: raw['cwd'] as String? ?? '',
      branch: raw['branch'] as String? ?? '',
      updatedAt: _parseTimestamp(raw['updatedAt']),
      messages: (raw['messages'] as num?)?.toInt() ?? 0,
      path: raw['path'] as String? ?? '',
      model: (raw['model'] as String? ?? '').trim(),
      effort: (raw['effort'] as String? ?? '').trim(),
      lastMsg: HistoryPreviewLine.fromJson(raw['lastMsg']),
      prevMsg: HistoryPreviewLine.fromJson(raw['prevMsg']),
      snippet: snippet is String && snippet.trim().isNotEmpty
          ? snippet.trim()
          : null,
      children: [
        for (final item
            in raw['children'] is List ? raw['children'] as List : const [])
          ?HistorySession.fromJson(item),
      ],
    );
  }
}

/// 服务端返回的单个精确目录汇总（includeFolders: true）。
class HistoryFolderCount {
  const HistoryFolderCount({
    required this.cwd,
    required this.count,
    this.latestAt,
  });

  final String cwd;
  final int count;
  final DateTime? latestAt;

  static HistoryFolderCount? fromJson(Object? raw) {
    if (raw is! Map) return null;
    final cwd = raw['cwd'];
    final count = (raw['count'] as num?)?.toInt();
    if (cwd is! String || count == null || count <= 0) return null;
    return HistoryFolderCount(
      cwd: cwd,
      count: count,
      latestAt: HistorySession._parseTimestamp(raw['latestAt']),
    );
  }
}

/// history.list / history.search 响应的结构化解析结果。
class HistoryPageResult {
  const HistoryPageResult({
    required this.sessions,
    this.any = false,
    this.indexing = false,
    this.total,
    this.hasMore = false,
    this.nextCursor = '',
    this.timeCounts,
    this.folders,
  });

  final List<HistorySession> sessions;
  final bool any;
  final bool indexing;
  final int? total;
  final bool hasMore;
  final String nextCursor;
  final List<int>? timeCounts;
  final List<HistoryFolderCount>? folders;
}

/// history.list 回 sessions，history.search 回 hits；两种都认。
List<HistorySession> parseHistory(Map<String, Object?> result) {
  final raw = result['hits'] ?? result['sessions'];
  if (raw is! List) return const [];
  return [for (final item in raw) ?HistorySession.fromJson(item)];
}

HistoryPageResult parseHistoryPage(Map<String, Object?> result) {
  final status = result['status'];
  final indexing = status is Map && status['indexing'] == true;
  final rawTimeCounts = result['timeCounts'];
  final timeCounts = rawTimeCounts is List && rawTimeCounts.length == 5
      ? [for (final v in rawTimeCounts) (v as num?)?.toInt() ?? 0]
      : null;
  final rawFolders = result['folders'];
  final folders = rawFolders is List
      ? [for (final item in rawFolders) ?HistoryFolderCount.fromJson(item)]
      : null;
  return HistoryPageResult(
    sessions: parseHistory(result),
    any: result['any'] == true,
    indexing: indexing,
    total: (result['total'] as num?)?.toInt(),
    hasMore: result['hasMore'] == true,
    nextCursor: result['nextCursor'] as String? ?? '',
    timeCounts: timeCounts,
    folders: folders,
  );
}

/// 对齐服务端 groupKeyOf 的规范会话身份键：Codex 多段会话按 session_id 合并，其余按 path 区分。
String historySessionKey(HistorySession s) => s.agent == 'codex'
    ? 'codex:${s.id}'
    : '${s.agent}:${s.path.isNotEmpty ? s.path : s.id}';

/// 计算与服务端 timeBounds 对齐的本地 4 条 00:00:00 毫秒时间戳：
/// `[today, yesterday, today-6d, today-29d]`，天然正确处理夏令时 23h/25h 天。
List<int> computeHistoryTimeBounds(DateTime now) => [
  DateTime(now.year, now.month, now.day).millisecondsSinceEpoch,
  DateTime(now.year, now.month, now.day - 1).millisecondsSinceEpoch,
  DateTime(now.year, now.month, now.day - 6).millisecondsSinceEpoch,
  DateTime(now.year, now.month, now.day - 29).millisecondsSinceEpoch,
];

/// 按锁定快照 [bounds]（长度 4）把时间映射到 0..4 五个时间桶（与服务端 countHistoryTimeBuckets 100% 同式）。
int historyTimeBucketIndex(DateTime? t, List<int> bounds) {
  final ms = t?.millisecondsSinceEpoch ?? 0;
  if (ms >= bounds[0]) return 0;
  if (ms >= bounds[1]) return 1;
  if (ms >= bounds[2]) return 2;
  if (ms >= bounds[3]) return 3;
  return 4;
}

String historyTimeBucketLabel(AppLocalizations l, int index) => switch (index) {
  0 => l.historyToday,
  1 => l.historyYesterday,
  2 => l.historyLast7Days,
  3 => l.historyLast30Days,
  _ => l.historyOlder,
};

/// 按整棵树最近的更新时间（[HistorySession.latest]）从新到旧排；没有时间的排最后。
/// sort 不稳定，同一时刻的按原来的先后。
List<HistorySession> sortByLatest(List<HistorySession> sessions) {
  final sorted = [...sessions];
  final order = {for (var i = 0; i < sorted.length; i++) sorted[i]: i};
  sorted.sort((a, b) {
    final x = a.latest, y = b.latest;
    final by = x == null || y == null
        ? (x == null ? 1 : 0) - (y == null ? 1 : 0)
        : y.compareTo(x);
    return by != 0 ? by : order[a]! - order[b]!;
  });
  return sorted;
}

/// 列表照桌面历史页按时间分组：今天、昨天、最近 7 天、最近 30 天、1 个月前。
/// 父会话旧、子会话新时整棵树跟子会话走；用 UTC 日历日相减避免夏令时 23 小时日截断错桶。
List<(String, List<HistorySession>)> groupHistory(
  AppLocalizations l,
  List<HistorySession> sessions,
  DateTime now,
) {
  final todayUtc = DateTime.utc(now.year, now.month, now.day);
  String label(DateTime? t) {
    if (t == null) return l.historyOlder;
    final dayUtc = DateTime.utc(t.year, t.month, t.day);
    final days = todayUtc.difference(dayUtc).inDays;
    if (days <= 0) return l.historyToday;
    if (days == 1) return l.historyYesterday;
    if (days < 7) return l.historyLast7Days;
    if (days < 30) return l.historyLast30Days;
    return l.historyOlder;
  }

  final out = <(String, List<HistorySession>)>[];
  for (final s in sortByLatest(sessions)) {
    final l = label(s.latest);
    if (out.isEmpty || out.last.$1 != l) {
      out.add((l, <HistorySession>[]));
    }
    out.last.$2.add(s);
  }
  return out;
}

/// 历史页的 agent 筛选默认顺序，和桌面端保持一致；空串是全部。
const historyAgents = ['', 'antigravity', 'claude', 'codex', 'grok', 'opencode'];

/// 按电脑端下发的 agent 排序重排历史筛选标签（空串「全部」固定排第一，其余未列出项补在末尾）。
List<String> orderedHistoryAgents(List<String> preferred) {
  final out = <String>[''];
  for (final a in preferred) {
    if (a.isNotEmpty && historyAgents.contains(a) && !out.contains(a)) {
      out.add(a);
    }
  }
  for (final a in historyAgents) {
    if (!out.contains(a)) out.add(a);
  }
  return out;
}

/// 把目录 [cwd] 按最长匹配归到项目名，不在任何项目里时取末段目录名，空串归为「未知文件夹」。
String historyFolderLabel(
  AppLocalizations l,
  String cwd,
  List<(String, String)> roots,
) {
  if (cwd.isEmpty) return l.historyUnknownFolder;
  var name = '';
  var best = -1;
  for (final (root, project) in roots) {
    final base = root.endsWith('/') ? root.substring(0, root.length - 1) : root;
    if (base.isEmpty || base.length <= best) continue;
    if (cwd == base || cwd.startsWith('$base/')) {
      name = project;
      best = base.length;
    }
  }
  if (name.isNotEmpty) return name;
  final parts = cwd.split('/').where((p) => p.isNotEmpty);
  return parts.isEmpty ? cwd : parts.last;
}

/// 照桌面历史页按文件夹分组：会话归到目录所在的项目（项目和它的工作区、worktree 取最长匹配），
/// 不在任何项目里的用目录名；组按其中最近的会话排先后，组内最近的在前（都看整棵树最近的时间）。
/// [roots] 是（目录, 项目名）。
List<(String, List<HistorySession>)> groupHistoryByFolder(
  AppLocalizations l,
  List<HistorySession> sessions,
  List<(String, String)> roots,
) {
  final groups = <String, List<HistorySession>>{};
  for (final s in sortByLatest(sessions)) {
    groups.putIfAbsent(historyFolderLabel(l, s.cwd, roots), () => []).add(s);
  }
  return [for (final e in groups.entries) (e.key, e.value)];
}

/// 列表右边的时间：一小时内写几分钟前，今天写时刻，今年写月日，更早带年份。
String historyTime(
  AppLocalizations l,
  DateTime? t,
  DateTime now, {
  required bool h24,
}) {
  if (t == null) return '';
  if (now.difference(t) < const Duration(hours: 1)) return agoText(l, t, now);
  if (t.year == now.year && t.month == now.month && t.day == now.day) {
    return clockTime(l, t, h24: h24);
  }
  if (t.year == now.year) return monthDay(l, t);
  return yearMonthDay(l, t);
}
