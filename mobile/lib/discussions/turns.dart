import 'models.dart';

/// 移动端与桌面端同源的视图层回合投影器（无框极简分隔线 + 右人左机）。
/// 保持 ListView 扁平按行虚拟化，避免把一整轮塞进单个超长 item 影响滚底与 locate 精准定位。
class DiscTurnSummary {
  const DiscTurnSummary({
    required this.index,
    required this.key,
    required this.promptId,
    required this.title,
    required this.createdAt,
    required this.fromLark,
    required this.starred,
    required this.attention,
    required this.active,
    required this.statusKind,
    required this.duration,
  });

  final int index;
  final String key;
  final String promptId;
  final String title;
  final String createdAt;
  final bool fromLark;
  final bool starred;
  final bool attention;
  final bool active;
  final String statusKind; // done | active | wait | fail | ''
  final String duration;
}

enum DiscFeedItemKind {
  older,
  newer,
  turnDivider,
  chatterGroup,
  execLeft,
  message,
}

class DiscFeedItem {
  const DiscFeedItem({
    required this.kind,
    required this.key,
    this.msg,
    this.turn,
    this.execs = const [],
    this.chatterMsgs = const [],
  });

  final DiscFeedItemKind kind;
  final String key;
  final DiscJson? msg;
  final DiscTurnSummary? turn;
  final List<DiscJson> execs;
  final List<DiscJson> chatterMsgs;
}

bool isDiscLarkPeerMessage(DiscJson m) =>
    discText(m, 'authorId').startsWith('lark:');

/// 左侧泳道：Agent 消息（reply / question / delegate）与第三方飞书只读卡片；
/// 其余人类消息（自己、飞书同事、协作同事）统一归右侧泳道。
bool isDiscAgentSide(DiscJson m) {
  if (discMap(m['card']).isNotEmpty) return true;
  final kind = discText(m, 'kind');
  return kind == 'reply' || kind == 'question' || kind == 'delegate';
}

class FeishuDisplayQuote {
  const FeishuDisplayQuote({
    this.msgId = '',
    required this.author,
    required this.title,
    required this.text,
  });

  final String msgId;
  final String author;
  final String title;
  final String text;
}

class FeishuDisplayMsg {
  const FeishuDisplayMsg({
    required this.fromFeishu,
    required this.body,
    this.quote,
  });

  final bool fromFeishu;
  final FeishuDisplayQuote? quote;
  final String body;
}

String _extractXmlAttr(String tag, String attr) {
  final gt = tag.indexOf('>');
  final head = gt >= 0 ? tag.substring(0, gt) : tag;
  final needle = '$attr="';
  final idx = head.indexOf(needle);
  if (idx < 0) return '';
  final rest = head.substring(idx + needle.length);
  final end = rest.indexOf('"');
  if (end < 0) return '';
  return rest.substring(0, end).trim();
}

String _cleanFeishuInlineTags(String raw) {
  var s = raw;
  if (s.contains('<p>') || s.contains('</p>')) {
    s = s
        .replaceAll('</p><p>', '\n')
        .replaceAll('<p>', '')
        .replaceAll('</p>', '');
  }
  if (!s.contains('<file ') && !s.contains('<image ')) return s.trim();
  return s.replaceAllMapped(RegExp(r'<(file|image)\s+[^>]*/>'), (m) {
    final kind = m.group(1);
    if (kind == 'file') {
      final name = _extractXmlAttr(m.group(0)!, 'name');
      return name.isNotEmpty ? '📎 $name' : '📎 file';
    }
    return '🖼 image';
  }).trim();
}

final _recentGroupItemRe = RegExp(r'\n- \[\d{4}-\d{2}-\d{2} \d{2}:\d{2}\] ');

