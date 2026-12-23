part of 'room.dart';

/// 讨论详情：推一整页，分组卡片，和设置页一个样子。点自己的 Agent 直接进它的编辑页。
extension _DetailsViews on _DiscussionRoomState {
  String accessSummary(DiscJson m) {
    final l = context.l10n;
    final access = discText(m, 'access');
    if (access.isEmpty) return '';
    if (access == 'all') return l.discAccessEveryone;
    final names = [
      for (final fp in access.split(','))
        personName(fp).isEmpty ? fp : personName(fp),
    ];
    return l.discAccessPeople(names.join(', '));
  }

  Widget memberRow(DiscJson m, {VoidCallback? onTap}) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final mine = discMine(m, widget.self);
    // 第二行是怎么跑的：模型、思考深度，别人的写在谁的电脑上，自己的写还有谁能 @
    final meta = [
      [
        discText(m, 'model'),
        discText(m, 'effort'),
      ].where((s) => s.isNotEmpty).join(' '),
      if (!mine && personName(discText(m, 'owner')).isNotEmpty)
        l.discOnComputer(personName(discText(m, 'owner'))),
      if (mine) accessSummary(m),
    ].where((s) => s.isNotEmpty).join(' · ');
    final paused = discText(m, 'pausedText');
    return RowTile(
      leading: AgentTile(agent: discText(m, 'agent'), size: Ic.large),
      title: Text(discText(m, 'name')),
      subtitle: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          if (discText(m, 'role').isNotEmpty)
            Text(discText(m, 'role'), maxLines: 2),
          if (meta.isNotEmpty)
            Text(meta, maxLines: 1, style: TextStyle(color: c.faint)),
          if (paused.isNotEmpty)
            Text(paused, maxLines: 3, style: TextStyle(color: c.honey)),
        ],
      ),
      onTap: onTap,
    );
  }

  /// 底部可拖拽 4-Tab 详情抽屉（环境 / 记忆 / 回合 / 飞书），不打断对话上下文。
  Future<void> details({String initialTab = 'env'}) async {
    update(() => detailsOpen = true);
    var activeTab = initialTab;
    if (activeTab == 'memory' && currentBotId.isNotEmpty) {
      unawaited(loadBotMemory());
    }
    try {
      await showModalBottomSheet<void>(
        context: context,
        showDragHandle: true,
        isScrollControlled: true,
        useSafeArea: true,
        builder: (sheet) => StatefulBuilder(
          builder: (sheetCtx, setSheet) => DraggableScrollableSheet(
            expand: false,
            initialChildSize: 0.72,
            minChildSize: 0.45,
            maxChildSize: 0.94,
            builder: (_, scrollCtl) => AnimatedBuilder(
              animation: Listenable.merge([state, errorNote, memoryNotifier]),
              builder: (_, _) => _detailsSheetBody(
                sheetCtx,
                scrollCtl,
                activeTab: activeTab,
                onTabChange: (next) {
                  setSheet(() => activeTab = next);
                  if (next == 'memory' && currentBotId.isNotEmpty) {
                    unawaited(loadBotMemory());
                  }
                },
              ),
            ),
          ),
        ),
      );
    } finally {
      if (mounted) {
        update(() => detailsOpen = false);
      } else {
        detailsOpen = false;
      }
    }
    if (mounted) await state.poll();
  }

  Widget _detailsSheetBody(
    BuildContext sheet,
    ScrollController scrollCtl, {
    required String activeTab,
    required ValueChanged<String> onTabChange,
  }) {
    final l = sheet.l10n;
    final c = PosseColors.of(sheet);
    final showLark = isLarkGroup;
    final effectiveTab =
        (activeTab == 'lark' && !showLark) ? 'env' : activeTab;
    final tabs = <(String, String)>[
      ('env', l.discTabEnv),
      ('memory', l.discTabMemory),
      ('turns', l.discTabTurns),
      if (showLark) ('lark', l.discTabLark),
    ];
    return Column(
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(14, 0, 14, 10),
          child: Container(
            padding: const EdgeInsets.all(2),
            decoration: BoxDecoration(
              color: c.wash,
              borderRadius: BorderRadius.circular(Rd.button),
              border: Border.all(color: c.line),
            ),
            child: Row(
              children: [
                for (final (id, label) in tabs)
                  Expanded(
                    child: GestureDetector(
                      onTap: () => onTabChange(id),
                      child: Container(
                        height: 30,
                        alignment: Alignment.center,
                        decoration: BoxDecoration(
                          color: effectiveTab == id
                              ? c.card
                              : Colors.transparent,
                          borderRadius: BorderRadius.circular(Rd.small + 2),
                        ),
                        child: Text(
                          label,
                          style: TextStyle(
                            fontSize: Fs.small,
                            fontWeight: effectiveTab == id
                                ? Fw.medium
                                : Fw.body,
                            color: effectiveTab == id ? c.text : c.muted,
                          ),
                        ),
                      ),
                    ),
                  ),
              ],
            ),
          ),
        ),
        Expanded(
          child: switch (effectiveTab) {
            'memory' => _memoryTabList(sheet, scrollCtl),
            'turns' => _turnsTabList(sheet, scrollCtl),
            'lark' => _larkTabList(sheet, scrollCtl),
            _ => _envTabList(sheet, scrollCtl),
          },
        ),
      ],
    );
  }

  Widget _memoryTabList(BuildContext sheet, ScrollController scrollCtl) {
    final l = sheet.l10n;
    final c = PosseColors.of(sheet);
    final disc = state.discussion;
    final botId = currentBotId;
    final usedBytes = utf8.encode(botMemory).length;
    const limitBytes = 4000;
    final ratio = (usedBytes / limitBytes).clamp(0.0, 1.0);
    final editable = disc['mirror'] != true && writable;
    return ListView(
      controller: scrollCtl,
      padding: EdgeInsets.fromLTRB(
        0,
        4,
        0,
        24 + MediaQuery.viewInsetsOf(sheet).bottom,
      ),
      children: [
        if (botId.isNotEmpty) ...[
          Section(
            title: '${l.discMemoryTitle} · ${l.discMemorySharedBadge}',
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 10, 16, 12),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      l.discMemoryBudget(
                        formatBytes(usedBytes),
                        formatBytes(limitBytes),
                      ),
                      style: TextStyle(fontSize: Fs.tiny, color: c.muted),
                    ),
                    const SizedBox(height: 6),
                    ClipRRect(
                      borderRadius: BorderRadius.circular(Rd.pill),
                      child: LinearProgressIndicator(
                        value: ratio,
                        minHeight: 4,
                        backgroundColor: c.fill,
                        color: ratio >= 0.85 ? c.honey : c.sage,
                      ),
                    ),
                    if (editable) ...[
                      const SizedBox(height: 10),
                      Row(
                        children: [
                          Expanded(
                            child: TextField(
                              controller: memoryQuickInput,
                              enabled: !memorySaving,
                              textInputAction: TextInputAction.done,
                              onSubmitted: (v) => unawaited(appendBotMemory(v)),
                              style: TextStyle(fontSize: Fs.small, color: c.text),
                              decoration: InputDecoration(
                                hintText: l.discMemoryQuickPlaceholder,
                                isDense: true,
                              ),
                            ),
                          ),
                          const SizedBox(width: 8),
                          FilledButton(
                            onPressed: memorySaving
                                ? null
                                : () => unawaited(
                                    appendBotMemory(memoryQuickInput.text),
                                  ),
                            child: Text(l.commonSave),
                          ),
                        ],
                      ),
                    ],
                    if (memoryError.isNotEmpty) ...[
                      const SizedBox(height: 6),
                      Text(
                        memoryError,
                        style: TextStyle(fontSize: Fs.tiny, color: c.danger),
                      ),
                    ] else if (memoryNotice.isNotEmpty) ...[
                      const SizedBox(height: 6),
                      Text(
                        memoryNotice,
                        style: TextStyle(fontSize: Fs.tiny, color: c.sage),
                      ),
                    ],
                    const SizedBox(height: 10),
                    if (memoryLoading && !memoryLoaded)
                      const Padding(
                        padding: EdgeInsets.symmetric(vertical: 8),
                        child: Center(child: HexSpinner(size: Ic.medium)),
                      )
                    else if (botMemory.trim().isEmpty)
                      Text(
                        l.discMemoryEmpty,
                        style: TextStyle(fontSize: Fs.small, color: c.muted),
                      )
                    else
                      MarkdownView(
                        botMemory,
                        style: TextStyle(
                          fontSize: Fs.small,
                          height: Lh.body,
                          color: c.text,
                        ),
                      ),
                  ],
                ),
              ),
            ],
          ),
          Section(
            title: l.discSoulTitle,
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 10, 16, 12),
                child: Text(
                  botSoul.trim().isEmpty ? l.discSoulEmpty : botSoul.trim(),
                  style: TextStyle(
                    fontSize: Fs.small,
                    height: Lh.body,
                    color: c.muted,
                  ),
                ),
              ),
            ],
          ),
        ],
        Section(
          title: '${l.discSummary} · ${l.discSummaryShortBadge}',
          children: [
            if (discText(disc, 'summary').isNotEmpty)
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 10, 16, 10),
                child: MarkdownView(
                  discText(disc, 'summary'),
                  style: TextStyle(
                    fontSize: Fs.small,
                    height: Lh.body,
                    color: c.text,
                  ),
                ),
              ),
            if (writable && activeMembers.any(canUse))
              RowTile(
                title: Text(l.discSummarize),
                chevron: false,
                onTap: () => summarize(sheet),
              ),
            if (editable && discText(disc, 'summary').isNotEmpty)
              RowTile(
                title: Text(l.discSummaryClear),
                chevron: false,
                onTap: () => action('summary.clear', {
                  'discussion': widget.room,
                }, title: l.discSummaryClear),
              ),
          ],
        ),
      ],
    );
  }

  Widget _turnsTabList(BuildContext sheet, ScrollController scrollCtl) {
    final l = sheet.l10n;
    final c = PosseColors.of(sheet);
    final turns = buildDiscFeedItems(
      messages: state.messages,
      executions: state.executions,
      permissions: state.permissions,
      more: false,
      moreAfter: false,
      filter: '',
      expandedChatter: expandedChatter,
    ).turns;
    final queued = state.executions
        .where((x) => x['state'] == 'queued' && discMine(x, widget.self))
        .toList();
    final activeExec = state.executions
        .where(
          (x) =>
              const {'running', 'waiting'}.contains(x['state']) &&
              discMine(x, widget.self),
        )
        .firstOrNull;
    return ListView(
      controller: scrollCtl,
      padding: const EdgeInsets.only(top: 4, bottom: 24),
      children: [
        if (queued.isNotEmpty)
          Section(
            title: l.discQueueManage(queued.length),
            children: [
              for (var i = 0; i < queued.length; i++)
                Builder(
                  builder: (_) {
                    final q = queued[i];
                    final msg = state.messages
                        .where((m) => m['id'] == q['message'])
                        .firstOrNull;
                    final title = msg == null
                        ? discText(q, 'id')
                        : plainSnippet(discText(msg, 'body'));
                    return RowTile(
                      leading: Text(
                        '#${i + 1}',
                        style: mono(Fs.small, color: c.faint),
                      ),
                      title: Text(title, maxLines: 1),
                      chevron: false,
                      trailing: Row(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          if (i == 0 && activeExec != null)
                            TextButton(
                              onPressed: () => action('interrupt_prev', {
                                'execution': q['id'],
                                'prevExec': activeExec['id'],
                              }),
                              child: Text(l.discQueuePreempt),
                            ),
                          IconButton(
                            tooltip: l.discCancel,
                            onPressed: () =>
                                action('cancel', {'execution': q['id']}),
                            icon: ReiconView(
                              Reicons.close,
                              size: Ic.small,
                              color: c.muted,
                            ),
                          ),
                        ],
                      ),
                    );
                  },
                ),
            ],
          ),
        Section(
          title: l.discTurnsTitle,
          children: [
            if (turns.isEmpty)
              Padding(
                padding: const EdgeInsets.all(16),
                child: Text(
                  l.discTurnsEmpty,
                  style: TextStyle(fontSize: Fs.small, color: c.muted),
                ),
              )
            else
              for (final t in turns.reversed)
                RowTile(
                  leading: Text(
                    l.discTurnIndex(t.index),
                    style: mono(Fs.small, color: c.faint),
                  ),
                  title: Text(
                    t.title.isEmpty ? l.discTurnIndex(t.index) : t.title,
                    maxLines: 2,
                  ),
                  trailing: t.starred
                      ? ReiconView(Reicons.star, size: Ic.inline, color: c.honey)
                      : null,
                  onTap: () {
                    Navigator.pop(sheet);
                    unawaited(locate(t.promptId));
                  },
                ),
          ],
        ),
        if (state.keys.isNotEmpty)
          Section(
            title: l.discKey,
            children: [
              for (final m in state.keys)
                RowTile(
                  leading: ReiconView(
                    Reicons.star,
                    size: Ic.medium,
                    color: c.honey,
                  ),
                  title: Text(discAuthorName(m, state.collab)),
                  subtitle: Text(discText(m, 'body'), maxLines: 2),
                  onTap: () {
                    Navigator.pop(sheet);
                    unawaited(locate(discText(m, 'id')));
                  },
                ),
            ],
          ),
      ],
    );
  }

  Widget _larkTabList(BuildContext sheet, ScrollController scrollCtl) {
    final l = sheet.l10n;
    final c = PosseColors.of(sheet);
    final disc = state.discussion;
    final syncOn = disc['larkSyncChatter'] == true;
    final chatName = discText(disc, 'larkChatName');
    return ListView(
      controller: scrollCtl,
      padding: const EdgeInsets.only(top: 4, bottom: 24),
      children: [
        Section(
          title: l.discLarkSyncTitle,
          children: [
            if (chatName.isNotEmpty)
              RowTile(
                title: Text(chatName),
                subtitle: Text(l.discLarkSource),
                chevron: false,
              ),
            SwitchListTile.adaptive(
              value: syncOn,
              onChanged: writable
                  ? (v) => unawaited(setLarkSyncChatter(v))
                  : null,
              title: Text(
                l.discLarkSyncChatterLabel,
                style: TextStyle(fontSize: Fs.body, color: c.text),
              ),
              subtitle: Text(
                l.discLarkSyncChatterHint,
                style: TextStyle(fontSize: Fs.small, color: c.muted),
              ),
            ),
            Padding(
              padding: const EdgeInsets.fromLTRB(16, 4, 16, 12),
              child: Text(
                l.discLarkSyncOutboundHint,
                style: TextStyle(
                  fontSize: Fs.small,
                  height: Lh.body,
                  color: c.muted,
                ),
              ),
            ),
          ],
        ),
      ],
    );
  }

  Widget _envTabList(BuildContext sheet, ScrollController scrollCtl) {
    final l = sheet.l10n;
    final c = PosseColors.of(sheet);
    final disc = state.discussion;
    final collab = state.collab;
    final host = disc['mirror'] != true;
    final members = activeMembers;
    final people = discList(collab['people']);
    final requests = discList(collab['requests'])
        .where((r) => r['state'] == 'pending')
        .toList();
    final editable = host && writable;
    final shownError = error;
    return ListView(
      controller: scrollCtl,
      padding: const EdgeInsets.only(top: 4, bottom: 24),
      children: [
        if (shownError != null)
          NoticeBar(
            friendlyError(shownError, l),
            onClose: () => update(() => error = null),
          ),
        Section(
          children: [
            InkWell(
              onTap: editable ? () => rename(disc) : null,
              highlightColor: c.wash,
              child: Padding(
                padding: const EdgeInsets.fromLTRB(16, 14, 10, 14),
                child: Row(
                  children: [
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            discText(disc, 'title'),
                            style: TextStyle(
                              fontSize: Fs.title,
                              fontWeight: Fw.bold,
                              color: c.text,
                            ),
                          ),
                          if (discText(disc, 'description').isNotEmpty) ...[
                            const SizedBox(height: 4),
                            Text(
                              discText(disc, 'description'),
                              style: TextStyle(
                                fontSize: Fs.small,
                                height: Lh.body,
                                color: c.muted,
                              ),
                            ),
                          ],
                        ],
                      ),
                    ),
                    if (editable)
                      ReiconView(
                        Reicons.chevronRight,
                        size: Ic.medium,
                        color: c.faint,
                      ),
                  ],
                ),
              ),
            ),
            if (editable &&
                (discText(disc, 'botId').isNotEmpty ||
                    discText(disc, 'botRoleId').isNotEmpty) &&
                widget.api.model.worktrees.any((w) => !w.isChat))
              RowTile(
                leading: ReiconView(
                  Reicons.folder,
                  size: Ic.medium,
                  color: c.muted,
                ),
                title: Text(l.botsSwitchWorkspace),
                trailing: Text(
                  botChatWorkspaceLabel(disc).isEmpty
                      ? l.botsAutoWorkspace
                      : botChatWorkspaceLabel(disc),
                  style: TextStyle(fontSize: Fs.small, color: c.muted),
                ),
                chevron: true,
                onTap: () => unawaited(switchBotWorkspace(sheet)),
              ),
          ],
        ),
        Section(
          title: l.discMembers,
          inset: 16 + Ic.large + 12,
          children: [
            for (final m in members) memberRow(m, onTap: memberTap(m)),
          ],
        ),
        if (people.isNotEmpty)
          Section(
            title: l.discPeople,
            inset: 16 + Ic.large + 12,
            children: [
              for (final p in people)
                RowTile(
                  leading: p['fp'] == selfFp
                      ? selfAvatar(Ic.large)
                      : personAvatar(p, discText(p, 'name'), Ic.large),
                  title: Text(
                    [
                      discText(p, 'name'),
                      if (p['fp'] == discText(collab, 'self')) l.discYou,
                      if (p['host'] == true) l.discHost,
                      if (p['role'] == 'guest') l.discGuest,
                    ].join(' · '),
                  ),
                  subtitle: Text(
                    p['online'] == true ? l.discOnline : l.discPersonOffline,
                    style: TextStyle(
                      color: p['online'] == true ? c.sage : c.muted,
                    ),
                  ),
                  chevron: p['fp'] == selfFp && ownProfile.isNotEmpty,
                  onTap: p['fp'] == selfFp && ownProfile.isNotEmpty
                      ? editProfile
                      : null,
                  trailing:
                      host &&
                          p['host'] != true &&
                          p['fp'] != discText(collab, 'self') &&
                          p['state'] == 'active'
                      ? TextButton(
                          style: TextButton.styleFrom(
                            backgroundColor: Colors.transparent,
                            foregroundColor: c.danger,
                          ),
                          onPressed: () => action('person.remove', {
                            'discussion': widget.room,
                            'person': p['fp'],
                          }, title: l.discRemove),
                          child: Text(l.discRemove),
                        )
                      : null,
                ),
              for (final r in requests)
                RowTile(
                  leading: initial(discText(r, 'name'), Ic.large),
                  title: Text(
                    [
                      discText(r, 'name'),
                      if (r['role'] == 'guest') l.discGuest,
                    ].join(' · '),
                  ),
                  chevron: false,
                  trailing: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      TextButton(
                        onPressed: () => action('decide', {
                          'request': r['id'],
                          'approve': false,
                        }),
                        child: Text(l.discReject),
                      ),
                      FilledButton(
                        onPressed: () => action('decide', {
                          'request': r['id'],
                          'approve': true,
                        }),
                        child: Text(l.discApprove),
                      ),
                    ],
                  ),
                ),
            ],
          ),
        Section(
          children: [
            if (host) ...[
              RowTile(
                title: Text(
                  disc['status'] == 'archived'
                      ? l.discRestore
                      : l.discArchive,
                ),
                chevron: false,
                onTap: () => action(
                  'archive',
                  {
                    'discussion': widget.room,
                    'archived': disc['status'] != 'archived',
                  },
                  title: disc['status'] == 'archived'
                      ? l.discRestore
                      : l.discArchive,
                ),
              ),
            ] else
              RowTile(
                title: Text(
                  l.discLeave,
                  style: TextStyle(color: c.danger),
                ),
                chevron: false,
                onTap: () => action('leave', {
                  'discussion': widget.room,
                }, title: l.discLeave),
              ),
          ],
        ),
      ],
    );
  }

  /// 摘要由成员写：挑一个能用的 Agent（只有一个就直接用它），给它发一条请求，它存好摘要再回复。
  Future<void> summarize(BuildContext sheet) async {
    final l = context.l10n;
    final usable = activeMembers.where(canUse).toList();
    var target = usable.length == 1 ? discText(usable.first, 'id') : null;
    target ??= await showModalBottomSheet<String>(
      context: sheet,
      showDragHandle: true,
      isScrollControlled: true,
      useSafeArea: true,
      constraints: BoxConstraints(
        maxHeight: MediaQuery.sizeOf(sheet).height * 0.85,
      ),
      builder: (picker) => SingleChildScrollView(
        padding: EdgeInsets.only(bottom: MediaQuery.paddingOf(picker).bottom),
        child: Section(
          children: [
            for (final m in usable)
              RowTile(
                leading: AgentTile(agent: discText(m, 'agent'), size: Ic.large),
                title: Text(discText(m, 'name')),
                chevron: false,
                onTap: () => Navigator.pop(picker, discText(m, 'id')),
              ),
          ],
        ),
      ),
    );
    if (target == null || !mounted) return;
    await action('post', {
      'discussion': widget.room,
      'target': target,
      'body': l.discSummarizeRequest,
      'clientId': discRequestId(),
    });
    if (sheet.mounted) Navigator.pop(sheet);
  }

  /// 点成员：自己的进编辑页（打开终端、重启、移除也在那里）；不能改时（归档、断线）有终端就直接打开。
  VoidCallback? memberTap(DiscJson m) {
    if (!discMine(m, widget.self)) return null;
    if (writable) return () => member(m);
    final live =
        discText(m, 'worker').isNotEmpty &&
        !['gone', 'shell', null].contains(state.live[discText(m, 'worker')]);
    return live ? () => worker(m) : null;
  }

  Future<void> rename(DiscJson disc) async {
    final l = context.l10n;
    await discussionForm(
      context,
      widget.api,
      l.discRename,
      'update',
      {'discussion': widget.room, ...disc},
      {'title': l.discName, 'description': l.discDescription},
    );
    await state.poll();
  }
}
