import 'dart:convert';
import 'dart:math';

import 'package:flutter/foundation.dart';

typedef DiscJson = Map<String, Object?>;
DiscJson discMap(Object? v) => v is Map ? v.cast<String, Object?>() : {};
List<DiscJson> discList(Object? v) => v is List ? v.map(discMap).toList() : [];

/// 字符串列表（问题的选项）。
List<String> discStrings(Object? v) =>
    v is List ? v.whereType<String>().toList() : [];
String discText(DiscJson v, String k) => v[k] is String ? v[k]! as String : '';
int discInt(DiscJson v, String k) => (v[k] as num?)?.toInt() ?? 0;
bool discMine(DiscJson v, String self) =>
    discText(v, 'owner').isEmpty || v['owner'] == self;
String discRequestId() =>
    base64UrlEncode(List.generate(24, (_) => Random.secure().nextInt(256)));

typedef DiscCall = Future<DiscJson> Function(String method, DiscJson params);

/// 讨论里的这个人（协作信息的 people 按指纹找）；本机讨论没有协作信息，给 null。
DiscJson? discPerson(DiscJson collab, String fp) => fp.isEmpty
    ? null
    : discList(collab['people']).where((p) => p['fp'] == fp).firstOrNull;

/// 消息是不是 Agent 写的（回复、提问）：它们留着 Agent 的名字和图标。
bool discAgentAuthor(DiscJson m) =>
    m['kind'] == 'reply' ||
    m['kind'] == 'question' ||
    discText(m, 'authorMember').isNotEmpty ||
    discText(m, 'authorAgent').isNotEmpty;

/// 人写的消息显示他现在的名字：消息里存的是发送时的。找不到这个人时用消息里的。
String discAuthorName(DiscJson m, DiscJson collab) {
  final saved = discText(m, 'authorName');
  if (discAgentAuthor(m)) return saved;
  final p = discPerson(collab, discText(m, 'authorId'));
  final latest = p == null ? '' : discText(p, 'name');
  return latest.isEmpty ? saved : latest;
}

const discMaxTargets = 8;

/// 消息里被 @ 的 Agent 列表：优先读 targets 数组，旧消息回退到单个 target/targetName/execution。
List<DiscJson> discTargets(DiscJson m) {
  final list = discList(m['targets']);
  if (list.isNotEmpty) return list;
  final id = discText(m, 'target');
  final name = discText(m, 'targetName');
  final exec = discText(m, 'execution');
  if (id.isEmpty && name.isEmpty) return const [];
  return [
    {
      'id': id,
      'name': name,
      if (exec.isNotEmpty) 'execution': exec,
    },
  ];
}

/// 紧凑的执行耗时（如 18s、2m 15s、1h 4m）。
String discFormatDuration(Duration d) {
  final secs = d.isNegative ? 0 : d.inSeconds;
  if (secs < 60) return '${secs}s';
  final mins = secs ~/ 60;
  final rem = secs % 60;
  if (mins < 60) return rem == 0 ? '${mins}m' : '${mins}m ${rem}s';
  final hours = mins ~/ 60;
  final m = mins % 60;
  return m == 0 ? '${hours}h' : '${hours}h ${m}m';
}

/// 从 bot.chat.list 的单项提取该机器人的全部并行 1:1 会话：
/// 优先读 chats 数组（主聊天置顶，其余按最近活跃倒序），旧桌面端仅返回 directChat 时优雅回退。
List<DiscJson> botChatsOf(DiscJson item) {
  final list = discList(
    item['chats'],
  ).where((c) => discText(c, 'key').isNotEmpty).toList();
  if (list.isNotEmpty) {
    final bot = discMap(item['bot']).isNotEmpty
        ? discMap(item['bot'])
        : discMap(item['role']);
    final primaryKey = botPrimaryChatKey(list, discText(bot, 'name'));
    return orderBotChatsPrimaryFirst(list, primaryKey);
  }
  final dm = discMap(item['directChat']);
  if (dm.isNotEmpty && discText(dm, 'key').isNotEmpty) return [dm];
  return const [];
}

