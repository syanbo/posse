part of 'room.dart';

extension _ComposerViews on _DiscussionRoomState {
  List<DiscJson> get activeMembers =>
      state.members.where((m) => m['removedAt'] == null).toList();

  /// 1:1 机器人直聊、飞书会话或单成员会话中默认直达的机器人成员。
  DiscJson? get singleDirectBot {
    if (activeMembers.isEmpty) return null;
    final botId = discText(state.discussion, 'botId');
    if (botId.isNotEmpty) {
      for (final m in activeMembers) {
        if (discText(m, 'botId') == botId) return m;
      }
      return activeMembers.first;
    }
    if (activeMembers.length == 1 || state.discussion['lark'] == true) {
      return activeMembers.first;
    }
    return null;
  }

  /// 底部统一停靠栈（与桌面及活跃会话严格同构顺序）：
  /// 1. Todo 栏 -> 2. 多级后台任务条 -> 3. 垂直编号权限审批卡 -> 4. 独立圆角排队消息托盘。
  List<Widget> dockStackWidgets() {
    final l = context.l10n;
    final todos = activeMemberTodos();
    final showTodos =
        todos.isNotEmpty && chatTodosSignature(todos) != todosDismissedSig;
    final (runningTasks, visibleTasks) = activeMemberTasks();
    final showTasks =
        (runningTasks > 0 || visibleTasks.isNotEmpty) &&
        (runningTasks > 0 ||
            chatTasksSignature(0, visibleTasks) != tasksDismissedSig);
    final validPerms = [
      for (final p in state.permissions)
        if (discText(p, 'id').isNotEmpty) p,
    ];
    final mergedQueue = mergeDiscQueueEntries(
      queuedDrafts: state.queuedDrafts,
      executions: state.executions,
      queuePaused: state.queuePaused,
      self: widget.self,
    );
    final queueEntries = <ChatQueueTrayEntry>[
      for (final entry in mergedQueue) _discQueueTrayEntry(entry, l),
    ];
    return [
      if (showTodos)
        ChatTodoBar(
          items: todos,
          collapsed: todosCollapsed,
          working: botWorking,
          onToggle: () => update(() => todosCollapsed = !todosCollapsed),
          onDismiss: todos.every((t) => t.status == 'completed')
              ? () {
                  todosAutoHideTimer?.cancel();
                  todosAutoHideArmedSig = '';
                  update(() => todosDismissedSig = chatTodosSignature(todos));
                }
              : null,
        ),
      if (showTasks)
        ChatTasksBar(
          runningCount: runningTasks,
          items: visibleTasks,
          collapsed: tasksCollapsed,
          onToggle: () => update(() {
            tasksCollapsed = !tasksCollapsed;
            tasksUserToggled = true;
          }),
          onTapTask: (item) => unawaited(
            openChatTaskItem(
              context,
              widget.api.model,
              item,
              fallbackWorktreeId: discText(state.discussion, 'workspaceId'),
              onNotice: (msg) => update(() => error = msg),
            ),
          ),
          onDismiss: runningTasks == 0
              ? () => update(
                  () => tasksDismissedSig = chatTasksSignature(0, visibleTasks),
                )
              : null,
          onOpenTerminal: liveBotWorkerMember() == null
              ? null
              : () => worker(liveBotWorkerMember()!),
        ),
      if (validPerms.isNotEmpty)
        ChatPermissionDock(
          items: [
            for (final p in validPerms)
              ChatPermissionItem(
                id: discText(p, 'id'),
                tool: discText(p, 'tool'),
                summary: discText(p, 'summary'),
                fullCommand: discText(p, 'fullCommand'),
                workspace: discText(p, 'workspace'),
                blockedSegments: discStrings(p['blockedSegments']),
                ruleLabel: discText(p, 'ruleLabel'),
                allowRoundEligible: p['allowRoundEligible'] == true,
                busy: _decidingPerms.contains(discText(p, 'id')),
              ),
          ],
          canWrite: writable,
          onDecide: (permId, behavior) =>
              unawaited(decidePermission(permId, behavior)),
          onPeekTerminal: peekPermissionTerminal,
        ),
      if (queueEntries.isNotEmpty || state.queuePaused)
        ChatQueueTray(
          entries: queueEntries,
          paused: state.queuePaused,
          collapsed: queueCollapsed,
          waitingApproval: validPerms.isNotEmpty,
          pauseErrorText: state.displayQueuePauseError,
          resumeBusy: queueResuming,
          onToggle: () => update(() => queueCollapsed = !queueCollapsed),
          onResume: state.queuePaused && writable
              ? () => unawaited(discQueueResume())
              : null,
          onSendNow: !writable
              ? null
              : (uiEntry) {
                  final match = mergedQueue
                      .where((e) => e.id == uiEntry.id)
                      .firstOrNull;
                  if (match != null) unawaited(discQueueSendNow(match));
                },
          onRecall: !writable
              ? null
              : (uiEntry) {
                  final match = mergedQueue
                      .where((e) => e.id == uiEntry.id)
                      .firstOrNull;
                  if (match?.draft != null) {
                    unawaited(discQueueRecall(match!.draft!));
                  }
                },
          onRemove: !writable
              ? null
              : (uiEntry) {
                  final match = mergedQueue
                      .where((e) => e.id == uiEntry.id)
                      .firstOrNull;
                  if (match != null) unawaited(discQueueRemove(match));
                },
          onTapThumb: (uiEntry, idx) {
            final match = mergedQueue
                .where((e) => e.id == uiEntry.id)
                .firstOrNull;
            if (match?.draft != null) {
              unawaited(openDiscQueueLightbox(match!.draft!, idx));
            }
          },
        ),
    ];
  }

