part of 'room.dart';

/// 消息行和它下面的执行状态。和桌面一致：自己的话靠右、不铺底；Agent 和别人的话靠左，
/// 名字在上；已经结束的执行收成一行小字。
extension _MessageViews on _DiscussionRoomState {
  /// 收集本讨论中已确认的主人本机资料名与飞书实名（用于兼容早期 authorName 为空的旧消息）。
  Set<String> _knownOwnerNames(String selfId) {
    final names = <String>{};
    final selfName = discText(ownProfile, 'name').trim().toLowerCase();
    if (selfName.isNotEmpty) names.add(selfName);
    for (final row in state.messages) {
      if (row['kind'] != 'user' && row['kind'] != 'answer') continue;
      final rowAuthorId = discText(row, 'authorId');
      if (rowAuthorId.startsWith('lark:')) continue;
      if (rowAuthorId.isNotEmpty &&
          selfId.isNotEmpty &&
          rowAuthorId != selfId) {
        continue;
      }
      final rowName = discAuthorName(row).trim().toLowerCase();
      if (rowName.isEmpty) continue;
      final pfRow = parseFeishuDisplayBody(discText(row, 'body'));
      if (!pfRow.hasPersona || pfRow.isOwnerPersona) {
        names.add(rowName);
      }
    }
    return names;
  }

  /// 自己发的话（发言、回答）：作者是本机的人。
  /// 对齐桌面端：现行飞书网关对外部同事写 `authorId = "lark:..."`，对主人写 `authorId = selfId` 与飞书实名 `authorName`；
  /// 因此 `!otherId && !pf.hasPersona` 且 `authorName` 非空时直接认定为主人（不被 macOS 本机名与飞书实名差异误判为同事）；
  /// 仅对早期 `authorName` 为空的旧消息比对 `ownProfile.name` 及同讨论已确认的主人飞书实名。
  bool own(DiscJson m, {FeishuDisplayMsg? parsedFeishu}) {
    final author = discText(m, 'authorId');
    final selfId = widget.self.isNotEmpty
        ? widget.self
        : discText(state.discussion, 'host');
    final otherId =
        author.isNotEmpty &&
        (author.startsWith('lark:') || (selfId.isNotEmpty && author != selfId));
    final pf = parsedFeishu ?? parseFeishuDisplayBody(discText(m, 'body'));
    var legacyPeer = false;
    if (!otherId && pf.fromFeishu && !pf.isGateRetry && !pf.isOwnerPersona) {
      if (pf.hasPersona) {
        legacyPeer = true;
      } else if (discAuthorName(m).trim().isEmpty && pf.sender.isNotEmpty) {
        final ownerNames = _knownOwnerNames(selfId);
        if (ownerNames.isNotEmpty &&
            !ownerNames.contains(pf.sender.trim().toLowerCase())) {
          legacyPeer = true;
        }
      }
    }
    return !otherId &&
        !legacyPeer &&
        (m['kind'] == 'user' || m['kind'] == 'answer');
  }

  /// 问题下面一排按钮（选项、回答）共用的尺寸。
  ButtonStyle get answerStyle => FilledButton.styleFrom(
    minimumSize: const Size(0, 34),
    padding: const EdgeInsets.symmetric(horizontal: 16),
    tapTargetSize: MaterialTapTargetSize.shrinkWrap,
  );

  String stamp(DiscJson m) {
    final time = DateTime.tryParse(discText(m, 'createdAt'))?.toLocal();
    if (time == null) return '';
    final now = DateTime.now();
    final l = context.l10n;
    final h24 = use24Hour(context);
    return time.year == now.year &&
            time.month == now.month &&
            time.day == now.day
        ? clockTime(l, time, h24: h24)
        : monthDayTime(l, time, h24: h24);
  }

  /// 一条消息下应展示的执行列表：过滤已被重试替代的旧轮次与已落到后续回复上的轮次，按消息目标顺序排列。
  List<DiscJson> execsFor(DiscJson m) {
    final at = state.messages.indexOf(m);
    final superseded = <String>{
      for (final x in state.executions)
        if (discText(x, 'retryOf').isNotEmpty) discText(x, 'retryOf'),
    };
    final list = state.executions
        .where((x) => !superseded.contains(discText(x, 'id')))
        .where((x) => x['message'] == m['id'] || x['id'] == m['execution'])
        .where(
          (x) => !state.messages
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

  Widget turnDividerRow(DiscTurnSummary t) {
    // 1:1 机器人直聊（含纯主人飞书 p2p）隐藏普通正常完成轮次的冗余 `#N ✓` 分隔条，仅保留待处理或关键轮次。
    if (isDirectBotChat &&
        t.statusKind == 'done' &&
        !t.starred &&
        !t.attention) {
      return const SizedBox.shrink();
    }
    final c = PosseColors.of(context);
    final l = context.l10n;
    final Color lineColor = switch (t.statusKind) {
      'active' => c.sky.withValues(alpha: 0.4),
      'wait' => c.honey.withValues(alpha: 0.45),
      'fail' => c.danger.withValues(alpha: 0.45),
      _ => c.line,
    };
    final (String stText, Color stFg, Color stBg) = switch (t.statusKind) {
      'done' => (
        t.duration.isNotEmpty ? '✓ ${t.duration}' : '✓',
        c.sage,
        c.soft(c.sage),
      ),
      'active' => (
        t.duration.isNotEmpty ? '● ${t.duration}' : '●',
        c.sky,
        c.soft(c.sky),
      ),
      'wait' => ('●', c.honey, c.soft(c.honey)),
      'fail' => ('!', c.danger, c.soft(c.danger)),
      'silent' => (
        t.duration.isNotEmpty
            ? '${l.discTurnSilent} · ${t.duration}'
            : l.discTurnSilent,
        c.faint,
        c.wash,
      ),
      _ => ('', c.muted, Colors.transparent),
    };
    return Padding(
      key: ValueKey('tdiv-${t.key}'),
      padding: const EdgeInsets.fromLTRB(14, 12, 14, 4),
      child: Row(
        children: [
          Container(width: 12, height: 1, color: lineColor),
          const SizedBox(width: 6),
          Text(
            l.discTurnIndex(t.index),
            style: mono(Fs.tiny, color: c.faint),
          ),
          if (t.fromLark) ...[
            const SizedBox(width: 6),
            pill(l.discLarkSource, c.sky),
          ],
          if (t.starred) ...[
            const SizedBox(width: 4),
            ReiconView(Reicons.star, size: Ic.inline - 2, color: c.honey),
          ],
          if (stText.isNotEmpty) ...[
            const SizedBox(width: 6),
            Container(
              padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
              decoration: BoxDecoration(
                color: stBg,
                borderRadius: BorderRadius.circular(Rd.pill),
              ),
              child: Text(
                stText,
                style: TextStyle(
                  fontSize: Fs.tiny,
                  fontWeight: Fw.medium,
                  color: stFg,
                ),
              ),
            ),
          ],
          const SizedBox(width: 8),
          Expanded(child: Container(height: 1, color: lineColor)),
        ],
      ),
    );
  }

  Widget chatterGroupRow(DiscFeedItem item) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final open = expandedChatter.contains(item.key);
    return Padding(
      key: ValueKey(item.key),
      padding: const EdgeInsets.fromLTRB(16, 4, 16, 4),
      child: Align(
        alignment: Alignment.centerRight,
        child: InkWell(
          borderRadius: BorderRadius.circular(Rd.pill),
          onTap: () => update(() {
            if (open) {
              expandedChatter.remove(item.key);
            } else {
              expandedChatter.add(item.key);
            }
          }),
          child: Container(
            padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 4),
            decoration: BoxDecoration(
              color: c.card,
              borderRadius: BorderRadius.circular(Rd.pill),
              border: Border.all(color: c.sky.withValues(alpha: 0.35)),
            ),
            child: Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                Text(
                  l.discChatterSynced(item.chatterMsgs.length),
                  style: TextStyle(
                    fontSize: Fs.small,
                    fontWeight: Fw.medium,
                    color: c.sky,
                  ),
                ),
                const SizedBox(width: 6),
                Text(
                  open ? l.discChatterCollapse : l.discChatterExpand,
                  style: TextStyle(fontSize: Fs.tiny, color: c.muted),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }

  Widget silentGroupRow(DiscFeedItem item) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final open = expandedChatter.contains(item.key);
    return Padding(
      key: ValueKey(item.key),
      padding: const EdgeInsets.fromLTRB(16, 4, 16, 4),
      child: Align(
        alignment: Alignment.centerRight,
        child: InkWell(
          borderRadius: BorderRadius.circular(Rd.pill),
          onTap: () => update(() {
            if (open) {
              expandedChatter.remove(item.key);
            } else {
              expandedChatter.add(item.key);
            }
          }),
          child: Container(
            padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 4),
            decoration: BoxDecoration(
              color: c.card,
              borderRadius: BorderRadius.circular(Rd.pill),
              border: Border.all(color: c.line),
            ),
            child: Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                Text(
                  l.discSilentSkipped(item.silentTurns.length),
                  style: TextStyle(
                    fontSize: Fs.small,
                    fontWeight: Fw.medium,
                    color: c.muted,
                  ),
                ),
                const SizedBox(width: 6),
                Text(
                  open ? l.discChatterCollapse : l.discChatterExpand,
                  style: TextStyle(fontSize: Fs.tiny, color: c.faint),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }

  /// 归位到左侧全宽泳道的 Agent 执行行（彻底取代旧版挤在用户右侧气泡下方的执行块）。
  Widget agentExecRow(DiscJson msg, List<DiscJson> xs) {
    if (xs.isEmpty) return const SizedBox.shrink();
    final first = xs.first;
    final member = state.members
        .where((m) => m['id'] == first['member'])
        .firstOrNull;
    final agentName = discText(member ?? first, 'agent');
    final displayName = discText(member ?? {}, 'name');
    final c = PosseColors.of(context);
    return Padding(
      key: ValueKey('execleft-${discText(msg, 'id')}'),
      padding: const EdgeInsets.fromLTRB(16, 4, 32, 8),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          if (displayName.isNotEmpty)
            Padding(
              padding: const EdgeInsets.only(bottom: 4),
              child: Row(
                children: [
                  AgentTile(agent: agentName, size: _avatar),
                  const SizedBox(width: 6),
                  Flexible(
                    child: Text(
                      displayName,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        fontSize: Fs.small,
                        fontWeight: Fw.medium,
                        color: c.text,
                      ),
                    ),
                  ),
                ],
              ),
            ),
          for (final x in xs)
            Padding(
              padding: const EdgeInsets.only(top: 4),
              child: execution(x, false),
            ),
        ],
      ),
    );
  }

  /// 补齐移动端回复底部的真实交付物条（改动文件芯片 + 测试结果徽章）与已裁决审批回显。
  Widget replyDeliverableAndPermEcho(DiscJson m) {
    final execId = discText(m, 'execution');
    if (execId.isEmpty) return const SizedBox.shrink();
    final x = state.executions
        .where((e) => discText(e, 'id') == execId)
        .firstOrNull;
    if (x == null) return const SizedBox.shrink();
    final c = PosseColors.of(context);
    final l = context.l10n;
    final deliv = discMap(x['deliverable']);
    final files = discList(deliv['files']);
    final tests = discList(deliv['tests']);
    final rPerms = _resolvedPermsForExec(x);
    if (files.isEmpty && tests.isEmpty && rPerms.isEmpty) {
      return const SizedBox.shrink();
    }
    return Padding(
      padding: const EdgeInsets.only(top: 6),
      child: Wrap(
        spacing: 6,
        runSpacing: 6,
        crossAxisAlignment: WrapCrossAlignment.center,
        children: [
          for (final f in files.take(6))
            if (discText(f, 'path').isNotEmpty)
              Container(
                padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 2),
                decoration: BoxDecoration(
                  color: c.card,
                  borderRadius: BorderRadius.circular(Rd.small),
                  border: Border.all(color: c.line),
                ),
                child: Text(
                  discText(f, 'path').split('/').last,
                  style: mono(Fs.tiny, color: c.accent),
                ),
              ),
          for (final tr in tests.take(3))
            Builder(
              builder: (_) {
                final st = discText(tr, 'status');
                final ok = st == 'passed';
                final fail = st == 'failed';
                final fg = ok ? c.sage : (fail ? c.danger : c.muted);
                final bg = ok
                    ? c.soft(c.sage)
                    : (fail ? c.soft(c.danger) : c.wash);
                final lbl = ok
                    ? l.discTestPassed
                    : (fail ? l.discTestFailed : discText(tr, 'command'));
                return Container(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 8,
                    vertical: 2,
                  ),
                  decoration: BoxDecoration(
                    color: bg,
                    borderRadius: BorderRadius.circular(Rd.small),
                  ),
                  child: Text(
                    lbl,
                    style: TextStyle(
                      fontSize: Fs.tiny,
                      fontWeight: Fw.medium,
                      color: fg,
                    ),
                  ),
                );
              },
            ),
          for (final rp in rPerms.take(3)) _resolvedPermChip(rp),
        ],
      ),
    );
  }

  List<DiscJson> _resolvedPermsForExec(DiscJson x) {
    final workerId = discText(x, 'worker');
    if (workerId.isEmpty || state.resolvedPermissions.isEmpty) return const [];
    final started = DateTime.tryParse(discText(x, 'startedAt'));
    final ended = DateTime.tryParse(discText(x, 'endedAt'));
    return state.resolvedPermissions.where((rp) {
      if (discText(rp, 'worker') != workerId) return false;
      final at = DateTime.tryParse(discText(rp, 'createdAt'));
      if (at != null &&
          started != null &&
          at.isBefore(started.subtract(const Duration(seconds: 2)))) {
        return false;
      }
      if (at != null &&
          ended != null &&
          at.isAfter(ended.add(const Duration(seconds: 2)))) {
        return false;
      }
      return true;
    }).toList();
  }

  Widget _resolvedPermChip(DiscJson rp) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final behavior = discText(rp, 'behavior');
    final rawSrc = discText(rp, 'source');
    final session = rawSrc.endsWith(':session');
    final cleanSrc = session
        ? rawSrc.substring(0, rawSrc.length - ':session'.length)
        : rawSrc;
    final srcLabel = switch (cleanSrc) {
      'desktop' => l.discPermSourceDesktop,
      'mobile' => l.discPermSourceMobile,
      'feishu' => l.discPermSourceFeishu,
      _ => '',
    };
    final deny = behavior == 'deny';
    final statusLabel = deny
        ? l.discPermResolvedDeny
        : (session ? l.discPermResolvedAllowSession : l.discPermResolvedAllow);
    final fg = deny ? c.danger : c.sage;
    final tool = discText(rp, 'tool');
    final txt = [
      if (tool.isNotEmpty) tool,
      statusLabel,
      if (srcLabel.isNotEmpty) srcLabel,
    ].join(' · ');
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 2),
      decoration: BoxDecoration(
        color: c.soft(fg),
        borderRadius: BorderRadius.circular(Rd.small),
      ),
      child: Text(
        txt,
        style: TextStyle(fontSize: Fs.tiny, fontWeight: Fw.medium, color: fg),
      ),
    );
  }