String? _stripFeishuRecentGroupBlock(String s) {
  final qi = s.indexOf('\n\n[Quoted message ');
  if (qi >= 0) {
    return s.substring(qi + 2).replaceFirst(RegExp(r'^[\r\n]+'), '');
  }
  final matches = _recentGroupItemRe.allMatches(s).toList();
  if (matches.isEmpty) {
    final idx = s.indexOf('\n\n');
    if (idx >= 0) {
      return s.substring(idx + 2).replaceFirst(RegExp(r'^[\r\n]+'), '');
    }
    return null;
  }
  final tail = s.substring(matches.last.end);
  if (tail.contains('<card')) {
    final endCard = tail.indexOf('</card>');
    if (endCard >= 0) {
      final after = tail.substring(endCard + '</card>'.length);
      final nn = after.indexOf('\n\n');
      if (nn >= 0) {
        return after.substring(nn + 2).replaceFirst(RegExp(r'^[\r\n]+'), '');
      }
      return after.replaceFirst(RegExp(r'^[\r\n]+'), '');
    }
  }
  final ell = tail.indexOf('…\n\n');
  if (ell >= 0) {
    return tail
        .substring(ell + '…\n\n'.length)
        .replaceFirst(RegExp(r'^[\r\n]+'), '');
  }
  final nn = tail.indexOf('\n\n');
  if (nn >= 0) {
    return tail.substring(nn + 2).replaceFirst(RegExp(r'^[\r\n]+'), '');
  }
  return null;
}

String _firstForwardedSummary(String s) {
  for (final rawLine in s.split('\n')) {
    final line = rawLine.trim();
    if (line.isEmpty || line.startsWith('[20') || line.startsWith('<')) {
      continue;
    }
    return line;
  }
  return '';
}

/// 剥离飞书入站给 Agent 的信封元信息（`[Feishu ...]` / `[Auto-triage]` / `[Recent group messages ...]` / `[Quoted message ...]` / `<card>` / `<forwarded_messages>`），
/// 仅作用于前端展示，不改动远端原始消息。
FeishuDisplayMsg parseFeishuDisplayBody(String raw) {
  var s = raw.trim();
  if (s.isEmpty) {
    return const FeishuDisplayMsg(fromFeishu: false, body: '');
  }
  var fromFeishu = false;
  FeishuDisplayQuote? quote;
  while (s.startsWith('[Feishu ')) {
    final nl = s.indexOf('\n');
    if (nl < 0) {
      fromFeishu = true;
      s = '';
      break;
    }
    if (s.substring(0, nl).trim().endsWith(']')) {
      fromFeishu = true;
      s = s.substring(nl + 1).replaceFirst(RegExp(r'^[\r\n]+'), '');
    } else {
      break;
    }
  }
  while (true) {
    s = s.replaceFirst(RegExp(r'^[\r\n]+'), '');
    if (s.startsWith('[Auto-triage]')) {
      final idx = s.indexOf('\n\n');
      if (idx >= 0) {
        s = s.substring(idx + 2).replaceFirst(RegExp(r'^[\r\n]+'), '');
        continue;
      }
      break;
    }
    if (s.startsWith('[Recent group messages')) {
      final stripped = _stripFeishuRecentGroupBlock(s);
      if (stripped != null) {
        s = stripped;
        continue;
      }
      break;
    }
    if (s.startsWith('[Quoted message ')) {
      final nl = s.indexOf('\n');
      if (nl < 0) break;
      final head = s.substring(0, nl).trim();
      var rest = s.substring(nl + 1).replaceFirst(RegExp(r'^[\r\n]+'), '');
      final inner = head
          .replaceFirst('[Quoted message ', '')
          .replaceFirst(RegExp(r'\]$'), '');
      final parts = inner.split('·');
      final rawId = parts.isNotEmpty ? parts[0].trim() : '';
      final msgId = rawId.startsWith('om_') ? rawId : '';
      final author = parts.length >= 2 ? parts[1].trim() : '';
      if (rest.startsWith('<card')) {
        final endTag = rest.indexOf('</card>');
        if (endTag >= 0) {
          final cardChunk = rest.substring(0, endTag);
          final title = _extractXmlAttr(cardChunk, 'title');
          var text = _extractXmlAttr(cardChunk, 'subtitle');
          if (text.isEmpty) {
            final gt = cardChunk.indexOf('>');
            if (gt >= 0) {
              text = _firstCleanLineRaw(cardChunk.substring(gt + 1));
            }
          }
          quote = FeishuDisplayQuote(
            msgId: msgId,
            author: author,
            title: title,
            text: text,
          );
          s = rest
              .substring(endTag + '</card>'.length)
              .replaceFirst(RegExp(r'^[\r\n]+'), '');
          continue;
        }
      }
      if (rest.startsWith('<forwarded_messages')) {
        final endTag = rest.indexOf('</forwarded_messages>');
        if (endTag >= 0) {
          final chunk = rest.substring(0, endTag);
          final gt = chunk.indexOf('>');
          final text = gt >= 0
              ? _firstForwardedSummary(chunk.substring(gt + 1))
              : '';
          quote = FeishuDisplayQuote(
            msgId: msgId,
            author: author,
            title: '',
            text: text,
          );
          s = rest
              .substring(endTag + '</forwarded_messages>'.length)
              .replaceFirst(RegExp(r'^[\r\n]+'), '');
          continue;
        }
      }
      final ell = rest.indexOf('…\n\n');
      if (ell >= 0) {
        quote = FeishuDisplayQuote(
          msgId: msgId,
          author: author,
          title: '',
          text: _firstCleanLineRaw(rest.substring(0, ell)),
        );
        s = rest
            .substring(ell + '…\n\n'.length)
            .replaceFirst(RegExp(r'^[\r\n]+'), '');
        continue;
      }
      final idx = rest.indexOf('\n\n');
      if (idx >= 0) {
        quote = FeishuDisplayQuote(
          msgId: msgId,
          author: author,
          title: '',
          text: _firstCleanLineRaw(rest.substring(0, idx)),
        );
        s = rest.substring(idx + 2).replaceFirst(RegExp(r'^[\r\n]+'), '');
        continue;
      }
      break;
    }
    break;
  }
  s = _cleanFeishuInlineTags(s.trim());
  if (s.isEmpty && !fromFeishu) {
    return FeishuDisplayMsg(fromFeishu: false, body: raw.trim(), quote: quote);
  }
  return FeishuDisplayMsg(fromFeishu: fromFeishu, body: s, quote: quote);
}

