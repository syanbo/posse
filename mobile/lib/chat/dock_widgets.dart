import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/loading.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import 'models.dart';

/// 可折叠 Todo 栏：全部完成时支持自动平滑退场与手动收起。
class ChatTodoBar extends StatelessWidget {
  const ChatTodoBar({
    super.key,
    required this.items,
    required this.collapsed,
    required this.working,
    required this.onToggle,
    this.onDismiss,
  });

  final List<ChatTodoItem> items;
  final bool collapsed;
  final bool working;
  final VoidCallback onToggle;
  final VoidCallback? onDismiss;

  @override
  Widget build(BuildContext context) {
    if (items.isEmpty) return const SizedBox.shrink();
    final c = PosseColors.of(context);
    final l = context.l10n;
    var done = 0;
    var activeText = '';
    var activeInProgress = false;
    for (final it in items) {
      if (it.status == 'completed') {
        done++;
      } else if (it.status == 'in_progress' && activeText.isEmpty) {
        activeInProgress = true;
        activeText = it.activeForm.isNotEmpty ? it.activeForm : it.content;
      }
    }
    final allDone = done == items.length;
    final summary = activeText.isNotEmpty
        ? activeText
        : (allDone ? l.chatTodoAllDone : items.first.content);
    final pillBg = allDone ? c.soft(c.sage) : c.wash;
    final pillFg = allDone ? c.sage : c.muted;

    return Container(
      key: const Key('chat-todo-bar'),
      margin: const EdgeInsets.fromLTRB(10, 0, 10, 6),
      decoration: BoxDecoration(
        color: c.raised,
        borderRadius: BorderRadius.circular(Rd.card),
        border: Border.all(color: c.line),
      ),
      clipBehavior: Clip.antiAlias,
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(6, 4, 4, 4),
            child: Row(
              children: [
                Expanded(
                  child: InkWell(
                    key: const Key('chat-todo-header'),
                    borderRadius: BorderRadius.circular(Rd.button),
                    onTap: onToggle,
                    child: Padding(
                      padding: const EdgeInsets.symmetric(
                        horizontal: 6,
                        vertical: 4,
                      ),
                      child: Row(
                        children: [
                          if (allDone)
                            ReiconView(
                              Reicons.check,
                              size: Ic.inline,
                              color: c.sage,
                            )
                          else if (collapsed && working && activeInProgress)
                            HexSpinner(size: Ic.glyph, color: c.accent)
                          else
                            ReiconView(
                              Reicons.list,
                              size: Ic.inline,
                              color: c.faint,
                            ),
                          const SizedBox(width: 8),
                          Expanded(
                            child: Text(
                              summary,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: TextStyle(
                                fontSize: Fs.small,
                                fontWeight: allDone ? Fw.body : Fw.medium,
                                color: allDone ? c.muted : c.text,
                              ),
                            ),
                          ),
                          const SizedBox(width: 6),
                          Container(
                            padding: const EdgeInsets.symmetric(
                              horizontal: 6,
                              vertical: 2,
                            ),
                            decoration: BoxDecoration(
                              color: pillBg,
                              borderRadius: BorderRadius.circular(Rd.pill),
                            ),
                            child: Text(
                              '$done/${items.length}',
                              style: TextStyle(
                                fontSize: Fs.tiny,
                                fontWeight: Fw.medium,
                                color: pillFg,
                                fontFeatures: const [
                                  FontFeature.tabularFigures(),
                                ],
                              ),
                            ),
                          ),
                          const SizedBox(width: 4),
                          ReiconView(
                            collapsed
                                ? Reicons.chevronRight
                                : Reicons.chevronDown,
                            size: Ic.inline,
                            color: c.faint,
                          ),
                        ],
                      ),
                    ),
                  ),
                ),
                if (onDismiss != null)
                  IconButton(
                    key: const Key('chat-todo-dismiss'),
                    tooltip: l.chatTodoDismiss,
                    padding: const EdgeInsets.all(4),
                    constraints: const BoxConstraints(),
                    visualDensity: VisualDensity.compact,
                    onPressed: onDismiss,
                    icon: ReiconView(
                      Reicons.close,
                      size: Ic.inline,
                      color: c.faint,
                    ),
                  ),
              ],
            ),
          ),
          AnimatedSize(
            duration: reduceMotionOf(context)
                ? Duration.zero
                : const Duration(milliseconds: 180),
            curve: Curves.easeOutCubic,
            child: collapsed
                ? const SizedBox.shrink()
                : Column(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Divider(height: 1, color: c.line),
                      ConstrainedBox(
                        constraints: const BoxConstraints(maxHeight: 180),
                        child: ListView.builder(
                          shrinkWrap: true,
                          padding: const EdgeInsets.symmetric(
                            horizontal: 8,
                            vertical: 6,
                          ),
                          itemCount: items.length,
                          itemBuilder: (_, idx) {
                            final it = items[idx];
                            final inProg = it.status == 'in_progress';
                            final doneItem = it.status == 'completed';
                            return Container(
                              padding: const EdgeInsets.symmetric(
                                horizontal: 6,
                                vertical: 4,
                              ),
                              decoration: BoxDecoration(
                                color: inProg ? c.wash : Colors.transparent,
                                borderRadius: BorderRadius.circular(Rd.button),
                              ),
                              child: Row(
                                children: [
                                  if (inProg && working)
                                    HexSpinner(size: Ic.glyph, color: c.accent)
                                  else if (doneItem)
                                    ReiconView(
                                      Reicons.check,
                                      size: Ic.inline,
                                      color: c.sage,
                                    )
                                  else if (inProg)
                                    ReiconView(
                                      Reicons.sparkle,
                                      size: Ic.inline,
                                      color: c.accent,
                                    )
                                  else
                                    ReiconView(
                                      Reicons.pending,
                                      size: Ic.inline,
                                      color: c.faint,
                                    ),
                                  const SizedBox(width: 8),
                                  Expanded(
                                    child: Text(
                                      it.content,
                                      maxLines: 2,
                                      overflow: TextOverflow.ellipsis,
                                      style: TextStyle(
                                        fontSize: Fs.small,
                                        fontWeight: inProg
                                            ? Fw.medium
                                            : Fw.body,
                                        color: inProg ? c.text : c.muted,
                                        decoration: doneItem
                                            ? TextDecoration.lineThrough
                                            : null,
                                      ),
                                    ),
                                  ),
                                ],
                              ),
                            );
                          },
                        ),
                      ),
                    ],
                  ),
          ),
        ],
      ),
    );
  }
}

String _taskKindLabel(AppLocalizations l, String kind) => switch (kind) {
  'shell' => l.chatTaskKindShell,
  'daemon' => l.chatTaskKindDaemon,
  'cron' => l.chatTaskKindCron,
  'subagent' => l.chatTaskKindSubagent,
  'worker' => l.chatTaskKindWorker,
  'monitor' => l.chatTaskKindMonitor,
  _ => l.chatTaskKindUnknown,
};

String _taskStatusLabel(AppLocalizations l, ChatTaskItem item) =>
    switch (item.status) {
      'running' => l.chatTaskStatusRunning,
      'failed' =>
        item.exitCode != null
            ? l.chatTaskStatusExitCode(item.exitCode!)
            : l.chatTaskStatusFailed,
      'stopped' => l.chatTaskStatusStopped,
      _ => l.chatTaskStatusCompleted,
    };

/// 可折叠多级后台任务条：按 `depth` 缩进展示多级派发树，近期已结束 worker/失败任务自动折起保留单行完成胶囊（带 × 关闭）。
class ChatTasksBar extends StatelessWidget {
  const ChatTasksBar({
    super.key,
    required this.runningCount,
    required this.items,
    required this.collapsed,
    required this.onToggle,
    this.onTapTask,
    this.onDismiss,
    this.onOpenTerminal,
  });

  final int runningCount;
  final List<ChatTaskItem> items;
  final bool collapsed;
  final VoidCallback onToggle;
  final ValueChanged<ChatTaskItem>? onTapTask;
  final VoidCallback? onDismiss;
  final VoidCallback? onOpenTerminal;