  /// 返回回复对应已完成轮次的耗时；不足 10 秒返回 null。
  Duration? replyWorkedDuration(DiscJson m) {
    if (m['kind'] != 'reply') return null;
    final execId = discText(m, 'execution');
    if (execId.isEmpty) return null;
    final x = state.executions
        .where((e) => discText(e, 'id') == execId)
        .firstOrNull;
    if (x == null) return null;
    final started = DateTime.tryParse(discText(x, 'startedAt'));
    final ended = DateTime.tryParse(discText(x, 'endedAt'));
    if (started == null || ended == null || ended.isBefore(started)) {
      return null;
    }
    final dur = ended.difference(started);
    return dur.inSeconds >= 10 ? dur : null;
  }

  /// 当回复对应轮次耗时 >= 10 秒时，在回复下方居中绘制轻分割线「── 用时 XXs ──」。
  Widget replyDurationDivider(DiscJson m) {
    final dur = replyWorkedDuration(m);
    if (dur == null) return const SizedBox.shrink();
    final c = PosseColors.of(context);
    final label = context.l10n.chatWorkedDuration(discFormatDuration(dur));
    return Padding(
      padding: const EdgeInsets.only(top: 10),
      child: Row(
        children: [
          Expanded(child: Divider(height: 1, color: c.line)),
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 10),
            child: Text(
              label,
              style: TextStyle(fontSize: Fs.tiny, color: c.faint),
            ),
          ),
          Expanded(child: Divider(height: 1, color: c.line)),
        ],
      ),
    );
  }

  Widget message(
    DiscJson m, {
    FeishuDisplayQuote? syntheticQuote,
    List<DiscJson> supersededDrafts = const [],
  }) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final directBot = isDirectBotChat;
    final agentSide = isDiscAgentSide(m);
    final rawBody = discText(m, 'body');
    final parsedFeishu = !agentSide
        ? parseFeishuDisplayBody(rawBody)
        : FeishuDisplayMsg(fromFeishu: false, body: rawBody);
    final mine = own(m, parsedFeishu: parsedFeishu);
    final isPeerHuman = !agentSide && !mine;
    // 方案 A：仅房主自己右对齐，飞书同事/协作者与机器人统一左对齐；第三方飞书卡片铺满宽度。
    final rightAligned = !agentSide && mine;
    final hasAtts = discList(m['attachments']).isNotEmpty;
    var body = parsedFeishu.fromFeishu ? parsedFeishu.body : rawBody;
    if (!agentSide && hasAtts) {
      body = stripFeishuImagePlaceholders(body);
    }
    final larkPeer = isDiscLarkPeerMessage(m) || parsedFeishu.fromFeishu;
    final displayAuthor = discAuthorName(m).trim().isNotEmpty
        ? discAuthorName(m).trim()
        : parsedFeishu.sender;
    final activeQuote =
        parsedFeishu.quote ??
        (discText(m, 'quote').isEmpty ? syntheticQuote : null);
    final xs = agentSide ? execsFor(m) : const <DiscJson>[];
    final canAnswer =
        writable &&
        m['kind'] == 'question' &&
        answering != discText(m, 'question') &&
        pending == null &&
        execsFor(m)
            .any((x) => x['state'] == 'waiting' && discMine(x, widget.self)) &&
        !state.messages.any(
          (r) => r['kind'] == 'answer' && r['question'] == m['question'],
        );
    final cardMap = discMap(m['card']);
    final cardView = cardMap.isNotEmpty ? externalCardView(m, cardMap) : null;
    final align = rightAligned
        ? CrossAxisAlignment.end
        : CrossAxisAlignment.start;
    final tags = [
      for (final t in discTargets(m))
        if (discText(t, 'name').isNotEmpty) discText(t, 'name'),
    ];
    final msgId = discText(m, 'id');
    final draftOpen = expandedDrafts.contains(msgId);
    final timeLabel = stamp(m);
    void taskTapHandler(String taskId) {
      unawaited(
        openTaskById(
          context,
          widget.api.model,
          taskId,
          fallbackWorktreeId: discText(state.discussion, 'workspaceId'),
          onNotice: (msg) => update(() => error = msg),
        ),
      );
    }
    // 卡片 2.0 头像与作者/时间行上移卡片上方；同事左对齐顶行 [头像] 姓名 · 时间（无冗余「飞书群」标签）；
    // 1:1 机器人直聊不画头像头行；房主不画头像头行。
    final showTopHeader =
        cardView != null || isPeerHuman;
    final topHeader = showTopHeader
        ? Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              avatar(
                m,
                fallbackName: displayAuthor,
                forcePeer: isPeerHuman,
              ),
              const SizedBox(width: 6),
              Flexible(
                child: Text(
                  displayAuthor.isNotEmpty ? displayAuthor : discAuthorName(m),
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(
                    fontSize: Fs.small,
                    fontWeight: Fw.medium,
                    color: c.text,
                  ),
                ),
              ),
              if (m['keyAt'] != null) ...[
                const SizedBox(width: 4),
                ReiconView(Reicons.star, size: Ic.inline, color: c.honey),
              ],
              if (timeLabel.isNotEmpty) ...[
                const SizedBox(width: 6),
                Text(
                  '· $timeLabel',
                  style: TextStyle(fontSize: Fs.tiny, color: c.faint),
                ),
              ],
            ],
          )
        : null;
    final showBotCardHeader = !directBot && agentSide && cardView == null;
    final bodyContent = Column(
      crossAxisAlignment: align,
      children: [
        if (discText(m, 'quote').isNotEmpty || activeQuote != null)
          Padding(
            padding: const EdgeInsets.only(bottom: 6),
            child: quoted(discText(m, 'quote'), feishuQuote: activeQuote),
          ),
        if (supersededDrafts.isNotEmpty)
          Padding(
            padding: const EdgeInsets.only(bottom: 6),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                GestureDetector(
                  onTap: () => update(() {
                    if (draftOpen) {
                      expandedDrafts.remove(msgId);
                    } else {
                      expandedDrafts.add(msgId);
                    }
                  }),
                  child: Text(
                    draftOpen ? l.discGateRetryDraftHide : l.discGateRetryDraft,
                    style: TextStyle(fontSize: Fs.tiny, color: c.muted),
                  ),
                ),
                if (draftOpen)
                  for (final dr in supersededDrafts)
                    Container(
                      margin: const EdgeInsets.only(top: 4),
                      padding: const EdgeInsets.all(8),
                      decoration: BoxDecoration(
                        color: c.wash,
                        borderRadius: BorderRadius.circular(Rd.small),
                      ),
                      child: Text(
                        discText(dr, 'body').trim(),
                        style: TextStyle(fontSize: Fs.small, color: c.muted),
                      ),
                    ),
              ],
            ),
          ),
        if (tags.isNotEmpty && !directBot)
          Padding(
            padding: const EdgeInsets.only(bottom: 6),
            child: Wrap(
              spacing: 6,
              runSpacing: 4,
              children: [for (final t in tags) pill('@$t', c.accent)],
            ),
          ),
        if (cardView != null)
          cardView
        else if (body.trim().isNotEmpty)
          // 不包 SelectionArea：长按整条消息出引用、标为关键、记入记忆、复制，选字会抢走长按
          MarkdownView(
            body,
            style: TextStyle(fontSize: Fs.body, height: Lh.read, color: c.text),
            onTapTaskId: taskTapHandler,
          ),
        if (discList(m['attachments']).isNotEmpty || m['hasReport'] == true)
          Padding(
            padding: const EdgeInsets.only(top: 6),
            child: Wrap(
              spacing: 8,
              runSpacing: 8,
              alignment: rightAligned
                  ? WrapAlignment.end
                  : WrapAlignment.start,
              children: [
                for (final a in discList(m['attachments'])) attachment(m, a),
                if (m['hasReport'] == true)
                  fileChip(
                    Reicons.documentText,
                    context.l10n.discReport,
                    '',
                    () => report(m),
                  ),
              ],
            ),
          ),
      ],
    );

    final horizontalPad = cardView != null
        ? const EdgeInsets.fromLTRB(16, 8, 16, 8)
        : rightAligned
        ? const EdgeInsets.fromLTRB(_ownIndent, 8, 16, 8)
        : directBot
        ? const EdgeInsets.fromLTRB(16, 8, 16, 8)
        : const EdgeInsets.fromLTRB(16, 8, 32, 8);

    return GestureDetector(
      key: ValueKey(m['id']),
      behavior: HitTestBehavior.opaque,
      onLongPress: () => messageActions(m),
      child: Padding(
        padding: horizontalPad,
        child: Column(
          crossAxisAlignment: align,
          children: [
            if (topHeader != null) ...[
              topHeader,
              const SizedBox(height: 6),
            ],
            if (rightAligned) ...[
              // 房主右对齐中性无描边气泡（无头像头行）
              Container(
                padding: const EdgeInsets.symmetric(
                  horizontal: 12,
                  vertical: 8,
                ),
                decoration: BoxDecoration(
                  color: c.ownerBubble,
                  borderRadius: const BorderRadius.only(
                    topLeft: Radius.circular(Rd.card),
                    topRight: Radius.circular(Rd.small),
                    bottomLeft: Radius.circular(Rd.card),
                    bottomRight: Radius.circular(Rd.card),
                  ),
                ),
                child: bodyContent,
              ),
              if (!directBot &&
                  (m['keyAt'] != null ||
                      (larkPeer && displayAuthor.isNotEmpty)))
                Padding(
                  padding: const EdgeInsets.only(top: 4),
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      if (m['keyAt'] != null) ...[
                        ReiconView(
                          Reicons.star,
                          size: Ic.inline,
                          color: c.honey,
                        ),
                        const SizedBox(width: 4),
                      ],
                      if (larkPeer && displayAuthor.isNotEmpty) ...[
                        Text(
                          displayAuthor,
                          style: TextStyle(fontSize: Fs.tiny, color: c.faint),
                        ),
                        if (timeLabel.isNotEmpty) const SizedBox(width: 4),
                      ],
                      if (timeLabel.isNotEmpty)
                        Text(
                          timeLabel,
                          style: TextStyle(fontSize: Fs.tiny, color: c.faint),
                        ),
                    ],
                  ),
                ),
            ] else if (isPeerHuman)
              // 同事左对齐柔蓝气泡
              Container(
                padding: const EdgeInsets.symmetric(
                  horizontal: 12,
                  vertical: 8,
                ),
                decoration: BoxDecoration(
                  color: c.soft(c.sky),
                  borderRadius: const BorderRadius.only(
                    topLeft: Radius.circular(Rd.small),
                    topRight: Radius.circular(Rd.card),
                    bottomLeft: Radius.circular(Rd.card),
                    bottomRight: Radius.circular(Rd.card),
                  ),
                  border: Border.all(color: c.sky.withValues(alpha: 0.22)),
                ),
                child: bodyContent,
              )
            else if (cardView != null)
              bodyContent
            else if (directBot) ...[
              // 1:1 机器人直聊无边框 Markdown 正文（与活跃会话同构）
              bodyContent,
              if (m['kind'] == 'reply') replyDeliverableAndPermEcho(m),
            ] else
              // 飞书群/多人会话机器人轻中性表面卡片（botCard + 细线描边 + 轻圆角）
              Container(
                width: double.infinity,
                padding: const EdgeInsets.all(12),
                decoration: BoxDecoration(
                  color: c.botCard,
                  borderRadius: BorderRadius.circular(Rd.input),
                  border: Border.all(color: c.line),
                ),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    if (showBotCardHeader) ...[
                      Row(
                        children: [
                          avatar(m),
                          const SizedBox(width: 6),
                          Flexible(
                            child: Text(
                              discAuthorName(m),
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: TextStyle(
                                fontSize: Fs.small,
                                fontWeight: Fw.medium,
                                color: c.text,
                              ),
                            ),
                          ),
                          if (m['keyAt'] != null) ...[
                            const SizedBox(width: 4),
                            ReiconView(
                              Reicons.star,
                              size: Ic.inline,
                              color: c.honey,
                            ),
                          ],
                          if (timeLabel.isNotEmpty) ...[
                            const SizedBox(width: 6),
                            Text(
                              '· $timeLabel',
                              style: TextStyle(
                                fontSize: Fs.tiny,
                                color: c.faint,
                              ),
                            ),
                          ],
                        ],
                      ),
                      const SizedBox(height: 8),
                    ],
                    bodyContent,
                    if (m['kind'] == 'reply') replyDeliverableAndPermEcho(m),
                  ],
                ),
              ),
            if (cardView != null && m['kind'] == 'reply')
              replyDeliverableAndPermEcho(m),
            if (m['kind'] == 'reply') replyDurationDivider(m),
            if (canAnswer)
              Padding(
                padding: const EdgeInsets.only(top: 8),
                child:
                    m['multi'] == true && discStrings(m['choices']).isNotEmpty
                    ? multiChoicePanel(m, c)
                    : Wrap(
                        spacing: 8,
                        runSpacing: 8,
                        children: [
                          for (final (i, choice) in discStrings(
                            m['choices'],
                          ).indexed)
                            FilledButton.tonal(
                              style: answerStyle,
                              onPressed: sending
                                  ? null
                                  : () => answerChoice(m, i),
                              child: Text(choice),
                            ),
                          discStrings(m['choices']).isEmpty
                              ? FilledButton(
                                  style: answerStyle,
                                  onPressed: () => answer(m),
                                  child: Text(context.l10n.discAnswer),
                                )
                              : TextButton(
                                  style: answerStyle,
                                  onPressed: () => answer(m),
                                  child: Text(context.l10n.discAnswer),
                                ),
                        ],
                      ),
              ),
            for (final x in xs)
              Padding(
                padding: const EdgeInsets.only(top: 6),
                child: execution(
                  x,
                  false,
                  showDuration: !(replyWorkedDuration(m) != null &&
                      discText(x, 'id') == discText(m, 'execution')),
                ),
              ),
          ],
        ),
      ),
    );
  }

  /// 多选问题交互区：纵向自绘勾选行（选中用 tint 底 + accent 图标）+ 附言预览 + 提交与补充说明按钮。
  Widget multiChoicePanel(DiscJson m, PosseColors c) {
    final choices = discStrings(m['choices']);
    final question = discText(m, 'question');
    final picked = multiSelected[question] ?? const <int>{};
    final note = (multiNotes[question] ?? '').trim();
    final ready =
        formatMultiAnswer(choices, picked, note).isNotEmpty && !sending;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        for (final (i, choice) in choices.indexed)
          Padding(
            padding: const EdgeInsets.only(bottom: 6),
            child: InkWell(
              borderRadius: BorderRadius.circular(Rd.button),
              onTap: sending ? null : () => toggleMultiChoice(question, i),
              child: Container(
                padding: const EdgeInsets.symmetric(
                  horizontal: 12,
                  vertical: 10,
                ),
                decoration: BoxDecoration(
                  color: picked.contains(i) ? c.tint : c.fill,
                  borderRadius: BorderRadius.circular(Rd.button),
                ),
                child: Row(
                  children: [
                    Container(
                      width: 16,
                      height: 16,
                      alignment: Alignment.center,
                      decoration: BoxDecoration(
                        color: picked.contains(i) ? c.tint : Colors.transparent,
                        borderRadius: BorderRadius.circular(Rd.small),
                        border: Border.all(
                          color: picked.contains(i) ? c.accent : c.line,
                        ),
                      ),
                      child: picked.contains(i)
                          ? ReiconView(
                              Reicons.check,
                              size: Ic.glyph,
                              color: c.accent,
                            )
                          : null,
                    ),
                    const SizedBox(width: 8),
                    Expanded(
                      child: Text(
                        choice,
                        style: TextStyle(
                          fontSize: Fs.body,
                          fontWeight: picked.contains(i) ? Fw.medium : Fw.body,
                          color: picked.contains(i) ? c.accent : c.text,
                        ),
                      ),
                    ),
                  ],
                ),
              ),
            ),
          ),
        if (note.isNotEmpty)
          Padding(
            padding: const EdgeInsets.only(bottom: 8),
            child: InkWell(
              borderRadius: BorderRadius.circular(Rd.button),
              onTap: sending ? null : () => editMultiNote(m),
              child: Container(
                padding: const EdgeInsets.symmetric(
                  horizontal: 12,
                  vertical: 8,
                ),
                decoration: BoxDecoration(
                  color: c.fill,
                  borderRadius: BorderRadius.circular(Rd.button),
                ),
                child: Text(
                  note,
                  style: TextStyle(fontSize: Fs.small, color: c.muted),
                ),
              ),
            ),
          ),
        Wrap(
          spacing: 8,
          runSpacing: 8,
          children: [
            FilledButton(
              style: answerStyle,
              onPressed: ready ? () => answerMulti(m) : null,
              child: Text(context.l10n.discSubmitAnswer),
            ),
            TextButton(
              style: answerStyle,
              onPressed: sending ? null : () => editMultiNote(m),
              child: Text(context.l10n.discMultiAddNote),
            ),
          ],
        ),
      ],
    );
  }

  /// 作者的小头像：Agent 用它的色块，人用他的头像，没有头像画名字的第一个字。
  Widget avatar(
    DiscJson m, {
    String fallbackName = '',
    bool forcePeer = false,
  }) {
    if (discAgentAuthor(m)) {
      return AgentTile(agent: discText(m, 'authorAgent'), size: _avatar);
    }
    final fp = discText(m, 'authorId');
    final selfId = widget.self.isNotEmpty
        ? widget.self
        : discText(state.discussion, 'host');
    if (!forcePeer && fp.isNotEmpty && selfId.isNotEmpty && fp == selfId) {
      return selfAvatar(_avatar);
    }
    final name = discAuthorName(m).trim().isNotEmpty
        ? discAuthorName(m).trim()
        : fallbackName;
    final seed = (forcePeer && (fp.isEmpty || (selfId.isNotEmpty && fp == selfId)))
        ? 'lark:${name.isNotEmpty ? name : 'peer'}'
        : fp;
    return personAvatar(
      seed.isNotEmpty ? {'id': seed} : const {},
      name,
      _avatar,
    );
  }

  Widget personAvatar(DiscJson person, String name, double size) =>
      PersonAvatar(
        call: widget.api.call,
        sha: discText(person, 'avatar'),
        seed: discText(person, 'fp').isNotEmpty
            ? discText(person, 'fp')
            : discText(person, 'id'),
        name: name,
        size: size,
      );

  /// 自己的头像：使用本机用户资料（profile.get）。
  Widget selfAvatar(double size) =>
      personAvatar(ownProfile, discText(ownProfile, 'name'), size);

  Widget pill(String text, Color color) {
    final c = PosseColors.of(context);
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
      decoration: BoxDecoration(
        color: c.soft(color),
        borderRadius: BorderRadius.circular(Rd.small),
      ),
      child: Text(
        text,
        style: TextStyle(fontSize: Fs.small, color: color),
      ),
    );
  }

  /// 引用的那条：作者和开头一行，点一下跳过去。
  Widget quoted(String id, {FeishuDisplayQuote? feishuQuote}) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    var targetId = id;
    if (targetId.isEmpty && feishuQuote != null) {
      if (feishuQuote.targetId.isNotEmpty) {
        targetId = feishuQuote.targetId;
      } else if (feishuQuote.msgId.isNotEmpty) {
        final needle = 'message_id=${feishuQuote.msgId}';
        final found = state.messages
            .where((m) => discText(m, 'body').contains(needle))
            .lastOrNull;
        if (found != null) targetId = discText(found, 'id');
      }
    }
    final q = targetId.isEmpty
        ? null
        : state.messages.where((m) => m['id'] == targetId).firstOrNull;
    var author = feishuQuote?.author ?? '';
    var summary = (feishuQuote?.title.isNotEmpty ?? false)
        ? feishuQuote!.title
        : (feishuQuote?.text ?? '');
    if (q != null) {
      final parsedQ = parseFeishuDisplayBody(discText(q, 'body'));
      if (author.isEmpty) {
        author = discAuthorName(q).trim().isNotEmpty
            ? discAuthorName(q).trim()
            : parsedQ.sender;
      }
      if (summary.isEmpty) {
        summary = plainSnippet(
          parsedQ.fromFeishu ? parsedQ.body : discText(q, 'body'),
        );
      }
    }
    if (summary.isEmpty) summary = l.discQuote;
    final label = author.isNotEmpty
        ? l.discReplyTo(author, summary)
        : l.discReplyPrefix(summary);
    // 单行无竖杠轻底胶囊（对齐方案 A）
    final child = Container(
      padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
      decoration: BoxDecoration(
        color: c.wash,
        borderRadius: BorderRadius.circular(Rd.button),
      ),
      child: Text(
        label,
        maxLines: 1,
        overflow: TextOverflow.ellipsis,
        style: TextStyle(fontSize: Fs.small, color: c.muted),
      ),
    );
    if (targetId.isEmpty) return child;
    return GestureDetector(
      onTap: () => locate(targetId),
      behavior: HitTestBehavior.opaque,
      child: child,
    );
  }

  Widget attachment(DiscJson m, DiscJson a) {
    final image = discText(a, 'type').startsWith('image/');
    if (image) {
      return DiscThumbView(
        key: ValueKey('${m['id']}/${a['id']}'),
        thumbs: thumbs,
        room: widget.room,
        message: discText(m, 'id'),
        attachment: a,
        onTap: () => download(m, a),
        fallback: fileChip(
          Reicons.image,
          discText(a, 'name'),
          formatBytes(discInt(a, 'size')),
          () => download(m, a),
        ),
      );
    }
    return fileChip(
      Reicons.file,
      discText(a, 'name'),
      formatBytes(discInt(a, 'size')),
      () => download(m, a),
    );
  }

  Widget fileChip(
    ReiconData icon,
    String name,
    String size,
    VoidCallback onTap,
  ) {
    final c = PosseColors.of(context);
    return Material(
      color: c.fill,
      borderRadius: BorderRadius.circular(Rd.button),
      child: InkWell(
        borderRadius: BorderRadius.circular(Rd.button),
        onTap: onTap,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              ReiconView(icon, size: Ic.small, color: c.muted),
              const SizedBox(width: 6),
              Flexible(
                child: ConstrainedBox(
                  constraints: const BoxConstraints(maxWidth: 180),
                  child: Text(
                    name,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(fontSize: Fs.small, color: c.text),
                  ),
                ),
              ),
              if (size.isNotEmpty) ...[
                const SizedBox(width: 6),
                Text(
                  size,
                  style: TextStyle(fontSize: Fs.small, color: c.faint),
                ),
              ],
            ],
          ),
        ),
      ),
    );
  }

  String execDuration(DiscJson x) {
    final started = DateTime.tryParse(discText(x, 'startedAt'));
    if (started == null) return '';
    final st = discText(x, 'state');
    if (const {'starting', 'running', 'waiting'}.contains(st)) {
      return discFormatDuration(DateTime.now().difference(started));
    }
    final ended = DateTime.tryParse(discText(x, 'endedAt'));
    if (ended == null || ended.isBefore(started)) return '';
    return discFormatDuration(ended.difference(started));
  }

  bool canShowTrace(DiscJson x) {
    if (!discMine(x, widget.self)) return false;
    final st = discText(x, 'state');
    if (const {'starting', 'running', 'waiting'}.contains(st)) return true;
    final id = discText(x, 'id');
    return discInt(x, 'traceCount') > 0 ||
        discInt(traceCache[id] ?? {}, 'eventCount') > 0;
  }

  /// 进行中本机执行的一行实时进度：优先显示当前工具/命令摘要，其次屏幕状态行，附后台子代理数。
  Widget execProgressLine(DiscJson x, bool mine) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final p = discMap(state.progress[discText(x, 'id')]);
    final tool = discText(p, 'tool');
    final toolInput = discText(p, 'toolInput');
    final phase = discText(p, 'phase');
    final subs = discInt(p, 'subagents');
    if (tool.isEmpty && phase.isEmpty && subs == 0) {
      return const SizedBox.shrink();
    }
    return Padding(
      padding: EdgeInsets.only(left: mine ? 0 : Ic.inline + 6, top: 4),
      child: Wrap(
        spacing: 6,
        runSpacing: 4,
        crossAxisAlignment: WrapCrossAlignment.center,
        children: [
          if (tool.isNotEmpty) ...[
            Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                ReiconView(
                  tool.toLowerCase() == 'bash' || tool.toLowerCase() == 'shell'
                      ? Reicons.terminal
                      : Reicons.code,
                  size: Ic.inline,
                  color: c.muted,
                ),
                const SizedBox(width: 4),
                Flexible(
                  child: Text(
                    tool,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: mono(
                      Fs.small,
                      color: c.text,
                    ).copyWith(fontWeight: Fw.medium),
                  ),
                ),
              ],
            ),
            if (toolInput.isNotEmpty)
              Text(
                toolInput,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: mono(Fs.small, color: c.muted),
              ),
          ] else if (phase.isNotEmpty)
            Text(
              phase,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(fontSize: Fs.small, color: c.muted),
            ),
          if (subs > 0)
            Container(
              padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
              decoration: BoxDecoration(
                color: c.soft(c.accent),
                borderRadius: BorderRadius.circular(Rd.small),
              ),
              child: Text(
                l.discSubagents(subs),
                style: TextStyle(fontSize: Fs.tiny, color: c.accent),
              ),
            ),
        ],
      ),
    );
  }

  /// 仅放行带有效主机的 http/https 外链，防止不可信卡片拉起非网页 scheme。
  Uri? _safeExternalCardUri(String raw) {
    final uri = Uri.tryParse(raw.trim());
    if (uri == null || uri.host.isEmpty) return null;
    final scheme = uri.scheme.toLowerCase();
    if (scheme != 'http' && scheme != 'https') return null;
    return uri;
  }

  Future<void> _openExternalCardUri(Uri uri) async {
    try {
      await launchUrl(uri, mode: LaunchMode.externalApplication);
    } catch (_) {
      // 外部浏览器拉起失败时静默忽略，不打断消息浏览。
    }
  }

  Widget _externalCardLinkChip(
    String label,
    Uri uri, {
    required bool accentBg,
  }) {
    final c = PosseColors.of(context);
    return Material(
      color: accentBg ? c.tint : c.wash,
      borderRadius: BorderRadius.circular(Rd.button),
      child: InkWell(
        borderRadius: BorderRadius.circular(Rd.button),
        onTap: () => unawaited(_openExternalCardUri(uri)),
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              ReiconView(
                Reicons.openExternal,
                size: Ic.inline,
                color: c.accent,
              ),
              const SizedBox(width: 4),
              Flexible(
                child: Text(
                  label,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(fontSize: Fs.small, color: c.accent),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }

  /// 第三方飞书卡片 2.0 只读快照：支持 headerColor 主题色带、标签、横向可滚表格、可折叠面板、只读回调按钮提示与引用排查。
  Widget? externalCardView(DiscJson m, DiscJson card) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final msgId = discText(m, 'id');
    final source = discText(card, 'source').trim();
    final title = discText(card, 'title').trim();
    final subtitle = discText(card, 'subtitle').trim();
    final headerColor = discText(card, 'headerColor').trim();
    final headerTags = discStrings(card['headerTags']);
    final persons = discStrings(card['persons']);
    final tables = discList(card['tables']);
    final panels = discList(card['panels']);
    final disabledActions = discStrings(card['disabledActions']);
    final cardBody = discText(card, 'body').trim();
    final fallback = discText(card, 'fallback').trim();
    final templateId = discText(card, 'templateId').trim();
    final cardId = discText(card, 'cardId').trim();
    final note = discText(card, 'degradeNote').trim();
    final validFields = <(String, String)>[
      for (final f in discList(card['fields']))
        if (discText(f, 'label').trim().isNotEmpty ||
            discText(f, 'value').trim().isNotEmpty)
          (discText(f, 'label').trim(), discText(f, 'value').trim()),
    ];
    final validLinks = <(String, Uri)>[
      for (final lk in discList(card['links']))
        if (_safeExternalCardUri(discText(lk, 'url')) case final uri?)
          (
            discText(lk, 'label').trim().isNotEmpty
                ? discText(lk, 'label').trim()
                : uri.toString(),
            uri,
          ),
    ];
    final messageUri = _safeExternalCardUri(discText(card, 'messageUrl'));
    final hasCardContent =
        title.isNotEmpty ||
        subtitle.isNotEmpty ||
        cardBody.isNotEmpty ||
        validFields.isNotEmpty ||
        tables.isNotEmpty ||
        panels.isNotEmpty ||
        fallback.isNotEmpty ||
        validLinks.isNotEmpty ||
        disabledActions.isNotEmpty ||
        messageUri != null ||
        templateId.isNotEmpty ||
        cardId.isNotEmpty ||
        note.isNotEmpty;
    if (!hasCardContent) return null;

    final Color accentCol = switch (headerColor) {
      'red' || 'carmine' || 'crimson' => c.danger,
      'orange' || 'yellow' || 'wathet_orange' || 'amber' => c.honey,
      'green' || 'turquoise' || 'lime' => c.sage,
      'purple' || 'violet' || 'indigo' => c.plum,
      'grey' || 'gray' || 'neutral' => c.muted,
      _ => c.sky,
    };

    void cardTaskTap(String taskId) {
      unawaited(
        openTaskById(
          context,
          widget.api.model,
          taskId,
          fallbackWorktreeId: discText(state.discussion, 'workspaceId'),
          onNotice: (msg) => update(() => error = msg),
        ),
      );
    }

    final bodySections = <Widget>[];
    if (cardBody.isNotEmpty) {
      bodySections.add(
        MarkdownView(
          cardBody,
          style: TextStyle(fontSize: Fs.small, height: Lh.body, color: c.text),
          onTapTaskId: cardTaskTap,
        ),
      );
    }
    if (persons.isNotEmpty) {
      bodySections.add(
        Wrap(
          spacing: 6,
          runSpacing: 4,
          children: [for (final p in persons) pill('@$p', c.muted)],
        ),
      );
    }
    if (validFields.isNotEmpty) {
      bodySections.add(
        Container(
          width: double.infinity,
          padding: const EdgeInsets.all(8),
          decoration: BoxDecoration(
            color: c.wash,
            borderRadius: BorderRadius.circular(Rd.small),
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            mainAxisSize: MainAxisSize.min,
            children: [
              for (var i = 0; i < validFields.length; i++) ...[
                if (i > 0) const SizedBox(height: 2),
                Text(
                  validFields[i].$1.isNotEmpty && validFields[i].$2.isNotEmpty
                      ? '${validFields[i].$1}: ${validFields[i].$2}'
                      : (validFields[i].$1.isNotEmpty
                            ? validFields[i].$1
                            : validFields[i].$2),
                  style: TextStyle(fontSize: Fs.small, color: c.text),
                ),
              ],
            ],
          ),
        ),
      );
    }
    for (var ti = 0; ti < tables.length; ti++) {
      final tbl = tables[ti];
      final cols = discStrings(tbl['columns']);
      final rows = [
        for (final r in (tbl['rows'] is List ? tbl['rows'] as List : const []))
          discStrings(r),
      ];
      if (rows.isEmpty) continue;
      final effectiveCols = cols.isNotEmpty ? cols : rows.first;
      if (effectiveCols.isEmpty) continue;
      final dataRows = cols.isNotEmpty ? rows : rows.skip(1).toList();
      bodySections.add(
        Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          mainAxisSize: MainAxisSize.min,
          children: [
            Container(
              decoration: BoxDecoration(
                border: Border.all(color: c.line),
                borderRadius: BorderRadius.circular(Rd.small),
              ),
              clipBehavior: Clip.antiAlias,
              child: SingleChildScrollView(
                scrollDirection: Axis.horizontal,
                child: DataTable(
                  headingRowHeight: 30,
                  dataRowMinHeight: 28,
                  dataRowMaxHeight: 40,
                  horizontalMargin: 10,
                  columnSpacing: 14,
                  headingRowColor: WidgetStatePropertyAll(c.tableHead),
                  columns: [
                    for (final col in effectiveCols)
                      DataColumn(
                        label: Text(
                          col,
                          style: TextStyle(
                            fontSize: Fs.tiny,
                            fontWeight: Fw.medium,
                            color: c.muted,
                          ),
                        ),
                      ),
                  ],
                  rows: [
                    for (final r in dataRows)
                      DataRow(
                        cells: [
                          for (var ci = 0; ci < effectiveCols.length; ci++)
                            DataCell(
                              _cardCellText(
                                context,
                                ci < r.length ? r[ci] : '',
                                TextStyle(fontSize: Fs.tiny, color: c.text),
                                cardTaskTap,
                              ),
                            ),
                        ],
                      ),
                  ],
                ),
              ),
            ),
            const SizedBox(height: 4),
            Align(
              alignment: Alignment.centerRight,
              child: InkWell(
                key: Key('disc-card-zoom-table-$msgId-$ti'),
                borderRadius: BorderRadius.circular(Rd.button),
                onTap: () => Navigator.of(context).push<void>(
                  MaterialPageRoute<void>(
                    builder: (_) => _CardTablePreviewScreen(
                      title: title.isNotEmpty ? title : l.discExtCardBadge,
                      columns: effectiveCols,
                      rows: dataRows,
                      onTapTaskId: cardTaskTap,
                    ),
                  ),
                ),
                child: Padding(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 6,
                    vertical: 2,
                  ),
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      ReiconView(
                        Reicons.openExternal,
                        size: Ic.inline,
                        color: c.accent,
                      ),
                      const SizedBox(width: 4),
                      Text(
                        l.discExtCardZoomTable,
                        style: TextStyle(
                          fontSize: Fs.tiny,
                          fontWeight: Fw.medium,
                          color: c.accent,
                        ),
                      ),
                    ],
                  ),
                ),
              ),
            ),
          ],
        ),
      );
    }
    for (var pi = 0; pi < panels.length; pi++) {
      final pMap = panels[pi];
      final pKey = '$msgId:$pi';
      final open = expandedCardPanels.contains(pKey);
      final pTitle = discText(pMap, 'title').isNotEmpty
          ? discText(pMap, 'title')
          : l.discExtCardPanelDefault;
      final pBody = discText(pMap, 'body');
      bodySections.add(
        Container(
          decoration: BoxDecoration(
            border: Border.all(color: c.line),
            borderRadius: BorderRadius.circular(Rd.small),
          ),
          clipBehavior: Clip.antiAlias,
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              InkWell(
                onTap: () => update(() {
                  if (open) {
                    expandedCardPanels.remove(pKey);
                  } else {
                    expandedCardPanels.add(pKey);
                  }
                }),
                child: Container(
                  color: c.wash,
                  padding: const EdgeInsets.symmetric(
                    horizontal: 8,
                    vertical: 6,
                  ),
                  child: Row(
                    children: [
                      ReiconView(
                        open ? Reicons.chevronDown : Reicons.chevronRight,
                        size: Ic.inline,
                        color: c.muted,
                      ),
                      const SizedBox(width: 4),
                      Expanded(
                        child: Text(
                          pTitle,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            fontSize: Fs.small,
                            fontWeight: Fw.medium,
                            color: c.muted,
                          ),
                        ),
                      ),
                    ],
                  ),
                ),
              ),
              if (open && pBody.isNotEmpty)
                Container(
                  color: c.code,
                  padding: const EdgeInsets.all(8),
                  child: Text(pBody, style: mono(Fs.tiny, color: c.muted)),
                ),
            ],
          ),
        ),
      );
    }
    final hasStructured =
        cardBody.isNotEmpty ||
        validFields.isNotEmpty ||
        tables.isNotEmpty ||
        panels.isNotEmpty;
    if (!hasStructured && fallback.isNotEmpty) {
      bodySections.add(
        Text(
          fallback,
          style: TextStyle(fontSize: Fs.small, height: Lh.body, color: c.text),
        ),
      );
    } else if (hasStructured && fallback.isNotEmpty) {
      final rawOpen = expandedCardRaw.contains(msgId);
      bodySections.add(
        Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          mainAxisSize: MainAxisSize.min,
          children: [
            InkWell(
              borderRadius: BorderRadius.circular(Rd.button),
              onTap: () => update(() {
                if (rawOpen) {
                  expandedCardRaw.remove(msgId);
                } else {
                  expandedCardRaw.add(msgId);
                }
              }),
              child: Padding(
                padding: const EdgeInsets.symmetric(vertical: 2),
                child: Text(
                  rawOpen ? l.discExtCardHideRaw : l.discExtCardShowRaw,
                  style: TextStyle(fontSize: Fs.tiny, color: c.muted),
                ),
              ),
            ),
            if (rawOpen) ...[
              const SizedBox(height: 4),
              Container(
                width: double.infinity,
                padding: const EdgeInsets.all(8),
                decoration: BoxDecoration(
                  color: c.wash,
                  borderRadius: BorderRadius.circular(Rd.small),
                ),
                child: Text(
                  fallback,
                  style: TextStyle(
                    fontSize: Fs.tiny,
                    height: Lh.body,
                    color: c.muted,
                  ),
                ),
              ),
            ],
          ],
        ),
      );
    }
    if (validLinks.isNotEmpty ||
        messageUri != null ||
        disabledActions.isNotEmpty) {
      bodySections.add(
        Wrap(
          spacing: 6,
          runSpacing: 6,
          children: [
            for (final (label, uri) in validLinks)
              _externalCardLinkChip(label, uri, accentBg: false),
            if (messageUri != null)
              _externalCardLinkChip(
                l.discExtCardOpenOriginal,
                messageUri,
                accentBg: true,
              ),
            for (final act in disabledActions)
              _DashedCardPill(
                color: c.line,
                background: c.wash,
                child: Text(
                  l.discExtCardDisabledHint(act),
                  style: TextStyle(fontSize: Fs.tiny, color: c.faint),
                ),
              ),
          ],
        ),
      );
    }
    if (templateId.isNotEmpty || cardId.isNotEmpty) {
      bodySections.add(
        Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          mainAxisSize: MainAxisSize.min,
          children: [
            if (templateId.isNotEmpty)
              Text(
                l.discExtCardTemplateRef(templateId),
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: mono(Fs.tiny, color: c.muted),
              ),
            if (cardId.isNotEmpty)
              Text(
                l.discExtCardEntityRef(cardId),
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: mono(Fs.tiny, color: c.muted),
              ),
          ],
        ),
      );
    }
    if (note.isNotEmpty) {
      bodySections.add(
        Text(note, style: TextStyle(fontSize: Fs.tiny, color: c.honey)),
      );
    }
    bodySections.add(
      Row(
        children: [
          ReiconView(Reicons.documentText, size: Ic.inline, color: c.faint),
          const SizedBox(width: 4),
          Expanded(
            child: Text(
              l.discExtCardReadOnlyFoot,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(fontSize: Fs.tiny, color: c.faint),
            ),
          ),
          if (writable)
            TextButton(
              style: TextButton.styleFrom(
                minimumSize: const Size(0, 28),
                padding: const EdgeInsets.symmetric(horizontal: 8),
                tapTargetSize: MaterialTapTargetSize.shrinkWrap,
              ),
              onPressed: () {
                update(() => quoteMessage(m));
                focus.requestFocus();
                scheduleSave();
              },
              child: Text(
                l.discExtCardQuoteInspect,
                style: TextStyle(fontSize: Fs.small, color: c.accent),
              ),
            ),
        ],
      ),
    );

    return Container(
      width: double.infinity,
      decoration: BoxDecoration(
        color: c.card,
        borderRadius: BorderRadius.circular(Rd.card),
        border: Border.all(color: c.line),
      ),
      clipBehavior: Clip.antiAlias,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        mainAxisSize: MainAxisSize.min,
        children: [
          // 方案 A 低透明度语义渐变顶带（覆盖 6 组模板色）+ 高对比标题 + 半透明描边标签
          Container(
            decoration: BoxDecoration(
              gradient: LinearGradient(
                begin: Alignment.topCenter,
                end: Alignment.bottomCenter,
                colors: [
                  accentCol.withValues(alpha: 0.14),
                  accentCol.withValues(alpha: 0.04),
                ],
              ),
              border: Border(
                bottom: BorderSide(color: accentCol.withValues(alpha: 0.18)),
              ),
            ),
            padding: const EdgeInsets.fromLTRB(12, 10, 12, 10),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Wrap(
                  spacing: 6,
                  runSpacing: 4,
                  crossAxisAlignment: WrapCrossAlignment.center,
                  children: [
                    Row(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        ReiconView(
                          Reicons.documentText,
                          size: Ic.inline,
                          color: accentCol,
                        ),
                        const SizedBox(width: 4),
                        Text(
                          source.isNotEmpty ? source : l.discExtCardBadge,
                          style: TextStyle(
                            fontSize: Fs.tiny,
                            fontWeight: Fw.medium,
                            color: accentCol,
                          ),
                        ),
                      ],
                    ),
                    for (final tg in headerTags)
                      Container(
                        padding: const EdgeInsets.symmetric(
                          horizontal: 6,
                          vertical: 2,
                        ),
                        decoration: BoxDecoration(
                          color: accentCol.withValues(alpha: 0.10),
                          borderRadius: BorderRadius.circular(Rd.small),
                          border: Border.all(
                            color: accentCol.withValues(alpha: 0.30),
                          ),
                        ),
                        child: Text(
                          tg,
                          style: TextStyle(
                            fontSize: Fs.tiny,
                            fontWeight: Fw.medium,
                            color: accentCol,
                          ),
                        ),
                      ),
                  ],
                ),
                if (title.isNotEmpty) ...[
                  const SizedBox(height: 6),
                  Text(
                    title,
                    style: TextStyle(
                      fontSize: Fs.body,
                      fontWeight: Fw.bold,
                      color: c.text,
                    ),
                  ),
                ],
                if (subtitle.isNotEmpty) ...[
                  const SizedBox(height: 2),
                  Text(
                    subtitle,
                    style: TextStyle(fontSize: Fs.small, color: c.muted),
                  ),
                ],
              ],
            ),
          ),
          Padding(
            padding: const EdgeInsets.all(12),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                for (var i = 0; i < bodySections.length; i++) ...[
                  if (i > 0) const SizedBox(height: 8),
                  bodySections[i],
                ],
              ],
            ),
          ),
        ],
      ),
    );
  }

  /// 手机端底层终端等待交互提示卡（未进入 permissionHub 的原生提问/确认等）：
  /// 提供明确黄色反馈和一键打开 worker 终端入口。
  Widget execLiveWaitingCard(
    DiscJson x,
    String waitingMsg,
    bool mine, {
    required bool terminalAlive,
  }) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final text = waitingMsg.trim().isNotEmpty ? waitingMsg.trim() : l.chatStateWaiting;
    return Padding(
      padding: EdgeInsets.only(left: mine ? 0 : Ic.inline + 6, top: 6),
      child: Container(
        constraints: const BoxConstraints(maxWidth: 340),
        padding: const EdgeInsets.all(10),
        decoration: BoxDecoration(
          color: c.soft(c.honey),
          borderRadius: BorderRadius.circular(Rd.button),
          border: Border.all(color: c.honey, width: 0.5),
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          mainAxisSize: MainAxisSize.min,
          children: [
            Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                ReiconView(Reicons.pending, size: Ic.inline, color: c.honey),
                const SizedBox(width: 6),
                Flexible(
                  child: Text(
                    l.sessionStateWaiting,
                    style: TextStyle(
                      fontSize: Fs.small,
                      fontWeight: Fw.medium,
                      color: c.honey,
                    ),
                  ),
                ),
              ],
            ),
            const SizedBox(height: 4),
            Text(
              text,
              maxLines: 4,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(fontSize: Fs.small, color: c.text),
            ),
            if (terminalAlive && writable) ...[
              const SizedBox(height: 8),
              FilledButton(
                style: answerStyle,
                onPressed: () => worker(x),
                child: Text(l.discOpenWorker),
              ),
            ],
          ],
        ),
      ),
    );
  }

  Widget execDraftCard(DiscJson x, bool mine) {
    final c = PosseColors.of(context);
    final p = discMap(state.progress[discText(x, 'id')]);
    final draft = discText(p, 'draft').trim();
    if (draft.isEmpty) return const SizedBox.shrink();
    return Padding(
      padding: EdgeInsets.only(left: mine ? 0 : Ic.inline + 6, top: 6),
      child: Container(
        constraints: const BoxConstraints(maxWidth: 320),
        padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
        decoration: BoxDecoration(
          color: c.fill,
          borderRadius: BorderRadius.circular(Rd.button),
          border: Border.all(color: c.line, width: 0.5),
        ),
        child: Text(
          draft,
          style: TextStyle(fontSize: Fs.small, height: Lh.body, color: c.text),
        ),
      ),
    );
  }

  Widget execTracePanel(String execId, bool mine) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final cached = traceCache[execId];
    final loading = traceLoading.contains(execId);
    final err = traceError[execId];
    final events = cached == null
        ? const <DiscJson>[]
        : discList(discMap(cached['summary'])['events']);

    Widget content;
    if (cached == null && loading) {
      content = Text(
        l.discTraceLoading,
        style: TextStyle(fontSize: Fs.small, color: c.faint),
      );
    } else if (cached == null && err != null) {
      content = Text(
        friendlyError(err, l),
        style: TextStyle(fontSize: Fs.small, color: c.danger),
      );
    } else if (events.isEmpty) {
      content = Text(
        l.discTraceEmpty,
        style: TextStyle(fontSize: Fs.small, color: c.faint),
      );
    } else {
      final rows = Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        mainAxisSize: MainAxisSize.min,
        children: [
          for (var i = 0; i < events.length; i++) ...[
            if (i > 0) const SizedBox(height: 4),
            execTraceEventRow(events[i]),
          ],
        ],
      );
      content = events.length > 8
          ? ConstrainedBox(
              constraints: const BoxConstraints(maxHeight: 200),
              child: SingleChildScrollView(child: rows),
            )
          : rows;
    }

    return Padding(
      padding: EdgeInsets.only(left: mine ? 0 : Ic.inline + 6, top: 6),
      child: Container(
        constraints: const BoxConstraints(maxWidth: 320),
        padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 8),
        decoration: BoxDecoration(
          color: c.fill,
          borderRadius: BorderRadius.circular(Rd.button),
        ),
        child: content,
      ),
    );
  }

  Widget execTraceEventRow(DiscJson ev) {
    final c = PosseColors.of(context);
    final kind = discText(ev, 'kind');
    final name = discText(ev, 'name');
    final detail = discText(ev, 'detail');
    final count = discInt(ev, 'count');
    final failed = ev['failed'] == true;
    final (ReiconData icon, Color iconColor) = switch (kind) {
      'cli' => (Reicons.terminal, c.teal),
      'mcp' => (Reicons.extension, c.sky),
      'skill' => (Reicons.sparkle, c.accent),
      'web' => (Reicons.globe, c.plum),
      'search' => (Reicons.search, c.plum),
      _ => (Reicons.code, c.muted),
    };
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        ReiconView(icon, size: Ic.inline, color: failed ? c.danger : iconColor),
        const SizedBox(width: 6),
        Flexible(
          flex: 2,
          child: Text(
            name,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: mono(
              Fs.small,
              color: failed ? c.danger : c.text,
            ).copyWith(fontWeight: Fw.medium),
          ),
        ),
        if (detail.isNotEmpty) ...[
          const SizedBox(width: 6),
          Flexible(
            flex: 3,
            child: Text(
              detail,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: mono(Fs.small, color: c.muted),
            ),
          ),
        ],
        if (count > 1) ...[
          const SizedBox(width: 4),
          Text(
            'x$count',
            style: TextStyle(fontSize: Fs.small, color: c.faint),
          ),
        ],
      ],
    );
  }

  /// 一轮执行：状态图形、谁、状态、耗时，原因跟在后面；本机活跃轮次带实时进度，支持展开过程摘要。
  Widget execution(DiscJson x, bool mine, {bool showDuration = true}) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final id = discText(x, 'id');
    final st = discText(x, 'state');
    final workerId = discText(x, 'worker');
    final isActive = const {'starting', 'running', 'waiting'}.contains(st);
    final isMine = discMine(x, widget.self);
    final pendingPerms = isActive && isMine
        ? state.permissions
              .where(
                (p) =>
                    id.isNotEmpty &&
                    discText(p, 'execId') == id &&
                    discText(p, 'id').isNotEmpty,
              )
              .toList()
        : const <DiscJson>[];
    final prog = discMap(state.progress[id]);
    final terminalAlive =
        x['terminal'] == true && discText(state.live, workerId) != 'gone';
    final liveWaiting =
        (st == 'starting' || st == 'running') &&
        isMine &&
        writable &&
        pendingPerms.isEmpty &&
        (discText(state.live, workerId) == 'waiting' || prog['waiting'] == true);
    final member = state.members
        .where((m) => m['id'] == x['member'])
        .firstOrNull;
    final name = member == null ? '' : discText(member, 'name');
    final (Widget glyph, Color color) = switch (st) {
      'starting' || 'running' when pendingPerms.isNotEmpty || liveWaiting => (
        ReiconView(Reicons.pending, size: Ic.inline, color: c.honey),
        c.honey,
      ),
      'starting' ||
      'running' => (HexSpinner(size: Ic.glyph, color: c.accent), c.muted),
      'waiting' || 'held' || 'blocked' => (
        ReiconView(Reicons.pending, size: Ic.inline, color: c.honey),
        c.honey,
      ),
      'done' => (
        ReiconView(Reicons.checkCircle, size: Ic.inline, color: c.sage),
        c.muted,
      ),
      'failed' || 'interrupted' => (
        ReiconView(Reicons.error, size: Ic.inline, color: c.danger),
        c.danger,
      ),
      _ => (
        ReiconView(Reicons.clock, size: Ic.inline, color: c.faint),
        c.muted,
      ),
    };
    final reason = discText(x, 'reasonText');
    final dur = showDuration ? execDuration(x) : '';
    final statusLabel = (st == 'starting' || st == 'running') && liveWaiting
        ? l.sessionStateWaiting
        : status(st);
    final line = [
      if (name.isNotEmpty) name,
      statusLabel,
      // 并入的那一轮的原因字段是它并进的执行 ID，不是给人看的
      if (reason.isNotEmpty && st != 'merged') reason,
    ].join(' · ');
    final actions = <(String, VoidCallback)>[];
    if (discMine(x, widget.self) && writable) {
      if (st == 'queued') {
        final memberId = discText(x, 'member');
        if (discIsFirstPendingForMember(state.executions, memberId, id)) {
          final prev = discActiveExecForMember(
            state.executions,
            memberId,
            excludeExecId: id,
          );
          if (prev != null && prev['state'] != 'starting') {
            actions.add((
              l.discInterruptPrev,
              () => action('interrupt_prev', {
                'execution': id,
                'prevExec': prev['id'],
              }),
            ));
          }
        }
      }
      if (['queued', 'held', 'blocked'].contains(st)) {
        actions.add((
          l.discCancel,
          () => action('cancel', {'execution': x['id']}),
        ));
      }
      if (isActive) {
        // 移除机器人停止确认弹框，点击直调 discussion.stop 软停。
        actions.add((
          l.discStop,
          () => action('stop', {'execution': x['id']}),
        ));
      }
      if (['failed', 'interrupted', 'stopped', 'cancelled'].contains(st)) {
        actions.add((
          l.discRetry,
          () => action('retry', {'execution': x['id']}),
        ));
      }
      if (st == 'held') {
        actions.add((
          l.discConfirm,
          () => action(
            'confirm',
            {'execution': x['id']},
            title: l.discConfirm,
            body: l.discConcurrentWarning,
          ),
        ));
        actions.add((
          l.discIsolate,
          () => action('isolate', {'execution': x['id']}, title: l.discIsolate),
        ));
      }
      if (terminalAlive && !liveWaiting) {
        actions.add((l.discOpenWorker, () => worker(x)));
      }
    }
    final showTrace = canShowTrace(x);
    final traceOpen = showTrace && expandedTrace.contains(id);
    final traceCount = max(
      discInt(x, 'traceCount'),
      discInt(traceCache[id] ?? {}, 'eventCount'),
    );
    return Column(
      crossAxisAlignment: mine
          ? CrossAxisAlignment.end
          : CrossAxisAlignment.start,
      children: [
        Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            SizedBox(
              width: Ic.inline,
              height: Ic.inline,
              child: Center(child: glyph),
            ),
            const SizedBox(width: 6),
            Flexible(
              child: Text(
                line,
                maxLines: 2,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(fontSize: Fs.small, color: color),
              ),
            ),
            if (dur.isNotEmpty) ...[
              const SizedBox(width: 6),
              Text(dur, style: statusLineStyle(c.faint)),
            ],
          ],
        ),
        if (isActive && isMine) execProgressLine(x, mine),
        if (isActive && isMine) execDraftCard(x, mine),
        if (liveWaiting)
          execLiveWaitingCard(
            x,
            discText(prog, 'waitingMessage'),
            mine,
            terminalAlive: terminalAlive,
          ),
        if (actions.isNotEmpty || showTrace)
          Padding(
            padding: EdgeInsets.only(left: mine ? 0 : Ic.inline + 6, top: 2),
            child: Wrap(
              spacing: 16,
              crossAxisAlignment: WrapCrossAlignment.center,
              children: [
                if (showTrace)
                  GestureDetector(
                    onTap: () => toggleTrace(id),
                    child: Padding(
                      padding: const EdgeInsets.symmetric(vertical: 4),
                      child: Row(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Text(
                            traceCount > 0
                                ? l.discTraceCount(traceCount)
                                : l.discTrace,
                            style: TextStyle(
                              fontSize: Fs.small,
                              fontWeight: Fw.medium,
                              color: c.accent,
                            ),
                          ),
                          const SizedBox(width: 2),
                          ReiconView(
                            traceOpen
                                ? Reicons.chevronDown
                                : Reicons.chevronRight,
                            size: Ic.inline,
                            color: c.accent,
                          ),
                        ],
                      ),
                    ),
                  ),
                for (final (label, onTap) in actions)
                  GestureDetector(
                    onTap: onTap,
                    child: Padding(
                      padding: const EdgeInsets.symmetric(vertical: 4),
                      child: Text(
                        label,
                        style: TextStyle(
                          fontSize: Fs.small,
                          fontWeight: Fw.medium,
                          color: c.accent,
                        ),
                      ),
                    ),
                  ),
              ],
            ),
          ),
        if (traceOpen) execTracePanel(id, mine),
      ],
    );
  }

  /// 长按消息：引用、记入机器人长期记忆、标为关键、复制。
  Future<void> messageActions(DiscJson m) async {
    final l = context.l10n;
    final c = PosseColors.of(context);
    final canSaveMemory =
        writable &&
        currentBotId.isNotEmpty &&
        discText(m, 'body').trim().isNotEmpty;
    final picked = await showModalBottomSheet<String>(
      context: context,
      showDragHandle: true,
      isScrollControlled: true,
      useSafeArea: true,
      builder: (sheet) => SingleChildScrollView(
        padding: EdgeInsets.only(bottom: MediaQuery.paddingOf(sheet).bottom),
        child: Section(
          children: [
            if (writable)
              RowTile(
                leading: ReiconView(Reicons.quote, color: c.muted),
                title: Text(l.discQuote),
                chevron: false,
                onTap: () => Navigator.pop(sheet, 'quote'),
              ),
            if (canSaveMemory)
              RowTile(
                leading: ReiconView(Reicons.sparkle, color: c.accent),
                title: Text(l.discMemorySaveToBot),
                chevron: false,
                onTap: () => Navigator.pop(sheet, 'memory'),
              ),
            if (writable)
              RowTile(
                leading: ReiconView(
                  m['keyAt'] == null ? Reicons.starOutline : Reicons.star,
                  color: c.honey,
                ),
                title: Text(
                  m['keyAt'] == null ? l.discMarkKey : l.discUnmarkKey,
                ),
                chevron: false,
                onTap: () => Navigator.pop(sheet, 'key'),
              ),
            RowTile(
              leading: ReiconView(Reicons.copy, color: c.muted),
              title: Text(l.discCopy),
              chevron: false,
              onTap: () => Navigator.pop(sheet, 'copy'),
            ),
          ],
        ),
      ),
    );
    if (!mounted) return;
    switch (picked) {
      case 'quote':
        update(() => quoteMessage(m));
        focus.requestFocus();
        scheduleSave();
      case 'memory':
        final snippet = plainSnippet(discText(m, 'body'));
        if (snippet.isNotEmpty) {
          await appendBotMemory(snippet);
          if (mounted) unawaited(details(initialTab: 'memory'));
        }
      case 'key':
        await action('key', {'message': m['id'], 'on': m['keyAt'] == null});
      case 'copy':
        await Clipboard.setData(ClipboardData(text: discText(m, 'body')));
    }
  }
}