  ChatQueueTrayEntry _discQueueTrayEntry(
    DiscMergedQueueEntry entry,
    AppLocalizations l,
  ) {
    if (entry.draft case final draft?) {
      final draftId = discText(draft, 'id');
      final body = plainSnippet(discText(draft, 'body'));
      final atts = discList(draft['attachments']);
      final imgAtts = [
        for (final a in atts)
          if (discText(a, 'type').startsWith('image/') ||
              isImageFile(discText(a, 'name')))
            a,
      ];
      final nonImgNames = [
        for (final a in atts)
          if (!(discText(a, 'type').startsWith('image/') ||
                  isImageFile(discText(a, 'name'))) &&
              discText(a, 'name').isNotEmpty)
            discText(a, 'name'),
      ];
      var summary = body;
      var muted = false;
      if (summary.isEmpty) {
        if (nonImgNames.isNotEmpty) {
          summary = nonImgNames.join(', ');
        } else if (imgAtts.isNotEmpty) {
          summary = l.chatImageCount(imgAtts.length);
        } else if (atts.isNotEmpty) {
          summary = l.composerAttachmentCount(atts.length);
        }
        muted = true;
      } else if (nonImgNames.isNotEmpty) {
        summary = '$summary · ${nonImgNames.join(', ')}';
      }
      return ChatQueueTrayEntry(
        id: draftId,
        summary: summary,
        summaryMuted: muted,
        thumbs: [
          for (final a in imgAtts)
            ChatQueueTrayThumb(
              label: discText(a, 'name'),
              thumbKey: '$draftId:${discText(a, 'id')}',
              loadThumb: () async {
                final t = await thumbs.get(
                  widget.room,
                  '',
                  discText(a, 'id'),
                  queueId: draftId,
                );
                return t?.bytes;
              },
              loadFull: () async {
                try {
                  return await widget.api.download(
                    widget.room,
                    '',
                    discText(a, 'id'),
                    queueId: draftId,
                  );
                } catch (_) {
                  return null;
                }
              },
            ),
        ],
        syncToLark: draft['syncToLark'] == true,
        canRecall: true,
        canSendNow: true,
        isExternal: false,
        busy: queueBusyIds.contains(draftId),
      );
    }
    final exec = entry.exec!;
    final execId = discText(exec, 'id');
    final msgId = discText(exec, 'message');
    final msg = state.messages.where((m) => m['id'] == msgId).firstOrNull;
    final parsed = msg == null
        ? const FeishuDisplayMsg(fromFeishu: false, body: '')
        : parseFeishuDisplayBody(discText(msg, 'body'));
    final body = msg == null
        ? l.discStateQueued
        : plainSnippet(parsed.fromFeishu ? parsed.body : discText(msg, 'body'));
    final sender = msg == null
        ? ''
        : (discAuthorName(msg).trim().isNotEmpty
              ? discAuthorName(msg).trim()
              : parsed.sender);
    return ChatQueueTrayEntry(
      id: execId,
      summary: body.isNotEmpty ? body : l.discStateQueued,
      summaryMuted: body.isEmpty,
      sourceTag: sender.isNotEmpty ? sender : l.discLarkSource,
      canRecall: false,
      canSendNow: entry.canPreempt,
      isExternal: true,
      busy: queueBusyIds.contains(execId),
    );
  }

