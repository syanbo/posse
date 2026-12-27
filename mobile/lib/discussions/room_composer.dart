part of 'room.dart';

/// 打 @ 时弹出的一项：本讨论的可用 Agent 成员。
class _AtCandidate {
  const _AtCandidate({required this.member});
  final DiscJson member;
  String get name => discText(member, 'name');
}

/// 光标前正在打的 @：返回 @ 的位置和后面打的字；没有返回 -1。
/// @ 前面紧挨着英文字母、数字时（邮箱）不算；@ 和光标之间有空白就不算。和桌面的 atToken 一致。
(int, String) discAtToken(String text, int caret) {
  final r = text.runes.toList();
  caret = caret.clamp(0, r.length);
  for (var i = caret - 1; i >= 0; i--) {
    final ch = String.fromCharCode(r[i]);
    if (ch.trim().isEmpty) return (-1, '');
    if (ch == '@' || ch == '\uFF20') {
      if (i > 0 &&
          RegExp(r'[A-Za-z0-9]').hasMatch(String.fromCharCode(r[i - 1]))) {
        return (-1, '');
      }
      return (i, String.fromCharCodes(r.sublist(i + 1, caret)));
    }
  }
  return (-1, '');
}

extension _ComposerViews on _DiscussionRoomState {
  List<DiscJson> get activeMembers =>
      state.members.where((m) => m['removedAt'] == null).toList();

  /// 1:1 机器人直聊或单机器人飞书会话中默认直达的机器人成员；普通群聊返回 null。
  DiscJson? get singleDirectBot {
    final botId = discText(state.discussion, 'botId').isNotEmpty
        ? discText(state.discussion, 'botId')
        : discText(state.discussion, 'botRoleId');
    final isLark = state.discussion['lark'] == true;
    if (botId.isEmpty && !isLark) return null;
    if (botId.isNotEmpty) {
      for (final m in activeMembers) {
        final mb = discText(m, 'botId').isNotEmpty
            ? discText(m, 'botId')
            : discText(m, 'roleId');
        if (mb == botId) return m;
      }
    }
    return activeMembers.length == 1 ? activeMembers.first : null;
  }

  /// 本机成员均可用。
  bool canUse(DiscJson m) => discMine(m, widget.self);

  int get caret {
    final s = input.selection;
    final text = input.text;
    // selection 按 UTF-16 计，@ 的位置按字符计
    final end = s.isValid ? s.baseOffset.clamp(0, text.length) : text.length;
    return text.substring(0, end).runes.length;
  }

  List<_AtCandidate> atCandidates(String query) {
    final q = query.toLowerCase();
    bool match(String name) => q.isEmpty || name.toLowerCase().contains(q);
    return [
      for (final m in activeMembers)
        if (match(discText(m, 'name')) && canUse(m)) _AtCandidate(member: m),
    ];
  }

  void addTarget(String id) {
    if (id.isEmpty ||
        targets.contains(id) ||
        targets.length >= discMaxTargets) {
      return;
    }
    targets = [...targets, id];
    mention = '';
    autoTarget = '';
  }

  void removeTarget(String id) {
    targets = targets.where((t) => t != id).toList();
    autoTarget = '';
  }

  /// 引用消息：若是仍在讨论中且可用的 Agent 消息，且当前未手动选接收者，则自动预选该 Agent。
  void quoteMessage(DiscJson m) {
    quote = discText(m, 'id');
    answering = '';
    answerTo = '';
    final kind = discText(m, 'kind');
    final authorMember = discText(m, 'authorMember');
    if (authorMember.isNotEmpty &&
        const {'reply', 'question', 'delegate'}.contains(kind) &&
        targets.isEmpty &&
        mention.isEmpty) {
      final mem = activeMembers
          .where((x) => x['id'] == authorMember)
          .firstOrNull;
      if (mem != null && canUse(mem)) {
        targets = [authorMember];
        autoTarget = authorMember;
      }
    }
  }

  /// 取消引用：若接收者仍是引用时自动预选的那一个且用户未改动，一并收回。
  void clearQuote() {
    quote = '';
    if (autoTarget.isNotEmpty &&
        targets.length == 1 &&
        targets.first == autoTarget) {
      targets = [];
    }
    autoTarget = '';
  }