/// 一行摘要：去掉 Markdown 的标记和换行。
String plainSnippet(String body) => body
    .replaceAll(RegExp(r'^\s*(#+|[-*+]|\d+\.)\s+', multiLine: true), '')
    .replaceAll(RegExp(r'[`*_>]'), '')
    .replaceAll(RegExp(r'\s+'), ' ')
    .trim();

/// 头像的边长。
const double _avatar = 20;

/// 消息里图片附件的缩略图：常驻进程缩好再给，按原图比例占位，读不到时换成文件条。
class DiscThumbView extends StatefulWidget {
  const DiscThumbView({
    super.key,
    required this.thumbs,
    required this.room,
    required this.message,
    required this.attachment,
    required this.onTap,
    required this.fallback,
  });
  final DiscThumbs thumbs;
  final String room, message;
  final DiscJson attachment;
  final VoidCallback onTap;
  final Widget fallback;
  @override
  State<DiscThumbView> createState() => _DiscThumbViewState();
}

class _DiscThumbViewState extends State<DiscThumbView> {
  late Future<DiscThumb?> thumb = widget.thumbs.get(
    widget.room,
    widget.message,
    discText(widget.attachment, 'id'),
  );

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return FutureBuilder<DiscThumb?>(
      future: thumb,
      builder: (context, snap) {
        final t = snap.data;
        if (snap.connectionState == ConnectionState.done && t == null) {
          return widget.fallback;
        }
        // 宽不超过 240、高不超过 280，按原图比例
        var w = 240.0, h = 160.0;
        if (t != null && t.width > 0 && t.height > 0) {
          final k = [240 / t.width, 280 / t.height, 1.0].reduce(min);
          w = t.width * k;
          h = t.height * k;
        }
        return GestureDetector(
          onTap: widget.onTap,
          child: ClipRRect(
            borderRadius: BorderRadius.circular(Rd.code),
            child: Container(
              width: w,
              height: h,
              color: c.fill,
              child: t == null
                  ? null
                  : Image.memory(
                      t.bytes,
                      fit: BoxFit.cover,
                      gaplessPlayback: true,
                    ),
            ),
          ),
        );
      },
    );
  }
}

