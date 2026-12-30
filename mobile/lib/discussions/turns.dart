import 'models.dart';

/// 移动端与桌面端同源的视图层回合投影器（无框极简分隔线 + 右人左机）。
/// 保持 ListView 扁平按行虚拟化，避免把一整轮塞进单个超长 item 影响滚底与 locate 精准定位。
class DiscTurnSummary {
  const DiscTurnSummary({
    required this.index,
    required this.key,
    required this.promptId,
    required this.title,
    this.sender = '',
    required this.createdAt,
    required this.fromLark,
    this.silent = false,
    required this.starred,
    required this.attention,
    required this.active,
    required this.statusKind,
    required this.duration,
    this.msgIds = const [],
  });

  final int index;
  final String key;
  final String promptId;
  final String title;
  final String sender;
  final String createdAt;
  final bool fromLark;
  final bool silent;
  final bool starred;
  final bool attention;
  final bool active;
  final String statusKind; // done | active | wait | fail | silent | ''
  final String duration;
  final List<String> msgIds;
}

enum DiscFeedItemKind {
  older,
  newer,
  turnDivider,
  chatterGroup,
  silentGroup,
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
    this.silentTurns = const [],
    this.msgIds = const [],
    this.syntheticQuote,
    this.supersededDrafts = const [],
  });

  final DiscFeedItemKind kind;
  final String key;
  final DiscJson? msg;
  final DiscTurnSummary? turn;
  final List<DiscJson> execs;
  final List<DiscJson> chatterMsgs;
  final List<DiscTurnSummary> silentTurns;
  final List<String> msgIds;
  final FeishuDisplayQuote? syntheticQuote;
  final List<DiscJson> supersededDrafts;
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
    this.targetId = '',
    this.msgId = '',
    required this.author,
    required this.title,
    required this.text,
  });

  final String targetId;
  final String msgId;
  final String author;
  final String title;
  final String text;
}

class FeishuDisplayMsg {
  const FeishuDisplayMsg({
    required this.fromFeishu,
    required this.body,
    this.hasPersona = false,
    this.isOwnerPersona = false,
    this.isGateRetry = false,
    this.sender = '',
    this.quote,
  });

  final bool fromFeishu;
  final bool hasPersona;
  final bool isOwnerPersona;
  final bool isGateRetry;
  final String sender;
  final FeishuDisplayQuote? quote;
  final String body;
}