/// 将「主聊天」置顶为机器人名下第一条，其余并行会话保持原有最近活跃倒序。
List<DiscJson> orderBotChatsPrimaryFirst(
  List<DiscJson> chats,
  String primaryKey,
) {
  if (primaryKey.isEmpty ||
      chats.length <= 1 ||
      discText(chats.first, 'key') == primaryKey) {
    return chats;
  }
  final idx = chats.indexWhere((c) => discText(c, 'key') == primaryKey);
  if (idx <= 0) return chats;
  return [chats[idx], ...chats.sublist(0, idx), ...chats.sublist(idx + 1)];
}

/// 讨论的紧凑工作项目名（优先 projectName）。
String botChatWorkspaceLabel(DiscJson disc) =>
    discText(disc, 'projectName').trim();

/// 与服务端 EarliestBotChatKey 对齐：先找出全部活跃会话里最早创建的一条，
/// 仅当该最早会话仍使用默认标题（空或与机器人同名）时返回其 key，避免新建并行会话误顶替为「主聊天」。
String botPrimaryChatKey(List<DiscJson> chats, String botName) {
  if (chats.isEmpty) return '';
  var earliest = chats.last;
  var earliestAt = DateTime.tryParse(discText(earliest, 'createdAt'));
  for (var i = chats.length - 2; i >= 0; i--) {
    final c = chats[i];
    final at = DateTime.tryParse(discText(c, 'createdAt'));
    if (at != null && (earliestAt == null || at.isBefore(earliestAt))) {
      earliest = c;
      earliestAt = at;
    }
  }
  final t = discText(earliest, 'title').trim();
  if (t.isNotEmpty && t != botName.trim()) return '';
  return discText(earliest, 'key');
}

/// 机器人名下子行的展示标题：首个默认会话显示「主聊天」，其余尚未命名的新建并行会话显示「新会话」。
String botChatDisplayTitle(
  DiscJson chat, {
  required String botName,
  required String primaryKey,
  required String mainLabel,
  required String untitledLabel,
}) {
  final t = discText(chat, 'title').trim();
  if (t.isNotEmpty && t != botName.trim()) return t;
  final key = discText(chat, 'key');
  if (primaryKey.isNotEmpty && key == primaryKey) return mainLabel;
  return untitledLabel;
}

/// 消息窗口与讨论版本分开：读旧历史时只更新状态，不把新增消息拼到旧页后面。
class DiscussionState extends ChangeNotifier {
  DiscussionState(this.call, this.room);
  final DiscCall call;
  final String room;
  DiscJson discussion = {};
  DiscJson collab = {};
  DiscJson live = {};
  DiscJson progress = {};
  List<DiscJson> messages = [];
  List<DiscJson> members = [];
  List<DiscJson> executions = [];
  List<DiscJson> keys = [];
  List<DiscJson> permissions = [];
  List<DiscJson> resolvedPermissions = [];
  bool more = false;
  bool moreAfter = false;
  bool loading = false;
  Object? error;
  int rev = 0;
  int _generation = 0;
  bool _disposed = false;
  bool _polling = false;

  bool get latest => !moreAfter;
  int get first => messages.isEmpty ? 0 : discInt(messages.first, 'seq');
  int get last => messages.isEmpty ? 0 : discInt(messages.last, 'seq');

  static List<DiscJson> merge(List<DiscJson> old, List<DiscJson> updates) {
    final byId = {for (final row in old) discText(row, 'id'): row};
    for (final row in updates) {
      byId[discText(row, 'id')] = row;
    }
    return byId.values.toList();
  }