  @override
  Widget build(BuildContext context) {
    if (runningCount <= 0 && items.isEmpty) return const SizedBox.shrink();
    final c = PosseColors.of(context);
    final l = context.l10n;
    var firstRunning = '';
    var firstEnded = '';
    var hasFailed = false;
    var visibleRunning = 0;
    for (final it in items) {
      final label = it.command.isNotEmpty
          ? it.command
          : (it.description.isNotEmpty ? it.description : it.id);
      if (it.isRunning) {
        visibleRunning++;
        if (firstRunning.isEmpty) firstRunning = label;
      } else {
        if (it.isFailed) {
          hasFailed = true;
          firstEnded = label;
        } else if (firstEnded.isEmpty) {
          firstEnded = label;
        }
      }
    }
    final allEnded = runningCount <= 0;
    final summaryHead = allEnded
        ? l.chatTasksEndedSummary(items.length)
        : l.chatTasksRunningSummary(runningCount);
    final firstLabel = allEnded ? firstEnded : firstRunning;
    final summary = firstLabel.isNotEmpty
        ? '$summaryHead · $firstLabel'
        : summaryHead;
    final badgeText = allEnded
        ? l.chatTasksEndedBadge(items.length)
        : l.chatTasksRunningBadge(runningCount);
    final badgeBg = allEnded
        ? (hasFailed ? c.soft(c.danger) : c.wash)
        : c.soft(c.sage);
    final badgeFg = allEnded ? (hasFailed ? c.danger : c.muted) : c.sage;
    final extraRunning = runningCount - visibleRunning;

    return Container(
      key: const Key('chat-tasks-bar'),
      margin: const EdgeInsets.fromLTRB(10, 0, 10, 6),
      decoration: BoxDecoration(
        color: c.raised,
        borderRadius: BorderRadius.circular(Rd.card),
        border: Border.all(color: c.line),
      ),
      clipBehavior: Clip.antiAlias,
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(6, 4, 4, 4),
            child: Row(
              children: [
                Expanded(
                  child: InkWell(
                    key: const Key('chat-tasks-header'),
                    borderRadius: BorderRadius.circular(Rd.button),
                    onTap: onToggle,
                    child: Padding(
                      padding: const EdgeInsets.symmetric(
                        horizontal: 6,
                        vertical: 4,
                      ),
                      child: Row(
                        children: [
                          if (!allEnded)
                            Container(
                              width: 8,
                              height: 8,
                              decoration: BoxDecoration(
                                color: c.sage,
                                shape: BoxShape.circle,
                              ),
                            )
                          else if (hasFailed)
                            ReiconView(
                              Reicons.error,
                              size: Ic.inline,
                              color: c.danger,
                            )
                          else
                            ReiconView(
                              Reicons.check,
                              size: Ic.inline,
                              color: c.sage,
                            ),
                          const SizedBox(width: 8),
                          Expanded(
                            child: Text(
                              summary,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: TextStyle(
                                fontSize: Fs.small,
                                fontWeight: (allEnded && !hasFailed)
                                    ? Fw.body
                                    : Fw.medium,
                                color: (allEnded && !hasFailed)
                                    ? c.muted
                                    : c.text,
                              ),
                            ),
                          ),
                          const SizedBox(width: 6),
                          Container(
                            padding: const EdgeInsets.symmetric(
                              horizontal: 6,
                              vertical: 2,
                            ),
                            decoration: BoxDecoration(
                              color: badgeBg,
                              borderRadius: BorderRadius.circular(Rd.pill),
                            ),
                            child: Text(
                              badgeText,
                              style: TextStyle(
                                fontSize: Fs.tiny,
                                fontWeight: Fw.medium,
                                color: badgeFg,
                                fontFeatures: const [
                                  FontFeature.tabularFigures(),
                                ],
                              ),
                            ),
                          ),
                          const SizedBox(width: 4),
                          ReiconView(
                            collapsed
                                ? Reicons.chevronRight
                                : Reicons.chevronDown,
                            size: Ic.inline,
                            color: c.faint,
                          ),
                        ],
                      ),
                    ),
                  ),
                ),
                if (onOpenTerminal != null)
                  IconButton(
                    key: const Key('chat-tasks-terminal'),
                    tooltip: l.chatTasksOpenTerminal,
                    padding: const EdgeInsets.all(4),
                    constraints: const BoxConstraints(),
                    visualDensity: VisualDensity.compact,
                    onPressed: onOpenTerminal,
                    icon: ReiconView(
                      Reicons.terminal,
                      size: Ic.inline,
                      color: c.muted,
                    ),
                  ),
                if (onDismiss != null)
                  IconButton(
                    key: const Key('chat-tasks-dismiss'),
                    tooltip: l.chatTasksDismiss,
                    padding: const EdgeInsets.all(4),
                    constraints: const BoxConstraints(),
                    visualDensity: VisualDensity.compact,
                    onPressed: onDismiss,
                    icon: ReiconView(
                      Reicons.close,
                      size: Ic.inline,
                      color: c.faint,
                    ),
                  ),
              ],
            ),
          ),
          AnimatedSize(
            duration: reduceMotionOf(context)
                ? Duration.zero
                : const Duration(milliseconds: 180),
            curve: Curves.easeOutCubic,
            child: collapsed
                ? const SizedBox.shrink()
                : Column(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Divider(height: 1, color: c.line),
                      ConstrainedBox(
                        constraints: const BoxConstraints(maxHeight: 200),
                        child: ListView(
                          shrinkWrap: true,
                          padding: const EdgeInsets.symmetric(
                            horizontal: 8,
                            vertical: 6,
                          ),
                          children: [
                            for (var i = 0; i < items.length; i++)
                              _taskRow(context, c, l, items[i], i),
                            if (extraRunning > 0)
                              Padding(
                                padding: const EdgeInsets.symmetric(
                                  horizontal: 6,
                                  vertical: 4,
                                ),
                                child: Row(
                                  children: [
                                    Container(
                                      width: 6,
                                      height: 6,
                                      decoration: BoxDecoration(
                                        color: c.sage,
                                        shape: BoxShape.circle,
                                      ),
                                    ),
                                    const SizedBox(width: 8),
                                    Expanded(
                                      child: Text(
                                        l.chatTasksMoreUntracked(extraRunning),
                                        style: TextStyle(
                                          fontSize: Fs.small,
                                          color: c.muted,
                                        ),
                                      ),
                                    ),
                                  ],
                                ),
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
  }

  Widget _taskRow(
    BuildContext context,
    PosseColors c,
    AppLocalizations l,
    ChatTaskItem it,
    int index,
  ) {
    final depth = it.depth.clamp(0, 6);
    final indent = depth * 12.0;
    final label = it.command.isNotEmpty
        ? it.command
        : (it.description.isNotEmpty ? it.description : it.id);
    final (Color dotCol, Color statusCol, Color textCol) = switch (it.status) {
      'running' => (c.sage, c.sage, c.text),
      'failed' => (c.danger, c.danger, c.text),
      'stopped' => (c.faint, c.faint, c.muted),
      _ => (c.muted, c.faint, c.muted),
    };
    final (Color tagBg, Color tagFg) = switch (it.kind) {
      'daemon' => (c.soft(c.sky), c.sky),
      'cron' => (c.soft(c.honey), c.honey),
      'subagent' || 'worker' => (c.soft(c.accent), c.accent),
      _ => (c.wash, c.muted),
    };
    return Padding(
      key: Key('chat-task-row-${it.id}'),
      padding: EdgeInsets.only(left: indent),
      child: InkWell(
        borderRadius: BorderRadius.circular(Rd.button),
        onTap: onTapTask == null ? null : () => onTapTask!(it),
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 4),
          child: Row(
            children: [
              Container(
                width: 6,
                height: 6,
                decoration: BoxDecoration(
                  color: dotCol,
                  shape: BoxShape.circle,
                ),
              ),
              const SizedBox(width: 6),
              Container(
                padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
                decoration: BoxDecoration(
                  color: tagBg,
                  borderRadius: BorderRadius.circular(Rd.small),
                ),
                child: Text(
                  _taskKindLabel(l, it.kind),
                  style: TextStyle(fontSize: Fs.tiny, color: tagFg),
                ),
              ),
              const SizedBox(width: 6),
              Expanded(
                child: Text(
                  label,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: mono(Fs.small, color: textCol),
                ),
              ),
              const SizedBox(width: 6),
              Text(
                _taskStatusLabel(l, it),
                style: TextStyle(
                  fontSize: Fs.tiny,
                  color: statusCol,
                  fontFeatures: const [FontFeature.tabularFigures()],
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// 底部停靠垂直编号权限审批卡的单条权限数据。
class ChatPermissionItem {
  const ChatPermissionItem({
    required this.id,
    required this.tool,
    required this.summary,
    this.fullCommand = '',
    this.workspace = '',
    this.blockedSegments = const [],
    this.ruleLabel = '',
    this.allowRoundEligible = false,
    this.busy = false,
    this.error = '',
  });

  final String id;
  final String tool;
  final String summary;
  final String fullCommand;
  final String workspace;
  final List<String> blockedSegments;
  final String ruleLabel;
  final bool allowRoundEligible;
  final bool busy;
  final String error;
}

/// 垂直编号权限审批停靠卡：对齐桌面 1–4 选项、危险命令段 blockedSegments 高亮、可折叠命令框与一键复制。
class ChatPermissionDock extends StatefulWidget {
  const ChatPermissionDock({
    super.key,
    required this.items,
    required this.canWrite,
    required this.onDecide,
    this.onPeekTerminal,
  });

  final List<ChatPermissionItem> items;
  final bool canWrite;
  final void Function(String permId, String behavior) onDecide;
  final void Function(String permId)? onPeekTerminal;

  @override
  State<ChatPermissionDock> createState() => _ChatPermissionDockState();
}

class _ChatPermissionDockState extends State<ChatPermissionDock> {
  final _expanded = <String>{};

  @override
  Widget build(BuildContext context) {
    if (widget.items.isEmpty) return const SizedBox.shrink();
    return Column(
      key: const Key('chat-perm-dock'),
      mainAxisSize: MainAxisSize.min,
      children: [
        for (final item in widget.items) _buildCard(context, item),
      ],
    );
  }

  Widget _buildCard(BuildContext context, ChatPermissionItem item) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final rawCmd = item.fullCommand.trim().isNotEmpty
        ? item.fullCommand.trim()
        : item.summary.trim();
    final lines = rawCmd.isEmpty ? const <String>[] : rawCmd.split('\n');
    final hasLongCmd =
        lines.length > 3 ||
        rawCmd.length > 180 ||
        (item.fullCommand.isNotEmpty &&
            item.summary.isNotEmpty &&
            item.fullCommand != item.summary);
    final isOpen = _expanded.contains(item.id);
    final shownCmd = isOpen || !hasLongCmd
        ? rawCmd
        : (item.summary.trim().isNotEmpty && item.summary.length < rawCmd.length
              ? item.summary.trim()
              : lines.take(3).join('\n'));
    final enabled = widget.canWrite && !item.busy;

    final options = <(String behavior, String label, String detail, bool danger)>[
      ('allow', l.chatAllow, l.chatPermAllowDetail, false),
      if (item.allowRoundEligible)
        (
          'allow_round',
          l.chatPermAllowRound,
          l.chatPermAllowRoundDetail,
          false,
        ),
      if (item.ruleLabel.trim().isNotEmpty)
        (
          'allow_session',
          l.discPermAllowSessionRule(item.ruleLabel.trim()),
          l.chatPermAllowSession,
          false,
        ),
      ('deny', l.chatDeny, l.chatPermDenyDetail, true),
    ];

    return Container(
      key: Key('chat-perm-card-${item.id}'),
      margin: const EdgeInsets.fromLTRB(10, 0, 10, 6),
      padding: const EdgeInsets.fromLTRB(10, 8, 10, 8),
      decoration: BoxDecoration(
        color: c.raised,
        borderRadius: BorderRadius.circular(Rd.card),
        border: Border.all(color: c.honey.withValues(alpha: 0.45)),
      ),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        ReiconView(
                          Reicons.warning,
                          size: Ic.inline,
                          color: c.honey,
                        ),
                        const SizedBox(width: 6),
                        Expanded(
                          child: Text(
                            item.tool.isNotEmpty
                                ? l.chatAllowTitle(item.tool)
                                : l.chatAllow,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(
                              fontSize: Fs.small,
                              fontWeight: Fw.bold,
                              color: c.honey,
                            ),
                          ),
                        ),
                      ],
                    ),
                    if (item.workspace.trim().isNotEmpty) ...[
                      const SizedBox(height: 2),
                      Row(
                        children: [
                          ReiconView(
                            Reicons.folder,
                            size: Ic.glyph,
                            color: c.muted,
                          ),
                          const SizedBox(width: 4),
                          Expanded(
                            child: Text(
                              item.workspace.trim(),
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: mono(Fs.tiny, color: c.muted),
                            ),
                          ),
                        ],
                      ),
                    ],
                  ],
                ),
              ),
              if (widget.onPeekTerminal != null)
                IconButton(
                  tooltip: l.chatPermPeekTerminal,
                  padding: const EdgeInsets.all(4),
                  constraints: const BoxConstraints(),
                  visualDensity: VisualDensity.compact,
                  onPressed: () => widget.onPeekTerminal!(item.id),
                  icon: ReiconView(
                    Reicons.terminal,
                    size: Ic.inline,
                    color: c.muted,
                  ),
                ),
            ],
          ),
          if (shownCmd.isNotEmpty) ...[
            const SizedBox(height: 6),
            Container(
              padding: const EdgeInsets.fromLTRB(10, 8, 6, 8),
              decoration: BoxDecoration(
                color: c.code,
                borderRadius: BorderRadius.circular(Rd.button),
                border: Border.all(color: c.line),
              ),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  Row(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Expanded(
                        child: ConstrainedBox(
                          constraints: BoxConstraints(
                            maxHeight: isOpen ? 220 : 88,
                          ),
                          child: SingleChildScrollView(
                            child: _highlightedCommandText(
                              shownCmd,
                              item.blockedSegments,
                              c,
                            ),
                          ),
                        ),
                      ),
                      const SizedBox(width: 4),
                      IconButton(
                        tooltip: l.chatPermCopyCommand,
                        padding: const EdgeInsets.all(4),
                        constraints: const BoxConstraints(),
                        visualDensity: VisualDensity.compact,
                        onPressed: () async {
                          await Clipboard.setData(ClipboardData(text: rawCmd));
                          if (!context.mounted) return;
                          ScaffoldMessenger.maybeOf(context)
                            ?..hideCurrentSnackBar()
                            ..showSnackBar(
                              SnackBar(content: Text(l.commonCopied)),
                            );
                        },
                        icon: ReiconView(
                          Reicons.copy,
                          size: Ic.inline,
                          color: c.faint,
                        ),
                      ),
                    ],
                  ),
                  if (hasLongCmd)
                    Align(
                      alignment: Alignment.centerLeft,
                      child: GestureDetector(
                        key: Key('chat-perm-fold-${item.id}'),
                        onTap: () => setState(() {
                          if (!_expanded.remove(item.id)) {
                            _expanded.add(item.id);
                          }
                        }),
                        child: Padding(
                          padding: const EdgeInsets.only(top: 4),
                          child: Text(
                            isOpen
                                ? l.chatPermCollapseCommand
                                : l.chatPermExpandCommand,
                            style: TextStyle(
                              fontSize: Fs.tiny,
                              fontWeight: Fw.medium,
                              color: c.accent,
                            ),
                          ),
                        ),
                      ),
                    ),
                ],
              ),
            ),
          ],
          if (item.blockedSegments.isNotEmpty) ...[
            const SizedBox(height: 6),
            Container(
              key: Key('chat-perm-blocked-${item.id}'),
              padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 6),
              decoration: BoxDecoration(
                color: c.soft(c.danger),
                borderRadius: BorderRadius.circular(Rd.small),
              ),
              child: Text(
                l.chatPermBlockedWarning(item.blockedSegments.join(', ')),
                style: TextStyle(
                  fontSize: Fs.tiny,
                  fontWeight: Fw.medium,
                  color: c.danger,
                ),
              ),
            ),
          ],
          if (item.error.isNotEmpty) ...[
            const SizedBox(height: 4),
            Text(
              item.error,
              style: TextStyle(fontSize: Fs.tiny, color: c.danger),
            ),
          ],
          const SizedBox(height: 6),
          for (var i = 0; i < options.length; i++) ...[
            if (i > 0) const SizedBox(height: 2),
            _optionRow(
              context,
              c,
              index: i + 1,
              permId: item.id,
              behavior: options[i].$1,
              label: options[i].$2,
              detail: options[i].$3,
              danger: options[i].$4,
              enabled: enabled,
            ),
          ],
        ],
      ),
    );
  }

  Widget _highlightedCommandText(
    String cmd,
    List<String> blockedSegments,
    PosseColors c,
  ) {
    final baseStyle = mono(Fs.small, color: c.text, height: Lh.code);
    final segs = [
      for (final s in blockedSegments)
        if (s.trim().isNotEmpty) s.trim(),
    ];
    if (segs.isEmpty) {
      return Text(cmd, style: baseStyle);
    }
    final pattern = RegExp(segs.map(RegExp.escape).join('|'));
    final spans = <InlineSpan>[];
    var cursor = 0;
    for (final m in pattern.allMatches(cmd)) {
      if (m.start > cursor) {
        spans.add(TextSpan(text: cmd.substring(cursor, m.start)));
      }
      spans.add(
        TextSpan(
          text: m.group(0),
          style: baseStyle.copyWith(
            color: c.danger,
            backgroundColor: c.soft(c.danger),
            fontWeight: Fw.bold,
          ),
        ),
      );
      cursor = m.end;
    }
    if (cursor < cmd.length) {
      spans.add(TextSpan(text: cmd.substring(cursor)));
    }
    return Text.rich(TextSpan(style: baseStyle, children: spans));
  }

  Widget _optionRow(
    BuildContext context,
    PosseColors c, {
    required int index,
    required String permId,
    required String behavior,
    required String label,
    required String detail,
    required bool danger,
    required bool enabled,
  }) {
    final isPrimary = index == 1;
    final badgeBg = !enabled
        ? c.fill
        : isPrimary
        ? c.accent
        : (danger ? c.soft(c.danger) : c.fill);
    final badgeFg = !enabled
        ? c.faint
        : isPrimary
        ? Colors.white
        : (danger ? c.danger : c.muted);
    final labelColor = !enabled
        ? c.faint
        : (danger ? c.danger : c.text);
    return InkWell(
      key: Key('chat-perm-$behavior-$permId'),
      borderRadius: BorderRadius.circular(Rd.button),
      onTap: enabled ? () => widget.onDecide(permId, behavior) : null,
      child: Container(
        padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 6),
        decoration: BoxDecoration(
          color: isPrimary && enabled ? c.wash : Colors.transparent,
          borderRadius: BorderRadius.circular(Rd.button),
        ),
        child: Row(
          children: [
            Container(
              width: 20,
              height: 20,
              alignment: Alignment.center,
              decoration: BoxDecoration(
                color: badgeBg,
                borderRadius: BorderRadius.circular(Rd.small),
              ),
              child: Text(
                '$index',
                style: TextStyle(
                  fontSize: Fs.tiny,
                  fontWeight: Fw.bold,
                  color: badgeFg,
                ),
              ),
            ),
            const SizedBox(width: 8),
            Expanded(
              child: Text(
                label,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(
                  fontSize: Fs.small,
                  fontWeight: isPrimary ? Fw.medium : Fw.body,
                  color: labelColor,
                ),
              ),
            ),
            if (detail.isNotEmpty) ...[
              const SizedBox(width: 8),
              Flexible(
                child: Text(
                  detail,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  textAlign: TextAlign.end,
                  style: TextStyle(fontSize: Fs.tiny, color: c.faint),
                ),
              ),
            ],
          ],
        ),
      ),
    );
  }
}

