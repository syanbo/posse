import 'package:flutter/material.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import '../workspace/models.dart';
import 'api.dart';
import 'models.dart';

String _pickerWorktreeLabel(WorktreeRow row) {
  if (row.repo.isEmpty || row.name == row.repo) return row.name;
  return '${row.repo} / ${row.name}';
}

/// 为指定机器人选择工作项目并创建一条新的并行 1:1 会话（bot.chat.create）。
/// 取消选择返回 null；若当前无非草稿工作区则直接按默认工作区创建。
Future<DiscJson?> createBotParallelChat(
  BuildContext context,
  PosseAppModel model,
  DiscJson bot,
) async {
  final botId = discText(bot, 'id');
  if (botId.isEmpty) return null;
  final worktrees = model.worktrees.where((w) => !w.isChat).toList();
  String? pickedWs = '';
  if (worktrees.isNotEmpty) {
    final l = context.l10n;
    final c = PosseColors.of(context);
    final defWsId = discText(bot, 'defaultWorkspaceId');
    final defRow = defWsId.isEmpty
        ? null
        : worktrees
              .where((w) => w.id == defWsId || w.workspaceId == defWsId)
              .firstOrNull;
    final defLabel = defRow != null
        ? l.botsDefaultWorkspace(_pickerWorktreeLabel(defRow))
        : l.botsAutoWorkspace;
    pickedWs = await showModalBottomSheet<String>(
      context: context,
      showDragHandle: true,
      builder: (sheetCtx) {
        return SafeArea(
          child: ListView(
            shrinkWrap: true,
            padding: const EdgeInsets.only(bottom: 16),
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 4, 16, 8),
                child: Text(
                  l.botsNewParallelChat,
                  style: TextStyle(
                    fontSize: Fs.title,
                    fontWeight: Fw.bold,
                    color: c.text,
                  ),
                ),
              ),
              ListTile(
                key: const ValueKey('bot-new-chat-default-ws'),
                leading: ReiconView(
                  Reicons.bot,
                  size: Ic.medium,
                  color: c.accent,
                ),
                title: Text(defLabel),
                onTap: () => Navigator.of(sheetCtx).pop(''),
              ),
              for (final w in worktrees)
                ListTile(
                  leading: ReiconView(
                    Reicons.folder,
                    size: Ic.medium,
                    color: c.muted,
                  ),
                  title: Text(_pickerWorktreeLabel(w)),
                  onTap: () => Navigator.of(sheetCtx).pop(w.id),
                ),
            ],
          ),
        );
      },
    );
    if (pickedWs == null || !context.mounted) return null;
  }
  final res = await DiscussionApi(model).callRpc('bot.chat.create', {
    'id': botId,
    if (pickedWs.isNotEmpty) 'workspaceId': pickedWs,
  });
  final disc = discMap(res['discussion']);
  return discText(disc, 'key').isEmpty ? null : disc;
}