  Future<void> page({
    int before = 0,
    int after = 0,
    String message = '',
  }) async {
    final gen = ++_generation;
    loading = true;
    error = null;
    notifyListeners();
    try {
      final result = await call('show', {
        'discussion': room,
        'limit': 50,
        if (before > 0) 'before': before,
        if (after > 0) 'after': after,
        if (message.isNotEmpty) 'message': message,
      });
      if (_disposed || gen != _generation) return;
      final append = before > 0 || after > 0;
      final rows = discList(result['messages']);
      messages = append ? merge(messages, rows) : rows;
      messages.sort((a, b) => discInt(a, 'seq').compareTo(discInt(b, 'seq')));
      if (before > 0) {
        more = result['more'] == true;
      } else if (after > 0) {
        moreAfter = result['moreAfter'] == true;
      } else {
        more = result['more'] == true;
        moreAfter = result['moreAfter'] == true;
      }
      if (messages.length > 500) {
        if (before > 0) {
          messages = messages.take(500).toList();
          moreAfter = true;
        } else {
          messages = messages.skip(messages.length - 500).toList();
          more = true;
        }
      }
      _metadata(
        result,
        replace: !append && message.isEmpty,
        updateRev: !append && message.isEmpty,
      );
      loading = false;
    } catch (e) {
      if (_disposed || gen != _generation) return;
      error = e;
      loading = false;
    }
    if (!_disposed) notifyListeners();
  }

  void _metadata(
    DiscJson result, {
    bool replace = false,
    bool updateRev = true,
  }) {
    discussion = discMap(result['discussion']);
    if (updateRev) rev = discInt(discussion, 'rev');
    collab = discMap(result['collab']);
    live = discMap(result['live']);
    progress = discMap(result['progress']);
    permissions = discList(result['permissions']);
    resolvedPermissions = discList(result['resolvedPermissions']);
    members = replace
        ? discList(result['members'])
        : merge(members, discList(result['members']));
    executions = replace
        ? discList(result['executions'])
        : merge(executions, discList(result['executions']));
    final visible = messages.map((m) => m['id']).toSet();
    executions.removeWhere(
      (x) =>
          !visible.contains(x['message']) &&
          ![
            'queued',
            'held',
            'blocked',
            'claimed',
            'starting',
            'running',
            'waiting',
          ].contains(x['state']),
    );
    if (replace || result.containsKey('key')) keys = discList(result['key']);
    for (final m in discList(result['messages'])) {
      keys.removeWhere((k) => k['id'] == m['id']);
      if (m['keyAt'] != null) keys.add(m);
    }
  }

  Future<void> poll() async {
    if (_disposed || _polling || loading || discussion.isEmpty) return;
    _polling = true;
    final gen = _generation;
    try {
      final result = await call('show', {
        'discussion': room,
        'since': rev,
        'limit': 50,
      });
      if (_disposed || gen != _generation) return;
      final wasLatest = latest;
      if (result['reset'] == true && !wasLatest && messages.isNotEmpty) {
        final refreshed = <DiscJson>[];
        var refreshedExecutions = discList(result['executions']);
        for (var start = first; start <= last; start += 100) {
          final end = (start + 100).clamp(0, last + 1);
          final oldPage = await call('show', {
            'discussion': room,
            'before': end,
            'limit': end - start,
          });
          if (_disposed || gen != _generation) return;
          refreshed.addAll(discList(oldPage['messages']));
          refreshedExecutions = merge(
            refreshedExecutions,
            discList(oldPage['executions']),
          );
        }
        result['messages'] = refreshed;
        result['executions'] = refreshedExecutions;
      }
      if (result['reset'] == true && wasLatest) {
        messages = discList(result['messages']);
        more = result['more'] == true;
        moreAfter = result['moreAfter'] == true;
      } else {
        final updates = discList(result['messages']);
        messages = merge(
          messages,
          updates
              .where(
                (m) =>
                    messages.any((old) => old['id'] == m['id']) ||
                    wasLatest && discInt(m, 'seq') > last,
              )
              .toList(),
        );
        messages.sort((a, b) => discInt(a, 'seq').compareTo(discInt(b, 'seq')));
        if (messages.length > 500) {
          messages = messages.skip(messages.length - 500).toList();
          more = true;
        }
      }
      _metadata(result, replace: result['reset'] == true);
      if (!wasLatest) moreAfter = last < discInt(discussion, 'msgSeq');
    } catch (e) {
      if (!_disposed && gen == _generation) error = e;
    } finally {
      _polling = false;
    }
    if (!_disposed && gen == _generation) notifyListeners();
  }

  void dismissError() {
    error = null;
    notifyListeners();
  }

  @override
  void dispose() {
    _disposed = true;
    _generation++;
    super.dispose();
  }
}