  /// 引用消息。
  void quoteMessage(DiscJson m) {
    quote = discText(m, 'id');
    answering = '';
    answerTo = '';
    if (pending == null) clientId = '';
  }

  /// 取消引用。
  void clearQuote() {
    quote = '';
    if (pending == null) clientId = '';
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
    final quoteRow = state.messages.where((m) => m['id'] == quote).firstOrNull;
    final quoteAuthor = quoteRow == null ? '' : discAuthorName(quoteRow).trim();
    final quoteSnippet = quoteRow == null
        ? ''
        : plainSnippet(
            parseFeishuDisplayBody(discText(quoteRow, 'body')).body,
          );
    final quoteCapsuleText = quoteAuthor.isNotEmpty
        ? l.discReplyTo(
            quoteAuthor,
            quoteSnippet.isNotEmpty ? quoteSnippet : l.discQuote,
          )
        : l.discReplyPrefix(
            quoteSnippet.isNotEmpty ? quoteSnippet : l.discQuote,
          );
    // 回答不带附件：回答模式下先藏起来，回到发言时还在；召回附件排在前面与新附件共用 48×48 托盘。
    final trayAttachments = answering.isEmpty
        ? [
            for (final r in recalledAttachments)
              _recalledAttachmentFromMap(
                r,
                loadThumb: () async {
                  final t = await thumbs.get(
                    widget.room,
                    '',
                    discText(r, 'attachmentId'),
                    recalledToken: discText(r, 'token'),
                  );
                  return t?.bytes;
                },
              ),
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
    final ctxBrief = activeMemberContext();
    final showContextGauge =
        activeContextMemberId().isNotEmpty || (ctxBrief?.known == true);
    final hint = answering.isNotEmpty
        ? l.discAnswerHint
        : directBot != null
        ? (botWorking
              ? l.chatQueueReplyHint(discText(directBot, 'name'))
              : l.discMessageHintTo(discText(directBot, 'name')))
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
        final hasDraftContent =
            locked ||
            input.text.trim().isNotEmpty ||
            (answering.isEmpty &&
                (attachments.isNotEmpty || recalledAttachments.isNotEmpty));
        final ready = !sending && !uploading && !busyVoice && hasDraftContent;
        final showStop = botWorking && !locked && !busyVoice;
        final showQuickStrip = !locked && answering.isEmpty && isLarkGroup;
        return SafeArea(
          top: false,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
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
                                final recalledLen = recalledAttachments.length;
                                if (index >= 0 && index < recalledLen) {
                                  update(() {
                                    recalledAttachments.removeAt(index);
                                    if (pending == null) clientId = '';
                                  });
                                  scheduleSave();
                                } else {
                                  final attIdx = index - recalledLen;
                                  if (attIdx >= 0 &&
                                      attIdx < attachments.length) {
                                    unawaited(
                                      removeAttachment(attachments[attIdx]),
                                    );
                                  }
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
                          if (answering.isNotEmpty)
                            Padding(
                              padding: const EdgeInsets.fromLTRB(6, 4, 6, 2),
                              child: chip(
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
                            ),
                          if (quote.isNotEmpty)
                            Padding(
                              padding: const EdgeInsets.fromLTRB(6, 4, 6, 2),
                              child: GestureDetector(
                                onTap: () => locate(quote),
                                child: Container(
                                  padding: const EdgeInsets.symmetric(
                                    horizontal: 8,
                                    vertical: 4,
                                  ),
                                  decoration: BoxDecoration(
                                    color: c.wash,
                                    borderRadius: BorderRadius.circular(
                                      Rd.button,
                                    ),
                                  ),
                                  child: Row(
                                    children: [
                                      Expanded(
                                        child: Text(
                                          quoteCapsuleText,
                                          maxLines: 1,
                                          overflow: TextOverflow.ellipsis,
                                          style: TextStyle(
                                            fontSize: Fs.small,
                                            color: c.muted,
                                          ),
                                        ),
                                      ),
                                      if (!locked) ...[
                                        const SizedBox(width: 4),
                                        GestureDetector(
                                          onTap: () {
                                            update(clearQuote);
                                            scheduleSave();
                                          },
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
                              if (showContextGauge && !busyVoice)
                                Padding(
                                  padding: const EdgeInsets.only(bottom: 4),
                                  child: ContextGaugeButton(
                                    percent: ctxBrief?.known == true
                                        ? ctxBrief!.percent
                                        : null,
                                    usedTokens: ctxBrief?.known == true
                                        ? ctxBrief!.used
                                        : 0,
                                    onTap: () =>
                                        unawaited(openDiscContextSheet()),
                                  ),
                                ),
                              if (busyVoice)
                                VoiceInlineTrailing(controller: voice),
                              if (!busyVoice || voice.isHolding)
                                VoiceMicButton(
                                  controller: voice,
                                  onPressed: locked || sending
                                      ? null
                                      : voice.start,
                                ),
                              if (showStop) ...[
                                const SizedBox(width: 4),
                                ChatStopButton(
                                  busy: stopping,
                                  onPressed: () => unawaited(softStopBot()),
                                ),
                              ],
                              if (!busyVoice && (!showStop || hasDraftContent)) ...[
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
    final recalledLen = recalledAttachments.length;
    if (index < 0 || index >= recalledLen + attachments.length) return;
    final isRecalled = index < recalledLen;
    final target = isRecalled
        ? recalledAttachments[index]
        : attachments[index - recalledLen];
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
    if (isRecalled) {
      if (recalledAttachments.contains(target)) {
        update(() {
          recalledAttachments.remove(target);
          if (pending == null) clientId = '';
        });
        scheduleSave();
      }
      return;
    }
    if (attachments.contains(target)) {
      await removeAttachment(target);
    }
  }
}

ComposerAttachment _recalledAttachmentFromMap(
  DiscJson r, {
  required Future<Uint8List?> Function() loadThumb,
}) {
  final name = discText(r, 'name');
  final token = discText(r, 'token');
  final attId = discText(r, 'attachmentId');
  final isImage = isImageFile(name) || discText(r, 'type').startsWith('image/');
  return ComposerAttachment(
    name: name,
    sizeBytes: r['size'] is num ? (r['size'] as num).toInt() : null,
    isImage: isImage,
    recalledToken: token,
    recalledAttachmentId: attId,
    thumbKey: 'rec:$token/$attId',
    loadThumb: isImage ? loadThumb : null,
  );
}