/// 自己的话左边至少空出的宽度，和别人的话错开（同对话页的自己的话）。
const double _ownIndent = 48;

/// 方案 A 虚线边框只读回调胶囊（用于飞书卡片 2.0 不可在端内触发的交互按钮）。
class _DashedCardPill extends StatelessWidget {
  const _DashedCardPill({
    required this.color,
    required this.background,
    required this.child,
  });

  final Color color;
  final Color background;
  final Widget child;

  @override
  Widget build(BuildContext context) {
    return CustomPaint(
      painter: _DashedRRectPainter(color: color, radius: Rd.button),
      child: Container(
        padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
        decoration: BoxDecoration(
          color: background,
          borderRadius: BorderRadius.circular(Rd.button),
        ),
        child: child,
      ),
    );
  }
}

class _DashedRRectPainter extends CustomPainter {
  const _DashedRRectPainter({required this.color, required this.radius});

  final Color color;
  final double radius;

  @override
  void paint(Canvas canvas, Size size) {
    final rrect = RRect.fromRectAndRadius(
      Offset.zero & size,
      Radius.circular(radius),
    );
    final path = Path()..addRRect(rrect);
    final paint = Paint()
      ..color = color
      ..style = PaintingStyle.stroke
      ..strokeWidth = 1;
    const dash = 4.0;
    const gap = 3.0;
    for (final metric in path.computeMetrics()) {
      var dist = 0.0;
      while (dist < metric.length) {
        final end = min(dist + dash, metric.length);
        canvas.drawPath(metric.extractPath(dist, end), paint);
        dist += dash + gap;
      }
    }
  }