/// 排队消息托盘内的单张 24×24 缩略图条目。
class ChatQueueTrayThumb {
  const ChatQueueTrayThumb({
    required this.label,
    this.thumbKey = '',
    this.loadThumb,
    this.loadFull,
  });

  final String label;
  final String thumbKey;
  final Future<Uint8List?> Function()? loadThumb;
  final Future<Uint8List?> Function()? loadFull;

  String get effectiveKey => thumbKey.isNotEmpty ? thumbKey : label;
}

/// 排队消息托盘内的单条展示模型（活跃会话与机器人共用）。
class ChatQueueTrayEntry {
  const ChatQueueTrayEntry({
    required this.id,
    required this.summary,
    this.summaryMuted = false,
    this.thumbs = const [],
    this.sourceTag = '',
    this.syncToLark = false,
    this.canRecall = true,
    this.canSendNow = true,
    this.isExternal = false,
    this.busy = false,
  });

  final String id;
  final String summary;
  final bool summaryMuted;
  final List<ChatQueueTrayThumb> thumbs;
  final String sourceTag;
  final bool syncToLark;
  final bool canRecall;
  final bool canSendNow;
  final bool isExternal;
  final bool busy;
}

/// 独立圆角「排队消息」托盘：左侧最多 3 张 24×24 缩略图 + `+N`，中间正文摘要，右侧 `→ / ✎ / 🗑`，暂停态淡底圆胶囊「继续发送」。
class ChatQueueTray extends StatelessWidget {
  const ChatQueueTray({
    super.key,
    required this.entries,
    required this.paused,
    required this.collapsed,
    this.waitingApproval = false,
    this.pauseErrorText = '',
    this.resumeBusy = false,
    required this.onToggle,
    this.onResume,
    this.onSendNow,
    this.onRecall,
    this.onRemove,
    this.onTapThumb,
  });