String _extractFeishuMetaSender(String head) {
  var inner = head.trim();
  if (inner.startsWith('[Feishu ')) {
    inner = inner.substring('[Feishu '.length);
  }
  if (inner.endsWith(']')) {
    inner = inner.substring(0, inner.length - 1);
  }
  inner = inner.trim();
  if (inner.isEmpty) return '';
  final match = RegExp(r'(?:^|[ \t])sender=').firstMatch(inner);
  if (match == null) return '';
  final rawVal = inner.substring(match.end);
  if (rawVal.isEmpty || rawVal.startsWith(' ') || rawVal.startsWith('\t')) {
    return '';
  }
  var val = rawVal;
  final nextField = RegExp(r'[ \t]+[a-z_]+=').firstMatch(val);
  if (nextField != null) {
    val = val.substring(0, nextField.start);
  }
  val = val.trim();
  if (val.isEmpty || val.contains('=')) return '';
  if ((val.startsWith('ou_') ||
          val.startsWith('on_') ||
          val.startsWith('cli_')) &&
      !val.contains(RegExp(r'\s')) &&
      val.length >= 12) {
    return '';
  }
  return val;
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

final _feishuBracketImgRe = RegExp(r'\[Image:\s*img_[^\]]+\]');
final _feishuMdImgRe = RegExp(r'!\[[^\]]{0,48}\]\(img_[^)]{1,128}\)');

String _replaceFeishuImageTokens(String s, String repl) {
  if (!s.contains('img_')) return s;
  return s
      .replaceAll(_feishuBracketImgRe, repl)
      .replaceAll(_feishuMdImgRe, repl);
}

/// 当消息已附带图片附件时，剥离正文里冗余的裸图片占位行，避免附件图上方再多一行占位文本。
String stripFeishuImagePlaceholders(String raw) {
  final stripped = _replaceFeishuImageTokens(raw, '');
  final kept = <String>[];
  for (final line in stripped.split('\n')) {
    final tl = line.trim();
    if (tl.isEmpty || tl == '🖼 image') continue;
    kept.add(line);
  }
  return kept.join('\n').trim();
}

/// 判断飞书自主分流轮次的回复是否为静默哨兵（与桌面端及后端 gateway 保持一致）。
bool isDiscNoReplyBody(String body) {
  var s = body.trim();
  while (s.startsWith('`') && s.endsWith('`') && s.length >= 2) {
    s = s.substring(1, s.length - 1).trim();
  }
  if (s.isEmpty) return false;
  final u = s.toUpperCase();
  if (u == 'NO_REPLY' || u == 'NO_REPLY.' || u == 'NO_REPLY。') return true;
  for (final sep in const [':', '：', ' -', ' (', '（', '\n']) {
    if (u.startsWith('NO_REPLY$sep')) return true;
  }
  return false;
}

String _cleanFeishuInlineTags(String raw) {
  var s = raw;
  if (s.contains('<p>') || s.contains('</p>')) {
    s = s
        .replaceAll('</p><p>', '\n')
        .replaceAll('<p>', '')
        .replaceAll('</p>', '');
  }
  s = _replaceFeishuImageTokens(s, '🖼 image');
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

(String, bool, bool) _stripFeishuUserPersonaBlock(String s) {
  final nl = s.indexOf('\n');
  if (nl < 0) return ('', false, true);
  var rest = s.substring(nl + 1).replaceFirst(RegExp(r'^[\r\n]+'), '');
  var isOwnerPersona = false;
  while (rest.isNotEmpty) {
    final idx = rest.indexOf('\n');
    final line = idx >= 0 ? rest.substring(0, idx) : rest;
    final tl = line.trim();
    if (tl.startsWith('The incoming message is ') ||
        tl.startsWith('Draft a concise plain-text Feishu reply ') ||
        tl.startsWith('If colleagues are chatting with each other')) {
      if (tl.startsWith(
        'The incoming message is a direct instruction from the local owner',
      )) {
        isOwnerPersona = true;
      }
      if (idx < 0) return ('', isOwnerPersona, true);
      rest = rest.substring(idx + 1).replaceFirst(RegExp(r'^[\r\n]+'), '');
      continue;
    }
    break;
  }
  rest = rest.replaceFirst(RegExp(r'^[\r\n]+'), '');
  if (rest.startsWith('<user_chat_style')) {
    final endTag = rest.indexOf('</user_chat_style>');
    if (endTag < 0) {
      return (rest, isOwnerPersona, false);
    }
    rest = rest
        .substring(endTag + '</user_chat_style>'.length)
        .replaceFirst(RegExp(r'^[\r\n]+'), '');
  }
  return (rest, isOwnerPersona, true);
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
  var hasPersona = false;
  var isOwnerPersona = false;
  var isGateRetry = false;
  var sender = '';
  FeishuDisplayQuote? quote;
  while (s.startsWith('[Feishu ') &&
      !s.startsWith('[Feishu User Persona Mode]')) {
    final nl = s.indexOf('\n');
    if (nl < 0) {
      fromFeishu = true;
      if (sender.isEmpty) sender = _extractFeishuMetaSender(s);
      s = '';
      break;
    }
    final head = s.substring(0, nl).trim();
    if (head.endsWith(']')) {
      fromFeishu = true;
      if (sender.isEmpty) sender = _extractFeishuMetaSender(head);
      s = s.substring(nl + 1).replaceFirst(RegExp(r'^[\r\n]+'), '');
    } else {
      break;
    }
  }
  while (true) {
    s = s.replaceFirst(RegExp(r'^[\r\n]+'), '');
    if (s.startsWith('[Feishu User Persona Mode]')) {
      fromFeishu = true;
      hasPersona = true;
      final (next, ownerPersona, ok) = _stripFeishuUserPersonaBlock(s);
      if (ownerPersona) {
        isOwnerPersona = true;
      }
      if (ok) {
        s = next;
        continue;
      }
      break;
    }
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
  final trimmed = s.trim();
  if (trimmed.startsWith('[stop-slop gate retry ')) {
    isGateRetry = true;
  }
  s = _cleanFeishuInlineTags(trimmed);
  if (s.isEmpty && !fromFeishu) {
    return FeishuDisplayMsg(fromFeishu: false, body: raw.trim(), quote: quote);
  }
  return FeishuDisplayMsg(
    fromFeishu: fromFeishu,
    hasPersona: hasPersona,
    isOwnerPersona: isOwnerPersona,
    isGateRetry: isGateRetry,
    sender: sender,
    body: s,
    quote: quote,
  );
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
  return _firstCleanLineRaw(parsed.fromFeishu ? parsed.body : raw);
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
  DiscJson live = const {},
  DiscJson progress = const {},
  String self = '',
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
  final execLiveWaiting = <String>{
    for (final x in executions)
      if (discText(x, 'id').isNotEmpty &&
          !execHasPerm.contains(discText(x, 'id')) &&
          const {'starting', 'running'}.contains(discText(x, 'state')) &&
          (self.isEmpty || discMine(x, self)) &&
          (discText(live, discText(x, 'worker')) == 'waiting' ||
              discMap(progress[discText(x, 'id')])['waiting'] == true))
        discText(x, 'id'),
  };

  final allExecsByMsg = <String, List<DiscJson>>{};
  for (final x in executions) {
    final mid = discText(x, 'message');
    if (mid.isNotEmpty) {
      (allExecsByMsg[mid] ??= <DiscJson>[]).add(x);
    }
  }

  List<DiscJson> execsForMsg(DiscJson m) {
    final list = executions
        .where((x) => !superseded.contains(discText(x, 'id')))
        .where((x) => x['message'] == m['id'] || x['id'] == m['execution'])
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

  bool isChatterCandidate(DiscJson m) {
    if (m['kind'] != 'user' ||
        discMap(m['card']).isNotEmpty ||
        m['keyAt'] != null ||
        !isDiscLarkPeerMessage(m)) {
      return false;
    }
    if (discTargets(m).isNotEmpty) return false;
    return execsForMsg(m).isEmpty;
  }

  final entries =
      <
        ({
          int turnIdx,
          bool isTurnPrompt,
          bool isNoReply,
          bool superseded,
          List<DiscFeedItem> items,
        })
      >[];
  final turns = <DiscTurnSummary>[];
  final tHasReply = <bool>[];
  final tAllNoReply = <bool>[];
  final tHasNonReplySub = <bool>[];
  final tHasDraftAttach = <bool>[];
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
        isTurnPrompt: false,
        isNoReply: false,
        superseded: false,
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
      final ids = [for (final cm in snap) discText(cm, 'id')];
      final list = <DiscFeedItem>[
        DiscFeedItem(
          kind: DiscFeedItemKind.chatterGroup,
          key: gid,
          chatterMsgs: snap,
          msgIds: ids,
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
      entries.add((
        turnIdx: -1,
        isTurnPrompt: false,
        isNoReply: false,
        superseded: false,
        items: list,
      ));
    }
    chatterBuf.clear();
  }

  for (var i = 0; i < messages.length; i++) {
    final m = messages[i];
    final id = discText(m, 'id');
    final kind = discText(m, 'kind');
    if (isChatterCandidate(m)) {
      chatterBuf.add(m);
      continue;
    }
    flushChatter();

    if (discMap(m['card']).isNotEmpty &&
        kind == 'user' &&
        execsForMsg(m).isEmpty) {
      entries.add((
        turnIdx: -1,
        isTurnPrompt: false,
        isNoReply: false,
        superseded: false,
        items: [DiscFeedItem(kind: DiscFeedItemKind.message, key: id, msg: m)],
      ));
      continue;
    }

    if (kind == 'reply' || kind == 'question' || kind == 'delegate') {
      var tidx = execToTurn[discText(m, 'execution')];
      tidx ??= turnByMsg[discText(m, 'quote')];
      if (tidx != null) {
        final t = turns[tidx];
        final starred = t.starred || m['keyAt'] != null;
        var attention = t.attention;
        var statusKind = t.statusKind;
        var isNoReply = false;
        var isSuperseded = false;
        if (kind == 'question') {
          tHasNonReplySub[tidx] = true;
          final qid = discText(m, 'question');
          if (qid.isNotEmpty) qToTurn[qid] = tidx;
          final ex = execById[discText(m, 'execution')];
          if (!answeredQuestions.contains(qid) && ex?['state'] == 'waiting') {
            attention = true;
            statusKind = 'wait';
          }
        } else if (kind == 'delegate') {
          tHasNonReplySub[tidx] = true;
        }
        if (kind == 'reply') {
          if (discText(m, 'outcome') == 'failed') {
            attention = true;
            statusKind = 'fail';
          }
          final hasExtra =
              discList(m['attachments']).isNotEmpty ||
              m['hasReport'] == true ||
              discMap(m['card']).isNotEmpty;
          if (hasExtra) tHasDraftAttach[tidx] = true;
          isNoReply =
              discText(m, 'outcome') != 'failed' &&
              !hasExtra &&
              isDiscNoReplyBody(discText(m, 'body'));
          final xid = discText(m, 'execution');
          isSuperseded =
              xid.isNotEmpty &&
              superseded.contains(xid) &&
              !isNoReply &&
              m['keyAt'] == null;
          if (!tHasReply[tidx]) {
            tHasReply[tidx] = true;
            tAllNoReply[tidx] = isNoReply;
          } else if (!isNoReply) {
            tAllNoReply[tidx] = false;
          }
        }
        turns[tidx] = DiscTurnSummary(
          index: t.index,
          key: t.key,
          promptId: t.promptId,
          title: t.title,
          sender: t.sender,
          createdAt: t.createdAt,
          fromLark: t.fromLark,
          silent: t.silent,
          starred: starred,
          attention: attention,
          active: t.active,
          statusKind: statusKind,
          duration: t.duration,
          msgIds: [...t.msgIds, id],
        );
        entries.add((
          turnIdx: tidx,
          isTurnPrompt: false,
          isNoReply: isNoReply,
          superseded: isSuperseded,
          items: [
            DiscFeedItem(kind: DiscFeedItemKind.message, key: id, msg: m),
          ],
        ));
        continue;
      }
      entries.add((
        turnIdx: -1,
        isTurnPrompt: false,
        isNoReply: false,
        superseded: false,
        items: [DiscFeedItem(kind: DiscFeedItemKind.message, key: id, msg: m)],
      ));
      continue;
    }

    if (kind == 'answer') {
      final tidx = qToTurn[discText(m, 'question')];
      if (tidx != null) {
        tHasNonReplySub[tidx] = true;
        final t = turns[tidx];
        turns[tidx] = DiscTurnSummary(
          index: t.index,
          key: t.key,
          promptId: t.promptId,
          title: t.title,
          sender: t.sender,
          createdAt: t.createdAt,
          fromLark: t.fromLark,
          silent: t.silent,
          starred: t.starred || m['keyAt'] != null,
          attention: t.attention,
          active: t.active,
          statusKind: t.statusKind,
          duration: t.duration,
          msgIds: [...t.msgIds, id],
        );
        entries.add((
          turnIdx: tidx,
          isTurnPrompt: false,
          isNoReply: false,
          superseded: false,
          items: [
            DiscFeedItem(kind: DiscFeedItemKind.message, key: id, msg: m),
          ],
        ));
        continue;
      }
    }

    final parsed = parseFeishuDisplayBody(discText(m, 'body'));
    if (kind == 'user' && parsed.isGateRetry && turns.isNotEmpty) {
      var parentIdx = turns.length - 1;
      for (var ei = entries.length - 1; ei >= 0; ei--) {
        final e = entries[ei];
        if (e.turnIdx >= 0 &&
            e.items.length == 1 &&
            e.items.first.kind == DiscFeedItemKind.message &&
            e.items.first.msg?['kind'] == 'reply' &&
            !e.isNoReply) {
          parentIdx = e.turnIdx;
          if (e.items.first.msg?['keyAt'] == null) {
            entries[ei] = (
              turnIdx: e.turnIdx,
              isTurnPrompt: e.isTurnPrompt,
              isNoReply: e.isNoReply,
              superseded: true,
              items: e.items,
            );
          }
          break;
        }
      }
      final mx = discText(m, 'execution');
      if (mx.isNotEmpty) execToTurn[mx] = parentIdx;
      for (final ax in allExecsByMsg[id] ?? const <DiscJson>[]) {
        final axid = discText(ax, 'id');
        if (axid.isNotEmpty) execToTurn[axid] = parentIdx;
      }
      final pt = turns[parentIdx];
      turns[parentIdx] = DiscTurnSummary(
        index: pt.index,
        key: pt.key,
        promptId: pt.promptId,
        title: pt.title,
        sender: pt.sender,
        createdAt: pt.createdAt,
        fromLark: pt.fromLark,
        silent: pt.silent,
        starred: pt.starred,
        attention: pt.attention,
        active: pt.active,
        statusKind: pt.statusKind,
        duration: pt.duration,
        msgIds: [...pt.msgIds, id],
      );
      continue;
    }

    // 人类指令开启新回合
    final xs = execsForMsg(m);
    final tidx = turns.length;
    final leftExecs = <DiscJson>[];
    var attention = false;
    var active = false;
    var statusKind = '';
    var duration = '';
    final mx = discText(m, 'execution');
    if (mx.isNotEmpty) execToTurn[mx] = tidx;
    for (final ax in allExecsByMsg[id] ?? const <DiscJson>[]) {
      final axid = discText(ax, 'id');
      if (axid.isNotEmpty) execToTurn[axid] = tidx;
    }
    for (final x in xs) {
      final xid = discText(x, 'id');
      if (xid.isNotEmpty) execToTurn[xid] = tidx;
      if (needsLeftExecRow(x)) leftExecs.add(x);
      if (duration.isEmpty) duration = _execDurationPure(x);
      final st = discText(x, 'state');
      switch (st) {
        case 'running' || 'starting':
          active = true;
          if (execHasPerm.contains(xid) || execLiveWaiting.contains(xid)) {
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
    final sender = discAuthorName(m).trim().isNotEmpty
        ? discAuthorName(m).trim()
        : parsed.sender;
    final summary = DiscTurnSummary(
      index: tidx + 1,
      key: id,
      promptId: id,
      title: _firstLinePlain(discText(m, 'body')),
      sender: sender,
      createdAt: discText(m, 'createdAt'),
      fromLark: isDiscLarkPeerMessage(m) || parsed.fromFeishu,
      starred: m['keyAt'] != null,
      attention: attention,
      active: active,
      statusKind: statusKind,
      duration: duration,
      msgIds: [id],
    );
    turns.add(summary);
    tHasReply.add(false);
    tAllNoReply.add(false);
    tHasNonReplySub.add(false);
    tHasDraftAttach.add(false);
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
    entries.add((
      turnIdx: tidx,
      isTurnPrompt: true,
      isNoReply: false,
      superseded: false,
      items: list,
    ));
  }
  flushChatter();

  final turnHasFinalReply = List<bool>.filled(turns.length, false);
  final turnSupersededDrafts = List<List<DiscJson>>.generate(
    turns.length,
    (_) => <DiscJson>[],
  );
  for (var i = 0; i < turns.length; i++) {
    final t = turns[i];
    if (t.fromLark &&
        !t.active &&
        !t.attention &&
        !t.starred &&
        !tHasNonReplySub[i] &&
        !tHasDraftAttach[i] &&
        tHasReply[i] &&
        tAllNoReply[i]) {
      turns[i] = DiscTurnSummary(
        index: t.index,
        key: t.key,
        promptId: t.promptId,
        title: t.title,
        sender: t.sender,
        createdAt: t.createdAt,
        fromLark: t.fromLark,
        silent: true,
        starred: t.starred,
        attention: t.attention,
        active: t.active,
        statusKind: 'silent',
        duration: t.duration,
        msgIds: t.msgIds,
      );
    }
  }
  for (final e in entries) {
    if (e.turnIdx < 0 ||
        e.items.length != 1 ||
        e.items.first.kind != DiscFeedItemKind.message ||
        e.items.first.msg?['kind'] != 'reply') {
      continue;
    }
    if (e.superseded) {
      turnSupersededDrafts[e.turnIdx].add(e.items.first.msg!);
    } else if (!e.isNoReply) {
      turnHasFinalReply[e.turnIdx] = true;
    }
  }

  final out = <DiscFeedItem>[
    if (more) const DiscFeedItem(kind: DiscFeedItemKind.older, key: 'older'),
  ];
  final silentBuf = <({int turnIdx, List<DiscFeedItem> items})>[];
  var lastVisualTurn = -1;
  final attachedDrafts = List<bool>.filled(turns.length, false);

  void flushSilent() {
    if (silentBuf.isEmpty) return;
    final first = turns[silentBuf.first.turnIdx];
    final gid = 'silent-${first.promptId}';
    final grpTurns = [for (final se in silentBuf) turns[se.turnIdx]];
    final grpMsgIds = [for (final t in grpTurns) ...t.msgIds];
    out.add(
      DiscFeedItem(
        kind: DiscFeedItemKind.silentGroup,
        key: gid,
        silentTurns: grpTurns,
        msgIds: grpMsgIds,
      ),
    );
    if (expandedChatter.contains(gid)) {
      for (final se in silentBuf) {
        for (final it in se.items) {
          if (it.kind == DiscFeedItemKind.turnDivider) {
            out.add(
              DiscFeedItem(
                kind: DiscFeedItemKind.turnDivider,
                key: it.key,
                turn: turns[se.turnIdx],
              ),
            );
          } else {
            out.add(it);
          }
        }
      }
    }
    silentBuf.clear();
    lastVisualTurn = -1;
  }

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
    if (e.turnIdx >= 0 && turns[e.turnIdx].silent) {
      if (e.isNoReply) continue;
      if (e.isTurnPrompt) {
        silentBuf.add((turnIdx: e.turnIdx, items: e.items));
        continue;
      }
    }
    if (e.turnIdx >= 0 && e.superseded && turnHasFinalReply[e.turnIdx]) {
      continue;
    }
    flushSilent();
    for (final it in e.items) {
      if (it.kind == DiscFeedItemKind.turnDivider && e.turnIdx >= 0) {
        out.add(
          DiscFeedItem(
            kind: DiscFeedItemKind.turnDivider,
            key: it.key,
            turn: turns[e.turnIdx],
          ),
        );
      } else if (it.kind == DiscFeedItemKind.message &&
          e.turnIdx >= 0 &&
          (it.msg?['kind'] == 'reply' || it.msg?['kind'] == 'question')) {
        List<DiscJson> drafts = const [];
        if (it.msg?['kind'] == 'reply' &&
            !attachedDrafts[e.turnIdx] &&
            turnSupersededDrafts[e.turnIdx].isNotEmpty) {
          drafts = turnSupersededDrafts[e.turnIdx];
          attachedDrafts[e.turnIdx] = true;
        }
        FeishuDisplayQuote? synQ;
        if (discText(it.msg ?? {}, 'quote').isEmpty &&
            lastVisualTurn != e.turnIdx) {
          final t = turns[e.turnIdx];
          final author = t.sender.isNotEmpty
              ? '#${t.index} · ${t.sender}'
              : '#${t.index}';
          synQ = FeishuDisplayQuote(
            targetId: t.promptId,
            author: author,
            title: '',
            text: t.title,
          );
        }
        out.add(
          DiscFeedItem(
            kind: it.kind,
            key: it.key,
            msg: it.msg,
            syntheticQuote: synQ,
            supersededDrafts: drafts,
          ),
        );
      } else {
        out.add(it);
      }
    }
    lastVisualTurn = e.turnIdx >= 0 ? e.turnIdx : -1;
  }
  flushSilent();
  if (moreAfter) {
    out.add(const DiscFeedItem(kind: DiscFeedItemKind.newer, key: 'newer'));
  }
  return DiscFeedProjection(items: out, turns: turns);
}
