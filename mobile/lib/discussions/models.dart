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

/// 消息是不是 Agent 写的（回复、提问）：它们留着 Agent 的名字和图标。
bool discAgentAuthor(DiscJson m) =>
    m['kind'] == 'reply' ||
    m['kind'] == 'question' ||
    discText(m, 'authorMember').isNotEmpty ||
    discText(m, 'authorAgent').isNotEmpty;

/// 消息作者名。
String discAuthorName(DiscJson m) => discText(m, 'authorName');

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

/// 与服务端 EarliestBotChatKey 对齐：在存在 botId 非空的直聊时仅从中选取最早创建的一条，
/// 确保「主聊天」不被未绑 botId 的飞书同事私聊顶替，且始终排在第一位；同时间或无时间时按默认标题与 key 稳定决胜。
String botPrimaryChatKey(List<DiscJson> chats, String botName) {
  if (chats.isEmpty) return '';
  final trimmedBot = botName.trim();
  final hasBotId = chats.any((c) => discText(c, 'botId').isNotEmpty);
  bool isDefault(DiscJson c) {
    final t = discText(c, 'title').trim();
    return t.isEmpty || (trimmedBot.isNotEmpty && t == trimmedBot);
  }

  bool before(DiscJson a, DiscJson b) {
    if (hasBotId) {
      final aHas = discText(a, 'botId').isNotEmpty;
      final bHas = discText(b, 'botId').isNotEmpty;
      if (aHas != bHas) return aHas;
    }
    final atA = DateTime.tryParse(discText(a, 'createdAt'));
    final atB = DateTime.tryParse(discText(b, 'createdAt'));
    if (atA != null && atB != null && !atA.isAtSameMomentAs(atB)) {
      return atA.isBefore(atB);
    }
    if ((atA != null) != (atB != null)) {
      return atA != null;
    }
    final defA = isDefault(a);
    final defB = isDefault(b);
    if (defA != defB) return defA;
    return discText(a, 'key').compareTo(discText(b, 'key')) < 0;
  }

  var earliest = chats.first;
  for (var i = 1; i < chats.length; i++) {
    if (before(chats[i], earliest)) {
      earliest = chats[i];
    }
  }
  return discText(earliest, 'key');
}

/// 机器人名下子行的展示标题：主聊天恒定显示「主聊天」，其余尚未命名的新建并行会话显示「新会话」。
String botChatDisplayTitle(
  DiscJson chat, {
  required String botName,
  required String primaryKey,
  required String mainLabel,
  required String untitledLabel,
}) {
  final key = discText(chat, 'key');
  if (primaryKey.isNotEmpty && key == primaryKey) return mainLabel;
  final t = discText(chat, 'title').trim();
  if (t.isNotEmpty && t != botName.trim()) return t;
  return untitledLabel;
}

/// 从 bot.chat.list 的单项提取聚合在该机器人名下的运行中任务终端。
List<DiscJson> botTasksOf(DiscJson item) => discList(
  item['tasks'],
).where((t) => discText(t, 'terminalId').isNotEmpty).toList();

/// 判断机器人子树下的任务终端是否由定时任务触发（对齐桌面端 isScheduleBotTask）。
bool isScheduleBotTask({
  String? scheduleId,
  String? taskTitle,
  required String title,
}) {
  if (scheduleId != null && scheduleId.trim().isNotEmpty) return true;
  if (taskTitle != null && taskTitle.trim().startsWith('[Schedule]')) {
    return true;
  }
  return title.trim().startsWith('[Schedule]');
}

/// 剥离定时任务标题前冗余的 "[Schedule]" 前缀；剥完为空时保留原文（对齐桌面端 stripScheduleTitlePrefix）。
String stripScheduleTitlePrefix(String title) {
  final s = title.trim();
  if (!s.startsWith('[Schedule]')) return s;
  final rest = s.substring('[Schedule]'.length).trim();
  return rest.isNotEmpty ? rest : s;
}

/// 返回讨论摘要最近活动时间（优先最后一条消息时间，其次创建时间）。
DateTime? discSummaryTime(DiscJson disc) {
  final last = discMap(disc['last']);
  final raw = discText(last, 'createdAt').isNotEmpty
      ? discText(last, 'createdAt')
      : discText(disc, 'createdAt');
  if (raw.isEmpty) return null;
  return DateTime.tryParse(raw)?.toLocal();
}

/// 消息窗口与讨论版本分开：读旧历史时只更新状态，不把新增消息拼到旧页后面。
class DiscussionState extends ChangeNotifier {
  DiscussionState(this.call, this.room);
  final DiscCall call;
  final String room;
  DiscJson discussion = {};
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