  @override
  bool shouldRepaint(_DashedRRectPainter old) =>
      old.color != color || old.radius != radius;
}

Widget _cardCellText(
  BuildContext context,
  String value,
  TextStyle style,
  ValueChanged<String>? onTapTaskId,
) {
  if (onTapTaskId == null || !value.contains('k_')) {
    return Text(value, style: style);
  }
  return Text.rich(
    TextSpan(children: buildTaskChipSpans(context, value, style, onTapTaskId)),
  );
}

/// 飞书卡片 2.0 宽表格全屏放大预览页，支持横纵双轴滚动查看与任务号芯片点击跳转。
class _CardTablePreviewScreen extends StatelessWidget {
  const _CardTablePreviewScreen({
    required this.title,
    required this.columns,
    required this.rows,
    this.onTapTaskId,
  });

  final String title;
  final List<String> columns;
  final List<List<String>> rows;
  final ValueChanged<String>? onTapTaskId;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return Scaffold(
      appBar: AppBar(title: Text(title)),
      body: SideSafe(
        child: columns.isEmpty
            ? const SizedBox.shrink()
            : Scrollbar(
          child: SingleChildScrollView(
            padding: const EdgeInsets.all(16),
            child: SingleChildScrollView(
              scrollDirection: Axis.horizontal,
              child: Container(
                decoration: BoxDecoration(
                  color: c.card,
                  border: Border.all(color: c.line),
                  borderRadius: BorderRadius.circular(Rd.small),
                ),
                clipBehavior: Clip.antiAlias,
                child: DataTable(
                  headingRowColor: WidgetStatePropertyAll(c.tableHead),
                  columns: [
                    for (final col in columns)
                      DataColumn(
                        label: Text(
                          col,
                          style: TextStyle(
                            fontSize: Fs.small,
                            fontWeight: Fw.medium,
                            color: c.muted,
                          ),
                        ),
                      ),
                  ],
                  rows: [
                    for (final r in rows)
                      DataRow(
                        cells: [
                          for (var ci = 0; ci < columns.length; ci++)
                            DataCell(
                              _cardCellText(
                                context,
                                ci < r.length ? r[ci] : '',
                                TextStyle(
                                  fontSize: Fs.small,
                                  color: c.text,
                                ),
                                onTapTaskId,
                              ),
                            ),
                        ],
                      ),
                  ],
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}