  final List<ChatQueueTrayEntry> entries;
  final bool paused;
  final bool collapsed;
  final bool waitingApproval;
  final String pauseErrorText;
  final bool resumeBusy;
  final VoidCallback onToggle;
  final VoidCallback? onResume;
  final ValueChanged<ChatQueueTrayEntry>? onSendNow;
  final ValueChanged<ChatQueueTrayEntry>? onRecall;
  final ValueChanged<ChatQueueTrayEntry>? onRemove;
  final void Function(ChatQueueTrayEntry entry, int thumbIndex)? onTapThumb;

  @override
  Widget build(BuildContext context) {
    if (entries.isEmpty && !paused) return const SizedBox.shrink();
    final c = PosseColors.of(context);
    final l = context.l10n;
    final subtitle = paused
        ? l.chatQueuePaused
        : (waitingApproval ? l.chatQueueWaitingApproval : l.chatQueueWaiting);

    return Container(
      key: const Key('chat-queue-tray'),
      margin: const EdgeInsets.fromLTRB(10, 0, 10, 6),
      decoration: BoxDecoration(
        color: c.queueBg,
        borderRadius: BorderRadius.circular(Rd.card),
        border: Border.all(color: c.line),
      ),
      clipBehavior: Clip.antiAlias,
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          InkWell(
            key: const Key('chat-queue-header'),
            onTap: onToggle,
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
              child: Row(
                children: [
                  ReiconView(
                    collapsed ? Reicons.chevronRight : Reicons.chevronDown,
                    size: Ic.inline,
                    color: c.faint,
                  ),
                  const SizedBox(width: 4),
                  Flexible(
                    flex: 0,
                    child: Text(
                      l.chatQueueTitle,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        fontSize: Fs.small,
                        fontWeight: Fw.medium,
                        color: c.text,
                      ),
                    ),
                  ),
                  const SizedBox(width: 6),
                  Container(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 6,
                      vertical: 2,
                    ),
                    decoration: BoxDecoration(
                      color: c.fill,
                      borderRadius: BorderRadius.circular(Rd.pill),
                    ),
                    child: Text(
                      '${entries.length}',
                      style: TextStyle(
                        fontSize: Fs.tiny,
                        fontWeight: Fw.medium,
                        color: c.muted,
                        fontFeatures: const [FontFeature.tabularFigures()],
                      ),
                    ),
                  ),
                  const SizedBox(width: 6),
                  Expanded(
                    child: Text(
                      subtitle,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        fontSize: Fs.tiny,
                        color: paused ? c.honey : c.faint,
                      ),
                    ),
                  ),
                  if (paused && onResume != null) ...[
                    const SizedBox(width: 6),
                    GestureDetector(
                      key: const Key('chat-queue-resume'),
                      onTap: resumeBusy ? null : onResume,
                      child: Container(
                        padding: const EdgeInsets.symmetric(
                          horizontal: 10,
                          vertical: 4,
                        ),
                        decoration: BoxDecoration(
                          color: c.tint,
                          borderRadius: BorderRadius.circular(Rd.pill),
                        ),
                        child: Text(
                          l.chatQueueResume,
                          style: TextStyle(
                            fontSize: Fs.tiny,
                            fontWeight: Fw.medium,
                            color: resumeBusy ? c.faint : c.accent,
                          ),
                        ),
                      ),
                    ),
                  ],
                ],
              ),
            ),
          ),
          if (paused && pauseErrorText.trim().isNotEmpty)
            Padding(
              padding: const EdgeInsets.fromLTRB(12, 0, 12, 6),
              child: Text(
                pauseErrorText.trim(),
                maxLines: 2,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(fontSize: Fs.tiny, color: c.danger),
              ),
            ),
          if (!collapsed && entries.isNotEmpty) ...[
            Divider(height: 1, color: c.line),
            ConstrainedBox(
              constraints: const BoxConstraints(maxHeight: 156),
              child: ListView.builder(
                shrinkWrap: true,
                padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 4),
                itemCount: entries.length,
                itemBuilder: (context, idx) =>
                    _row(context, c, l, entries[idx]),
              ),
            ),
          ],
        ],
      ),
    );
  }

  Widget _row(
    BuildContext context,
    PosseColors c,
    AppLocalizations l,
    ChatQueueTrayEntry entry,
  ) {
    final shownThumbs = entry.thumbs.take(3).toList();
    final extraCount = entry.thumbs.length - shownThumbs.length;
    final hasTags = entry.sourceTag.isNotEmpty || entry.syncToLark;
    final compactActionStyle = IconButton.styleFrom(
      padding: EdgeInsets.zero,
      minimumSize: const Size(28, 28),
      tapTargetSize: MaterialTapTargetSize.shrinkWrap,
    );
    Widget buildTagBadges() => Wrap(
      spacing: 4,
      runSpacing: 2,
      children: [
        if (entry.sourceTag.isNotEmpty)
          ConstrainedBox(
            constraints: const BoxConstraints(maxWidth: 88),
            child: Container(
              padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
              decoration: BoxDecoration(
                color: c.soft(c.sky),
                borderRadius: BorderRadius.circular(Rd.small),
              ),
              child: Text(
                entry.sourceTag,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(fontSize: Fs.tiny, color: c.sky),
              ),
            ),
          ),
        if (entry.syncToLark)
          Container(
            padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
            decoration: BoxDecoration(
              color: c.soft(c.sky),
              borderRadius: BorderRadius.circular(Rd.small),
            ),
            child: Text(
              l.chatQueueSyncLarkTag,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(fontSize: Fs.tiny, color: c.sky),
            ),
          ),
      ],
    );
    final summaryText = Text(
      entry.summary,
      maxLines: 1,
      overflow: TextOverflow.ellipsis,
      style: TextStyle(
        fontSize: Fs.small,
        color: entry.summaryMuted ? c.muted : c.text,
      ),
    );
    return Padding(
      key: Key('chat-queue-item-${entry.id}'),
      padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 4),
      child: Row(
        children: [
          if (shownThumbs.isNotEmpty) ...[
            for (var i = 0; i < shownThumbs.length; i++) ...[
              if (i > 0) const SizedBox(width: 4),
              _QueueThumbTile(
                key: Key('chat-queue-thumb-${entry.id}-$i'),
                thumb: shownThumbs[i],
                onTap: onTapThumb == null ? null : () => onTapThumb!(entry, i),
              ),
            ],
            if (extraCount > 0) ...[
              const SizedBox(width: 4),
              GestureDetector(
                key: Key('chat-queue-thumb-more-${entry.id}'),
                onTap: onTapThumb == null
                    ? null
                    : () => onTapThumb!(entry, 3),
                child: Container(
                  height: 24,
                  padding: const EdgeInsets.symmetric(horizontal: 6),
                  alignment: Alignment.center,
                  decoration: BoxDecoration(
                    color: c.fill,
                    borderRadius: BorderRadius.circular(Rd.small),
                    border: Border.all(color: c.line),
                  ),
                  child: Text(
                    '+$extraCount',
                    style: TextStyle(
                      fontSize: Fs.tiny,
                      color: c.muted,
                      fontFeatures: const [FontFeature.tabularFigures()],
                    ),
                  ),
                ),
              ),
            ],
            const SizedBox(width: 6),
          ],
          Expanded(
            child: !hasTags
                ? summaryText
                : shownThumbs.isNotEmpty
                ? Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      buildTagBadges(),
                      const SizedBox(height: 2),
                      summaryText,
                    ],
                  )
                : Row(
                    children: [
                      if (entry.sourceTag.isNotEmpty) ...[
                        Flexible(
                          flex: 0,
                          child: ConstrainedBox(
                            constraints: const BoxConstraints(maxWidth: 88),
                            child: Container(
                              padding: const EdgeInsets.symmetric(
                                horizontal: 6,
                                vertical: 2,
                              ),
                              decoration: BoxDecoration(
                                color: c.soft(c.sky),
                                borderRadius: BorderRadius.circular(Rd.small),
                              ),
                              child: Text(
                                entry.sourceTag,
                                maxLines: 1,
                                overflow: TextOverflow.ellipsis,
                                style: TextStyle(
                                  fontSize: Fs.tiny,
                                  color: c.sky,
                                ),
                              ),
                            ),
                          ),
                        ),
                        const SizedBox(width: 6),
                      ],
                      if (entry.syncToLark) ...[
                        Flexible(
                          flex: 0,
                          child: Container(
                            padding: const EdgeInsets.symmetric(
                              horizontal: 6,
                              vertical: 2,
                            ),
                            decoration: BoxDecoration(
                              color: c.soft(c.sky),
                              borderRadius: BorderRadius.circular(Rd.small),
                            ),
                            child: Text(
                              l.chatQueueSyncLarkTag,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: TextStyle(
                                fontSize: Fs.tiny,
                                color: c.sky,
                              ),
                            ),
                          ),
                        ),
                        const SizedBox(width: 6),
                      ],
                      Expanded(child: summaryText),
                    ],
                  ),
          ),
          const SizedBox(width: 4),
          if (entry.canSendNow && onSendNow != null)
            IconButton(
              key: Key('chat-queue-send-${entry.id}'),
              tooltip: entry.isExternal
                  ? l.chatQueuePreempt
                  : l.chatQueueSendNow,
              style: compactActionStyle,
              constraints: const BoxConstraints(minWidth: 28, minHeight: 28),
              visualDensity: VisualDensity.compact,
              onPressed: entry.busy ? null : () => onSendNow!(entry),
              icon: ReiconView(
                Reicons.arrowForward,
                size: Ic.inline,
                color: entry.busy ? c.faint : c.muted,
              ),
            ),
          if (entry.canRecall && onRecall != null)
            IconButton(
              key: Key('chat-queue-recall-${entry.id}'),
              tooltip: l.chatQueueRecall,
              style: compactActionStyle,
              constraints: const BoxConstraints(minWidth: 28, minHeight: 28),
              visualDensity: VisualDensity.compact,
              onPressed: entry.busy ? null : () => onRecall!(entry),
              icon: ReiconView(
                Reicons.edit,
                size: Ic.inline,
                color: entry.busy ? c.faint : c.muted,
              ),
            ),
          if (onRemove != null)
            IconButton(
              key: Key('chat-queue-remove-${entry.id}'),
              tooltip: entry.isExternal
                  ? l.chatQueueCancelExec
                  : l.chatQueueRemove,
              style: compactActionStyle,
              constraints: const BoxConstraints(minWidth: 28, minHeight: 28),
              visualDensity: VisualDensity.compact,
              onPressed: entry.busy ? null : () => onRemove!(entry),
              icon: ReiconView(
                Reicons.trash,
                size: Ic.inline,
                color: entry.busy ? c.faint : c.danger,
              ),
            ),
        ],
      ),
    );
  }
}