  /// 选中一项：追加到接收者列表（最多 8 个），从正文里去掉 @ 和打的字。
  void pickAt(int at, String query, _AtCandidate x) {
    final r = input.text.runes.toList();
    final end = (at + 1 + query.runes.length).clamp(0, r.length);
    addTarget(discText(x.member, 'id'));
    final before = String.fromCharCodes(r.sublist(0, at));
    input.value = TextEditingValue(
      text: before + String.fromCharCodes(r.sublist(end)),
      selection: TextSelection.collapsed(offset: before.length),
    );
    update(() {});
    scheduleSave();
  }

  Widget atPicker() {
    if (!writable || pending != null || answering.isNotEmpty) {
      return const SizedBox.shrink();
    }
    final (at, query) = discAtToken(input.text, caret);
    if (at < 0) return const SizedBox.shrink();
    final list = atCandidates(query);
    if (list.isEmpty) return const SizedBox.shrink();
    final c = PosseColors.of(context);
    return Container(
      constraints: const BoxConstraints(maxHeight: 240),
      margin: const EdgeInsets.fromLTRB(10, 0, 10, 6),
      decoration: BoxDecoration(
        color: c.raised,
        borderRadius: BorderRadius.circular(Rd.card),
        border: Border.all(color: c.line),
        boxShadow: [
          BoxShadow(
            color: c.shadow,
            blurRadius: 16,
            offset: const Offset(0, 4),
          ),
        ],
      ),
      clipBehavior: Clip.antiAlias,
      child: ListView(
        shrinkWrap: true,
        padding: const EdgeInsets.symmetric(vertical: 4),
        children: [
          for (final x in list)
            InkWell(
              onTap: () => pickAt(at, query, x),
              highlightColor: c.wash,
              child: Padding(
                padding: const EdgeInsets.symmetric(
                  horizontal: 12,
                  vertical: 8,
                ),
                child: Row(
                  children: [
                    AgentTile(
                      agent: discText(x.member, 'agent'),
                      size: Ic.button,
                    ),
                    const SizedBox(width: 10),
                    Expanded(
                      child: Text(
                        x.name,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: TextStyle(fontSize: Fs.body, color: c.text),
                      ),
                    ),
                    if (targets.contains(discText(x.member, 'id')))
                      ReiconView(
                        Reicons.check,
                        size: Ic.inline,
                        color: c.accent,
                      ),
                  ],
                ),
              ),
            ),
        ],
      ),
    );
  }