String _firstCleanLineRaw(String raw) {
  for (final rawLine in raw.split('\n')) {
    final line = rawLine
        .trim()
        .replaceFirst(RegExp(r'^[#>\-*`\s]+'), '')
        .trim();
    if (line.isNotEmpty && line != '---') return line;
  }
  return '';
}

String _firstLinePlain(String raw) {
  final parsed = parseFeishuDisplayBody(raw);
  return _firstCleanLineRaw(parsed.body.isNotEmpty ? parsed.body : raw);
}

String _execDurationPure(DiscJson x) {
  final started = DateTime.tryParse(discText(x, 'startedAt'));
  if (started == null) return '';
  final st = discText(x, 'state');
  final ended = DateTime.tryParse(discText(x, 'endedAt'));
  if (ended != null && !ended.isBefore(started)) {
    return discFormatDuration(ended.difference(started));
  }
  if (const {'starting', 'running', 'waiting'}.contains(st)) {
    return discFormatDuration(DateTime.now().difference(started));
  }
  return '';
}

class DiscFeedProjection {
  const DiscFeedProjection({required this.items, required this.turns});
  final List<DiscFeedItem> items;
  final List<DiscTurnSummary> turns;
}

DiscFeedProjection buildDiscFeedItems({
  required List<DiscJson> messages,
  required List<DiscJson> executions,
  required List<DiscJson> permissions,
  required bool more,
  required bool moreAfter,
  required String filter,
  required Set<String> expandedChatter,
}) {
  final superseded = <String>{
    for (final x in executions)
      if (discText(x, 'retryOf').isNotEmpty) discText(x, 'retryOf'),
  };
  final visibleReplies = <String>{
    for (final m in messages)
      if (m['kind'] == 'reply' && discText(m, 'execution').isNotEmpty)
        discText(m, 'execution'),
  };
  final answeredQuestions = <String>{
    for (final m in messages)
      if (m['kind'] == 'answer' && discText(m, 'question').isNotEmpty)
        discText(m, 'question'),
  };
  final execById = <String, DiscJson>{
    for (final x in executions)
      if (discText(x, 'id').isNotEmpty) discText(x, 'id'): x,
  };
  final execHasPerm = <String>{
    for (final p in permissions)
      if (discText(p, 'execId').isNotEmpty) discText(p, 'execId'),
  };

  List<DiscJson> execsForMsg(int at, DiscJson m) {
    final list = executions
        .where((x) => !superseded.contains(discText(x, 'id')))
        .where((x) => x['message'] == m['id'] || x['id'] == m['execution'])
        .where(
          (x) => !messages
              .skip(at + 1)
              .any((later) => later['execution'] == x['id']),
        )
        .toList();
    final targets = discTargets(m);
    if (targets.length > 1 && list.length > 1) {
      final order = <String, int>{
        for (var i = 0; i < targets.length; i++) discText(targets[i], 'id'): i,
      };
      list.sort(
        (a, b) => (order[discText(a, 'member')] ?? targets.length).compareTo(
          order[discText(b, 'member')] ?? targets.length,
        ),
      );
    }
    return list;
  }

  bool needsLeftExecRow(DiscJson x) {
    final st = discText(x, 'state');
    if (st == 'merged') return false;
    if (st == 'done' && visibleReplies.contains(discText(x, 'id'))) {
      return false;
    }
    return true;
  }

  bool isChatterCandidate(int at, DiscJson m) {
    if (m['kind'] != 'user' ||
        discMap(m['card']).isNotEmpty ||
        m['keyAt'] != null ||
        !isDiscLarkPeerMessage(m)) {
      return false;
    }
    if (discTargets(m).isNotEmpty) return false;
    return execsForMsg(at, m).isEmpty;
  }

  final entries = <({int turnIdx, List<DiscFeedItem> items})>[];
  final turns = <DiscTurnSummary>[];
  final execToTurn = <String, int>{};
  final qToTurn = <String, int>{};
  final turnByMsg = <String, int>{};

  final chatterBuf = <DiscJson>[];
  void flushChatter() {
    if (chatterBuf.isEmpty) return;
    if (chatterBuf.length == 1) {
      final cm = chatterBuf.first;
      entries.add((
        turnIdx: -1,
        items: [
          DiscFeedItem(
            kind: DiscFeedItemKind.message,
            key: discText(cm, 'id'),
            msg: cm,
          ),
        ],
      ));
    } else {
      final gid = 'chatter-${discText(chatterBuf.first, 'id')}';
      final snap = List<DiscJson>.of(chatterBuf);
      final list = <DiscFeedItem>[
        DiscFeedItem(
          kind: DiscFeedItemKind.chatterGroup,
          key: gid,
          chatterMsgs: snap,
        ),
      ];
      if (expandedChatter.contains(gid)) {
        for (final cm in snap) {
          list.add(
            DiscFeedItem(
              kind: DiscFeedItemKind.message,
              key: discText(cm, 'id'),
              msg: cm,
            ),
          );
        }
      }
      entries.add((turnIdx: -1, items: list));
    }
    chatterBuf.clear();
  }

  for (var i = 0; i < messages.length; i++) {
    final m = messages[i];
    final id = discText(m, 'id');
    final kind = discText(m, 'kind');
    if (isChatterCandidate(i, m)) {
      chatterBuf.add(m);
      continue;
    }
    flushChatter();

    if (discMap(m['card']).isNotEmpty &&
        kind == 'user' &&
        execsForMsg(i, m).isEmpty) {
      entries.add((
        turnIdx: -1,
        items: [DiscFeedItem(kind: DiscFeedItemKind.message, key: id, msg: m)],
      ));
      continue;
    }

    if (kind == 'reply' || kind == 'question' || kind == 'delegate') {
      var tidx = execToTurn[discText(m, 'execution')];
      tidx ??= turnByMsg[discText(m, 'quote')];
      if (tidx != null) {
        var t = turns[tidx];
        var starred = t.starred || m['keyAt'] != null;
        var attention = t.attention;
        var statusKind = t.statusKind;
        if (kind == 'question') {
          final qid = discText(m, 'question');
          if (qid.isNotEmpty) qToTurn[qid] = tidx;
          final ex = execById[discText(m, 'execution')];
          if (!answeredQuestions.contains(qid) && ex?['state'] == 'waiting') {
            attention = true;
            statusKind = 'wait';
          }
        }
        if (kind == 'reply' && discText(m, 'outcome') == 'failed') {
          attention = true;
          statusKind = 'fail';
        }
        turns[tidx] = DiscTurnSummary(
          index: t.index,
          key: t.key,
          promptId: t.promptId,
          title: t.title,
          createdAt: t.createdAt,
          fromLark: t.fromLark,
          starred: starred,
          attention: attention,
          active: t.active,
          statusKind: statusKind,
          duration: t.duration,
        );
        entries.add((
          turnIdx: tidx,
          items: [
            DiscFeedItem(kind: DiscFeedItemKind.message, key: id, msg: m),
          ],
        ));
        continue;
      }
      entries.add((
        turnIdx: -1,
        items: [DiscFeedItem(kind: DiscFeedItemKind.message, key: id, msg: m)],
      ));
      continue;
    }

    if (kind == 'answer') {
      final tidx = qToTurn[discText(m, 'question')];
      if (tidx != null) {
        if (m['keyAt'] != null && !turns[tidx].starred) {
          final t = turns[tidx];
          turns[tidx] = DiscTurnSummary(
            index: t.index,
            key: t.key,
            promptId: t.promptId,
            title: t.title,
            createdAt: t.createdAt,
            fromLark: t.fromLark,
            starred: true,
            attention: t.attention,
            active: t.active,
            statusKind: t.statusKind,
            duration: t.duration,
          );
        }
        entries.add((
          turnIdx: tidx,
          items: [
            DiscFeedItem(kind: DiscFeedItemKind.message, key: id, msg: m),
          ],
        ));
        continue;
      }
    }

    // 人类指令开启新回合
    final xs = execsForMsg(i, m);
    final tidx = turns.length;
    final leftExecs = <DiscJson>[];
    var attention = false;
    var active = false;
    var statusKind = '';
    var duration = '';
    for (final x in xs) {
      final xid = discText(x, 'id');
      if (xid.isNotEmpty) execToTurn[xid] = tidx;
      if (needsLeftExecRow(x)) leftExecs.add(x);
      if (duration.isEmpty) duration = _execDurationPure(x);
      final st = discText(x, 'state');
      switch (st) {
        case 'running' || 'starting':
          active = true;
          if (execHasPerm.contains(xid)) {
            attention = true;
            statusKind = 'wait';
          } else if (statusKind != 'wait') {
            statusKind = 'active';
          }
        case 'waiting' || 'held' || 'blocked':
          attention = true;
          statusKind = 'wait';
        case 'failed' || 'interrupted' || 'revoked' || 'stopped':
          attention = true;
          statusKind = 'fail';
        case 'queued':
          if (statusKind.isEmpty) statusKind = 'wait';
        case 'done':
          if (statusKind.isEmpty) statusKind = 'done';
      }
    }
    final summary = DiscTurnSummary(
      index: tidx + 1,
      key: id,
      promptId: id,
      title: _firstLinePlain(discText(m, 'body')),
      createdAt: discText(m, 'createdAt'),
      fromLark: isDiscLarkPeerMessage(m),
      starred: m['keyAt'] != null,
      attention: attention,
      active: active,
      statusKind: statusKind,
      duration: duration,
    );
    turns.add(summary);
    turnByMsg[id] = tidx;

    final list = <DiscFeedItem>[
      DiscFeedItem(
        kind: DiscFeedItemKind.turnDivider,
        key: 'tdiv-$id',
        turn: summary,
      ),
      DiscFeedItem(kind: DiscFeedItemKind.message, key: id, msg: m),
      if (leftExecs.isNotEmpty)
        DiscFeedItem(
          kind: DiscFeedItemKind.execLeft,
          key: 'execleft-$id',
          msg: m,
          execs: leftExecs,
        ),
    ];
    entries.add((turnIdx: tidx, items: list));
  }
  flushChatter();

  final out = <DiscFeedItem>[
    if (more) const DiscFeedItem(kind: DiscFeedItemKind.older, key: 'older'),
  ];
  for (final e in entries) {
    if (filter.isNotEmpty) {
      if (e.turnIdx < 0) {
        if (filter == 'starred' &&
            e.items.length == 1 &&
            e.items.first.kind == DiscFeedItemKind.message &&
            e.items.first.msg?['keyAt'] != null) {
          out.add(e.items.first);
        }
        continue;
      }
      final t = turns[e.turnIdx];
      if (filter == 'attention' && !t.attention) continue;
      if (filter == 'starred' && !t.starred) continue;
    }
    for (final it in e.items) {
      if (it.kind == DiscFeedItemKind.turnDivider && e.turnIdx >= 0) {
        out.add(
          DiscFeedItem(
            kind: DiscFeedItemKind.turnDivider,
            key: it.key,
            turn: turns[e.turnIdx],
          ),
        );
      } else {
        out.add(it);
      }
    }
  }
  if (moreAfter) {
    out.add(const DiscFeedItem(kind: DiscFeedItemKind.newer, key: 'newer'));
  }
  return DiscFeedProjection(items: out, turns: turns);
}