class _QueueThumbTile extends StatefulWidget {
  const _QueueThumbTile({super.key, required this.thumb, this.onTap});

  final ChatQueueTrayThumb thumb;
  final VoidCallback? onTap;

  @override
  State<_QueueThumbTile> createState() => _QueueThumbTileState();
}

class _QueueThumbTileState extends State<_QueueThumbTile> {
  late Future<Uint8List?> _future =
      widget.thumb.loadThumb?.call() ?? Future.value(null);

  @override
  void didUpdateWidget(_QueueThumbTile old) {
    super.didUpdateWidget(old);
    if (old.thumb.effectiveKey != widget.thumb.effectiveKey ||
        (old.thumb.loadThumb == null) != (widget.thumb.loadThumb == null)) {
      _future = widget.thumb.loadThumb?.call() ?? Future.value(null);
    }
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final cachePx = (24 * MediaQuery.devicePixelRatioOf(context))
        .round()
        .clamp(24, 128);
    return GestureDetector(
      onTap: widget.onTap,
      child: ClipRRect(
        borderRadius: BorderRadius.circular(Rd.small),
        child: Container(
          width: 24,
          height: 24,
          decoration: BoxDecoration(
            color: c.code,
            borderRadius: BorderRadius.circular(Rd.small),
            border: Border.all(color: c.line),
          ),
          alignment: Alignment.center,
          child: FutureBuilder<Uint8List?>(
            future: _future,
            builder: (context, snap) {
              final bytes = snap.data;
              if (bytes != null && bytes.isNotEmpty) {
                return Image.memory(
                  bytes,
                  width: 24,
                  height: 24,
                  cacheWidth: cachePx,
                  fit: BoxFit.cover,
                  gaplessPlayback: true,
                );
              }
              return ReiconView(Reicons.image, size: Ic.glyph, color: c.faint);
            },
          ),
        ),
      ),
    );
  }
}