  Widget chip(
    String text,
    VoidCallback? onRemove, {
    Color? color,
    Widget? leading,
    VoidCallback? onTap,
  }) {
    final c = PosseColors.of(context);
    return GestureDetector(
      onTap: onTap,
      child: Container(
        padding: EdgeInsets.fromLTRB(8, 4, onRemove == null ? 8 : 4, 4),
        decoration: BoxDecoration(
          color: color == null ? c.fill : c.soft(color),
          borderRadius: BorderRadius.circular(Rd.button),
        ),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            if (leading != null) ...[leading, const SizedBox(width: 4)],
            ConstrainedBox(
              constraints: const BoxConstraints(maxWidth: 200),
              child: Text(
                text,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(fontSize: Fs.small, color: color ?? c.text),
              ),
            ),
            if (onRemove != null) ...[
              const SizedBox(width: 2),
              GestureDetector(
                onTap: onRemove,
                child: ReiconView(
                  Reicons.close,
                  size: Ic.inline,
                  color: c.faint,
                ),
              ),
            ],
          ],
        ),
      ),
    );
  }

  Widget composer() {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final locked = pending != null;
    if (!writable) {
      if (voice.isBusy) {
        unawaited(voice.cancel());
      }
      return SafeArea(
        top: false,
        child: Container(
          width: double.infinity,
          margin: const EdgeInsets.fromLTRB(12, 4, 12, 8),
          padding: const EdgeInsets.all(14),
          decoration: BoxDecoration(
            color: c.fill,
            borderRadius: BorderRadius.circular(Rd.composer),
          ),
          child: Text(
            unavailable,
            style: TextStyle(
              fontSize: Fs.small,
              height: Lh.body,
              color: c.muted,
            ),
          ),
        ),
      );
    }
    final targetRows = <DiscJson>[
      for (final id in targets)
        if (activeMembers.any((m) => m['id'] == id))
          activeMembers.firstWhere((m) => m['id'] == id),
    ];
    final quoteRow = state.messages.where((m) => m['id'] == quote).firstOrNull;
    final chips = [
      if (answering.isNotEmpty)
        chip(
          l.discAnswerTo(answerTo),
          locked
              ? null
              : () {
                  update(() {
                    answering = '';
                    answerTo = '';
                  });
                  scheduleSave();
                },
          color: c.honey,
        ),
      for (final m in targetRows)
        chip(
          '@${discText(m, 'name')}',
          locked
              ? null
              : () {
                  update(() => removeTarget(discText(m, 'id')));
                  scheduleSave();
                },
          color: c.accent,
          leading: AgentTile(agent: discText(m, 'agent'), size: Ic.inline),
        ),
      if (mention.isNotEmpty)
        chip(
          '@$mention',
          locked
              ? null
              : () {
                  update(() => mention = '');
                  scheduleSave();
                },
          color: c.accent,
        ),
      if (quote.isNotEmpty)
        chip(
          '${l.discQuote} · ${quoteRow == null ? '' : plainSnippet(discText(quoteRow, 'body'))}',
          locked
              ? null
              : () {
                  update(clearQuote);
                  scheduleSave();
                },
          onTap: () => locate(quote),
        ),
    ];
    // 回答不带附件：回答模式下先藏起来，回到发言时还在
    final trayAttachments = answering.isEmpty
        ? [
            for (final a in attachments)
              ComposerAttachment(
                name: discText(a, 'name'),
                bytes: attachmentPreviews[discText(a, 'staged')],
                sizeBytes: a['size'] is num ? (a['size'] as num).toInt() : null,
                isImage:
                    isImageFile(discText(a, 'name')) ||
                    discText(a, 'type').startsWith('image/'),
              ),
          ]
        : const <ComposerAttachment>[];
    final directBot = singleDirectBot;
    final hint = answering.isNotEmpty
        ? l.discAnswerHint
        : targetRows.length == 1
        ? l.discMessageHintTo(discText(targetRows.first, 'name'))
        : targetRows.length > 1
        ? l.discMessageHintToMany(
            discText(targetRows.first, 'name'),
            targetRows.length - 1,
          )
        : directBot != null
        ? l.discMessageHintTo(discText(directBot, 'name'))
        : l.discMessageHint;
    if (!locked && deferredVoiceDraft.isNotEmpty) {
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted) flushDeferredVoiceDraft();
      });
    }
    return ListenableBuilder(
      listenable: Listenable.merge([voice, input]),
      builder: (context, _) {
        final busyVoice = voice.isBusy;
        final ready =
            !sending &&
            !uploading &&
            !busyVoice &&
            (locked ||
                input.text.trim().isNotEmpty ||
                answering.isEmpty && attachments.isNotEmpty);
        final queuedCount = state.executions
            .where((x) => x['state'] == 'queued' && discMine(x, widget.self))
            .length;
        final showQuickStrip =
            !locked && answering.isEmpty && (queuedCount > 0 || isLarkGroup);
        return SafeArea(
          top: false,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              atPicker(),
              if (showQuickStrip)
                SizedBox(
                  height: 32,
                  child: ListView(
                    scrollDirection: Axis.horizontal,
                    padding: const EdgeInsets.symmetric(
                      horizontal: 12,
                      vertical: 2,
                    ),
                    children: [
                      if (queuedCount > 0) ...[
                        chip(
                          l.discQueueManage(queuedCount),
                          null,
                          color: c.honey,
                          onTap: () => unawaited(details(initialTab: 'turns')),
                        ),
                        const SizedBox(width: 6),
                      ],
                      if (isLarkGroup)
                        chip(
                          syncToLark
                              ? l.discLarkSendGroup
                              : l.discLarkSendLocal,
                          null,
                          color: syncToLark ? c.sky : null,
                          onTap: () => update(() => syncToLark = !syncToLark),
                        ),
                    ],
                  ),
                ),
              if (locked)
                Padding(
                  key: const ValueKey('room-composer-locked-slot'),
                  padding: const EdgeInsets.fromLTRB(16, 0, 8, 2),
                  child: Row(
                    children: [
                      Expanded(
                        child: Text(
                          l.discUnknown,
                          style: TextStyle(fontSize: Fs.small, color: c.muted),
                        ),
                      ),
                      TextButton(
                        onPressed: sending ? null : editDraft,
                        child: Text(l.discEditDraft),
                      ),
                    ],
                  ),
                ),
              Padding(
                key: const ValueKey('room-composer-input-slot'),
                padding: const EdgeInsets.fromLTRB(10, 2, 10, 6),
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    if (voice.hasFailedRetry)
                      VoiceRetryStrip(
                        controller: voice,
                        enabled: !locked && !sending,
                      ),
                    Container(
                      decoration: BoxDecoration(
                        color: c.card,
                        borderRadius: BorderRadius.circular(Rd.composer),
                        border: Border.all(
                          color: voiceCapsuleBorderColor(c, voice: voice),
                        ),
                      ),
                      padding: const EdgeInsets.all(4),
                      child: Column(
                        mainAxisSize: MainAxisSize.min,
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          if (trayAttachments.isNotEmpty)
                            ComposerAttachmentTray(
                              attachments: trayAttachments,
                              enabled:
                                  !locked &&
                                  !sending &&
                                  !uploading &&
                                  !busyVoice,
                              showRef: false,
                              onRemove: (index) {
                                if (index >= 0 && index < attachments.length) {
                                  unawaited(
                                    removeAttachment(attachments[index]),
                                  );
                                }
                              },
                              onTap: (index) {
                                if (index >= 0 &&
                                    index < trayAttachments.length) {
                                  unawaited(
                                    openAttachmentPreview(
                                      index,
                                      trayAttachments[index],
                                    ),
                                  );
                                }
                              },
                            ),
                          if (chips.isNotEmpty)
                            Padding(
                              padding: const EdgeInsets.fromLTRB(6, 4, 6, 2),
                              child: Wrap(
                                spacing: 6,
                                runSpacing: 6,
                                children: chips,
                              ),
                            ),
                          Row(
                            crossAxisAlignment: CrossAxisAlignment.end,
                            children: [
                              ComposerIconButton(
                                icon: Reicons.add,
                                iconSize: Ic.button,
                                tooltip: l.discAddFile,
                                onPressed:
                                    locked ||
                                        pickingAttachment ||
                                        attaching ||
                                        uploading ||
                                        sending ||
                                        busyVoice ||
                                        answering.isNotEmpty
                                    ? null
                                    : pickAttachment,
                                color: answering.isNotEmpty
                                    ? c.faint
                                    : (trayAttachments.isEmpty
                                          ? c.muted
                                          : c.accent),
                              ),
                              ComposerIconButton(
                                key: const Key('room-composer-snippets'),
                                icon: Reicons.snippets,
                                iconSize: Ic.medium,
                                tooltip: l.snippetsTitle,
                                onPressed:
                                    locked || sending || uploading || busyVoice
                                    ? null
                                    : () => unawaited(openSnippets()),
                                color: c.muted,
                              ),
                              Expanded(
                                child: VoiceInlineField(
                                  controller: input,
                                  voice: voice,
                                  enabled: !locked && !sending,
                                  padding: const EdgeInsets.fromLTRB(
                                    6,
                                    6,
                                    4,
                                    6,
                                  ),
                                  child: TextField(
                                    controller: input,
                                    focusNode: focus,
                                    enabled: !locked,
                                    minLines: 1,
                                    maxLines: 6,
                                    keyboardType: TextInputType.text,
                                    textInputAction: TextInputAction.send,
                                    // 保持 enableInteractiveSelection 恒定，防止空框获焦后 iOS 键盘滑移光标失效
                                    magnifierConfiguration: input.text.isEmpty
                                        ? TextMagnifierConfiguration.disabled
                                        : null,
                                    onEditingComplete: () =>
                                        input.clearComposing(),
                                    onSubmitted: (_) {
                                      if (ready) send();
                                    },
                                    onChanged: (_) => update(() {}),
                                    onTap: () => update(() {}),
                                    style: TextStyle(
                                      fontSize: Fs.body,
                                      color: c.text,
                                    ),
                                    decoration: InputDecoration(
                                      hintText: hint,
                                      hintMaxLines: 1,
                                      filled: false,
                                      border: InputBorder.none,
                                      enabledBorder: InputBorder.none,
                                      focusedBorder: InputBorder.none,
                                      disabledBorder: InputBorder.none,
                                      isDense: true,
                                      contentPadding: const EdgeInsets.fromLTRB(
                                        6,
                                        6,
                                        4,
                                        6,
                                      ),
                                    ),
                                  ),
                                ),
                              ),
                              if (busyVoice)
                                VoiceInlineTrailing(controller: voice),
                              // 手机键盘打 @ 要切一次键盘：这里一下插进去，弹出候选；1:1 机器人直聊免 @，隐藏该按钮
                              if (!busyVoice &&
                                  answering.isEmpty &&
                                  !locked &&
                                  directBot == null)
                                ComposerIconButton(
                                  icon: Reicons.atSign,
                                  tooltip: l.discAtButton,
                                  onPressed: insertAt,
                                ),
                              if (!busyVoice || voice.isHolding)
                                VoiceMicButton(
                                  controller: voice,
                                  onPressed: locked || sending
                                      ? null
                                      : voice.start,
                                ),
                              if (!busyVoice) ...[
                                const SizedBox(width: 4),
                                ComposerSendButton(
                                  ready: ready,
                                  busy: sending,
                                  icon: locked
                                      ? Reicons.refresh
                                      : Reicons.arrowUp,
                                  tooltip: locked ? l.discRetry : l.discSend,
                                  onPressed: send,
                                  onLongPress: locked
                                      ? null
                                      : () => insertComposerNewline(
                                          input,
                                          focusNode: focus,
                                          onChanged: (_) => update(() {}),
                                        ),
                                ),
                              ],
                            ],
                          ),
                        ],
                      ),
                    ),
                  ],
                ),
              ),
            ],
          ),
        );
      },
    );
  }

  /// 在光标处插一个 @（前面不是空白时先补一个空格，免得被当成邮箱），弹出候选。
  void insertAt() {
    final text = input.text;
    final sel = input.selection;
    final at = sel.isValid ? sel.baseOffset.clamp(0, text.length) : text.length;
    final before = text.substring(0, at);
    final pad = before.isEmpty || before.endsWith(' ') || before.endsWith('\n')
        ? ''
        : ' ';
    final next = '$before$pad@';
    input.value = TextEditingValue(
      text: next + text.substring(at),
      selection: TextSelection.collapsed(offset: next.length),
    );
    focus.requestFocus();
    update(() {});
  }

  /// 加附件：照片或文件。
  Future<void> pickAttachment() async {
    if (pickingAttachment ||
        attaching ||
        uploading ||
        sending ||
        pending != null ||
        !writable ||
        answering.isNotEmpty) {
      return;
    }
    FocusManager.instance.primaryFocus?.unfocus();
    update(() => pickingAttachment = true);
    final bool? photo;
    try {
      final l = context.l10n;
      final c = PosseColors.of(context);
      photo = await showModalBottomSheet<bool>(
        context: context,
        showDragHandle: true,
        isScrollControlled: true,
        useSafeArea: true,
        builder: (sheet) {
          final keyboard = MediaQuery.viewInsetsOf(sheet).bottom;
          final bottom = keyboard > 0
              ? 0.0
              : MediaQuery.paddingOf(sheet).bottom;
          return Padding(
            padding: EdgeInsets.only(bottom: keyboard),
            child: SingleChildScrollView(
              padding: EdgeInsets.only(bottom: bottom),
              child: Section(
                children: [
                  RowTile(
                    leading: ReiconView(Reicons.image, color: c.muted),
                    title: Text(l.discAddPhoto),
                    chevron: false,
                    onTap: () => Navigator.pop(sheet, true),
                  ),
                  RowTile(
                    leading: ReiconView(Reicons.file, color: c.muted),
                    title: Text(l.discAddFile),
                    chevron: false,
                    onTap: () => Navigator.pop(sheet, false),
                  ),
                ],
              ),
            ),
          );
        },
      );
    } finally {
      update(() => pickingAttachment = false);
    }
    if (photo != null && mounted) await attach(photo: photo);
  }

  /// 点击托盘里的待发附件弹出预览与移出面板（讨论附件不暴露宿主机磁盘路径）。
  Future<void> openAttachmentPreview(int index, ComposerAttachment item) async {
    if (index < 0 || index >= attachments.length) return;
    final target = attachments[index];
    final action = await showComposerAttachmentSheet(
      context,
      attachment: item,
      index: index,
      showRef: false,
      showPath: false,
    );
    if (!mounted || action != ComposerAttachmentAction.remove) return;
    if (!writable ||
        answering.isNotEmpty ||
        pending != null ||
        sending ||
        uploading ||
        voice.isBusy) {
      return;
    }
    if (attachments.contains(target)) {
      await removeAttachment(target);
    }
  }
}
