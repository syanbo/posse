part of 'room.dart';

/// 消息行和它下面的执行状态。和桌面一致：自己的话靠右、不铺底；Agent 和别人的话靠左，
/// 名字在上；已经结束的执行收成一行小字。
extension _MessageViews on _DiscussionRoomState {
  /// 自己发的话（发言、回答）：作者是本机的人。别人发的带着他的指纹。
  bool own(DiscJson m) {
    final author = discText(m, 'authorId');
    final other =
        discText(m, 'authorName').isNotEmpty &&
        author.isNotEmpty &&
        (state.collab.isEmpty || author != discText(state.collab, 'self'));
    return !other && (m['kind'] == 'user' || m['kind'] == 'answer');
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

  Widget message(DiscJson m) {
    final c = PosseColors.of(context);
    final mine = own(m);
    final xs = execsFor(m);
    final canAnswer =
        writable &&
        m['kind'] == 'question' &&
        answering != discText(m, 'question') &&
        pending == null &&
        xs.any((x) => x['state'] == 'waiting' && discMine(x, widget.self)) &&
        !state.messages.any(
          (r) => r['kind'] == 'answer' && r['question'] == m['question'],
        );
    final body = discText(m, 'body');
    final cardMap = discMap(m['card']);
    final cardView = cardMap.isNotEmpty ? externalCardView(cardMap) : null;
    final align = mine ? CrossAxisAlignment.end : CrossAxisAlignment.start;
    final tags = [
      for (final t in discTargets(m))
        if (discText(t, 'name').isNotEmpty) discText(t, 'name'),
      if (discText(m, 'mentionName').isNotEmpty) discText(m, 'mentionName'),
    ];
    final header = Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        if (!mine) ...[
          avatar(m),
          const SizedBox(width: 8),
          Flexible(
            child: Text(
              discAuthorName(m, state.collab),
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(
                fontSize: Fs.small,
                fontWeight: Fw.medium,
                color: c.text,
              ),
            ),
          ),
          const SizedBox(width: 8),
        ],
        if (m['keyAt'] != null) ...[
          ReiconView(Reicons.star, size: Ic.inline, color: c.honey),
          const SizedBox(width: 4),
        ],
        Text(
          stamp(m),
          style: TextStyle(fontSize: Fs.small, color: c.faint),
        ),
        if (mine) ...[const SizedBox(width: 8), selfAvatar(_avatar)],
      ],
    );
    // 正文缩进到名字下面；自己的话靠右，右边让出头像的宽度
    EdgeInsets indent(double top) => EdgeInsets.only(
      left: mine ? 0 : _bodyIndent,
      right: mine ? _bodyIndent : 0,
      top: top,
    );
    return GestureDetector(
      key: ValueKey(m['id']),
      behavior: HitTestBehavior.opaque,
      onLongPress: () => messageActions(m),
      child: Padding(
        padding: EdgeInsets.fromLTRB(mine ? _ownIndent : 16, 10, 16, 10),
        child: Column(
          crossAxisAlignment: align,
          children: [
            header,
            if (discText(m, 'quote').isNotEmpty)
              Padding(padding: indent(6), child: quoted(discText(m, 'quote'))),
            if (tags.isNotEmpty)
              Padding(
                padding: indent(6),
                child: Wrap(
                  spacing: 6,
                  runSpacing: 4,
                  children: [for (final t in tags) pill('@$t', c.accent)],
                ),
              ),
            if (cardView != null)
              Padding(padding: indent(6), child: cardView)
            else if (body.trim().isNotEmpty)
              Padding(
                padding: indent(4),
                // 不包 SelectionArea：长按整条消息出引用、标为关键、复制，选字会抢走长按
                child: MarkdownView(
                  body,
                  style: TextStyle(
                    fontSize: Fs.body,
                    height: Lh.read,
                    color: c.text,
                  ),
                ),
              ),
            if (discList(m['attachments']).isNotEmpty || m['hasReport'] == true)
              Padding(
                padding: indent(8),
                child: Wrap(
                  spacing: 8,
                  runSpacing: 8,
                  alignment: mine ? WrapAlignment.end : WrapAlignment.start,
                  children: [
                    for (final a in discList(m['attachments']))
                      attachment(m, a),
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
            if (canAnswer)
              Padding(
                padding: indent(8),
                child:
                    m['multi'] == true && discStrings(m['choices']).isNotEmpty
                    ? multiChoicePanel(m, c)
                    // 选项是一键回答，放不下就换行；「回答」留给选项之外的答案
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
              Padding(padding: indent(6), child: execution(x, mine)),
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
  Widget avatar(DiscJson m) {
    if (discAgentAuthor(m)) {
      return AgentTile(agent: discText(m, 'authorAgent'), size: _avatar);
    }
    final fp = discText(m, 'authorId');
    if (fp.isNotEmpty && fp == selfFp) return selfAvatar(_avatar);
    return personAvatar(
      discPerson(state.collab, fp) ?? {},
      discAuthorName(m, state.collab),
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

  /// 自己的头像：先用这台电脑现在的资料（房主那边可能还是旧的），旧电脑取不到时用讨论里记的。
  Widget selfAvatar(double size) {
    final p = ownProfile.isNotEmpty
        ? ownProfile
        : discPerson(state.collab, selfFp) ?? {};
    return personAvatar(p, discText(p, 'name'), size);
  }

  Widget initial(String name, double size) =>
      DiscInitial(name: name, size: size);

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
  Widget quoted(String id) {
    final c = PosseColors.of(context);
    final q = state.messages.where((m) => m['id'] == id).firstOrNull;
    final text = q == null
        ? context.l10n.discQuote
        : '${discAuthorName(q, state.collab)}  ${plainSnippet(discText(q, 'body'))}';
    return GestureDetector(
      onTap: () => locate(id),
      child: Container(
        constraints: const BoxConstraints(maxWidth: 280),
        padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
        decoration: BoxDecoration(
          color: c.fill,
          borderRadius: BorderRadius.circular(Rd.button),
        ),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            ReiconView(Reicons.quote, size: Ic.inline, color: c.faint),
            const SizedBox(width: 4),
            Flexible(
              child: Text(
                text,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(fontSize: Fs.small, color: c.muted),
              ),
            ),
          ],
        ),
      ),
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

  /// 第三方飞书只读卡片快照：仅结构化只读展示安全内容，不渲染可伪造交互按钮；
  /// 无可展示字段时返回 null，交由消息正文兜底渲染。
  Widget? externalCardView(DiscJson card) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final source = discText(card, 'source').trim();
    final title = discText(card, 'title').trim();
    final subtitle = discText(card, 'subtitle').trim();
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
        fallback.isNotEmpty ||
        validLinks.isNotEmpty ||
        messageUri != null ||
        templateId.isNotEmpty ||
        cardId.isNotEmpty ||
        note.isNotEmpty;
    if (!hasCardContent) return null;

    final sections = <Widget>[];
    final headerParts = <Widget>[];
    if (source.isNotEmpty) {
      headerParts.add(
        Text(
          source,
          maxLines: 1,
          overflow: TextOverflow.ellipsis,
          style: TextStyle(fontSize: Fs.tiny, color: c.muted),
        ),
      );
    }
    if (title.isNotEmpty) {
      if (headerParts.isNotEmpty) headerParts.add(const SizedBox(height: 4));
      headerParts.add(
        Text(
          title,
          style: TextStyle(
            fontSize: Fs.body,
            fontWeight: Fw.medium,
            color: c.text,
          ),
        ),
      );
    }
    if (subtitle.isNotEmpty) {
      if (headerParts.isNotEmpty) headerParts.add(const SizedBox(height: 2));
      headerParts.add(
        Text(subtitle, style: TextStyle(fontSize: Fs.small, color: c.muted)),
      );
    }
    if (headerParts.isNotEmpty) {
      sections.add(
        headerParts.length == 1
            ? headerParts.first
            : Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                mainAxisSize: MainAxisSize.min,
                children: headerParts,
              ),
      );
    }
    if (cardBody.isNotEmpty) {
      sections.add(
        MarkdownView(
          cardBody,
          style: TextStyle(fontSize: Fs.small, height: Lh.body, color: c.text),
        ),
      );
    }
    if (validFields.isNotEmpty) {
      sections.add(
        Column(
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
      );
    }
    if (cardBody.isEmpty && validFields.isEmpty && fallback.isNotEmpty) {
      sections.add(
        Text(
          fallback,
          style: TextStyle(fontSize: Fs.small, height: Lh.body, color: c.text),
        ),
      );
    }
    if (validLinks.isNotEmpty || messageUri != null) {
      sections.add(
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
          ],
        ),
      );
    }
    if (templateId.isNotEmpty || cardId.isNotEmpty) {
      sections.add(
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
            if (templateId.isNotEmpty && cardId.isNotEmpty)
              const SizedBox(height: 2),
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
      sections.add(
        Text(note, style: TextStyle(fontSize: Fs.tiny, color: c.honey)),
      );
    }

    final children = <Widget>[];
    for (var i = 0; i < sections.length; i++) {
      if (i > 0) children.add(const SizedBox(height: 6));
      children.add(sections[i]);
    }
    return Container(
      constraints: const BoxConstraints(maxWidth: 340),
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
      decoration: BoxDecoration(
        color: c.fill,
        borderRadius: BorderRadius.circular(Rd.button),
        border: Border.all(color: c.line, width: 0.5),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        mainAxisSize: MainAxisSize.min,
        children: children,
      ),
    );
  }

  /// 手机端挂起权限审批卡片：复用 daemon 权威裁决接口（daemon 侧自动标记 source=mobile）。
  Widget execPermissionCard(DiscJson perm, bool mine) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final permId = discText(perm, 'id');
    final tool = discText(perm, 'tool');
    final summary = discText(perm, 'summary');
    final workspace = discText(perm, 'workspace');
    final ruleLabel = discText(perm, 'ruleLabel').trim();
    final canDecide =
        writable && permId.isNotEmpty && !_decidingPerms.contains(permId);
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
            Text(
              tool.isNotEmpty ? l.chatAllowTitle(tool) : l.chatAllow,
              style: TextStyle(
                fontSize: Fs.small,
                fontWeight: Fw.medium,
                color: c.honey,
              ),
            ),
            if (workspace.isNotEmpty) ...[
              const SizedBox(height: 2),
              Text(
                workspace,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: mono(Fs.tiny, color: c.muted),
              ),
            ],
            if (summary.isNotEmpty) ...[
              const SizedBox(height: 4),
              Text(
                summary,
                maxLines: 4,
                overflow: TextOverflow.ellipsis,
                style: mono(Fs.tiny, color: c.text),
              ),
            ],
            const SizedBox(height: 8),
            Wrap(
              spacing: 8,
              runSpacing: 6,
              children: [
                FilledButton(
                  style: answerStyle,
                  onPressed: canDecide
                      ? () => decidePermission(permId, 'allow')
                      : null,
                  child: Text(l.chatAllow),
                ),
                if (ruleLabel.isNotEmpty)
                  FilledButton.tonal(
                    style: answerStyle,
                    onPressed: canDecide
                        ? () => decidePermission(permId, 'allow_session')
                        : null,
                    child: Text(
                      l.discPermAllowSessionRule(ruleLabel),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                    ),
                  ),
                OutlinedButton(
                  style: answerStyle,
                  onPressed: canDecide
                      ? () => decidePermission(permId, 'deny')
                      : null,
                  child: Text(l.chatDeny),
                ),
              ],
            ),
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
        Text(
          name,
          style: mono(
            Fs.small,
            color: failed ? c.danger : c.text,
          ).copyWith(fontWeight: Fw.medium),
        ),
        if (detail.isNotEmpty) ...[
          const SizedBox(width: 6),
          Flexible(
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
  Widget execution(DiscJson x, bool mine) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final id = discText(x, 'id');
    final st = discText(x, 'state');
    final isActive = const {'starting', 'running', 'waiting'}.contains(st);
    final member = state.members
        .where((m) => m['id'] == x['member'])
        .firstOrNull;
    final name = member == null ? '' : discText(member, 'name');
    final (Widget glyph, Color color) = switch (st) {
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
      'failed' || 'interrupted' || 'revoked' => (
        ReiconView(Reicons.error, size: Ic.inline, color: c.danger),
        c.danger,
      ),
      _ => (
        ReiconView(Reicons.clock, size: Ic.inline, color: c.faint),
        c.muted,
      ),
    };
    final reason = discText(x, 'reasonText');
    final dur = execDuration(x);
    final line = [
      if (name.isNotEmpty) name,
      status(st),
      // 并入的那一轮的原因字段是它并进的执行 ID，不是给人看的
      if (reason.isNotEmpty && st != 'merged') reason,
    ].join(' · ');
    final actions = <(String, VoidCallback)>[];
    if (discMine(x, widget.self) && writable) {
      if (['queued', 'held', 'blocked', 'claimed'].contains(st)) {
        actions.add((
          l.discCancel,
          () => action('cancel', {'execution': x['id']}),
        ));
      }
      if (isActive) {
        actions.add((
          l.discStop,
          () => action('stop', {'execution': x['id']}, title: l.discStop),
        ));
      }
      if (['failed', 'interrupted', 'stopped', 'cancelled'].contains(st)) {
        actions.add((
          l.discRetry,
          () => action('retry', {'execution': x['id']}),
        ));
      }
      if (st == 'claimed') {
        actions.add((
          l.discAbandon,
          () => action(
            'retry',
            {'execution': x['id'], 'abandon': true},
            title: l.discAbandon,
            body: l.discAbandonWarning,
          ),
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
      if (x['terminal'] == true) {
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
        if (isActive && discMine(x, widget.self)) execProgressLine(x, mine),
        if (isActive && discMine(x, widget.self)) execDraftCard(x, mine),
        if (isActive && discMine(x, widget.self))
          for (final perm in state.permissions.where(
            (p) =>
                id.isNotEmpty &&
                discText(p, 'execId') == id &&
                discText(p, 'id').isNotEmpty,
          ))
            execPermissionCard(perm, mine),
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

  /// 长按消息：引用、标为关键、复制。
  Future<void> messageActions(DiscJson m) async {
    final l = context.l10n;
    final c = PosseColors.of(context);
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

/// 头像的边长；正文缩进到名字下面。
const double _avatar = 20;
const double _bodyIndent = _avatar + 8;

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