/// 底部停靠栈安全容器：常规高度自适应内容；当空间紧张（横屏/小屏弹软键盘或四栏全展开）时
/// 严格按外层 LayoutBuilder 扣除顶栏/输入卡与最小消息流高度后的真实上限限高滚动，绝不硬保底引发 RenderFlex 溢出。
class ChatDockContainer extends StatelessWidget {
  const ChatDockContainer({
    super.key,
    required this.children,
    this.maxHeight,
  });

  final List<Widget> children;
  final double? maxHeight;

  @override
  Widget build(BuildContext context) {
    if (children.isEmpty) return const SizedBox.shrink();
    final double limit;
    if (maxHeight != null) {
      limit = maxHeight!;
    } else {
      final mq = MediaQuery.of(context);
      final avail = math.max(
        0.0,
        mq.size.height - mq.viewInsets.bottom - mq.padding.vertical,
      );
      limit = avail * 0.45;
    }
    if (limit <= 0) return const SizedBox.shrink();
    return ConstrainedBox(
      constraints: BoxConstraints(maxHeight: limit),
      child: SingleChildScrollView(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: children,
        ),
      ),
    );
  }
}

/// 圆形红方块软停按钮 `■`：点击直接软停，无确认弹框。
class ChatStopButton extends StatelessWidget {
  const ChatStopButton({
    super.key,
    required this.onPressed,
    this.busy = false,
    this.tooltip,
  });

  final VoidCallback? onPressed;
  final bool busy;
  final String? tooltip;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return Tooltip(
      message: tooltip ?? context.l10n.chatSoftStop,
      child: Material(
        color: c.soft(c.danger),
        shape: CircleBorder(
          side: BorderSide(color: c.danger.withValues(alpha: 0.32)),
        ),
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          key: const Key('chat-stop-button'),
          onTap: busy ? null : onPressed,
          child: SizedBox.square(
            dimension: 34,
            child: Center(
              child: busy
                  ? HexSpinner(size: Ic.glyph, color: c.danger)
                  : Container(
                      width: 10,
                      height: 10,
                      decoration: BoxDecoration(
                        color: c.danger,
                        borderRadius: BorderRadius.circular(Rd.small / 2),
                      ),
                    ),
            ),
          ),
        ),
      ),
    );
  }
}

/// 228.5° 开环指针上下文表盘（精确复刻桌面端 `chatContextGaugeIcon` 几何与阈值配色）。
class ChatContextGaugeIcon extends StatelessWidget {
  const ChatContextGaugeIcon({
    super.key,
    this.dimension = Ic.small,
    this.percent,
    this.active = false,
  });

  final double dimension;
  final int? percent;
  final bool active;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return SizedBox.square(
      dimension: dimension,
      child: CustomPaint(
        painter: _ContextGaugePainter(
          percent: percent,
          active: active,
          colors: c,
        ),
      ),
    );
  }
}

class _ContextGaugePainter extends CustomPainter {
  const _ContextGaugePainter({
    required this.percent,
    required this.active,
    required this.colors,
  });

  final int? percent;
  final bool active;
  final PosseColors colors;

  static const _startDeg = 155.75;
  static const _sweepDeg = 228.5;
  static const _centerY = 14.4;
  static const _pivotY = 14.9;
  static const _radius = 8.5;
  static const _needleR = 5.7;
  static const _pivotR = 1.55;

  @override
  void paint(Canvas canvas, Size size) {
    final k = math.min(size.width, size.height) / 24.0;
    if (k <= 0) return;
    final cx = size.width / 2;
    final cy = _centerY * k;
    final pivotY = _pivotY * k;
    final rad = _radius * k;
    final strokeW = 1.75 * k;
    final rect = Rect.fromCircle(center: Offset(cx, cy), radius: rad);

    final pct = percent;
    final Color levelCol = pct == null
        ? colors.muted
        : pct >= 90
        ? colors.danger
        : pct >= 75
        ? colors.honey
        : (active ? colors.accent : colors.muted);
    final trackCol = colors.faint.withValues(alpha: 0.45);
    final needleCol = pct != null && pct >= 75 ? levelCol : colors.text;

    const startRad = _startDeg * math.pi / 180.0;
    const sweepRad = _sweepDeg * math.pi / 180.0;

    final trackPaint = Paint()
      ..color = trackCol
      ..style = PaintingStyle.stroke
      ..strokeWidth = strokeW
      ..strokeCap = StrokeCap.round;

    if (pct == null) {
      canvas.drawArc(rect, startRad, sweepRad, false, trackPaint);
      const ang = -45.0 * math.pi / 180.0;
      canvas.drawLine(
        Offset(cx, pivotY),
        Offset(
          cx + math.cos(ang) * _needleR * k,
          pivotY + math.sin(ang) * _needleR * k,
        ),
        Paint()
          ..color = colors.muted
          ..strokeWidth = strokeW
          ..strokeCap = StrokeCap.round,
      );
      canvas.drawCircle(
        Offset(cx, pivotY),
        _pivotR * k,
        Paint()..color = colors.muted,
      );
      return;
    }

    final clamped = pct.clamp(0, 100);
    final curSweepRad = sweepRad * (clamped / 100.0);
    final endRad = startRad + curSweepRad;

    if (clamped > 1) {
      final wedgeRect = Rect.fromCircle(
        center: Offset(cx, cy),
        radius: (_radius - 0.8) * k,
      );
      final wedge = Path()
        ..moveTo(cx, pivotY)
        ..arcTo(wedgeRect, startRad, curSweepRad, false)
        ..close();
      canvas.drawPath(
        wedge,
        Paint()
          ..color = (pct >= 75 ? levelCol : colors.accent).withValues(
            alpha: colors.dark ? 0.16 : 0.12,
          )
          ..style = PaintingStyle.fill,
      );
    }

    canvas.drawArc(rect, startRad, sweepRad, false, trackPaint);

    if (clamped > 0) {
      canvas.drawArc(
        rect,
        startRad,
        curSweepRad,
        false,
        Paint()
          ..color = levelCol
          ..style = PaintingStyle.stroke
          ..strokeWidth = 1.9 * k
          ..strokeCap = StrokeCap.round,
      );
    }

    canvas.drawLine(
      Offset(cx, pivotY),
      Offset(
        cx + math.cos(endRad) * _needleR * k,
        pivotY + math.sin(endRad) * _needleR * k,
      ),
      Paint()
        ..color = needleCol
        ..strokeWidth = strokeW
        ..strokeCap = StrokeCap.round,
    );
    canvas.drawCircle(
      Offset(cx, pivotY),
      _pivotR * k,
      Paint()..color = needleCol,
    );
  }

  @override
  bool shouldRepaint(_ContextGaugePainter old) =>
      old.percent != percent ||
      old.active != active ||
      old.colors != colors;
}

/// 紧凑的 228.5° 上下文表盘入口按钮（输入卡或只读历史顶栏共用）。
class ContextGaugeButton extends StatelessWidget {
  const ContextGaugeButton({
    super.key,
    this.percent,
    this.usedTokens = 0,
    required this.onTap,
  });

  final int? percent;
  final int usedTokens;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final pct = percent;
    final ink = pct == null
        ? c.muted
        : pct >= 90
        ? c.danger
        : pct >= 75
        ? c.honey
        : c.muted;
    final label = usedTokens > 0
        ? formatCompactTokens(usedTokens)
        : (pct != null ? '$pct%' : '');
    return Tooltip(
      message: context.l10n.chatContextTitle,
      child: InkWell(
        key: const Key('chat-context-gauge'),
        borderRadius: BorderRadius.circular(Rd.button),
        onTap: onTap,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 4),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              ChatContextGaugeIcon(dimension: Ic.small, percent: pct),
              if (label.isNotEmpty) ...[
                const SizedBox(width: 4),
                Text(
                  label,
                  style: mono(Fs.tiny, color: ink).copyWith(
                    fontFeatures: const [FontFeature.tabularFigures()],
                  ),
                ),
              ],
            ],
          ),
        ),
      ),
    );
  }
}

/// 弹出上下文真实构成明细底部浮卡：优先调 `session.chat.context`，遇老常驻进程 `method_not_found` 自动降级到 `session.context`。
Future<void> showChatContextBreakdownSheet(
  BuildContext context, {
  required PosseAppModel model,
  String? terminalId,
  String? agent,
  String? sessionId,
  String? transcriptPath,
  String? discussion,
  String? member,
  ChatContextBreakdown? initial,
  Future<void> Function()? onCompact,
}) async {
  await showModalBottomSheet<void>(
    context: context,
    showDragHandle: true,
    isScrollControlled: true,
    useSafeArea: true,
    builder: (_) => _ChatContextBreakdownSheet(
      model: model,
      terminalId: terminalId,
      agent: agent,
      sessionId: sessionId,
      transcriptPath: transcriptPath,
      discussion: discussion,
      member: member,
      initial: initial,
      onCompact: onCompact,
    ),
  );
}

class _ChatContextBreakdownSheet extends StatefulWidget {
  const _ChatContextBreakdownSheet({
    required this.model,
    this.terminalId,
    this.agent,
    this.sessionId,
    this.transcriptPath,
    this.discussion,
    this.member,
    this.initial,
    this.onCompact,
  });

  final PosseAppModel model;
  final String? terminalId;
  final String? agent;
  final String? sessionId;
  final String? transcriptPath;
  final String? discussion;
  final String? member;
  final ChatContextBreakdown? initial;
  final Future<void> Function()? onCompact;

  @override
  State<_ChatContextBreakdownSheet> createState() =>
      _ChatContextBreakdownSheetState();
}

class _ChatContextBreakdownSheetState
    extends State<_ChatContextBreakdownSheet> {
  ChatContextBreakdown? _data;
  var _loading = true;
  String? _error;
  final _openSections = <String>{};

  @override
  void initState() {
    super.initState();
    _data = widget.initial;
    // initState 同步阶段不可访问 context.l10n（dependOnInheritedWidget），统一延后到微任务等挂载完成。
    unawaited(
      Future<void>.microtask(() {
        if (!mounted) return;
        unawaited(_load(refresh: false));
      }),
    );
  }

  Future<void> _load({required bool refresh}) async {
    final rpc = widget.model.rpc;
    if (rpc == null) {
      await Future<void>.microtask(() {});
      if (!mounted) return;
      setState(() {
        _loading = false;
        _error = context.l10n.errorNotConnected;
      });
      return;
    }
    setState(() {
      _loading = true;
      _error = null;
    });
    final params = <String, Object?>{
      if (widget.terminalId != null && widget.terminalId!.isNotEmpty)
        'terminal': widget.terminalId,
      if (widget.discussion != null && widget.discussion!.isNotEmpty)
        'discussion': widget.discussion,
      if (widget.member != null && widget.member!.isNotEmpty)
        'member': widget.member,
      if ((widget.terminalId == null || widget.terminalId!.isEmpty) &&
          (widget.discussion == null || widget.discussion!.isEmpty) &&
          widget.agent != null &&
          widget.agent!.isNotEmpty &&
          widget.sessionId != null &&
          widget.sessionId!.isNotEmpty) ...{
        'agent': widget.agent,
        'sessionId': widget.sessionId,
      },
      if (refresh) 'refresh': true,
    };

    try {
      final skipExtras =
          widget.model.hostStatus != null && !widget.model.supportsChatExtras;
      Map<String, Object?> res;
      if (skipExtras) {
        throw RpcException('method_not_found', 'session.chat.context');
      }
      res = await rpc.call('session.chat.context', params);
      if (!mounted) return;
      setState(() {
        _data = ChatContextBreakdown.fromJson(res);
        _loading = false;
      });
    } on RpcException catch (e) {
      if (e.missingMethod &&
          widget.agent != null &&
          widget.agent!.isNotEmpty &&
          widget.sessionId != null &&
          widget.sessionId!.isNotEmpty) {
        try {
          final fallback = await rpc.call('session.context', {
            'agent': widget.agent,
            'sessionId': widget.sessionId,
            if (widget.transcriptPath != null &&
                widget.transcriptPath!.isNotEmpty)
              'transcriptPath': widget.transcriptPath,
          });
          if (!mounted) return;
          setState(() {
            _data = ChatContextBreakdown.fromJson(fallback);
            _loading = false;
          });
          return;
        } catch (fallbackErr) {
          if (!mounted) return;
          setState(() {
            _loading = false;
            _error = friendlyError(fallbackErr, context.l10n);
          });
          return;
        }
      }
      if (!mounted) return;
      setState(() {
        _loading = false;
        if (_data == null || !_data!.known) {
          _error = friendlyError(e, context.l10n);
        }
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _loading = false;
        if (_data == null || !_data!.known) {
          _error = friendlyError(e, context.l10n);
        }
      });
    }
  }

  String _categoryLabel(AppLocalizations l, ChatContextCategory cat) =>
      switch (cat.id) {
        'messages' => l.chatContextCatMessages,
        'system_tools' => l.chatContextCatSystemTools,
        'system_prompt' => l.chatContextCatSystemPrompt,
        'mcp_tools' => l.chatContextCatMcpTools,
        'skills' => l.chatContextCatSkills,
        'mcp_instructions' => l.chatContextCatMcpInstructions,
        'memory_files' => l.chatContextCatMemoryFiles,
        'custom_agents' => l.chatContextCatCustomAgents,
        'slash_commands' => l.chatContextCatSlashCommands,
        'autocompact_buffer' => l.chatContextCatAutoCompact,
        'free_space' => l.chatContextCatFreeSpace,
        'mcp_tools_deferred' => l.chatContextCatMcpDeferred,
        'system_tools_deferred' => l.chatContextCatSystemDeferred,
        'cached_input' => l.chatContextCatCachedInput,
        'cache_write' => l.chatContextCatCacheWrite,
        'new_input' => l.chatContextCatNewInput,
        'output' => l.chatContextCatOutput,
        'reasoning' => l.chatContextCatReasoning,
        'rules' => l.chatContextCatRules,
        'summarized_conversation' => l.chatContextCatSummarized,
        _ => cat.name.isNotEmpty ? cat.name : cat.id,
      };

  String _sectionLabel(AppLocalizations l, ChatContextSection sec) =>
      switch (sec.id) {
        'mcp_tools' => l.chatContextCatMcpTools,
        'mcp_servers' => l.chatContextSecMcpServers,
        'memory_files' => l.chatContextCatMemoryFiles,
        'skills' => l.chatContextCatSkills,
        'mcp_tools_deferred' => l.chatContextCatMcpDeferred,
        'system_tools_deferred' => l.chatContextCatSystemDeferred,
        _ => sec.name.isNotEmpty ? sec.name : sec.id,
      };

  Color _categoryColor(PosseColors c, ChatContextCategory cat) {
    if (cat.kind == 'free') return c.faint;
    if (cat.kind == 'buffer') return c.honey;
    if (cat.kind == 'deferred') return c.muted;
    return switch (cat.id) {
      'messages' || 'cached_input' || 'summarized_conversation' => c.sky,
      'system_tools' || 'new_input' => c.accent,
      'system_prompt' || 'output' => c.sage,
      'mcp_tools' || 'cache_write' => c.honey,
      'reasoning' || 'mcp_instructions' => c.plum,
      'memory_files' || 'rules' || 'skills' => c.teal,
      'custom_agents' || 'slash_commands' => c.muted,
      _ => c.sky,
    };
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final data = _data;
    final usedCats = [
      for (final cat in data?.categories ?? const <ChatContextCategory>[])
        if (cat.kind == 'used' || cat.kind == 'buffer') cat,
    ];
    final freeCats = [
      for (final cat in data?.categories ?? const <ChatContextCategory>[])
        if (cat.kind == 'free') cat,
    ];
    final deferredCats = [
      for (final cat in data?.categories ?? const <ChatContextCategory>[])
        if (cat.kind == 'deferred') cat,
    ];
    final hasWindowCap = data != null && data.maxTokens > 0;
    final barTotal = hasWindowCap ? data.maxTokens : 0;
    final renderedCatTokens = usedCats.isNotEmpty
        ? usedCats.fold<int>(
            0,
            (sum, cat) => sum + (cat.tokens > 0 ? cat.tokens : 0),
          )
        : (data?.totalTokens ?? 0);
    final remainingFlex = math.max(0, barTotal - renderedCatTokens);
    final rightSummary = data == null
        ? ''
        : data.maxTokens > 0
        ? '${formatCompactTokens(data.totalTokens)} / ${formatCompactTokens(data.maxTokens)}'
        : (data.percent != null ? formatCompactTokens(data.totalTokens) : '');

    return SafeArea(
      top: false,
      child: SingleChildScrollView(
        key: const Key('chat-context-breakdown-sheet'),
        padding: const EdgeInsets.fromLTRB(16, 0, 16, 20),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Row(
              children: [
                Expanded(
                  child: Row(
                    children: [
                      Text(
                        l.chatContextTitle,
                        style: TextStyle(
                          fontSize: Fs.title,
                          fontWeight: Fw.bold,
                          color: c.text,
                        ),
                      ),
                      if (data != null && data.model.isNotEmpty) ...[
                        const SizedBox(width: 8),
                        Flexible(
                          child: Text(
                            data.model,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: mono(Fs.tiny, color: c.muted),
                          ),
                        ),
                      ],
                    ],
                  ),
                ),
                if (_loading)
                  const Padding(
                    padding: EdgeInsets.all(6),
                    child: HexSpinner(size: Ic.small),
                  )
                else
                  IconButton(
                    key: const Key('chat-context-refresh'),
                    tooltip: l.commonRetry,
                    visualDensity: VisualDensity.compact,
                    onPressed: () => unawaited(_load(refresh: true)),
                    icon: ReiconView(
                      Reicons.refresh,
                      size: Ic.small,
                      color: c.muted,
                    ),
                  ),
              ],
            ),
            const SizedBox(height: 8),
            if (data != null && data.known) ...[
              Row(
                children: [
                  Expanded(
                    child: Text(
                      data.percent != null
                          ? l.chatContextUsedPct(data.percent!)
                          : l.chatContextUsedOnly(
                              formatCompactTokens(data.totalTokens),
                            ),
                      style: TextStyle(
                        fontSize: Fs.body,
                        fontWeight: Fw.medium,
                        color: c.text,
                      ),
                    ),
                  ),
                  if (rightSummary.isNotEmpty)
                    Text(
                      rightSummary,
                      style: mono(Fs.small, color: c.muted),
                    ),
                ],
              ),
              if (hasWindowCap) ...[
                const SizedBox(height: 8),
                ClipRRect(
                  key: const Key('chat-context-progress-bar'),
                  borderRadius: BorderRadius.circular(Rd.pill),
                  child: Container(
                    height: 8,
                    color: c.wash,
                    child: Row(
                      children: [
                        if (usedCats.isNotEmpty)
                          for (final cat in usedCats)
                            if (cat.tokens > 0)
                              Flexible(
                                flex: cat.tokens,
                                child: Container(
                                  color: _categoryColor(c, cat),
                                ),
                              ),
                        if (usedCats.isEmpty && data.totalTokens > 0)
                          Flexible(
                            flex: data.totalTokens,
                            child: Container(color: c.sky),
                          ),
                        if (remainingFlex > 0) Spacer(flex: remainingFlex),
                      ],
                    ),
                  ),
                ),
              ],
              const SizedBox(height: 12),
              if (usedCats.isNotEmpty)
                for (final cat in usedCats) _catRow(c, l, cat),
              if (freeCats.isNotEmpty) ...[
                Padding(
                  padding: const EdgeInsets.symmetric(vertical: 6),
                  child: Divider(height: 1, color: c.line),
                ),
                for (final cat in freeCats) _catRow(c, l, cat),
              ],
              if (deferredCats.isNotEmpty) ...[
                Padding(
                  padding: const EdgeInsets.only(top: 8, bottom: 4),
                  child: Text(
                    l.chatContextDeferred,
                    style: TextStyle(
                      fontSize: Fs.tiny,
                      fontWeight: Fw.medium,
                      color: c.faint,
                    ),
                  ),
                ),
                for (final cat in deferredCats) _catRow(c, l, cat),
              ],
              if (data.autoCompactEnabled && data.autoCompactThreshold > 0) ...[
                const SizedBox(height: 8),
                Text(
                  l.chatContextAutoCompact(
                    formatCompactTokens(data.autoCompactThreshold),
                  ),
                  style: TextStyle(fontSize: Fs.tiny, color: c.faint),
                ),
              ],
              if (data.sections.isNotEmpty) ...[
                const SizedBox(height: 10),
                for (final sec in data.sections) _sectionTile(c, l, sec),
              ],
            ] else if (_loading) ...[
              Padding(
                padding: const EdgeInsets.symmetric(vertical: 16),
                child: Row(
                  children: [
                    HexSpinner(size: Ic.small, color: c.accent),
                    const SizedBox(width: 8),
                    Text(
                      l.chatContextLoading,
                      style: TextStyle(fontSize: Fs.small, color: c.muted),
                    ),
                  ],
                ),
              ),
            ] else ...[
              Text(
                _error ??
                    (data != null && data.error.isNotEmpty
                        ? data.error
                        : l.chatContextUnavailable),
                style: TextStyle(
                  fontSize: Fs.small,
                  color: _error != null ? c.danger : c.muted,
                ),
              ),
            ],
            if (widget.onCompact != null) ...[
              const SizedBox(height: 14),
              FilledButton(
                key: const Key('chat-context-compact'),
                onPressed: () {
                  Navigator.of(context).pop();
                  unawaited(widget.onCompact!());
                },
                child: Text(l.chatCompactButton),
              ),
            ],
          ],
        ),
      ),
    );
  }

  Widget _catRow(PosseColors c, AppLocalizations l, ChatContextCategory cat) {
    final pctText = cat.percent != null
        ? ' (${cat.percent!.toStringAsFixed(cat.percent! >= 10 ? 0 : 1)}%)'
        : '';
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 4),
      child: Row(
        children: [
          Container(
            width: 8,
            height: 8,
            decoration: BoxDecoration(
              color: _categoryColor(c, cat),
              borderRadius: BorderRadius.circular(Rd.small / 2),
            ),
          ),
          const SizedBox(width: 8),
          Expanded(
            child: Text(
              _categoryLabel(l, cat),
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(fontSize: Fs.small, color: c.muted),
            ),
          ),
          const SizedBox(width: 8),
          Text(
            '${formatCompactTokens(cat.tokens)}$pctText',
            style: mono(Fs.small, color: c.text),
          ),
        ],
      ),
    );
  }

  Widget _sectionTile(
    PosseColors c,
    AppLocalizations l,
    ChatContextSection sec,
  ) {
    final open = _openSections.contains(sec.id);
    return Container(
      margin: const EdgeInsets.only(top: 6),
      decoration: BoxDecoration(
        color: c.fill,
        borderRadius: BorderRadius.circular(Rd.button),
      ),
      clipBehavior: Clip.antiAlias,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          InkWell(
            onTap: () => setState(() {
              if (!_openSections.remove(sec.id)) _openSections.add(sec.id);
            }),
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 8),
              child: Row(
                children: [
                  ReiconView(
                    open ? Reicons.chevronDown : Reicons.chevronRight,
                    size: Ic.inline,
                    color: c.muted,
                  ),
                  const SizedBox(width: 6),
                  Expanded(
                    child: Text(
                      '${_sectionLabel(l, sec)} (${sec.count})',
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        fontSize: Fs.small,
                        fontWeight: Fw.medium,
                        color: c.text,
                      ),
                    ),
                  ),
                  if (sec.tokens > 0)
                    Text(
                      formatCompactTokens(sec.tokens),
                      style: mono(Fs.tiny, color: c.muted),
                    ),
                ],
              ),
            ),
          ),
          if (open && sec.items.isNotEmpty) ...[
            Divider(height: 1, color: c.line),
            Padding(
              padding: const EdgeInsets.fromLTRB(12, 6, 12, 8),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  for (final it in sec.items.take(30))
                    Padding(
                      padding: const EdgeInsets.symmetric(vertical: 2),
                      child: Row(
                        children: [
                          Expanded(
                            child: Text(
                              it.name,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: mono(Fs.tiny, color: c.text),
                            ),
                          ),
                          if (it.tokens > 0) ...[
                            const SizedBox(width: 8),
                            Text(
                              formatCompactTokens(it.tokens),
                              style: mono(Fs.tiny, color: c.muted),
                            ),
                          ],
                        ],
                      ),
                    ),
                ],
              ),
            ),
          ],
        ],
      ),
    );
  }
}
